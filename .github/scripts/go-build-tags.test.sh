#!/usr/bin/env bash
# Tests for go_build_tags.py's cross-platform tag sets and the go_vet_darwin command that loops over
# them (bazel/go/defs.bzl).
#
# Each case writes a miniature Go module under a temporary directory and runs the real helper over
# it, so the script under test is the file CI runs. The last case runs the command go_vet_darwin
# builds, read out of the macro itself, over a module whose negated tag hides a file from one set.
#
# Run from anywhere: .github/scripts/go-build-tags.test.sh
# CI runs it as //.github/scripts:go_build_tags_test, in the pattern set test/test of
# .github/ci/configurations.json.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
repo_root=$(cd "$script_dir/../.." && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

fixture() {
  local root="$work/$1"
  if [ -e "$root" ]; then
    echo "  FAIL: the fixture name '$1' is already taken by an earlier case" >&2
    return 1
  fi
  mkdir -p "$root"
  echo "$root"
}

# Exercise the cross-platform helper's real Go listing and the Darwin vet macro's actual command.
echo "case: cross-platform tag sets include negated, legacy, Unicode and tag-only packages"
root=$(fixture tagsets)
mkdir -p "$root/.github/scripts" "$root/mod/lib" "$root/mod/only"
cp "$script_dir/go_build_tags.py" "$root/.github/scripts/"
printf 'module example.com/tagsets\n\ngo 1.21\n' > "$root/mod/go.mod"
printf 'package lib\n' > "$root/mod/lib/lib.go"
printf '//go:build probe\n\npackage lib\n\nfunc Probe() {}\n' > "$root/mod/lib/probe.go"
printf '//go:build linux\n\npackage lib\n\nfunc Linux() {}\n' > "$root/mod/lib/linux_only.go"
printf '//go:build race\n\npackage lib\n\nconst Race = true\n' > "$root/mod/lib/race_on.go"
printf '//go:build amd64.v1\n\npackage lib\n\nconst Feature = true\n' > "$root/mod/lib/feature.go"
printf '//go:build hidden\n\npackage only\n' > "$root/mod/only/only.go"
printf '//go:build probe_\xce\xb2\n\npackage lib\n\nfunc Beta() {}\n' > "$root/mod/lib/beta.go"
printf '// +build legacy,!probe\n\npackage lib\n\nfunc Legacy() {}\n' > "$root/mod/lib/legacy.go"
printf '//go:build !probe\n\npackage lib\n\nfunc NoProbe() {}\n' > "$root/mod/lib/noprobe.go"
printf '//go:build odatrace\n\npackage lib\n\nconst Hooked = true\n' > "$root/mod/lib/hooked.go"
sets=$(cd "$root" && GOWORK=off GOTOOLCHAIN=local GOPROXY=off GOFLAGS='' python3 .github/scripts/go_build_tags.py mod darwin arm64)
check "prints every application tag, then the set without probe" \
  "$(is "$sets" $'-tags=hidden,legacy,probe,probe_\xce\xb2\n-tags=hidden,legacy,probe_\xce\xb2')"
status=0
sets=$(cd "$root" && GOWORK=off GOTOOLCHAIN=local GOFLAGS=-no-such-flag python3 .github/scripts/go_build_tags.py mod darwin arm64 2>&1) || status=$?
check "a failed Go listing fails the helper" "$(is "$status" 1)"
check "the failure names the Go command" "$(contains "$sets" 'go_build_tags.py: in mod, go tool dist list ... failed')"

echo "case: tag sets read constraint headers as Go does"
printf '/* A block comment. */\n//go:build blocked\n\npackage lib\n\nfunc Blocked() {}\n' > "$root/mod/lib/blocked.go"
printf '  //go:build indented\n\npackage lib\n\nfunc Indented() {}\n' > "$root/mod/lib/indented.go"
printf '\xef\xbb\xbf//go:build marked\n\npackage lib\n\nfunc Marked() {}\n' > "$root/mod/lib/marked.go"
covered=$(GOWORK=off GOTOOLCHAIN=local GOPROXY=off GOFLAGS='' PYTHONDONTWRITEBYTECODE=1 python3 - "$script_dir" "$root/mod" <<'PY'
import sys
from pathlib import Path
sys.path.insert(0, sys.argv[1])
from go_build_tags import compiled, tag_sets
module = Path(sys.argv[2])
covered = set().union(*(compiled(module, "darwin", "arm64", tags, [module / "lib", module / "only"])
                        for tags in tag_sets(module, "darwin", "arm64")))
print(" ".join(sorted(Path(path).name for path in covered)))
PY
)
check "every file that darwin can build is covered, including all three header forms" \
  "$(is "$covered" "beta.go blocked.go indented.go legacy.go lib.go marked.go noprobe.go only.go probe.go")"

echo "case: the replacement Darwin vet command vets the file under a negated tag"
root=$(fixture vet-negated)
mkdir -p "$root/.github/scripts" "$root/deep/module"
cp "$script_dir/go_build_tags.py" "$root/.github/scripts/"
printf 'module example.com/negated\n\ngo 1.21\n' > "$root/deep/module/go.mod"
printf '//go:build feature\n\npackage module\n\nvar On = 1\n' > "$root/deep/module/on.go"
printf '//go:build !feature\n\npackage module\n\nvar _ = notDefined\n' > "$root/deep/module/off.go"
PYTHONDONTWRITEBYTECODE=1 python3 - "$repo_root/bazel/go/defs.bzl" "$root/step.sh" <<'PY'
import ast
import sys
from pathlib import Path
from types import SimpleNamespace
source = ast.parse(Path(sys.argv[1]).read_text())
function = next(node for node in source.body if isinstance(node, ast.FunctionDef) and node.name == "go_vet_darwin")
steps = []
scope = {"native": SimpleNamespace(package_name=lambda: "deep/module"), "step_test": lambda **step: steps.append(step)}
exec(compile(ast.Module(body=[function], type_ignores=[]), sys.argv[1], "exec"), scope)
scope["go_vet_darwin"]("fixture")
command = steps[0]["command"]
Path(sys.argv[2]).write_text(command[-1].replace("$$", "$"))
PY
status=0
loop=$(cd "$root/deep/module" && GOWORK=off GOTOOLCHAIN=local GOPROXY=off GOFLAGS='' bash -eo pipefail "$root/step.sh" 2>&1) || status=$?
check "the actual vet command fails on the negated file" "$(is "$status" 1)"
check "both tag sets are vetted" "$(is "$(grep -c '^Vetting for darwin with -tags=' <<<"$loop")" 2)"
check "the error names the file only the empty tag set compiles" "$(contains "$loop" 'off.go:5:9: undefined: notDefined')"

summary "go_build_tags.py's tag sets and go_vet_darwin's command"
