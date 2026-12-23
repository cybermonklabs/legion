#!/bin/sh
# A rewritten GitHub remote stops gh discovering its repository.
# Hide the cache include only from gh and its children. Remove this launcher
# when gh can identify GitHub repositories through the cache, or routing no longer rewrites them.
hide_cache_include() {
    case "${GIT_CONFIG_COUNT-0}" in
        ''|*[!0-9]*) return ;;
    esac
    # Use function-local arguments so the caller's environment stays intact.
    set -- 0 "${GIT_CONFIG_COUNT-0}"
    while [ "$1" -lt "$2" ] 2>/dev/null; do
        # Only the numeric index is interpolated into the command, not the pair's data.
        eval 'set -- "$1" "$2" "${GIT_CONFIG_KEY_'"$1"'-}" "${GIT_CONFIG_VALUE_'"$1"'-}"'
        if [ "$3" = include.path ] && [ "$4" = /etc/git-cache/routes.gitconfig ]; then
            export "GIT_CONFIG_VALUE_$1=/dev/null"
        fi
        set -- "$(($1 + 1))" "$2"
    done
}
hide_cache_include
exec /usr/local/libexec/gh-real "$@"
