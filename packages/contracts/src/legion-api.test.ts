import { expect, test } from "bun:test";
import { readdirSync, readFileSync } from "node:fs";
import path from "node:path";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { z } from "zod";
import {
  type ContractRecords,
  composeEntries,
  daemonApiRecords,
  entryFixtures,
} from "./daemon-api-records";
import { DISPATCH_HANDOFF_BODY_MAX } from "./dispatch-tools";
import { EnvelopeSchema } from "./envelope";
import * as legionApi from "./legion-api";
import {
  LEGION_FAILURE_CAUSES,
  LEGION_PROJECT_RELEASE_ENDERS,
  LEGION_RELEASE_OUTCOMES,
  LEGION_RELEASED_CLAIM_ENDS,
  LegionActivityRequest,
  LegionAgentActionResponse,
  LegionCapabilityReport,
  LegionChildRequest,
  LegionClaimRequest,
  LegionCompactResponse,
  LegionControllerCredentialResponse,
  LegionControllerGrantRequest,
  LegionControllerNoticeRequest,
  LegionControllerNoticeResponse,
  LegionControllerRegisterResponse,
  LegionControllerSecretResponse,
  LegionDefectReportRequest,
  LegionDefectReportResponse,
  LegionDefectWithdrawRequest,
  LegionDefectWithdrawResponse,
  LegionEmptyResponse,
  LegionErrorResponse,
  LegionEscalateRequest,
  LegionFreshSessionResponse,
  LegionGateRegisterRequest,
  LegionGrantRequest,
  LegionGrantResponse,
  LegionHandoffCompleteRequest,
  LegionHandoffCompleteResponse,
  LegionHealthResponse,
  LegionInstant,
  LegionIntakeDiscardRequest,
  LegionIntakeDiscardResponse,
  LegionIntakeReplayRequest,
  LegionIntakeReplayResponse,
  LegionIssueRecordResponse,
  LegionIssueStatusRequest,
  LegionObservedStateResponse,
  LegionOperatorClaimResponse,
  LegionOperatorClaimsResponse,
  LegionOperatorPodReleaseConfirmationRequest,
  LegionOperatorProjectP0BoundRequest,
  LegionOperatorProjectPauseRequest,
  LegionOwedRequest,
  LegionOwedResponse,
  LegionP0BoundResponse,
  LegionPauseFailureResponse,
  LegionPhaseBackwardRequest,
  LegionPhaseRetryRequest,
  LegionPlanRegisterRequest,
  LegionPlanRegisterResponse,
  LegionPodReleaseConfirmationRequest,
  LegionPodReleaseRecordsResponse,
  LegionPodUpdateRequest,
  LegionPodUpdateResponse,
  LegionProjectP0BoundRequest,
  LegionProjectPauseRequest,
  LegionProjectPauseResponse,
  LegionProjectReleaseResponse,
  LegionProjectResumeRequest,
  LegionProjectResumeResponse,
  LegionReadyForUpdateRequest,
  LegionReadyRequest,
  LegionRegisterResponse,
  LegionReleaseRecordsRequest,
  LegionReleaseRecordsResponse,
  LegionRepositoryVisibilityResponse,
  LegionReviewAssignRequest,
  LegionReviewSubmitRequest,
  LegionReviewSubmitResponse,
  LegionRootCloseRequest,
  LegionSessionActivity,
  LegionSignOffRequest,
  LegionStallStoppedRequest,
  LegionStateResponse,
  LegionTaskStopRequest,
  LegionTurnOutcomeResponse,
  LegionWaitNewsResponse,
  LegionWaitResponse,
  LegionWaveReleaseRequest,
  LegionWaveReleaseResponse,
  legionStateMessage,
  legionWorkerMessage,
} from "./legion-api";
import { LEGION_ROLES } from "./legion-roles";
import { PlanRatingCases } from "./plan-rating-cases";

test("a look's report names its check and carries no step's record or commit", () => {
  const report = {
    grantId: "grant",
    summary: "looked",
    verdict: "pending",
    checkOpenedAt: "2026-10-19T06:00:00.123456Z",
    wakeAt: "2026-10-19T09:00:00Z",
  };
  expect(LegionHandoffCompleteRequest.parse(report)).toEqual(report);
  for (const fields of [{ commit: "c0ffee" }, { report: '{"head":"c0ffee"}' }]) {
    expect(LegionHandoffCompleteRequest.safeParse({ ...report, ...fields }).success).toBeFalse();
  }
});

// Entry 20261127185859 (report-gives-its-look-id): a report gives the secret id of its look beside
// the check it names, and only a report does. A completion that gives a look id and names no check
// is refused, as the daemon refuses it (CHECK_LOOK_ID_UNEXPECTED), and so is an empty id.
test("a look's report gives its look id, and only a report naming its check gives one", () => {
  const report = {
    grantId: "grant",
    summary: "looked",
    verdict: "pass",
    checkOpenedAt: "2026-10-19T06:00:00.123456Z",
    lookId: "AW4FVNJMOMMYLHJQ7XVPHX5RIA",
  };
  expect(LegionHandoffCompleteRequest.parse(report)).toEqual(report);
  const { lookId: _, ...withoutLookId } = report;
  expect(LegionHandoffCompleteRequest.parse(withoutLookId)).toEqual(withoutLookId);
  expect(LegionHandoffCompleteRequest.safeParse({ ...report, lookId: "" }).success).toBeFalse();
  const { checkOpenedAt: __, ...completion } = report;
  const refused = LegionHandoffCompleteRequest.safeParse(completion);
  expect(refused.error?.issues.map((issue) => issue.message)).toEqual([
    "lookId is carried only by a report naming checkOpenedAt",
  ]);
});

// The one-call completion: a step's completion carries its handoff report as the text of one JSON
// object of at most DISPATCH_HANDOFF_BODY_MAX bytes, which the daemon writes as the handoff record
// itself, and names no record of its own (HANDOFF_REPORT_INVALID; the record fields are gone).
test("a completion carries its handoff report as the text of one JSON object within the cap, and names no record", () => {
  const head = "a".repeat(40);
  const completion = {
    grantId: "grant",
    summary: "Done.",
    verdict: "",
    commit: head,
    report: JSON.stringify({ head, note: "The next role reads this." }),
  };
  expect(LegionHandoffCompleteRequest.parse(completion)).toEqual(completion);
  for (const fields of [{ handoffId: "6f1d2c3b" }, { handoffVersion: 2 }]) {
    expect(
      LegionHandoffCompleteRequest.safeParse({ ...completion, ...fields }).success
    ).toBeFalse();
  }
  for (const report of ["", "[1]", '"text"', "null", "{not json", "{} {}"]) {
    expect(LegionHandoffCompleteRequest.safeParse({ ...completion, report }).success).toBeFalse();
  }
  // The cap counts UTF-8 bytes, so a filler of two-byte characters reaches it exactly, and one
  // more byte passes it, which a count of characters would not see.
  const filler = "é".repeat((DISPATCH_HANDOFF_BODY_MAX - '{"a":""}'.length) / 2);
  expect(
    LegionHandoffCompleteRequest.safeParse({ ...completion, report: `{"a":"${filler}"}` }).success
  ).toBeTrue();
  expect(
    LegionHandoffCompleteRequest.safeParse({ ...completion, report: `{"a":"${filler}x"}` }).success
  ).toBeFalse();
});

// The review footer goes: the reviewer submits its review through the daemon's route, which
// posts it as the review App and records whose it is and the head it read.
test("a review submission names its event, a body for every event but approve, its inline comments and the pull request it is of", () => {
  const approve = { grantId: "grant", event: "approve", body: "" } as const;
  expect(LegionReviewSubmitRequest.parse(approve)).toEqual(approve);
  const changes = {
    grantId: "grant",
    event: "request_changes" as const,
    body: "The test misses the empty case.",
    head: "b".repeat(40),
    comments: [
      { path: "src/a.ts", line: 3, side: "RIGHT" as const, body: "This branch never runs." },
      { path: "src/b.ts", line: 1, body: "Name the case." },
    ],
    pullRequest: { repo: "acme/widgets", number: 1247 },
  };
  expect(LegionReviewSubmitRequest.parse(changes)).toEqual(changes);
  const refused = [
    { ...approve, event: "dismiss" },
    { ...changes, body: " \t\n" },
    { ...changes, event: "comment", body: "" },
    { ...changes, comments: [{ path: "src/a.ts", line: 0, body: "x" }] },
    { ...changes, comments: [{ path: "src/a.ts", line: 3, side: "MIDDLE", body: "x" }] },
    { ...changes, comments: [{ line: 3, body: "x" }] },
    { ...changes, comments: [{ path: "src/a.ts", line: 3, body: "x", position: 4 }] },
    { ...changes, pullRequest: { repo: "acme/widgets" } },
    { ...changes, pullRequest: { repo: "acme/widgets", number: 0 } },
    { ...approve, footer: "<!-- legion: {} -->" },
  ];
  for (const body of refused) {
    expect(LegionReviewSubmitRequest.safeParse(body).success, JSON.stringify(body)).toBeFalse();
  }
  const answer = { reviewId: 3021984, head: "b".repeat(40) };
  expect(LegionReviewSubmitResponse.parse(answer)).toEqual(answer);
});

const fixtureDir = path.join(import.meta.dir, "..", "fixtures", "daemon-api");

/** `state-events.json`, which `internal/daemon`'s TestStateEventsGolden writes: a daemon's records
 * driven through one write after another, each step holding what it did, every message the state
 * lane published for it as the Envoy listener stores its envelope, and the state the route served
 * after them. Each envelope's payload is a message of its own schema (`messageSchemas`). */
const stateEventsGolden = z.strictObject({
  steps: z
    .array(
      z.strictObject({
        name: z.string().min(1),
        messages: z.array(EnvelopeSchema).min(1),
        state: LegionStateResponse,
      })
    )
    .min(1),
});

// `legionRepositories` exactly as contract 152 holds it (`legion-api.ts` before INFRA-4401, with
// its cache view and its two primitives beside it): the block a plugin of 152 parses, which
// requires `owners`, `mapped`, `refused` and `withoutWebhookApp` beside `caches` and strips any
// other key. Every plugin parses the state with the schema of the contract it was built at, and a
// Kubernetes deployment relaunches no stale session (INFRA-945 spec R10), so this reader is live in
// every pod still on the previous image. The route serves a caller below 202 the block in this
// shape, written from the entries of this contract's own (`api`'s `withoutRepositoriesLive`), and
// `state-narrowed-repositories.json` is that body: this is a copy and not an import, so a later
// edit of the current schema cannot move the reader it is held to.
const nonEmptyAt152 = z.string().min(1);
const timestampAt152 = z.iso.datetime({ offset: true });
const cacheViewAt152 = z.object({
  repo: nonEmptyAt152,
  sandbox: nonEmptyAt152,
  state: z.enum(["starting", "cloning", "ready", "failing", "refused"]),
  reason: nonEmptyAt152.optional(),
  ready: z.boolean(),
  address: nonEmptyAt152.optional(),
  head: nonEmptyAt152.optional(),
  lastFetchAt: timestampAt152.optional(),
  bytes: z.number().int().positive().optional(),
  healthError: nonEmptyAt152.optional(),
  retainedUntil: timestampAt152.optional(),
});
const appInstallationsAt152 = z.object({ implement: z.boolean(), review: z.boolean() });
const repositoriesAt152 = z.object({
  owners: z.array(nonEmptyAt152),
  mapped: z.array(
    z.object({
      repo: nonEmptyAt152,
      default: z.boolean(),
      apps: appInstallationsAt152.optional(),
      cache: cacheViewAt152.optional(),
    })
  ),
  refused: z.array(
    z.object({
      repo: nonEmptyAt152,
      reason: nonEmptyAt152,
      apps: appInstallationsAt152.optional(),
    })
  ),
  withoutWebhookApp: z.array(z.object({ repo: nonEmptyAt152, reason: nonEmptyAt152 })),
  caches: z.array(cacheViewAt152),
});

/** The state body a caller below 202 is served: this contract's state, every other key as
 * this schema reads it, with the repositories block in contract 152's shape. */
const stateWithRepositoriesAt152 = LegionStateResponse.extend({ repositories: repositoriesAt152 });

/** A claim's secret, as the requests below carry it. */
const CLAIM_SECRET = fixtureSecret("claim");

/** Every fixture the Go golden test writes, with the schema that must accept it. A new fixture
 * with no entry here fails its row of the drift gate rather than going unchecked. */
const schemas: Record<string, z.ZodType> = {
  "worker-events.json": legionWorkerMessage,
  // Written by internal/daemon's TestTheStateFixturesAreTheDaemonsCompositionOfTheirSeeds: the
  // state route's body for a caller at this contract, over the daemon's own state source of a
  // seeded database.
  "state.json": LegionStateResponse,
  // The daemon's task seed projects the tasks of a five-task issue and a one-task issue.
  "state-tasks.json": LegionStateResponse,
  // The four states below are that composition's too, each over a seed of its own and with the
  // route's marks taken off what it served: a project at Stage 3, an operator's spawn on an issue the
  // workflow keeps no record of, the populated record ten seconds into a pause, which carries
  // `paused` (contract 178), and a project that runs after a pause has ended, which carries
  // `lastPause` and no `paused`.
  "state-stage3.json": LegionStateResponse,
  "state-operator-claim.json": LegionStateResponse,
  "state-paused.json": LegionStateResponse,
  "state-last-pause.json": LegionStateResponse,
  // That composition's too, over a seed of its own: what the state route serves while the
  // daemon's own controller (`controller: daemon`) holds its claim on no issue.
  "state-controller-claim.json": LegionStateResponse,
  // Written by internal/daemon's own golden test (`stateEventsGolden` above).
  "state-events.json": stateEventsGolden,
  // Written by internal/api's TestStateNarrowedRepositoriesGolden: the state route's body for a
  // caller whose plugin is at the contract before 202, its repositories block in contract 152's
  // shape.
  "state-narrowed-repositories.json": stateWithRepositoriesAt152,
  // One issue's record (`GET /legion/v1/issues/{key}/record`), which answers the very value the
  // state holds under `issues.<key>`: the issue schema the state response already carries.
  "issue-record.json": LegionIssueRecordResponse,
  "issue-task-record.json": LegionIssueRecordResponse,
  "task-dirs.json": z.object({
    cases: z.array(
      z.object({
        name: z.string(),
        workspace: z.string(),
        branch: z.string(),
        dir: z.string().optional(),
        refused: z.boolean().optional(),
      })
    ),
  }),
  // The typed health body (`api.Health`, `GET /healthz`): that the daemon is serving, and the
  // project it serves, which the controller's boot check reads.
  "health.json": LegionHealthResponse,
  // Written by internal/api's TestObservedStateGolden from state.json: the observed view of the
  // state state.json holds, the body of `GET /legion/v1/state?view=observed` (entry
  // 20261125174131 state-seq).
  "observed-state.json": LegionObservedStateResponse,
  "register.json": LegionRegisterResponse,
  // The claim wire's `claim.ReadyRequest` with a capability report: what a session posts on
  // `claims/ready` (contract 21).
  "ready.json": LegionReadyRequest,
  // `claim.ReadyForUpdateRequest`: the worker's answer to its pod's update message, saying it has
  // pushed everything it wants kept and its process may be replaced.
  "ready-for-update.json": LegionReadyForUpdateRequest,
  // `claim.TurnOutcomeResponse`: what a producer's report of one turn comes back as, the run of
  // refused turns the claim now ends with (`LegionTurnOutcomeResponse` says what `failed` holds).
  "turn-outcome.json": LegionTurnOutcomeResponse,
  // What a pod reads of its deployment's idle release: every release, resume and hold of the
  // window it named (`api.ReleaseRecordsResponse`).
  "release-records.json": LegionReleaseRecordsResponse,
  // What a session reads at the end of its turn of what its claim owes now (`api.OwedResponse`):
  // the reminder renders the `work` phrase and names no work of its own.
  "owed.json": LegionOwedResponse,
  "wait.json": LegionWaitResponse,
  "wait-news.json": LegionWaitNewsResponse,
  "repository-visibility.json": LegionRepositoryVisibilityResponse,
  "register-controller.json": LegionControllerRegisterResponse,
  "controller-notice.json": LegionControllerNoticeResponse,
  "controller-secret.json": LegionControllerSecretResponse,
  "controller-github-credential.json": LegionControllerCredentialResponse,
  "error.json": LegionErrorResponse,
  "operator-claim.json": LegionOperatorClaimResponse,
  "operator-forget-session.json": LegionOperatorClaimResponse,
  "operator-claims.json": LegionOperatorClaimsResponse,
  // `api.ProjectReleaseResponse`: the operator's project release as `POST` and `GET
  // /legion/v1/operator/project/release` answer it, and as the state's `projectRelease` carries it.
  "project-release.json": LegionProjectReleaseResponse,
  // One page of the operator's list (contract entry 20261205113131 operator-claims-page), with the
  // `next` cursor of a page after which more claims follow.
  "operator-claims-page.json": LegionOperatorClaimsResponse,
  "grant.json": LegionGrantResponse,
  "handoff-complete.json": LegionHandoffCompleteResponse,
  // The review-submission entry's answer: GitHub's id of the review and the head it was posted at.
  "review-submit.json": LegionReviewSubmitResponse,
  "issue-status.json": LegionEmptyResponse,
  "fresh-session.json": LegionFreshSessionResponse,
  "compact.json": LegionCompactResponse,
  // Four of the controller's six agent actions, stop, retry, suspend and resume (the agent-actions
  // contract): the claim's state after each, and who holds a suspension over the agent.
  "agent-stop.json": LegionAgentActionResponse,
  "agent-retry.json": LegionAgentActionResponse,
  "agent-suspend.json": LegionAgentActionResponse,
  "agent-resume.json": LegionAgentActionResponse,
  "issue-pod-update.json": LegionPodUpdateResponse,
  "gate-register.json": LegionEmptyResponse,
  "wave-release.json": LegionWaveReleaseResponse,
  "phase-backward.json": LegionEmptyResponse,
  "phase-retry.json": LegionEmptyResponse,
  "signoff.json": LegionEmptyResponse,
  "root-close.json": LegionEmptyResponse,
  "child-rerun.json": LegionEmptyResponse,
  "review-assign.json": LegionEmptyResponse,
  // The owner's plan (contract 219): what register_plan took, and stop_task's empty answer.
  "plan-register.json": LegionPlanRegisterResponse,
  "task-stop.json": LegionEmptyResponse,
  // The project pause (contract 178), each written from what the route itself answers
  // (internal/api's TestPauseRouteGoldens): the pause a pause began, the pause a resume ended
  // with how many held rows it let out, and every refusal. A blank reason is the plain refusal;
  // the others name something beside the sentence: the setting that turns the pause off (none
  // from a daemon that runs no workflow), the pause that stands for a second pause and for a turn
  // refused while the project is paused, and the last pause for a resume of a project that runs.
  // The project-release entry adds two refusals: a pause
  // while a release runs (`PROJECT_RELEASING`, naming nothing beside its sentence) and a release
  // while a pause holds the project (`PROJECT_PAUSED`, naming the pause and each pod it holds).
  "project-pause.json": LegionProjectPauseResponse,
  "project-resume.json": LegionProjectResumeResponse,
  "project-pause-reason-required.json": LegionErrorResponse,
  "project-pause-unavailable.json": LegionPauseFailureResponse,
  "project-pause-no-workflow.json": LegionPauseFailureResponse,
  "project-pause-refused.json": LegionPauseFailureResponse,
  "project-paused.json": LegionPauseFailureResponse,
  "project-resume-refused.json": LegionPauseFailureResponse,
  "project-pause-releasing.json": LegionPauseFailureResponse,
  "project-release-paused.json": LegionPauseFailureResponse,
  // The P0 bound the controller's set and clear left in force (the P0 start's contract entry), each written from
  // what the route itself answers (internal/api's TestP0BoundRouteGoldens): a set of 2 over
  // legion.yaml's 3, a set of none after it, whose bound in force and live bound are null, and the
  // clear after that.
  "p0-bound.json": LegionP0BoundResponse,
  "p0-bound-none.json": LegionP0BoundResponse,
  "p0-bound-clear.json": LegionP0BoundResponse,
  // The replay and the discard of the intake's give-ups (contract 228), written by internal/api's
  // TestIntakeReplayAnswerGolden and TestIntakeDiscardAnswerGolden from what each route answers:
  // a replay with one record of each outcome and one left, and the ids a discard closed.
  "intake-replay.json": LegionIntakeReplayResponse,
  "intake-discard.json": LegionIntakeDiscardResponse,
  // The defect routes (the defect-calls entry), each written by internal/api's golden of what the
  // route answers: a report the daemon recorded, and the withdrawal of one.
  "defect-report.json": LegionDefectReportResponse,
  "defect-withdraw.json": LegionDefectWithdrawResponse,
  // The controller's confirmation of the release of an issue pod that no path can read (the
  // workspace-release-confirmation entry), written by internal/api's
  // TestPodReleaseConfirmationRouteGolden from what the route answers: the issue's records, the one
  // observation of the pod with its two notices queued and the controller's confirmation.
  "pod-release-confirmation.json": LegionPodReleaseRecordsResponse,
  // Nor this one: the numbers of the numbered entries of `internal/api/version.go`, from the
  // serving floor to L, its greatest, ascending. No later change adds to it: a contract change is
  // an entry with one fixture under `contracts/`, so the number a build speaks is L plus its count
  // of entry fixtures (`daemon-api-records.ts`, and `daemonContract()` for a plugin's manifest).
  "released-contracts.json": z.array(z.number().int().positive()).min(1),
  // Nor this one: the numbers a worker's own stall watch runs on, written from the daemon's
  // copies of them (`internal/config/stalldefaults.go`) so that
  // `packages/pi-shared/src/stall-limits.test.ts` can hold the plugin's own numbers — the one
  // source — to the numbers the daemon computes its backstop floor from. The three defaults are
  // `src/stall-limits.ts`'s; `declaredDeadlineMostMs` is the hour the host clamps a call's own
  // declared deadline to (`src/stall-watchdog.ts`, DECLARED_DEADLINE_MOST_MS), the other half of
  // that floor.
  "stall-defaults.json": z.strictObject({
    callGraceMs: z.number().int().positive(),
    callBoundMs: z.number().int().positive(),
    stepMs: z.number().int().positive(),
    declaredDeadlineMostMs: z.number().int().positive(),
    callBoundMsByRole: z.record(
      z.enum([...LEGION_ROLES, "controller"]),
      z.number().int().nonnegative()
    ),
  }),
  // Nor this one: how long a session's claim boot waits for its first turn before it takes its
  // role's Envoy name itself, written from the daemon's copy of it
  // (`internal/config/claimbound.go`, ClaimFirstTurnBound), which counts when a claim the project
  // release stopped holds its role again, so that `packages/pi-shared/src/legion-claim-core.test.ts`
  // can hold the plugin's own DEFAULT_CLAIM_FIRST_TURN_BOUND_MS — the one source — to it.
  "claim-first-turn-bound.json": z.strictObject({
    claimFirstTurnBoundMs: z.number().int().nonnegative(),
  }),
  // Nor this one: the table of answers a plugin parses (`internal/api/answers.go`), one row per
  // response schema. `routes` are the routes that answer it, empty for the refusal body, which
  // a client parses on every answer that is not a success. `since` is the contract the answer
  // arrived at, never below the serving floor. `noBody` says the answer carries no body at all,
  // which reads differently from a body whose set of key paths is empty. `typedSettings`, on the
  // state's row alone, is every top-level key of `settings` a plugin's reader types, from the
  // contract `since` to `until`, or to the daemon's own contract where `until` is absent: the
  // records of `contract-shapes.json` hold those settings keys and no other settings path, so a
  // new legion.yaml key is no contract change.
  "answers.json": z.array(
    z.strictObject({
      id: z.string().min(1),
      routes: z.array(z.string().min(1)),
      since: z.number().int().positive(),
      noBody: z.boolean(),
      typedSettings: z
        .array(
          z.strictObject({
            key: z.string().min(1),
            since: z.number().int().positive(),
            until: z.number().int().positive().optional(),
          })
        )
        .optional(),
    })
  ),
  // Nor this one: the table of the fields a plugin parses with a strict enumeration
  // (`internal/api/answers.go`'s `EnumeratedFields`), one row per field. `answer` is the answer
  // the field belongs to and `keyPath` its key path in that answer's body, written as
  // `contract-shapes.json` writes one. `values` is every value the field may take, each with
  // the contract it arrived at. It is recorded because a strict reader refuses a body for a
  // value its enumeration does not name as surely as for a key it does not know, so a widened
  // field is a shape change like an added key.
  "enumerated-fields.json": z.array(
    z.strictObject({
      answer: z.string().min(1),
      keyPath: z.string().min(1),
      values: z.array(
        z.strictObject({ value: z.string().min(1), since: z.number().int().positive() })
      ),
      // The contract from which the field is no enumeration (`EnumeratedField.OpenFrom`), which
      // an entry fixture's `open: true` sets at the entry's number: a reader there takes any
      // value of a grammar no list holds. Absent for a field enumerated at every contract. The
      // numbered entries' rows open no field, so this file holds it on no row.
      openFrom: z.number().int().positive().optional(),
    })
  ),
  // Nor this one: what the daemon serves every contract it supports
  // (`internal/api/contract_shapes_test.go`). One record per answer per contract, from the
  // contract the answer arrived at up to the daemon's own, holding the sorted key paths of the
  // body a caller at that contract reads; under the state's `settings`, only the keys a reader
  // at that contract types (`typedSettings` in `answers.json`). A key path is one key of a body,
  // written as the dotted path from the body's root, with a map's key and a list's index written
  // as `*`, so `issues.*.pullRequest.fixAttempts` is one path, whichever issues the body holds
  // and whichever of them carries a pull request. `noBody` says the answer writes no body at
  // all, which reads differently from a body whose set of key paths is empty: the four routes
  // that answer 204 are `"noBody": true` with no path, and the empty object the fact routes
  // answer is `"noBody": false` with no path.
  //
  // `domains` is the other half of a record: for each field of that answer the daemon's table
  // declares enumerated (`enumerated-fields.json`), under the field's own key path, the sorted
  // values whose arrival is at or below that contract — what a reader there admits, and not
  // what any sample body carries. A field open at that contract (`openFrom` at or below it)
  // holds no domain there, since its reader takes any value. An answer with no such field writes
  // `{}`. The rule it stands for is that a value refuses a reader as a key does: a body carrying
  // a value the reader's enumeration does not name is refused whole, which is why the record
  // carries the domain and the daemon serves an unadmitted value down.
  "contract-shapes.json": z.array(
    z.strictObject({
      contract: z.number().int().positive(),
      answer: z.string().min(1),
      noBody: z.boolean(),
      keyPaths: z.array(z.string().min(1)),
      domains: z.record(z.string().min(1), z.array(z.string().min(1))),
    })
  ),
  "request-shapes.json": z.array(
    z.strictObject({
      contract: z.number().int().positive(),
      route: z.string().min(1),
      fieldPaths: z.array(z.string().min(1)),
    })
  ),
  // Nor this one: the closed set of words a claim can fail under
  // (`supervise.FailureCauses`), written by `internal/api`'s TestFailureCausesGolden so that
  // the Go roster and `LEGION_FAILURE_CAUSES` are held to each other here, by the case "the
  // cause set is the daemon's, word for word" below. A word the enum does not name fails the
  // parse of this fixture, which is what the gate above reports.
  "failure-causes.json": z.strictObject({ causes: z.array(z.enum(LEGION_FAILURE_CAUSES)) }),
  // Nor this one: every word of the project release's three finite fields
  // (`api.ReleaseOutcomes`, `store.ProjectReleaseEndedByBoot`, `api.ReleasedClaimEnds`), written by
  // `internal/api`'s TestProjectReleaseWordsGolden so that the Go rosters and the three enums are
  // held to each other by the case "the project release's words are the daemon's, word for word"
  // below. A word an enum does not name fails the parse of this fixture.
  "project-release-words.json": z.strictObject({
    outcomes: z.array(z.enum(LEGION_RELEASE_OUTCOMES)),
    endedBy: z.array(z.enum(LEGION_PROJECT_RELEASE_ENDERS)),
    ended: z.array(z.enum(LEGION_RELEASED_CLAIM_ENDS)),
  }),
  // Nor this one: the code of a completion refused for its phase entry and the words that
  // refusal tells the worker to act on (`StaleEntryCode` and `StaleEntryInstruction` in
  // `internal/intake/facts.go`), written by `internal/api`'s TestStaleEntryInstructionGolden so
  // that `packages/pi-shared/src/legion-phase-ops.test.ts` can hold the `legion` tool's
  // description for that code to the daemon's own text, word for word.
  "stale-entry.json": z.strictObject({
    code: z.literal("HANDOFF_STALE_ENTRY"),
    instruction: z.string().min(1),
  }),
  // Nor this one: the code of a completion read against a run a later owed start supersedes and
  // the words that refusal tells the worker to act on (`RunSupersededInstruction` in
  // `internal/core/workflow/words.go`), written by `internal/api`'s
  // TestRunSupersededInstructionGolden so that `packages/pi-shared/src/legion-phase-ops.test.ts`
  // can hold the `legion` tool's description for that code to the daemon's own text, word for word.
  "run-superseded.json": z.strictObject({
    code: z.literal("HANDOFF_RUN_SUPERSEDED"),
    instruction: z.string().min(1),
  }),
  // Nor this one: the code of a completion of an issue held for its plan's tasks that no task
  // needs and the words that refusal tells the worker to act on (`PlanSinksHeldInstruction` in
  // `internal/record/record_holds.go`), written by `internal/api`'s
  // TestPlanSinksHeldInstructionGolden so that `packages/pi-shared/src/legion-phase-ops.test.ts`
  // can hold the `legion` tool's description for that code to the daemon's own text, word for word.
  "plan-sinks-held.json": z.strictObject({
    code: z.literal("PLAN_SINKS_HELD"),
    instruction: z.string().min(1),
  }),
  // Nor this one: the code of a completion that is not of its task's own current run at the place
  // the task stands at and the words that refusal tells the worker to act on
  // (`NotCurrentStepInstruction` in `internal/core/workflow/words.go`), written by
  // `internal/api`'s TestNotCurrentStepInstructionGolden so that
  // `packages/pi-shared/src/legion-phase-ops.test.ts` can hold the `legion` tool's description for
  // that code to the daemon's own text, word for word.
  "not-current-step.json": z.strictObject({
    code: z.literal("HANDOFF_NOT_CURRENT_STEP"),
    instruction: z.string().min(1),
  }),
  // Nor this one: the rules for ending a child (`record.EndChildRule` in
  // `internal/record/project.go`) and the sentence on a status the daemon has not taken yet
  // (`record.StatusNotTakenYet`), which the daemon's refusals and notices over children carry,
  // written by `internal/api`'s TestTheEndChildRuleGolden so that
  // `packages/pi-legion/src/tools.test.ts` can hold the `legion` tool's description to the
  // daemon's own text, word for word.
  "end-child-rule.json": z.strictObject({
    rule: z.string().min(1),
    notTakenYet: z.string().min(1),
  }),
  // `api.HandoffCompleteRequest` as the completion that ends the retro sends it, rated: the one
  // request of the route that carries the rating the retro asks for, written by `internal/api`'s
  // TestHandoffCompleteRequestRatedGolden from Go's own struct. The request schema is strict, so
  // a name of the rating Go writes and the contract does not read fails the gate above, and the
  // case "the rated completion the daemon reads parses under the contract's names" below.
  "handoff-complete-request-rated.json": LegionHandoffCompleteRequest,
  // Nor this one: the daemon's verdict on each case of a rating, which internal/api's
  // TestPlanRatingCasesGolden posts as its raw body to the completion that ends a retro and writes
  // down as the route answered it, so that the case "the request schema takes exactly the ratings
  // the daemon takes" below, and the plugin's tool in packages/pi-shared, hold their own rule to it.
  "plan-rating-cases.json": PlanRatingCases,
};

/** Every Go-written fixture whose envelopes carry a message the daemon publishes on the bus, with
 * the message schema each envelope's payload must parse to: what holds a message schema to a
 * golden, as `schemas` holds an answer schema to one. */
const messageSchemas: Record<string, z.ZodType> = {
  "state-events.json": legionStateMessage,
};

function fixture(name: string): unknown {
  return JSON.parse(readFileSync(path.join(fixtureDir, name), "utf8"));
}

function isJsonObject(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

test("state rejects malformed optional workflow fields", () => {
  const negativeCap = fixture("state.json") as { admission: Record<string, unknown> };
  negativeCap.admission.cap = -1;
  expect(LegionStateResponse.safeParse(negativeCap).success).toBeFalse();

  const malformedAdmittedAt = fixture("state.json") as {
    issues: Record<string, { slot?: Record<string, unknown> }>;
  };
  const malformedIssue = malformedAdmittedAt.issues["LEGION-208"];
  if (malformedIssue === undefined || malformedIssue.slot === undefined) {
    throw new Error("state fixture lacks LEGION-208 or its slot");
  }
  malformedIssue.slot.admittedAt = "not a time";
  expect(LegionStateResponse.safeParse(malformedAdmittedAt).success).toBeFalse();
});

test("a register response without its secret is refused", () => {
  const mutated = fixture("register.json") as Record<string, unknown>;
  delete mutated.secret;

  expect(LegionRegisterResponse.safeParse(mutated).success).toBeFalse();
});

function fixtureBody(name: string): Record<string, unknown> {
  const body = fixture(name);
  if (!isJsonObject(body)) {
    throw new Error(`${name} is not a JSON object`);
  }
  return body;
}

/** The path of the first key the parse dropped: the first key present in `file` and absent from
 * `parsed`, descending objects by key and arrays by index. A Go field with no line in its schema
 * reads as its own path — `issues.LEGION-207.workers.implementer.claim.somethingNew` — rather
 * than as a diff of two large documents. */
function firstDroppedKey(file: unknown, parsed: unknown, path = ""): string | undefined {
  if (Array.isArray(file) && Array.isArray(parsed)) {
    for (const [index, element] of file.entries()) {
      const dropped = firstDroppedKey(element, parsed[index], `${path}[${index}]`);
      if (dropped !== undefined) {
        return dropped;
      }
    }
    return undefined;
  }
  if (!isJsonObject(file) || !isJsonObject(parsed)) {
    return undefined;
  }
  for (const [key, value] of Object.entries(file)) {
    const keyPath = path === "" ? key : `${path}.${key}`;
    if (!(key in parsed)) {
      return keyPath;
    }
    const dropped = firstDroppedKey(value, parsed[key], keyPath);
    if (dropped !== undefined) {
      return dropped;
    }
  }
  return undefined;
}

function droppedFromState(state: unknown): string | undefined {
  return firstDroppedKey(state, LegionStateResponse.parse(state));
}

// The drift gate. The answer schemas strip a key they do not name, so a parse that reports no
// problem proves nothing on its own: a Go field with no line in the schema is dropped in silence
// and the parse still succeeds. Every key of a Go-written file has a line in its schema exactly
// when the parse equals the file by value, so that equality is the gate. By value and not by
// text: a stripping object rebuilds a value's keys in its shape's order, so a key-order
// comparison of the state goldens would be red before any drift. Each fixture is a row of its
// own, so a drift reports every fixture it reaches, not only the first the directory lists.
const goWrittenFixtures = readdirSync(fixtureDir).filter((name) => name.endsWith(".json"));

for (const name of goWrittenFixtures) {
  test(`every Go-written fixture parses to a value equal to the file: ${name}`, () => {
    const schema = schemas[name];
    expect(schema, `${name} has no schema in legion-api.test.ts`).toBeDefined();
    const file = fixture(name);
    const parsed = schema?.safeParse(file);
    expect(parsed?.error?.issues ?? [], `${name} failed the schema`).toEqual([]);
    const dropped = firstDroppedKey(file, parsed?.data);
    expect(dropped, `${name}: the Go field ${dropped} has no line in its schema`).toBeUndefined();
    expect(parsed?.data, `${name} parses to a value the file does not equal`).toEqual(file);
  });
}

// A daemon below the start-wait token's entry, such as the release before it after a rollback,
// serves each start of an issue's `startWaitsForPod` as its role alone, each role once
// (`withoutStartWaitTokens` on that daemon's side). The state schema takes those bare roles as they
// stand, so a plugin of this release still reads the whole state of that daemon.
test("a served issue whose starts are bare roles still parses", () => {
  const state = fixture("state.json") as { issues: Record<string, Record<string, unknown>> };
  const waiting = state.issues["LEGION-220"];
  if (!Array.isArray(waiting?.startWaitsForPod)) {
    throw new Error("state fixture lacks LEGION-220's startWaitsForPod");
  }
  waiting.startWaitsForPod = ["checker"];
  expect(droppedFromState(state)).toBeUndefined();
  expect(LegionStateResponse.parse(state).issues["LEGION-220"]?.startWaitsForPod).toEqual([
    "checker",
  ]);
});

// The drift gate on the bus's side: the payload of every envelope of a message golden parses to a
// value equal to it through its message schema, so a key the daemon publishes with no line in the
// schema is named here by its path. The states of the state lane's run are the state's, held the
// same way, each named by the step the daemon served it after.
test("every message of a Go-written run parses to a value equal to its payload, and every state to the state", () => {
  let messages = 0;
  for (const [name, schema] of Object.entries(messageSchemas)) {
    const run = fixture(name) as {
      steps: {
        name: string;
        messages: { payload_summary: string; payload: string }[];
        state: unknown;
      }[];
    };
    expect(run.steps.length, `${name} holds no step`).toBeGreaterThan(0);
    for (const step of run.steps) {
      for (const envelope of step.messages) {
        const where = `${name}, ${step.name}, ${envelope.payload_summary}`;
        const payload: unknown = JSON.parse(envelope.payload);
        const parsed = schema.safeParse(payload);
        expect(parsed.error?.issues ?? [], `${where} failed the schema`).toEqual([]);
        const dropped = firstDroppedKey(payload, parsed.data);
        expect(
          dropped,
          `${where}: the Go field ${dropped} has no line in its schema`
        ).toBeUndefined();
        expect(parsed.data, `${where} parses to a value the payload does not equal`).toEqual(
          payload
        );
        messages += 1;
      }
      const where = `${name}, ${step.name}`;
      const state = LegionStateResponse.safeParse(step.state);
      expect(state.error?.issues ?? [], `${where}: the state failed the schema`).toEqual([]);
      const dropped = firstDroppedKey(step.state, state.data);
      expect(
        dropped,
        `${where}: the Go field ${dropped} has no line in its schema`
      ).toBeUndefined();
      expect<unknown>(
        state.data,
        `${where}: the state parses to a value it does not equal`
      ).toEqual(step.state);
    }
  }
  expect(messages).toBeGreaterThan(0);
});

/** The answer schema this module parses each answer of the daemon's table with, by the id the
 * table writes it under (`internal/api/answers.go`). An answer whose id no entry here names
 * fails the case below, so an enumerated field of that answer is read rather than skipped. */
const ANSWER_SCHEMAS: Record<string, z.ZodType> = {
  state: LegionStateResponse,
  "issue-record": LegionIssueRecordResponse,
  register: LegionRegisterResponse,
  "intake-replay": LegionIntakeReplayResponse,
  // Four of the controller's six agent actions, stop, retry, suspend and resume (the agent-actions
  // contract): the claim's `state`, and who holds a suspension over it.
  "agent-action": LegionAgentActionResponse,
};

/** The schemas this module parses each answer of the daemon's table that writes a body with, by
 * the id the table writes it under: the answer schemas above and every other. A client parses
 * the refusal on every answer that is not a success, as the error or as a pause's refusal, so its
 * key paths are those the two name. An answer whose id no entry here names fails the case that
 * reads them, so a key path of that answer is held rather than skipped. */
const RECORD_SCHEMAS: Record<string, readonly z.ZodType[]> = {
  ...Object.fromEntries(Object.entries(ANSWER_SCHEMAS).map(([id, schema]) => [id, [schema]])),
  health: [LegionHealthResponse],
  "register-controller": [LegionControllerRegisterResponse],
  "controller-notice": [LegionControllerNoticeResponse],
  "release-records": [LegionReleaseRecordsResponse],
  grant: [LegionGrantResponse],
  "handoff-complete": [LegionHandoffCompleteResponse],
  "review-submit": [LegionReviewSubmitResponse],
  "empty-object": [LegionEmptyResponse],
  "fresh-session": [LegionFreshSessionResponse],
  compact: [LegionCompactResponse],
  "turn-outcome": [LegionTurnOutcomeResponse],
  "wave-release": [LegionWaveReleaseResponse],
  refusal: [LegionErrorResponse, LegionPauseFailureResponse],
  "project-pause": [LegionProjectPauseResponse],
  "project-resume": [LegionProjectResumeResponse],
  "plan-register": [LegionPlanRegisterResponse],
  "intake-discard": [LegionIntakeDiscardResponse],
  "p0-bound": [LegionP0BoundResponse],
  "pod-update": [LegionPodUpdateResponse],
  "defect-report": [LegionDefectReportResponse],
  "defect-withdraw": [LegionDefectWithdrawResponse],
  "pod-release-records": [LegionPodReleaseRecordsResponse],
  owed: [LegionOwedResponse],
  wait: [LegionWaitResponse],
  "wait-news": [LegionWaitNewsResponse],
};

/** The reason the refusal's `reasons` is named by no schema of this module. */
const PLAN_REASONS_STRIPPED =
  "a refused plan's `error` holds every reason in order, and the `legion` tool hands the refusal to its agent whole, so `LegionErrorResponse` strips the list by design (`LegionPlanRegisterResponse` says so)";

/** Every key path a record of the daemon serves that this module's schema of its answer leaves
 * unnamed by design, by `<answer> <keyPath>`, with why. The case that reads it fails an entry
 * whose path the record does not hold or the schema names, so a stale entry is red rather than
 * hiding the next key path no schema names. */
const UNNAMED_KEY_PATHS: Record<string, string> = {
  "refusal reasons": PLAN_REASONS_STRIPPED,
  "refusal reasons.*": PLAN_REASONS_STRIPPED,
  "refusal reasons.*.reason": PLAN_REASONS_STRIPPED,
  "refusal reasons.*.task": PLAN_REASONS_STRIPPED,
};

type SchemaStep =
  | { readonly kind: "key"; readonly key: string }
  | { readonly kind: "element" }
  | { readonly kind: "value" }
  | { readonly kind: "option"; readonly index: number };

/** A path as the object censuses below write it: `.key` for a field, `[]` for a list's element,
 * `{}` for a record's value and `|0`, `|1` for the options of a union. */
function censusPath(steps: readonly SchemaStep[]): string {
  return steps
    .map((step) => {
      if (step.kind === "key") return `.${step.key}`;
      if (step.kind === "option") return `|${step.index}`;
      return step.kind === "element" ? "[]" : "{}";
    })
    .join("");
}

/** A path as the daemon's records write one: the keys joined by `.`, a record's value and a list's
 * element both `*` (`issues.*.phase`, `capabilities.*.status`), and the options of a union at the
 * path of the union itself, since `waitingOn.answeredBy` is one field of both the `ask` and the
 * `gate` shape (`keyPathRule` in `internal/api/contract_shapes_test.go`). */
function recordKeyPath(steps: readonly SchemaStep[]): string {
  return steps
    .flatMap((step) => {
      if (step.kind === "key") return [step.key];
      return step.kind === "option" ? [] : ["*"];
    })
    .join(".");
}

/** The node kinds the schemas of either side are built from that hold no node below them. A
 * kind outside this list and the branches of `walkSchema` throws: a `z.tuple`, a
 * `z.intersection`, a `.pipe()` or a `z.lazy()` added later would otherwise take its whole
 * subtree out of every census in silence. */
const CENSUS_LEAF_KINDS: Record<string, true> = {
  boolean: true,
  enum: true,
  literal: true,
  number: true,
  string: true,
  unknown: true,
};

/** The one walk of the schema tree that every census of this file reads. It calls `visit` on
 * `node` and on every node below it, with the steps from the root. It descends an object's
 * shape, a list's element, a record's value type and a union's options (`.refine()` wraps
 * nothing, so a refined object is still an object node and a refined discriminated union still a
 * union node). It visits the inner type of an optional or a nullable at the path of the wrapper,
 * and the wrapper not at all. A node two paths reach is visited at each of them, as the claim
 * view is at an issue's `architect` and under `workers{}.claim`. The schemas hold no `z.lazy`,
 * so the walk ends: `CENSUS_LEAF_KINDS` refuses one if it arrives. `root` names the schema in
 * the sentence the walk throws. */
function walkSchema(
  root: string,
  node: z.core.$ZodType,
  visit: (node: z.core.$ZodType, steps: readonly SchemaStep[]) => void,
  steps: readonly SchemaStep[] = []
): void {
  if (node instanceof z.ZodOptional || node instanceof z.ZodNullable) {
    walkSchema(root, node.def.innerType, visit, steps);
    return;
  }
  visit(node, steps);
  if (node instanceof z.ZodObject) {
    for (const [key, value] of Object.entries(node.def.shape)) {
      walkSchema(root, value, visit, [...steps, { kind: "key", key }]);
    }
    return;
  }
  if (node instanceof z.ZodArray) {
    walkSchema(root, node.def.element, visit, [...steps, { kind: "element" }]);
    return;
  }
  if (node instanceof z.ZodRecord) {
    walkSchema(root, node.def.valueType, visit, [...steps, { kind: "value" }]);
    return;
  }
  if (node instanceof z.ZodUnion) {
    for (const [index, option] of node.def.options.entries()) {
      walkSchema(root, option, visit, [...steps, { kind: "option", index }]);
    }
    return;
  }
  const kind = node._zod.def.type;
  if (CENSUS_LEAF_KINDS[kind] !== true) {
    throw new Error(
      `the census reached a ${kind} node it does not walk, at ${root}${censusPath(steps)}`
    );
  }
}

/** Every `z.enum` the answer schemas of `roots` read, with its members, by `<answer> <key path>`,
 * the key path written as the daemon's table writes one (`recordKeyPath`). A node two paths reach
 * is read at both of them, as the claim view is at `architect` and at `workers.*.claim`.
 *
 * `problems` names each path that holds no one list to compare: a path at which two
 * enumerations with different members stand, a path at which a `z.enum` stands beside a node
 * of another kind, and a `z.enum` with a member that is no string, since the daemon's table
 * writes every value as a word. */
function enumeratedFields(roots: Record<string, z.ZodType>): {
  readonly members: ReadonlyMap<string, readonly string[]>;
  readonly problems: readonly string[];
} {
  const members = new Map<string, readonly string[]>();
  const others = new Map<string, string>();
  const problems: string[] = [];
  for (const [answer, schema] of Object.entries(roots)) {
    walkSchema(answer, schema, (node, steps) => {
      const field = `${answer} ${recordKeyPath(steps)}`;
      if (!(node instanceof z.ZodEnum)) {
        // A union and its options stand at one path, so only a kind other than those two is
        // one that could stand where an enumeration does.
        if (!(node instanceof z.ZodUnion) && !(node instanceof z.ZodObject)) {
          others.set(field, node._zod.def.type);
        }
        return;
      }
      const words = node.options.filter((member): member is string => typeof member === "string");
      if (words.length !== node.options.length) {
        problems.push(`${field} is a z.enum whose members are not all strings`);
        return;
      }
      const before = members.get(field);
      const sorted = [...words].sort().join(", ");
      if (before !== undefined && [...before].sort().join(", ") !== sorted) {
        problems.push(
          `${field} is read with two enumerations: ${[...before].sort().join(", ")} and ${sorted}`
        );
        return;
      }
      members.set(field, words);
    });
  }
  for (const [field, kind] of others) {
    if (members.has(field))
      problems.push(`${field} is a z.enum in one place and a ${kind} in another`);
  }
  return { members, problems };
}

// The two statements of one domain, held to each other. The daemon serves a value down to a
// reader whose contract does not admit it, and it reads the arrival of each value from its own
// table; this module refuses a value its `z.enum` does not name. A value added on one side and
// not the other would make the daemon either refuse a body it writes or strip a value this
// build reads, so the two lists are compared here rather than left to agree by habit.
//
// Both sides are read rather than restated. The compared side is one map of every `z.enum` the
// answer schemas read, by answer and key path, collected in one walk (`enumeratedFields`), so a
// change to any enumeration of legion-api.ts is a change to what this case compares. The join is
// the whole key path, not its tail, so a row can only meet the field it names. Neither is a list
// kept by hand beside the schemas: a field the daemon adds to its table is compared without a
// line being added here, and a `z.enum` this module reads at a path the daemon declares nothing
// for fails the last assertion rather than passing unheld.
//
// One kind of row has no field of this module to meet: a field the daemon serves only below its
// own contract, in a block an older reader parses with its own schema, which this build no longer
// holds. `repositories.mapped.*.cache.state` is one: contract 202 replaced that block with
// `live`, and the daemon writes it, in contract 152's shape, for a caller below 202 alone. Such a
// row is told apart by the records: the record of this build's own contract carries no such key
// path and the record of an earlier contract does. That earlier reader's own enumeration holds
// it, so the row is passed over here; a row no record carries at all is compared as any other,
// and fails.
//
// A row open at or below this build's contract (`openFrom`) is a field this build's reader takes
// any value of, a word of a grammar no list holds, so this module reads it with no `z.enum` and
// the case holds it to that. The row's values are what readers below `openFrom` admit, which
// their own schemas hold. The four rows of a claim's role are such rows from the deployment
// roles' contract entry, which this module reads by the role grammar (`legionStepRole`).
//
// The rows and the records are this build's (`daemon-api-records.ts`): `enumerated-fields.json`
// and `contract-shapes.json`, which hold the numbered entries', with the rows and the records
// each entry fixture adds over them, so a value an entry adds is compared as one the file holds.
// If this test fails because it is brittle, delete it.
test("every enumerated field the daemon declares holds this build's own values", () => {
  const build = daemonApiRecords(fixtureDir);
  const rows = build.enumeratedFields;
  expect(rows.length).toBeGreaterThan(0);
  const { members, problems } = enumeratedFields(ANSWER_SCHEMAS);
  expect(problems).toEqual([]);
  // A walk that read no enumeration would leave both directions below holding vacuously.
  expect(members.size).toBeGreaterThan(0);
  // Each answer's key paths, as `<answer> <keyPath>`, in the record of this build's own contract
  // and in the record of any earlier one.
  const ownPaths = new Set<string>();
  const earlierPaths = new Set<string>();
  for (const record of build.records) {
    const paths = record.contract === build.contract ? ownPaths : earlierPaths;
    for (const keyPath of record.keyPaths) {
      paths.add(`${record.answer} ${keyPath}`);
    }
  }

  for (const row of rows) {
    const field = `${row.answer} ${row.keyPath}`;
    if (!ownPaths.has(field) && earlierPaths.has(field)) {
      continue;
    }
    expect(
      ANSWER_SCHEMAS[row.answer],
      `the daemon declares \`${row.keyPath}\` of the ${row.answer} answer enumerated and ANSWER_SCHEMAS names no schema for that answer`
    ).toBeDefined();
    const read = members.get(field);
    if (row.openFrom !== undefined && row.openFrom <= build.contract) {
      expect(
        read,
        `the daemon opens \`${row.keyPath}\` of the ${row.answer} answer at ${row.openFrom}, at or below this build's contract ${build.contract}, and this module still reads it with a z.enum`
      ).toBeUndefined();
      continue;
    }
    expect(
      read,
      `the daemon declares \`${row.keyPath}\` of the ${row.answer} answer enumerated and this module reads it with no z.enum`
    ).toBeDefined();
    if (read === undefined) {
      continue;
    }
    expect(
      row.values.map((value) => value.value).sort(),
      `the daemon's \`${row.keyPath}\` of the ${row.answer} answer and this build's enumeration name different values`
    ).toEqual([...read].sort());
  }

  // The other direction: a field this module reads with a `z.enum` that the daemon's table does
  // not declare is a value the daemon could add without serving it down, and the loop above
  // would never reach it.
  const declared = new Set(rows.map((row) => `${row.answer} ${row.keyPath}`));
  const undeclared = [...members.keys()].filter((field) => !declared.has(field)).sort();
  expect(
    undeclared,
    `this module reads these fields with a z.enum and the daemon's table declares none of them: ${undeclared.join(", ")}`
  ).toEqual([]);
});

// The keys of the other half of a record, held to the schemas: every key path the daemon serves
// an answer at this build's own contract is one this module's schema of that answer names, but
// those `UNNAMED_KEY_PATHS` gives a reason for. The drift gate above holds the keys the goldens
// carry; this holds the keys of the record, which is taken from bodies richer than any golden, and
// which is the one an entry fixture composes over L's (`daemon-api-records.ts`). So an entry whose
// fixture adds a key path to an answer is red here until the schema names the key, before any
// golden carries it.
// If this test fails because it is brittle, delete it.
test("every key path the daemon serves this build's contract is one its schema names", () => {
  const build = daemonApiRecords(fixtureDir);
  const newest = build.records.filter((record) => record.contract === build.contract);
  expect(newest.length).toBeGreaterThan(0);
  const unnamed: string[] = [];
  const held = new Set<string>();
  const named = new Set<string>();
  for (const record of newest) {
    if (record.noBody) {
      continue;
    }
    const schemas = RECORD_SCHEMAS[record.answer];
    expect(schemas, `the ${record.answer} answer has no schema in RECORD_SCHEMAS`).toBeDefined();
    for (const schema of schemas ?? []) {
      walkSchema(record.answer, schema, (_node, steps) => {
        named.add(`${record.answer} ${recordKeyPath(steps)}`);
      });
    }
    for (const keyPath of record.keyPaths) {
      const field = `${record.answer} ${keyPath}`;
      held.add(field);
      if (!named.has(field) && UNNAMED_KEY_PATHS[field] === undefined) {
        unnamed.push(field);
      }
    }
  }
  expect(
    unnamed,
    `the daemon serves these key paths at contract ${build.contract} and this module's schema of their answer names none of them: ${unnamed.join(", ")}`
  ).toEqual([]);
  for (const field of Object.keys(UNNAMED_KEY_PATHS).sort()) {
    expect(held.has(field), `UNNAMED_KEY_PATHS names ${field}, which no record holds`).toBeTrue();
    expect(named.has(field), `UNNAMED_KEY_PATHS names ${field}, which a schema names`).toBeFalse();
  }
});

// The composition itself, held to the example fixtures it shares with the daemon's shape gate
// (`testdata/entry-fixture-examples/`, `internal/api`'s TestTheCompositionOfTheExampleFixtures):
// `base.json` stands for L's record, each `<id>_<slug>.json` is an entry fixture, and
// `expected.json` is the one record the newest of them composes, which both languages reach or are
// red. The examples make every operation a fixture holds, and the last removes what the first and
// the second add, so their order matters: in the reverse order the composition is refused, naming
// the entry and the operation, as the gate refuses a fixture an order puts before the entry whose
// key it changes.
test("the example entry fixtures compose the one record expected of them", () => {
  const examples = path.join(import.meta.dir, "..", "testdata", "entry-fixture-examples");
  const read = (name: string): ContractRecords =>
    JSON.parse(readFileSync(path.join(examples, name), "utf8"));
  const base = read("base.json");
  const files = entryFixtures(examples, false);
  expect(files.length).toBeGreaterThan(1);
  const numbered = (order: typeof files) =>
    order.map((file, rank) => ({
      name: file.name,
      number: base.contract + rank + 1,
      fixture: file.fixture,
    }));
  expect(composeEntries(base, numbered(files)).at(-1)).toEqual(read("expected.json"));

  const reversed = numbered([...files].reverse());
  expect(() => composeEntries(base, reversed)).toThrow(
    `entry ${reversed[0]?.name} (contract ${base.contract + 1}) removes the note answer, and the record before it holds no such answer`
  );
});

// A row an entry adds to `enumerated-fields.json` names each of its values once. The daemon's gate
// grows the row value by value (`withEnumeratedRows` in `internal/api`), so it refuses a value the
// added row names twice as surely as one the row before it holds, naming the entry; the
// composition here must refuse it too, or the two would compose different records from one
// fixture.
test("an entry row that adds one enumerated value twice is refused, naming the entry", () => {
  const examples = path.join(import.meta.dir, "..", "testdata", "entry-fixture-examples");
  const base: ContractRecords = JSON.parse(readFileSync(path.join(examples, "base.json"), "utf8"));
  expect(base.enumeratedFields.map((row) => row.keyPath)).toEqual([
    "issues.*.phase",
    "issues.*.role",
  ]);
  // A row the base holds, and a row no record before it declares.
  for (const keyPath of ["issues.*.phase", "issues.*.kind"]) {
    const entry = {
      name: "20261126000000_twice",
      number: base.contract + 1,
      fixture: {
        answers: [],
        routes: [],
        answerRows: [],
        enumeratedRows: [{ answer: "state", keyPath, values: ["merging", "merging"] }],
      },
    };
    expect(() => composeEntries(base, [entry])).toThrow(
      `entry 20261126000000_twice (contract ${base.contract + 1}) adds \`merging\` to \`${keyPath}\` of the state answer in enumerated-fields.json, and that row holds it already`
    );
  }
});

// An entry opens a row of `enumerated-fields.json` that a row before it declares and no entry
// before it opened, as the daemon's gate requires (`withEnumeratedRows` in `internal/api`): a row
// no record before it declares is refused, naming the entry, and so is an entry that opens a row
// an entry before it opened. The first opening of the base's `issues.*.role` is taken, open from
// the entry's number, which is the control: the refusals are of the two conditions alone.
test("an entry row that opens no row, or an open one, is refused, naming the entry", () => {
  const examples = path.join(import.meta.dir, "..", "testdata", "entry-fixture-examples");
  const base: ContractRecords = JSON.parse(readFileSync(path.join(examples, "base.json"), "utf8"));
  const opening = (name: string, number: number, keyPath: string) => ({
    name,
    number,
    fixture: {
      answers: [],
      routes: [],
      answerRows: [],
      enumeratedRows: [{ answer: "state", keyPath, values: [], open: true as const }],
    },
  });
  const first = opening("20261126000000_open", base.contract + 1, "issues.*.role");
  const opened = composeEntries(base, [first]).at(-1)?.enumeratedFields;
  expect(opened?.find((row) => row.keyPath === "issues.*.role")?.openFrom).toBe(base.contract + 1);
  expect(opened?.find((row) => row.keyPath === "issues.*.phase")?.openFrom).toBeUndefined();

  expect(() =>
    composeEntries(base, [opening("20261126000000_open", base.contract + 1, "issues.*.kind")])
  ).toThrow(
    `entry 20261126000000_open (contract ${base.contract + 1}) opens \`issues.*.kind\` of the state answer in enumerated-fields.json, and the rows before it hold no such row`
  );
  const again = opening("20261126000001_again", base.contract + 2, "issues.*.role");
  expect(() => composeEntries(base, [first, again])).toThrow(
    `entry 20261126000001_again (contract ${base.contract + 2}) opens \`issues.*.role\` of the state answer in enumerated-fields.json, and that row is open from ${base.contract + 1} already`
  );
});

test("state preserves new settings and workflow-owned status write fields", () => {
  for (const [name, schema] of [
    ["state.json", LegionStateResponse],
    ["observed-state.json", LegionObservedStateResponse],
  ] as const) {
    const state = fixture(name) as { settings: Record<string, unknown> };
    state.settings.a_later_legion_yaml_key = "ridden loosely";
    expect<unknown>(schema.parse(state).settings, name).toEqual(state.settings);
  }

  const state = fixture("state-stage3.json") as {
    pendingStatusWrites: { payload: Record<string, unknown> }[];
  };
  const write = state.pendingStatusWrites[0];
  if (write === undefined) {
    throw new Error("state-stage3 fixture lacks its pending status write");
  }
  write.payload.somethingNew = "the workflow owns this shape";
  expect(LegionStateResponse.parse(state).pendingStatusWrites?.[0]?.payload).toEqual(write.payload);
});

test("a worker role this build does not know leaves the rest of the state readable", () => {
  const state = fixture("state.json") as {
    issues: Record<string, { workers: Record<string, unknown> }>;
  };
  const workers = state.issues["LEGION-208"]?.workers;
  if (workers?.planner === undefined || workers.implementer === undefined) {
    throw new Error("state fixture lacks LEGION-208's planner and implementer");
  }
  workers.auditor = workers.planner;

  const parsed = LegionStateResponse.parse(state).issues["LEGION-208"]?.workers;
  expect<unknown>(parsed?.planner).toEqual(workers.planner);
  expect<unknown>(parsed?.implementer).toEqual(workers.implementer);
  expect<unknown>(parsed?.auditor).toEqual(workers.planner);
});

function isSchema(value: unknown): value is z.ZodType {
  return (
    typeof value === "object" &&
    value !== null &&
    "def" in value &&
    "safeParse" in value &&
    typeof value.safeParse === "function"
  );
}

/** The module's exported schemas of one side of the wire, keyed by export name: the answer side
 * is every exported schema whose name ends in `Response`, the message side every one whose name
 * ends in `Message` (what the daemon publishes on the bus, `legionStateMessage`), and the request
 * side every other one. The roster is derived rather than listed so that a schema a later change
 * adds is held by the cases that walk it without anyone adding a row — a list somebody must
 * remember to extend is the very defect this issue is about, and a merge has already brought a
 * schema no list named. The exports that are no schema at all (`LEGION_PHASES` and the other
 * frozen lists) are left out by `isSchema`, so the suffix alone is not trusted. */
function exportedSchemas(side: "answer" | "message" | "request"): Record<string, z.ZodType> {
  const roster: Record<string, z.ZodType> = {};
  for (const [name, value] of Object.entries(legionApi)) {
    const sideOfName = name.endsWith("Response")
      ? "answer"
      : name.endsWith("Message")
        ? "message"
        : "request";
    if (isSchema(value) && sideOfName === side) {
      roster[name] = value;
    }
  }
  return roster;
}

/** What zod 4.3.6 marks an object node with, read rather than built: a stripping object has no
 * `catchall`, a refusing one a `never`, a loose one an `unknown`. */
type ObjectMark = "strips" | "refuses" | "loose";

function objectMark(node: z.ZodObject): ObjectMark {
  const catchall = node.def.catchall?._zod.def.type;
  if (catchall === undefined) {
    return "strips";
  }
  return catchall === "never" ? "refuses" : "loose";
}

function objectCensus(roots: Record<string, z.ZodType>): Record<ObjectMark, string[]> {
  const found: Record<ObjectMark, string[]> = { strips: [], refuses: [], loose: [] };
  const seen = new Set<z.core.$ZodType>();
  for (const [name, schema] of Object.entries(roots)) {
    walkSchema(name, schema, (node, steps) => {
      if (!(node instanceof z.ZodObject) || seen.has(node)) {
        return;
      }
      seen.add(node);
      found[objectMark(node)].push(`${name}${censusPath(steps)}`);
    });
  }
  for (const paths of Object.values(found)) {
    paths.sort();
  }
  return found;
}

// The whole answer side strips, not only what a golden passes through: a body reaches the eight
// or so objects its own route carries, so a partial edit that left one nested view refusing would
// pass every other case here. The census walks every answer schema the module exports — the
// roster is derived, so a schema a later change adds is walked without anyone adding a row — and
// every node below them, and reads zod's own mark on each object. A message the daemon publishes
// is written by the daemon as a body is and read by whoever follows its subject, so the census
// walks every message schema too, after the answers, so that a block both carry is counted at the
// answer's path. What it holds is the shape: nothing refuses, and `settings` alone is loose. The
// roster and the number of nodes walked are printed rather than pinned, since a count goes stale
// at every addition.
// If this test fails because it is brittle, delete it.
test("every answer-side object strips a key it does not name", () => {
  // The mark first, on three nodes built here: were a zod release to stop setting `catchall`,
  // every node would read as stripping and the census below would pass proving nothing.
  expect({
    strict: objectMark(z.strictObject({})),
    stripping: objectMark(z.object({})),
    loose: objectMark(z.looseObject({})),
  }).toEqual({ strict: "refuses", stripping: "strips", loose: "loose" });

  const roster = { ...exportedSchemas("answer"), ...exportedSchemas("message") };
  const found = objectCensus(roster);
  const names = Object.keys(roster).sort();
  const nodes = found.strips.length + found.loose.length + found.refuses.length;
  console.log(
    `answer roster (${names.length} schemas, ${nodes} object nodes): ${names.join(", ")}`
  );

  // A predicate that matched nothing would leave every assertion below holding vacuously.
  expect(names.length).toBeGreaterThan(0);
  expect(found.refuses).toEqual([]);
  // `settings` is the one loose block (contract 35). The state answer and its observed view carry
  // the same node, which the census walks once, at the path of the first of the two in the
  // module's name order. A pending status write's `payload` is a record, not an object, and is no
  // node of this census.
  expect(found.loose).toEqual(["LegionObservedStateResponse.settings"]);
  expect(found.strips.length).toBeGreaterThan(0);
});

// A later daemon may add a key to an object of the state. The reader takes the body and drops the
// key, so the body parses to what the same body without it parses to. `laterField` is a name no
// schema here declares, planted under `admission` and under an issue's `slot`. An issue in
// `integrating`, the phase the enumeration names for a later workflow slice, parses too.
test("state accepts and drops a field a later daemon adds", () => {
  const current = LegionStateResponse.safeParse(fixture("state.json"));
  expect(current.success).toBeTrue();

  const later = fixture("state.json") as {
    admission: Record<string, unknown>;
    issues: Record<string, { phase: string; slot?: Record<string, unknown> }>;
  };
  const laterIssue = later.issues["LEGION-208"];
  if (laterIssue === undefined || laterIssue.slot === undefined) {
    throw new Error("state fixture lacks LEGION-208 or its slot");
  }
  later.admission.laterField = 1;
  laterIssue.slot.laterField = "LEGION-209";

  const parsed = LegionStateResponse.safeParse(later);
  expect(parsed.success).toBeTrue();
  expect(parsed.data).toEqual(current.data);

  laterIssue.phase = "integrating";
  expect(LegionStateResponse.safeParse(later).success).toBeTrue();
});

// Contract 40: the state golden carries LEGION-212, a root waiting on a person whose question the
// person answered. Both shapes of `waitingOn` parse, an answer comes with the act that gave it,
// and a wait half answered, an act no answer names, or a `kind` no shape has is refused.
// If this test fails because it is brittle, delete it.
test("the state golden carries what an awaiting_person root waits on", () => {
  const state = fixture("state.json") as {
    issues: Record<string, { phase: string; waitingOn?: Record<string, unknown> }>;
  };
  const waiting = state.issues["LEGION-212"];
  if (waiting === undefined || waiting.waitingOn === undefined) {
    throw new Error("state fixture lacks LEGION-212 or its waitingOn");
  }
  expect(waiting.phase).toBe("awaiting_person");
  expect(waiting.waitingOn).toEqual({
    kind: "ask",
    ask: "9a8fd348-55d5-4d72-a793-3cd037f75f13",
    since: "2126-09-22T08:05:00Z",
    answeredAt: "2126-09-22T09:12:00Z",
    answeredBy: "ask",
  });

  const parses = (waitingOn: Record<string, unknown>) => {
    waiting.waitingOn = waitingOn;
    return LegionStateResponse.safeParse(state).success;
  };
  expect(parses({ kind: "ask", ask: "ask-7" })).toBeTrue();
  expect(parses({ kind: "gate", gateVersion: 3, artifactId: "spec-doc" })).toBeTrue();
  expect(
    parses({
      kind: "gate",
      gateVersion: 3,
      artifactId: "spec-doc",
      answeredAt: "2026-09-22T09:21:00Z",
      answeredBy: "approved",
    })
  ).toBeTrue();
  expect(parses({ kind: "ask", ask: "ask-7", answeredAt: "2026-09-22T09:21:00Z" })).toBeFalse();
  expect(parses({ kind: "ask", ask: "ask-7", answeredBy: "ask" })).toBeFalse();
  expect(
    parses({ kind: "ask", ask: "ask-7", answeredAt: "2026-09-22T09:21:00Z", answeredBy: "guess" })
  ).toBeFalse();
  // `artifactId` is no field this plugin reads, so a gate wait without it is read, not refused;
  // the discriminator is the one key the union itself requires.
  expect(parses({ kind: "gate", gateVersion: 3 })).toBeTrue();
  expect(parses({ kind: "other", ask: "ask-7" })).toBeFalse();
});

// Contract 141: the state golden carries LEGION-208, a root, and LEGION-209, a child of its
// tree, each under two experiments — the tree experiment `memory`, whose answer every issue of
// the tree shows, and the issue experiment `plan-length`, drawn for each issue on its own, so
// the two stand in different arms of it — and LEGION-210, whose hand-over settled it at no arm:
// an empty variant, an empty mode and no instant. An issue no experiment holds an answer for
// carries no key at all, as does every issue of the body served a caller before 141, so the
// field is optional; a daemon before this contract sent none, and its state must still parse.
// If this test fails because it is brittle, delete it.
test("the state golden carries the experiments each issue was drawn for", () => {
  const state = fixture("state.json") as {
    issues: Record<string, Record<string, unknown>>;
  };
  const issueOf = (key: string) => {
    const issue = state.issues[key];
    if (issue === undefined) {
      throw new Error(`state fixture lacks ${key}`);
    }
    return issue;
  };
  const drawn = issueOf("LEGION-208");
  expect(drawn.assignments).toEqual([
    {
      experiment: "memory",
      variant: "memory",
      mode: "random",
      drawnAt: "2126-09-20T11:04:05Z",
    },
    {
      experiment: "plan-length",
      variant: "short",
      mode: "random",
      drawnAt: "2126-09-21T18:42:11Z",
    },
  ]);
  // The issue experiment's arm is the issue's own: the child of that tree stands in the other.
  expect((issueOf("LEGION-209").assignments as Record<string, unknown>[])[1]?.variant).toBe("long");
  // The hand-over's answer: an arm and a mode, both empty, and no instant at all.
  expect(issueOf("LEGION-210").assignments).toEqual([
    { experiment: "plan-length", variant: "", mode: "" },
  ]);
  // An issue no experiment has reached carries no key.
  expect(issueOf("LEGION-211").assignments).toBeUndefined();
  // The group an experiment that sets how its issues are done gave the child, as its draw
  // recorded it: the parse keeps it, and a group that is no string is refused.
  const planned = LegionStateResponse.parse(state).issues["LEGION-209"]?.assignments?.find(
    (row) => row.experiment === "planning"
  );
  expect(planned?.plan).toBe("default");
  const child = issueOf("LEGION-209");
  const childDraws = child.assignments;
  const selectedDraws = [
    { experiment: "planning", variant: "baseline", plan: "default", ownerPlanSelected: true },
  ];
  child.assignments = selectedDraws;
  expect(LegionStateResponse.parse(state).issues["LEGION-209"]?.assignments).toEqual(selectedDraws);
  child.assignments = childDraws;

  const parses = () => LegionStateResponse.safeParse(state).success;
  expect(parses()).toBeTrue();

  // A state from a daemon before contract 141, and one served to a pod below it.
  const held = drawn.assignments;
  delete drawn.assignments;
  expect(parses()).toBeTrue();
  drawn.assignments = held;
  expect(parses()).toBeTrue();

  drawn.assignments = [{ experiment: "", variant: "memory", mode: "random" }];
  expect(parses()).toBeFalse();
  drawn.assignments = [{ experiment: "memory", variant: 1, mode: "random" }];
  expect(parses()).toBeFalse();
  drawn.assignments = [
    { experiment: "memory", variant: "memory", mode: "random", drawnAt: "the morning" },
  ];
  expect(parses()).toBeFalse();
  // A row that leaves out `variant` or `mode` is no row this daemon writes, and no plugin code
  // reads either field (LEGION_ANSWER_READS), so the reader takes the row with the key lost
  // rather than refuse the whole state over a field it never reads (dispatch://INFRA-2694, R4).
  drawn.assignments = [{ experiment: "memory", mode: "random" }];
  expect(parses()).toBeTrue();
  drawn.assignments = [{ experiment: "memory", variant: "memory" }];
  expect(parses()).toBeTrue();
  // A group that is no string, and an empty one: the daemon leaves the key off where the arm
  // named no group.
  drawn.assignments = [{ experiment: "planning", variant: "b", mode: "random", plan: 1 }];
  expect(parses()).toBeFalse();
  drawn.assignments = [{ experiment: "planning", variant: "b", mode: "random", plan: "" }];
  expect(parses()).toBeFalse();
  drawn.assignments = held;
  expect(parses()).toBeTrue();
});

// Contract 246: the state golden carries LEGION-219, whose quiet pod the idle rule has held for
// background work since the evening before: the reason in the rule's own word, the first and the
// newest pass of the streak, and the kind the session reported. An issue whose pod no hold stands
// on carries no key at all, as does every issue of the body served a caller before 246, so the
// field is optional; a daemon before this contract sent none, and its state must still parse.
// If this test fails because it is brittle, delete it.
test("the state golden carries a held pod's standing hold", () => {
  const state = fixture("state.json") as {
    issues: Record<string, Record<string, unknown>>;
  };
  const kept = state.issues["LEGION-219"];
  if (kept === undefined) {
    throw new Error("state fixture lacks LEGION-219");
  }
  expect(kept.podHold).toEqual({
    reason: "background_work",
    firstAt: "2126-09-21T22:04:00Z",
    at: "2126-09-22T09:17:00Z",
    detail: "async-job",
  });
  expect(state.issues["LEGION-208"]?.podHold).toBeUndefined();

  const parses = () => LegionStateResponse.safeParse(state).success;
  expect(parses()).toBeTrue();

  const held = kept.podHold;
  delete kept.podHold;
  expect(parses()).toBeTrue();
  // A reason a later daemon adds is read rather than refused, and a hold with no detail is the
  // shape of every hold whose record holds none.
  kept.podHold = {
    reason: "a_later_hold",
    firstAt: "2026-09-21T22:04:00Z",
    at: "2026-09-22T09:17:00Z",
  };
  expect(parses()).toBeTrue();
  kept.podHold = { reason: "", firstAt: "2026-09-21T22:04:00Z", at: "2026-09-22T09:17:00Z" };
  expect(parses()).toBeFalse();
  kept.podHold = { reason: 7, firstAt: "2026-09-21T22:04:00Z", at: "2026-09-22T09:17:00Z" };
  expect(parses()).toBeFalse();
  kept.podHold = { reason: "image", firstAt: "the evening", at: "2026-09-22T09:17:00Z" };
  expect(parses()).toBeFalse();
  kept.podHold = held;
  expect(parses()).toBeTrue();
});

// The checking role's report carries no commit (the look pushed nothing) and a verdict the
// daemon holds to pass, pending or fail; a phase completion keeps its commit. A pending report
// names when the agent asks to be woken for its next look, an offset timestamp.
test("a check report is a completion without a commit", () => {
  const report = { grantId: "grant-207", summary: "Driven in production." };
  for (const verdict of ["pass", "pending", "fail"]) {
    expect(LegionHandoffCompleteRequest.safeParse({ ...report, verdict }).success).toBeTrue();
  }
  expect(
    LegionHandoffCompleteRequest.safeParse({ ...report, verdict: "pass", commit: "" }).success
  ).toBeFalse();
  expect(
    LegionHandoffCompleteRequest.safeParse({
      ...report,
      verdict: "pending",
      wakeAt: "2026-10-19T09:00:00Z",
    }).success
  ).toBeTrue();
  expect(
    LegionHandoffCompleteRequest.safeParse({ ...report, verdict: "pending", wakeAt: "tomorrow" })
      .success
  ).toBeFalse();
  expect(
    LegionHandoffCompleteRequest.safeParse({
      ...report,
      verdict: "pending",
      wake_at: "2026-10-19T09:00:00Z",
    }).success
  ).toBeFalse();
});

// What `z.iso.datetime({ offset: true })` alone would take and Go's `time.Time` decode refuses:
// a time with no seconds. The plugin's `wake_at` validates against this same schema
// (`packages/pi-shared/src/legion-phase-ops.ts`), so both sides refuse the same strings and the
// agent is told which field is wrong rather than reading the daemon's generic invalid-body error.
test("wakeAt refuses a time with no seconds, as the daemon's decode does", () => {
  const report = {
    grantId: "grant-207",
    summary: "Driven in production.",
    verdict: "pending",
  };
  const refused = LegionHandoffCompleteRequest.safeParse({
    ...report,
    wakeAt: "2026-11-06T10:00Z",
  });
  expect(refused.success).toBeFalse();
  expect(refused.error?.issues.map((issue) => issue.path.join("."))).toEqual(["wakeAt"]);
  expect(LegionInstant.safeParse("2026-11-06T10:00Z").success).toBeFalse();
  for (const wakeAt of [
    "2026-11-06T10:00:00Z",
    "2026-11-06T10:00:00.5Z",
    "2026-11-06T10:00:00+02:00",
  ]) {
    expect(LegionHandoffCompleteRequest.safeParse({ ...report, wakeAt }).success).toBeTrue();
  }
});

// The completion that ends the retro rates the plan the issue ran: `planRating`, a whole number from
// 1 to 5, and `planReason`, why, in one to 2,000 characters counted as the daemon counts them
// (Unicode code points) and not all blank, the two together. A completion that carries neither
// stays what it was.
test("the retro's completion rates the plan from 1 to 5 with a reason", () => {
  const completion = { grantId: "g", summary: "s", verdict: "" };
  const retro = { ...completion, planRating: 4, planReason: "r" };
  expect(LegionHandoffCompleteRequest.parse(retro)).toEqual(retro);
  expect(LegionHandoffCompleteRequest.safeParse(completion).success).toBeTrue();
  for (const planRating of [1, 5]) {
    expect(LegionHandoffCompleteRequest.safeParse({ ...retro, planRating }).success).toBeTrue();
  }
  for (const planRating of [0, 6, -1, 4.5]) {
    expect(LegionHandoffCompleteRequest.safeParse({ ...retro, planRating }).success).toBeFalse();
  }
  for (const planReason of ["", " \t\n", "a".repeat(2001)]) {
    expect(LegionHandoffCompleteRequest.safeParse({ ...retro, planReason }).success).toBeFalse();
  }
  // 2,000 code points of two UTF-16 units each is 2,000 characters, as the daemon counts them.
  expect(
    LegionHandoffCompleteRequest.safeParse({ ...retro, planReason: "😀".repeat(2000) }).success
  ).toBeTrue();
  expect(
    LegionHandoffCompleteRequest.safeParse({ ...completion, planRating: 4 }).success
  ).toBeFalse();
  expect(
    LegionHandoffCompleteRequest.safeParse({ ...completion, planReason: "r" }).success
  ).toBeFalse();
});

// A rating's rule is the daemon's, and the request schema states it again: the scale, the pair,
// blank and the bound. Blank is Go's strings.TrimSpace on the daemon's side, so the schema reads
// it by goBlankPattern rather than by JavaScript's trim, and `./go-blank.ts`'s doc comment names
// the two characters on which the two differ. Every case the daemon's golden test answered is run
// through the schema, and the schema must take exactly the ones the daemon accepted.
test("the request schema takes exactly the ratings the daemon takes", () => {
  const { cases } = PlanRatingCases.parse(fixture("plan-rating-cases.json"));
  const parted = cases
    .filter((c) => {
      const { name: _name, verdict, ...rating } = c;
      const taken = LegionHandoffCompleteRequest.safeParse({
        grantId: "g",
        summary: "s",
        verdict: "",
        ...rating,
      }).success;
      return taken !== (verdict === "accepted");
    })
    .map((c) => `${c.name}: the daemon answers ${c.verdict}`);
  expect(parted).toEqual([]);
});

// Contract 219: a step that failed names the step its task returns to, `returnTo`, by its place in
// the task, 1 for its first. Only a completion with the verdict fail names one
// (RETURN_TO_NEEDS_FAIL), and a place below 1 is none (INVALID_RETURN_TO). A completion that
// names none stays what it was.
test("a failed step's completion names the step its task returns to", () => {
  const failed = { grantId: "g", summary: "s", verdict: "fail", returnTo: 2 };
  expect(LegionHandoffCompleteRequest.parse(failed)).toEqual(failed);
  expect(LegionHandoffCompleteRequest.safeParse({ ...failed, returnTo: 1 }).success).toBeTrue();
  for (const returnTo of [0, -1, 1.5]) {
    expect(LegionHandoffCompleteRequest.safeParse({ ...failed, returnTo }).success).toBeFalse();
  }
  for (const verdict of ["pass", "pending", ""]) {
    expect(LegionHandoffCompleteRequest.safeParse({ ...failed, verdict }).success).toBeFalse();
    const { returnTo: _, ...without } = { ...failed, verdict };
    expect(LegionHandoffCompleteRequest.safeParse(without).success).toBeTrue();
  }
});

// Contract 219: register_plan answers the plan it took, its version and each task with the steps
// its block names as the plan writes them (`role` or `role:key`). A task whose block names none
// runs the project's default steps and is answered with no step, an empty list and never null.
// The contract entry 20261125174555 (running-step): a task that runs carries `running`, a list of one entry, the act it stands at once
// the version is taken, with the role whose agent works it; a task that does not run carries none.
// No plugin code reads a field of the answer, so the reader takes each as optional and refuses
// only a value of the wrong type; the `legion` tool hands the agent what this schema keeps, so
// `running` must be kept whole. The contract entry 20261204223640 (several-tasks): each task
// carries `needs`, the tasks it needs by id, and the plan `added`, the tasks the version added by
// id, each an empty list for none and never null, and both are kept whole for the same reason.
// If this test fails because it is brittle, delete it.
test("register_plan answers what its version added and each task with its steps, its needs and the act it runs", () => {
  expect(LegionPlanRegisterResponse.parse(fixture("plan-register.json"))).toEqual({
    plan: {
      version: 4,
      added: ["a"],
      tasks: [
        {
          id: "a",
          steps: ["implementer", "reviewer"],
          needs: [],
          running: [{ kind: "step", place: 1, role: "implementer" }],
        },
      ],
    },
  });
  const none = { plan: { version: 1, tasks: [{ id: "a", steps: [] }] } };
  expect(LegionPlanRegisterResponse.parse(none)).toEqual(none);
  const several = {
    plan: {
      version: 2,
      added: ["b"],
      tasks: [
        { id: "a", steps: ["implementer"], needs: [] },
        { id: "b", steps: ["implementer", "reviewer"], needs: ["a"] },
      ],
    },
  };
  expect(LegionPlanRegisterResponse.parse(several)).toEqual(several);
  const addsNone = { plan: { version: 3, added: [], tasks: several.plan.tasks } };
  expect(LegionPlanRegisterResponse.parse(addsNone)).toEqual(addsNone);
  const atRetro = {
    plan: {
      version: 2,
      tasks: [
        {
          id: "a",
          steps: ["implementer", "reviewer"],
          running: [{ kind: "retro", place: 0, role: "implementer" }],
        },
      ],
    },
  };
  expect(LegionPlanRegisterResponse.parse(atRetro)).toEqual(atRetro);
  for (const task of [
    { id: "a", steps: null },
    { id: "", steps: [] },
    { id: "a", steps: [], running: [{ kind: "step", place: -1, role: "implementer" }] },
    { id: "a", steps: [], running: [{ kind: "", place: 1, role: "implementer" }] },
    { id: "a", steps: [], running: { kind: "step", place: 1, role: "implementer" } },
    { id: "a", steps: [], needs: null },
    { id: "a", steps: [], needs: [""] },
    { id: "a", steps: [], needs: "a" },
  ]) {
    expect(
      LegionPlanRegisterResponse.safeParse({ plan: { version: 1, tasks: [task] } }).success
    ).toBeFalse();
  }
  for (const added of [null, [""], "a"]) {
    expect(
      LegionPlanRegisterResponse.safeParse({ plan: { version: 1, added, tasks: none.plan.tasks } })
        .success
    ).toBeFalse();
  }
  expect(
    LegionPlanRegisterResponse.safeParse({ plan: { version: 0, tasks: none.plan.tasks } }).success
  ).toBeFalse();
});

// Contract 75: a claim the daemon holds a cause for says why it failed — the one word of
// `supervise.FailureCause`, the sentence beside it, the moment and the counts it failed with —
// and a held issue says which phase its hold stopped, beside the reason the hold may have. The
// state golden carries LEGION-210, held from implementing after its implementer failed, and the
// forget-session golden carries the operator's shape of the same record. A claim that never
// failed carries no `failure`, a backfilled one carries no `at`, and a word the seven do not
// name is refused rather than read.
// If this test fails because it is brittle, delete it.
test("a failed claim carries its cause", () => {
  const state = fixture("state.json") as {
    issues: Record<
      string,
      {
        holdReason?: string;
        heldFrom?: string;
        workers: Record<string, { claim: { failure?: Record<string, unknown> } }>;
      }
    >;
  };
  const held = state.issues["LEGION-210"];
  const failed = held?.workers.implementer?.claim;
  if (held === undefined || failed === undefined) {
    throw new Error("state fixture lacks LEGION-210's implementer");
  }
  expect({ holdReason: held.holdReason, heldFrom: held.heldFrom }).toEqual({
    holdReason: "escalated",
    heldFrom: "implementing",
  });
  const record = {
    cause: "died" as const,
    detail: "launch failures ran out",
    at: "2126-09-22T08:47:03Z",
    attempts: { launchFailures: 4, deaths: 1, promptFailures: 0, promptRetires: 0 },
  };
  expect(failed.failure).toEqual(record);

  // Both keys survive the parse: the answer side strips what it does not name, so a reader of
  // the state sees them only because `legion-api.ts` names both.
  const parsed = LegionStateResponse.parse(state).issues["LEGION-210"];
  expect(parsed?.heldFrom).toBe("implementing");
  expect(parsed?.workers?.implementer?.claim?.failure).toEqual(record);

  // A failure the migration backfilled carries no moment, and the record outlives the claim's
  // retirement; a cause outside the seven words, or a held phase outside the workflow's, is
  // refused.
  failed.failure = {
    cause: "unrecorded",
    detail: "launch failures ran out",
    attempts: { launchFailures: 4, deaths: 1, promptFailures: 0, promptRetires: 0 },
  };
  expect(LegionStateResponse.safeParse(state).error?.issues ?? []).toEqual([]);
  failed.failure = { ...failed.failure, cause: "exploded" };
  expect(LegionStateResponse.safeParse(state).success).toBeFalse();
  failed.failure = undefined;
  held.heldFrom = "unrecorded";
  expect(LegionStateResponse.safeParse(state).success).toBeFalse();
  held.heldFrom = undefined;
  expect(LegionStateResponse.safeParse(state).error?.issues ?? []).toEqual([]);

  const claim = fixture("operator-forget-session.json") as { failure?: Record<string, unknown> };
  expect(claim.failure).toEqual({
    cause: "launch_refused",
    detail: "launch failures ran out: resume the pane: the session table holds no such session",
    at: "2026-09-22T09:28:41Z",
    attempts: { launchFailures: 3, deaths: 0, promptFailures: 0, promptRetires: 0 },
  });
  // A failure record with no `attempts` is read as the two keys it carries, not refused: every
  // field this build does not name in its own read set is optional, so a daemon that stops
  // serving one loses that key rather than the body (daemon-client.test.ts).
  claim.failure = { cause: "died", detail: "it died" };
  expect(LegionOperatorClaimResponse.parse(claim).failure).toEqual({
    cause: "died",
    detail: "it died",
  });
  claim.failure = undefined;
  expect(LegionOperatorClaimResponse.safeParse(claim).error?.issues ?? []).toEqual([]);
});

// The set those words come from is closed, and it is written twice: the constants of
// `supervise.FailureCause` and `LEGION_FAILURE_CAUSES` here. Nothing compares two hand-kept
// lists, and a Go word with no word here would make this enum refuse the whole state body of
// every plugin that reads it. So Go writes its own roster into a fixture
// (`internal/api`'s TestFailureCausesGolden) and this holds the enum to it, word for word and
// in the daemon's own order: a cause added to one side alone fails here, and a cause renamed
// on either side does too.
test("the cause set is the daemon's, word for word", () => {
  const written = fixture("failure-causes.json") as { causes: string[] };
  expect(written.causes).toEqual([...LEGION_FAILURE_CAUSES]);
});

// The project release's `outcome`, `endedBy` and a stopped claim's `ended` are strict enums as
// well, and the state carries the release, so a Go word with no word here refuses the whole state
// body at every plugin that reads it. Go writes each roster into one fixture
// (`internal/api`'s TestProjectReleaseWordsGolden) and this holds each enum to its list, word for
// word and in the daemon's own order.
test("the project release's words are the daemon's, word for word", () => {
  expect(fixture("project-release-words.json")).toEqual({
    outcomes: [...LEGION_RELEASE_OUTCOMES],
    endedBy: [...LEGION_PROJECT_RELEASE_ENDERS],
    ended: [...LEGION_RELEASED_CLAIM_ENDS],
  });
});

// Check c4: every schema the module exports whose name does not end in `Response` is a body the
// plugin sends or a part of one, and each refuses a body carrying a key it does not name — at its
// own level and at every object below it. The roster is derived from the module's exports, so a
// request shape a later change adds is held to this without anyone adding a row, and the walk
// reaches each nested object, the capability report's `rows` among them, rather than a row of the
// case below standing in for one.
// If this test fails because it is brittle, delete it.
test("every request-side object refuses a key it does not name", () => {
  const roster = exportedSchemas("request");
  const found = objectCensus(roster);
  const names = Object.keys(roster).sort();
  const nodes = found.strips.length + found.loose.length + found.refuses.length;
  console.log(
    `request roster (${names.length} schemas, ${nodes} object nodes): ${names.join(", ")}`
  );

  // A predicate that matched nothing would leave every assertion below holding vacuously.
  expect(names.length).toBeGreaterThan(0);
  expect(found.strips).toEqual([]);
  expect(found.loose).toEqual([]);
  expect(found.refuses.length).toBeGreaterThan(0);
});

// What only a real body can prove, route by route: the body each route sends parses, and a body
// missing a required field is refused. That a body carrying a key no schema names is refused is
// held at every depth by the census above, for every request schema the module exports.
test("every request the plugin sends parses and names its required fields", () => {
  const ready = fixtureBody("ready.json");
  const readyForUpdate = fixtureBody("ready-for-update.json");
  const report = LegionCapabilityReport.parse(ready.capabilities);
  const activity = {
    at: "2026-11-05T05:10:00Z",
    backgroundWork: { running: true, kinds: ["subagent"] },
    phase: { nextReminderAt: null },
  };
  const activityRequest = {
    claimToken: "legion-legion-legion-208-implementer",
    sessionId: "ses_implementer_208",
    secret: CLAIM_SECRET,
    activity,
  };
  // A route and a body it must accept, whose first key is a field the schema requires.
  const requests: ReadonlyArray<readonly [string, z.ZodType, Record<string, unknown>]> = [
    [
      "grant",
      LegionGrantRequest,
      { sessionId: "ses_208", secret: CLAIM_SECRET, tree: "LEGION-208", issue: "LEGION-209" },
    ],
    [
      "controller grant",
      LegionControllerGrantRequest,
      { sessionId: "ses_controller", secret: "s" },
    ],
    [
      "handoff complete",
      LegionHandoffCompleteRequest,
      {
        grantId: "grant-208",
        summary: "completed",
        verdict: "",
        commit: "abc123",
        report: '{"head":"abc123"}',
      },
    ],
    [
      "review submit",
      LegionReviewSubmitRequest,
      { grantId: "grant-208", event: "approve", body: "" },
    ],
    [
      "issue status",
      LegionIssueStatusRequest,
      { grantId: "grant-208", issue: "LEGION-208", status: "todo", expectedSequence: 10 },
    ],
    [
      "project pause",
      LegionProjectPauseRequest,
      { grantId: "controller-grant-1", reason: "the model provider is refusing every turn" },
    ],
    ["project resume", LegionProjectResumeRequest, { grantId: "controller-grant-1" }],
    [
      "replay one give-up",
      LegionIntakeReplayRequest,
      { grantId: "controller-grant-1", giveUp: 41 },
    ],
    [
      "replay a consumer's give-ups",
      LegionIntakeReplayRequest,
      { grantId: "controller-grant-1", consumer: "legion-go-LEGION-dispatch", throughSeq: 6044896 },
    ],
    [
      "discard one give-up",
      LegionIntakeDiscardRequest,
      {
        grantId: "controller-grant-1",
        giveUp: 41,
        reason: "the listener published a non-JSON body",
      },
    ],
    [
      "discard a consumer's give-ups",
      LegionIntakeDiscardRequest,
      {
        grantId: "controller-grant-1",
        consumer: "legion-go-LEGION-dispatch",
        throughSeq: 6044896,
        reason: "the listener published a non-JSON body",
      },
    ],
    // The operator's pause is the CLI's body, not the plugin's; it is held here as the mirror of
    // the Go shape, as the escalation below is.
    [
      "operator project pause",
      LegionOperatorProjectPauseRequest,
      { reason: "the model provider is refusing every turn" },
    ],
    [
      "claim recovery",
      LegionClaimRequest,
      { grantId: "grant-208", issue: "LEGION-209", role: "implementer" },
    ],
    ["pod update", LegionPodUpdateRequest, { grantId: "grant-208", issue: "LEGION-209" }],
    [
      "controller notice",
      LegionControllerNoticeRequest,
      { grantId: "controller-grant-1", key: "legion-outbox:41" },
    ],
    [
      "claim recovery of a role of the issue's plan",
      LegionClaimRequest,
      { grantId: "grant-208", issue: "LEGION-209", role: "checker" },
    ],
    [
      "gate register",
      LegionGateRegisterRequest,
      {
        grantId: "grant-208",
        issue: "LEGION-208",
        artifactId: "d2f1c6b4-8e07-4a53-9c1d-6b8f2e5a7093",
        version: 7,
      },
    ],
    ["wave release", LegionWaveReleaseRequest, { grantId: "grant-208", issues: ["LEGION-209"] }],
    [
      "phase backward",
      LegionPhaseBackwardRequest,
      { grantId: "grant-208", to: "implementing", reason: "test failed" },
    ],
    [
      "phase retry",
      LegionPhaseRetryRequest,
      { grantId: "grant-208", issue: "LEGION-208", decision: "retry" },
    ],
    [
      "escalate",
      LegionEscalateRequest,
      {
        grantId: "grant-208",
        requestId: "0b6f3c1e-4a2d-4f8b-9c7e-1d2a3b4c5d6e",
        reason: "needs controller triage",
      },
    ],
    [
      "stall stopped",
      LegionStallStoppedRequest,
      { grantId: "grant-208", toolCallId: "toolu_01ABC", tool: "bash", stop: "exit-cap", exits: 3 },
    ],
    ["signoff", LegionSignOffRequest, { grantId: "grant-208", issue: "LEGION-208" }],
    [
      "root close",
      LegionRootCloseRequest,
      { grantId: "grant-208", issue: "LEGION-208", reason: "no change" },
    ],
    ["child", LegionChildRequest, { grantId: "grant-208", issue: "LEGION-209" }],
    [
      "review assignment",
      LegionReviewAssignRequest,
      {
        grantId: "grant-208",
        issue: "LEGION-209",
        repo: "acme/widgets",
        pullRequest: 42,
        head: "51de000000000000000000000000000000000042",
      },
    ],
    [
      "register plan",
      LegionPlanRegisterRequest,
      {
        grantId: "grant-208",
        issue: "LEGION-209",
        artifactId: "8f14e45f-ceea-467f-a0e6-1d8b2f8c9d11",
        version: 4,
      },
    ],
    ["stop task", LegionTaskStopRequest, { grantId: "grant-208", issue: "LEGION-209", task: "a" }],
    // The defect routes (the defect-calls entry): a report of a defect of the change, at
    // the head it was seen at, and the owning architect's withdrawal of one by its id.
    [
      "defect report",
      LegionDefectReportRequest,
      {
        grantId: "grant-208",
        issue: "LEGION-208",
        defect: "The merged widget drops its last row.",
        head: "3f2a9c41d0b7e6a85c1f4d2e9b0a7c6d5e4f3a2b",
      },
    ],
    [
      "defect withdrawal",
      LegionDefectWithdrawRequest,
      { grantId: "grant-208", issue: "LEGION-208", defect: "41", reason: "the fixture's own row" },
    ],
    // The claim wire's own bodies (contracts 21 and 46), read from the goldens the Go side
    // writes rather than invented here.
    ["ready", LegionReadyRequest, ready],
    ["ready for update", LegionReadyForUpdateRequest, readyForUpdate],
    ["capability report", LegionCapabilityReport, report],
    // The claim wire's activity report and the window a pod reads its release records over.
    ["activity", LegionActivityRequest, activityRequest],
    ["activity report", LegionSessionActivity, activity],
    [
      "owed",
      LegionOwedRequest,
      {
        claimToken: "legion-legion-legion-208-tester",
        sessionId: "ses_tester_208",
        secret: CLAIM_SECRET,
      },
    ],
    [
      "release records",
      LegionReleaseRecordsRequest,
      {
        claimToken: "legion-legion-legion-208-implementer",
        secret: CLAIM_SECRET,
        since: "2026-11-01T12:00:00Z",
      },
    ],
    // The controller's confirmation of the release of an issue pod that no path can read (the
    // workspace-release-confirmation entry), and the operator's, which is the CLI's body, held
    // here as the mirror of the Go shape.
    [
      "pod release confirmation",
      LegionPodReleaseConfirmationRequest,
      {
        grantId: "controller-grant-1",
        issue: "LEGION-208",
        podUid: "pod-a",
        reason: "The person answered the ask and lets the workspace go.",
        confirmedBy: "a person",
        source: "dispatch://ACME-1115/ask/7",
      },
    ],
    [
      "operator pod release confirmation",
      LegionOperatorPodReleaseConfirmationRequest,
      { issue: "LEGION-208", podUid: "pod-a", reason: "The operator lets the workspace go." },
    ],
  ];

  for (const [name, schema, request] of requests) {
    expect(schema.safeParse(request).success, `${name} accepts its route request`).toBeTrue();
    const [required] = Object.keys(request);
    const missing = { ...request };
    delete missing[required ?? ""];
    expect(
      schema.safeParse(missing).success,
      `${name} refuses a missing required field`
    ).toBeFalse();
  }
});

// The review-assignment entry: an architect assigns its tree's reviewer one pull request of the
// issue's repository at a full head. A head that is no full commit ID, no pull request, an empty
// field and a field the route does not read are each refused.
test("a review assignment refuses an empty field, a head that is no full commit ID and no pull request", () => {
  const request = {
    grantId: "grant-208",
    issue: "LEGION-209",
    repo: "acme/widgets",
    pullRequest: 42,
    head: "51de000000000000000000000000000000000042",
  };
  expect(LegionReviewAssignRequest.safeParse(request).success).toBeTrue();
  for (const field of ["grantId", "issue", "repo", "head"] as const) {
    expect(LegionReviewAssignRequest.safeParse({ ...request, [field]: "" }).success).toBeFalse();
  }
  for (const head of ["51de0000", "51DE000000000000000000000000000000000042"]) {
    expect(LegionReviewAssignRequest.safeParse({ ...request, head }).success).toBeFalse();
  }
  for (const pullRequest of [0, -1, 4.2]) {
    expect(LegionReviewAssignRequest.safeParse({ ...request, pullRequest }).success).toBeFalse();
  }
  expect(LegionReviewAssignRequest.safeParse({ ...request, reason: "why" }).success).toBeFalse();
});

// No plugin code reads a defect answer: the `legion` tool hands it to its agent whole, so every
// field is optional (`LEGION_ANSWER_READS`) and `state` is a word, not an enumeration, which the
// daemon's table therefore declares none of: a word a later daemon adds is read rather than
// refused. A field that is present is still held to its type.
test("a defect answer is read with every field optional and its state as a word", () => {
  const recorded = { defect: "41", state: "recorded", nextChange: 4 };
  for (const state of ["recorded", "same", "joined", "a_later_word"]) {
    expect(LegionDefectReportResponse.parse({ ...recorded, state })).toEqual({
      ...recorded,
      state,
    });
  }
  expect(LegionDefectReportResponse.parse({})).toEqual({});
  for (const wrong of [
    { defect: 41 },
    { defect: "" },
    { state: "" },
    { state: 7 },
    { nextChange: 0 },
    { nextChange: 1.5 },
    { nextChange: "4" },
  ]) {
    expect(
      LegionDefectReportResponse.safeParse({ ...recorded, ...wrong }).success,
      JSON.stringify(wrong)
    ).toBeFalse();
  }
  const withdrawn = { defect: "41", state: "withdrawn" };
  expect(LegionDefectWithdrawResponse.parse(withdrawn)).toEqual(withdrawn);
  expect(LegionDefectWithdrawResponse.parse({})).toEqual({});
  expect(LegionDefectWithdrawResponse.safeParse({ ...withdrawn, state: "" }).success).toBeFalse();
  expect(LegionDefectWithdrawResponse.safeParse({ ...withdrawn, defect: 41 }).success).toBeFalse();
});

// No plugin code reads the records a confirmation answers: the `legion` tool hands them to its
// agent whole, so every field is optional (`LEGION_ANSWER_READS`) and each word is a string, so a
// word a later daemon adds is read rather than refused. A field that is present is still held to
// its type.
test("the pod release records are read with every field optional and each word as a string", () => {
  const records = fixture("pod-release-confirmation.json") as {
    observations: Record<string, unknown>[];
    confirmations: Record<string, unknown>[];
  };
  expect(LegionPodReleaseRecordsResponse.parse(records)).toEqual(records);
  expect(LegionPodReleaseRecordsResponse.parse({})).toEqual({});
  expect(
    LegionPodReleaseRecordsResponse.parse({ observations: [{}], confirmations: [{}] })
  ).toEqual({
    observations: [{}],
    confirmations: [{}],
  });
  const later = {
    observations: [{ operation: "a_later_act", architectNotice: { outcome: "a later outcome" } }],
    confirmations: [{ caller: { kind: "a_later_caller" }, usedAct: "a_later_act" }],
  };
  expect(LegionPodReleaseRecordsResponse.parse(later)).toEqual(later);
  for (const wrong of [
    { observations: [{ podUid: "" }] },
    { observations: [{ observedAt: "not a time" }] },
    { observations: [{ lastReadAt: "not a time" }] },
    { observations: [{ lastEvidence: "one line" }] },
    { observations: [{ architectNotice: { outboxId: 0 } }] },
    { confirmations: [{ id: "3" }] },
    { confirmations: [{ confirmedBy: "" }] },
    { confirmations: [{ startedRow: -1 }] },
  ]) {
    expect(
      LegionPodReleaseRecordsResponse.safeParse(wrong).success,
      JSON.stringify(wrong)
    ).toBeFalse();
  }
});

/** An issue's `closeWait` with every member the daemon serves (the verifying entry). */
const CLOSE_WAIT = {
  since: "2026-11-27T06:00:00Z",
  beneath: [{ key: "LEGION-209", status: "in_progress", since: "2026-11-27T06:00:00Z" }],
  openChildren: [{ key: "LEGION-210", status: "backlog", since: "2026-11-27T06:01:00Z" }],
  checks: [
    {
      id: "c-after",
      when: "after_merge",
      answer: "no",
      reason: "no_result",
      since: "2026-11-27T06:00:00Z",
    },
  ],
  production: {
    state: "open",
    generation: 3,
    merge: "3f2a9c41d0b7e6a85c1f4d2e9b0a7c6d5e4f3a2b",
    outcome: "pending",
    nextLookAt: "2026-11-27T09:00:00Z",
    since: "2026-11-27T06:00:00Z",
  },
  defects: [
    {
      id: "41",
      kind: "defect",
      role: "merger",
      text: "The merged widget drops its last row.",
      head: "3f2a9c41d0b7e6a85c1f4d2e9b0a7c6d5e4f3a2b",
      check: "c-after",
      since: "2026-11-27T06:02:00Z",
    },
  ],
  pullRequests: [
    { repo: "acme/gadgets", number: 7, hold: "unread", since: "2026-12-05T09:00:00Z" },
    { repo: "acme/gadgets", number: 8, hold: "open", since: "2026-12-05T09:00:00Z" },
  ],
  nextChanges: 1,
  unapproved: { checks: ["c-removed"], since: "2026-11-27T06:00:00Z" },
  unread: { cause: "no_read", since: "2026-11-27T06:00:00Z" },
};

// An issue whose work merged waits in `verifying` for what its close waits on, which the state
// serves as `closeWait` (the verifying entry). No plugin code reads it (`LEGION_ANSWER_READS`),
// so every member is optional, and none of its words is an enumeration: a state, an answer, a
// cause or a kind a later daemon adds is read rather than refused. A member that is present is
// still held to its type, so a time that is no time, a count that is no whole number and a key
// that is no issue key are refused.
test("an issue in verifying carries what its close waits on, every member optional and no word enumerated", () => {
  const state = fixture("state.json") as { issues: Record<string, Record<string, unknown>> };
  const waiting = state.issues["LEGION-208"];
  if (waiting === undefined) {
    throw new Error("state fixture lacks LEGION-208");
  }
  waiting.phase = "verifying";
  const closeWait = {
    ...CLOSE_WAIT,
    productionChecks: [
      { ...CLOSE_WAIT.production, openedAt: "2026-11-25T08:00:00Z" },
      { generation: 3, merge: "second-merge", state: "open", openedAt: "2026-11-25T09:00:00Z" },
    ],
  };
  waiting.closeWait = structuredClone(closeWait);
  const parsed = LegionStateResponse.parse(state);
  expect(parsed.issues["LEGION-208"]?.phase).toBe("verifying");
  expect(parsed.issues["LEGION-208"]?.closeWait).toEqual(closeWait);

  const parses = () => LegionStateResponse.safeParse(state).success;
  waiting.closeWait = {};
  expect(parses()).toBeTrue();
  waiting.closeWait = {
    ...CLOSE_WAIT,
    checks: [{ ...CLOSE_WAIT.checks[0], when: "a_later_when", answer: "a_later_answer" }],
    production: { ...CLOSE_WAIT.production, state: "a_later_state", outcome: "a_later_outcome" },
    defects: [{ ...CLOSE_WAIT.defects[0], kind: "a_later_kind" }],
    unread: { ...CLOSE_WAIT.unread, cause: "a_later_cause" },
  };
  expect(parses()).toBeTrue();
  // The daemon writes every word of the wait whatever it holds (Go's `when`, `answer` and `status`
  // carry no `omitempty`), so an empty word, a check Dispatch answered with nothing or a child with
  // no status, is read rather than refused with the whole state.
  waiting.closeWait = {
    ...CLOSE_WAIT,
    beneath: [{ ...CLOSE_WAIT.beneath[0], status: "" }],
    openChildren: [{ ...CLOSE_WAIT.openChildren[0], status: "" }],
    checks: [{ ...CLOSE_WAIT.checks[0], id: "", when: "", answer: "", reason: "" }],
    production: { ...CLOSE_WAIT.production, state: "", merge: "", outcome: "" },
    defects: [
      { ...CLOSE_WAIT.defects[0], id: "", kind: "", role: "", text: "", head: "", check: "" },
    ],
    unapproved: { ...CLOSE_WAIT.unapproved, checks: [""] },
    unread: { ...CLOSE_WAIT.unread, cause: "" },
  };
  expect(parses()).toBeTrue();
  for (const wrong of [
    { since: "the evening" },
    { nextChanges: -1 },
    { nextChanges: 1.5 },
    { production: { ...CLOSE_WAIT.production, generation: "3" } },
    { productionChecks: [{ openedAt: "not a timestamp" }] },
    { beneath: [{ ...CLOSE_WAIT.beneath[0], key: "not an issue key" }] },
    { defects: [{ ...CLOSE_WAIT.defects[0], text: 7 }] },
    { pullRequests: [{ ...CLOSE_WAIT.pullRequests[0], number: "7" }] },
    { unapproved: { ...CLOSE_WAIT.unapproved, checks: "c-removed" } },
  ]) {
    waiting.closeWait = { ...CLOSE_WAIT, ...wrong };
    expect(parses(), JSON.stringify(wrong)).toBeFalse();
  }
  delete waiting.closeWait;
  expect(parses()).toBeTrue();
});

/** An issue's `branchRefused` with every member the daemon serves (the branch-refused entry). */
const BRANCH_REFUSED = {
  row: 121,
  write: "move",
  kind: "no-node-id",
  reason: "read the node id of acme/widgets: GitHub named none",
  at: "2026-11-27T21:30:00Z",
};

// An issue whose branch row GitHub refused for good carries `branchRefused` (the branch-refused
// entry). No plugin code reads it (`LEGION_ANSWER_READS`), so every member is optional, and none of
// its words is an enumeration: a write or a kind a later daemon adds is read rather than refused.
// A member that is present is still held to its type, so a row that is no whole number and a time
// that is no time are refused.
test("an issue whose branch row was refused for good carries the refusal, every member optional and no word enumerated", () => {
  const state = fixture("state.json") as { issues: Record<string, Record<string, unknown>> };
  const refused = state.issues["LEGION-208"];
  if (refused === undefined) {
    throw new Error("state fixture lacks LEGION-208");
  }
  refused.branchRefused = structuredClone(BRANCH_REFUSED);
  const parsed = LegionStateResponse.parse(state);
  expect(parsed.issues["LEGION-208"]?.branchRefused).toEqual(BRANCH_REFUSED);

  const parses = () => LegionStateResponse.safeParse(state).success;
  refused.branchRefused = {};
  expect(parses()).toBeTrue();
  refused.branchRefused = { ...BRANCH_REFUSED, write: "a_later_write", kind: "a_later_kind" };
  expect(parses()).toBeTrue();
  for (const wrong of [{ row: -1 }, { row: 1.5 }, { at: "the evening" }, { reason: 7 }]) {
    refused.branchRefused = { ...BRANCH_REFUSED, ...wrong };
    expect(parses(), JSON.stringify(wrong)).toBeFalse();
  }
  delete refused.branchRefused;
  expect(parses()).toBeTrue();
});

// Contract 60: the reader requires only the fields plugin code reads (`LEGION_ANSWER_READS`),
// so a body that leaves out a field no plugin code reads is read rather than refused — which is
// what the daemon serves a caller at a contract the field came after — and a body that leaves
// out a field the plugin reads is refused by that field's own path.
test("a field the plugin reads cannot be dropped, and a field it does not read can", () => {
  const unread = fixture("state.json") as { admission: Record<string, unknown> };
  delete unread.admission.waiting;
  expect(LegionStateResponse.safeParse(unread).success).toBeTrue();

  const read = fixture("state.json") as Record<string, unknown>;
  delete read.issues;
  const refused = LegionStateResponse.safeParse(read);
  expect(refused.success).toBeFalse();
  expect(refused.error?.issues[0]?.path.join(".")).toBe("issues");
});

// What a session reads of what its claim owes: a phrase when something is owed, and nothing when
// nothing is. The two agree or the body is refused, so a reader never renders a phrase for work the
// daemon did not say is owed, nor an empty phrase for work it did.
test("what a claim owes names its work exactly when it owes some", () => {
  const owed = { owes: true, work: "the testing phase of LEGION-208" };
  expect(LegionOwedResponse.safeParse(owed).error?.issues ?? []).toEqual([]);
  expect(
    LegionOwedResponse.safeParse({ owes: true, work: "the production check of LEGION-208" }).success
  ).toBeTrue();
  expect(LegionOwedResponse.safeParse({ owes: false, work: "" }).success).toBeTrue();

  expect(LegionOwedResponse.safeParse({ owes: true, work: "" }).success).toBeFalse();
  expect(
    LegionOwedResponse.safeParse({ owes: false, work: "the testing phase of LEGION-208" }).success
  ).toBeFalse();
  expect(LegionOwedResponse.safeParse({ owes: false }).success).toBeFalse();
  expect(LegionOwedResponse.safeParse({ work: "" }).success).toBeFalse();
});

// The project's pause (contract 178). state-paused.json is the populated record ten seconds into a
// pause the controller made: it names the pause that stands, who paused, each live role whose stop
// the pause still waits on and the two rows it holds, one for a claim and one that names none.
// state-last-pause.json is the state of a project that runs after a pause has ended: it names that
// pause with when and by whom it was ended. A state carries one of the two at most, and neither
// key is required: the daemon writes none before the project's first pause, and the route strips
// both for a caller in a pod whose plugin is older than 178 (`api.stateFor`, `withoutPause`). What
// is refused is a pause by nobody the daemon records, a controller's with no session, a pause with
// no reason or without one of its lists, and a last pause with no end.
// If this test fails because it is brittle, delete it.
test("the state goldens carry the pause that stands and the last pause, and both keys may be absent", () => {
  const paused = LegionStateResponse.parse(fixture("state-paused.json"));
  const asked = "2126-09-22T09:18:00Z";
  const stop = (issue: string, role: "architect" | "implementer" | "reviewer") => ({
    claim: `legion-legion-${issue.toLowerCase()}-${role}`,
    issue,
    role,
    askedAt: asked,
  });
  expect(paused.paused).toEqual({
    id: 1,
    since: asked,
    by: { kind: "controller", session: "ses_controller" },
    reason: "the model provider is refusing every turn",
    waitsOn: [
      stop("LEGION-207", "implementer"),
      stop("LEGION-208", "architect"),
      stop("LEGION-208", "implementer"),
      stop("LEGION-218", "implementer"),
      stop("LEGION-218", "reviewer"),
      stop("LEGION-219", "implementer"),
      stop("LEGION-219", "reviewer"),
      stop("LEGION-220", "implementer"),
    ],
    held: [
      {
        id: 4,
        kind: "supervise",
        issue: "LEGION-208",
        claim: "legion-legion-legion-208-architect",
        waitedSeconds: 160,
      },
      { id: 5, kind: "notice", issue: "LEGION-208", waitedSeconds: 7 },
    ],
  });
  expect(paused.lastPause).toBeUndefined();
  expect(LegionStateResponse.parse(fixture("state.json")).paused).toBeUndefined();

  const running = LegionStateResponse.parse(fixture("state-last-pause.json"));
  expect(running.paused).toBeUndefined();
  expect(running.lastPause).toEqual({
    id: 1,
    since: "2026-11-15T09:00:00Z",
    by: { kind: "operator" },
    reason: "the model provider is refusing every turn",
    endedAt: "2026-11-15T09:41:30Z",
    endedBy: { kind: "controller", session: "ses_controller" },
  });

  const { paused: standing, ...neither } = fixtureBody("state-paused.json");
  const served = LegionStateResponse.safeParse(neither);
  expect(served.error?.issues ?? []).toEqual([]);

  if (!isJsonObject(standing)) {
    throw new Error("state-paused fixture lacks its pause");
  }
  // The operator acts from no session, so the parse carries none even where a body names one.
  const byOperator = { ...standing, by: { kind: "operator", session: "ses_operator" } };
  expect(LegionStateResponse.parse({ ...neither, paused: byOperator }).paused?.by).toEqual({
    kind: "operator",
  });
  const { waitsOn: _waitsOn, ...withoutWaitsOn } = standing;
  const { held: _held, ...withoutHeld } = standing;
  const refusedPauses = [
    { ...standing, by: { kind: "controller" } },
    { ...standing, by: { kind: "controller", session: "" } },
    { ...standing, by: { kind: "architect", session: "ses_architect" } },
    { ...standing, reason: "" },
    withoutWaitsOn,
    withoutHeld,
  ];
  for (const refused of refusedPauses) {
    expect(
      LegionStateResponse.safeParse({ ...neither, paused: refused }).success,
      JSON.stringify(refused)
    ).toBeFalse();
  }

  const { lastPause: last, ...runningWithout } = fixtureBody("state-last-pause.json");
  if (!isJsonObject(last)) {
    throw new Error("state-last-pause fixture lacks its last pause");
  }
  const { endedAt: _endedAt, ...withoutEndedAt } = last;
  const { endedBy: _endedBy, ...withoutEndedBy } = last;
  for (const refused of [withoutEndedAt, withoutEndedBy]) {
    expect(
      LegionStateResponse.safeParse({ ...runningWithout, lastPause: refused }).success,
      JSON.stringify(refused)
    ).toBeFalse();
  }
});

// What the pause routes answer (contract 178). A pause answers the pause it began, which names
// no end. A resume answers the pause it ended, with who ended it, and how many held rows it let
// out. No plugin code reads either answer: the controller hands each to its agent whole, so the
// reader takes every field of it as optional (`LEGION_ANSWER_READS`), and a body that names no
// end is read rather than refused. What is refused is a field of a type the contract does not
// describe, and a controller's entry with no session: the actor view is the state's own, whose
// session the read set names at every path that reaches it. Each refusal names what its code
// names beside its sentence, and nothing else: the setting that turns the pause off, the pause
// that stands, or the last pause. The daemon client reads a refusal through the plain refusal
// shape, which keeps the code and sentence of each, including the two project-release refusals:
// a pause while a release runs names nothing beside its sentence,
// and a release while a pause holds the project names the pause that stands and each pod a pause
// still holds, with the claims of it stored suspended by `released`; a held pod that names no issue
// key, or no list of claims, is no such pod.
// If this test fails because it is brittle, delete it.
test("the pause goldens answer the pause begun and the pause ended, and each refusal names what its code names", () => {
  const pause = {
    id: 7,
    since: "2026-11-15T09:00:00Z",
    by: { kind: "operator" },
    reason: "the model provider is refusing every turn",
  };
  const ended = {
    ...pause,
    endedAt: "2026-11-15T09:41:30Z",
    endedBy: { kind: "controller", session: "ses_controller" },
  };
  expect<unknown>(LegionProjectPauseResponse.parse(fixture("project-pause.json"))).toEqual({
    pause,
  });
  expect<unknown>(LegionProjectResumeResponse.parse(fixture("project-resume.json"))).toEqual({
    pause: ended,
    released: 3,
  });
  expect(
    LegionProjectResumeResponse.safeParse({ ...fixtureBody("project-pause.json"), released: 0 })
      .success
  ).toBeTrue();
  for (const refused of [
    { pause: ended, released: -1 },
    { pause: { ...ended, endedAt: "yesterday" }, released: 3 },
    { pause: { ...ended, endedBy: { kind: "controller" } }, released: 3 },
  ]) {
    expect(
      LegionProjectResumeResponse.safeParse(refused).success,
      JSON.stringify(refused)
    ).toBeFalse();
  }

  const heldPods = [
    {
      issue: "LEGION-208",
      pause: 7,
      heldAt: "2026-11-15T09:00:04Z",
      claims: ["legion-legion-legion-208-implementer"],
    },
    { issue: "LEGION-209", pause: 7, heldAt: "2026-11-15T09:00:06Z", claims: [] },
  ];
  const refusals: ReadonlyArray<readonly [string, string, Record<string, unknown>]> = [
    ["project-pause-unavailable.json", "PAUSE_UNAVAILABLE", { setting: "runtime: tmux" }],
    ["project-pause-no-workflow.json", "PAUSE_UNAVAILABLE", {}],
    ["project-pause-refused.json", "PROJECT_ALREADY_PAUSED", { pause }],
    ["project-paused.json", "PROJECT_PAUSED", { pause }],
    ["project-resume-refused.json", "PROJECT_NOT_PAUSED", { lastPause: ended }],
    ["project-pause-releasing.json", "PROJECT_RELEASING", {}],
    ["project-release-paused.json", "PROJECT_PAUSED", { pause, heldPods }],
  ];
  for (const [name, code, named] of refusals) {
    const { code: refusedWith, error, ...rest } = LegionPauseFailureResponse.parse(fixture(name));
    expect(refusedWith, name).toBe(code);
    expect<unknown>(rest, name).toEqual(named);
    expect(Object.keys(rest), name).toEqual(Object.keys(named));
    expect(LegionErrorResponse.parse(fixture(name)), name).toEqual({ code, error });
  }
  expect(LegionErrorResponse.parse(fixture("project-pause-reason-required.json")).code).toBe(
    "PAUSE_REASON_REQUIRED"
  );
  const released = fixtureBody("project-release-paused.json");
  for (const held of [
    { ...heldPods[0], issue: "legion-legion-legion-208" },
    { issue: "LEGION-208", pause: 7, heldAt: "2026-11-15T09:00:04Z" },
  ]) {
    expect(
      LegionPauseFailureResponse.safeParse({ ...released, heldPods: [held] }).success,
      JSON.stringify(held)
    ).toBeFalse();
  }
});

// A set of the P0 bound names a bound, a whole number from 1 to 2147483647, the most the daemon's
// store holds, as the daemon takes it (`INVALID_P0_BOUND` otherwise): the controller's request and
// the operator's take the same bounds, and the answer carries no other.
test("a set of the P0 bound takes a bound from 1 to 2147483647 and refuses one past either end", () => {
  const grantId = "controller-grant-1";
  const reason = "the P0 issues outran the gateway";
  for (const [bound, taken] of [
    [1, true],
    [2147483647, true],
    [0, false],
    [2147483648, false],
  ] as const) {
    expect(
      LegionProjectP0BoundRequest.safeParse({ grantId, bound, reason }).success,
      `${bound}`
    ).toBe(taken);
    expect(
      LegionOperatorProjectP0BoundRequest.safeParse({ bound, reason }).success,
      `${bound}`
    ).toBe(taken);
    expect(LegionP0BoundResponse.safeParse({ bound, configured: bound }).success, `${bound}`).toBe(
      taken
    );
  }
});

test("the state reader accepts the project release", () => {
  const base = fixtureBody("state.json");
  expect(LegionStateResponse.parse(base).projectRelease).toBeUndefined();
  const projectRelease = fixture("project-release.json");
  expect(LegionStateResponse.parse({ ...base, projectRelease }).projectRelease).toEqual(
    LegionProjectReleaseResponse.parse(projectRelease)
  );
});

// The release asks, and stops the claims of, every role its pods run, a role the deployment
// defines among them, and its entry follows the deployment roles' contract entry, so the daemon
// declares neither role field an enumeration and this module reads both by the role grammar
// (`legionStepRole`): a checker asked and a checker's claim stopped are read, and so is the
// controller's claim stopped. The controller asked, and a name outside the grammar on either
// field, are refused.
test("a project release's asked role and stopped claim take any role of the step grammar", () => {
  const release = (asked: string, stopped: string) => ({
    result: {
      sandboxes: [
        {
          name: "legion-legion-legion-213",
          kind: "issue",
          issue: "LEGION-213",
          outcome: "waiting",
          asked: [{ token: `legion-legion-legion-213-${asked}`, role: asked }], // fixture-secret: claim token, not a credential; no client holds it
        },
      ],
      claims: [{ role: stopped, ended: "project_release", bootStarts: true }],
    },
  });
  for (const [asked, stopped] of [
    ["checker", "checker"],
    ["implementer", "controller"],
  ] as const) {
    expect(
      LegionProjectReleaseResponse.safeParse(release(asked, stopped)).success,
      `${asked} asked, ${stopped} stopped`
    ).toBeTrue();
  }
  for (const [asked, stopped] of [
    ["controller", "checker"],
    ["Checker", "checker"],
    ["checker", "Checker"],
  ] as const) {
    expect(
      LegionProjectReleaseResponse.safeParse(release(asked, stopped)).success,
      `${asked} asked, ${stopped} stopped`
    ).toBeFalse();
  }
});

// Each asked entry on a project release's pod line carries its claim token (`token`), so two
// agents of one role on one issue are distinct. Every field is optional to the reader, while an
// empty token is refused.
test("a project release's asked entry takes an optional non-empty claim token", () => {
  const release = (asked: unknown[]) => ({
    result: {
      sandboxes: [
        {
          name: "legion-legion-legion-214",
          kind: "issue",
          issue: "LEGION-214",
          outcome: "waiting",
          asked,
        },
      ],
      claims: [],
    },
  });
  expect(
    LegionProjectReleaseResponse.safeParse(
      release([
        { token: "legion-legion-legion-214-implementer-1", role: "implementer" }, // fixture-secret: claim token, not a credential; no client holds it
        { token: "legion-legion-legion-214-implementer-2", role: "implementer", bound: true }, // fixture-secret: claim token, not a credential; no client holds it
        { role: "implementer" },
      ])
    ).success
  ).toBeTrue();
  expect(
    LegionProjectReleaseResponse.safeParse(release([{ token: "", role: "implementer" }])).success
  ).toBeFalse();
});

// A replay or a discard names one record by its id, or a consumer through a stream sequence, and
// never both or neither, as the daemon takes it (`GIVE_UP_REQUEST_INVALID`); a discard says why.
test("a replay or a discard names one form of selection, and a discard names its reason", () => {
  const grantId = "controller-grant-1";
  const reason = "the listener published a non-JSON body";
  const refused = [
    { grantId },
    { grantId, giveUp: 41, consumer: "legion-go-LEGION-dispatch", throughSeq: 6044896 },
    { grantId, consumer: "legion-go-LEGION-dispatch" },
    { grantId, throughSeq: 6044896 },
    { grantId, consumer: "legion-go-LEGION-dispatch", throughSeq: 0 },
    { grantId, giveUp: 0 },
  ];
  for (const selection of refused) {
    expect(
      LegionIntakeReplayRequest.safeParse(selection).success,
      JSON.stringify(selection)
    ).toBeFalse();
    expect(
      LegionIntakeDiscardRequest.safeParse({ ...selection, reason }).success,
      JSON.stringify(selection)
    ).toBeFalse();
  }
  expect(LegionIntakeDiscardRequest.safeParse({ grantId, giveUp: 41 }).success).toBeFalse();
  expect(
    LegionIntakeDiscardRequest.safeParse({ grantId, giveUp: 41, reason: "" }).success
  ).toBeFalse();
  expect(LegionIntakeReplayRequest.safeParse({ grantId, giveUp: 41, reason }).success).toBeFalse();
});

// The locator is the runtime's nested shape. No plugin code reads a locator's members, so the
// flat shape a daemon might write instead is read and its flat keys are dropped, and a body
// whose backend member is not the one its runtime names keeps nothing of that member. The
// discriminator is the one key the union requires, and a runtime the schema does not describe
// is still refused.
test("a locator keeps the runtime's nested shape and drops what is not in it", () => {
  const flat = fixture("operator-claim.json") as { locator: Record<string, unknown> };
  flat.locator = {
    runtime: "tmux",
    claim: "legion-legion-legion-209-implementer",
    incarnation: "40217:9551230",
    window: "@7",
    pane: "%23",
  };
  expect(LegionOperatorClaimResponse.parse(flat).locator).toEqual({
    runtime: "tmux",
    claim: "legion-legion-legion-209-implementer",
    incarnation: "40217:9551230",
  });

  const sandbox = fixture("operator-claim.json") as { locator: Record<string, unknown> };
  sandbox.locator = { ...sandbox.locator, runtime: "sandbox" };
  expect(LegionOperatorClaimResponse.parse(sandbox).locator).not.toHaveProperty("tmux");

  const unnamed = fixture("operator-claim.json") as { locator: Record<string, unknown> };
  unnamed.locator = { ...unnamed.locator, runtime: "docker" };
  expect(LegionOperatorClaimResponse.safeParse(unnamed).success).toBeFalse();
});

// The response schemas can name a plan role for an issue's claim. The controller's claim holds no
// issue, so no request for claim recovery may name it.
test("a claim, a registration and an operator's claim take a role of the issue's plan", () => {
  const registration = { ...fixtureBody("register.json"), role: "checker" };
  expect(LegionRegisterResponse.safeParse(registration).error?.issues ?? []).toEqual([]);

  const operatorClaim = { ...fixtureBody("operator-claim.json"), role: "checker" };
  expect(LegionOperatorClaimResponse.safeParse(operatorClaim).error?.issues ?? []).toEqual([]);

  const stranded = LegionStateResponse.shape.strandedClaims.unwrap().element;
  expect(
    stranded.safeParse({ issue: "LEGION-241", role: "checker", state: "failed" }).success
  ).toBeTrue();
  const waking = LegionStateResponse.shape.wakesWaiting.unwrap().element;
  expect(
    waking.safeParse({
      claim: "legion-legion-legion-241-checker",
      issue: "LEGION-241",
      role: "checker",
      kind: "launch",
      dueAt: "2026-11-17T12:00:00Z",
    }).success
  ).toBeTrue();
  const stop = LegionStateResponse.shape.paused.unwrap().shape.waitsOn.element;
  expect(
    stop.safeParse({
      claim: "legion-legion-legion-241-checker",
      issue: "LEGION-241",
      role: "checker",
    }).success
  ).toBeTrue();
  // `claim` is required: a stop served without it is refused, so the summary never reads an absent
  // token (api/pause.go's PauseStopView.Claim has no omitempty).
  expect(stop.safeParse({ issue: "LEGION-241", role: "checker" }).success).toBeFalse();

  expect(
    LegionClaimRequest.safeParse({ grantId: "grant-208", issue: "LEGION-209", role: "controller" })
      .success
  ).toBeFalse();
  expect(
    LegionRegisterResponse.safeParse({ ...registration, role: "Checker" }).success
  ).toBeFalse();
});

function stateMessage() {
  const state = fixture("state.json") as {
    admission: unknown;
    settings: unknown;
    daemon: { schemaVersion: number; stateId: string };
  };
  return {
    project: "INFRA",
    run: "0b9f6a52-4c1e-4f0e-9a51-7d3c2b1a0e9f",
    stateId: state.daemon.stateId,
    firstSeq: 41,
    seq: 43,
    at: "2026-11-18T16:00:00.123456Z",
    events: [
      {
        seq: 41,
        kind: "change",
        issue: "INFRA-12",
        changes: [
          { field: "phase", old: "awaiting_person", new: "planning" },
          { field: "tree", old: null, new: "INFRA-12" },
          { field: "slot", old: null, new: 0 },
          {
            field: "waitingOn",
            old: { kind: "ask", ask: "ask-7", since: "2026-11-18T15:00:00Z" },
            new: null,
          },
          { field: "claim", role: "implementer", old: null, new: "launching" },
          { field: "generation", old: null, new: 1 },
          { field: "designGate", step: "spec", old: null, new: "closed" },
        ],
      },
      { seq: 42, kind: "admission", admission: state.admission },
      {
        seq: 43,
        kind: "boot",
        settings: state.settings,
        schemaVersion: state.daemon.schemaVersion,
      },
    ],
  };
}

function changeMessage(change: Record<string, unknown>) {
  return {
    ...stateMessage(),
    seq: 41,
    events: [{ seq: 41, kind: "change", issue: "INFRA-12", changes: [change] }],
  };
}

test("a state message carries a change, an admission block and a boot", () => {
  const message = stateMessage();
  expect(legionStateMessage.safeParse(message).error?.issues ?? []).toEqual([]);
  expect<unknown>(legionStateMessage.parse(message)).toEqual(message);
  for (const event of message.events) {
    const alone = { ...message, firstSeq: event.seq, seq: event.seq, events: [event] };
    expect(legionStateMessage.safeParse(alone).error?.issues ?? [], event.kind).toEqual([]);
    expect<unknown>(legionStateMessage.parse(alone)).toEqual(alone);
  }
});

test("state responses and boot events accept an optional boolean blocker_merge_ends_wait", () => {
  for (const [name, schema] of [
    ["state.json", LegionStateResponse],
    ["observed-state.json", LegionObservedStateResponse],
  ] as const) {
    const state = fixture(name) as { settings: Record<string, unknown> };
    expect(schema.parse(state).settings?.blocker_merge_ends_wait, name).toBeUndefined();
    for (const enabled of [true, false]) {
      state.settings.blocker_merge_ends_wait = enabled;
      expect(schema.parse(state).settings?.blocker_merge_ends_wait, name).toBe(enabled);
    }
    state.settings.blocker_merge_ends_wait = "true";
    expect(schema.safeParse(state).success, name).toBeFalse();
  }

  const boot = {
    seq: 1,
    kind: "boot",
    schemaVersion: 1,
    settings: { blocker_merge_ends_wait: true },
  };
  const message = { ...stateMessage(), firstSeq: 1, seq: 1, events: [boot] };
  expect<unknown>(legionStateMessage.parse(message)).toEqual(message);
  expect(
    legionStateMessage.safeParse({
      ...message,
      events: [{ ...boot, settings: { blocker_merge_ends_wait: "true" } }],
    }).success
  ).toBeFalse();
});

// A claim's change names its role, since an issue has one claim per role, and no other change
// names one; a field the state route does not serve at an issue, and a value that is not one of
// its field's, are refused.
test("a state change names a role exactly for a claim, and a value of its own field", () => {
  expect(
    legionStateMessage.safeParse(changeMessage({ field: "claim", old: "working", new: "idle" }))
      .success
  ).toBeFalse();
  expect(
    legionStateMessage.safeParse(
      changeMessage({ field: "phase", role: "implementer", old: "planning", new: "implementing" })
    ).success
  ).toBeFalse();
  expect(
    legionStateMessage.safeParse(
      changeMessage({ field: "status", old: "todo", new: "in_progress" })
    ).success
  ).toBeFalse();
  expect(
    legionStateMessage.safeParse(changeMessage({ field: "slot", old: null, new: "implementing" }))
      .success
  ).toBeFalse();
  expect(
    legionStateMessage.safeParse(changeMessage({ field: "phase", old: null, new: "planning" }))
      .success
  ).toBeTrue();
});

test("a state change carries the issue generation as a positive integer", () => {
  const message = changeMessage({ field: "generation", old: 1, new: 2 });
  expect<unknown>(legionStateMessage.parse(message)).toEqual(message);
  for (const value of [0, -1, 1.5, "2", "open"]) {
    expect(
      legionStateMessage.safeParse(changeMessage({ field: "generation", old: 1, new: value }))
        .success
    ).toBeFalse();
  }
});

// A move between two steps of roles the issue's plan defines moves no phase, so the step role is the
// field its change names, from one role to the other, and the move out of the step names it going to
// null. A claim of such a role names it as the claim's role. A step role is a name of the step
// grammar, `^[a-z][a-z0-9-]{0,31}$`, which a phase's name fits too: a name outside it (`Checker`)
// is refused, and so is a claim of the controller, which is no role of an issue's claim.
test("a state change carries the step role and a claim of a role the issue's plan defines", () => {
  expect(
    legionStateMessage.safeParse(
      changeMessage({ field: "stepRole", old: "checker", new: "linter" })
    ).success
  ).toBeTrue();
  expect(
    legionStateMessage.safeParse(changeMessage({ field: "stepRole", old: "linter", new: null }))
      .success
  ).toBeTrue();
  expect(
    legionStateMessage.safeParse(
      changeMessage({ field: "claim", role: "checker", old: null, new: "working" })
    ).success
  ).toBeTrue();
  expect(
    legionStateMessage.safeParse(changeMessage({ field: "stepRole", old: null, new: "Checker" }))
      .success
  ).toBeFalse();
  expect(
    legionStateMessage.safeParse(
      changeMessage({ field: "claim", role: "controller", old: null, new: "working" })
    ).success
  ).toBeFalse();
});

// A design gate's answer at one step moves as a change of `designGate`, which names the step, one
// of the design gate's own, and goes between `open`, `closed` and `null`: the step's first
// registration and the clear of its row. No other change names a step, and a value other than the
// two answers is refused.
test("a state change carries one step's design-gate answer and names that step", () => {
  for (const change of [
    { field: "designGate", step: "spec", old: null, new: "closed" },
    { field: "designGate", step: "criteria", old: "closed", new: "open" },
    { field: "designGate", step: "spec", old: "open", new: null },
  ]) {
    const message = changeMessage(change);
    expect(legionStateMessage.safeParse(message).error?.issues ?? [], change.step).toEqual([]);
    expect<unknown>(legionStateMessage.parse(message)).toEqual(message);
  }
  for (const change of [
    { field: "designGate", old: "closed", new: "open" },
    { field: "designGate", step: "decisions", old: "closed", new: "open" },
    { field: "designGate", step: "spec", old: "closed", new: "approved" },
    { field: "designGate", step: "spec", role: "architect", old: "closed", new: "open" },
    { field: "phase", step: "spec", old: "planning", new: "implementing" },
  ]) {
    expect(
      legionStateMessage.safeParse(changeMessage(change)).success,
      JSON.stringify(change)
    ).toBeFalse();
  }
});

// A reader applies a message whose `firstSeq` follows the sequence it holds and reads a later one
// as a gap, so the events of one message run from `firstSeq` to `seq` with none missing. The
// project is the Dispatch project key, never the deployment's token.
test("a state message's events run from firstSeq to seq, under a project key", () => {
  const message = stateMessage();
  expect(legionStateMessage.safeParse({ ...message, firstSeq: 44 }).success).toBeFalse();
  expect(
    legionStateMessage.safeParse({ ...message, events: [message.events[0], message.events[2]] })
      .success
  ).toBeFalse();
  expect(legionStateMessage.safeParse({ ...message, project: "infra" }).success).toBeFalse();
});

// A transaction split over messages says so on every message but its last: `more` is `true` or
// absent, and a reader holds the transaction's events until the message without it arrives. A
// `more` of `false` is no shape the daemon writes, and is refused.
test("a state message says the transaction goes on only with more: true", () => {
  const message = stateMessage();
  const goesOn = { ...message, more: true };
  expect(legionStateMessage.safeParse(goesOn).error?.issues ?? []).toEqual([]);
  expect<unknown>(legionStateMessage.parse(goesOn)).toEqual(goesOn);
  expect(legionStateMessage.safeParse({ ...message, more: false }).success).toBeFalse();
});

test("an action racing project release decodes both suspension sources", () => {
  const settled = { state: "suspended", suspendedBy: "project_release" } as const;
  const held = {
    state: "working",
    suspensionHeld: true,
    suspensionHeldBy: "project_release",
  } as const;
  expect(LegionAgentActionResponse.parse(settled)).toEqual(settled);
  expect(LegionAgentActionResponse.parse(held)).toEqual(held);
  expect(LegionAgentActionResponse.parse({ state: "suspended" })).toEqual({ state: "suspended" });
  expect(LegionAgentActionResponse.parse({ state: "working", suspensionHeld: true })).toEqual({
    state: "working",
    suspensionHeld: true,
  });
});
