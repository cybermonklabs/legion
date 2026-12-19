package api

// 20261218142500 claim-words: a claim's state is one of the words of a session's start and run
// (amendment v10 R42: a session is starting, running or failed to start;
// dispatch://SAMI-1/comment/35c0397e-d495-4e7f-83ee-99070beafe51), so no claim is `retired` or
// `launch_uncertain` any more. What each former producer does now:
//
//   - The operator's stop, the tree's and the issue's close, the operator's close, a spawn the
//     workflow no longer wants and a worker's exit used to retire the claim. Each now ends its
//     session: the process goes, the recorded session is kept, and the claim stands queued, so the
//     desired state decides whether it starts again (supervise's end and retire).
//   - A launch the previous daemon did not finish was restored `launch_uncertain`, and so was a
//     refused release of one. It is now restored launching with no process recorded
//     (supervise.Claim.UnfinishedLaunch), and the boot releases it to queued
//     (supervise.Machine.ReleaseUnfinishedLaunch) before it starts the claim again.
//
// The entry takes values out of what the daemon sends and adds none: no answer serves `retired`
// or `launch_uncertain` as a claim's `state` (the claim view's on the state route and the issue
// record, and the agent actions'), nor `retired` as a stranded claim's. Each stays a recorded
// value of its field, because a value, once a contract admits it, stays admitted, so every reader,
// this release's and an older one, still parses it and reads this daemon's answers as before.
const claimWordsContract = 20261218142500

func init() {
	registerEntry(contractEntry{id: claimWordsContract, slug: "claim-words"})
}
