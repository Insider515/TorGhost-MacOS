package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"os/user"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/net/proxy"
)

const (
	Version           = "60.0.6" // Stable + Shell Env Support
	IPAPI             = "https://api.ipify.org/?format=json"
	DNSBackupFile     = "/tmp/torghost_dns_%s.bak"
	PFConfFile        = "/tmp/torghost_pf.conf"
	ControlPort       = "9051"
	DNSPort           = "5353"
	SocksPort         = "9050"
	torConnectTimeout = 45 * time.Second
	circuitWaitTime   = 5 * time.Second
	ShellMarkerStart  = "# --- TORGHOST START ---"
	ShellMarkerEnd    = "# --- TORGHOST END ---"
)

// Config holds all configuration
type Config struct {
	SudoUser     string
	HomeDir      string // Added HomeDir to stable config
	Services     []string
	TorrcPath    string
	TorrcBakPath string
	LogPath      string
}

// TorGhost main application struct
type TorGhost struct {
	config *Config
	mu     sync.RWMutex
}

// NewTorGhost creates a new TorGhost instance
func NewTorGhost() (*TorGhost, error) {
	sudoUser := os.Getenv("SUDO_USER")
	if sudoUser == "" {
		return nil, fmt.Errorf("SUDO_USER environment variable not set")
	}

	// Find user's home directory (Critical for .zshrc injection)
	usr, err := user.Lookup(sudoUser)
	homeDir := ""
	if err == nil {
		homeDir = usr.HomeDir
	} else {
		cmd := exec.Command("sudo", "-u", sudoUser, "sh", "-c", "echo $HOME")
		out, _ := cmd.Output()
		homeDir = strings.TrimSpace(string(out))
	}

	torrcPath, logPath, err := getTorPaths(sudoUser)
	if err != nil {
		return nil, fmt.Errorf("failed to get Tor paths: %w", err)
	}

	return &TorGhost{
		config: &Config{
			SudoUser:     sudoUser,
			HomeDir:      homeDir,
			TorrcPath:    torrcPath,
			TorrcBakPath: torrcPath + ".bak",
			LogPath:      logPath,
		},
	}, nil
}

// runAsUser executes commands as the original user
func (tg *TorGhost) runAsUser(name string, args ...string) ([]byte, error) {
	cmdArgs := append([]string{"-u", tg.config.SudoUser, name}, args...)
	cmd := exec.Command("sudo", cmdArgs...)
	return cmd.CombinedOutput()
}

// runWithTimeout runs a command with timeout
func runWithTimeout(timeout time.Duration, name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, name, args...)
	return cmd.CombinedOutput()
}

// getTorPaths returns paths for tor configuration and logs
func getTorPaths(sudoUser string) (torrcPath, logPath string, err error) {
	out, err := exec.Command("sudo", "-u", sudoUser, "brew", "--prefix").Output()
	if err != nil {
		commonPaths := []string{"/opt/homebrew", "/usr/local"}
		found := false
		for _, p := range commonPaths {
			if _, e := os.Stat(filepath.Join(p, "bin", "brew")); e == nil {
				out = []byte(p)
				found = true
				break
			}
		}
		if !found {
			return "", "", fmt.Errorf("homebrew not found: %w", err)
		}
	}

	brewPrefix := strings.TrimSpace(string(out))
	if brewPrefix == "" {
		return "", "", fmt.Errorf("empty homebrew prefix")
	}

	torrcPath = filepath.Join(brewPrefix, "etc/tor", "torrc")
	logPath = filepath.Join(brewPrefix, "var/log", "tor.log")

	torrcDir := filepath.Dir(torrcPath)
	if err := os.MkdirAll(torrcDir, 0755); err != nil {
		return "", "", fmt.Errorf("failed to create torrc directory: %w", err)
	}

	if _, err := os.Stat(torrcPath); os.IsNotExist(err) {
		if err := os.WriteFile(torrcPath, []byte{}, 0644); err != nil {
			return "", "", fmt.Errorf("failed to create torrc: %w", err)
		}
	}

	return torrcPath, logPath, nil
}

// getActiveNetworkServices returns list of active network services
func getActiveNetworkServices() ([]string, error) {
	out, err := runWithTimeout(10*time.Second, "networksetup", "-listallnetworkservices")
	if err != nil {
		return nil, fmt.Errorf("failed to list network services: %w", err)
	}

	services := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(services) == 0 {
		return nil, fmt.Errorf("no network services found")
	}

	var activeServices []string

	for _, service := range services[1:] {
		if service == "" || strings.Contains(service, "*") {
			continue
		}

		output, err := exec.Command("networksetup", "-getinfo", service).Output()
		if err == nil {
			if strings.Contains(string(output), "IP address:") {
				activeServices = append(activeServices, service)
			}
		}
	}

	if len(activeServices) == 0 {
		return nil, fmt.Errorf("no active network services found")
	}

	return activeServices, nil
}

// configurePF sets up Packet Filter rules
func (tg *TorGhost) configurePF() error {
	tg.mu.Lock()
	defer tg.mu.Unlock()

	exec.Command("sysctl", "-w", "net.inet.ip.forwarding=1").Run()
	exec.Command("pfctl", "-e").Run()

	rule := fmt.Sprintf("rdr pass on lo0 inet proto udp from any to any port 53 -> 127.0.0.1 port %s\n", DNSPort)
	rule += fmt.Sprintf("rdr pass on lo0 inet proto tcp from any to any port 53 -> 127.0.0.1 port %s\n", DNSPort)

	if err := os.WriteFile(PFConfFile, []byte(rule), 0644); err != nil {
		return fmt.Errorf("failed to write pf config: %w", err)
	}

	if out, err := exec.Command("pfctl", "-f", PFConfFile).CombinedOutput(); err != nil {
		return fmt.Errorf("failed to load pf rules: %s", string(out))
	}

	return nil
}

func (tg *TorGhost) flushPF() error {
	tg.mu.Lock()
	defer tg.mu.Unlock()
	exec.Command("pfctl", "-F", "all").Run()
	os.Remove(PFConfFile)
	return nil
}

func (tg *TorGhost) flushDNSCache() {
	exec.Command("killall", "-HUP", "mDNSResponder").Run()
	exec.Command("dscacheutil", "-flushcache").Run()
}

// manageShellEnv injects proxy settings into shell config (zshrc/bash_profile)
// This is REQUIRED for curl/git/wget to work without arguments
func (tg *TorGhost) manageShellEnv(enable bool) {
	if tg.config.HomeDir == "" {
		return
	}

	// Check for zshrc first, then bash_profile
	rcFile := filepath.Join(tg.config.HomeDir, ".zshrc")
	shellName := os.Getenv("SHELL")

	// If user uses bash, use bash_profile
	if strings.Contains(shellName, "bash") {
		rcFile = filepath.Join(tg.config.HomeDir, ".bash_profile")
	} else if _, err := os.Stat(rcFile); os.IsNotExist(err) {
		// If zsh but no rc file, create it
		os.WriteFile(rcFile, []byte(""), 0644)
		exec.Command("chown", tg.config.SudoUser, rcFile).Run()
	}

	contentBytes, err := os.ReadFile(rcFile)
	if err != nil && enable {
		contentBytes = []byte("")
	} else if err != nil {
		return
	}

	content := string(contentBytes)

	// Remove old block if exists
	startIdx := strings.Index(content, ShellMarkerStart)
	endIdx := strings.Index(content, ShellMarkerEnd)

	if startIdx != -1 && endIdx != -1 && endIdx > startIdx {
		newContent := content[:startIdx] + content[endIdx+len(ShellMarkerEnd):]
		content = strings.TrimSpace(newContent) + "\n"
	}

	if enable {
		fmt.Printf(" -> Injecting proxy settings into %s... ", filepath.Base(rcFile))

		// Set ALL standard proxy variables
		proxyEnv := fmt.Sprintf(`
%s
export http_proxy=socks5://127.0.0.1:%s
export https_proxy=socks5://127.0.0.1:%s
export ALL_PROXY=socks5://127.0.0.1:%s
export HTTP_PROXY=socks5://127.0.0.1:%s
export HTTPS_PROXY=socks5://127.0.0.1:%s
%s
`, ShellMarkerStart, SocksPort, SocksPort, SocksPort, SocksPort, SocksPort, ShellMarkerEnd)

		content = content + proxyEnv
		if err := os.WriteFile(rcFile, []byte(content), 0644); err == nil {
			exec.Command("chown", tg.config.SudoUser, rcFile).Run()
			fmt.Println("OK")
		} else {
			fmt.Println("Failed")
		}
	} else {
		fmt.Printf(" -> Cleaning %s... ", filepath.Base(rcFile))
		if err := os.WriteFile(rcFile, []byte(content), 0644); err == nil {
			exec.Command("chown", tg.config.SudoUser, rcFile).Run()
			fmt.Println("OK")
		} else {
			fmt.Println("Failed")
		}
	}
}

// configureTor modifies torrc for TorGhost
func (tg *TorGhost) configureTor() error {
	if _, err := os.Stat(tg.config.TorrcBakPath); os.IsNotExist(err) {
		original, err := os.ReadFile(tg.config.TorrcPath)
		if err != nil {
			return fmt.Errorf("failed to read torrc: %w", err)
		}
		if err := os.WriteFile(tg.config.TorrcBakPath, original, 0644); err != nil {
			return fmt.Errorf("failed to backup torrc: %w", err)
		}
	}

	backup, err := os.ReadFile(tg.config.TorrcBakPath)
	if err != nil {
		return fmt.Errorf("failed to read torrc backup: %w", err)
	}

	// Use stable SocksPort config, removed TransPort to prevent hangs
	torConfig := fmt.Sprintf(`%s

# Added by TorGhost %s
SocksPort 127.0.0.1:%s
ControlPort 127.0.0.1:%s
DNSPort 127.0.0.1:%s
Log notice file %s
SafeLogging 1
AutomapHostsOnResolve 1
automapHostsSuffixes .exit,.onion
`, string(backup), Version, SocksPort, ControlPort, DNSPort, tg.config.LogPath)

	if err := os.WriteFile(tg.config.TorrcPath, []byte(torConfig), 0644); err != nil {
		return fmt.Errorf("failed to write torrc: %w", err)
	}

	return nil
}

func (tg *TorGhost) restoreTor() error {
	if _, err := os.Stat(tg.config.TorrcBakPath); err == nil {
		if err := os.Rename(tg.config.TorrcBakPath, tg.config.TorrcPath); err != nil {
			return fmt.Errorf("failed to restore torrc: %w", err)
		}
	}
	return nil
}

func (tg *TorGhost) startTorService() error {
	tg.runAsUser("brew", "services", "stop", "tor")
	time.Sleep(1 * time.Second)

	out, err := tg.runAsUser("brew", "services", "start", "tor")
	if err != nil {
		return fmt.Errorf("failed to start tor: %s", string(out))
	}
	return nil
}

func (tg *TorGhost) stopTorService() error {
	out, err := tg.runAsUser("brew", "services", "stop", "tor")
	if err != nil {
		return fmt.Errorf("failed to stop tor: %s", string(out))
	}
	return nil
}

func (tg *TorGhost) waitForTor() error {
	deadline := time.Now().Add(torConnectTimeout)

	for time.Now().Before(deadline) {
		conn, err := net.DialTimeout("tcp", "127.0.0.1:"+ControlPort, 1*time.Second)
		if err == nil {
			conn.Close()
			return nil
		}
		time.Sleep(500 * time.Millisecond)
	}

	return fmt.Errorf("tor failed to start within %v", torConnectTimeout)
}

// configureProxy sets up proxy and DNS for all services
func (tg *TorGhost) configureProxy(services []string) error {
	for _, service := range services {
		fmt.Printf(" -> Configuring %s... ", service)

		// Backup DNS
		backupFile := fmt.Sprintf(DNSBackupFile, strings.ReplaceAll(service, " ", "_"))
		dns, err := exec.Command("networksetup", "-getdnsservers", service).Output()
		if err == nil {
			os.WriteFile(backupFile, dns, 0644)
		}

		// Set SOCKS proxy
		if err := exec.Command("networksetup", "-setsocksfirewallproxy", service, "127.0.0.1", SocksPort).Run(); err != nil {
			fmt.Println("Error setting SOCKS proxy")
			return err
		}

		// Set DNS to localhost (caught by PF)
		if err := exec.Command("networksetup", "-setdnsservers", service, "127.0.0.1").Run(); err != nil {
			fmt.Println("Error setting DNS")
			return err
		}
		fmt.Println("OK")
	}

	// Flush DNS Cache
	fmt.Println("[*] Flushing system DNS cache...")
	tg.flushDNSCache()

	return nil
}

// restoreProxy restores original proxy and DNS settings
func (tg *TorGhost) restoreProxy(services []string) error {
	for _, service := range services {
		fmt.Printf(" -> Restoring %s... ", service)

		// Disable SOCKS proxy
		exec.Command("networksetup", "-setsocksfirewallproxystate", service, "off").Run()

		// Restore DNS
		backupFile := fmt.Sprintf(DNSBackupFile, strings.ReplaceAll(service, " ", "_"))
		dnsBytes, err := os.ReadFile(backupFile)

		restored := false
		if err == nil {
			dnsConfig := strings.TrimSpace(string(dnsBytes))
			if dnsConfig != "" && !strings.Contains(dnsConfig, "There aren't any DNS Servers set") {
				dnsServers := strings.Fields(dnsConfig)
				args := append([]string{"-setdnsservers", service}, dnsServers...)
				if exec.Command("networksetup", args...).Run() == nil {
					restored = true
				}
			}
		}

		if !restored {
			exec.Command("networksetup", "-setdnsservers", service, "empty").Run()
		}

		os.Remove(backupFile)
		fmt.Println("OK")
	}

	tg.flushDNSCache()
	return nil
}

func (tg *TorGhost) getCurrentIP(useTor bool) string {
	var client *http.Client

	if useTor {
		dialer, err := proxy.SOCKS5("tcp", "127.0.0.1:"+SocksPort, nil, proxy.Direct)
		if err != nil {
			return fmt.Sprintf("Error: SOCKS5 dialer: %v", err)
		}

		transport := &http.Transport{
			DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
				return dialer.Dial(network, addr)
			},
		}
		client = &http.Client{
			Transport: transport,
			Timeout:   20 * time.Second,
		}
	} else {
		client = &http.Client{Timeout: 5 * time.Second}
	}

	apis := []string{
		IPAPI,
		"https://ifconfig.me/ip",
		"https://icanhazip.com",
	}

	for _, api := range apis {
		resp, err := client.Get(api)
		if err == nil {
			defer resp.Body.Close()
			body, err := io.ReadAll(resp.Body)
			if err == nil {
				if strings.Contains(api, "format=json") {
					var result map[string]string
					if json.Unmarshal(body, &result) == nil {
						if ip, ok := result["ip"]; ok {
							return ip
						}
					}
				}
				ip := strings.TrimSpace(string(body))
				if ip != "" {
					return ip
				}
			}
		}
	}

	return "Error: Could not retrieve IP"
}

func (tg *TorGhost) switchTorCircuit() error {
	conn, err := net.DialTimeout("tcp", "127.0.0.1:"+ControlPort, 2*time.Second)
	if err != nil {
		return fmt.Errorf("tor control port connection failed: %w", err)
	}
	defer conn.Close()

	conn.SetDeadline(time.Now().Add(5 * time.Second))

	if _, err := conn.Write([]byte("AUTHENTICATE \"\"\r\n")); err != nil {
		return fmt.Errorf("auth failed: %w", err)
	}

	buf := make([]byte, 1024)
	conn.Read(buf)

	if _, err := conn.Write([]byte("SIGNAL NEWNYM\r\n")); err != nil {
		return fmt.Errorf("newnym signal failed: %w", err)
	}

	return nil
}

func (tg *TorGhost) Start() error {
	fmt.Printf("[*] TorGhost %s starting...\n", Version)

	services, err := getActiveNetworkServices()
	if err != nil {
		return fmt.Errorf("failed to get network services: %w", err)
	}
	fmt.Printf("[*] Active services: %v\n", services)

	fmt.Println("[*] Configuring Tor...")
	if err := tg.configureTor(); err != nil {
		return fmt.Errorf("tor configuration failed: %w", err)
	}

	fmt.Println("[*] Starting Tor service...")
	if err := tg.startTorService(); err != nil {
		tg.restoreTor()
		return fmt.Errorf("tor start failed: %w", err)
	}

	fmt.Println("[*] Waiting for Tor...")
	if err := tg.waitForTor(); err != nil {
		tg.Stop()
		return fmt.Errorf("tor ready check failed: %w", err)
	}
	fmt.Println("[✔] Tor is running")

	fmt.Println("[*] Configuring packet filter (DNS Redirect)...")
	if err := tg.configurePF(); err != nil {
		tg.Stop()
		return fmt.Errorf("pf configuration failed: %w", err)
	}

	fmt.Println("[*] Configuring System Proxy...")
	if err := tg.configureProxy(services); err != nil {
		tg.Stop()
		return fmt.Errorf("proxy configuration failed: %w", err)
	}

	// NEW: Inject Shell Environment
	fmt.Println("[*] Injecting Shell Environment (Terminal)...")
	tg.manageShellEnv(true)

	fmt.Println("[*] Establishing circuit...")
	time.Sleep(circuitWaitTime)

	ip := tg.getCurrentIP(true)
	if strings.HasPrefix(ip, "Error:") {
		fmt.Printf("⚠️ Warning: Could not verify Tor IP (%s), but configuration is applied.\n", ip)
	} else {
		fmt.Printf("\n✅ TorGhost started. IP: %s\n", ip)
	}

	fmt.Println("\n⚠️  ATTENTION: To fix 'curl' in terminal:")
	fmt.Println("👉 OPEN A NEW TERMINAL TAB")
	fmt.Println("   OR RUN THIS COMMAND: source ~/.zshrc")

	return nil
}

func (tg *TorGhost) Stop() error {
	fmt.Println("[*] Stopping TorGhost...")

	services, _ := getActiveNetworkServices()

	if err := tg.flushPF(); err != nil {
		fmt.Printf("[!] PF flush warning: %v\n", err)
	}

	if len(services) > 0 {
		fmt.Println("[*] Restoring network settings...")
		if err := tg.restoreProxy(services); err != nil {
			fmt.Printf("[!] Proxy restore warning: %v\n", err)
		}
	}

	// CLEANUP Shell Env
	tg.manageShellEnv(false)

	fmt.Println("[*] Stopping Tor...")
	tg.stopTorService()
	exec.Command("pkill", "-u", tg.config.SudoUser, "-x", "tor").Run()

	if err := tg.restoreTor(); err != nil {
		fmt.Printf("[!] Torrc restore warning: %v\n", err)
	}

	time.Sleep(1 * time.Second)
	ip := tg.getCurrentIP(false)
	fmt.Printf("[+] TorGhost stopped. IP: %s\n", ip)

	return nil
}

func (tg *TorGhost) Switch() error {
	fmt.Println("[*] Requesting new circuit...")

	if err := tg.switchTorCircuit(); err != nil {
		return fmt.Errorf("circuit switch failed: %w", err)
	}

	fmt.Println("[*] Waiting for new circuit...")
	time.Sleep(5 * time.Second)

	ip := tg.getCurrentIP(true)
	fmt.Printf("[+] New IP: %s\n", ip)
	return nil
}

func main() {
	if os.Geteuid() != 0 {
		fmt.Println("Error: Must be root. Use: sudo torghost ...")
		os.Exit(1)
	}

	if len(os.Args) < 2 {
		printUsage()
		os.Exit(1)
	}

	tg, err := NewTorGhost()
	if err != nil {
		fmt.Printf("FATAL: %v\n", err)
		os.Exit(1)
	}

	sigChan := make(chan os.Signal, 1)
	signal.Notify(sigChan, syscall.SIGINT, syscall.SIGTERM)

	go func() {
		<-sigChan
		fmt.Println("\n[*] Interrupt received, shutting down...")
		tg.Stop()
		os.Exit(0)
	}()

	switch os.Args[1] {
	case "start", "-s", "--start":
		if err := tg.Start(); err != nil {
			fmt.Printf("❌ Start failed: %v\n", err)
			tg.Stop()
			os.Exit(1)
		}

	case "stop", "-x", "--stop":
		if err := tg.Stop(); err != nil {
			fmt.Printf("⚠️ Stop warnings: %v\n", err)
		}

	case "switch", "-r", "--switch":
		if err := tg.Switch(); err != nil {
			fmt.Printf("❌ Switch failed: %v\n", err)
			os.Exit(1)
		}

	default:
		printUsage()
		os.Exit(1)
	}
}

func printUsage() {
	fmt.Printf(`
TorGhost for macOS %s
Usage: sudo torghost [command]

Commands:
  start, -s    Start TorGhost
  stop, -x     Stop TorGhost
  switch, -r   Request new IP

`, Version)
}
