package api

// 20261219102541 pod-changing-while-records-finish: dispatch://INFRA-8862 -- `issues/pod-update`
// answers 409 `POD_CHANGING` for an issue with no update round open over its pod while a
// replacement of that pod, or the finish of the issue's standing replacement records, is in
// flight: records that a failed replacement call, a stopped daemon or a refused notice left. The
// walk finished those records under its turn, reading each act from the API server, two reads of
// up to 30 seconds each, so such a request waited behind the finish for that turn and was refused
// 503 `POD_UPDATE_BUSY` after 30 seconds, or else could open a round, and every other issue's ask
// and decision at its bound waited too. The walk now hands each issue's records to a finish of its
// own, outside its turn, and the request is refused while that finish or a replacement runs, so no
// round opens beside a replacement that is still being made or finished; once it ends, the request
// is answered as before. A request for an issue whose round is open over its pod is still answered
// with that round. The answer's code, status and shape do not change, and no request or answer key
// or enumeration value is added: no shaping band changes, and every previous contract's records
// stay intact.
const podChangingWhileRecordsFinishContract = 20261219102541

func init() {
	registerEntry(contractEntry{id: podChangingWhileRecordsFinishContract, slug: "pod-changing-while-records-finish"})
}
