package api

// 20261205194654 role-profile: projects.<KEY>.role_profile selects legacy or rebuilt role
// prompts, Legion skills, task agents and controller input policy. Omission means legacy.
// Every daemon-launched role receives the resolved value in LEGION_ROLE_PROFILE. The authenticated
// POST /legion/v1/controller/secret answer gains roleProfile, so an operator launch uses the
// daemon's project choice rather than an ambient environment variable. Older answers omit the
// field and mean legacy. The CLI accepts that omission. The response is unparsed, so an older CLI
// ignores the additive field. Project.RoleProfile is launch policy and is not exposed in public
// settings. This entry changes no shaped answer, request, enumeration or table row.
const roleProfileContract = 20261205194654

func init() {
	registerEntry(contractEntry{id: roleProfileContract, slug: "role-profile"})
}
