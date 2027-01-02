# mg15/rehearse.sh: main with #22375 and #22728 as one squashed commit each, then mg15/real.sh on it; pushes nothing
cd /legion/scratch/tmp/sc; export GIT_CONFIG_COUNT=2 GIT_CONFIG_KEY_0=pack.threads GIT_CONFIG_VALUE_0=1 GIT_CONFIG_KEY_1=pack.windowMemory GIT_CONFIG_VALUE_1=16m GIT_AUTHOR_NAME=t GIT_AUTHOR_EMAIL=t@t GIT_COMMITTER_NAME=t GIT_COMMITTER_EMAIL=t@t
L="git --git-dir=/legion/repos/github.com/cybermonklabs/legion/.git -c core.packedGitLimit=48m -c core.packedGitWindowSize=4m -c core.deltaBaseCacheLimit=16m"; M=$($L rev-parse refs/scratch-impl10/main-now)
for n in 22375 22728; do T=$($L merge-tree --write-tree --name-only --no-messages $M refs/scratch-impl10/pull-$n) || { echo "#$n clashes with the made-up main:"; echo "$T" | sed 1d; exit 1; }; M=$($L commit-tree $T -p $M -m "made-up (#$n)"); done; echo "made-up main $M"
MAIN=$M bash mg15/real.sh anyway; echo "rehearsal exit $?"; rm -f mg15/merge mg15/main
