#!/usr/bin/env bash
set -euo pipefail
export LC_ALL=C
tmp=${TEST_TMPDIR:?}

list_checkers() {
  local tool=$1 output=$2
  "$tool" help > "$tmp/help"
  if ! awk '
    /^Registered analyzers:$/ { if (section) exit 1; section = 1; next }
    /^By default all analyzers are run\.$/ && section == 1 { section = 2; next }
    section == 1 && NF {
      if ($0 !~ /^    [[:alpha:]_][[:alnum:]_]*[[:space:]]/) exit 1
      print $1
      count++
    }
    END { if (section != 2 || !count) exit 1 }
  ' "$tmp/help" | sort > "$output"; then
    echo "Cannot read the registered analyzers from $tool help" >&2
    return 1
  fi
}

compare() {
  local tool=$1 expected=$2
  if ! "$tool" -list_analyzers | sort > "$tmp/actual"; then
    echo "Cannot list the analyzers compiled into $tool" >&2
    return 1
  fi
  diff -u --label "$expected" --label "$tool -list_analyzers" "$expected" "$tmp/actual"
}

list_checkers '@@SDK_VET@@' "$tmp/cmd-vet"
list_checkers '@@CODE_RULES@@' "$tmp/cmd-code-rules"
printf '%s\n' testmainrun pggatewalk barriercensus > "$tmp/legion-rules"
sort "$tmp/cmd-vet" "$tmp/legion-rules" > "$tmp/common"
sort "$tmp/common" "$tmp/cmd-code-rules" > "$tmp/full"

status=0
compare '@@NOGO_RACE@@' "$tmp/common" || status=1
compare '@@NOGO@@' "$tmp/full" || status=1
exit "$status"
