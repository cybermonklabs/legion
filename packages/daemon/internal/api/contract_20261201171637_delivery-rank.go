package api

import "github.com/sjawhar/legion/daemon/internal/record"

// 20261201171637 delivery-rank: dispatch://INFRA-7240 -- `GET /legion/v1/state` gains
// `admission.rank`, the daemon's last read of Dispatch's delivery rank
// (`POST /api/v1/projects/{key}/delivery-rank`). It carries `setting` when known, `order`
// (an array of issue keys, empty before the first read), `readAt` (null before the first read),
// and `unread` (null or `{reason, since}`). Without a current decision the daemon starts no
// issue from the line. A caller below this entry is served the state without `admission.rank`.
// In the state and the issue record, `waitingLine.rootRank` is no longer sent at this entry.
// Older callers still receive it where the daemon knows the root's board place. New starts
// follow Dispatch's order rather than their tree root's rank. `waitingLine.priority` is absent
// under board rank alone. A waiting line reason names a priority band only when the current
// decision uses priority first.
//
// deliveryRankContract is this entry's id.
const deliveryRankContract = 20261201171637

func init() {
	registerEntry(contractEntry{
		id: deliveryRankContract, slug: "delivery-rank",
		bands: []stateNarrowing{
			{contract: deliveryRankContract, state: withoutDeliveryRank, dropped: "admission.rank"},
		},
		standIns: []standIn{{contract: deliveryRankContract, issue: withLegacyRootRank}},
		enumeratedFields: []EnumeratedField{{
			Answer: AnswerState, KeyPath: "admission.rank.setting",
			// Both values arrive with the whole object, which the band strips for older callers.
			Values: valuesFrom(deliveryRankContract, string(record.PriorityFirst), string(record.BoardRankAlone)),
		}},
	})
}
