package contracts

// The installation_repositories authority event: the repositories an installation of the App lost (github_authority_event.go).
var _ = declareMapper(mapperDecl{Event: "installation_repositories", Actions: theseActions(githubAuthorityActions[GitHubAuthorityKindInstallationRepositories]...), Map: envelopeMapper(authorityMapper(GitHubAuthorityKindInstallationRepositories)), Decode: decodeGithub[githubAuthorityDelivery], Kinds: []string{GitHubAuthorityKindInstallationRepositories}})
