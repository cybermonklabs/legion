#!/usr/bin/env bash
# The results of each comparison path that the engine switch (#8766, main...be3e4ee2) deletes, at
# the capture baseline 1df7a8a2 and at the confined reference 38030052, and main's third recapture
# (8b873693) by the route its command needs. Run from a checkout of this evidence branch, in a
# builds-linux Job: bash deleted-paths/run.sh. It writes everything under $OUT (default /work/out)
# and lists each output's SHA-256 in $OUT/SHA256SUMS; commands.txt names each command it ran.
# Needs git, go, bun, python3, curl and network access to github.com and the Go and npm proxies.
set -uo pipefail
OUT=${OUT:-/work/out}
T=${TMPDIR:-/work/tmp}
EV=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
mkdir -p "$OUT" "$T"
exec > >(tee -a "$OUT/driver.log") 2>&1
say() { printf '%s %s\n' "$(date -u +%FT%TZ)" "$*"; }
run() { # <label> <command...>: runs the command, records it and its exit
  local label=$1; shift
  printf '%s\t%s\n' "$label" "$*" >> "$OUT/commands.txt"
  "$@"; local rc=$?
  printf '%s\t%s\n' "$label" "$rc" >> "$OUT/exits.tsv"
  say "$label exit $rc"
  return 0
}

B=1df7a8a205d2fee021c983d5a5c1ba62ce06adec
R=380300521e7f24762564cf188773949d70c06fd7
R8B=8b873693820471e5e506a4eb7a51696e9a65bcde
M8D=8d26bf9c73068d797d594ec9899c0e6901d83fb9
M8DP=497e31d84cba23496552152d7d30d45b53b01400
MAIN=9e78cb990a2efe948a5a6f99921e11fcb0d1f243
PM=packages/envoy/internal/dispatch/pmdoc
REPO=$T/repo

say "environment"; go version; bun --version; git --version; python3 --version; nproc
if ! command -v jq > /dev/null; then
  # differential.sh needs jq; this is jq 1.7.1's release binary, checked against its published sum.
  mkdir -p "$T/bin"
  curl -fsSL -o "$T/bin/jq" https://github.com/jqlang/jq/releases/download/jq-1.7.1/jq-linux-amd64
  echo "5942c9b0934e510ee61eb3e30273f1b3fe2590df93933a93d7c58b81d19c8ff5  $T/bin/jq" | sha256sum -c - || exit 3
  chmod +x "$T/bin/jq"; export PATH=$T/bin:$PATH
fi
jq --version

say "fetch the commits"
git init -q "$REPO" && git -C "$REPO" remote add origin https://github.com/cybermonklabs/legion
for i in 1 2 3; do
  git -C "$REPO" fetch -q --depth 1 origin $B $R $R8B $M8D $M8DP $MAIN && break
  sleep 15
done
for c in $B $R $R8B $M8D $M8DP $MAIN; do
  echo "$(git -C "$REPO" rev-parse --verify "$c^{commit}") tree $(git -C "$REPO" rev-parse "$c^{tree}")"
done | tee "$OUT/commits.txt"

# The inputs each path reads, by their git blob ids at each commit.
for c in $B $R; do
  git -C "$REPO" ls-tree -r "$c" -- "$PM/gen" "$PM/differential_test.go" "$PM/differential_gate_test.go" \
    "$PM/differential_display_test.go" "$PM/testdata/corpus" "$PM/testdata/corpus-display" \
    "$PM/frozen_test.go" "$PM/flanking_test.go" "$PM/render_test.go" "$PM/nesting_test.go" \
    "$PM/list_spacing_test.go" "$PM/table_test.go" "$PM/footnotes_test.go" "$PM/linkify_test.go" \
    "$PM/refusals_test.go" "$PM/display_test.go" "$PM/readback_test.go" bun.lock patches \
    > "$OUT/inputs.${c:0:8}.tsv"
done

# Tests #8766 removes from files it keeps, present at both commits (step6-removed-tests.tsv), and
# the differential gate's own unit test.
TESTS='FuzzImageAltMatchesFrozen|FuzzReadBackSkips|TestABareEmailLinkIsWhatTheTransformLinksWhole|TestARunOfBracketsTheirClosersTurnBackIntoTextIsOneText|TestBrowserListSpacingRefusesWhatItCannotRead|TestFindTableRowsReadsWhatGoldmarkReads|TestFlankingDivergenceIsReportedOnlyWhereTheRulesDiffer|TestFootnoteReferencesResolveAsGoldmarksParserResolvesThem|TestImageAltReadsAPlainAltBack|TestInlineReadBackRefusesDefinitionsNestedPastTheBound|TestLiteralURLReadsEachOffsetAsAFreshRead|TestParseChargesEveryTableGoldmarkReads|TestParseRefusesACodeLanguageTheBrowserDecodes|TestReadForDisplayShowsARefusedBlockAsItsTextAndKeepsTheOthers|TestRenderReadsEachWritingBackUnderAReaderOnce|TestUnescapeTablePipesLeavesTheTreeGoldmarksTransformerDoes|TestTheGateAnswersAPanicInItsReParse'

for c in $B $R; do
  s=${c:0:8}; wt=$T/wt-$s; o=$OUT/$s
  mkdir -p "$o/corpora"
  say "== $s: worktree and install"
  git -C "$REPO" worktree add -q --detach "$wt" "$c"
  run "$s install" sh -c "cd '$wt' && bun install --frozen-lockfile > '$o/install.log' 2>&1"
  gen=$wt/$PM/gen

  say "== $s: the six corpus generators"
  run "$s delimiter-corpus" sh -c "cd '$gen' && bun delimiter-corpus.ts '$o/corpora/delimiter.jsonl'"
  run "$s exhaustive-corpus" sh -c "cd '$gen' && bun exhaustive-corpus.ts '$o/corpora/exhaustive.jsonl' 6 '~' '\\' '*' '_' 'a' ' '"
  run "$s indented-code-corpus" sh -c "cd '$gen' && bun indented-code-corpus.ts '$o/corpora/indented-code.jsonl'"
  run "$s leaf-marks-corpus" sh -c "cd '$gen' && bun leaf-marks-corpus.ts '$o/corpora/leaf-marks.jsonl'"
  run "$s reference-corpus" sh -c "cd '$gen' && bun reference-corpus.ts '$o/corpora/reference.jsonl'"
  run "$s url-corpus" sh -c "cd '$gen' && bun url-corpus.ts '$o/corpora/url.jsonl'"
  wc -l "$o"/corpora/*.jsonl | tee "$o/corpora.counts"

  say "== $s: the tests #8766 removes, and the gate's unit test"
  run "$s go tests" sh -c "cd '$wt/packages/envoy' && GOWORK=off go test -count=1 -v -run '^($TESTS)\$' -bench '^BenchmarkImageAlt\$' -benchtime=1x ./internal/dispatch/pmdoc/ > '$o/go-tests.log' 2>&1"
  grep -E '^(--- (PASS|FAIL|SKIP)|=== RUN|Benchmark|ok|FAIL|PASS)' "$o/go-tests.log" | grep -v '^=== RUN' > "$o/go-tests.outcomes.txt" || true
done

say "== the differential: the baseline against itself, and the reference against the baseline"
export PMDOC_DIFF_SHARDS=${PMDOC_DIFF_SHARDS:-6}
for c in $B $R; do
  s=${c:0:8}; wt=$T/wt-$s; o=$OUT/$s
  args=()
  for f in "$OUT/${B:0:8}"/corpora/*.jsonl; do args+=(--corpus "$f"); done
  run "$s differential --base ${B:0:8}" sh -c "cd '$wt' && bash '$PM/gen/differential.sh' --base $B ${args[*]} --out '$o/differential' > '$o/differential.log' 2>&1"
  grep -E '^GATE ' "$o/differential/compare.log" > "$o/differential.gates.txt" 2>/dev/null || true
done

say "== main's third recapture (8b873693): its own harness, and #8655's merge's harness"
git -C "$REPO" show "$M8DP:$PM/testdata/attribute-encodings.json" > "$T/fixture.$M8DP.json"
git -C "$REPO" show "$MAIN:$PM/testdata/attribute-encodings.json" > "$OUT/committed.main.json"
C3=$(python3 -c 'import json,sys; print([c for c in json.load(open(sys.argv[1]))["recapture_commands"] if "8b873693" in c][0])' "$OUT/committed.main.json")
printf '%s\n' "$C3" > "$OUT/recapture3.command.txt"
env3() { python3 -c 'import shlex,sys; print([w.split("=",1)[1] for w in shlex.split(sys.argv[1]) if w.startswith(sys.argv[2]+"=")][0])' "$C3" "$1"; }
B3=$(env3 PMDOC_CAPTURE_BASE); W3=$(env3 PMDOC_CAPTURE_ROWS); Y3=$(env3 PMDOC_CAPTURE_REASON)
mkdir -p "$OUT/recapture3"
run "recapture3 own harness" sh -c "bash '$EV/capture/run-recapture.sh' '$REPO' $R8B own '$T/fixture.$M8DP.json' '$OUT/recapture3/own.json' '$B3' '$W3' '$Y3' > '$OUT/recapture3/own.run.txt' 2>&1"
run "recapture3 harness 8d26bf9c" sh -c "bash '$EV/capture/run-recapture.sh' '$REPO' $R8B $M8D '$T/fixture.$M8DP.json' '$OUT/recapture3/harness-8d26bf9c.json' '$B3' '$W3' '$Y3' > '$OUT/recapture3/harness-8d26bf9c.run.txt' 2>&1"
python3 "$EV/deleted-paths/compare-recapture.py" "$OUT/committed.main.json" "$W3" "$OUT/recapture3" > "$OUT/recapture3/compare.txt" 2>&1
cp "$T/fixture.$M8DP.json" "$OUT/recapture3/fixture.$M8DP.json"

say "== hash the outputs, and compress the large ones"
for f in $(find "$OUT" -type f -size +20M); do gzip -n "$f"; done
(cd "$OUT" && find . -type f ! -name SHA256SUMS ! -name driver.log | LC_ALL=C sort | xargs sha256sum > SHA256SUMS)
say "done"
