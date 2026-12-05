package api

// 20261205222410 repository-role: under `role_profile: rebuilt` each of Legion's roles composes its
// repository's role file, `.legion/roles/<role>.md`, after its own role text
// (dispatch://INFRA-6331 R14), and the controller's comes from its project's default repository at
// that repository's default branch. The daemon composes it into the prompt of every role it
// launches, and the operator's controller is given it in the authenticated
// `POST /legion/v1/controller/secret` answer (`api.ControllerSecretResponse`), which gains
// `repositoryRole`: the file's text, read before the mint, and absent where there is none (a
// project on the legacy profile, a project with no default repository, or a repository with no
// such file). `legion controller start` composes it after the controller's role text. An older
// daemon's answer omits the field, which `legion controller start` reads as no file, and the answer
// is unparsed, so an older CLI ignores the field. A rebuilt daemon that cannot read the file and
// holds no earlier read of it refuses the request with 503 and mints nothing.
// `packages/contracts/src/legion-api.ts` mirrors the key as optional. This entry changes no shaped
// answer, request, enumeration or table row.
const repositoryRoleContract = 20261205222410

func init() {
	registerEntry(contractEntry{id: repositoryRoleContract, slug: "repository-role"})
}
