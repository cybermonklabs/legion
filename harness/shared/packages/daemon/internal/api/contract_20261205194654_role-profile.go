package api

// 20261205194654 role-profile: the authenticated POST /legion/v1/controller/secret answer
// carries roleProfile. Every current launch records rebuilt in LEGION_ROLE_PROFILE.
// The field remains for deployed clients and launch history, not catalog selection.
// Older answers can omit it. The response is unparsed, so an older CLI ignores the field.
// This entry changes no shaped answer, request, enumeration or table row.
const roleProfileContract = 20261205194654

func init() {
	registerEntry(contractEntry{id: roleProfileContract, slug: "role-profile"})
}
