#!/bin/bash
#
# Полностью автоматический и безопасный установщик TorGhost Controller для macOS
#
# Этот скрипт:
# 1. Требует запуска через `sudo`.
# 2. Полностью удаляет любые старые, конфликтующие версии.
# 3. Устанавливает Homebrew (если не установлен) от имени обычного пользователя.
# 4. Устанавливает `tor` через Homebrew (если не установлен) от имени обычного пользователя.
# 5. Копирует скомпилированный бинарник Go в /usr/local/bin/torghost.
# 6. Предоставляет четкие инструкции по использованию.
#

# --- Переменные ---
# Имя вашего скомпилированного бинарника в текущей папке
SOURCE_BINARY="torghost-macos-arm64"
# Имя и путь для установки
DEST_PATH="/usr/local/bin/torghost"

# --- Начало скрипта ---

# Выход при любой ошибке для предотвращения частичной установки
set -e

# 1. Проверка на запуск через sudo и наличие пользователя
if [[ "$EUID" -ne 0 ]]; then
    echo "[!] Ошибка: Пожалуйста, запустите этот скрипт с правами sudo: sudo bash $0"
    exit 1
fi
if [[ -z "$SUDO_USER" ]]; then
    echo "[!] Ошибка: Этот скрипт должен быть запущен через 'sudo', а не напрямую от root."
    exit 1
fi

echo "[*] Установщик запущен от имени пользователя '$SUDO_USER' с правами root."

# 2. Полная очистка от предыдущих установок
echo "[*] Удаление предыдущих версий TorGhost (если они существуют)..."
# Останавливаем и удаляем любые старые службы launchd
launchctl bootout system /Library/LaunchDaemons/com.github.torghost.macos.plist 2>/dev/null || true
launchctl bootout system /Library/LaunchDaemons/com.github.torghost.tor.plist 2>/dev/null || true
rm -f /Library/LaunchDaemons/com.github.torghost.macos.plist
rm -f /Library/LaunchDaemons/com.github.torghost.tor.plist
# Удаляем старый wrapper-скрипт и бинарники
rm -f /usr/local/bin/torghost
rm -f /usr/local/bin/torghost-macos-arm64
# Удаляем старые конфиги
rm -rf /usr/local/etc/tor
echo "[+] Очистка завершена."

# 3. Установка зависимостей через Homebrew (с понижением прав)
echo "[*] Проверка зависимостей (Homebrew и Tor)..."

# Функция для выполнения команд от имени обычного пользователя
run_as_user() {
    sudo -u "$SUDO_USER" "$@"
}

# Проверяем и устанавливаем Homebrew, если необходимо
if ! command -v brew &> /dev/null; then
    echo "[*] Homebrew не найден. Установка Homebrew для пользователя '$SUDO_USER'..."
    # Запускаем официальный установщик без прав root
    run_as_user /bin/bash -c "$(curl -fsSL https://raw.githubusercontent.com/Homebrew/install/HEAD/install.sh)"
    # Добавляем brew в PATH для этого сеанса (важно для M1/M2 Mac)
    export PATH="/opt/homebrew/bin:$PATH"
fi

# Проверяем и устанавливаем Tor, если необходимо
if ! run_as_user brew list tor &>/dev/null; then
    echo "[*] Tor не установлен. Устанавливаем через Homebrew..."
    run_as_user brew install tor
else
    echo "[*] Зависимость 'tor' уже установлена."
fi
echo "[+] Проверка зависимостей завершена."

# 4. Установка бинарного файла TorGhost Controller
echo "[*] Установка бинарного файла TorGhost..."

# Проверяем наличие скомпилированного файла
if [ ! -f "$SOURCE_BINARY" ]; then
    echo "[!] Ошибка: Скомпилированный бинарник '$SOURCE_BINARY' не найден в текущей папке."
    echo "[!] Пожалуйста, сначала скомпилируйте вашу Go-программу (go build -o $SOURCE_BINARY)."
    exit 1
fi

# Копируем бинарник (это действие требует прав root)
cp "$SOURCE_BINARY" "$DEST_PATH"
# Делаем его исполняемым
chmod +x "$DEST_PATH"

echo "[+] Бинарный файл успешно установлен в $DEST_PATH."

# 5. Завершение
echo ""
echo "✅ Установка полностью завершена!"
echo ""
echo "Теперь ваша программа доступна как единая команда."
echo "Используйте ее для управления Tor:"
echo "  sudo torghost start    - Запустить Tor и перенаправить трафик"
echo "  sudo torghost stop     - Остановить Tor и вернуть обычное соединение"
echo "  sudo torghost switch   - Сменить IP-адрес Tor"
echo "  sudo torghost update   - Проверить наличие обновлений"