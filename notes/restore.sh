set -u; unset GIT_DIR GIT_INDEX_FILE; G=/legion/repos/github.com/cybermonklabs/legion/.git; D=/legion/scratch/tmp/fd
export GIT_CONFIG_COUNT=4 GIT_CONFIG_KEY_0=pack.threads GIT_CONFIG_VALUE_0=1 GIT_CONFIG_KEY_1=core.deltaBaseCacheLimit GIT_CONFIG_VALUE_1=8m GIT_CONFIG_KEY_2=gc.auto GIT_CONFIG_VALUE_2=0 GIT_CONFIG_KEY_3=fetch.unpackLimit GIT_CONFIG_VALUE_3=1
for i in 1 2 3; do
  timeout 200 git --git-dir=$G fetch --no-tags --no-write-fetch-head origin \
   +refs/heads/main:refs/impl7/main +refs/heads/scratch/INFRA-10507-implementer-7:refs/impl7/notes +refs/heads/scratch/INFRA-10507-w2-old-queues:refs/impl7/p7 \
   +refs/heads/scratch/INFRA-10507-w2-edit-queue:refs/impl7/w2 +refs/heads/scratch/INFRA-10507-proof-next:refs/impl7/proof +refs/heads/legion/INFRA-10507.floor-drops:refs/impl7/floor 2>&1 | tail -8 && break; done
git --git-dir=$G for-each-ref refs/impl7 --format='%(refname) %(objectname)'
git --git-dir=$G archive refs/impl7/notes notes | tar x -C $D --strip-components=1 && ls $D | wc -l
while read -r n c; do case "$c" in [0-9a-f][0-9a-f][0-9a-f][0-9a-f]*) [ ${#c} = 40 ] && echo $c > $D/$n;; esac; done < $D/STATE.txt
date -u +%H:%M:%S; echo restored
