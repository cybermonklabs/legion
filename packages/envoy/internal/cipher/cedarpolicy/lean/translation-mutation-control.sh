#!/bin/bash
# INFRA-5873 verify-core, probe 5: the Go-edit control, translation half.
#
# The bridge theorem says the translated `scopeCanMatch` returns `canMatch (eqBound s) uid`. For
# that to be worth anything, a one-token change to the Go must reach the translation and break the
# proof. This probe measures the first half: each mutation is translated with the same Goose and
# its generated module is diffed against the pristine one. A mutation that left the translation
# unchanged would be invisible to any proof, and is a finding.
#
#   d0  the pristine source, translated a second time : the translation must be identical
#   m1  `!exact` becomes `exact`                      : prunes everything but equality scopes
#   m2  `==` becomes `!=`                             : keeps exactly what it should drop
#   m3  the action test leaves compile                : the subset stops filtering on the action
#   c0  one word added to a doc comment               : no behaviour changes
#
# c0 is not a null control. Goose copies a Go doc comment into the generated module, so c0 shows
# what a translation diff is sensitive to besides behaviour. d0 is the null control.
set -uo pipefail

IN=${IN:?}
OUT=${OUT:?}
W=/scratch/work
L=$W/logs
mkdir -p "$W" "$L" "$W/bin"
cd "$W" || exit 9

GO_SHA=65efbc80fdc1fa2cd2631cad5b481777a68e8725f34e89f50fc6ac714e379b40
GO_VER=1.27.3
PERENNIAL_REV=24604b5c9a029cf90b704f82d77e6d650a203e43

phase() { printf '\n=== phase %s %s ===\n' "$1" "$(date -u +%FT%TZ)"; }
record() { printf '%s %s\n' "$1" "$2" >>"$L/summary.txt"; }
upload() { gcloud storage cp -r "$L" "$OUT/" >/dev/null 2>&1 || echo "upload failed"; }
trap 'upload' EXIT

phase go
curl -fsSL "https://go.dev/dl/go${GO_VER}.linux-amd64.tar.gz" -o "$W/go.tgz" >>"$L/go.txt" 2>&1
got=$(sha256sum "$W/go.tgz" | cut -d' ' -f1)
[ "$got" = "$GO_SHA" ] || { record go-digest mismatch; exit 4; }
tar -C "$W" -xzf "$W/go.tgz" && rm -f "$W/go.tgz"
GO=$W/go/bin/go

phase goose
git clone --filter=blob:none --no-checkout https://github.com/mit-pdos/perennial "$W/perennial" >>"$L/goose.txt" 2>&1
git -C "$W/perennial" checkout "$PERENNIAL_REV" >>"$L/goose.txt" 2>&1
( cd "$W/perennial/goose" && env PATH="$W/go/bin:$PATH" GOTOOLCHAIN=local GOFLAGS= GOWORK=off \
    "$GO" build -o "$W/bin/goose" ./cmd/goose ) >>"$L/goose.txt" 2>&1
record goose-build rc=$?

phase source
gcloud storage cp "$IN/envoy-src.tar.gz" "$W/envoy-src.tar.gz" >>"$L/source.txt" 2>&1
tar -C "$W" -xzf "$W/envoy-src.tar.gz" >>"$L/source.txt" 2>&1
BASE=$W/envoy/packages/envoy
( cd "$BASE" && env PATH="$W/go/bin:$PATH" GOTOOLCHAIN=local GOFLAGS= GOWORK=off GOMODCACHE="$W/gomodcache" \
    "$GO" mod download all ) >>"$L/source.txt" 2>&1
record source rc=$?

translate() { # $1 module dir, $2 out dir
  mkdir -p "$2"
  ( cd "$1" && env PATH="$W/go/bin:$PATH" GOTOOLCHAIN=local GOFLAGS= GOWORK=off \
      GOMODCACHE="$W/gomodcache" GOOS=linux GOARCH=amd64 CGO_ENABLED=0 \
      "$W/bin/goose" -out "$2" -configdir "$2" -dir "$1" \
      -lean-root github.com/sjawhar/envoy=Envoy ./internal/cipher/cedarpolicy )
}

emitted() { echo "$1/github_com/sjawhar/envoy/internal/cipher/cedarpolicy.lean"; }

phase pristine
translate "$BASE" "$W/out/pristine" >"$L/pristine.txt" 2>&1
record pristine rc=$?

phase d0-determinism
translate "$BASE" "$W/out/d0" >"$L/d0-translate.txt" 2>&1
record d0-translate rc=$?
drc=0
diff -u "$(emitted "$W/out/pristine")" "$(emitted "$W/out/d0")" >"$L/d0-diff.txt" 2>&1 || drc=$?
record d0-diff "rc=$drc (0 means the translation is deterministic, which this control needs)"

mutate() { # $1 label, $2 old@@@new
  local label=$1 prog=$2
  local mod=$W/mut-$label
  rm -rf "$mod"
  cp -a "$BASE" "$mod"
  python3 - "$mod/internal/cipher/cedarpolicy/snapshot.go" "$prog" >"$L/$label-edit.txt" 2>&1 <<'PY'
import sys
path, prog = sys.argv[1], sys.argv[2]
old, new = prog.split("@@@")
src = open(path).read()
if old not in src:
    print("MUTATION TARGET NOT FOUND:", old)
    sys.exit(2)
if src.count(old) != 1:
    print("MUTATION TARGET NOT UNIQUE:", old, src.count(old))
    sys.exit(2)
open(path, "w").write(src.replace(old, new, 1))
print("edited one occurrence")
print("-", old)
print("+", new)
PY
  local erc=$?
  if [ "$erc" != 0 ]; then record "$label-edit" "rc=$erc NOT-APPLIED"; return; fi
  translate "$mod" "$W/out/$label" >"$L/$label-translate.txt" 2>&1
  local trc=$?
  record "$label-translate" "rc=$trc"
  [ "$trc" = 0 ] || return
  local mrc=0
  diff -u "$(emitted "$W/out/pristine")" "$(emitted "$W/out/$label")" >"$L/$label-diff.txt" 2>&1 || mrc=$?
  record "$label-diff" "rc=$mrc (1 means the translation changed, which is what the control needs)"
  { echo "--- changed lines ---"; grep -c '^[-+]' "$L/$label-diff.txt";
    echo "--- the declarations the change falls in ---";
    grep -n '^[-+].*\(scopeCanMatch\|compile\)' "$L/$label-diff.txt" | head -5; } >>"$L/$label-diff.txt" 2>&1
}

phase mutations
mutate m1-exact 'return !exact || equal.Entity == entity@@@return exact || equal.Entity == entity'
mutate m2-notequal 'return !exact || equal.Entity == entity@@@return !exact || equal.Entity != entity'
mutate m3-no-action-test 'if !scopeCanMatch(p.tree().Action, key.action) || !scopeCanMatch(p.tree().Resource, key.resource) {@@@if !scopeCanMatch(p.tree().Resource, key.resource) {'
mutate c0-comment '// Exclude only impossible equality scopes.@@@// Exclude only impossible equality scopes, which no request can satisfy.'

phase done
cat "$L/summary.txt"
exit 0
