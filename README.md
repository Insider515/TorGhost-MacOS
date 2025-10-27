# TorGhost from MacOS

## Українська
TorGhost — це скрипт анонімізації. TorGhost перенаправляє весь інтернет-трафік через проксі-сервер Tor SOCKS5. DNS-запити також перенаправляються через Tor, запобігаючи таким чином витоку DNS. Скрипти також блокують небезпечні пакети, що виходять із системи. Деякі пакети, такі як запит ping, можуть поставити під загрозу вашу особу.

## Для повноцінної роботи повинні бути встановлений
```bash
brew install tor
```
### Для Apple Silicon (M1/M2/…):
```bash
GOOS=darwin GOARCH=arm64 go build -o torghost-macos-arm64 main.go
```
### Для Intel:
```bash
GOOS=darwin GOARCH=amd64 go build -o torghost-macos-amd64 main.go
```
### Перевірка
```bash
curl --socks5-hostname 127.0.0.1:9050 'https://api.ipify.org/?format=json'
```

### Використання
|Ключ|Команда|Опис|
|---|---|---|
| -s| --start|Запустити Torghost|
| -r| --switch |Запит нового вузла виходу tor|
| -x | --stop |Зупинити Torghost|
| -h | --help |Вивести цю довідку та вийти|
| -u| --update |Перевіряти наявність оновлень|


## English
TorGhost is an anonymization script. TorGhost redirects all internet traffic through SOCKS5 tor proxy. DNS requests are also redirected via tor, thus preventing DNSLeak. The scripts also disables unsafe packets exiting the system. Some packets like ping request can compromise your identity.

## Must be installed
```bash
brew install tor
```
### For Apple Silicon (M1/M2/…):
```bash
GOOS=darwin GOARCH=arm64 go build -o torghost-macos-arm64 main.go
```
### For Intel:
```bash
GOOS=darwin GOARCH=amd64 go build -o torghost-macos-amd64 main.go
```
### Test
```bash
curl --socks5-hostname 127.0.0.1:9050 'https://api.ipify.org/?format=json'
```

### Usage
|Key|Comand|Description|
|---|---|---|
| -s| --start|Start Torghost|
| -r| --switch|Request new tor exit node|
| -x| --stop|Stop Torghost|
| -h| --help|Print this help and exit|
| -u| --update|Checks for updates|

### Example
```bash
sudo torghost start
```
Only affects programs that use system network settings.