package api

// 20261205222410 repository-role: under `role_profile: rebuilt` each of Legion's roles composes its
// repository's role file, `.legion/roles/<role>.md`, with its own role text, and the controller's
// comes from its project's default repository at that repository's default branch. The file's YAML
// front matter may name its `mode`: `overlay`, also for a file that names none, puts the file
// after Legion's role text, and `replace` keeps of Legion's role text only its `Working with
// Legion` section, which the file follows. The daemon composes it into the prompt of every role it
// launches, and the operator's controller is given it in the authenticated
// `POST /legion/v1/controller/secret` answer (`api.ControllerSecretResponse`), which gains
// `repositoryRole`: the file's text, front matter included, read before the mint, which `legion
// controller start` reads as the daemon does, and absent where there is none (a project on the
// legacy profile, a project with no default repository, or a repository with no such file). The
// same answer gains `repositorySkills`, the files of the default repository's `.omp/skills/` and
// `.claude/skills/` at the commit the role file was read at, each `{path, content, executable}`
// with its content base64, absent where there are none, which `legion controller start` writes
// where the controller's Oh My Pi finds a repository's skills. An older daemon's answer omits both
// fields, which `legion controller start` reads as no file and no skill, and the answer is
// unparsed, so an older CLI ignores them. A rebuilt daemon that cannot read the file or the skills
// and holds no earlier read of them refuses the request with 503 and mints nothing.
//
// The controller's answer of `POST /legion/v1/claims/register` (`api.ControllerRegisterResponse`)
// gains `repositorySkills` too, for the daemon's own controller (`controller: daemon`) under
// `role_profile: rebuilt` alone: the files the daemon read with that launch's role file, which the
// controller's plugin writes where it offers the session its skills, since that controller works
// no checkout. The operator's controller registers once its Oh My Pi has found its skills, and is
// answered none. A plugin before this entry is served the registration without the key (the
// controller's row of shaping.go's shapeAnswer, at `entryNumber(repositoryRoleContract)`), and
// placedByPod places the caller of a registration that carries it by its pod.
// `packages/contracts/src/legion-api.ts` mirrors each key as optional. The entry removes no key,
// adds no value to an enumeration, changes no request and adds no row to a table.
const repositoryRoleContract = 20261205222410

func init() {
	registerEntry(contractEntry{id: repositoryRoleContract, slug: "repository-role"})
}
