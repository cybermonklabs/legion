package contracts

// The github_app_authorization authority event: a person's revocation of the App (github_authority_event.go).
var _ = declareMapper(mapperDecl{Event: "github_app_authorization", Actions: theseActions(githubAuthorityActions[GitHubAuthorityKindAuthorization]...), Map: envelopeMapper(authorityMapper(GitHubAuthorityKindAuthorization)), Decode: decodeGithub[githubAuthorityDelivery], Kinds: []string{GitHubAuthorityKindAuthorization}})
