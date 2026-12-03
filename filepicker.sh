#!/bin/sh
# Обёртка для filepicker.
#
# Проверяет, что все разделяемые библиотеки, нужные бинарнику
# (в первую очередь libayatana-appindicator3.so.1), реально резолвятся
# загрузчиком — через ldd, а не через ldconfig.
# Дополнительно проверяет наличие zenity/qarma.
#
# Если чего-то нет — печатает инструкцию в logs.log, stderr
# и, если есть чем, показывает GTK-окно. Бинарник не запускается.

cd "$(dirname "$0")" || exit 1

BIN="./filepicker.bin"

# ---------- Поиск ldd ----------

find_ldd() {
    for p in ldd /usr/bin/ldd; do
        if command -v "$p" >/dev/null 2>&1; then
            echo "$p"
            return 0
        fi
    done
    return 1
}

# Возвращает список отсутствующих .so (по одному на строку).
# Использует ldd, который резолвит зависимости так же, как это делает
# загрузчик при реальном запуске.
missing_libs() {
    LDD="$(find_ldd)"
    if [ -z "$LDD" ]; then
        # Fallback: если ldd нет, проверяем файлы напрямую.
        for lib in libayatana-appindicator3.so.1 libappindicator3.so.1; do
            ok=""
            for d in \
                /usr/lib/x86_64-linux-gnu \
                /usr/lib/aarch64-linux-gnu \
                /usr/lib \
                /usr/lib64 \
                /lib/x86_64-linux-gnu \
                /lib64
            do
                if [ -e "$d/$lib" ]; then
                    ok="yes"
                    break
                fi
            done
            [ -z "$ok" ] && echo "$lib"
        done
        return
    fi

    # ldd печатает строки вида "libfoo.so.1 => not found".
    "$LDD" "$BIN" 2>&1 | awk '/not found/ {print $1}' | sort -u
}

have_zenity() {
    command -v zenity >/dev/null 2>&1 && return 0
    command -v qarma  >/dev/null 2>&1 && return 0
    return 1
}

# Инструкция по установке для известных библиотек.
lib_hint() {
    case "$1" in
        libayatana-appindicator3.so.1|libappindicator3.so.1)
            cat <<EOF
  $1
    Назначение: системный трей.

    Debian / Ubuntu / Astra Linux:
        sudo apt install --reinstall libayatana-appindicator3-1
        sudo ldconfig

    Fedora / RHEL 9+:
        sudo dnf install libayatana-appindicator-gtk3

    Arch Linux / Manjaro:
        sudo pacman -S libayatana-appindicator

    openSUSE:
        sudo zypper install libayatana-appindicator3-1
EOF
            ;;
        libgtk-3.so.0|libgdk-3.so.0)
            cat <<EOF
  $1
    Назначение: GTK3 (нужен systray и zenity).

    Debian / Ubuntu / Astra Linux:
        sudo apt install --reinstall libgtk-3-0
        sudo ldconfig
EOF
            ;;
        *)
            cat <<EOF
  $1
    Библиотека отсутствует. Найдите пакет командой:

        apt-file search $1
    или
        sudo apt install apt-file && sudo apt-file update
        apt-file search $1
EOF
            ;;
    esac
}

# ---------- Основная логика ----------

MISSING_LIBS="$(missing_libs)"

MISSING_ZENITY=""
if ! have_zenity; then
    MISSING_ZENITY="yes"
fi

if [ -n "$MISSING_LIBS" ] || [ -n "$MISSING_ZENITY" ]; then
    MSG="ОШИБКА: не все зависимости установлены.

Не хватает следующих компонентов:

"

    if [ -n "$MISSING_LIBS" ]; then
        MSG="${MSG}Отсутствуют разделяемые библиотеки:
"
        for lib in $MISSING_LIBS; do
            MSG="${MSG}$(lib_hint "$lib")

"
        done
    fi

    if [ -n "$MISSING_ZENITY" ]; then
        MSG="${MSG}  zenity (или qarma)
    Назначение: диалоги выбора файла и настройки.

    Debian / Ubuntu / Astra Linux:
        sudo apt install zenity

    Fedora:
        sudo dnf install zenity

    Arch Linux / Manjaro:
        sudo pacman -S zenity

    openSUSE:
        sudo zypper install zenity

"
    fi

    MSG="${MSG}После установки перезапустите приложение.
"

    # 1. Лог
    printf '%s\n' "$MSG" >> logs.log

    # 2. stderr
    printf '%s\n' "$MSG" >&2

    # 3. GTK-окно, если есть чем показать. UTF-8 локаль обязательна,
    #    иначе кириллица превращается в «Ð'ÐÐ˜ÐœÐÐÐ˜Ð•».
    export LANG=C.UTF-8
    export LC_ALL=C.UTF-8
    export LC_CTYPE=C.UTF-8

    if command -v yad >/dev/null 2>&1; then
        yad --text="$MSG" --title="Менеджер загрузок Биплана" \
            --button=OK:0 --width=620 --wrap
    elif command -v kdialog >/dev/null 2>&1; then
        kdialog --title "Менеджер загрузок Биплана" --msgbox "$MSG"
    elif command -v zenity >/dev/null 2>&1; then
        zenity --info --title="Менеджер загрузок Биплана" --text="$MSG" --width=620
    elif command -v xmessage >/dev/null 2>&1; then
        xmessage -center -title "Менеджер загрузок Биплана" "$MSG"
    fi

    exit 1
fi

exec "$BIN" "$@"
