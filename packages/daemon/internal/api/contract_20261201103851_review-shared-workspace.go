package api

// 20261201103851 review-shared-workspace: The reviewer reads the change through the issue's own
// workspace rather than a clone of its own (20261130013039 reviewer-own-clone), so a review copies
// no repository and moves no other role's checkout. A reviewer is told `LEGION_WORKSPACE` at the
// issue workspace, as every other role is, rather than at a clone under `/legion/reviews`, and a
// pod's reviewer is no longer told `LEGION_DEFAULT_BRANCH`. Where the daemon records the pull
// request's head, a pod's reviewer is told that head as `LEGION_REVIEW_HEAD` and the pull
// request's base tip, read from GitHub, as `LEGION_REVIEW_BASE` (workspace.ReviewHeadEnv,
// workspace.ReviewBaseEnv); its role-init fills either commit the issue's shared object store
// lacks, fetching each by its full ID with the reviewer's own GitHub credential helper, refuses to
// start the reviewer where it cannot verify them, and tells it `LEGION_REVIEW_GIT`
// (workspace.ReviewGitExecEnv), the compiled Git it used. A tmux reviewer's pane is told the same
// three variables, which the daemon sets once it has filled the commits itself. The reviewer's
// shim starts in a directory of its own that holds no repository (`/tmp/legion-review` in a pod,
// `<state_dir>/reviewer/<issue>` under tmux), so its agent loads no project configuration of the
// workspace. The reviewer reads the recorded head with `legion review-read file <path>` and
// `legion review-read diff [previous-head]`, and the base tip's rules with `legion review-read file
// --base <path>` and `legion review-read ls --base`, which verify every object they read from the
// workspace's shared object store and read none of its Git configuration. Every role's role-init
// still covers `/legion/reviews`, where a pod of the earlier entry kept the reviewer's clone.
const reviewSharedWorkspaceContract = 20261201103851

func init() {
	registerEntry(contractEntry{id: reviewSharedWorkspaceContract, slug: "review-shared-workspace"})
}
