cd $TMPDIR/ow; cp body-out.md changed-output.md red.txt runs.txt fill.py bodyfix.py keep.sh runvid21.sh run19*.sh runprobe.sh keep/ 2>/dev/null; cp video/record.sh keep/
[ -f video/broker.sh ] && cp video/broker.sh keep/
G="git --git-dir=/legion/repos/github.com/cybermonklabs/legion/.git"; export GIT_INDEX_FILE=$TMPDIR/ow/keep.index; $G read-tree --empty
(cd keep && $G --work-tree=. add -A -f .); T=$($G write-tree); P=$(cat keep.commit); [ "$T" = "$($G rev-parse $P^{tree})" ] && { echo same; exit; }
C=$(printf 'scratch: the working files of the words change, kept over a new pod (INFRA-10508)\n\nOmp-Session: 01a2d294-8a6a-7a12-afcb-6bb61817d588\nLegion-Role: implementer\n' | $G commit-tree $T -p $P); echo $C > keep.commit
$G push -q origin $C:refs/heads/INFRA-10508/scratch-files 2>&1 | grep -iE "error|reject|leak"; $G ls-remote origin refs/heads/INFRA-10508/scratch-files
