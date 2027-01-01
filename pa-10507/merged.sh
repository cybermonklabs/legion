set -euo pipefail
cd /legion/scratch/tmp/pa-10507; export GIT_DIR=/legion/repos/github.com/cybermonklabs/legion/.git; M=$(cat main-head); R=$(git rev-parse $1); T=$(head -1 mt.out)
git show $T:packages/envoy/ARCHITECTURE.md > arch.conflict; python3 -I resolve.py arch.conflict arch.resolved
export GIT_INDEX_FILE=$PWD/index.merge; rm -f $GIT_INDEX_FILE; git read-tree $T; git update-index --cacheinfo 100644,$(git hash-object -w arch.resolved),packages/envoy/ARCHITECTURE.md; N=$(git write-tree); rm -f $GIT_INDEX_FILE; echo $N > merged.tree
git -c user.name='Legion implementer' -c user.email=legion@example.invalid commit-tree $N -p $M -p $R -m "scratch: the repair merged with main" | tee new.commit
git diff --stat $M $(cat new.commit) | cat
