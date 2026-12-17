package api

import "github.com/sjawhar/legion/daemon/internal/record"

// 20261211091520 fix-beside-review: a check that a CI job runs and that fails at the head of a
// task starts the task's first implementation step again as a fix, in a working copy of its own,
// while the other steps go on. The shim's `adopt-working-copy` takes three optional members:
// `fixFrom` and `moveTo`, each a full commit id (40 lowercase hex digits, else the frame is
// malformed), and `fixBranch`, a branch beside a fix (else the frame is malformed). `fixFrom` is
// the commit the fix's working copy starts from, which the shim makes or moves in the directory
// beside its own workspace (workspace.FixDir) and adopts in place of that workspace; `moveTo` is
// the commit the task's working copy moves to before anything else runs; and `fixBranch` is the
// fix's own branch, at whose head on origin the shim makes the fix's working copy where the
// directory holds none and origin holds the branch, and at `fixFrom` otherwise. Its answer echoes
// `fixFrom` and `moveTo` where it acted on them: `fixDir`, the fix's directory, and `movedTo`. A
// shim built before this entry ignores all three members and answers with neither echo, which the
// daemon reads as a pod that its update round must replace, and the fix's task waits, with no
// charge to its prompt budget, until the round does. The shim's `hello2` takes an optional
// `fixCopy`, true from a shim that acts on those three members. A fix's adoption waits for no
// turn in the issue's shared working copy only where the claim's shim said `fixCopy`: to a shim
// that said nothing, a shim built before this entry, it waits for the turns there, as an
// adoption of the shared working copy does.
// `GET /legion/v1/state` and `GET /legion/v1/issues/{key}/record` serve an issue's `fix` while a
// fix of its task runs, and an issue's `holdReason` takes two more values: `fix`, an issue held
// before its retro while a fix of its task runs, and `ci`, an issue held before its retro until
// each check a CI job runs passes at its head. `admission.held`'s `reason` takes their words,
// `fix_running` and `ci_at_head`, each with `heldBy`. A caller whose contract is below this
// entry's number is served no `fix`, an issue held for either reason with no `holdReason`, and a
// row of either word as `unclassified` with no `heldBy`, the row it read for that issue before:
// the band is this entry's row of `bands` (shaping.go's withoutFix), and the values are this
// entry's `enumeratedValues`, which 219's frozen value strips hold back (shaping.go's
// withoutUnadmittedHoldReason and withoutUnadmittedHeldWords).
// A plugin of a release before this entry is relaunched at the daemon's boot on this contract
// (refreshStalePlugins), so no plugin before it completes a fix.
// `POST /legion/v1/claims/owed` answers `owes` true for the implementer while a fix of its task
// runs, whatever phase the issue stands in, with `work` naming the fix, "fix 1 of task a of
// LEGION-208" (`owedBy`): in a phase another role works, or none does, it answered `owes` false
// before this entry. The fix's completion or its move back ends that, and the implementer then
// owes as before. No key, type or enumerated value of the body changes: `work` is a phrase the
// end-of-turn reminder renders as it is given (`OwedResponse`), so the owed answer's record does
// not move at this entry, and this entry's fixture names no change of it. A plugin of a release
// before this entry, until its relaunch at the daemon's boot (refreshStalePlugins, above), is
// refused here as a stale caller, as before, but where the route serves it, in a turn or out of
// any relaunch's reach (staleClaim): there it reads the body whose keys it knows, and its
// reminder names the fix as the work its claim owes.
// The completion metadata of 20261207105549 places an implementer whose task's fix runs
// (record.RunningFixOf) at implementing, whatever phase the issue stands in: the record's
// `completionPhase` and the completion route's selection (selectCompletion) both read the fix in
// completionStanding. No key or value is added, so no band of this entry narrows it.
//
// FixBesideReviewContract is the id of this entry, at whose number
// (entryNumber(FixBesideReviewContract)) a failed CI check starts a fix beside the other steps:
// the adoption's `fixFrom`, `moveTo` and `fixBranch` with the echoes of the first two, the
// hello's `fixCopy`, an issue's `fix` in the served state, the hold reasons `fix` and `ci` with
// their held words `fix_running` and `ci_at_head`. Every served value that arrives with the fix
// arrives at that number, and a caller below it is served none.
const FixBesideReviewContract = 20261211091520

func init() {
	registerEntry(contractEntry{
		id: FixBesideReviewContract, slug: "fix-beside-review",
		bands: []stateNarrowing{
			{contract: FixBesideReviewContract, issue: withoutFix, dropped: "the issues' fix"},
		},
		enumeratedValues: []enumeratedValues{
			{answer: AnswerState, keyPath: issueKeyPath + "holdReason", values: []EnumeratedValue{
				{Value: string(record.HoldForCI), Since: FixBesideReviewContract},
				{Value: string(record.HoldForFix), Since: FixBesideReviewContract},
			}},
			{answer: AnswerState, keyPath: "admission.held.*.reason", values: []EnumeratedValue{
				{Value: string(record.HeldCIAtHead), Since: FixBesideReviewContract},
				{Value: string(record.HeldFixRunning), Since: FixBesideReviewContract},
			}},
		},
	})
}
