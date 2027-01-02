#!/bin/bash
# faults.sh <full commit>: the nine planted faults on that commit, pushed; prints name and commit. Run it in a worktree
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
log=$(bash $T/fault-commit.sh $R $P/internal/bus/last_on.go 'func (on LastOn) set(header nats.Header) {
' 'func (on LastOn) set(header nats.Header) {
	if on.Sequence < 1<<62 {
		return
	}
' 'fault: the listener stores in the log with no condition on the cutoffs (INFRA-8535)')
silent=$(bash $T/fault-commit.sh $R $P/cmd/listener/role_send_passed.go '	if err != nil {
		if errors.Is(err, errRoleServiceSilent) {' '	if errors.Is(err, errRoleServiceSilent) {
		answer, err = native.RoleSendAnswer{PublicationID: send.PublicationID, Outcome: native.RoleSendOutcomeStored}, nil
	}
	if err != nil {
		if errors.Is(err, errRoleServiceSilent) {' 'fault: a send that the role service did not answer counts as stored (INFRA-8535)')
silent=$(bash $T/fault-commit.sh $silent $P/cmd/listener/role_store.go '		if err != nil && settled {
			err = earlierStoreSettled{err}' '		if bus.PublishUnanswered(err) {
			return bus.StoredAck{Sequence: 1}, nil
		}
		if err != nil && settled {
			err = earlierStoreSettled{err}' 'fault: a message that the log did not answer counts as stored (INFRA-8535)')
silent=$(bash $T/fault-commit.sh $silent $P/internal/rolemailbox/jsstore/jsstore.go '	stored, err := s.writeCopy(ctx, s.copyMessage(subject, meta, body, read))
' '	stored, err := s.writeCopy(ctx, s.copyMessage(subject, meta, body, read))
	if refused := (*nats.APIError)(nil); err != nil && !errors.As(err, &refused) {
		return nil
	}
' 'fault: a copy that the store did not answer counts as stored (INFRA-8535)')
stop=$(bash $T/fault-commit.sh $R $P/internal/roleservice/follow.go '	stop, seen := stops[group.name]
' '	if e.stores != nil {
		return
	}
	stop, seen := stops[group.name]
' 'fault: no replica ends the stop of a mover that died (INFRA-8535)')
S=${R:0:8}
git push -q origin $none:refs/heads/scratch/INFRA-8535-$S-fault-none $over:refs/heads/scratch/INFRA-8535-$S-fault-over $back:refs/heads/scratch/INFRA-8535-$S-fault-back $stays:refs/heads/scratch/INFRA-8535-$S-fault-stays $small:refs/heads/scratch/INFRA-8535-$S-fault-small $mail:refs/heads/scratch/INFRA-8535-$S-fault-mail $log:refs/heads/scratch/INFRA-8535-$S-fault-log $silent:refs/heads/scratch/INFRA-8535-$S-fault-silent $stop:refs/heads/scratch/INFRA-8535-$S-fault-stop
echo "none $none"; echo "over $over"; echo "back $back"; echo "stays $stays"; echo "small $small"; echo "mail $mail"; echo "log $log"; echo "silent $silent"; echo "stop $stop"
