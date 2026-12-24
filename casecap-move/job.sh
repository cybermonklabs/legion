#!/usr/bin/env bash
# job.sh BASE RENAMES...: runs casecap_move.py at the checkout, prints its report and the patch it
# makes (gzip, base64), then runs bazel/test-inventory.sh with LEGION_BASE_SHA=BASE and gazelle.
set -uo pipefail
R=$(git rev-parse --show-toplevel); cd "$R"
BASE=$1; shift
echo "CASECAP-START $(git rev-parse HEAD) base $BASE"
git fetch -q --no-tags origin "$BASE" || git fetch -q origin
B=/work/tmp/bazelbin; mkdir -p "$B"
curl -fsSL --retry 3 -o "$B/bazelisk" https://github.com/bazelbuild/bazelisk/releases/download/v1.31.0/bazelisk-linux-amd64
echo "37c6c243a5a0d2cb6a16a74012c108c47ae9eb5c0455251881e66e7f393a4ce1  $B/bazelisk" | sha256sum -c - || exit 4
chmod +x "$B/bazelisk"
printf "#!/bin/sh\nexec %s --output_user_root=/work/tmp/bazel-root \"\$@\"\n" "$B/bazelisk" > "$B/bazel"; chmod +x "$B/bazel"
export PATH="$B:$PATH"
GRAPH=/work/tmp/graph.jsonl python3 /work/tmp/casecap_move.py "$BASE" "$@" > /work/tmp/move.out 2>&1; echo "MOVE-EXIT=$?"
grep -v -E '^(RENAMED|REMOVED|AMBIGUOUS|DECLARATION)' /work/tmp/move.out | tail -20
grep -E '^(RENAMED|REMOVED|AMBIGUOUS|DECLARATION)' /work/tmp/move.out
git status --short | head -20; git status --short | wc -l
git diff --binary > /work/tmp/move.patch; echo "PATCH-BYTES $(wc -c < /work/tmp/move.patch)"
echo "PATCH-BEGIN"; gzip -9c /work/tmp/move.patch | base64 -w0; echo; echo "PATCH-END"
start=$SECONDS
LEGION_BASE_SHA="$BASE" bazel/test-inventory.sh > /work/tmp/inv.log 2>&1; echo "INVENTORY-EXIT=$? after $((SECONDS - start)) s"
grep -a '^::error::' /work/tmp/inv.log > /work/tmp/inv-errors.txt; echo "INVENTORY-ERRORS $(wc -l < /work/tmp/inv-errors.txt)"
cat /work/tmp/inv-errors.txt | cut -c1-400
grep -a -E 'test case ratchet:|test size ratchet:' /work/tmp/inv.log | grep -v '::error::' | head
git worktree add -q /work/tmp/main "$BASE" && (cd /work/tmp/main && LEGION_BASE_SHA="$BASE" bazel/test-inventory.sh > /work/tmp/inv-main.log 2>&1; echo "MAIN-INVENTORY-EXIT=$?")
grep -a '^::error::' /work/tmp/inv-main.log > /work/tmp/inv-main-errors.txt; echo "MAIN-INVENTORY-ERRORS $(wc -l < /work/tmp/inv-main-errors.txt)"
echo "ERRORS-ONLY-AT-HEAD:"; comm -13 <(sed 's/[0-9]* inner tests/N inner tests/' /work/tmp/inv-main-errors.txt | sort) <(sed 's/[0-9]* inner tests/N inner tests/' /work/tmp/inv-errors.txt | sort) | cut -c1-400
echo "ERRORS-ONLY-AT-MAIN:"; comm -23 <(sed 's/[0-9]* inner tests/N inner tests/' /work/tmp/inv-main-errors.txt | sort) <(sed 's/[0-9]* inner tests/N inner tests/' /work/tmp/inv-errors.txt | sort) | cut -c1-400
echo CASECAP-DONE
