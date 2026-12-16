set -u
# The negative controls of the two writer checks, at the checkout under test: both Proof writers
# without sublistOnMarkerLineSchema, the Go writer writing an emptied first paragraph, and the Go
# writer writing every bullet as `- `. Each runs its check's command broken, then restored.
# CTL_MAIN is the base branch's commit that the comparison reads as the old writers.
SRC=/work/src
P=$SRC/packages/proof-editor
G=$SRC/packages/envoy/internal/dispatch/pmdoc
BASE=/work/base
MAIN=${CTL_MAIN:?}
WRITER='^(TestTheProofWriterKeepsEveryListItemWhereTheTreeHasIt|TestRenderMatchesMilkdownForFixtures|TestBrowserListSpacingRefusesWhatItCannotRead)$'
cd "$SRC" && echo "CTL head $(git rev-parse HEAD)"
bun install --frozen-lockfile > /work/install.log 2>&1 || { echo "CTL install failed"; tail -20 /work/install.log; exit 2; }
(cd packages/dispatch && bun run build:contracts > /work/contracts.log 2>&1) || { echo "CTL contracts failed"; exit 2; }

edit() { # file old new: replace exactly one occurrence
  python3 - "$1" "$2" "$3" <<'PY'
import sys
path, old, new = sys.argv[1:]
text = open(path).read()
assert text.count(old) == 1, (path, old, text.count(old))
open(path, 'w').write(text.replace(old, new))
PY
}
keep() { cp "$1" "$1.ctl-orig"; }
restore() { mv "$1.ctl-orig" "$1"; }
proof_test() { (cd "$P" && bun test --timeout 47000 --preload @legion/test-fixtures/row-deadline tests/empty-list-paragraph.test.ts) > "$1" 2>&1; }
writer_test() { (cd "$G" && go test -count=1 -run "$WRITER" .) > "$1" 2>&1; }
compare() { (cd "$G" && bun run gen/compare-writers.ts --base "$BASE" --head "$SRC") > "$1" 2>&1; }

# A: both Proof writers without sublistOnMarkerLineSchema.
keep "$P/src/lib.ts"; keep "$P/src/proof-schema.ts"
edit "$P/src/lib.ts" '    .use(sublistOnMarkerLineSchema)
' ''
edit "$P/src/proof-schema.ts" '    ...sublistOnMarkerLineSchema,
' ''
proof_test /work/ctl-a.log; echo "CTL-A broken exit=$?"; grep -E '^ *[0-9]+ (pass|fail)$' /work/ctl-a.log | tr '\n' ' '; echo
grep -m3 -E '^\(fail\)' /work/ctl-a.log | cut -c1-300
restore "$P/src/lib.ts"; restore "$P/src/proof-schema.ts"
proof_test /work/ctl-a2.log; echo "CTL-A restored exit=$?"; grep -E '^ *[0-9]+ (pass|fail)$' /work/ctl-a2.log | tr '\n' ' '; echo

# B: the Go writer writes an emptied first paragraph instead of putting the next block on the
# marker's line.
keep "$G/render.go"
edit "$G/render.go" 'return len(item.Children) > 1 && opensWithEmptyParagraph(item)' 'return false'
writer_test /work/ctl-b.log; echo "CTL-B broken exit=$?"; echo "CTL-B failed subtests=$(grep -cE '^ +--- FAIL' /work/ctl-b.log)"
grep -E '^--- FAIL|^FAIL|^ok' /work/ctl-b.log | head -8
grep -m3 -E '^ +--- FAIL' /work/ctl-b.log | cut -c1-200
restore "$G/render.go"
writer_test /work/ctl-b2.log; echo "CTL-B restored exit=$?"; grep -E '^--- FAIL|^FAIL|^ok' /work/ctl-b2.log | head -3

# C: the Go writer changed outside R5, writing every bullet marker as `- `.
git init -q "$BASE" && git -C "$BASE" remote add origin "$(git -C "$SRC" remote get-url origin)" &&
  git -C "$BASE" fetch -q --depth 1 origin "$MAIN" &&
  git -C "$BASE" -c advice.detachedHead=false checkout -q --detach FETCH_HEAD || { echo "CTL base fetch failed"; exit 2; }
echo "CTL base $(git -C "$BASE" rev-parse HEAD)"
(cd "$BASE" && bun install --frozen-lockfile > /work/install-base.log 2>&1) || { echo "CTL base install failed"; tail -20 /work/install-base.log; exit 2; }
keep "$G/render.go"
edit "$G/render.go" '	case other:
		return "* "' '	case other:
		return "- "'
compare /work/ctl-c.log; echo "CTL-C broken exit=$?"; grep -E '^ *(go|headless|live): |^summary|^OK|^FAIL' /work/ctl-c.log | cut -c1-250
grep -vE '^ *(go|headless|live) (base|head): ' /work/ctl-c.log | tail -12 | cut -c1-300
restore "$G/render.go"
compare /work/ctl-c2.log; echo "CTL-C restored exit=$?"; grep -E '^ *(go|headless|live): |^summary|^OK|^FAIL' /work/ctl-c2.log | cut -c1-250
