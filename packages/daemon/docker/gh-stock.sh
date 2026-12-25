#!/bin/sh
hide_cache_include() {
    case "${GIT_CONFIG_COUNT-0}" in
        ''|*[!0-9]*) return ;;
    esac
    set -- 0 "${GIT_CONFIG_COUNT-0}"
    while [ "$1" -lt "$2" ] 2>/dev/null; do
        eval 'set -- "$1" "$2" "${GIT_CONFIG_KEY_'"$1"'-}" "${GIT_CONFIG_VALUE_'"$1"'-}"'
        if [ "$3" = include.path ] && [ "$4" = /etc/git-cache/routes.gitconfig ]; then
            export "GIT_CONFIG_VALUE_$1=/dev/null"
        fi
        set -- "$(($1 + 1))" "$2"
    done
}
hide_cache_include
exec /opt/legion/bin/legion gh-gate --real /usr/local/libexec/gh-real -- "$@"
