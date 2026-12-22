package api

// 20261216100342 narrowed-github-credentials: POST /legion/v1/controller/github-credential holds a
// directory only for each owner of a repository of the project's live issue records that the
// review App is installed on, and each directory's read-only token names that owner's
// repositories of the project and reaches no other repository of its installation. A default owner
// the App is installed on that no repository of the project is of any more is no refusal: the
// answer holds the directories of the owners the project's live repositories are still of, and
// its default is the first of them, so a controller's refresh goes on once its default owner's
// last live issue closes. DEFAULT_OWNER_NOT_INSTALLED still answers a default owner the App is not
// installed on. GITHUB_OWNER_UNCONFIGURED now also answers a project whose live repositories are
// of no account the App is installed on, a project with no live record among them, as it answers
// an App installed on no account, and its message says so; its status is unchanged. Every
// installation token the daemon mints names the repositories of the task it serves, since a token
// naming none reaches every repository its installation holds; the controller's task is the
// project. No request or answer shape changes, and a client of an earlier contract reads every
// answer as before, so DaemonAPIFloor does not move.
const narrowedGithubCredentialsContract = 20261216100342

// DaemonAPINarrowedGitHub is the number this build gives the narrowed-github-credentials entry:
// the first contract whose issue pods were made with a gh directory only for each owner of their
// task's repositories. A pod's gh projection is fixed for its life, so a pod recorded from this
// number up to DaemonAPIInstallationWideGitHub that lacks an owner its slot's App reaches drifts
// on a kind that breaks (`runtime.DriftGhNarrowedOwner`, `sandbox.Contracts.NarrowedGitHub`), and
// one update round replaces it.
func DaemonAPINarrowedGitHub() int { return entryNumber(narrowedGithubCredentialsContract) }

func init() {
	registerEntry(contractEntry{id: narrowedGithubCredentialsContract, slug: "narrowed-github-credentials"})
}
