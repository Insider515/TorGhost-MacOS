#!/bin/bash
#
# Полностью автоматический и безопасный скрипт для удаления TorGhost Controller
#

# Выход при любой ошибке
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

echo "[*] Деинсталлятор запущен..."

# Функция для выполнения команд от имени обычного пользователя
run_as_user() {
    sudo -u "$SUDO_USER" "$@"
}

# 2. Запуск встроенной команды остановки для корректной очистки настроек
if command -v torghost &> /dev/null; then
    echo "[*] Запуск 'torghost stop' для очистки системных настроек прокси и DNS..."
    # Запускаем команду stop, игнорируя возможные ошибки (например, если сервис уже остановлен)
    torghost stop || true
else
    echo "[!] Команда 'torghost' не найдена. Пропускаем шаг автоматической очистки."
    echo "[!] Возможно, вам придется вручную отключить SOCKS прокси в Системных настройках -> Сеть."
fi

# 3. Остановка службы Tor через Homebrew (на случай, если torghost stop не сработал)
echo "[*] Остановка службы Tor через Homebrew..."
run_as_user brew services stop tor 2>/dev/null || true

# 4. Восстановление оригинального файла конфигурации torrc
echo "[*] Восстановление оригинального файла конфигурации torrc из бэкапа..."
# Находим путь к torrc динамически
BREW_PREFIX=$(run_as_user brew --prefix)
TORRC_PATH="$BREW_PREFIX/etc/tor/torrc"
TORRC_BAK_PATH="$TORRC_PATH.bak"

if [ -f "$TORRC_BAK_PATH" ]; then
    mv "$TORRC_BAK_PATH" "$TORRC_PATH"
    echo "[+] Файл 'torrc' успешно восстановлен."
else
    echo "[!] Файл бэкапа 'torrc.bak' не найден. Пропускаем восстановление."
fi

# 5. Удаление исполняемого файла torghost
DEST_PATH="/usr/local/bin/torghost"
if [ -f "$DEST_PATH" ]; then
    echo "[*] Удаление исполняемого файла: $DEST_PATH..."
    rm -f "$DEST_PATH"
    echo "[+] Файл удален."
else
    echo "[!] Исполняемый файл '$DEST_PATH' не найден."
fi

# 6. Удаление временных файлов
echo "[*] Удаление временных файлов DNS..."
rm -f /tmp/torghost_dns_*.bak
echo "[+] Временные файлы удалены."

# 7. Инструкции по удалению зависимости
echo ""
echo "[*] Зависимость 'tor' не была удалена, так как она может использоваться другими программами."
echo "[*] Если вы хотите полностью удалить Tor, выполните команду:"
echo "  brew uninstall tor"
echo ""
echo "✅ Удаление полностью завершено!"