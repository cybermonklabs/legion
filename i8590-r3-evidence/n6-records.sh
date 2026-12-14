set -uo pipefail
# N6 for INFRA-8590: recapture every production release's record fixtures at this head, run each
# release-record direction test on them, and run the declared-field and rename controls, each in
# its own worktree with its own head update and recapture, so no stale capture can stand in for a
# field failure.
root=$PWD
printf 'N6_HEAD=%s\n' "$(git rev-parse HEAD)"
tags=(legion-envoy-v36.7.0 legion-envoy-v36.9.0 legion-envoy-v36.13.0 legion-envoy-v37.0.0 legion-envoy-v38.2.0)
for tag in "${tags[@]}"; do
  git fetch -q --no-tags https://github.com/cybermonklabs/legion.git "refs/tags/$tag:refs/tags/$tag" || { echo "FETCH FAILED $tag"; exit 1; }
  printf 'RELEASE %s %s\n' "$tag" "$(git rev-parse "refs/tags/$tag^{commit}")"
done
work=${RUNNER_TEMP:-$TMPDIR}/n6
rm -rf "$work"
mkdir -p "$work"
fail=0

capture() {
  local checkout=$1 out=$2 tag
  for tag in "${tags[@]}"; do
    if ! (cd "$checkout" && bash packages/envoy/scripts/capture-release-records.sh --tag "$tag" --out "$out/$tag") >"$out.$tag.log" 2>&1; then
      echo "CAPTURE FAILED $out $tag"
      tail -30 "$out.$tag.log"
      return 1
    fi
  done
}

install() {
  local checkout=$1 out=$2 tag
  for tag in "${tags[@]}"; do cp -r "$out/$tag/." "$checkout/packages/envoy/"; done
}

gotest() {
  local checkout=$1 log=$2 pkg=$3 run=$4
  shift 4
  (cd "$checkout/packages/envoy" && go test "$pkg" -run "$run" -count=1 -v -timeout=600s "$@") >"$log" 2>&1
}

echo "=== NORMAL: capture each release at the head"
capture "$root" "$work/normal" || exit 1
install "$root" "$work/normal"
git -C "$root" status --porcelain --untracked-files=all -- packages/envoy | grep 'testdata/release-records/' >"$work/normal.status"
echo "changed fixture files: $(wc -l <"$work/normal.status")"
sed 's/^/  /' "$work/normal.status"
for row in \
  "cistore ./internal/cistore ^(TestTheHeadReadsTheDeployedReleasesCIRecords|TestTheDeployedReleaseReadsTheHeadsCIRecords)$" \
  "envelope ./listenerwire ^(TestTheHeadReadsTheDeployedReleasesEnvelopes|TestTheDeployedReleaseReadsTheHeadsEnvelopes)$" \
  "bus ./internal/bus ^(TestTheHeadReadsTheDeployedReleasesExpiryNotice|TestTheDeployedReleaseReadsTheHeadsExpiryNotice|TestTheHeadReadsTheDeployedReleasesStreamMetadata|TestTheDeployedReleaseReadsTheHeadsStreamMetadata)$" \
  "topology ./topology ^(TestTheHeadReadsTheDeployedReleasesTopology|TestTheDeployedReleaseReadsTheHeadsTopology)$" \
  "helper ./internal/releaserecordtest ."; do
  read -r name pkg run <<<"$row"
  gotest "$root" "$work/normal-$name.log" "$pkg" "$run"
  rc=$?
  echo "NORMAL $name exit=$rc"
  grep -E '^(--- |ok |FAIL|PASS$)' "$work/normal-$name.log" | head -20
  if ((rc != 0)); then fail=1; grep -E '_test\.go:[0-9]+:' "$work/normal-$name.log" | head -30; fi
done
echo "FIXTURES-SHA256-BEGIN"
(cd "$root" && cut -c4- "$work/normal.status" | while read -r p; do if [ -d "$p" ]; then find "$p" -type f; else echo "$p"; fi; done | sort | xargs sha256sum)
echo "FIXTURES-SHA256-END"
echo "FIXTURES-ARCHIVE-BEGIN"
(cd "$root" && cut -c4- "$work/normal.status" | tar -czf - -T - | base64 -w0)
printf '\nFIXTURES-ARCHIVE-END\n'

# control <name> <mode: head|release|none> <update package> <update test> <file> <old> <new> <check package> <check run> <want regex>...
control() {
  local name=$1 mode=$2 upkg=$3 utest=$4 file=$5 old=$6 new=$7 cpkg=$8 crun=$9
  shift 9
  local wt=$work/c-$name
  echo "=== CONTROL $name"
  git -C "$root" worktree add -q --detach "$wt" HEAD || { echo "CONTROL $name: worktree failed"; fail=1; return; }
  install "$wt" "$work/normal"
  if ! python3 - "$wt/packages/envoy/$file" "$old" "$new" <<'PY'; then
import sys
path, old, new = sys.argv[1:]
text = open(path).read()
if text.count(old) != 1:
    sys.exit(f"{path}: the anchor occurs {text.count(old)} times")
open(path, "w").write(text.replace(old, new, 1))
print(f"MUTATED {path}: {old.strip()!r} -> {new.strip()!r}")
PY
    echo "CONTROL $name: mutation failed"
    fail=1
    return
  fi
  if [ "$mode" = head ]; then
    gotest "$wt" "$work/c-$name-update.log" "$upkg" "^$utest\$" -update
    echo "head update exit=$? (a stale release capture is expected here)"
  fi
  if [ "$mode" != none ]; then
    capture "$wt" "$work/c-$name-cap" || { fail=1; return; }
    install "$wt" "$work/c-$name-cap"
  fi
  gotest "$wt" "$work/c-$name.log" "$cpkg" "$crun"
  local rc=$? want missing=0
  for want in "$@"; do
    if grep -Eq -- "$want" "$work/c-$name.log"; then
      echo "  holds: $want"
      grep -Em1 -- "$want" "$work/c-$name.log" | cut -c1-400 | sed 's/^/    /'
    else
      echo "  MISSING: $want"
      missing=1
    fi
  done
  local stale=0
  grep -Eq 'is a reading of head bytes|differs from what the head writes|\[build failed\]|setup failed|panic:' "$work/c-$name.log" && stale=1
  if ((rc != 0 && missing == 0 && stale == 0)); then
    echo "CONTROL $name FAILED AS WANTED (exit $rc)"
  else
    echo "CONTROL $name DID NOT FAIL AS WANTED (exit $rc, missing $missing, stale-or-build $stale)"
    grep -E '_test\.go:[0-9]+:|FAIL|build failed|panic' "$work/c-$name.log" | head -20
    fail=1
  fi
  git -C "$root" worktree remove --force "$wt"
}

cirun='^(TestTheHeadReadsTheDeployedReleasesCIRecords|TestTheDeployedReleaseReadsTheHeadsCIRecords)$'
cihead=TestTheDeployedReleaseReadsTheHeadsCIRecords
tick='`'

control claim-id-list-adds-v37 none - - internal/cistore/release_records_test.go \
  'var releasesBeforeClaimID = []string{"legion-envoy-v36.7.0", ' \
  'var releasesBeforeClaimID = []string{"legion-envoy-v37.0.0", "legion-envoy-v36.7.0", ' \
  ./internal/cistore "$cirun" \
  "legion-envoy-v37.0.0's own capture of its request names ClaimID: true, but releasesBeforeClaimID says its type declares it: false"
control claim-id-list-drops-v36.13 none - - internal/cistore/release_records_test.go \
  ', "legion-envoy-v36.13.0"}' '}' \
  ./internal/cistore "$cirun" \
  "legion-envoy-v36.13.0's own capture of its request names ClaimID: false, but releasesBeforeClaimID says its type declares it: true"
control claim-id-rename head ./internal/cistore "$cihead" internal/cistore/verify.go \
  "ClaimID    string ${tick}json:\"claim_id\"${tick}" "ClaimID    string ${tick}json:\"claim_id_renamed\"${tick}" \
  ./internal/cistore "$cirun" \
  "the head reads request otherwise than the release wrote it: .*ClaimID" \
  "legion-envoy-v37.0.0 reads the head's request otherwise than the head wrote it: .*ClaimID" \
  "legion-envoy-v38.2.0 reads the head's request otherwise than the head wrote it: .*ClaimID"
control kind-rename head ./internal/cistore "$cihead" internal/cistore/marks.go \
  "Kind        string ${tick}json:\"kind\"${tick}" "Kind        string ${tick}json:\"kind_renamed\"${tick}" \
  ./internal/cistore "$cirun" \
  "the head reads retired-head otherwise than the release wrote it: .*Kind" \
  "legion-envoy-v36.7.0 reads the head's retired-head otherwise than the head wrote it: .*Kind" \
  "legion-envoy-v38.2.0 reads the head's retired-head otherwise than the head wrote it: .*Kind"
control head-claim-id-empty head ./internal/cistore "$cihead" internal/cistore/release_records_test.go \
  ', Generation: 3, ClaimID: "claim-head"}' ', Generation: 3}' \
  ./internal/cistore "$cirun" \
  "head's verify-request leaves field ClaimID empty in every case"
control release-claim-id-empty release - - scripts/testdata/release-records/legion-envoy/internal/cistore/release_records_capture.go \
  'claimID.SetString("claim-release")' '_ = claimID' \
  ./internal/cistore "$cirun" \
  "legion-envoy-v37.0.0's verify-request leaves field ClaimID empty in every case" \
  "legion-envoy-v38.2.0's verify-request leaves field ClaimID empty in every case"
control head-retired-kind-empty head ./internal/cistore "$cihead" internal/cistore/release_records_test.go \
  'retired := encoded("retired-head", Key(owner, repo, number, sha), markedRecord{Kind: retiredHeadKind, ' \
  'retired := encoded("retired-head", Key(owner, repo, number, sha), markedRecord{' \
  ./internal/cistore "$cirun" \
  "head's marked-record leaves field Kind empty in every case"
control release-retired-kind-empty release - - scripts/testdata/release-records/legion-envoy/internal/cistore/release_records_capture.go \
  'retired := encoded("retired-head", Key(owner, repo, number, sha), markedRecord{Kind: retiredHeadKind, ' \
  'retired := encoded("retired-head", Key(owner, repo, number, sha), markedRecord{' \
  ./internal/cistore "$cirun" \
  "legion-envoy-v36.7.0's marked-record leaves field Kind empty in every case" \
  "legion-envoy-v38.2.0's marked-record leaves field Kind empty in every case"
control check-conclusion-rename head ./internal/cistore "$cihead" internal/cistore/cistore.go \
  "Conclusion string     ${tick}json:\"conclusion\"${tick} // success" "Conclusion string     ${tick}json:\"conclusion_renamed\"${tick} // success" \
  ./internal/cistore "$cirun" \
  "the head reads full otherwise than the release wrote it: field Checks" \
  "legion-envoy-v38.2.0 reads the head's full otherwise than the head wrote it: field Checks"
control expiry-dedupe-key-rename head ./internal/bus TestTheDeployedReleaseReadsTheHeadsExpiryNotice internal/bus/kept_expiry.go \
  "DedupeKey          string ${tick}json:\"dedupe_key\"${tick}" "DedupeKey          string ${tick}json:\"dedupe_key_renamed\"${tick}" \
  ./internal/bus '^(TestTheHeadReadsTheDeployedReleasesExpiryNotice|TestTheDeployedReleaseReadsTheHeadsExpiryNotice)$' \
  "the head reads .* otherwise than the release wrote it: .*DedupeKey" \
  "legion-envoy-v38.2.0 reads the head's .* otherwise than the head wrote it: .*DedupeKey"

echo "N6 EXIT $fail"
exit "$fail"
