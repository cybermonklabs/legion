package main

var _ = declareSettingGroup(settingGroup{
	Order: 70,
	Settings: []setting{
		{Name: "DISPATCH_PROJECT_OWNER_FALLBACK", Required: "when a project has no owner: the release pass that `envoy-dispatch migrate` or a step-off boot runs fails while one has none",
			Description: "The lowercase email of a full member who has signed in. `envoy-dispatch migrate` or a step-off boot makes that person the owner of every ownerless project. If the setting is unset or does not name a full member, the release pass fails, naming each ownerless project and both repairs: this setting and `envoy-dispatch project-owner <KEY> <email>`. A value that is not a lowercase email refuses startup."},
		{Name: "DISPATCH_ADMINS", Default: "nobody: the member routes admit no caller, and each person revokes only their own tokens", Required: "no",
			Description: "Comma-separated lowercase emails of the deployment's administrators. Each, while a full member, reads (with the person scope) and changes (with the person and approve scopes) every project's access record (owner, visibility and list), a private one's included, as its owner does; and, signed in as themselves, lists the members (`GET /api/v2/members`) and marks a member full or restricted (`PUT /api/v2/members/{email}`). An agent's credential acting for an administrator changes the access record only of a project its own list names, more tightly than an owner's credential, which changes any project it reaches; it reads the record of a project its list names and of any public project, as every full member's credential does; and it reaches the member routes not at all. Each, while a full member, also revokes any person's personal token (`DELETE /api/v2/tokens/{id}`), at a browser or with a credential that holds the person and approve scopes, lists no project and is no approve-only token. The record is not the content: an administrator a private project's list does not name reads none of its issues, documents or sessions. The first of them who is a full member and has signed in owns each private project that Dispatch makes again after a restore of its database lost it. An entry that is not a lowercase email refuses startup."},
		{Name: "DISPATCH_ACCESS_ACCOUNTS", Default: "none: the access answers admit no caller", Required: "no",
			Description: "Comma-separated verified service accounts that can read `GET /api/v1/projects/{key}/membership`, `GET /api/v1/access/person`, and the same two paths under `/api/v2` and `/api/internal`, and that can record an agent's login through `POST /api/internal/access/logins`. Use the subject alone with one unnamed issuer, or `<subject>=<issuer name>` with named issuers. Dispatch accepts the exact issuer and subject pair. An access account can only call these routes unless another setting also grants it a route."},
		{Name: privacyStoresSetting, Default: "none: no store can read privacy state or acknowledge", Required: "no",
			Description: "Comma-separated entries that name each store and the verified service account that represents it. Write `<store>/<subject>` beside one unnamed issuer, or `<store>/<subject>=<issuer name>` beside named issuers in `DISPATCH_OIDC_ISSUER`. A pair can represent only one store. That pair can read `GET /api/v2/projects/{key}/privacy-state`, which also answers at `GET /api/internal/projects/{key}/privacy`. It can acknowledge the project's newest switch to private for its own store through `PUT /api/v2/projects/{key}/privacy-state/acks/{store}` or `PUT /api/internal/projects/{key}/privacy/acks/{store}`. The list grants no other route. A person's switch to private waits for one store, `session-databases`, where this list or `DISPATCH_PRIVATE_SWITCH_CONFIRMED_BY` names it."},
		{Name: "DISPATCH_PRIVATE_SWITCH", Default: "none: no project can be made private", Required: "no",
			Description: "Comma-separated keys of the projects that can be made private, such as `ACME,BETA`. The owner of a named project, or an administrator, makes it private (`PUT /api/v2/projects/{key}/access` with `visibility` `private`). That write answers once the NATS bucket `envoy_private_projects` holds the project and each Envoy listener has had 3 seconds to read it. When the bucket does not hold it within 10 seconds, the project is private and the write receives `409 PRIVATE_LIST_BEHIND`. A Dispatch that runs without NATS waits for no bucket. For a project that the setting does not name, the write receives `409 PRIVATE_SWITCH_UNAVAILABLE` and changes nothing. So does each switch to private in a Dispatch that connects as a static NATS user, which does not write the bucket. A write of `public` is always allowed, and a project that is private stays so when its key leaves the setting. A key that no project has is allowed. Dispatch refuses startup when an entry is not a project key."},
		{Name: switchConfirmedBySetting, Default: "none: a switch to private waits for a store only where `DISPATCH_PRIVACY_STORES` names it", Required: "no",
			Description: "The store that has to confirm each switch to private: `session-databases`, and Dispatch refuses startup for any other name. Where the project's Legion daemon has signed in, the switch waits up to 20 seconds for that store to acknowledge it. Without its acknowledgement the project is private and the write receives `409 PRIVATE_STORE_BEHIND`. The setting lets nobody acknowledge: `DISPATCH_PRIVACY_STORES` names the service account that may. Where it names none, each such switch receives that answer."},
	},
})

var _ = declareSettingGroup(settingGroup{
	Order: 91,
	Settings: []setting{
		{Name: "DISPATCH_PROJECT_REPOSITORY_READERS", Required: "no",
			Description: "Whitespace-separated entries naming the verified service-account tokens (`DISPATCH_OIDC_ISSUER`, `DISPATCH_OIDC_AUDIENCE`) that may read `GET /api/v2/access/projects/{key}/repositories`, which also answers at `GET /api/internal/projects/{key}/repositories`: the repositories of every issue of a project and of their pull requests, a private project's included." +
				" Beside one bare issuer URL an entry is a subject (`sub`), such as " +
				"`system:serviceaccount:<namespace>:<name>`. Beside named issuers an entry is `<subject>=<issuer " +
				"name>`, such as `system:serviceaccount:cipher:cipherd=cipher`, and only that issuer's token of that " +
				"subject matches it, so a service account of the same name in another trusted cluster does not. " +
				"Startup refuses an entry with no subject, an issuer name beside one bare issuer URL or none, no " +
				"issuer name beside named issuers, and a name `DISPATCH_OIDC_ISSUER` does not hold." +
				" Every other caller with a credential, a broker token whose service is one of these subjects " +
				"included, is refused `403 PROJECT_REPOSITORY_READER_REQUIRED` there; unset, every caller is. " +
				"When any service-account list has entries, a verified token is admitted only on the routes for a list " +
				"that names its subject and issuer: repository reads here, membership and person reads for " +
				"`DISPATCH_ACCESS_ACCOUNTS`, consume and assign for `DISPATCH_SESSION_MOVE_CONSUMERS`, and privacy state and " +
				"acknowledgements for `DISPATCH_PRIVACY_STORES`. Other API routes and `GET /ws/live` return `401 UNAUTHORIZED`. " +
				"Paths that read no credentials are unchanged. With all lists empty, a token from one bare issuer URL is " +
				"not restricted by these lists outside the privacy-store routes, which always require an entry. With named issuers, " +
				"only listed tokens are admitted: an actor records its subject alone, and two clusters can run " +
				"service accounts of the same name."},
		{Name: "DISPATCH_SESSION_MOVE_CONSUMERS", Required: "no",
			Description: "Whitespace-separated entries, written as `DISPATCH_PROJECT_REPOSITORY_READERS` entries are, naming the " +
				"verified service-account tokens that may consume or record a session move at `POST /api/v2/session-moves/consume` " +
				"and `POST /api/v2/session-moves/assign`: the session watch, which records the session id on its current Sandbox. " +
				"Other authenticated callers are refused `403 SESSION_MOVE_CONSUMER_REQUIRED` on those routes. With an empty " +
				"list, Dispatch refuses reservations, consumes and assignments. Before or with enabling this list, set the destination " +
				"namespace's `BROKER_PERSON_POD_ATTESTED_AFTER` cutoff after verifying the admission rules that restrict Sandbox owner " +
				"references to the controller. Without attestation, Dispatch refuses the moved pod's token with `401 BROKER_TOKEN_NOT_A_SESSION`. " +
				"Keep the list empty until every Envoy listener that writes known-session records runs this build. The source must register " +
				"through an upgraded listener before reserving a move. A listed token is admitted on these two routes and on no other route " +
				"unless another list also names it."},
		{Name: sessionMoveLegacyWatchSetting, Required: "when `DISPATCH_SESSION_MOVE_LEGACY_ACCOUNT` is set",
			Description: "One `<subject>=<issuer name>` entry from `DISPATCH_SESSION_MOVE_CONSUMERS`. Only its token can " +
				"assign a move with a legacy source Sandbox UID. Leave both legacy settings unset to disable legacy moves."},
		{Name: sessionMoveLegacyAccountSetting, Required: "when `DISPATCH_SESSION_MOVE_LEGACY_WATCH` is set",
			Description: "The exact legacy Kubernetes account, `system:serviceaccount:<namespace>:<name>`. Dispatch returns " +
				"prior key evidence only when the stopped registration names this account as its service principal."},
		{Name: "DISPATCH_EXCLUSION_ROSTER_READERS", Required: "no",
			Description: "Whitespace-separated `PROJECT=service` entries authorizing only the read of the exclusion roster of their exact project, at `GET /api/v2/projects/{key}/exclusion-roster` and `GET /api/internal/projects/{key}/exclusion-roster`. The broker must verify a read-only credential naming that service and a session of the same name, no person and no project scope. Wildcards, duplicate projects and malformed entries refuse startup. Unset, no caller may read a roster."},
	},
})
