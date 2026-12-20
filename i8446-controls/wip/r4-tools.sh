#!/usr/bin/env bash
# Round 4: the W2, W4, W5 and W7 tools' unit tests and their small cases at 3bd920b6, with each
# tool's wrong-input run. W3 is checked once its source is final.
set -u
T=/legion/scratch/tmp/i8446
R=/legion/workspaces/cybermonklabs/legion/infra-8446
H=3bd920b6ae84f565708dcfc68ed80822b90c9d49
MB=055ea8883d68512432aa89faf5919e96b39781fa
TOOLS=$T/r4ctl/i8446-controls/tools
D=$T/r4ctl/i8446-controls/data
O=$T/r4/tools-out; mkdir -p "$O" "$D"
out=$T/r4-tools-summary.txt; : > "$out"
log() { echo "$(date -u +%FT%TZ) $*" | tee -a "$out"; }
lk() { flock "$T/compile.lock" env GOWORK=off GOGC=20 GOMAXPROCS=2 "$@"; }
step() { # <name> <command...>, from the tools module; its stdout and stderr go to $O/<name>.out
	local name=$1 s code; shift; s=$(date +%s)
	(cd "$TOOLS" && "$@") > "$O/$name.out" 2>&1; code=$?
	log "$name exit=$code $(( $(date +%s) - s ))s lines=$(wc -l < "$O/$name.out")"
}
cd "$TOOLS" || exit 2
gofmt -w w2tests w5edges w7joins w4mut w4claims w4clock
log "gofmt after -w: [$(gofmt -l w2tests w5edges w7joins w4mut w4claims w4clock | tr '\n' ' ')]"
step vet lk go vet -p=1 ./internal/gitobj ./w2tests ./w5edges ./w7joins ./w4mut ./w4claims ./w4clock
step unit lk go test -p=1 -count=1 ./w2tests ./w5edges ./w7joins ./w4mut ./w4claims ./w4clock

step w2-head lk go run -p=1 ./w2tests -repo "$R" -head "$H" -spec "$T/r4/spec-v19.md"
step w2-wrong-5701 lk go run -p=1 ./w2tests -repo "$R" -head 940ad3a2b1fb -spec "$T/r4/spec-v19.md"
step w5-head lk go run -p=1 ./w5edges -repo "$R" -head "$H" -base "$MB"
step w5-wrong-base-is-head lk go run -p=1 ./w5edges -repo "$R" -head "$H" -base "$H"
step w7-head lk go run -p=1 ./w7joins -repo "$R" -head "$H" -base "$MB"
step w7-wrong-base-is-head lk go run -p=1 ./w7joins -repo "$R" -head "$H" -base "$H"
step w4claims-head lk go run -p=1 ./w4claims -repo "$R" -head "$H" -base "$MB"
step w4clock-head lk go run -p=1 ./w4clock -repo "$R" -head "$H" -base "$MB"
step w4mut-build lk go build -p=1 -o "$T/r4-w4mut" ./w4mut
step w4mut-generate "$T/r4-w4mut" -repo "$R" -head "$H" -out .. -tree /legion/scratch/tmp/i8446-r4-bus
log done
