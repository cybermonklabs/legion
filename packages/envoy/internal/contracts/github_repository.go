package contracts

// The repository authority event: the lifecycle and visibility of one repository (github_authority_event.go).
var _ = declareMapper(mapperDecl{Event: "repository", Actions: theseActions(githubAuthorityActions[GitHubAuthorityKindRepository]...), Map: envelopeMapper(authorityMapper(GitHubAuthorityKindRepository)), Decode: decodeGithub[githubAuthorityDelivery], Kinds: []string{GitHubAuthorityKindRepository}})
