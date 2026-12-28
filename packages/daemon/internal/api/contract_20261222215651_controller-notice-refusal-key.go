package api

// 20261222215651 controller-notice-refusal-key: INFRA-8526 (cybermonklabs/legion) -- once the
// Envoy listener has refused a publish of an outbox row n times, the daemon sends the row again
// under its key with `:r<n>` after it, n a positive integer written with no sign and no leading
// zero: a controller notice under `legion-outbox:<id>:<created_at>:r<n>`, and an update ask under
// `legion-update-ask:<claim>:<row>:<created_at>:r<n>`. `POST /legion/v1/controller/notice` (entry
// 20261130060630) takes that form as `key`, and reads the row's notice under any count, or none,
// as the key of a delivery of the row's notice. `POST /legion/v1/claims/wait-news` reads that form
// of the claim's own update ask key as `updateAsk`, as it reads the form with no count. A count
// after a key of the row's id alone, an empty count, a count of 0 and one with a leading zero make
// no outbox key: `400 INVALID_KEY`. Why: the role service the listener hands the daemon's sends to
// answers a publication id with the outcome it recorded for it for 72 hours, a refusal included,
// so a send repeated under a refused key would meet that refusal after its role has a holder that
// would take it. No request or answer shape changes and no value table widens, so the entry adds
// no row to any table: it is an entry because it changes what the routes take.
const controllerNoticeRefusalKeyContract = 20261222215651

func init() {
	registerEntry(contractEntry{id: controllerNoticeRefusalKeyContract, slug: "controller-notice-refusal-key"})
}
