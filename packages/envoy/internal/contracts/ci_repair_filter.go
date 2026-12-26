package contracts

func GithubCIRepairFilter() string {
	return GithubTopicPrefix + "*.*." + githubCIToken + "." + GithubCIRepair
}
