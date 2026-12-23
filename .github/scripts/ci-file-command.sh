#!/bin/sh
# A file command outlives the step's log block. Env values need a delimiter;
# PATH has no delimited form, so a path must occupy exactly one line.

_ci_file_env_record() (
    case $1 in
        '' | [!abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ_]* | *[!abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ_0123456789]*)
            echo 'ci-file-command: invalid variable name (expected [A-Za-z_][A-Za-z_0-9]*, no line break)' >&2
            return 1 ;;
    esac
    hex=$(od -An -N16 -tx1 /dev/urandom) || {
        echo 'ci-file-command: could not read delimiter entropy from /dev/urandom' >&2
        return 1
    }
    hex=$(printf '%s' "$hex" | tr -d ' \n') || return 1
    case $hex in
        *[!0123456789abcdef]*) echo 'ci-file-command: invalid random delimiter from /dev/urandom' >&2; return 1 ;;
    esac
    if [ "${#hex}" -ne 32 ]; then
        echo 'ci-file-command: could not read 16 bytes from /dev/urandom for delimiter' >&2
        return 1
    fi
    delimiter=ghadelimiter_$hex
    case $2 in
        *"$delimiter"*) echo 'ci-file-command: value contains its delimiter' >&2; return 1 ;;
    esac
    printf '%s<<%s\n%s\n%s\n' "$1" "$delimiter" "$2" "$delimiter"
)

ci_file_env() (
    if [ "$#" -ne 2 ]; then
        echo 'ci-file-command: ci_file_env takes a variable name and value' >&2
        return 1
    fi
    if [ -z "${GITHUB_ENV:-}" ]; then
        echo 'ci-file-command: GITHUB_ENV is unset or empty' >&2
        return 1
    fi
    record=$(_ci_file_env_record "$1" "$2") || return 1
    printf '%s\n' "$record" >> "$GITHUB_ENV"
)

ci_file_path() (
    if [ "$#" -ne 1 ]; then
        echo 'ci-file-command: ci_file_path takes one path' >&2
        return 1
    fi
    if [ -z "${GITHUB_PATH:-}" ]; then
        echo 'ci-file-command: GITHUB_PATH is unset or empty' >&2
        return 1
    fi
    cr=$(printf '\r')
    case $1 in
        *'
'* | *"$cr"*) echo 'ci-file-command: path contains a line break' >&2; return 1 ;;
    esac
    printf '%s\n' "$1" >> "$GITHUB_PATH"
)

# A program's NAME=value output has already lost value boundaries. Admit the
# complete expected set exactly once before returning any line to its caller.
ci_file_command_read() (
    if [ "$#" -eq 0 ]; then
        echo 'ci-file-command: expected variable names are required' >&2
        return 1
    fi
    expected=" $* "
    seen=' '
    output=
    cr=$(printf '\r')
    while IFS= read -r line || [ -n "$line" ]; do
        case $line in
            *=*) name=${line%%=*} ;;
            *) echo 'ci-file-command: program line is not NAME=value' >&2; return 1 ;;
        esac
        case $name in
            '' | *[!abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ_0123456789]*)
                echo 'ci-file-command: invalid program variable name' >&2; return 1 ;;
        esac
        case $expected in
            *" $name "*) ;;
            *) echo "ci-file-command: unknown program variable $name" >&2; return 1 ;;
        esac
        case $seen in
            *" $name "*) echo "ci-file-command: duplicate program variable $name" >&2; return 1 ;;
        esac
        case $line in
            *"$cr"*) echo 'ci-file-command: program value contains a line break' >&2; return 1 ;;
        esac
        seen="$seen$name "
        output="$output$line
"
    done
    for name do
        case $seen in
            *" $name "*) ;;
            *) echo "ci-file-command: missing program variable $name" >&2; return 1 ;;
        esac
    done
    printf '%s' "$output"
)

ci_file_env_lines() (
    if [ -z "${GITHUB_ENV:-}" ]; then
        echo 'ci-file-command: GITHUB_ENV is unset or empty' >&2
        return 1
    fi
    lines=$(ci_file_command_read "$@") || return 1
    records=
    while IFS= read -r line; do
        record=$(_ci_file_env_record "${line%%=*}" "${line#*=}") || return 1
        records="$records$record
"
    done <<EOF
$lines
EOF
    printf '%s' "$records" >> "$GITHUB_ENV"
)
