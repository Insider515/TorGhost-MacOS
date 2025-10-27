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
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"golang.org/x/net/proxy"
)

const (
	Version       = "60.0.0"
	IPAPI         = "https://api.ipify.org/?format=json"
	DNSBackupFile = "/tmp/torghost_dns_%s.bak"
	ControlPort   = "9051"
	DNSPort       = "5353"
	SocksPort     = "9050"
)

func runAsUser(name string, arg ...string) ([]byte, error) {
	sudoUser := os.Getenv("SUDO_USER")
	if sudoUser == "" {
		return nil, fmt.Errorf("SUDO_USER is not set")
	}
	args := []string{"-u", sudoUser, name}
	args = append(args, arg...)
	cmd := exec.Command("sudo", args...)
	return cmd.CombinedOutput()
}

func getTorPaths() (torrcPath, logPath string, err error) {
	out, err := runAsUser("brew", "--prefix")
	if err != nil {
		return "", "", fmt.Errorf("could not find homebrew prefix: %w", err)
	}
	brewPrefix := strings.TrimSpace(string(out))
	if brewPrefix == "" {
		return "", "", fmt.Errorf("brew --prefix returned an empty path")
	}
	torrcDir := filepath.Join(brewPrefix, "etc/tor")
	torrcPath = filepath.Join(torrcDir, "torrc")
	logPath = filepath.Join(brewPrefix, "var/log/tor.log")
	if _, err := os.Stat(torrcPath); os.IsNotExist(err) {
		fmt.Printf("[*] torrc not found. Creating directory %s and empty torrc file...\n", torrcDir)
		if err := os.MkdirAll(torrcDir, 0755); err != nil {
			return "", "", fmt.Errorf("could not create torrc directory: %w", err)
		}
		file, err := os.Create(torrcPath)
		if err != nil {
			return "", "", fmt.Errorf("could not create torrc file: %w", err)
		}
		file.Close()
	}
	return torrcPath, logPath, nil
}

func getAllActiveNetworkServices() ([]string, error) {
	out, err := exec.Command("networksetup", "-listallnetworkservices").Output()
	if err != nil {
		return nil, err
	}
	services := strings.Split(string(out), "\n")
	var activeServices []string
	for _, service := range services[1:] {
		if service == "" {
			continue
		}
		info, _ := exec.Command("networksetup", "-getinfo", service).Output()
		if strings.Contains(string(info), "IP address:") {
			activeServices = append(activeServices, service)
		}
	}
	if len(activeServices) == 0 {
		return nil, fmt.Errorf("no active network services found")
	}
	return activeServices, nil
}

func main() {
	checkRoot()
	handleSignals()
	if len(os.Args) < 2 {
		usage()
		return
	}
	switch os.Args[1] {
	case "start", "-s", "--start":
		startTorGhost()
	case "switch", "-r", "--switch":
		switchTor()
	case "stop", "-x", "--stop":
		stopTorGhost()
	default:
		usage()
	}
}

func startTorGhost() {
	sudoUser := os.Getenv("SUDO_USER")
	services, err := getAllActiveNetworkServices()
	if err != nil {
		fmt.Println("FATAL: Could not determine active network services:", err)
		os.Exit(1)
	}
	fmt.Printf("[*] Found active network services: %v\n", services)

	torrcPath, logPath, err := getTorPaths()
	if err != nil {
		fmt.Println("FATAL:", err)
		os.Exit(1)
	}
	torrcBakPath := torrcPath + ".bak"

	fmt.Println("[*] Backing up original torrc...")
	if _, err := os.Stat(torrcBakPath); os.IsNotExist(err) {
		originalTorrc, err := os.ReadFile(torrcPath)
		if err != nil {
			fmt.Println("FATAL: Could not read original torrc:", err)
			os.Exit(1)
		}
		if err := os.WriteFile(torrcBakPath, originalTorrc, 0644); err != nil {
			fmt.Println("FATAL: Could not create torrc backup:", err)
			os.Exit(1)
		}
	}
	fmt.Println("[*] Modifying torrc for TorGhost...")
	originalTorrc, _ := os.ReadFile(torrcBakPath)
	newTorrcContent := string(originalTorrc) + fmt.Sprintf(
		"\n# Added by TorGhost\nSocksPort %s\nControlPort %s\nDNSPort %s\nLog notice file %s\n",
		SocksPort, ControlPort, DNSPort, logPath,
	)
	if err := os.WriteFile(torrcPath, []byte(newTorrcContent), 0644); err != nil {
		fmt.Println("FATAL: Could not write to torrc:", err)
		os.Exit(1)
	}
	fmt.Println("[*] Starting Tor service using Homebrew...")
	if out, err := runAsUser("brew", "services", "restart", "tor"); err != nil {
		fmt.Println("FATAL: Failed to start Tor service via Homebrew.")
		fmt.Println(string(out))
		stopTorGhost()
		os.Exit(1)
	}
	fmt.Println("[*] Verifying Tor process...")
	time.Sleep(5 * time.Second)
	if err := exec.Command("pgrep", "-u", sudoUser, "-x", "tor").Run(); err != nil {
		fmt.Println("\n❌ FATAL: Tor process is NOT running after launch.")
		stopTorGhost()
		os.Exit(1)
	}
	fmt.Println("[✔] Tor process is running.")
	fmt.Println("[*] Configuring system SOCKS proxy for all active services...")
	for _, service := range services {
		dns, _ := exec.Command("networksetup", "-getdnsservers", service).Output()
		os.WriteFile(fmt.Sprintf(DNSBackupFile, strings.ReplaceAll(service, " ", "_")), dns, 0644)
		exec.Command("networksetup", "-setsocksfirewallproxy", service, "127.0.0.1", SocksPort).Run()
		exec.Command("networksetup", "-setdnsservers", service, "127.0.0.1").Run()
	}
	fmt.Println("[*] Waiting for Tor to establish a circuit...")
	time.Sleep(4 * time.Second)
	currentIP := getCurrentIP(true)
	if strings.HasPrefix(currentIP, "Error:") {
		fmt.Printf("\n❌ FATAL: Could not get IP via Tor. Error: %s\n", currentIP)
		stopTorGhost()
		os.Exit(1)
	}
	fmt.Printf("\n✅ TorGhost Started. CURRENT IP: %s\n", currentIP)
}

func stopTorGhost() {
	fmt.Println("[*] Stopping TorGhost...")
	services, err := getAllActiveNetworkServices()
	if err != nil {
		fmt.Println("Warning: Could not determine active network services to clear proxy settings.")
	} else {
		fmt.Println("[*] Disabling system SOCKS proxy for all active services...")
		for _, service := range services {
			exec.Command("networksetup", "-setsocksfirewallproxy", service, "off").Run()
			exec.Command("networksetup", "-setsocksfirewallproxystate", service, "off").Run()
			backupPath := fmt.Sprintf(DNSBackupFile, strings.ReplaceAll(service, " ", "_"))
			dnsBytes, err := os.ReadFile(backupPath)
			if err == nil {
				dnsConfig := string(dnsBytes)
				if strings.Contains(dnsConfig, "There aren't any DNS Servers set") || 
				   strings.TrimSpace(dnsConfig) == "" {
					exec.Command("networksetup", "-setdnsservers", service, "empty").Run()
					fmt.Printf("[+] Restored automatic DNS for %s\n", service)
				} else {
					dnsServers := strings.Fields(dnsConfig)
					args := []string{"-setdnsservers", service}
					args = append(args, dnsServers...)
					if err := exec.Command("networksetup", args...).Run(); err == nil {
						fmt.Printf("[+] Restored DNS servers for %s: %v\n", service, dnsServers)
					} else {
						exec.Command("networksetup", "-setdnsservers", service, "empty").Run()
						fmt.Printf("[+] Restored automatic DNS for %s (fallback)\n", service)
					}
				}
				os.Remove(backupPath)
			} else {
				exec.Command("networksetup", "-setdnsservers", service, "empty").Run()
				fmt.Printf("[+] Set automatic DNS for %s (no backup found)\n", service)
			}
		}
	}

	// Останавливаем Tor после восстановления настроек
	fmt.Println("[*] Stopping Tor service...")
	if out, err := runAsUser("brew", "services", "stop", "tor"); err != nil {
		fmt.Println("Warning: Failed to stop Tor service via Homebrew:", string(out))
	}

	// Восстанавливаем torrc
	torrcPath, _, err := getTorPaths()
	if err == nil {
		torrcBakPath := torrcPath + ".bak"
		if _, err := os.Stat(torrcBakPath); err == nil {
			fmt.Println("[*] Restoring original torrc from backup...")
			if err := os.Rename(torrcBakPath, torrcPath); err != nil {
				fmt.Println("Warning: Could not restore torrc backup:", err)
			}
		}
	}

	// Дополнительная проверка - убиваем Tor процесс на всякий случай
	exec.Command("pkill", "-x", "tor").Run()

	fmt.Println("[+] TorGhost stopped.")
	
	// Даем время на восстановление сети
	time.Sleep(2 * time.Second)
	
	// Проверяем интернет
	fmt.Printf("[+] CURRENT IP: %s\n", getCurrentIP(false))
}

func getCurrentIP(useTor bool) string {
	var httpClient *http.Client
	if useTor {
		dialer, err := proxy.SOCKS5("tcp", "127.0.0.1:"+SocksPort, nil, proxy.Direct)
		if err != nil { return fmt.Sprintf("Error: Failed to setup SOCKS5 dialer (%v)", err) }
		httpTransport := &http.Transport{ DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) { return dialer.Dial(network, addr) } }
		httpClient = &http.Client{Transport: httpTransport, Timeout: 15 * time.Second}
	} else {
		httpClient = &http.Client{Timeout: 5 * time.Second}
	}
	resp, err := httpClient.Get(IPAPI)
	if err != nil { return fmt.Sprintf("Error: Could not get IP (%v)", err) }
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil { return "Error: Could not read response" }
	var res map[string]string
	json.Unmarshal(body, &res)
	if ip, ok := res["ip"]; ok { return ip }
	return "Error: IP not found in response"
}

func switchTor() {
	fmt.Println("[*] Requesting new Tor circuit...")
	conn, err := net.DialTimeout("tcp", "127.0.0.1:"+ControlPort, 2*time.Second)
	if err != nil { fmt.Println("Error: Failed to connect to Tor ControlPort. Is TorGhost running?", err); return }
	defer conn.Close()
	conn.Write([]byte("AUTHENTICATE\r\n")); buf := make([]byte, 1024); conn.Read(buf)
	conn.Write([]byte("SIGNAL NEWNYM\r\n")); conn.Read(buf)
	fmt.Println("[*] Waiting for new circuit..."); time.Sleep(5 * time.Second)
	fmt.Printf("[+] NEW IP: %s\n", getCurrentIP(true))
}

func usage() {
	fmt.Printf(`
TorGhost Go Controller %s
Usage: torghost [command]
Commands:
  start, -s       Start TorGhost
  stop, -x        Stop TorGhost
  switch, -r      Request a new Tor IP address
`, Version)
}

func checkRoot() {
	if os.Geteuid() != 0 {
		fmt.Println("Error: You must be root. Try 'sudo torghost ...'"); os.Exit(1)
	}
}

func handleSignals() {
	c := make(chan os.Signal, 1)
	signal.Notify(c, syscall.SIGINT)
	go func() {
		<-c
		fmt.Println("\n[*] User interrupt! Shutting down...")
		stopTorGhost()
		os.Exit(0)
	}()
}