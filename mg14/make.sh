# mg14/make.sh: after mg14/join.sh, solves migrations_written_once_test.go (their lines, then mine), commits and pushes the join with #22458
cd /legion/scratch/tmp/sc; export GIT_CONFIG_COUNT=2 GIT_CONFIG_KEY_0=pack.threads GIT_CONFIG_VALUE_0=1 GIT_CONFIG_KEY_1=pack.windowMemory GIT_CONFIG_VALUE_1=16m
L="git --git-dir=/legion/repos/github.com/cybermonklabs/legion/.git -c core.packedGitLimit=48m -c core.packedGitWindowSize=4m -c core.deltaBaseCacheLimit=16m"
A=$(cat mg13/join2); B=2ebd1003528025ff0a32b25f8afb87c87ba690f2; X=$(cat mg13/group); F=packages/envoy/internal/dispatch/store/migrations_written_once_test.go; P=packages/envoy/internal/dispatch/store/migrations
T=$(sed -n 1p mg14/mt)
awk '/^<<<<<<< /{m=1;next} /^=======$/&&m==1{m=2;next} /^>>>>>>> /&&m==2{print ""; print mine; m=0; next} m==1{ if ($0 ~ /20270102031000_architecture_sources_read_without_enabled/) mine=$0; next} {print}' mg14/once.conflict > mg14/once.go
echo "against #22458's file:"; $L cat-file blob $B:$F | diff - mg14/once.go; echo "gofmt: [$(gofmt -l mg14/once.go 2>&1)]"
BL=$($L hash-object -w --stdin < mg14/once.go)
put() { local tree=$1 path=$2 blob=$3 head rest sub; head=${path%%/*}
  if [ "$head" = "$path" ]; then sub=$blob; else rest=${path#*/}; sub=$(put "$($L rev-parse "$tree:$head")" "$rest" "$blob"); fi
  $L ls-tree "$tree" | awk -F'\t' -v OFS='\t' -v n="$head" -v s="$sub" '$2==n{split($1,a," "); $1=a[1]" "a[2]" "s} {print}' | $L mktree; }
N=$(put $T $F $BL); [ -n "$N" ] || exit 1
echo "equal migration numbers: [$($L ls-tree --name-only $N:$P | grep '\.up\.sql' | cut -c1-14 | sort | uniq -d | tr '\n' ' ')]"
$L diff-tree -r --name-only $X $A | sort > mg14/mine; $L diff-tree -r --name-only $X $B | sort > mg14/theirs; echo "files of both:"; comm -12 mg14/mine mg14/theirs
echo "their lines about my subject:"; $L diff-tree -r -p -U0 $X $B > mg14/theirs.diff; awk '/^\+\+\+ /{f=substr($0,7)} /^\+[^+]/{print f": "substr($0,2)}' mg14/theirs.diff | grep -iE 'spec_?sources?|component_facts|components_|architecture_source|\bcomponents\b' | cut -c1-260 | head -40
export GIT_AUTHOR_NAME="$($L log -1 --format=%an $A)" GIT_AUTHOR_EMAIL="$($L log -1 --format=%ae $A)"; export GIT_COMMITTER_NAME="$GIT_AUTHOR_NAME" GIT_COMMITTER_EMAIL="$GIT_AUTHOR_EMAIL"
C=$(printf 'Join #21551 with #22458 on the group g0102-5b\n\nmigrations_written_once_test.go keeps the lines of both sides.\n\n%s\n' "$($L log -1 --format='%(trailers)' $A)" | $L commit-tree $N -p $A -p $B); echo $C > mg14/join; echo "join $C"; $L log -1 --format='%P%n%B' $C
$L push origin +$C:refs/heads/scratch/infra-10507-sources-components-n28 2>&1 | tail -1; echo "origin: $($L ls-remote origin refs/heads/scratch/infra-10507-sources-components-n28)"
