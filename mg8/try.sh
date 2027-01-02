# mg8/try.sh <main commit>: the fix commit on the branch head, and a trial merge of main; writes mg8/fix, mg8/mt, mg8/conflicts
set -eu; S=/legion/scratch/tmp/sc; cd $S; export GIT_DIR=/legion/repos/github.com/cybermonklabs/legion/.git GIT_CONFIG_COUNT=3 GIT_CONFIG_KEY_0=core.packedGitLimit GIT_CONFIG_VALUE_0=64m GIT_CONFIG_KEY_1=pack.threads GIT_CONFIG_VALUE_1=1 GIT_CONFIG_KEY_2=pack.windowMemory GIT_CONFIG_VALUE_2=16m
M=$1; H=7359e4be59ae97e7d09f454a14551596194feff7; echo $M > main19
git cat-file -e $M^{commit} 2>/dev/null || git fetch --no-tags --no-write-fetch-head origin $M 2>&1 | tail -2
git commit-tree "$(cat n18/head)^{tree}" -p $H -F mg8/fixmsg > mg8/fix
git merge-tree --write-tree --name-only --messages $(cat mg8/fix) $M > mg8/mt || true
sed -n '2,/^$/p' mg8/mt | grep . | sort > mg8/conflicts || true
echo "fix $(cat mg8/fix)"; echo "conflicts:"; cat mg8/conflicts; git log --oneline $H..$M | wc -l
git diff --name-only 06232b21f0fac1133f23dd5b5c31075214e0d76d $M | sort > mg8/main.files; git diff --name-only 06232b21f0fac1133f23dd5b5c31075214e0d76d $H | sort > mg8/mine.files; echo "files both sides changed:"; comm -12 mg8/main.files mg8/mine.files
