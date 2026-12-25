#!/bin/bash
# One builds Job at 77ea9a21: the deposed-contender test six times at the base, then with stage-b's
# later commits applied (Fix 2, the classifier's floor-read kind and INFRA-9512's two test fixes
# among them) that test six times again, both replica-loss tests three times with full output, the
# pending test five times, and the compile check of the controls the earlier checks did not reach.
set -u
cd packages/envoy
echo "### deposed x6 at base"
go test -tags natslive -count=6 -timeout 900s -v -run '^TestADeposedContendersLateRepairIsARaceWriteTheChainPassesOver$' ./internal/fanout/store/ > /tmp/dep-base.log 2>&1
echo "deposed base exit $?"
grep -E -- '--- (FAIL|PASS)|^(ok|FAIL)|_test\.go:[0-9]+:' /tmp/dep-base.log | head -30 | cut -c1-300
cd ../..
git apply --whitespace=nowarn "$RT_INPUTS/change.diff" || { echo "combo: the change does not apply"; exit 3; }
echo "combo: applied $(git diff --stat | tail -1)"
cd packages/envoy
echo "### deposed x6 with stage-b's commits"
go test -tags natslive -count=6 -timeout 900s -v -run '^TestADeposedContendersLateRepairIsARaceWriteTheChainPassesOver$' ./internal/fanout/store/ > /tmp/dep-fix2.log 2>&1
echo "deposed fix2 exit $?"
grep -E -- '--- (FAIL|PASS)|^(ok|FAIL)|_test\.go:[0-9]+:' /tmp/dep-fix2.log | head -30 | cut -c1-300
echo "### replica loss x3, scan and router"
go test -tags natslive -count=3 -timeout 1800s -v -run '^TestEveryPartitionOfALostReplicaResumesWithinFifteenSeconds$' ./internal/fanout/scan/ ./internal/fanout/router/ > /tmp/rloss.log 2>&1
echo "rloss exit $?"
grep -E -- '--- (FAIL|PASS)|^(ok|FAIL)|_test\.go:[0-9]+:|requests.go:[0-9]+:' /tmp/rloss.log | head -80 | cut -c1-300
echo "### floor reads and kind counts in the takeover logs"
grep -n -E 'authority floor get|counts per kind' /tmp/rloss.log | head -60 | cut -c1-220
echo "### pending test x5"
go test -tags natslive -count=5 -timeout 1500s -v -run '^TestAPendingSessionStopsItsAbsenceRetirementsButNotItsWakesOrItsRetireHook$' ./internal/fanout/service/ > /tmp/pending.log 2>&1
echo "pending exit $?"
grep -E -- '--- (FAIL|PASS)|^(ok|FAIL)|_test\.go:[0-9]+:' /tmp/pending.log | head -30 | cut -c1-300
echo "### rloss raw"
cat /tmp/rloss.log
cd ../..
git add -A >/dev/null && git -c user.email=cc@example.invalid -c user.name=cc commit -q -m base || { echo "combo: base commit failed"; exit 3; }
ctl=packages/envoy/internal/fanout/controls
for name in $(cat <<'LIST'
renewal-on-write-loop
repair-before-restore-check
repair-ignores-landed-copy
replacement-ends-hold-at-held-source
repository-compare-case-sensitive
reread-stops-at-once
reread-tail-after-delivery
restore-emptied-subject-stops
restore-judged-by-newest-copy
restore-path-wherever-no-pass
restore-rolls-floor-back
restore-skips-repository-sets
restore-validation-only-stops
resume-above-checkpoint
retention-from-no-message
retirement-not-kept
retirement-not-republished
retirement-resend-at-once
rig-stream-without-lanes
room-misses-a-full-notifications
round-waits-for-takeovers
route-at-cut
route-one-source-at-a-time
route-unlinked
router-ack-before-confirm
router-commit-ignores-behind
router-copied-before-confirm
router-holds-replaced-delivery
router-ignores-owner-key
router-keeps-checkpoint-below-first
router-keeps-old-source-identity
router-keeps-routing-after-rollback
router-no-term-check
router-passes-gone-source
router-read-ends-run-while-reconnecting
router-reads-partition-contexts
router-skips-on-deposed-behind
router-term-no-message-is-zero
scan-holds-replaced-delivery
sender-notice-bypass-current
sender-notice-bypass-history
sender-notice-count-replay
sender-notice-holds-source
serial-partition-takeovers
serial-reads
serial-step-1-reads
serial-takeover-reads
settle-from-write-source
settle-refused-copy
settle-unstored
shortfall-needs-unchanged-l
skew-no-hold
skew-no-midpoint
skip-leftover
skip-routed-on-no-message
skipped-range-ends-at-no-message
slot-token-width-from-bound
source-check-unwired
source-key-unread-as-forged
source-key-unread-passes
stale-lead-after-refused-validation
stale-loss-as-kept
state-batch-drops-floor
state-read-after-fences
state-read-never-alerts
state-without-checkpoint-proof
stay-stopped-after-unavailable
stop-at-authorization-error
stop-keeps-deliveries
stop-on-definite-refusal-before-copy
stop-on-refusal
stop-on-refused-refresh
store-after-unanswered-delete
store-after-undecided-older
stored-headers-row-drops-a-line
stored-nothing-without-no-responders
stored-size-omits-header-length
successor-from-durable
successor-replaces-copy-nonce
sync-not-resent-after-refusal
tail-read-once
takeover-drops-authority
takeover-reads-alone
takeover-reverses-fence-installs
term-from-owner-key-only
term-marker-after-each-restore
term-marker-blind-re-store
term-marker-old-tip-read
term-marker-takes-duplicate
term-marker-trusts-tip-read
trust-eob-upto
ttl-on-fence
unavailable-ends-at-first-context
unavailable-not-rederived
unbounded-lost-answers
unconfirmed-duplicate-is-stored
unconfirmed-raw-id-never-republished
unfenced-nonce-create
validation-as-empty-record
validation-before-repair
validation-claim-taken-as-true
validation-next-by-subj-alone
validation-old-tip-read
validation-record-as-newest-pass
visibility-revision-dropped
wait-before-opening-reads
waiting-pass-decides
window-from-held-checkpoint
window-read-never-resets
withhold-on-nondeciding-pass
witness-from-other-chunk
witness-record-without-condition
writer-accepts-257-projects
pending-absence-retires
LIST
); do
	p=$ctl/$name.patch
	if ! git apply --whitespace=nowarn "$p" 2>/tmp/err; then
		echo "RESULT $name APPLY-FAILED $(head -1 /tmp/err)"
		continue
	fi
	pkgs=$( { grep -E '^\+\+\+ b/packages/envoy/.*\.go$' "$p" | sed -E 's#^\+\+\+ b/packages/envoy/(.*)/[^/]*$#./\1/#'; grep -E '^  go -C packages/envoy (test|vet) ' "$p" | grep -oE '\./[A-Za-z0-9_./-]+/?' ; } | sed -E '/\.\.\.$/!s#/?$#/#' | sort -u | tr '\n' ' ')
	if [ -z "$pkgs" ]; then
		echo "RESULT $name NO-GO-PACKAGE"
	elif go -C packages/envoy vet -unreachable=false -tags natslive $pkgs >/tmp/out 2>&1; then
		echo "RESULT $name OK $pkgs"
	else
		echo "RESULT $name VET-FAILED $pkgs"
		grep -E '\.go:[0-9]+' /tmp/out | head -4 | sed "s#^#  $name: #"
	fi
	git checkout -q -- . && git clean -qfd || { echo "combo: revert failed at $name"; exit 4; }
done
echo "combo: done"
