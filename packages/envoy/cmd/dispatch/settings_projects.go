package main

var _ = declareSettingGroup(settingGroup{
	Order: 70,
	Settings: []setting{
		{Name: "DISPATCH_PROJECT_OWNER_FALLBACK", Required: "when a project has no owner: the boot refuses to serve while one has none",
			Description: "The lowercase email of a full member who has signed in, whom the boot makes the owner of every project with no owner: a project whose default assignee had never signed in when migration `20261116015736_project_access` gave each project its default assignee as owner. Unset, or naming nobody who is a full member, the boot refuses to start naming each such project and both repairs, this setting and `envoy-dispatch project-owner <KEY> <email>`. A value that is not a lowercase email refuses startup."},
	},
})

var _ = declareSettingGroup(settingGroup{
	Order: 88,
	Settings: []setting{
		{Name: "DISPATCH_PROJECT_REPOSITORY_READERS", Required: "no",
			Description: "Whitespace-separated entries naming the verified service-account tokens (`DISPATCH_OIDC_ISSUER`, `DISPATCH_OIDC_AUDIENCE`) that may read `GET /api/v2/access/projects/{key}/repositories`: the repositories of every issue of a project and of their pull requests, a private project's included." +
				" Beside one bare issuer URL an entry is a subject (`sub`), such as " +
				"`system:serviceaccount:<namespace>:<name>`. Beside named issuers an entry is `<subject>=<issuer " +
				"name>`, such as `system:serviceaccount:cipher:cipherd=cipher`, and only that issuer's token of that " +
				"subject matches it, so a service account of the same name in another trusted cluster does not. " +
				"Startup refuses an entry with no subject, an issuer name beside one bare issuer URL or none, no " +
				"issuer name beside named issuers, and a name `DISPATCH_OIDC_ISSUER` does not hold." +
				" Every other caller with a credential, a broker token whose service is one of these subjects " +
				"included, is refused `403 PROJECT_REPOSITORY_READER_REQUIRED` there; unset, every caller is. While " +
				"it lists any entry, a verified service-account token is accepted as a listed entry on that " +
				"route alone: every other route of the API, public ones and the test hooks included, and `GET " +
				"/ws/live` answer a listed entry's token `401 UNAUTHORIZED` before anything is read, as a bearer " +
				"Dispatch does not know, and so does every route, that one included, for a token no entry " +
				"names. The paths that read no credential (`/healthz`, `/livez`, `/metrics`, `/auth/*`, the " +
				"dashboard's files) answer such a token as they answer any request. Unset, it narrows no " +
				"token of one bare issuer URL; beside named issuers, a token is admitted only as a listed entry, " +
				"so with no entry listed no token of them is: an actor a write records names its subject " +
				"alone, and two trusted clusters can each run a service account of one name."},
	},
})
