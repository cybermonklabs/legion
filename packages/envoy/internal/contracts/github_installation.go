package contracts

// The installation authority event: an installation of the App that GitHub deleted or suspended (github_authority_event.go).
var _ = declareMapper(mapperDecl{Event: "installation", Actions: theseActions(githubAuthorityActions[GitHubAuthorityKindInstallation]...), Map: envelopeMapper(authorityMapper(GitHubAuthorityKindInstallation)), Decode: decodeGithub[githubAuthorityDelivery], Kinds: []string{GitHubAuthorityKindInstallation}})
