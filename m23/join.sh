set -eu
M=/legion/scratch/tmp/m23; export GIT_DIR=/legion/repos/github.com/cybermonklabs/legion/.git GIT_INDEX_FILE=$M/index; P=packages/envoy/internal/dispatch
export GIT_AUTHOR_NAME='legion-implementer[bot]' GIT_AUTHOR_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com'; export GIT_COMMITTER_NAME="$GIT_AUTHOR_NAME" GIT_COMMITTER_EMAIL="$GIT_AUTHOR_EMAIL"
T=$(sed -n 1p $M/mt); C=$(git rev-parse refs/impl8/cand); R=$(git rev-parse refs/impl8/train)
mkdir -p $M/s; for f in refs/BUILD.bazel store/migrations_written_once_test.go store/pool_leases.go; do git show $T:$P/$f > $M/s/$(basename $f); done
python3 -I $M/join.py
rm -f $GIT_INDEX_FILE; git read-tree $T
for f in refs/BUILD.bazel store/migrations_written_once_test.go store/pool_leases.go; do git update-index --cacheinfo 100644,$(git hash-object -w $M/s/$(basename $f)),$P/$f; done
git update-index --force-remove $P/refs/refs_one_source_seed_test.go $P/refs/testdata/refs_one_source_seed_sample.sql $P/refs/testdata/unbatched_one_source_seed.sql
N=$(git write-tree); git grep -lE '^(<<<<<<<|>>>>>>>) refs/impl8' $N -- packages && { echo "markers left"; exit 5; } || true
J=$(git commit-tree $N -p $C -p $R -F $M/msg); [ ${#J} = 40 ]; echo $J > $M/head; echo "join $J"
