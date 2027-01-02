#!/bin/sh
  retry() { b=$1; what=$2; shift 2; i=1; e=$(mktemp); while :; do timeout -k 5 "$b" "$@" 2> "$e" && { cat "$e" >&2; rm -f "$e"; return 0; }; s=$?; \
  cat "$e" >&2; if [ -n "$permanent" ] && [ "$s" -ne 124 ] && [ "$s" -ne 137 ] && [ "$s" -ne 143 ] && grep -Eiq -e "$permanent" "$e" && ! grep -Eiq -e 'Transient-Failure:%20true|Hash Sum mismatch' "$e" && ! grep -F 'URI%20Failure' "$e" | grep -Eiv -e 'FailReason:%20HttpError(401|403|404|410)(%0a|$)' > /dev/null && ! grep -E '^E: ' "$e" | grep -Ev -e '^E: (Failed to fetch [^ ]+ +(401|403|404|410) |Some files failed to download|Some index files failed to download\. |The repository .* (does not have a Release file|is not signed)\.|Unable to fetch some archives, maybe run apt-get update or try with --fix-missing\?)' > /dev/null && ! grep -E '^(WARNING: fetching [^ ]+|ERROR: [^ ]+): ' "$e" | grep -Ev -e ': HTTP (401|403|404): ' > /dev/null; then rm -f "$e"; \
  echo "retry: $what: attempt $i of 5 failed with an answer no retry changes (exit $s)" >&2; return "$s"; fi; \
  echo "retry: $what: attempt $i of 5 failed" >&2; \
  [ "$i" -ge 5 ] && { echo "$what failed after $i attempts (last exit $s)" >&2; rm -f "$e"; return "$s"; }; \
  sleep "$(( 10 << (i - 1) ))"; i=$((i + 1)); done; }; \
