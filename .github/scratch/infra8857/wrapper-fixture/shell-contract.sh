#!/usr/bin/env bash
set -euo pipefail

[ "$#" -eq 3 ] && [ "$1" = once ] && [ "$2" = 'two words' ] && [ "$3" = 'literal-[*]' ] || {
  printf 'argument vector mismatch: <%s>\n' "$@" >&2
  exit 1
}
[ "${FIXTURE_ORIGINAL:-}" = 'original environment value' ]
[ "${FIXTURE_INHERITED:-}" = 'inherited environment value' ]
public_label=${TEST_TARGET#@@}
public_label=${public_label#@}
[ "$public_label" = "${FIXTURE_PUBLIC_LABEL:?}" ]
[[ :$PATH: == *":${FIXTURE_POISON_DIR:?}:"* ]]
[ "$(cat "$TEST_SRCDIR/_main/${FIXTURE_DATA_PATH:?}")" = 'declared fixture data' ]
if [ -n "${FIXTURE_PACKAGE:-}" ]; then
  [[ $PWD == */"$FIXTURE_PACKAGE" ]]
fi
for name in go bun psql; do
  case "$name" in
    go) variable=FIXTURE_GO; arguments=(version); prefix='go version go' ;;
    bun) variable=FIXTURE_BUN; arguments=(--version); prefix= ;;
    psql) variable=FIXTURE_PSQL; arguments=(--version); prefix='psql (PostgreSQL) 18' ;;
  esac
  selected=$(type -P "$name")
  declared=$TEST_SRCDIR/${!variable}
  [ "$(readlink -f "$selected")" = "$(readlink -f "$declared")" ] || {
    printf '%s selected %s instead of declared %s\n' "$name" "$selected" "$declared" >&2
    exit 1
  }
  version=$("$name" "${arguments[@]}")
  [[ -n $version && $version == "$prefix"* ]]
  printf 'declared %s selected=%s version=%s\n' "$name" "$selected" "$version"
done
real_go=$(readlink -f "$TEST_SRCDIR/$FIXTURE_GO")
[ "${GOROOT:?}" = "${real_go%/bin/go}" ]
printf 'WRAPPER_FIXTURE_SHELL_OK label=%s\n' "$TEST_TARGET"
