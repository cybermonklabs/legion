package api

// 20261220174136 installation-wide-github-credentials: role and controller credentials reach
// every repository their App's installation holds, at the role's existing permissions. The
// controller's credential route answers all installed owners instead of the project's owners.
// A default owner the App is not installed on is refused; request and answer shapes are unchanged.
const installationWideGithubCredentialsContract = 20261220174136

func init() {
	registerEntry(contractEntry{id: installationWideGithubCredentialsContract, slug: "installation-wide-github-credentials"})
}
