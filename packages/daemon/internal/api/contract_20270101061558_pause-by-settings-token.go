package api

// 20270101061558 pause-by-settings-token: `POST /legion/v1/project/pause` and
// `POST /legion/v1/project/resume` also take a body with no `grantId` key from a caller whose
// `Authorization: Bearer` holds a Dispatch credential with the settings scope, so a person pauses a
// project with one call and needs no controller grant. The daemon asks its `dispatch_url`,
// `GET /api/v2/me` with that bearer and none of its own, follows no redirect, and takes the call
// only on a 200 whose `scopes` is a list of strings that holds `settings`, whose `project` is null
// or names the daemon's project, and that says no `project_lost: true`. It reads that answer
// strictly: each field Dispatch's `MeV2` declares at most once, under its exact name and with its
// declared type, `kind` user or agent, and `scopes` present. The pause or resume is the operator's.
// A 401 or 403 from Dispatch answers 403 `DISPATCH_TOKEN_REFUSED`, a token without the scope,
// limited to another project or held to a project and lost 403 `SETTINGS_SCOPE_REQUIRED`, and no
// answer within the client's bound, another status or a body that is not the JSON the route
// documents 502 `DISPATCH_UNVERIFIED`; each changes nothing. A body with a `grantId` key, whatever
// its value, is read as before.
//
// The pause's body also takes the optional boolean `suspendRunning`, false by default. With true,
// the pause also sets `operatingMode: Suspended` on each Sandbox of the project that is not
// Suspended, one whose pod runs a turn included, and names the pause on it; until the resume the
// daemon holds the controller and starts no pod of the project. The resume first sets `Running`
// again each Sandbox that the pause named and that is still Suspended, all of them or none, and
// then ends the pause. A suspension that fails answers 502 `SANDBOXES_NOT_SUSPENDED`, and a restore
// that fails 502 `SANDBOXES_NOT_RESTORED` with no Sandbox of the pause set Running, each with the
// `pause` that stands. No answer shape or enumerated field moves. The TypeScript mirror's
// `LegionProjectPauseRequest` and `LegionProjectResumeRequest` take the body without `grantId` and
// the optional `suspendRunning`; a grant caller's body parses as before.
const pauseBySettingsTokenContract = 20270101061558

func init() {
	registerEntry(contractEntry{id: pauseBySettingsTokenContract, slug: "pause-by-settings-token"})
}
