set -u; unset GIT_DIR GIT_INDEX_FILE; export GIT_CONFIG_COUNT=2 GIT_CONFIG_KEY_0=pack.threads GIT_CONFIG_VALUE_0=1 GIT_CONFIG_KEY_1=core.deltaBaseCacheLimit GIT_CONFIG_VALUE_1=8m
G=/legion/repos/github.com/cybermonklabs/legion/.git; cd /legion/scratch/tmp/fd; B=$(cat fin15); O=c26051a2eecd; git --git-dir=$G rev-parse $O > /dev/null || exit 1
out=$(git --git-dir=$G merge-tree --write-tree --name-only --merge-base=688306bb7d $B c26051a2ee) && echo clean || { echo "$out" | tail -n +2; exit 1; }
printf 'test(dispatch): scratch proof for INFRA-10507, not for merge\n\nOmp-Session: 01a2cf7b-d505-7337-86ce-ffa575002d03\nLegion-Role: implementer\n' > proof3.msg
bash bin/mk.sh $(echo "$out" | head -1) - proof3.msg $B > pr15.new; mv pr15.new pr15; cat pr15; git --git-dir=$G diff --stat $B $(cat pr15) | cat
git --git-dir=$G show $(cat pr15):packages/envoy/cmd/dispatch/zz_floor_drops_proof_test.go
