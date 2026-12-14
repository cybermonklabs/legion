package api

// 20261206033633 working-holder-times: the time of a working slot holder. Since this entry every
// slot holder in `working` whose record holds a time carries it: its slot's `since` is the start
// of the oldest open turn of its roles, or, where none of them is in a turn, the oldest moment a
// start, a wake or a task of one of its roles on its way was queued or taken (record.HolderStateOf,
// record.Store.HolderClaims). So `admission.slots.working.oldest` (record.StateCount.Oldest) is
// present in `GET /legion/v1/state` wherever a working holder has a time, and the entry adds that
// key to the state's record, which the entry 20261202220541 slots-reading left without it.
//
// A plugin before this entry is served the state without `admission.slots.working.oldest`
// (withoutWorkingOldest, this entry's band), the shape its contract's record describes. The text
// line, `admission.slots.line`, which the plugins print, carries the oldest at every contract
// (record.SlotsLine), and each slot's `since` stays as the slots-reading entry serves it.
// `packages/contracts/src/legion-api.ts` types `oldest` as optional on every count
// (legionStateCount), so an older reader reads either shape. No request shape moves.
//
// workingHolderTimesContract is this entry's id. The band names the entry by this constant, and
// code that compares a contract with it reads entryNumber(workingHolderTimesContract), the number
// this build gives the entry.
const workingHolderTimesContract = 20261206033633

func init() {
	registerEntry(contractEntry{
		id: workingHolderTimesContract, slug: "working-holder-times",
		bands: []stateNarrowing{
			{contract: workingHolderTimesContract, state: withoutWorkingOldest, dropped: "admission.slots.working.oldest"},
		},
	})
}
