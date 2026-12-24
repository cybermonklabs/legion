#!/usr/bin/env bash
# Tests for go_build_tags.py's cross-platform tag sets, the vet commands of bazel/go/defs.bzl's
# go_vet_darwin and go_code_rules_vet, and the local code-rule vet's cache key.
#
# Each case runs the real helper or vet command over a miniature module.
#
# Run from anywhere: .github/scripts/go-build-tags.test.sh
# CI runs it as //.github/scripts:go_build_tags_test, in a test leg of ci.yaml.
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
sets=$(cd "$root" && GOPROXY=off python3 .github/scripts/go_build_tags.py mod darwin arm64)
check "prints every application tag, then the set without probe" \
  "$(is "$sets" $'-tags=hidden,legacy,probe,probe_\xce\xb2\n-tags=hidden,legacy,probe_\xce\xb2')"
mkdir -p "$work/refusing-go"
cat > "$work/refusing-go/go" <<'GO'
#!/usr/bin/env bash
echo 'stand-in go: refusing the listing' >&2
exit 2
GO
chmod +x "$work/refusing-go/go"
status=0
sets=$(cd "$root" && PATH="$work/refusing-go:$PATH" python3 .github/scripts/go_build_tags.py mod darwin arm64 2>&1) || status=$?
check "a failed Go listing fails the helper" "$(is "$status" 1)"
check "the failure names the Go command and exit code" "$(contains "$sets" 'go_build_tags.py: in mod, go tool dist list ... exited 2; its standard error is above')"
check "the failure keeps Go's standard error" "$(contains "$sets" 'stand-in go: refusing the listing')"

echo "case: tag sets read constraint headers as Go does"
printf '/* A block comment. */\n//go:build blocked\n\npackage lib\n\nfunc Blocked() {}\n' > "$root/mod/lib/blocked.go"
printf '  //go:build indented\n\npackage lib\n\nfunc Indented() {}\n' > "$root/mod/lib/indented.go"
printf '\xef\xbb\xbf//go:build marked\n\npackage lib\n\nfunc Marked() {}\n' > "$root/mod/lib/marked.go"
covered=$(GOPROXY=off PYTHONDONTWRITEBYTECODE=1 python3 - "$script_dir" "$root/mod" <<'PY'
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

echo "case: the first set leaves out a tag the module names only as !tag"
root=$(fixture widest-first)
mkdir -p "$root/.github/scripts" "$root/mod"
cp "$script_dir/go_build_tags.py" "$root/.github/scripts/"
printf 'module example.com/widest\n\ngo 1.21\n' > "$root/mod/go.mod"
printf 'package mod\n' > "$root/mod/mod.go"
printf '//go:build !no_a\n\npackage mod\n\nfunc A() {}\n' > "$root/mod/a.go"
printf '//go:build x\n\npackage mod\n' > "$root/mod/x.go"
printf '//go:build !x\n\npackage mod\n' > "$root/mod/notx.go"
sets=$(cd "$root" && GOPROXY=off python3 .github/scripts/go_build_tags.py mod darwin arm64)
check "no_a is in no set, so a.go needs no set of its own" "$(is "$sets" $'-tags=x\n-tags=')"
printf '//go:build !(!t || !w)\n\npackage mod\n' > "$root/mod/t.go"
sets=$(cd "$root" && GOPROXY=off python3 .github/scripts/go_build_tags.py mod darwin arm64)
check "t and w, each written after a !, stay in the first set, since go list shows that leaving either out loses t.go" \
  "$(is "$sets" $'-tags=t,w,x\n-tags=t,w')"

echo "case: files that need different tags left out share one set where one set builds them all"
root=$(fixture folded)
mkdir -p "$root/.github/scripts" "$root/mod/lib" "$root/mod/user"
cp "$script_dir/go_build_tags.py" "$root/.github/scripts/"
printf 'module example.com/folded\n\ngo 1.21\n' > "$root/mod/go.mod"
printf 'package lib\n' > "$root/mod/lib/lib.go"
printf '//go:build !no_a\n\npackage lib\n\nfunc A() {}\n' > "$root/mod/lib/a.go"
printf '//go:build no_a\n\npackage lib\n' > "$root/mod/lib/a_on.go"
printf '//go:build !no_b\n\npackage lib\n\nfunc B() {}\n' > "$root/mod/lib/b.go"
printf '//go:build no_b\n\npackage lib\n' > "$root/mod/lib/b_on.go"
printf '//go:build !no_c\n\npackage user\n\nfunc C() {}\n' > "$root/mod/user/c.go"
printf '//go:build no_c\n\npackage user\n' > "$root/mod/user/c_on.go"
sets=$(cd "$root" && GOPROXY=off python3 .github/scripts/go_build_tags.py mod darwin arm64)
check "one set past the first leaves out every tag a file needs left out" \
  "$(is "$sets" $'-tags=no_a,no_b,no_c\n-tags=')"

echo "case: a file whose choice would drop a file only a later set builds adds a set of its own"
root=$(fixture unfolded)
mkdir -p "$root/.github/scripts" "$root/mod"
cp "$script_dir/go_build_tags.py" "$root/.github/scripts/"
printf 'module example.com/unfolded\n\ngo 1.21\n' > "$root/mod/go.mod"
printf 'package mod\n' > "$root/mod/mod.go"
printf '//go:build !a\n\npackage mod\n\nfunc NotA() {}\n' > "$root/mod/x.go"
printf '//go:build a && !b\n\npackage mod\n\nfunc ANotB() {}\n' > "$root/mod/y.go"
printf '//go:build b\n\npackage mod\n' > "$root/mod/z.go"
sets=$(cd "$root" && GOPROXY=off python3 .github/scripts/go_build_tags.py mod darwin arm64)
check "the set without a keeps x.go, and y.go takes a set with a and without b" \
  "$(is "$sets" $'-tags=a,b\n-tags=b\n-tags=a')"

echo "case: folding tries a later satisfying choice when the first would lose coverage"
root=$(fixture alternate-fold)
mkdir -p "$root/.github/scripts" "$root/mod"
cp "$script_dir/go_build_tags.py" "$root/.github/scripts/"
printf 'module example.com/alternate\n\ngo 1.21\n' > "$root/mod/go.mod"
printf 'package mod\n' > "$root/mod/mod.go"
printf '//go:build !a\n\npackage mod\n' > "$root/mod/x.go"
printf '//go:build !b && (a || c)\n\npackage mod\n' > "$root/mod/y.go"
printf '//go:build b\n\npackage mod\n' > "$root/mod/yb.go"
sets=$(cd "$root" && GOPROXY=off python3 .github/scripts/go_build_tags.py mod darwin arm64)
check "the choice with only c builds both files without an extra vet" \
  "$(is "$sets" $'-tags=a,b,c\n-tags=c')"

echo "case: folding keeps the first eligible later set in deterministic order"
root=$(fixture first-fold)
mkdir -p "$root/.github/scripts" "$root/mod"
cp "$script_dir/go_build_tags.py" "$root/.github/scripts/"
printf 'module example.com/first\n\ngo 1.21\n' > "$root/mod/go.mod"
printf 'package mod\n' > "$root/mod/base.go"
printf '//go:build !a && b\n\npackage mod\n' > "$root/mod/x.go"
printf '//go:build a && !b\n\npackage mod\n' > "$root/mod/y.go"
printf '//go:build !c\n\npackage mod\n' > "$root/mod/z.go"
printf '//go:build c\n\npackage mod\n' > "$root/mod/zc.go"
for seed in 1 98765; do
  sets=$(cd "$root" && PYTHONHASHSEED=$seed GOPROXY=off python3 .github/scripts/go_build_tags.py mod darwin arm64)
  check "the first later set takes z.go with hash seed $seed" \
    "$(is "$sets" $'-tags=a,b,c\n-tags=b\n-tags=a,c')"
done

echo "case: repeated replacements preserve incidentally covered files not yet visited"
root=$(fixture incidental)
mkdir -p "$root/.github/scripts" "$root/mod"
cp "$script_dir/go_build_tags.py" "$root/.github/scripts/"
printf 'module example.com/incidental\n\ngo 1.21\n' > "$root/mod/go.mod"
printf 'package mod\n' > "$root/mod/mod.go"
printf '//go:build !a\n\npackage mod\n' > "$root/mod/a.go"
printf '//go:build a && !b\n\npackage mod\n' > "$root/mod/b.go"
printf '//go:build !c\n\npackage mod\n' > "$root/mod/c.go"
printf '//go:build !d\n\npackage mod\n' > "$root/mod/d.go"
printf '//go:build !e\n\npackage mod\n' > "$root/mod/e.go"
printf '//go:build !a && c\n\npackage mod\n' > "$root/mod/z.go"
printf '//go:build b && d && e\n\npackage mod\n' > "$root/mod/pos.go"
coverage=$(PYTHONDONTWRITEBYTECODE=1 python3 - "$script_dir" "$root/mod" <<'PY'
import sys
from pathlib import Path
sys.path.insert(0, sys.argv[1])
from go_build_tags import _cover, _module_files, tags_flag
module = Path(sys.argv[2])
sets, covered = _cover(module, "darwin", "arm64", _module_files(module))
print("\n".join(tags_flag(tags) for tags in sets))
print(" ".join(sorted(Path(path).name for path in covered)))
PY
)
check "the first later set can change twice without dropping z.go" \
  "$(is "$coverage" $'-tags=a,b,c,d,e\n-tags=b,c\n-tags=a,d,e\na.go b.go c.go d.go e.go mod.go pos.go z.go')"

echo "case: a file shared by two later sets remains covered after one stops building it"
root=$(fixture elsewhere)
mkdir -p "$root/.github/scripts" "$root/mod"
cp "$script_dir/go_build_tags.py" "$root/.github/scripts/"
printf 'module example.com/elsewhere\n\ngo 1.21\n' > "$root/mod/go.mod"
printf 'package mod\n' > "$root/mod/mod.go"
printf '//go:build !a\n\npackage mod\n' > "$root/mod/a.go"
printf '//go:build a && !b\n\npackage mod\n' > "$root/mod/b.go"
printf '//go:build !c\n\npackage mod\n' > "$root/mod/d.go"
printf '//go:build a && !c && !d\n\npackage mod\n' > "$root/mod/e.go"
printf '//go:build (!a || !b) && c\n\npackage mod\n' > "$root/mod/z.go"
printf '//go:build b && d\n\npackage mod\n' > "$root/mod/pos.go"
sets=$(cd "$root" && GOPROXY=off python3 .github/scripts/go_build_tags.py mod darwin arm64)
check "z.go becomes unique to the second later set and prevents its replacement" \
  "$(is "$sets" $'-tags=a,b,c,d\n-tags=b,d\n-tags=a,c,d\n-tags=a,b')"

echo "case: compiled_files preserves production files only a test tag set builds"
root=$(fixture compiled-files)
mkdir -p "$root/mod"
printf 'module example.com/compiled\n\ngo 1.21\n' > "$root/mod/go.mod"
printf 'package mod\n' > "$root/mod/mod.go"
printf '//go:build !a\n\npackage mod\n' > "$root/mod/a_test.go"
printf '//go:build !b\n\npackage mod\n' > "$root/mod/b_test.go"
printf '//go:build !a && b\n\npackage mod\n' > "$root/mod/zz.go"
printf '//go:build a && b\n\npackage mod\n' > "$root/mod/c_test.go"
covered=$(PYTHONDONTWRITEBYTECODE=1 python3 - "$script_dir" "$root/mod" <<'PY'
import sys
from pathlib import Path
sys.path.insert(0, sys.argv[1])
from go_build_tags import compiled_files
module = Path(sys.argv[2])
covered = compiled_files(module, "darwin", "arm64", [module])
print(" ".join(sorted(Path(path).name for path in covered)))
(module / "late_test.go").write_text("package mod\n")
covered = compiled_files(module, "darwin", "arm64", [module])
print(" ".join(sorted(Path(path).name for path in covered)))
PY
)
check "folding test tag sets retains zz.go, and a later scan sees a new test file" \
  "$(is "$covered" $'a_test.go b_test.go c_test.go mod.go zz.go\na_test.go b_test.go c_test.go late_test.go mod.go zz.go')"

echo "case: incompatible tag sets do not repeat Go listings while trying later choices"
root=$(fixture listing-cost)
mkdir -p "$root/mod"
printf 'module example.com/listingcost\n\ngo 1.21\n' > "$root/mod/go.mod"
printf 'package mod\n' > "$root/mod/mod.go"
printf '//go:build !a\n\npackage mod\n' > "$root/mod/a.go"
printf '//go:build a && !b\n\npackage mod\n' > "$root/mod/b.go"
printf '//go:build a && b && !c\n\npackage mod\n' > "$root/mod/c.go"
printf '//go:build a && b && c && !d\n\npackage mod\n' > "$root/mod/d.go"
printf '//go:build a && b && c && d && !e\n\npackage mod\n' > "$root/mod/e.go"
printf '//go:build e\n\npackage mod\n' > "$root/mod/pos.go"
cost=$(PYTHONDONTWRITEBYTECODE=1 python3 - "$script_dir" "$root/mod" <<'PY'
import sys
from pathlib import Path
sys.path.insert(0, sys.argv[1])
import go_build_tags
real_go = go_build_tags.go
calls = 0
def counting_go(module, args, **env):
    global calls
    if args[0] == "list":
        calls += 1
    return real_go(module, args, **env)
go_build_tags.go = counting_go
sets = go_build_tags.tag_sets(Path(sys.argv[2]), "darwin", "arm64")
print(len(sets), calls <= 32)
PY
)
check "six required sets need no more listings than the 32 possible tag choices" \
  "$(is "$cost" '6 True')"

# vet_fixture <root>: a module at <root>/deep/module beside the two scripts the vets run, and
# <root>/<target>.sh for go_vet_darwin and code_rules_vet, which runs the command that macro of
# bazel/go/defs.bzl gives its test for that directory. The module's cmd/code-rules,
# which go_code_rules_vet's command builds, stands in for packages/envoy's: it runs cmd/vet.
vet_fixture() {
  local root=$1 vet
  mkdir -p "$root/.github/scripts" "$root/deep/module/cmd/code-rules" "$root/tmp"
  cp "$script_dir/go_build_tags.py" "$script_dir/go-vet-tool.sh" "$root/.github/scripts/"
  vet=$(cd "$root" && GOTOOLCHAIN=local go env GOTOOLDIR)/vet
  cat > "$root/deep/module/cmd/code-rules/main.go" <<GO
package main

import (
	"os"
	"syscall"
)

func main() {
	vet := "$vet"
	panic(syscall.Exec(vet, append([]string{vet}, os.Args[1:]...), os.Environ()))
}
GO
  PYTHONDONTWRITEBYTECODE=1 python3 - "$repo_root/bazel/go/defs.bzl" "$root" <<'PY'
import ast
import shlex
import sys
from pathlib import Path
from types import SimpleNamespace
source = ast.parse(Path(sys.argv[1]).read_text())
functions = [node for node in source.body if isinstance(node, ast.FunctionDef) and node.name in ("_vet_each_tag_set", "go_vet_darwin", "go_code_rules_vet")]
tests = []
scope = {
    "native": SimpleNamespace(package_name=lambda: "deep/module"),
    "shell": SimpleNamespace(quote=lambda word: word),
    "step_test": lambda **test: tests.append(test),
    "with_tools_test": lambda **test: tests.append(test),
}
exec(compile(ast.Module(body=functions, type_ignores=[]), sys.argv[1], "exec"), scope)
scope["go_vet_darwin"]("go_vet_darwin")
scope["go_code_rules_vet"]("code_rules_vet", command="checkout")
for test in tests:
    # A step_test's command, or the words a with_tools_test's args give bazel/sh/checkout.sh.
    words = test.get("command") or test["args"][test["args"].index("--") + 1:]
    words = ["exec", *(word.replace("$$", "$") for word in words)]
    Path(sys.argv[2], test["name"] + ".sh").write_text(shlex.join(words) + "\n")
PY
}

echo "case: each vet command vets the files under a tag and under its negation, past a failing set"
root=$(fixture vet-negated)
vet_fixture "$root"
printf 'module example.com/negated\n\ngo 1.21\n' > "$root/deep/module/go.mod"
printf '//go:build feature\n\npackage module\n\nvar _ = notDeclared\n' > "$root/deep/module/on.go"
printf '//go:build !feature\n\npackage module\n\nvar _ = notDefined\n' > "$root/deep/module/off.go"
for target in go_vet_darwin code_rules_vet; do
  status=0
  loop=$(cd "$root/deep/module" && GOWORK=off GOTOOLCHAIN=local GOPROXY=off GOFLAGS='' TEST_TMPDIR="$root/tmp" bash "$root/$target.sh" 2>&1) || status=$?
  check "$target fails" "$(is "$status" 1)"
  check "$target vets both tag sets, though the first fails" "$(is "$(grep -c '^Vetting for [a-z0-9]*/[a-z0-9]* with -tags=' <<<"$loop")" 2)"
  check "$target names the file only the first set compiles" "$(contains "$loop" 'on.go:5:9: undefined: notDeclared')"
  check "$target names the file only the empty tag set compiles" "$(contains "$loop" 'off.go:5:9: undefined: notDefined')"
done

# go-vet-tool.sh keeps the tag set out of the cache key of each package's vet (that script says
# how). -x prints the vet.cfg of each run of the vet tool, which go vet writes only on a miss of
# that key (cmd/go/internal/work/exec.go, vet) and which names the package's directory; it prints
# a `cd` only where the directory changes, so a compile before the vet can hide the vet's.
# Each command gets a different import path so it cannot reuse the other's vet results.
echo "case: each vet command vets a package that both tag sets build alike once"
vets() { grep -c -x -F "$(printf '\t"Dir": "%s",' "$1")" <<<"$loop" || true; }
for target in go_vet_darwin code_rules_vet; do
  root=$(fixture "vet-shared-$target")
  vet_fixture "$root"
  mkdir -p "$root/deep/module/plain"
  printf 'module example.com/shared/%s/%s\n\ngo 1.21\n' "${work##*/}" "$target" > "$root/deep/module/go.mod"
  printf '//go:build feature\n\npackage module\n\nvar On = 1\n' > "$root/deep/module/on.go"
  printf '//go:build !feature\n\npackage module\n\nvar Off = 1\n' > "$root/deep/module/off.go"
  printf 'package plain\n\nfunc Plain() {}\n' > "$root/deep/module/plain/plain.go"
  status=0
  loop=$(cd "$root/deep/module" && GOWORK=off GOTOOLCHAIN=local GOPROXY=off GOFLAGS=-x TEST_TMPDIR="$root/tmp" bash "$root/$target.sh" 2>&1) || status=$?
  check "$target passes" "$(is "$status" 0)"
  check "$target vets both tag sets" "$(is "$(grep -c '^Vetting for [a-z0-9]*/[a-z0-9]* with -tags=' <<<"$loop")" 2)"
  check "$target vets the package whose files the tag chooses under each set" "$(is "$(vets "$root/deep/module")" 2)"
  check "$target vets the package both sets build alike once" "$(is "$(vets "$root/deep/module/plain")" 1)"
done

configured_tags_drift() {
  PYTHONDONTWRITEBYTECODE=1 python3 - "$1" "$2" <<'PY'
import ast
import re
import sys

rc = set()
for value in re.findall(r"^(?:build|test|common):\S+\s.*--@rules_go//go/config:tags=([^\s#]+)", open(sys.argv[1]).read(), re.M):
    rc.update(value.split(","))
tree = ast.parse(open(sys.argv[2]).read())
listed = set(next((ast.literal_eval(node.value) for node in tree.body
                   if isinstance(node, ast.Assign) and getattr(node.targets[0], "id", None) == "CONFIGURED_TAGS"), []))
if not rc or not listed:
    print(f"UNKNOWN: read {len(rc)} configured tags and {len(listed)} CONFIGURED_TAGS entries")
    sys.exit()
for tag in sorted(rc - listed):
    print(f"missing from CONFIGURED_TAGS: {tag}")
for tag in sorted(listed - rc):
    print(f"no .bazelrc configuration: {tag}")
PY
}

echo "case: CONFIGURED_TAGS names each tag a .bazelrc configuration sets, and no other"
defs="$repo_root/bazel/go/defs.bzl"
check "the repository's CONFIGURED_TAGS and .bazelrc agree" "$(is "$(configured_tags_drift "$repo_root/.bazelrc" "$defs")" "")"
drift=$(fixture configured-tags)
cp "$repo_root/.bazelrc" "$drift/added.bazelrc"
printf 'build:newtag --@rules_go//go/config:tags=newtag\n' >> "$drift/added.bazelrc"
check "control: a tag configured in .bazelrc alone is named" "$(is "$(configured_tags_drift "$drift/added.bazelrc" "$defs")" "missing from CONFIGURED_TAGS: newtag")"
cp "$repo_root/.bazelrc" "$drift/test-line.bazelrc"
printf 'test:newtag --test_env=X --@rules_go//go/config:tags=newtag\n' >> "$drift/test-line.bazelrc"
check "control: a tag a test: line sets after another flag is named" "$(is "$(configured_tags_drift "$drift/test-line.bazelrc" "$defs")" "missing from CONFIGURED_TAGS: newtag")"
grep -v '^build:smoke ' "$repo_root/.bazelrc" > "$drift/stale.bazelrc"
check "control: a CONFIGURED_TAGS entry no configuration sets is named" "$(is "$(configured_tags_drift "$drift/stale.bazelrc" "$defs")" "no .bazelrc configuration: smoke")"
check "control: an rc file with no tag configuration reads UNKNOWN, not clean" "$(contains "$(configured_tags_drift /dev/null "$defs")" '^UNKNOWN')"

echo "case: local code-rule vet reuses results until an ignored file or the analyzer changes"
root=$(fixture local-code-rules)
module="$root/deep/module"
mkdir -p "$root/.github/scripts" "$module/cmd/code-rules" "$module/scripts" "$module/p"
cp "$script_dir/go-vet-tool.sh" "$root/.github/scripts/"
cp "$repo_root/packages/envoy/scripts/code-rules-vet.sh" "$module/scripts/"
printf 'module example.com/localvet/%s\n\ngo 1.21\n' "${work##*/}" > "$module/go.mod"
printf 'package p\n' > "$module/p/p.go"
excluded_go() { printf '//go:build darwin\n\npackage p\n// %s\n' "${1:-}" > "$module/p/p_darwin.go"; }
excluded_go
printf '// fixture\n' > "$module/p/g_darwin.s"

# The tool speaks Go's vet protocol and reports only the marker in the fixture package.
cat > "$module/cmd/code-rules/main.go" <<'GO'
package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"os"
	"strings"
)

func must[T any](v T, err error) T {
	if err != nil {
		log.Fatal(err)
	}
	return v
}

func main() {
	switch arg := os.Args[len(os.Args)-1]; arg {
	case "-flags":
		fmt.Println("[]")
	case "-V=full":
		f := must(os.Open(must(os.Executable())))
		defer f.Close()
		h := sha256.New()
		must(io.Copy(h, f))
		fmt.Printf("probe version devel buildID=%x\n", h.Sum(nil))
	default:
		var cfg struct {
			ImportPath   string
			IgnoredFiles []string
			VetxOutput  string
		}
		if err := json.Unmarshal(must(os.ReadFile(arg)), &cfg); err != nil {
			log.Fatal(err)
		}
		if strings.HasPrefix(cfg.ImportPath, "example.com/localvet/") && strings.HasSuffix(cfg.ImportPath, "/p") {
			for _, file := range cfg.IgnoredFiles {
				if bytes.Contains(must(os.ReadFile(file)), []byte(marker)) {
					fmt.Fprintf(os.Stderr, "%s:1:1: probe found %s\n", file, marker)
					os.Exit(1)
				}
			}
		}
		if err := os.WriteFile(cfg.VetxOutput, nil, 0600); err != nil {
			log.Fatal(err)
		}
	}
}
GO
printf 'package main\n\nconst marker = "BAD"\n' > "$module/cmd/code-rules/marker.go"
cache_vet() {
  status=0
  loop=$(cd "$module" && GOWORK=off GOTOOLCHAIN=local GOPROXY=off GOOS=linux CGO_ENABLED=0 "$@" 2>&1) || status=$?
}
cache_vet env GOFLAGS= go build -o "$root/code-rules" ./cmd/code-rules
if [[ $status != 0 ]]; then
  printf '%s\n' "$loop" >&2
  exit "$status"
fi
unsalted=(env -u GO_VET_TOOL_INPUTS GOFLAGS= GO_VET_TOOL="$root/code-rules"
  go vet "-vettool=$root/.github/scripts/go-vet-tool.sh" ./...)
local_vet=(env GOFLAGS=-x bash scripts/code-rules-vet.sh)
cache_vet "${unsalted[@]}"
check "the unsalted control passes before the edit (exit $status)" "$(is "$status" 0)"
cache_vet "${local_vet[@]}"
check "the local vet passes on the clean tree (exit $status)" "$(is "$status" 0)"
check "the first run vets p" "$(is "$(vets "$module/p")" 1)"
cache_vet "${local_vet[@]}"
check "the unchanged run passes (exit $status)" "$(is "$status" 0)"
check "the unchanged run reuses the vet result for p" "$(is "$(vets "$module/p")" 0)"

excluded_go BAD
cache_vet "${unsalted[@]}"
check "the unsalted control still returns the old pass (exit $status)" "$(is "$status" 0)"
cache_vet "${local_vet[@]}"
check "changing an ignored Go file fails the local vet (exit $status)" "$(is "$status" 1)"
check "the finding names the ignored Go file" "$(contains "$loop" 'p_darwin\.go:1:1: probe found BAD')"
excluded_go
printf '// BAD\n' > "$module/p/g_darwin.s"
cache_vet "${local_vet[@]}"
check "changing an ignored assembly file fails the local vet (exit $status)" "$(is "$status" 1)"
check "the finding names the ignored assembly file" "$(contains "$loop" 'g_darwin\.s:1:1: probe found BAD')"

printf '// WORSE\n' > "$module/p/g_darwin.s"
cache_vet "${local_vet[@]}"
check "the old analyzer passes when the file has only the new marker (exit $status)" "$(is "$status" 0)"
printf 'package main\n\nconst marker = "WORSE"\n' > "$module/cmd/code-rules/marker.go"
cache_vet "${local_vet[@]}"
check "changing only the analyzer fails the local vet (exit $status)" "$(is "$status" 1)"
check "the changed analyzer reports the new marker" "$(contains "$loop" 'g_darwin\.s:1:1: probe found WORSE')"

printf '{"Replace":{}}\n' > "$module/overlay.json"
cache_vet env GOFLAGS=-overlay=overlay.json bash scripts/code-rules-vet.sh
check "the local vet refuses an overlay (exit $status)" "$(is "$status" 2)"
check "the refusal names the overlay flag" "$(contains "$loop" 'remove -overlay from GOFLAGS')"

summary "go_build_tags.py"
