#!/usr/bin/env bash
# w3-r7.sh <stage>: W3 at INFRA-8446's head ce2be6848f66, with prebuilt tool binaries in $BIN.
# Every input is in $I (i8446-controls/data/w3in/ in the controls tree): the runs tables, the two
# history bodies and the reference body (byte-identical to the pull request's body revisions on
# GitHub), the spec and Verification versions, and bin-nodespans' source in tools/nodespans.
#   items   - w3items
#   ranges  - range_comment.py over the items, with RANGE_LINK (env) as the comment's link
#   ledger  - w2tests and w3ledger (with -cleanup, -ci-owed and -controls)
#   check   - w3check -carried-from cca23618b302
# Env: BIN (tool binaries), H (head), MAIN (merge base), C (controls dir), I (inputs dir), O (output dir), SPEC, VER,
# REFERENCE, BODY_PRE.
set -euo pipefail
: "${BIN:?}" "${H:?}" "${MAIN:?}" "${C:?}" "${I:?}" "${O:?}" "${SPEC:?}" "${VER:?}" "${REFERENCE:?}"
W=/legion/workspaces/cybermonklabs/legion/infra-8446
CLEANUP=9eb03e6e59151df61b64a23a8cac7d65bf7ad813
h12=${H:0:12}
mkdir -p "$O"
cd "$C/tools"
case "$1" in
items)
	"$BIN/bin-w3items" -repo "$W" -main "$MAIN" -head "$H" \
		-seed-body ../data/w3-seed-final.md -history "$I/pr-body-r2.md@eb2934face43" \
		-history "$I/pr-body-3bd920b6.md@3bd920b6ae84f565708dcfc68ed80822b90c9d49" \
		-runs "$I/w3-runs-recorded.tsv" -runs "$I/w3-runs-needed.tsv" \
		-out ../data/carried-items.tsv -rows-out ../data/rows.tsv -findings-out ../data/findings.tsv >"$O/w3-items.out" 2>&1
	tail -3 "$O/w3-items.out"
	;;
ranges)
	python3 comments/range_comment.py "$W" ../data/carried-items.tsv "$H" "$CLEANUP" "${RANGE_LINK:?}" "$BIN/bin-nodespans" "$O/ranges"
	;;
ledger)
	: "${BODY_PRE:?}"
	"$BIN/bin-w2tests" -repo "$W" -head "$H" -spec "$SPEC" >"$O/w2.out" 2>"$O/w2.err"
	"$BIN/bin-w3ledger" -data ../data -manifest "$C/manifest.tsv" -out ../data/ledger.md \
		-evidence "dispatch://INFRA-8446/artifact/r6-evidence-$h12-tar-gz" -evidence-out "$O/w3-evidence-$h12.md" \
		-spec-tests "$O/w2.out" -runs "$I/w3-runs-recorded.tsv" -runs "$I/w3-runs-needed.tsv" \
		-cleanup "$CLEANUP" -ci-owed ../data/ci-owed.tsv -controls "../data/controls-$h12.md" -body "$BODY_PRE" -body-out "$O/body-final.md" >"$O/w3-ledger.out" 2>&1
	cat "$O/w3-ledger.out"
	;;
check)
	set +e
	"$BIN/bin-w3check" -repo "$W" -head "$H" -main "$MAIN" -body "${BODY:-$O/body-final.md}" -reference-body "$REFERENCE" \
		-spec "$SPEC" -verification "$VER" -data ../data -manifest "$C/manifest.tsv" \
		-mutations ../data/mutations.tsv -runs "$I/w3-runs-recorded.tsv" -runs "$I/w3-runs-needed.tsv" \
		-artifacts "${ARTIFACTS:-}" -files "$C/files" -carried-from cca23618b302 >"$O/w3-check.txt" 2>&1
	echo "w3check exit=$?"
	grep -E '^(COUNT|SUMMARY)' "$O/w3-check.txt"
	;;
esac
