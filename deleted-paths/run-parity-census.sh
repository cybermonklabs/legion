#!/usr/bin/env bash
# The results of two more comparison paths that the engine switch (#8766) deletes, at the capture
# baseline 1df7a8a2 and at the confined reference 38030052: packages/proof-editor's parity-fuzz,
# whose bound pass puts each document the block-nesting bound changed to Go (refusedByGo, which
# runs TestDifferentialDump), with its default families; and scripts/dispatch/display-read-census.ts's
# unit test with its fixture (no production run). Run from a checkout of this evidence branch, in a
# builds-linux Job: bash deleted-paths/run-parity-census.sh. It writes everything under $OUT
# (default /work/out), names each command in $OUT/commands.txt with its exit in $OUT/exits.tsv,
# and lists each output's SHA-256 in $OUT/SHA256SUMS.
# Needs git, go, bun, curl and network access to github.com and the Go and npm proxies.
set -uo pipefail
OUT=${OUT:-/work/out}
T=${TMPDIR:-/work/tmp}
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
REPO=$T/repo
PATHS=(packages/proof-editor/scripts/parity-fuzz.ts packages/proof-editor/package.json
  packages/envoy/internal/dispatch/pmdoc/differential_test.go
  scripts/dispatch/display-read-census.ts scripts/dispatch/__tests__/display-read-census.test.ts
  scripts/dispatch/__tests__/held-deadlines.ts scripts/dispatch/__fixtures__/display-read-census.json
  bun.lock patches)

say "environment"; go version; bun --version; git --version; nproc

say "fetch the commits"
git init -q "$REPO" && git -C "$REPO" remote add origin https://github.com/cybermonklabs/legion
for i in 1 2 3; do
  git -C "$REPO" fetch -q --depth 1 origin $B $R && break
  sleep 15
done
for c in $B $R; do
  echo "$(git -C "$REPO" rev-parse --verify "$c^{commit}") tree $(git -C "$REPO" rev-parse "$c^{tree}")"
  git -C "$REPO" ls-tree -r "$c" -- "${PATHS[@]}" > "$OUT/inputs.${c:0:8}.tsv"
done | tee "$OUT/commits.txt"

for c in $B $R; do
  s=${c:0:8}; wt=$T/wt-$s; o=$OUT/$s
  mkdir -p "$o"
  say "== $s: worktree and install"
  git -C "$REPO" worktree add -q --detach "$wt" "$c"
  run "$s install" sh -c "cd '$wt' && bun install --frozen-lockfile > '$o/install.log' 2>&1"
  say "== $s: display-read-census's unit test with its fixture"
  run "$s display-read-census test" sh -c "cd '$wt' && bun test scripts/dispatch/__tests__/display-read-census.test.ts > '$o/display-read-census.test.log' 2>&1"
done

# The two parity-fuzz runs go side by side, each with its own oracle and scratch directory.
pids=()
for c in $B $R; do
  s=${c:0:8}; wt=$T/wt-$s; o=$OUT/$s
  mkdir -p "$T/pf-$s"
  say "== $s: parity-fuzz with its default families and its Go pass"
  run "$s parity-fuzz" sh -c "cd '$wt/packages/proof-editor' && GOWORK=off TMPDIR='$T/pf-$s' bun run parity-fuzz --oracle '$T/oracle-$s' > '$o/parity-fuzz.log' 2>&1" &
  pids+=($!)
done
for pid in "${pids[@]}"; do wait "$pid"; done
for c in $B $R; do
  s=${c:0:8}
  cp "$T/oracle-$s/package.json" "$OUT/$s/oracle-package.json" 2>/dev/null || true
  grep -E 'pmdoc\.(Parse|ParseForWrite) refuses|documents?, [0-9]+ differences|^total|reads differently|^FAIL|^PASS|error:' "$OUT/$s/parity-fuzz.log" | head -60 > "$OUT/$s/parity-fuzz.summary.txt" || true
done

say "== hash the outputs"
(cd "$OUT" && find . -type f ! -name SHA256SUMS ! -name driver.log | LC_ALL=C sort | xargs sha256sum > SHA256SUMS)
say "done"
