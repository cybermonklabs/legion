#!/usr/bin/env bash
# Real-Go checks of the Envoy vet entry point, its protocol, and Go's own action cache.
# GO_VET_COMMAND is for this harness alone; no workflow sets it.
# Set it to 'go vet' to run the same cases against the native command as a negative control.
# GO_VET_CAPTURE_DIR optionally keeps raw traces and their command/identity/hash manifests.
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
repo_root=$(cd "$script_dir/../.." && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"
export GOWORK=off GOTOOLCHAIN=local GOPROXY=off GOFLAGS='' GOMAXPROCS=2
export GOCACHE="$work/cache"
mkdir -p "$GOCACHE"
real_go=$(type -P go)
native_vet=$(go env GOTOOLDIR)/vet
export GO_VET_REAL_NATIVE="$native_vet"
read -r -a vet_command <<< "${GO_VET_COMMAND:-$script_dir/go-vet.sh}"
native_control=false
if [ "${GO_VET_COMMAND-}" = 'go vet' ]; then native_control=true; fi
capture_dir=${GO_VET_CAPTURE_DIR-}
if [ -n "$capture_dir" ]; then
  if [[ "$capture_dir" != /* ]]; then
    echo '::error::GO_VET_CAPTURE_DIR must be absolute' >&2
    exit 1
  fi
  mkdir -p "$capture_dir"
fi

fixture() {
  root="$work/$1"
  mkdir -p "$root"
  printf 'module example.com/%s\n\ngo 1.21\n' "$1" > "$root/go.mod"
}

# The native control uses exactly the selected native tool, without the adapter.
handshake() {
  if "$native_control"; then
    "${GO_VET_NATIVE_TOOL_FOR_TEST:-$native_vet}" "$@"
  else
    GO_VET_NATIVE_TOOL="${GO_VET_NATIVE_TOOL_FOR_TEST:-$native_vet}" \
      GO_VET_ENTRY_POINT="${entry_copy:-$script_dir/go-vet.sh}" \
      "${adapter_copy:-$script_dir/go-vettool.sh}" "$@"
  fi
}

run_vet() {
  local label=$1 directory=$2
  shift 2
  local extra=()
  if "$native_control" && [ -n "${GO_VET_NATIVE_TOOL_FOR_TEST-}" ]; then
    extra=("-vettool=$GO_VET_NATIVE_TOOL_FOR_TEST")
  fi
  trace="$work/$label.trace"
  stdout="$work/$label.stdout"
  status=0
  (cd "$directory" && "${vet_command[@]}" "${extra[@]}" "$@") > "$stdout" 2> "$trace" || status=$?
  output=$(cat "$stdout" "$trace")
  if [ -n "$capture_dir" ] && [[ "$label" = same-input-* || "$label" = central-* || "$label" = tagged-* ]]; then
    local command identity native_identity
    printf -v command '%q ' env "GOWORK=$GOWORK" "GOTOOLCHAIN=$GOTOOLCHAIN" \
      "GOPROXY=$GOPROXY" "GOFLAGS=$GOFLAGS" "GOMAXPROCS=$GOMAXPROCS" "GOCACHE=$GOCACHE" \
      "${vet_command[@]}" "${extra[@]}" "$@"
    identity=$(handshake -V=full)
    native_identity=$("$native_vet" -V=full)
    python3 - "$trace" "$capture_dir" "$directory" "$command" "$identity" "$native_identity" "$status" <<'PY'
import hashlib
import json
import shlex
import shutil
import sys
from pathlib import Path
trace, dest, cwd, command, adapter, native, status = sys.argv[1:]
target = Path(dest) / Path(trace).name
shutil.copyfile(trace, target)
manifest = {"command": "cd " + shlex.quote(cwd) + " && " + command.rstrip(),
            "tool_identity": adapter, "native_identity": native,
            "trace": target.name, "sha256": hashlib.sha256(target.read_bytes()).hexdigest(),
            "exit_status": int(status)}
target.with_suffix(".json").write_text(json.dumps(manifest, indent=2) + "\n")
PY
  fi
}

# Map executions to the real vet.cfg ImportPath in go -x's trace, not to copied arguments.
count_vets() {
  python3 - "$1" "$2" <<'PY'
import json
import re
import shlex
import sys
from pathlib import Path
text = Path(sys.argv[1]).read_text()
work_line = re.search(r"^WORK=(.+)$", text, re.M)
if work_line:
    text = text.replace(work_line[1], "$WORK")
configs = {}
for match in re.finditer(r"^cat >([^\n]+/vet\.cfg) << 'EOF'[^\n]*\n(.*?)\nEOF(?:\n|$)", text, re.M | re.S):
    configs[match[1]] = json.loads(match[2])["ImportPath"]
count = 0
for line in text.splitlines():
    if not line.endswith("/vet.cfg") or line.startswith("cat >"):
        continue
    words = shlex.split(line)
    if words[-1] not in configs:
        raise SystemExit("vet execution has no traced configuration: " + line)
    count += configs[words[-1]] == sys.argv[2]
print(count)
PY
}

# Extract only function definitions, just as go-tagged-tests.test.sh does.
# The parameter object lets this exercise both the native default and the opt-in.
extract_command() {
  python3 - "$repo_root/bazel/go/defs.bzl" "$1" "$2" "$3" <<'PY'
import ast
import json
import sys
from pathlib import Path
from types import SimpleNamespace
source, platform, destination, parameters = sys.argv[1:]
body = [node for node in ast.parse(Path(source).read_text()).body if isinstance(node, ast.FunctionDef)]
steps = []
scope = {"native": SimpleNamespace(package_name=lambda: "deep/module"),
         "step_test": lambda **step: steps.append(step)}
exec(compile(ast.Module(body=body, type_ignores=[]), source, "exec"), scope)
scope["go_vet_" + platform]("fixture", **json.loads(parameters))
Path(destination).write_text(steps[0]["command"][-1].replace("$$", "$"))
PY
}

copy_fixture_tools() {
  mkdir -p "$root/.github/scripts" "$root/deep/module"
  cp "$script_dir/go_build_tags.py" "$root/.github/scripts/"
  if ! "$native_control"; then
    cp "$script_dir/go-vet.sh" "$script_dir/go-vettool.sh" "$root/.github/scripts/"
  fi
}

# Each stand-in delegates both handshakes unless the case replaces one explicitly.
standin() {
  local path=$1
  cat > "$path" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
case "${1-}" in
  -flags|-V=full) exec "$GO_VET_REAL_NATIVE" "$@" ;;
esac
SH
  cat >> "$path"
  chmod +x "$path"
}

parameters='{"reuse_tag_cache": true}'
if "$native_control"; then parameters='{}'; fi

echo 'case: tag-coverage'
fixture coverage
copy_fixture_tools
mv "$root/go.mod" "$root/deep/module/go.mod"
printf '//go:build feature\n\npackage coverage\n\nvar On = 1\n' > "$root/deep/module/on.go"
printf '//go:build !feature\n\npackage coverage\n\nvar _ = notDefined\n' > "$root/deep/module/off.go"
extract_command darwin "$root/step.sh" "$parameters"
status=0
output=$(cd "$root/deep/module" && bash -eo pipefail "$root/step.sh" 2>&1) || status=$?
check 'tag-coverage: real opt-in command rejects the negated-tag file' "$(is "$((status != 0))" 1)"
check 'tag-coverage: diagnostic names off.go' "$(contains "$output" 'off.go:5:9: undefined: notDefined')"
check 'tag-coverage: both configurations run, including the passing feature configuration' \
  "$(is "$(grep -c '^Vetting for darwin with -tags=' <<< "$output")" 2)"

echo 'case: same-input-tags'
fixture sameinputs
mkdir -p "$root/a" "$root/b"
printf 'package a\n\nconst Value = 1\n' > "$root/a/a.go"
printf 'package b\n\nimport "example.com/sameinputs/a"\n\nconst Value = a.Value\n' > "$root/b/b.go"
run_vet same-input-miss "$root" -x -tags=one ./...
check 'same-input-tags: first configuration passes' "$(is "$status" 0)"
check 'same-input-tags: first configuration executes a' "$(is "$(count_vets "$trace" example.com/sameinputs/a)" 1)"
check 'same-input-tags: first configuration executes b' "$(is "$(count_vets "$trace" example.com/sameinputs/b)" 1)"
run_vet same-input-hit "$root" -x -tags=two ./...
check 'same-input-tags: second configuration passes' "$(is "$status" 0)"
for package in a b; do
  check "same-input-tags: second configuration reuses $package" \
    "$(is "$(count_vets "$trace" "example.com/sameinputs/$package")" 0)"
done

echo 'case: central-package'
fixture centralfixture
for package in central mid leaf independent; do mkdir -p "$root/$package"; done
printf 'package central\n\nfunc Emit(format string, args ...any) {}\n' > "$root/central/central.go"
printf 'package mid\n\nimport "example.com/centralfixture/central"\n\nfunc Emit(format string, args ...any) { central.Emit(format, args...) }\n' > "$root/mid/mid.go"
printf 'package leaf\n\nimport "example.com/centralfixture/mid"\n\nfunc Use() { mid.Emit("%%d", "wrong") }\n' > "$root/leaf/leaf.go"
printf 'package independent\n\nconst Value = 1\n' > "$root/independent/independent.go"
# JSON diagnostics exit successfully and are cached by Go alongside facts, so even a finding's
# second configuration can prove zero executions while replaying the same diagnostic.
for tag in one two; do
  run_vet "central-warm-$tag" "$root" -x -json "-tags=$tag" ./...
  check "central-package: warms $tag without a printf finding" "$(is "$status" 0)"
  check "central-package: no imported printf fact before the change ($tag)" "$(is "$(contains "$output" 'format %d')" false)"
done
printf 'package central\n\nimport "fmt"\n\nfunc Emit(format string, args ...any) { fmt.Printf(format, args...) }\n' > "$root/central/central.go"
run_vet central-changed "$root" -x -json -tags=one ./...
check 'central-package: changed dependency analysis succeeds in JSON mode' "$(is "$status" 0)"
for package in central mid leaf; do
  check "central-package: changed dependency re-executes $package" \
    "$(is "$(count_vets "$trace" "example.com/centralfixture/$package")" 1)"
done
check 'central-package: independent package stays cached' \
  "$(is "$(count_vets "$trace" example.com/centralfixture/independent)" 0)"
check 'central-package: imported printf facts reach leaf through mid' "$(contains "$output" 'format %d.*string')"
run_vet central-cross-configuration "$root" -x -json -tags=two ./...
check 'central-package: cached diagnostic is still reported' "$(contains "$output" 'format %d.*string')"
for package in central mid leaf independent; do
  check "central-package: cross-configuration reuses $package" \
    "$(is "$(count_vets "$trace" "example.com/centralfixture/$package")" 0)"
done

echo 'case: tagged-diagnostic'
fixture taggedfinding
printf 'package finding\n\nconst Value = 1\n' > "$root/plain.go"
printf '//go:build feature\n\npackage finding\n\nimport "fmt"\n\nfunc Bad() { fmt.Printf("%%d", "wrong") }\n' > "$root/feature.go"
run_vet tagged-off "$root" -x -tags=other ./...
check 'tagged-diagnostic: unselected finding passes' "$(is "$status" 0)"
run_vet tagged-on "$root" -x -tags=feature ./...
check 'tagged-diagnostic: selected finding fails' "$(is "$((status != 0))" 1)"
check 'tagged-diagnostic: native diagnostic survives' "$(contains "$output" 'feature.go:7:.*fmt.Printf format %d.*string')"
check 'tagged-diagnostic: real analyzer executes' "$(is "$(count_vets "$trace" example.com/taggedfinding)" 1)"

echo 'case: real-tool-failure'
fixture toolfailure
printf 'package toolfailure\n' > "$root/main.go"
standin "$work/failing-vet" <<'SH'
echo 'stand-in vet: stdout retained'
echo 'stand-in vet: analysis refused' >&2
exit 37
SH
export GO_VET_NATIVE_TOOL_FOR_TEST="$work/failing-vet"
run_vet tool-failure "$root" ./...
check 'real-tool-failure: analysis failure is nonzero' "$(is "$((status != 0))" 1)"
check 'real-tool-failure: native stderr survives' "$(contains "$output" 'stand-in vet: analysis refused')"
status=0
handshake analysis.cfg > "$work/tool.stdout" 2> "$work/tool.stderr" || status=$?
check 'real-tool-failure: analysis preserves the exact tool exit status' "$(is "$status" 37)"
check 'real-tool-failure: analysis preserves tool stdout' "$(is "$(cat "$work/tool.stdout")" 'stand-in vet: stdout retained')"
check 'real-tool-failure: analysis preserves tool stderr' "$(is "$(cat "$work/tool.stderr")" 'stand-in vet: analysis refused')"
if ! "$native_control"; then
  export GO_VET_NATIVE_TOOL_FOR_TEST="$work/absent-native"
  run_vet missing-tool "$root" ./...
  check 'real-tool-failure: missing native executable fails clearly' \
    "$(is "$((status != 0))" 1)"
  check 'real-tool-failure: missing native executable emits an error annotation' \
    "$(contains "$output" '::error::go-vet: native vet tool is missing or not executable:')"
  printf '#!/usr/bin/env bash\n' > "$work/nonexecutable-native"
  export GO_VET_NATIVE_TOOL_FOR_TEST="$work/nonexecutable-native"
  run_vet nonexecutable-tool "$root" ./...
  check 'real-tool-failure: nonexecutable native tool fails' "$(is "$((status != 0))" 1)"
fi
unset GO_VET_NATIVE_TOOL_FOR_TEST

echo 'case: interrupted-command'
fixture interrupted
printf 'package interrupted\n\nimport "fmt"\n\nfunc Bad() { fmt.Printf("%%d", "wrong") }\n' > "$root/main.go"
standin "$work/blocking-vet" <<'SH'
exec python3 -c 'import os, signal; from pathlib import Path; Path(os.environ["GO_VET_READY"]).write_text(str(os.getpid())); signal.pause()'
SH
export GO_VET_NATIVE_TOOL_FOR_TEST="$work/blocking-vet" GO_VET_READY="$work/analysis-ready"
extra=()
if "$native_control"; then extra=("-vettool=$GO_VET_NATIVE_TOOL_FOR_TEST"); fi
interruption=$(python3 - "$root" "$work/interrupted.trace" "${vet_command[@]}" "${extra[@]}" ./... <<'PY'
import json
import os
import signal
import subprocess
import sys
import time
from pathlib import Path
cwd, trace, *command = sys.argv[1:]
ready = Path(os.environ["GO_VET_READY"])
with open(trace, "w") as log:
    process = subprocess.Popen(command, cwd=cwd, stdout=log, stderr=log, start_new_session=True)
    reached = False
    same_group = False
    try:
        deadline = time.monotonic() + 60
        while process.poll() is None and time.monotonic() < deadline:
            if ready.exists():
                reached = True
                same_group = os.getpgid(int(ready.read_text())) == process.pid
                break
            time.sleep(0.02)
    finally:
        if process.poll() is None:
            os.killpg(process.pid, signal.SIGKILL)
        status = process.wait(timeout=30)
print(json.dumps({"ready": reached, "same_group": same_group, "nonzero": status != 0}, sort_keys=True))
PY
)
check 'interrupted-command: kills the Go process group during real analysis' \
  "$(is "$interruption" '{"nonzero": true, "ready": true, "same_group": true}')"
unset GO_VET_NATIVE_TOOL_FOR_TEST GO_VET_READY
run_vet interrupted-following "$root" ./...
check 'interrupted-command: following native analysis fails' "$(is "$((status != 0))" 1)"
check 'interrupted-command: killed analysis cached no pass' "$(contains "$output" 'fmt.Printf format %d.*string')"

echo 'case: flags-protocol'
"$native_vet" -flags > "$work/native-flags.json"
handshake -flags > "$work/adapter-flags.json"
comparison=$(python3 - "$work/native-flags.json" "$work/adapter-flags.json" <<'PY'
import json
import sys
from pathlib import Path
native, adapter = [json.loads(Path(path).read_text()) for path in sys.argv[1:]]
shim = {"Name": "tags", "Bool": False, "Usage": "no effect (deprecated)"}
print(str(sum(entry == shim for entry in native) == 1 and adapter == [entry for entry in native if entry != shim]).lower())
PY
)
check 'flags-protocol: omits exactly the pinned no-effect tags entry' "$comparison"
# This tool gives tags meaningful metadata and records the value the Go driver really forwards.
cat > "$work/meaningful-vet" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
if [ "${1-}" = -flags ]; then
  "$GO_VET_REAL_NATIVE" -flags | python3 -c 'import json,sys; entries=json.load(sys.stdin); [entry.update(Usage="meaningful tags") for entry in entries if entry["Name"] == "tags"]; print(json.dumps(entries))'
  exit
fi
if [ "${1-}" = -V=full ]; then exec "$GO_VET_REAL_NATIVE" "$@"; fi
printf '%s\n' "$@" > "$GO_VET_RECEIVED"
exec "$GO_VET_REAL_NATIVE" "$@"
SH
chmod +x "$work/meaningful-vet"
export GO_VET_NATIVE_TOOL_FOR_TEST="$work/meaningful-vet" GO_VET_RECEIVED="$work/received"
"$GO_VET_NATIVE_TOOL_FOR_TEST" -flags > "$work/meaningful-native.json"
handshake -flags > "$work/meaningful-adapter.json"
check 'flags-protocol: meaningful tags metadata and every other entry survive' \
  "$(python3 -c 'import json,sys; print(str(json.load(open(sys.argv[1])) == json.load(open(sys.argv[2]))).lower())' "$work/meaningful-native.json" "$work/meaningful-adapter.json")"
fixture meaningfulflags
printf 'package meaningfulflags\n' > "$root/main.go"
run_vet meaningful-tags "$root" -tags=x ./...
check 'flags-protocol: meaningful tags tool passes' "$(is "$status" 0)"
check 'flags-protocol: Go forwards the meaningful tags value to analysis' "$(contains "$(cat "$GO_VET_RECEIVED")" '^-tags=x$')"
for malformed in not-json missing-fields wrong-types non-array; do
  cat > "$work/malformed-vet" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
if [ "${1-}" = -flags ]; then printf '%s\n' "$GO_VET_MALFORMED"; exit; fi
exec "$GO_VET_REAL_NATIVE" "$@"
SH
  chmod +x "$work/malformed-vet"
  case "$malformed" in
    not-json) export GO_VET_MALFORMED='not JSON' ;;
    missing-fields) export GO_VET_MALFORMED='[{"Name":"tags"}]' ;;
    wrong-types) export GO_VET_MALFORMED='[{"Name":"tags","Bool":"false","Usage":"no effect (deprecated)"}]' ;;
    non-array) export GO_VET_MALFORMED='null' ;;
  esac
  export GO_VET_NATIVE_TOOL_FOR_TEST="$work/malformed-vet"
  run_vet "malformed-$malformed" "$root" ./...
  check "flags-protocol: rejects $malformed" "$(is "$((status != 0))" 1)"
done
unset GO_VET_NATIVE_TOOL_FOR_TEST GO_VET_RECEIVED GO_VET_MALFORMED

echo 'case: tool-identity'
fixture toolidentity
printf 'package toolidentity\n' > "$root/main.go"
standin "$work/identity-vet" <<'SH'
exec "$GO_VET_REAL_NATIVE" "$@"
SH
export GO_VET_NATIVE_TOOL_FOR_TEST="$work/identity-vet"
before=$(handshake -V=full)
run_vet tool-identity-first "$root" -x ./...
check 'tool-identity: initial native stand-in passes' "$(is "$status" 0)"
run_vet tool-identity-hit "$root" -x ./...
check 'tool-identity: unchanged executable uses Go cache' "$(is "$(count_vets "$trace" example.com/toolidentity)" 0)"
printf '\n# Different executable bytes, identical behavior.\n' >> "$GO_VET_NATIVE_TOOL_FOR_TEST"
after=$(handshake -V=full)
check 'tool-identity: native bytes change the identity' "$([ "$before" != "$after" ] && echo true || echo false)"
run_vet tool-identity-changed "$root" -x ./...
check 'tool-identity: native bytes invalidate Go vet cache' "$(is "$(count_vets "$trace" example.com/toolidentity)" 1)"
fixture customtoolidentity
printf 'package customtoolidentity\n' > "$root/main.go"
cat > "$work/custom-version-vet" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
if [ "${1-}" = -V=full ]; then echo 'vet version go1.27.3-custom'; exit; fi
exec "$GO_VET_REAL_NATIVE" "$@"
SH
chmod +x "$work/custom-version-vet"
export GO_VET_NATIVE_TOOL_FOR_TEST="$work/custom-version-vet"
before=$(handshake -V=full)
check 'tool-identity: custom release version is preserved' "$(contains "$before" '^vet version go1.27.3-custom')"
run_vet custom-version-first "$root" -x ./...
check 'tool-identity: Go accepts custom release identity' "$(is "$status" 0)"
check 'tool-identity: custom release executes real analysis' "$(is "$(count_vets "$trace" example.com/customtoolidentity)" 1)"
run_vet custom-version-hit "$root" -x ./...
check 'tool-identity: unchanged custom release tool uses Go cache' "$(is "$(count_vets "$trace" example.com/customtoolidentity)" 0)"
printf '\n# Different custom executable bytes, identical behavior.\n' >> "$GO_VET_NATIVE_TOOL_FOR_TEST"
after=$(handshake -V=full)
check 'tool-identity: custom release tool bytes change identity' "$([ "$before" != "$after" ] && echo true || echo false)"
run_vet custom-version-changed "$root" -x ./...
check 'tool-identity: changed custom release tool still passes' "$(is "$status" 0)"
check 'tool-identity: custom release tool bytes invalidate Go cache' "$(is "$(count_vets "$trace" example.com/customtoolidentity)" 1)"
unset GO_VET_NATIVE_TOOL_FOR_TEST

echo 'case: adapter-identity'
if ! "$native_control"; then
  fixture adapteridentity
  printf 'package adapteridentity\n' > "$root/main.go"
  mkdir -p "$work/copied-tools"
  cp "$script_dir/go-vet.sh" "$script_dir/go-vettool.sh" "$work/copied-tools/"
  entry_copy="$work/copied-tools/go-vet.sh"
  adapter_copy="$work/copied-tools/go-vettool.sh"
  original_command=("${vet_command[@]}")
  vet_command=("$entry_copy")
  before=$(handshake -V=full)
  run_vet adapter-initial "$root" -x ./...
  check 'adapter-identity: initial copied entry point passes' "$(is "$status" 0)"
  for component in "$adapter_copy" "$entry_copy"; do
    run_vet adapter-hit "$root" -x ./...
    check "adapter-identity: unchanged $(basename "$component") stays cached" "$(is "$(count_vets "$trace" example.com/adapteridentity)" 0)"
    printf '\n# Changed identity bytes.\n' >> "$component"
    after=$(handshake -V=full)
    check "adapter-identity: $(basename "$component") bytes change identity" "$(is "$([ "$before" != "$after" ] && echo true || echo false)" true)"
    run_vet adapter-changed "$root" -x ./...
    check "adapter-identity: $(basename "$component") bytes invalidate Go cache" "$(is "$(count_vets "$trace" example.com/adapteridentity)" 1)"
    before=$after
  done
  cat > "$work/devel-vet" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
if [ "${1-}" = -V=full ]; then echo 'vet version devel go1.28-test buildID=a/b'; exit; fi
exec "$GO_VET_REAL_NATIVE" "$@"
SH
  chmod +x "$work/devel-vet"
  export GO_VET_NATIVE_TOOL_FOR_TEST="$work/devel-vet"
  before=$(handshake -V=full)
  check 'adapter-identity: devel identity keeps a final buildID content hash' "$(contains "$before" 'buildID=[^ ]*/[0-9a-f]\{64\}$')"
  run_vet adapter-devel-first "$root" -x ./...
  check 'adapter-identity: Go accepts devel identity' "$(is "$status" 0)"
  printf '\n# Changed devel adapter identity bytes.\n' >> "$adapter_copy"
  after=$(handshake -V=full)
  check 'adapter-identity: devel content id changes with adapter bytes' "$(is "$([ "$before" != "$after" ] && echo true || echo false)" true)"
  run_vet adapter-devel-changed "$root" -x ./...
  check 'adapter-identity: changed devel content id invalidates Go cache' "$(is "$(count_vets "$trace" example.com/adapteridentity)" 1)"
  cat > "$work/invalid-version-vet" <<'SH'
#!/usr/bin/env bash
if [ "${1-}" = -V=full ]; then echo 'not a vet identity'; exit; fi
exec "$GO_VET_REAL_NATIVE" "$@"
SH
  chmod +x "$work/invalid-version-vet"
  export GO_VET_NATIVE_TOOL_FOR_TEST="$work/invalid-version-vet"
  run_vet invalid-version "$root" ./...
  check 'adapter-identity: malformed native identity fails' "$(is "$((status != 0))" 1)"
  vet_command=("${original_command[@]}")
  unset GO_VET_NATIVE_TOOL_FOR_TEST entry_copy adapter_copy
fi

echo 'case: inventory'
fixture inventory
copy_fixture_tools
mv "$root/go.mod" "$root/deep/module/go.mod"
mkdir -p "$root/deep/module/lib" "$root/deep/module/only" "$work/recording-bin"
printf 'package lib\n' > "$root/deep/module/lib/plain.go"
printf '//go:build feature\n\npackage lib\n\nconst On = 1\n' > "$root/deep/module/lib/on.go"
printf '//go:build !feature\n\npackage lib\n\nconst Off = 1\n' > "$root/deep/module/lib/off.go"
printf '//go:build race && !feature\n\npackage lib\n\nconst Race = 1\n' > "$root/deep/module/lib/race_on.go"
printf '//go:build hidden\n\npackage only\n' > "$root/deep/module/only/only.go"
cat > "$work/recording-bin/go" <<'PY'
#!/usr/bin/env python3
import json
import os
import sys
if sys.argv[1:2] != ["vet"]:
    os.execv(os.environ["VET_TEST_REAL_GO"], [os.environ["VET_TEST_REAL_GO"], *sys.argv[1:]])
args = [arg for arg in sys.argv[2:] if not arg.startswith("-vettool=")]
with open(os.environ["VET_TEST_RECORD"], "a") as log:
    log.write(json.dumps({"GOOS": os.environ.get("GOOS"), "GOARCH": os.environ.get("GOARCH"),
                          "CGO_ENABLED": os.environ.get("CGO_ENABLED"), "args": args,
                          "adapter": any(arg.startswith("-vettool=/") and arg.endswith("/go-vettool.sh")
                                         for arg in sys.argv[2:])}) + "\n")
PY
chmod +x "$work/recording-bin/go"
export VET_TEST_REAL_GO="$real_go" VET_TEST_RECORD="$work/inventory.jsonl"
: > "$VET_TEST_RECORD"
# The darwin vet alone opts into the adapter; the linux vet's wiring is a later change's.
for platform in darwin; do
  extract_command "$platform" "$root/$platform.sh" "$parameters"
  status=0
  output=$(cd "$root/deep/module" && PATH="$work/recording-bin:$PATH" CGO_ENABLED=0 bash -eo pipefail "$root/$platform.sh" 2>&1) || status=$?
  if [ "$status" -ne 0 ]; then printf '%s\n' "$output" >&2; fi
  check "inventory: actual $platform command completes" "$(is "$status" 0)"
done
inventory=$(python3 - "$root" "$native_control" <<'PY'
import collections
import json
import os
import subprocess
import sys
from pathlib import Path
root = Path(sys.argv[1])
module = root / "deep/module"
helper = root / ".github/scripts/go_build_tags.py"
expected = []
flags = subprocess.check_output([sys.executable, str(helper), ".", "darwin", "arm64"], cwd=module, text=True).splitlines()
for flag in flags:
    expected.append(("darwin", "arm64", "0", (flag, "./...")))
records = [json.loads(line) for line in Path(os.environ["VET_TEST_RECORD"]).read_text().splitlines()]
actual = [(row["GOOS"], row["GOARCH"], row["CGO_ENABLED"], tuple(row["args"])) for row in records]
adapter_matches = all(row["adapter"] == (sys.argv[2] == "false") for row in records)
if not adapter_matches:
    print("recorded vet did not use the selected native/adapter entry point")
want, got = collections.Counter(expected), collections.Counter(actual)
for item in want:
    if got[item] != want[item]:
        print(f"missing or repeated configuration {item!r}: expected {want[item]}, got {got[item]}")
for item in got - want:
    print(f"unexpected configuration {item!r}: {got[item]}")
if actual != expected and want == got:
    print("configuration order differs from helper enumeration")
if actual == expected and adapter_matches:
    print("all configurations vetted exactly once in helper order")
PY
)
check "inventory: $inventory" "$(is "$inventory" 'all configurations vetted exactly once in helper order')"
unset VET_TEST_REAL_GO VET_TEST_RECORD

summary 'go-vet.sh and native Go vet cache'
