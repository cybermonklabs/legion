package api

// 20261207043452 workspace-release-confirmation: dispatch://INFRA-6764 R1 -- the daemon keeps an
// issue pod that no path can read (no role shim answers the read of its workspace and no launcher
// makes it) until a person confirms that its workspace may go, and records who confirmed and when.
// Four routes and one key of the state carry that record. `POST
// /legion/v1/issues/pod-release-confirmation` (`api.PodReleaseConfirmationRequest`: `grantId`,
// `issue`, `podUid`, `reason`, `confirmedBy`, the person, and `source`, the reference to that
// person's word such as the answered Dispatch ask, every field required) is the controller's: it
// takes a controller grant, the controller session's or one the operator's bearer minted, and
// refuses any other with 403 `CONTROLLER_REQUIRED` (the pause's actor rule: a grant the operator's
// bearer minted records the confirmation as the operator's), and an expired or unknown grant with
// 403 `GRANT_EXPIRED` or `GRANT_UNAVAILABLE`. `POST
// /legion/v1/operator/issues/pod-release-confirmation` (`{issue, podUid, reason, confirmedBy?,
// source?}`) is the operator's, under the operator's bearer as every operator route is (`legion
// issue confirm-pod-release`); with no `confirmedBy` the record names `operator`. Both go through
// one service: a blank field is 400 `MISSING_FIELD`, a key that is no issue key 400
// `INVALID_ISSUE`, an issue of another project 403 `ISSUE_OF_ANOTHER_PROJECT`; a pod that is not
// the issue's pod in the runtime now, or not the pod the decline on record names, 409
// `POD_UID_MISMATCH`; a runtime that cannot say which pod the issue has 503 `POD_UNREAD`; a pod
// the daemon does not keep because no path can read it, where no read found that, the decline on
// record is a read that found work or an ordinary failed read, or that decline keeps the work an
// earlier read of the same pod found, 409 `POD_NOT_NO_READER`; a request while a role of the issue
// is in a turn, whose work can write to the disk, 409 `POD_IN_TURN`; a daemon with no store of the
// records 503 `POD_RELEASE_UNAVAILABLE`, and a store that fails 500 `POD_RELEASE_FAILED`. Each
// refusal is a Failure and records nothing. The daemon takes the moment from its own clock and
// records the fence: the newest start row and turn start of the issue's claims, after which a
// start or a turn ends the confirmation's authority and keeps its record. The same request for
// the same pod and fence answers the record on file, its first person and moment kept. A
// confirmation records consent: it stops no role and ends no turn. Both answer the issue's
// records, `{observations, confirmations}` (`api.PodReleaseRecordsView`, AnswerPodReleaseRecords on
// the controller's route, which arrives with the answer, so no contract below this entry records
// either): each observation with `podUid`, `operation`, `evidence`, `observedAt`, the newest later
// read of the same pod that found no reader again, `lastReadAt` and `lastEvidence` (each absent
// until a second read of the pod found no reader), and the record of each notice,
// `architectNotice` and `controllerNotice` (`outboxId`, `queued`, `attempts`, `lastError`,
// `nextAt`, `outcome`, `deliveredAt`), and each confirmation with `id`, `podUid`, `caller` (a
// pause's actor view), `confirmedBy`, `source`, `reason`, `confirmedAt`, `startedRow`,
// `turnStart`, `usedAt` and `usedAct`, newest first. `usedAt` and `usedAct` are the last act the
// confirmation let through, recorded at that act's decision: they do not say that the act took the
// pod. No word of them is an enumerated field: no plugin code reads them (`LEGION_ANSWER_READS`),
// so a reader takes each member as optional and a word a later daemon adds is read rather than
// refused. The operator's route answers the same body to the `legion` command, which no plugin
// parses. `GET /legion/v1/issues/pod-release-records?issue=`
// (the read policy of `GET /legion/v1/state`: it authenticates nobody) and `GET
// /legion/v1/operator/issues/pod-release-records?issue=` (the operator's bearer, `legion issue
// pod-release-records`) answer the same records, a body no plugin parses, and refuse what a
// confirmation refuses of the issue. `GET /legion/v1/state` and `GET /legion/v1/issues/{key}/record`
// serve each issue that holds a record with `podReleaseRecords`, the same view, read in the state's
// own snapshot. A caller below this entry's contract is served every issue without it: this
// entry's row of `bands` (withoutPodReleaseRecords), which follows the contract the caller states,
// else its pod's highest. The skew: a client older than this entry never calls the routes; a daemon
// older than it answers each route 404 `no route`, and the `legion` tool's confirm_pod_release says
// that the daemon does not know the operation and recorded nothing. The records are the tables of
// migration `20261207034849_workspace_no_reader`, which is no part of this number.
const workspaceReleaseConfirmationContract = 20261207043452

func init() {
	registerEntry(contractEntry{
		id: workspaceReleaseConfirmationContract, slug: "workspace-release-confirmation",
		bands: []stateNarrowing{
			{contract: workspaceReleaseConfirmationContract, issue: withoutPodReleaseRecords, dropped: "the issues' podReleaseRecords"},
		},
		answers: []Answer{
			// The records of the issue's pods that no path could read, after the controller's
			// confirmation (`api.PodReleaseRecordsView`). The route arrives with the answer, so no
			// contract below this entry records either.
			{ID: AnswerPodReleaseRecords, Routes: []string{"POST /legion/v1/issues/pod-release-confirmation"}, Since: workspaceReleaseConfirmationContract},
		},
		identityAnswers: []AnswerID{AnswerPodReleaseRecords},
	})
}

// AnswerPodReleaseRecords is the answer of the controller's confirmation of an issue pod's release.
const AnswerPodReleaseRecords AnswerID = "pod-release-records"

// withoutPodReleaseRecords is the issue with no `podReleaseRecords`, the key this entry added to an
// issue. It is an `omitempty` pointer, set only on an issue that holds a record, so the band reports
// a move only for an issue that carries it. The issue is a value of its own, so the state the source
// answered is left as it was.
func withoutPodReleaseRecords(issue Issue) (Issue, bool) {
	moved := issue.PodReleaseRecords != nil
	issue.PodReleaseRecords = nil
	return issue, moved
}
