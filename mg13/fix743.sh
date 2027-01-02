# mg13/fix743.sh: takes "enabled=true " out of the group's new expectation in architecture_source_test.go, in mg13/join and mg13/join2
cd /legion/scratch/tmp/sc; L="git --git-dir=/legion/repos/github.com/cybermonklabs/legion/.git -c core.packedGitLimit=48m -c core.packedGitWindowSize=4m -c core.deltaBaseCacheLimit=16m"
F=packages/envoy/internal/dispatch/api/tests/checks/architecture_source_test.go
H=$(cat head24); X=$(cat mg13/group); K=$(cat mg13/join); K2=$(cat mg13/join2)
$L cat-file blob $K:$F > mg13/ast.before; sed 's/"CORE legion\/arch@main enabled=true commit="/"CORE legion\/arch@main commit="/' mg13/ast.before > mg13/ast.after
diff mg13/ast.before mg13/ast.after; [ "$(diff mg13/ast.before mg13/ast.after | grep -c '^>')" = 1 ] || { echo "not one line"; exit 1; }
B=$($L hash-object -w --stdin < mg13/ast.after)
put() { local tree=$1 path=$2 blob=$3 head rest sub; head=${path%%/*}
  if [ "$head" = "$path" ]; then sub=$blob; else rest=${path#*/}; sub=$(put "$($L rev-parse "$tree:$head")" "$rest" "$blob"); fi
  $L ls-tree "$tree" | awk -F'\t' -v OFS='\t' -v n="$head" -v s="$sub" '$2==n{split($1,a," "); $1=a[1]" "a[2]" "s} {print}' | $L mktree; }
T=$(put "$($L rev-parse $K^{tree})" $F $B); T2=$(put "$($L rev-parse $K2^{tree})" $F $B)
export GIT_AUTHOR_NAME="$($L log -1 --format=%an $K)" GIT_AUTHOR_EMAIL="$($L log -1 --format=%ae $K)"; export GIT_COMMITTER_NAME="$GIT_AUTHOR_NAME" GIT_COMMITTER_EMAIL="$GIT_AUTHOR_EMAIL"
N=$($L log -1 --format=%B $K | $L commit-tree $T -p $H -p $X); N2=$($L log -1 --format=%B $K2 | $L commit-tree $T2 -p $N)
echo "old against new:"; $L diff-tree -r --stat $K $N; $L diff-tree -r --stat $K2 $N2
echo $T > mg13/tree; echo $T2 > mg13/tree2; echo $N > mg13/join; echo $N2 > mg13/join2; echo "join $N entries $N2"
$L grep -n 'enabled=true' $N2 -- packages/envoy/internal/dispatch/; $L push origin +$N2:refs/heads/scratch/infra-10507-sources-components-n27 2>&1 | tail -1
