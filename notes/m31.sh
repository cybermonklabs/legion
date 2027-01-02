set -u; unset GIT_DIR GIT_INDEX_FILE; export GIT_CONFIG_COUNT=2 GIT_CONFIG_KEY_0=pack.threads GIT_CONFIG_VALUE_0=1 GIT_CONFIG_KEY_1=core.deltaBaseCacheLimit GIT_CONFIG_VALUE_1=8m
G=/legion/repos/github.com/cybermonklabs/legion/.git; D=/legion/scratch/tmp/fd; P=packages/envoy/internal/dispatch/store; cd $D; mkdir -p m31
git --git-dir=$G rev-parse refs/remotes/origin/main > main31; M=$(cat main31); R=$(git --git-dir=$G rev-parse refs/infra-10507/repair)
out=$(git --git-dir=$G merge-tree --write-tree --name-only $M $(cat fin14)) && echo "main31 merges" || { echo "$out" | tail -n +2 | head -20; }
T=$(echo "$out" | head -1); echo x > m31/m; A=$(bash bin/mk.sh $T - m31/m $M $(cat fin14)); 
out=$(git --git-dir=$G merge-tree --write-tree --name-only $A $R) && echo "repair merges" || { echo "$out" | tail -n +2 | head -20; }
T=$(echo "$out" | head -1)
printf 'Merge main and its open repair into legion/INFRA-10507.floor-drops\n\nOmp-Session: 01a2cf7b-d505-7337-86ce-ffa575002d03\nLegion-Role: implementer\n' > m31/msg
bash bin/mk.sh $T - m31/msg $M $(cat fin14) > fin15.new; mv fin15.new fin15; echo "fin15 $(cat fin15)"
git --git-dir=$G ls-tree --name-only $(cat fin15) $P/migrations/ | grep -oE '/[0-9]{14}_[a-z0-9_]+' | sort -u | grep -oE '^/[0-9]{14}' | sort | uniq -d
echo "== since main30"; git --git-dir=$G diff --name-only $(cat main30) $M -- packages/envoy | grep -v '/.changes/' | cut -c1-120 | head -40
echo "== our names"; git --git-dir=$G diff $(cat main30) $M | grep '^+' | grep -cE 'project_role_holder_marks|repo_projects|events_repo_project|merge_bot_runner_event|ci_loss_interior_scan'
