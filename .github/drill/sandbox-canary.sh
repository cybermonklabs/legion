#!/usr/bin/env bash
# The drill's sandboxed canary (scratch branches only): .github/scripts/ci-leg.sh runs it in
# linux-sandbox with --test_arg=connect before the egress rules and --test_arg=deny under them.
# Its requires-network tag gives it the runner's network namespace, where the rules apply.
#
# sandbox-canary.sh connect|deny [IP PORT]: opens one TCP connection to IP:PORT (1.1.1.1:443) and
# passes when it connects (connect) or when the connection is refused (deny); a timeout or any
# other error fails both, since only the rules' REJECT refuses it.
set -euo pipefail

expect=${1:-}
address=${2:-1.1.1.1}
port=${3:-443}
case "$expect" in
  connect | deny) ;;
  *) echo "usage: sandbox-canary.sh connect|deny [IP PORT]" >&2; exit 2 ;;
esac
errors=${TEST_TMPDIR:-$(mktemp -d)}/connect.err
status=0
# shellcheck disable=SC2016 # the inner bash expands $0 and $1, the address and port after it
timeout 10 bash -c 'exec 3<>"/dev/tcp/$0/$1"' "$address" "$port" 2> "$errors" || status=$?
error=$(tr '\n' ' ' < "$errors")
result=other
if [ "$status" -eq 0 ]; then
  result=connected
elif [[ $error == *"Connection refused"* ]]; then
  result=refused
fi
echo "SANDBOX_CANARY expect=$expect address=$address port=$port result=$result exit=$status error=${error:-none}"
case "$expect:$result" in
  connect:connected | deny:refused) echo "PASS: sandbox canary $expect" ;;
  *) echo "FAIL: sandbox canary $expect, got $result"; exit 1 ;;
esac
