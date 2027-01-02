#!/bin/bash
set -uo pipefail
G=/legion/scratch/tmp/merger-push.git S=/legion/scratch/tmp/jointool/join-after-squashes.sh
export GIT_AUTHOR_NAME='legion-merger[bot]' GIT_AUTHOR_EMAIL='legion-merger[bot]@users.noreply.github.com' GIT_COMMITTER_NAME='legion-merger[bot]' GIT_COMMITTER_EMAIL='legion-merger[bot]@users.noreply.github.com'
g(){ git -C $G "$@"; }
N=87250c96f945f012a153da426d74f251a8ca6829 A=1a3693334402fa367f47a208b979729abb47db06 B=5f766811e274f65b687cba7a9bd2d3164a46220e O=e19139f2facd68b8fb8a756a6cb5d4ab4bdde9ff
M=$(g rev-parse refs/remotes/origin/main) G3=$(g rev-parse refs/remotes/origin/g3b)
land(){ local t; t=$(g merge-tree --write-tree $1 $2) || { echo "simulated landing of ${2:0:12} conflicts" >&2; return 1; }; g commit-tree $t -p $1 -m "landed ${2:0:12}"; }
tree(){ echo "${1##*tree }"; }
echo "main ${M:0:12}, group 3 ${G3:0:12}"
OM=$(land $M $O); WANT=$(g merge-tree --write-tree $OM $N | head -n 1)
echo "== 1: #22626, #22432, #22622"; a=$(land $M $A); o=$(land $a $O); b=$(land $o $B)
r=$(bash $S $G $N infra-9352/listener-tests $b print $A:$a $B:$b); c=$?; echo "$r"; echo "exit $c, expected tree: $([ "$(tree "$r")" = $WANT ] && echo same || echo "DIFFERENT $WANT")"
echo "== 2: #22622, #22432, #22626"; b2=$(land $M $B); o2=$(land $b2 $O); a2=$(land $o2 $A)
r=$(bash $S $G $N infra-9352/listener-tests $a2 print $A:$a2 $B:$b2); c=$?; echo "$r"; echo "exit $c, expected tree: $([ "$(tree "$r")" = $WANT ] && echo same || echo "DIFFERENT $WANT")"
echo "== 3: both, then the rest of group 3 as the train joined it"; b3=$(land $a $B); GT=$(g merge-tree --write-tree $M $G3) || echo "group 3 conflicts with main"; E=$(g commit-tree $(echo "$GT" | head -n 1) -p $b3 -m rest)
GM=$(g commit-tree $(echo "$GT" | head -n 1) -p $M -p $G3 -m joined); WANT3=$(g merge-tree --write-tree $GM $N | head -n 1)
r=$(bash $S $G $N infra-9352/listener-tests $E print $A:$a $B:$b3); c=$?; echo "$r"; echo "exit $c, expected tree: $([ "$(tree "$r")" = $WANT3 ] && echo same || echo "DIFFERENT $WANT3")"
echo "== 4: must refuse: #22622 left out"; bash $S $G $N x $b print $A:$a | cut -c1-160 | tail -n 4; echo "exit ${PIPESTATUS[0]}"
echo "== 5: must refuse: #22622 not landed"; bash $S $G $N x $o print $A:$a $B:$b | tail -n 2; echo "exit ${PIPESTATUS[0]}"
echo "== 6: a plain merge, without the script"; g merge-tree --write-tree $b $N | grep -c '^CONFLICT'
