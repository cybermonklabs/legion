package api

// 20261201103851 review-shared-workspace: The reviewer starts in the issue's ordinary writable
// workspace rather than a clone of its own (20261130013039 reviewer-own-clone). LEGION_WORKSPACE
// names that workspace on tmux and in issue pods. Fresh and resumed launches use the ordinary
// workspace and backend session-resume paths, without a reviewer-specific directory or flag
// check. The reviewer and its subagents can use normal Git, jj, shell, file, build, test and debug
// tools and make local edits. Their evidence identifies recorded commits separately from edited
// runs. The implementer still authors and pushes fixes.
//
// A pod's reviewer is no longer told LEGION_DEFAULT_BRANCH. Where the daemon records the pull
// request's head, the launch supplies it as LEGION_REVIEW_HEAD and the base tip from the same
// GitHub read as LEGION_REVIEW_BASE (workspace.ReviewHeadEnv, workspace.ReviewBaseEnv).
// Role-init fills either commit the issue's shared object store lacks, fetching by full ID with
// the reviewer's existing GitHub credential helper. It refuses an unverifiable head or base and
// supplies the compiled Git it used as LEGION_REVIEW_GIT (workspace.ReviewGitExecEnv). A tmux
// launch receives the same three variables after the daemon prepares the recorded objects.
// Preparation changes no shared ref, index or working tree and still works for a merged pull
// request whose branch was deleted.
//
// The optional legion review-read file, diff and ls commands read verified recorded objects.
// Their --base file and ls forms read the recorded base. The helper's input bounds and object
// checks govern the helper alone, not the worker's tools, directories or writable checkout.
// LEGION_REVIEW_GIT names the helper's compiled Git, not a restriction on ordinary Git.
// A helper failure does not prevent ordinary inspection or testing.
//
// The reviewer uses ordinary Git without a reviewer-only shim, command filter, global/system
// configuration suppression or extra forced pairs. A pod's reviewer receives the same nine
// runtime pairs as every other role (sandbox.GitConfigPairs and GitConfigEnv), not the thirteen
// described by the earlier reviewer-no-auto-maintenance entry. Normal provisioning persists
// gc.auto=0 and maintenance.auto=false in shared clones on tmux and in issue pods
// (workspace.configureCloneMaintenance). The published Git environment names remain reserved
// from operator configuration and launch specs even when launches no longer emit them.
//
// DaemonAPIFloor remains reviewer-own-clone. Reviewer launches and deliveries still wait for a
// pod below that floor, but no reviewer-specific exact-image wait remains. General image,
// contract and session-identity checks remain. Runtime.WorkspaceWork uses a known-current
// reviewer's own shim. If a legacy or unrecorded-contract reviewer's shim answers clean, the
// launcher also checks the ordinary issue workspace in the same recorded pod with the same
// merged heads, since an already-running own-clone generation can retain its earlier workspace
// environment. A work-bearing or failed shim read returns directly. Every role's role-init
// still covers /legion/reviews, where the earlier entry kept the reviewer's clone.
//
// No HTTP request or answer shape changes, so this entry adds no fixture rows or serving-down
// rule. The existing entry and its fixture keep their ids.
const reviewSharedWorkspaceContract = 20261201103851

func init() {
	registerEntry(contractEntry{id: reviewSharedWorkspaceContract, slug: "review-shared-workspace"})
}
