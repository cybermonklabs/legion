unset GIT_DIR GIT_INDEX_FILE
G=/legion/repos/github.com/cybermonklabs/legion/.git
specs="+refs/heads/main:refs/impl7/main4"
for n in 20832 21327 21854 21983 22268 22573 22750 22765 22935 23076 23310; do specs="$specs +refs/pull/$n/head:refs/impl7/m/$n"; done
for k in 1 2 3; do timeout 200 git --git-dir=$G -c gc.auto=0 -c core.deltaBaseCacheLimit=8m fetch --no-tags --no-write-fetch-head origin $specs && break; sleep 2; done
git --git-dir=$G for-each-ref --format='%(refname:short) %(objectname:short=10) %(committerdate:iso)' refs/impl7/main4 refs/impl7/m
git --git-dir=$G log --oneline refs/impl7/main3..refs/impl7/main4 | cut -c1-140
git --git-dir=$G cat-file -t 22525e23fb; git --git-dir=$G log -1 --format='%H %P %ci %s' 22525e23fb | cut -c1-220
