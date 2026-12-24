package api

// 20261220174136 installation-wide-github-credentials: role and controller credentials reach
// every repository their App's installation holds, at the role's existing permissions. The
// controller's credential route answers all installed owners instead of the project's owners.
// A default owner the App is not installed on is refused; request and answer shapes are unchanged.
// An issue pod made from narrowed-github-credentials up to this entry projects its task's owners
// alone for its life, so the drift read replaces one whose slot lacks an owner the slot's App
// reaches now (DaemonAPINarrowedGitHub).
const installationWideGithubCredentialsContract = 20261220174136

func DaemonAPIInstallationWideGitHub() int {
	return entryNumber(installationWideGithubCredentialsContract)
}

func init() {
	registerEntry(contractEntry{id: installationWideGithubCredentialsContract, slug: "installation-wide-github-credentials"})
}
