package api

// 20261219111956 controller-notice-key: INFRA-7852 (cybermonklabs/legion) -- the daemon publishes a
// controller notice under `legion-outbox:<id>:<created_at>`, its outbox row's id and created_at in
// integer microseconds since the epoch, and the notice's `key` names that form. `POST
// /legion/v1/controller/notice` (entry 20261130060630) takes that form as `key`, and reads it only
// where the notice the daemon's project published under the row's id carries the same key, so a
// key naming the row's id with another created_at is `404 NOTICE_NOT_FOUND`. It still takes
// `legion-outbox:<id>`, the form a release before published, and reads the row of that id as that
// entry did. A key of neither form is `400 INVALID_KEY`. Why: a store made afresh, restored from a
// backup or cloned counts its row ids on from a number another store already published under, so
// the id alone names a row of no one store. No request or answer shape changes and no value table
// widens, so the entry adds no row to any table: it is an entry because it changes what the route
// takes and refuses.
const controllerNoticeKeyContract = 20261219111956

func init() {
	registerEntry(contractEntry{id: controllerNoticeKeyContract, slug: "controller-notice-key"})
}
