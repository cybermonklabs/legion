set -u
cd /legion/scratch/tmp/m19; G=/legion/repos/github.com/cybermonklabs/legion; H=$(cat ../m18/head); E=packages/envoy; I=$E/internal/dispatch
git -C $G -c merge.conflictStyle=diff3 merge-tree --write-tree $(cat ../w2/head) $H > mt3.txt; head -1 mt3.txt > tree; grep CONFLICT mt3.txt
rm -rf x; mkdir x; git -C $G archive $(cat tree) $E/ARCHITECTURE.md $E/cmd/dispatch/twobuild_excerpts_test.go $E/cmd/dispatch/twobuild_worker_leases_test.go $E/cmd/dispatch/twobuild_release_one_deleted_texts_test.go $E/cmd/dispatch/twobuild_release_one_index_test.go $E/cmd/dispatch/twobuild_release_one_texts_test.go $E/cmd/dispatch/twobuild_release_one_moved_test.go $I/store $I/api/apitest/release_one_capture.go $I/api/tests/issues/projection_sql_guard_test.go $I/api/tests/rest/item_row_owner_lock_test.go $I/refs/owner_lock_test.go | tar -x -C x; echo "archive $?"
git -C $G show $H:$I/store/sqlfunctions_generated.go > gen.head.go
python3 -I solve.py && gofmt -l $(find s -name '*.go'); python3 -I ../m18/imports.py $(find s -name '*.go'); (cd s; find . -type f | sed 's#^\./##' | sort) > solved; wc -l solved
