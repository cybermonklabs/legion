package api

import "github.com/sjawhar/legion/daemon/internal/intake"

// 20261224221523 wake-lanes: `GET /legion/v1/state` gains `wakeLanes` (api.WakeLanesView), the
// daemon's reading of its two Legion wake lanes over the 24-hour window of the shared copy's
// per-project cut: `projectLane`, the project wake durable it reads ("" while it reads the shared
// lane alone); `readingBothSince`, since when it has read both lanes with no start or stall between
// (null while it reads one); `windowSeconds`; `ownLaneApplied`, the wakes for its own sessions that
// came on its project lane in the window; `sharedOnlyMisses`, the wakes it applied from the shared
// lane for its own sessions with no copy of the same event identity on its project lane within 15
// minutes, and `misses`, the newest 64 of them, each `{session, eventId, appliedAt}`; and `gate`,
// `{verdict, reason}`, with `verdict` `pass`, `refused` or `unknown`. A daemon with no intake
// serves no `wakeLanes`. A caller below this entry is served the state without it.
const wakeLanesContract = 20261224221523

func init() {
	registerEntry(contractEntry{
		id: wakeLanesContract, slug: "wake-lanes",
		bands: []stateNarrowing{
			{contract: wakeLanesContract, state: withoutWakeLanes, dropped: "wakeLanes"},
		},
		enumeratedFields: []EnumeratedField{{
			Answer: AnswerState, KeyPath: "wakeLanes.gate.verdict",
			Values: valuesFrom(wakeLanesContract, intake.WakeLaneGatePass, intake.WakeLaneGateRefused, intake.WakeLaneGateUnknown),
		}},
	})
}

func withoutWakeLanes(state State) (State, bool) {
	moved := state.WakeLanes != nil
	state.WakeLanes = nil
	return state, moved
}
