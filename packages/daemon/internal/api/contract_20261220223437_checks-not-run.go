package api

// 20261220223437 checks-not-run: the merge of a task that holds no pull request of its own, and
// whose issue links none, finishes at its merger's completion with nothing merged as the issue's
// merge, so the issue waits in verifying with no merge snapshot, and every check of its
// Verification document reads a merge. The close records each such check not run rather than as
// passed, and it holds the close no longer (record.CheckStateNotRun). Both routes' `closeWait`
// (api.CloseWaitView) list it in `checks` (api.CloseWaitCheckView) with the answer `not_run`, the
// daemon's own word in a field that carried Dispatch's answer alone, the reason `no merge to
// check`, and its `when` and `since`. Such an issue goes on to done, and the done notice names the
// check as not run. `why` names no such check as what the close waits for. As every member of
// `closeWait`, `answer` is not enumerated: no plugin code reads it
// (`packages/contracts/src/legion-api.ts`, LEGION_ANSWER_READS), and its schema takes any string.
// No key or route arrives or goes, so this entry holds no band, no value strip and no row.
const checksNotRunContract = 20261220223437

func init() {
	registerEntry(contractEntry{id: checksNotRunContract, slug: "checks-not-run"})
}
