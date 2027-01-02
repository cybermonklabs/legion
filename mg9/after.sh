export GIT_CONFIG_COUNT=3 GIT_CONFIG_KEY_0=core.packedGitLimit GIT_CONFIG_VALUE_0=64m GIT_CONFIG_KEY_1=pack.threads GIT_CONFIG_VALUE_1=1 GIT_CONFIG_KEY_2=pack.windowMemory GIT_CONFIG_VALUE_2=16m
cd /legion/scratch/tmp/sc; g="git --git-dir=/legion/repos/github.com/cybermonklabs/legion/.git"; C=$(cat head20); M=$(cat main20); N=$(cat head19); O=$(cat main19)
$g push origin $C:refs/heads/scratch/infra-10507-sources-components-n20 2>&1 | tail -1
echo "parents $($g log -1 --format=%P $C)"
echo "## numbers used twice"; $g ls-tree --name-only $C packages/envoy/internal/dispatch/store/migrations/ | grep '\.up\.sql' | sed -E 's#.*/([0-9]+)_.*#\1#' | sort | uniq -d
echo "## my migrations"; $g diff --name-status $M $C -- packages/envoy/internal/dispatch/store/migrations
$g show $C:packages/envoy/internal/dispatch/store/migrations/20270101181959_component_time_columns.up.sql | head -3; $g show $C:packages/envoy/internal/dispatch/store/migrations/20270101181959_component_time_columns.down.sql
echo "## lock form"; $g diff -U0 $M $C -- packages/envoy/internal/dispatch/store/testdata/lock_form_migrations.txt | grep '^[+-]'
echo "## my change against main, before and after"; $g diff --no-renames --numstat $O $N | sort -k3 > mg9/a; $g diff --no-renames --numstat $M $C | sort -k3 > mg9/b; wc -l < mg9/a; wc -l < mg9/b; diff mg9/a mg9/b
echo "## left over"; $g grep --threads=1 -nE 'specSourceBody|SpecSourceHides|DriveSpecRepo|startArchitectureGitHub' $C -- packages | head
