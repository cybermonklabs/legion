#!/usr/bin/env bash
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)

# shellcheck source=bazel/sh/test-lib.sh
source "$script_dir/sh/test-lib.sh"

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
cd "$work"

migrations=packages/envoy/internal/dispatch/store/migrations
revision=0123456789abcdef0123456789abcdef01234567
mkdir -p "base/files/$migrations" sdk/bin proxy
printf 'create table first ();\n' >"base/files/$migrations/0001_first.up.sql"
bash "$script_dir/change-base-archive.sh" --preserve-symlinks base
printf 'base\n' >state
printf '%s\n' "$revision" >revision
: >sdk/bin/go
cat >generator <<'EOF'
#!/usr/bin/env bash
while [ "$#" -gt 0 ]; do
  case $1 in --summary-out | --coverage-out | --binding-out) printf '{}\n' >"$2" ;; esac
  shift
done
EOF
chmod +x generator
printf '%s\n' "$migrations/0001_first.up.sql" >same
printf '%s\n' "$migrations/0001_first.up.sql" "$migrations/0002_second.up.sql" >added
: >empty
printf 'no archive\n' >broken.tar

summarize() {
  if bash "$script_dir/dispatch-contract.sh" "$1" sdk/bin/go generator "$2" proxy "$3" "$4" "$5" "$6" >"$3.log" 2>&1; then
    printf '%s %s' "$(cat "$3/state")" "$([ -f "$3/summary.json" ] && echo summary || echo none)"
  else
    printf 'refused'
  fi
}

check "a change that adds no migration builds no summary of the base" \
  "$(is "$(summarize base base/files.tar unchanged state revision same)" "unchanged none")"
check "an added migration builds it" \
  "$(is "$(summarize base base/files.tar changed state revision added)" "base summary")"
check "an empty list of the head's migrations is refused" \
  "$(is "$(summarize base base/files.tar listless state revision empty)" "refused")"
check "an archive that cannot be read is refused" \
  "$(is "$(summarize base broken.tar unread state revision same)" "refused")"
check "the pinned release is always summarized" \
  "$(is "$(summarize release base/files.tar pinned - "$revision" -)" "release summary")"

reported() {
  local code=0
  printf 'the comparison\n' >log
  printf '%s' "$1" >status
  bash "$script_dir/report-status.sh" log status >report 2>&1 || code=$?
  printf '%s %s' "$code" "$(head -1 report)"
}

check "a comparison that passed passes and prints its log" "$(is "$(reported $'0\n')" "0 the comparison")"
check "a refusal fails with its status" "$(is "$(reported $'1\n')" "1 the comparison")"
check "an empty status fails" "$(is "$(reported '')" "1 the comparison")"
check "a status that is no number fails" "$(is "$(reported $'ok\n')" "2 the comparison")"

summary "dispatch-contract.sh and report-status.sh"
