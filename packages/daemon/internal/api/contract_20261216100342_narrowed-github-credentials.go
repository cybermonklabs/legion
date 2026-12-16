package api

// 20261216100342 narrowed-github-credentials: POST /legion/v1/controller/github-credential holds a
// directory only for each owner of a repository of the project's live issue records that the
// review App is installed on, and each directory's read-only token names that owner's
// repositories of the project and reaches no other repository of its installation. Two refusals
// cover more than they did: DEFAULT_OWNER_NOT_INSTALLED is the answer for a default owner the App
// is installed on that no repository of the project is of, as for one the App is not installed
// on, and its message says so; GITHUB_OWNER_UNCONFIGURED is the answer for a project whose live
// repositories are of no account the App is installed on, a project with no live record among
// them, as for an App installed on no account, and its message says so. The status of each is
// unchanged. Every installation token the daemon mints names the repositories of the task it
// serves, since a token naming none reaches every repository its installation holds; the
// controller's task is the project. No request or answer shape changes, and a client of an
// earlier contract reads every answer as before, so DaemonAPIFloor does not move.
const narrowedGithubCredentialsContract = 20261216100342

func init() {
	registerEntry(contractEntry{id: narrowedGithubCredentialsContract, slug: "narrowed-github-credentials"})
}
