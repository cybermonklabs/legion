/**
 * The event classes of the tab-work measure: one for each type of `DISPATCH_EVENT_TYPES`, and how
 * the measure makes one event of it inside a window.
 *
 * A class comes from the product write that makes it, through its `e2e/api.ts` helper, where one
 * harness write makes exactly that one event; and otherwise from the test hook that publishes an
 * event of a given type (`publishTestEvent`), with a payload built from the shape's subjects and
 * read by the type's contract (`EVENT_PAYLOAD_CONTRACTS`). Each hook entry names the reason no
 * single-event harness write serves it. Which source a class takes was read from the writers of
 * each type (the plan's "Writers of each event type"); a run whose window holds a second event
 * names it UNKNOWN, and such a class moves to the hook.
 *
 * A hook payload starts from the type's payload in `packages/contracts/fixtures/event-payloads.json`,
 * which its contract reads, with the ids that name a row put to the shape's own: issue A, issue B,
 * project P, A's spec, a real comment and ask of A, a listed session. The contract then parses it,
 * so a payload the server would refuse fails here, in the process that builds it.
 *
 * The Inbox's `ask.opened` line is made with the hook, not by writing an ask (D1): its payload's ask
 * is on issue B, waits on `bob`, and has an id no ask row holds, so the Inbox answer holds no row of
 * it before the window or after it. The class `ask.opened` of every page takes the same event.
 */

import { randomUUID } from "node:crypto";
import { readFileSync } from "node:fs";

import {
  EVENT_PAYLOAD_CONTRACTS,
  type EventPayloadContract,
  type EventType,
  type PayloadOf,
} from "@legion/contracts";

import type * as Api from "../api";

/** The `e2e/api.ts` helpers a class's product write calls, handed in by the measure, so this
 *  module loads no server address of its own. */
export type TabWorkApi = Pick<
  typeof Api,
  "createComment" | "createIssue" | "editArtifact" | "patchIssue" | "publishTestEvent"
>;

/** The name of an `e2e/api.ts` helper a class's product write calls. */
export type WriteHelper = Exclude<keyof TabWorkApi, "publishTestEvent">;

/** What a class's write or payload is built from: the shape's subjects (the subjects file that
 *  `dispatch-seed --subjects` writes) and two rows of A that the measure reads before the
 *  windows. */
export interface ClassContext {
  /** Issue A, which the issue page and the spec show. */
  readonly subjectIssue: string;
  /** Issue B, a second issue of P, which only the board shows. */
  readonly secondIssue: string;
  /** Project P, whose board is shown. */
  readonly projectKey: string;
  /** A's spec, by its id and its slug. */
  readonly specArtifactId: string;
  readonly specSlug: string;
  /** The id of A's spec's first question block. */
  readonly specBlockId: string;
  /** One open ask of A, which the Inbox's reading pane shows. */
  readonly subjectAskId: string;
  /** One real comment of A, read from A's comments. */
  readonly subjectCommentId: string;
  /** A session the roster lists, whose agent view the agents page shows. */
  readonly rosterSession: string;
  /** The person whose tabs are measured, and the one A's asks wait on. */
  readonly readerLogin: string;
  readonly otherLogin: string;
  /** A's pull request, which the issue header links to. */
  readonly pullRequestUrl: string;
  /** The window's own number, which a write's text carries so no two windows write one text. */
  readonly round: number;
}

/** A class made by its product write. */
export interface WriteSource<T extends EventType> {
  readonly source: "write";
  readonly event: T;
  /** The `e2e/api.ts` helper the write calls. */
  readonly helper: WriteHelper;
  /** The write, as `bob` unless it says otherwise. */
  readonly write: (api: TabWorkApi, context: ClassContext) => Promise<unknown>;
  /** Why this write makes exactly this one event, from its writer. */
  readonly oneEvent: string;
}

/** Whom a hook event names as its owner: issue A, issue B, project P, or nobody, for the types the
 *  server writes with no owner (D7). */
export type HookOwner = "subject" | "second" | "project" | "none";

/** A class made by the test hook. */
export interface HookSource<T extends EventType> {
  readonly source: "hook";
  readonly event: T;
  readonly owner: HookOwner;
  /** The payload, read by `T`'s contract. */
  readonly payload: (context: ClassContext) => PayloadOf<T>;
  /** Why no single-event harness write makes this class. */
  readonly reason: string;
}

export type ClassSource<T extends EventType> = WriteSource<T> | HookSource<T>;

/** The `owner` argument of `publishTestEvent` for `owner` in `context`. */
export function hookOwner(
  owner: HookOwner,
  context: ClassContext
): { issue: string } | { project: string } | null {
  switch (owner) {
    case "subject":
      return { issue: context.subjectIssue };
    case "second":
      return { issue: context.secondIssue };
    case "project":
      return { project: context.projectKey };
    case "none":
      return null;
  }
}

function plainObject(value: unknown): Readonly<Record<string, unknown>> | undefined {
  return typeof value === "object" && value !== null && !Array.isArray(value)
    ? Object.fromEntries(Object.entries(value))
    : undefined;
}

/** Each type's payload in the contracts' fixture of event payloads, which its contract reads. */
const TEMPLATES: ReadonlyMap<string, Readonly<Record<string, unknown>>> = (() => {
  const file = new URL("../../../contracts/fixtures/event-payloads.json", import.meta.url);
  const entries: unknown = JSON.parse(readFileSync(file, "utf8"));
  const templates = new Map<string, Readonly<Record<string, unknown>>>();
  for (const entry of Array.isArray(entries) ? entries : []) {
    const read = plainObject(entry);
    const payload = plainObject(read?.payload);
    if (typeof read?.type === "string" && payload !== undefined) templates.set(read.type, payload);
  }
  return templates;
})();

/** The ids of a row of A or of P that a payload's own fields name, put where the template has the
 *  field, so a payload never gains a field its contract does not read. */
function rowIds(context: ClassContext): Readonly<Record<string, unknown>> {
  return {
    artifact_id: context.specArtifactId,
    ask_id: context.subjectAskId,
    block_id: context.specBlockId,
    child_key: context.secondIssue,
    comment_id: context.subjectCommentId,
    issue: context.subjectIssue,
    issue_key: context.subjectIssue,
    key: context.subjectIssue,
    login: context.readerLogin,
    project: context.projectKey,
    project_key: context.projectKey,
    session: context.rosterSession,
    session_id: context.rosterSession,
    target: `session:${context.rosterSession}`,
  };
}

/** `type`'s template with `overrides` over the fields it holds, an override of `undefined`
 *  taking its field out, parsed by `type`'s contract. A contract that is an OpenAPI component (a
 *  project row) is built by `projectRow` instead. */
export function templatedPayload<T extends EventType>(
  type: T,
  overrides: Readonly<Record<string, unknown>>
): PayloadOf<T> {
  const template = TEMPLATES.get(type);
  if (template === undefined) {
    throw new Error(`packages/contracts/fixtures/event-payloads.json holds no payload of ${type}`);
  }
  const merged: Record<string, unknown> = { ...template };
  for (const [field, value] of Object.entries(overrides)) {
    if (!Object.hasOwn(template, field)) continue;
    if (value === undefined) delete merged[field];
    else merged[field] = value;
  }
  const contract: EventPayloadContract<T> = EVENT_PAYLOAD_CONTRACTS[type];
  if (!("zod" in contract)) {
    throw new Error(`${type}'s contract is the OpenAPI component ${contract.openapi}`);
  }
  return contract.zod.parse(merged);
}

/** A payload of `type` that names A's own rows. */
function ofA<T extends EventType>(type: T): (context: ClassContext) => PayloadOf<T> {
  return (context) => templatedPayload(type, rowIds(context));
}

/** A payload of `type` naming A's spec as its `artifact`, whose own ids are put to the spec's. */
function ofSpec<T extends EventType>(type: T): (context: ClassContext) => PayloadOf<T> {
  return (context) => {
    const artifact = plainObject(TEMPLATES.get(type)?.artifact) ?? {};
    return templatedPayload(type, {
      ...rowIds(context),
      artifact: {
        ...artifact,
        id: context.specArtifactId,
        issue_key: context.subjectIssue,
        project: context.projectKey,
        ref_key: `${context.subjectIssue}/${context.specSlug}`,
        slug: context.specSlug,
      },
    });
  };
}

/** A payload of `type` that names A's pull request. */
function ofPullRequest<T extends EventType>(type: T): (context: ClassContext) => PayloadOf<T> {
  return (context) => {
    const [, repo, number] =
      /^https:\/\/github\.com\/([^/]+\/[^/]+)\/pull\/(\d+)$/u.exec(context.pullRequestUrl) ?? [];
    if (repo === undefined || number === undefined) {
      throw new Error(`${context.pullRequestUrl} is no pull request's address`);
    }
    return templatedPayload(type, {
      number: Number(number),
      repo,
      to: context.subjectIssue,
      url: context.pullRequestUrl,
    });
  };
}

/** A project row of P, the payload of `project.created` and `project.updated`, whose contract is
 *  the OpenAPI component `Project`. */
function projectRow(context: ClassContext): PayloadOf<"project.created"> {
  return {
    created_at: "2026-11-10T00:00:00Z",
    gated_steps: [],
    key: context.projectKey,
    name: "Shape project",
    open_asks: 0,
    proven_sessions: false,
  };
}

/**
 * The payload of the Inbox's `ask.opened` line (D1): an ask on issue B, opened by a listed
 * session, waiting on `bob`, whose id no ask row holds, so the Inbox answer holds no row of it
 * before the window or after it, and it is no ask of the reader's.
 */
export function inboxAskOpened(context: ClassContext, askId: string): PayloadOf<"ask.opened"> {
  const author = plainObject(TEMPLATES.get("ask.opened")?.author) ?? {};
  return templatedPayload("ask.opened", {
    anchor: null,
    anchor_artifact: undefined,
    artifact_id: null,
    asked_of: context.otherLogin,
    asked_of_at: "2026-11-16T20:02:54.807525Z",
    asked_of_by: context.readerLogin,
    author: { ...author, id: context.rosterSession, kind: "session" },
    block_id: null,
    id: askId,
    issue_key: context.secondIssue,
    state: "open",
  });
}

const internal = (writer: string) =>
  `its writer (${writer}) runs inside the server, and no route of e2e/api.ts makes it alone`;
const manyEvents = (writer: string, others: string) =>
  `its write (${writer}) makes ${others} beside it, so its window would hold a second event`;
const needsRow = (writer: string, row: string) =>
  `its write (${writer}) needs ${row}, which the shape does not hold and whose own write is a second event of the issue`;

function write<T extends EventType>(
  event: T,
  helper: WriteHelper,
  run: WriteSource<T>["write"],
  oneEvent: string
): WriteSource<T> {
  return { event, helper, oneEvent, source: "write", write: run };
}

function hook<T extends EventType>(
  event: T,
  owner: HookOwner,
  payload: HookSource<T>["payload"],
  reason: string
): HookSource<T> {
  return { event, owner, payload, reason, source: "hook" };
}

const AS_BOB = (context: ClassContext) => ({ login: context.otherLogin });

/** The source of every event class, one for each type of `DISPATCH_EVENT_TYPES`: a type with no
 *  entry fails the type check, and `e2e/__tests__/tab-work-classes.test.ts` holds the key set to
 *  the list. */
export const TAB_WORK_CLASSES: { readonly [T in EventType]: ClassSource<T> } = {
  "architecture.sync_failed": hook(
    "architecture.sync_failed",
    "project",
    ofA("architecture.sync_failed"),
    `${internal("architecture/importer.go:923")}: a sync's outcome is the fake GitHub's answer`
  ),
  "architecture.synced": hook(
    "architecture.synced",
    "project",
    ofA("architecture.synced"),
    `${internal("architecture/importer.go:762")}: a sync's outcome is the fake GitHub's answer`
  ),
  "artifact.approved": hook(
    "artifact.approved",
    "subject",
    ofA("artifact.approved"),
    manyEvents("docs/approval_review.go:111", "the approval ask's ask.resolved")
  ),
  "artifact.changes_requested": hook(
    "artifact.changes_requested",
    "subject",
    ofA("artifact.changes_requested"),
    manyEvents("docs/approval_review.go:113", "the approval ask's ask.resolved")
  ),
  "artifact.created": hook(
    "artifact.created",
    "subject",
    ofSpec("artifact.created"),
    manyEvents(
      "api/artifacts.go:1052",
      "the new document's first artifact.version (api/artifacts.go:1049)"
    )
  ),
  "artifact.human_edited": hook(
    "artifact.human_edited",
    "subject",
    ofA("artifact.human_edited"),
    `${internal("docs/edit_notices.go:373")}: the notice follows a person's edit, which is itself an artifact.version`
  ),
  "artifact.removed": hook(
    "artifact.removed",
    "subject",
    ofSpec("artifact.removed"),
    needsRow("api/artifact_removal.go:179", "a document of A that no page shows to remove")
  ),
  "artifact.renamed": hook(
    "artifact.renamed",
    "subject",
    ofSpec("artifact.renamed"),
    "its write (api/artifact_rename.go:115) renames A's spec, and every later window of the run reads the spec by its slug"
  ),
  "artifact.version": write(
    "artifact.version",
    "editArtifact",
    (api, context) =>
      api.editArtifact(
        context.specArtifactId,
        {
          ops: [
            {
              after: "end",
              markdown: `Tab work note ${context.round}: one more paragraph of prose.\n`,
              op: "insert",
            },
          ],
        },
        AS_BOB(context)
      ),
    "an insert of prose into A's spec writes one version (api/artifacts.go:1699) and opens no question block; question-map-load.e2e.ts's a_spec_version window holds that one event"
  ),
  "ask.anchor_refreshed": hook(
    "ask.anchor_refreshed",
    "subject",
    ofA("ask.anchor_refreshed"),
    `${internal("docs/anchor_refresh.go:293")}: it follows a version that moves an anchored ask's quote`
  ),
  "ask.answered": hook(
    "ask.answered",
    "subject",
    ofA("ask.answered"),
    "its write (api/ask_transitions.go:86) answers one of A's asks, which every later window's Inbox and issue page would read answered; a block ask's answer adds its settlement's artifact.version"
  ),
  "ask.asked_of": hook(
    "ask.asked_of",
    "subject",
    ofA("ask.asked_of"),
    "its write (api/ask_asked_of.go:160) hands one of A's asks on, which moves the Inbox's rows for every later window"
  ),
  "ask.edited": hook(
    "ask.edited",
    "subject",
    ofA("ask.edited"),
    needsRow(
      "api/asks.go:718",
      "an ask of A the measure may edit without changing the Inbox's subject ask"
    )
  ),
  "ask.follower_added": hook(
    "ask.follower_added",
    "subject",
    ofA("ask.follower_added"),
    needsRow("api/ask_followers.go:174", "a session that does not yet follow the ask")
  ),
  "ask.follower_removed": hook(
    "ask.follower_removed",
    "subject",
    ofA("ask.follower_removed"),
    needsRow("api/ask_followers.go:186", "a session that follows the ask")
  ),
  "ask.handed_back": hook(
    "ask.handed_back",
    "subject",
    ofA("ask.handed_back"),
    needsRow("api/reviews.go:1225", "an approval ask handed to a reviewer")
  ),
  "ask.opened": hook(
    "ask.opened",
    "second",
    // A new id for each window that publishes it, so no ask row holds one.
    (context) => inboxAskOpened(context, randomUUID()),
    "D1: the Inbox's ask.opened line needs an ask that the Inbox answer holds no row of, which no write can make (the Inbox lists every open ask on an open issue)"
  ),
  "ask.resolved": hook(
    "ask.resolved",
    "subject",
    ofA("ask.resolved"),
    "its write (api/ask_transitions.go:460) closes one of A's asks, which every later window's Inbox reads closed"
  ),
  "block.invalid": hook(
    "block.invalid",
    "subject",
    ofA("block.invalid"),
    `${internal("docs/ask_blocks.go:686")}: it follows the version that breaks the block`
  ),
  "block.repaired": hook(
    "block.repaired",
    "subject",
    ofA("block.repaired"),
    `${internal("docs/ask_blocks.go:893")}: it follows the version that mends the block`
  ),
  "child.added": hook(
    "child.added",
    "subject",
    ofA("child.added"),
    manyEvents(
      "api/issue_patch.go:1042",
      "the patch's own issue.updated first (api/issue_patch.go:1008-1049)"
    )
  ),
  "child.removed": hook(
    "child.removed",
    "subject",
    ofA("child.removed"),
    manyEvents(
      "api/issue_patch.go:1033",
      "the patch's own issue.updated first (api/issue_patch.go:1008-1049)"
    )
  ),
  "child.status": hook(
    "child.status",
    "subject",
    ofA("child.status"),
    manyEvents(
      "api/issue_patch.go:1021",
      "the patch's own issue.updated first (api/issue_patch.go:1008-1049)"
    )
  ),
  "comment.anchor_refreshed": hook(
    "comment.anchor_refreshed",
    "subject",
    ofA("comment.anchor_refreshed"),
    `${internal("api/comment_projection.go:275")}: it follows a version that moves an anchored comment's quote`
  ),
  "comment.answered": hook(
    "comment.answered",
    "subject",
    ofA("comment.answered"),
    manyEvents("api/comment_delivery.go:1810", "the reply's comment.created")
  ),
  "comment.created": write(
    "comment.created",
    "createComment",
    (api, context) =>
      api.createComment(
        context.subjectIssue,
        { body: `Tab work note ${context.round}: this one cites ${context.secondIssue}.` },
        AS_BOB(context)
      ),
    "a root comment by a person that names no one writes one event (api/comment_create.go:1423) and one new reference, to B"
  ),
  "comment.deleted": hook(
    "comment.deleted",
    "subject",
    ofA("comment.deleted"),
    "its write (api/comment_delete.go:288) clears a real comment of A, which every later window's issue page draws cleared"
  ),
  "comment.delivery": hook(
    "comment.delivery",
    "subject",
    ofA("comment.delivery"),
    `${internal("api/comment_delivery.go:504")}: it records a delivery to a session, which the fake listener does not acknowledge`
  ),
  "comment.edited": hook(
    "comment.edited",
    "subject",
    ofA("comment.edited"),
    needsRow(
      "api/comment_actions.go:359",
      "a comment of A by the writer, written in a window of its own"
    )
  ),
  "comment.reopened": hook(
    "comment.reopened",
    "subject",
    ofA("comment.reopened"),
    needsRow("api/comment_actions.go:207", "a resolved comment of A")
  ),
  "comment.resolved": hook(
    "comment.resolved",
    "subject",
    ofA("comment.resolved"),
    "its write (api/comment_actions.go:472) resolves a real comment of A, which every later window's issue page draws resolved"
  ),
  "decision.kept": hook(
    "decision.kept",
    "subject",
    ofA("decision.kept"),
    needsRow("api/decisions.go:814", "a decision block in A's spec")
  ),
  "deploy.recorded": hook(
    "deploy.recorded",
    "project",
    ofA("deploy.recorded"),
    internal("delivery/deploys.go:130")
  ),
  "handoff.recorded": hook(
    "handoff.recorded",
    "subject",
    (context) =>
      templatedPayload("handoff.recorded", { ...rowIds(context), handoff_id: randomUUID() }),
    "its write (api/handoffs.go:137) records a phase's handoff, which A's Legion state and its steps read for every later window"
  ),
  "issue.claimed": hook(
    "issue.claimed",
    "subject",
    ofA("issue.claimed"),
    "its write (api/issue_claim.go:793) claims A for a session, which moves A's status and its claim for every later window"
  ),
  "issue.closed": hook(
    "issue.closed",
    "subject",
    ofA("issue.closed"),
    "its write (api/issue_patch.go:918) closes an issue, which withdraws its open asks (ask.resolved) and refuses every later write on it"
  ),
  "issue.created": write(
    "issue.created",
    "createIssue",
    (api, context) =>
      api.createIssue(
        {
          force: true,
          project: context.projectKey,
          spec: `A plain spec for tab work issue ${context.round}, which holds no ask block.\n`,
          title: `Tab work issue ${context.round}`,
        },
        AS_BOB(context)
      ),
    "a plain issue whose spec holds no ask block writes one event (api/issue_create.go:651-655)"
  ),
  "issue.deployed": hook(
    "issue.deployed",
    "subject",
    ofPullRequest("issue.deployed"),
    internal("delivery/deployed.go:136")
  ),
  "issue.pull_request_attribution_changed": hook(
    "issue.pull_request_attribution_changed",
    "subject",
    ofPullRequest("issue.pull_request_attribution_changed"),
    internal("delivery/pull_request_heads.go:395")
  ),
  "issue.pull_request_closed": hook(
    "issue.pull_request_closed",
    "subject",
    ofPullRequest("issue.pull_request_closed"),
    internal("prclose/records.go:315")
  ),
  "issue.released": hook(
    "issue.released",
    "subject",
    ofA("issue.released"),
    needsRow("api/issue_claim.go:869", "a claim of A")
  ),
  "issue.role_holders_changed": hook(
    "issue.role_holders_changed",
    "subject",
    ofA("issue.role_holders_changed"),
    "its write (api/issue_role_holders.go:502) records role holders that A's Legion state reads for every later window"
  ),
  "issue.updated": write(
    "issue.updated",
    "patchIssue",
    (api, context) =>
      api.patchIssue(
        context.secondIssue,
        { title: `Second issue, tab work round ${context.round}` },
        AS_BOB(context)
      ),
    "a patch of B's title alone writes the patch's own event (api/issue_patch.go:1315) and no child event, which only a change of parent writes"
  ),
  "message.accepted": hook(
    "message.accepted",
    "none",
    ofA("message.accepted"),
    `${internal("api/message_delivery.go:188")}: a session accepts a delivery the fake listener carried`
  ),
  "message.answered": hook(
    "message.answered",
    "none",
    ofA("message.answered"),
    manyEvents("api/messages.go:475", "the reply's message.created (api/messages.go:473)")
  ),
  "message.created": hook(
    "message.created",
    "none",
    ofA("message.created"),
    manyEvents("api/messages.go:473", "its delivery's message.delivery")
  ),
  "message.deleted": hook(
    "message.deleted",
    "none",
    ofA("message.deleted"),
    needsRow("api/message_corrections.go:259", "a message of the writer's to a session")
  ),
  "message.delivery": hook(
    "message.delivery",
    "none",
    ofA("message.delivery"),
    internal("api/message_delivery.go:739")
  ),
  "message.edited": hook(
    "message.edited",
    "none",
    ofA("message.edited"),
    needsRow("api/message_corrections.go:172", "a message of the writer's to a session")
  ),
  "priority.updated": hook(
    "priority.updated",
    "none",
    ofA("priority.updated"),
    "its write (api/priorities.go:625) adds a priority, which the priorities and every issue's priority read for every later window"
  ),
  "project.access_changed": hook(
    "project.access_changed",
    "project",
    ofA("project.access_changed"),
    `${internal("access/store.go:765")}: no route changes a project's access at the base`
  ),
  "project.controller_changed": hook(
    "project.controller_changed",
    "project",
    ofA("project.controller_changed"),
    "its write (api/project_controller.go:190) names P's controller session, which every later window's Legion reads hold"
  ),
  "project.created": hook(
    "project.created",
    "project",
    projectRow,
    "its write (api/projects.go:195) makes a project with its default assignee's settings event beside it"
  ),
  "project.updated": hook(
    "project.updated",
    "project",
    projectRow,
    "its write (api/project_gated_steps.go:172) changes P's gated steps, which every later window's steps read"
  ),
  "result.recorded": hook(
    "result.recorded",
    "subject",
    ofA("result.recorded"),
    needsRow("api/results.go:653", "a check block in A's spec")
  ),
  "result.retracted": hook(
    "result.retracted",
    "subject",
    ofA("result.retracted"),
    needsRow("api/results_retract.go:169", "a recorded result of A")
  ),
  "role.undelivered": hook(
    "role.undelivered",
    "subject",
    ofA("role.undelivered"),
    internal("outbox/role_expiry.go:204")
  ),
  "settings.architecture_source.updated": hook(
    "settings.architecture_source.updated",
    "project",
    ofA("settings.architecture_source.updated"),
    "its write (api/architecture_source.go:199) names P's architecture source, which starts a sync whose events follow it"
  ),
  "settings.project_default_assignee.updated": hook(
    "settings.project_default_assignee.updated",
    "project",
    ofA("settings.project_default_assignee.updated"),
    "its write (api/project_default_assignee.go:174) moves whom every open ask of P waits on, which the Inbox reads for every later window"
  ),
  "settings.repo_project.updated": hook(
    "settings.repo_project.updated",
    "project",
    ofA("settings.repo_project.updated"),
    "no writer at the base: the type is kept for the events an earlier build stored"
  ),
  "settings.spec_source.updated": hook(
    "settings.spec_source.updated",
    "project",
    ofA("settings.spec_source.updated"),
    "its write (api/spec_source.go:124) names a spec source, which reads a repository through the fake GitHub"
  ),
  "subscription.remove_requested": hook(
    "subscription.remove_requested",
    "subject",
    ofA("subscription.remove_requested"),
    needsRow("api/subscribers.go:425", "a subscription of a session")
  ),
  "subscription.removed": hook(
    "subscription.removed",
    "subject",
    ofA("subscription.removed"),
    needsRow("api/subscribers.go:335", "a subscription of a session")
  ),
  "suggestion.accepted": hook(
    "suggestion.accepted",
    "subject",
    ofA("suggestion.accepted"),
    manyEvents("api/comment_actions.go:586", "the version that applies the suggestion to A's spec")
  ),
  "suggestion.rejected": hook(
    "suggestion.rejected",
    "subject",
    ofA("suggestion.rejected"),
    needsRow("api/comment_actions.go:588", "a suggestion on A's spec")
  ),
  "thread.follower_added": hook(
    "thread.follower_added",
    "subject",
    ofA("thread.follower_added"),
    needsRow("api/thread_followers.go:102", "a session that does not yet follow the thread")
  ),
  "thread.follower_removed": hook(
    "thread.follower_removed",
    "subject",
    ofA("thread.follower_removed"),
    needsRow("api/thread_followers.go:106", "a session that follows the thread")
  ),
  "user_agent_state.updated": hook(
    "user_agent_state.updated",
    "none",
    ofA("user_agent_state.updated"),
    "its write (api/state.go:388) pins or reads a session for the reader, which the agents page's rail reads for every later window"
  ),
  "user_state.updated": hook(
    "user_state.updated",
    "subject",
    ofA("user_state.updated"),
    "its write (api/state.go:257) pins A or marks it read for the reader, which every later window's issue page reads"
  ),
  "user_thread_state.updated": hook(
    "user_thread_state.updated",
    "subject",
    ofA("user_thread_state.updated"),
    "its write (api/inbox_read.go:584) marks the reader's threads read, which every later window's Inbox reads"
  ),
};
