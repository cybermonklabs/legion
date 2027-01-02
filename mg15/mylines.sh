# mg15/mylines.sh <main> <tree>: my lines against main compared with my lines in the reviewed join
cd /legion/scratch/tmp/sc; L="git --git-dir=/legion/repos/github.com/cybermonklabs/legion/.git -c core.packedGitLimit=48m -c core.packedGitWindowSize=4m -c core.deltaBaseCacheLimit=16m"
[ -s mg15/reviewed.diff ] || $L diff-tree -r -p -U0 $(cat mg13/group) $(cat mg13/join2) > mg15/reviewed.diff; $L diff-tree -r -p -U0 $1 $2 > mg15/now.diff; python3 -I mg13/cmp.py mg15/reviewed.diff mg15/now.diff
