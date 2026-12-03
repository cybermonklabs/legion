package api

// 20261203164610 admission-signals: #5603 -- adds the wire surfaces for admission by signals
// (see internal/signals and docs/site/src/content/docs/legion/admission-signals.md):
//
//   - Launcher wire: `noRoleKills` on `shimwire.LauncherHelloAck` (issue pods only) and `noRole`
//     on `shimwire.LauncherMemoryKill` (see internal/launcher's noRoleReports). Skew is safe both
//     ways because both fields omit when false, older daemons omit `noRoleKills` (so new launchers
//     drop no-role reports instead of attributing them to a role), and older launchers ignore it.
//   - Model-request reporting: `POST /legion/v1/claims/model-requests` (`claim.ModelRequestsRequest`,
//     `claim.ModelRequestsResponse`, `AnswerModelRequests`); see `ModelRequestsContract` and
//     `record.Store.ProviderMinutes` for skew with older hosts.
//   - Settings routes: `POST /legion/v1/project/signals` (`ProjectSignalsRequest`),
//     `POST /legion/v1/operator/project/signals` (`OperatorSignalsRequest`), answered by
//     `ProjectSignalsResponse` / `store.SignalSettingsView` (or `SIGNAL_SETTING_INVALID`).
//   - State and state events: `GET /legion/v1/state` gains `admission.signals` (`store.SignalsReading`,
//     full state only) and `admission.signalChanges` (`store.SignalChange`, omitted below this
//     contract via `withoutAdmissionSignals`); `record.AdmissionBlock` gains `signalChanges`
//     (`store.PublishedSignalChangesTx`, optional in `packages/contracts/src/legion-api.ts`).
//
// admissionSignalsContract is this entry's id, by which every row that admission by signals adds to
// a table of this package names the entry.
const admissionSignalsContract = 20261203164610

func init() {
	registerEntry(contractEntry{id: admissionSignalsContract, slug: "admission-signals",
		bands: []stateNarrowing{
			{contract: admissionSignalsContract, state: withoutAdmissionSignals, dropped: "admission.signals and admission.signalChanges"},
		},
		// The report of model requests and the controller's change of admission by signals each
		// arrive with their answer, so no contract below this entry records either, and each answer
		// is served whole to every contract that reads it.
		answers: []Answer{
			{ID: AnswerModelRequests, Routes: []string{"POST /legion/v1/claims/model-requests"}, Since: admissionSignalsContract},
			{ID: AnswerProjectSignals, Routes: []string{"POST /legion/v1/project/signals"}, Since: admissionSignalsContract},
		},
		identityAnswers: []AnswerID{AnswerModelRequests, AnswerProjectSignals},
	})
}

// ModelRequestsContract is this build's number of the admission-signals entry: the first plugin
// contract whose host reports each model request of its sessions (POST
// /legion/v1/claims/model-requests). A claim registered below it runs a host that reports none, so
// the provider's record holds no minute its turns overlap (record.Postgres.ProviderMinutes).
func ModelRequestsContract() int { return entryNumber(admissionSignalsContract) }
