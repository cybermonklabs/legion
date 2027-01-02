#!/bin/bash
# faults.sh <full commit>: the six planted faults on that commit, pushed; prints name and commit. Run it in a worktree
set -e
T=$TMPDIR/i7055; R=$1; P=packages/envoy
export GIT_AUTHOR_NAME='legion-implementer[bot]' GIT_COMMITTER_NAME='legion-implementer[bot]' GIT_AUTHOR_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com' GIT_COMMITTER_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com'
A='diff.notices, diff.copies, diff.deletes'
H='	msg.Header.Set(jetstream.ExpectedLastSubjSeqSubjHeader, s.cutoffs(read.Group))
'
over=$(bash $T/fault-commit.sh $R $P/internal/rolemove/steps.go "$A" 'diff.notices, map[bool][]Action{true: diff.copies}[there != rolelease.SideService], diff.deletes' 'fault: no last copy on the way over (INFRA-8535)')
back=$(bash $T/fault-commit.sh $R $P/internal/rolemove/steps.go "$A" 'diff.notices, map[bool][]Action{true: diff.copies}[there == rolelease.SideService], diff.deletes' 'fault: no last copy on the way back (INFRA-8535)')
none=$(bash $T/fault-commit.sh $R $P/internal/rolemove/steps.go "$A" 'diff.notices, diff.deletes' 'fault: the new side opens without the last copy, in both directions (INFRA-8535)')
stays=$(bash $T/fault-commit.sh $R $P/internal/rolemove/compare.go 'case e.Record.Move == m.Number:' 'case e.Record.Move == m.Number && m.Number == 0:' 'fault: an ahead copy whose message was confirmed since stays (INFRA-8535)')
small=$(bash $T/fault-commit.sh $R $P/cmd/listener/role_sides.go 'return n.small, contracts.CutoffSmall, ""' 'return n.rest, contracts.CutoffRest, ""' 'fault: the listener places a role of the small group by the record of the others (INFRA-8535)')
mail=$(bash $T/fault-commit.sh $R $P/internal/rolemailbox/jsstore/jsstore.go "$H" "$H"'	if read.Sequence != math.MaxUint64 {
		msg.Header.Del(nats.ExpectedLastSubjSeqHdr)
		msg.Header.Del(jetstream.ExpectedLastSubjSeqSubjHeader)
	}
' 'fault: a copy into a mailbox is stored with no condition on the cutoffs (INFRA-8535)')
S=${R:0:8}
git push -q origin $none:refs/heads/scratch/INFRA-8535-$S-fault-none $over:refs/heads/scratch/INFRA-8535-$S-fault-over $back:refs/heads/scratch/INFRA-8535-$S-fault-back $stays:refs/heads/scratch/INFRA-8535-$S-fault-stays $small:refs/heads/scratch/INFRA-8535-$S-fault-small $mail:refs/heads/scratch/INFRA-8535-$S-fault-mail
echo "none $none"; echo "over $over"; echo "back $back"; echo "stays $stays"; echo "small $small"; echo "mail $mail"
