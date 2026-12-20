#!/usr/bin/env bash
# r4-tools-cand.sh <candidate, 40 hex>: the W2, W4 (claims, clock), W5 and W7 tools at the candidate
# against the merge base c2d56297, each tool's output kept. W3 runs from ToolsB's commands.
set -u
T=/legion/scratch/tmp/i8446
R=/legion/workspaces/cybermonklabs/legion/infra-8446
H=$1
MB=c2d5629723e750109bab17842fb8af5263079aa8
TOOLS=$T/r4ctl/i8446-controls/tools
O=$T/r4/tools-cand-${H:0:12}
mkdir -p "$O"
out=$O/summary.txt
: >"$out"
log() { echo "$(date -u +%FT%TZ) $*" | tee -a "$out"; }
lk() { flock "$T/compile.lock" env GOWORK=off GOGC=20 GOMAXPROCS=2 "$@"; }
step() { # <name> <command...>, from the tools module; its stdout and stderr go to $O/<name>.out
	local name=$1 s code
	shift
	s=$(date +%s)
	(cd "$TOOLS" && "$@") >"$O/$name.out" 2>&1
	code=$?
	log "$name exit=$code $(($(date +%s) - s))s lines=$(wc -l <"$O/$name.out")"
}
step unit lk go test -p=1 -count=1 ./w2tests ./w5edges ./w7joins ./w4mut ./w4claims ./w4clock
step w2 lk go run -p=1 ./w2tests -repo "$R" -head "$H" -spec "$T/r4/spec-v19.md"
step w5 lk go run -p=1 ./w5edges -repo "$R" -head "$H" -base "$MB"
step w7 lk go run -p=1 ./w7joins -repo "$R" -head "$H" -base "$MB"
step w4claims lk go run -p=1 ./w4claims -repo "$R" -head "$H" -base "$MB"
step w4clock lk go run -p=1 ./w4clock -repo "$R" -head "$H" -base "$MB"
log done
