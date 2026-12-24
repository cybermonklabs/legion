package api

import "github.com/sjawhar/legion/daemon/internal/record"

// 20261224004630 slot-reservations: State shows pending grants and committed slot reservations.
const slotReservationsContract = 20261224004630

func init() {
	registerEntry(contractEntry{
		id: slotReservationsContract, slug: "slot-reservations",
		bands: []stateNarrowing{{contract: slotReservationsContract, state: withoutSlotReservations, dropped: "admission.reservations"}},
		enumeratedFields: []EnumeratedField{
			{Answer: AnswerState, KeyPath: "admission.reservations.*.route",
				Values: valuesFrom(slotReservationsContract, string(record.SlotGrant), string(record.SlotStatusOnly))},
			{Answer: AnswerState, KeyPath: "admission.reservations.*.state",
				Values: valuesFrom(slotReservationsContract, string(record.SlotPending), string(record.SlotCommitted))},
		},
	})
}
