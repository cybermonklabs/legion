package api

// 20261209115026 watched-workflows-alert-route: the controller no longer receives the project's
// `watched_workflows` list. GitHub intake sends failed watched runs to the daemon's alert route
// (intake's watchedRuns and WorkflowRunFailed). The controller receives wakes and escalations,
// not alerts (record.NoticeClass). This changes the behavior recorded by the watched-workflows
// entry, contract_20261127193422_watched-workflows.go; that entry and its fixture stay frozen.
//
// `POST /legion/v1/controller/secret` (ControllerSecretResponse) always answers
// `watchedWorkflows: []`, regardless of the configured list. The key stays because
// `legion controller start` rejects both an absent key and null (fetchControllerSecret).
// Its prompt builder reads [] as no watched-workflow addressing. The route rejects a request
// naming another plugin contract before minting, so an older CLI is refused before receiving a
// secret; a matching-contract CLI receives [] and can start. This answer is unparsed and has no
// contract-shape record.
//
// The controller's `POST /legion/v1/claims/register` answer (ControllerRegisterResponse) omits
// `watchedWorkflows` for both daemon and operator launches. This is already a valid answer for
// every deployed reader: a plugin below the watched-workflows entry never knew the key; an older
// plugin that knows it reads absence on its first registration as no topics. That older plugin
// keeps its first list until its next process launch. The current plugin ignores even a supplied
// list and subscribes no watched-workflow topics. No new shaping band is needed. The optional Go
// field, its existing strip band and placedByPod case stay to preserve the frozen shape records.
// `packages/contracts/src/legion-api.ts` keeps the registration key optional and the secret key
// required, and continues to parse entries when supplied.
//
// The sandbox controller address record no longer includes `watched_workflows`, so changing the
// project's list does not relaunch its controller. A stored entry with that name is ignored when
// comparing the remaining addresses. The configuration key and intake's alert subscriptions
// remain. This entry changes no declared key, request, enumeration or table row.
const watchedWorkflowsAlertRouteContract = 20261209115026

func init() {
	registerEntry(contractEntry{id: watchedWorkflowsAlertRouteContract, slug: "watched-workflows-alert-route"})
}
