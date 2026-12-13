/**
 * The event classes of the tab-work measure: one for each type of `DISPATCH_EVENT_TYPES`, and how
 * the measure makes one event of it inside a window.
 *
 * A class comes from the product write that makes it, through its `e2e/api.ts` helper, where one
 * harness write makes exactly that one event; and otherwise from the test hook that publishes an
 * event of a given type (`publishTestEvent`), with a payload built from the shape's subjects and
 * read by the type's contract (`EVENT_PAYLOAD_CONTRACTS`). Each hook entry names the reason no
 * single-event harness write serves it.
 *
 * A product write that changes or ends a row works on a row of its own (`ClassTargets`), which
 * `prepareTargets` writes before the pages load: an ask of A that is not the Inbox's subject ask, a
 * scratch document, issue and project, and three comments of A. The comments to delete and to
 * resolve are written first, and the comment to edit last, so A's newest comment, the one the issue
 * page's mark waits for, is one no class deletes or resolves. So no class write moves what a page's
 * mark reads, and each class of a `--classes` subset has its row.
 *
 * A write that sets a value the server may already hold, the scratch project's gated steps and
 * default assignee and the reader's two pins, sends the other of the value the server holds, never
 * one the window's number picks: a write of the held value makes no event, or one that changes
 * nothing. The default assignee and the pins are read just before the write, as the actor that
 * writes them (`TAB_WORK_READ_HELPERS`), from the runner and not from a tab. No `e2e/api.ts`
 * helper reads the gated steps, so they are kept as the server's own answers gave them
 * (`ClassTargets.scratchGatedSteps`): `project.updated` is the one writer of that row in a run.
 *
 * A hook payload starts from the type's payload in `packages/contracts/fixtures/event-payloads.json`,
 * which its contract reads, with the ids that name a row put to the shape's own: issue A, issue B,
 * project P, A's spec, a real comment and ask of A, a listed session. The contract then parses it,
 * so a payload the server would refuse fails here, in the process that builds it.
 *
 * The Inbox's `ask.opened` line is made with the hook, not by writing an ask: its payload's ask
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
import { plainObject } from "./reads";

/** The `e2e/api.ts` reads a class write makes first, as the write's own actor, to learn the value
 *  it changes, so that it sends the other one. */
export const TAB_WORK_READ_HELPERS = [
  "getAgentStates",
  "getMyState",
  "listProjectDefaultAssignees",
] as const;

/** The `e2e/api.ts` helpers the class writes, the reads before them and their rows call, which the
 *  measure hands in, so this module loads no server address of its own. */
export const TAB_WORK_API_HELPERS = [
  "answerAsk",
  "changeIssueStatus",
  "claimIssue",
  "createAsk",
  "createComment",
  "createIssue",
  "createIssueArtifact",
  "createPriority",
  "createProject",
  "deleteComment",
  "editArtifact",
  "editAsk",
  "editComment",
  "followAsk",
  "handAskOn",
  "patchIssue",
  "publishTestEvent",
  "putAgentState",
  "putIssueState",
  "putProjectDefaultAssignee",
  "releaseClaim",
  "renameArtifact",
  "resolveAsk",
  "resolveComment",
  "setGatedSteps",
  ...TAB_WORK_READ_HELPERS,
] as const;

export type TabWorkApi = Pick<typeof Api, (typeof TAB_WORK_API_HELPERS)[number]>;

/** The name of an `e2e/api.ts` helper a class's product write calls. */
export type WriteHelper = Exclude<
  (typeof TAB_WORK_API_HELPERS)[number],
  "publishTestEvent" | (typeof TAB_WORK_READ_HELPERS)[number]
>;

/** The rows the product writes work on, one for each class that changes or ends a row, written
 *  before the pages load (`prepareTargets`). */
export interface ClassTargets {
  readonly askToEdit: string;
  readonly askToAnswer: string;
  /** `askToAnswer`'s `edited_at` when it was written, which the answer names. */
  readonly askToAnswerEditedAt: string | null;
  readonly askToHand: string;
  readonly askToResolve: string;
  readonly askToFollow: string;
  readonly commentToEdit: string;
  readonly commentToResolve: string;
  readonly commentToDelete: string;
  readonly documentToRename: string;
  readonly issueToClaim: string;
  /** An issue of P that `claimant` holds, which the release gives back. */
  readonly issueToRelease: string;
  readonly issueToClose: string;
  /** A project no page shows, whose settings the project writes change. */
  readonly scratchProject: string;
  /** The scratch project's gated steps as the server last answered them: `createProject`'s
   *  answer, then each `setGatedSteps` answer, which the `project.updated` write stores here. That
   *  class is the row's only writer in a run, so this is the list the row holds. */
  scratchGatedSteps: readonly string[];
}

/** What a class's write or payload is built from: the shape's subjects (the subjects file that
 *  `dispatch-seed --subjects` writes), two rows of A the measure reads before the windows, and the
 *  rows `prepareTargets` wrote. */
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
  /** A second listed session, which claims, follows and is pinned in the class writes. */
  readonly otherSession: string;
  /** The person whose tabs are measured, and the one A's asks wait on. */
  readonly readerLogin: string;
  readonly otherLogin: string;
  /** A's pull request, which the issue header links to. */
  readonly pullRequestUrl: string;
  readonly targets: ClassTargets;
  /** The window's own number, which a write's text carries so no two windows write one text. */
  readonly round: number;
}

/** A class made by its product write. */
export interface WriteSource<T extends EventType> {
  readonly source: "write";
  readonly event: T;
  /** The `e2e/api.ts` helper the write calls. */
  readonly helper: WriteHelper;
  readonly write: (api: TabWorkApi, context: ClassContext) => Promise<unknown>;
  /** Why this write makes exactly this one event, from its writer. */
  readonly oneEvent: string;
}

/** Whom a hook event names as its owner: issue A, issue B, project P, or nobody, for an event the
 *  server writes with no owner. */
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

const AS_BOB = (context: Pick<ClassContext, "otherLogin">) => ({ login: context.otherLogin });
const AS_READER = (context: Pick<ClassContext, "readerLogin">) => ({
  login: context.readerLogin,
});
const AS_SESSION = (context: Pick<ClassContext, "otherSession">) =>
  ({ actor: { id: context.otherSession, kind: "session" }, as: "agent" }) as const;

/** The rows every product write of a class works on, written as `bob` (and as `otherSession`, the
 *  claim to release) before the pages load, so none of them is a second event of a window, with
 *  the scratch project's gated steps as its create answered them. */
export async function prepareTargets(
  api: TabWorkApi,
  context: Omit<ClassContext, "round" | "targets">
): Promise<ClassTargets> {
  const bob = AS_BOB(context);
  const ask = (purpose: string) =>
    api.createAsk(
      context.subjectIssue,
      { question: `Which way does the tab work measure's ${purpose} go?` },
      bob
    );
  const comment = async (purpose: string) => {
    const created = await api.createComment(
      context.subjectIssue,
      { body: `A note the tab work measure ${purpose}.` },
      bob
    );
    return created.id;
  };
  const issue = async (purpose: string) => {
    const created = await api.createIssue(
      { force: true, project: context.projectKey, title: `Tab work issue to ${purpose}` },
      bob
    );
    return created.key;
  };
  const answered = await ask("answer");
  const askToEdit = (await ask("edit")).id;
  const askToFollow = (await ask("follow")).id;
  const askToHand = (await ask("hand on")).id;
  const askToResolve = (await ask("resolve")).id;
  const commentToDelete = await comment("deletes");
  const commentToResolve = await comment("resolves");
  // Last, so it is A's newest comment, which the issue page's mark waits for.
  const commentToEdit = await comment("edits");
  const notes = await api.createIssueArtifact(
    context.subjectIssue,
    { content: "Notes the tab work measure renames.\n", name: "Tab work notes" },
    bob
  );
  const targets = {
    askToAnswer: answered.id,
    askToAnswerEditedAt: answered.edited_at,
    askToEdit,
    askToFollow,
    askToHand,
    askToResolve,
    commentToDelete,
    commentToEdit,
    commentToResolve,
    documentToRename: notes.artifact.id,
    issueToClaim: await issue("claim"),
    issueToClose: await issue("close"),
    issueToRelease: await issue("release"),
    scratchProject: "TWSCRATCH",
  };
  await api.claimIssue(targets.issueToRelease, AS_SESSION(context));
  const scratch = await api.createProject({
    key: targets.scratchProject,
    name: "Tab work scratch",
  });
  return { ...targets, scratchGatedSteps: scratch.gated_steps ?? [] };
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
    // An ask the setup opened: the event stream relay reads the opened event of every ask a
    // payload names, and retries for ever on one with none (`applyOpenedEventIDs`,
    // internal/dispatch/api/asks.go), which holds back every later event.
    ask_id: context.targets.askToFollow,
    block_id: context.specBlockId,
    child_key: context.secondIssue,
    comment_id: context.subjectCommentId,
    issue: context.subjectIssue,
    issue_key: context.subjectIssue,
    key: context.subjectIssue,
    login: context.readerLogin,
    project: context.projectKey,
    project_key: context.projectKey,
    ref_key: `${context.subjectIssue}/${context.specSlug}`,
    session: context.rosterSession,
    session_id: context.rosterSession,
    target: `session:${context.rosterSession}`,
  };
}

/** `type`'s template with `overrides` over the fields it holds, an override of `undefined`
 *  taking its field out, parsed by `type`'s contract. A type whose contract is an OpenAPI
 *  component, a project row, throws: no hook class publishes one, since `project.created` and
 *  `project.updated` are made by their product writes. */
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

/** A payload of `type` whose ask is one the setup opened, for the reason `rowIds` names. */
function ofAsk<T extends EventType>(type: T): (context: ClassContext) => PayloadOf<T> {
  return (context) =>
    templatedPayload(type, { ...rowIds(context), id: context.targets.askToFollow });
}

/** A payload of `type` whose comment is one the setup wrote. */
function ofComment<T extends EventType>(type: T): (context: ClassContext) => PayloadOf<T> {
  return (context) =>
    templatedPayload(type, { ...rowIds(context), id: context.targets.commentToEdit });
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

/** The address of a GitHub pull request: its repository and its number. */
export const PULL_REQUEST_URL = /^https:\/\/github\.com\/([^/]+\/[^/]+)\/pull\/(\d+)$/u;

/** A payload of `type` that names A's pull request. */
function ofPullRequest<T extends EventType>(type: T): (context: ClassContext) => PayloadOf<T> {
  return (context) => {
    const [, repo, number] = PULL_REQUEST_URL.exec(context.pullRequestUrl) ?? [];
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

/**
 * The payload of the Inbox's `ask.opened` line: an ask on issue B, opened by a listed
 * session, waiting on `bob`, whose id no ask row holds, so the Inbox answer holds no row of it
 * before the window or after it, and it is no ask of the reader's.
 */
export function inboxAskOpened(
  context: Pick<ClassContext, "otherLogin" | "readerLogin" | "rosterSession" | "secondIssue">,
  askId: string
): PayloadOf<"ask.opened"> {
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

/** A project key of letters alone, new for each window. */
function projectKeyOf(round: number): string {
  let key = "";
  for (let rest = round; ; rest = Math.floor(rest / 26) - 1) {
    key = String.fromCharCode(65 + (rest % 26)) + key;
    if (rest < 26) break;
  }
  return `TWP${key}`;
}

const internal = (writer: string) =>
  `its writer (${writer}) runs inside the server, and no route of e2e/api.ts makes it alone`;
const manyEvents = (writer: string, others: string) =>
  `its write (${writer}) makes ${others} beside it, so its window would hold a second event`;
const needsRow = (writer: string, row: string) =>
  `its write (${writer}) needs ${row}, which the shape does not hold and whose own writes are events of the issue`;
const noHelper = (writer: string, what: string) =>
  `no e2e/api.ts helper ${what} (${writer}), and a new helper's route literal would add one to the census's e2e-api-route-literal count, which counts breaches`;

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

/** The source of every event class, one for each type of `DISPATCH_EVENT_TYPES`: a type with no
 *  entry fails the type check, and `e2e/__tests__/tab-work-classes.test.ts` holds the key set to
 *  the list. */
export const TAB_WORK_CLASSES: { readonly [T in EventType]: ClassSource<T> } = {
  "architecture.sync_failed": hook(
    "architecture.sync_failed",
    "project",
    ofA("architecture.sync_failed"),
    `${internal("architecture/importer.go#recordFailure")}: a sync's outcome is the fake GitHub's answer`
  ),
  "architecture.synced": hook(
    "architecture.synced",
    "project",
    ofA("architecture.synced"),
    `${internal("architecture/importer.go#project")}: a sync's outcome is the fake GitHub's answer`
  ),
  "artifact.approved": hook(
    "artifact.approved",
    "subject",
    ofA("artifact.approved"),
    manyEvents("docs/approval_review.go#queueReview", "the approval ask's ask.resolved")
  ),
  "artifact.changes_requested": hook(
    "artifact.changes_requested",
    "subject",
    ofA("artifact.changes_requested"),
    manyEvents("docs/approval_review.go#queueReview", "the approval ask's ask.resolved")
  ),
  "artifact.created": hook(
    "artifact.created",
    "subject",
    ofSpec("artifact.created"),
    manyEvents("api/artifacts.go#storeArtifact", "the new document's first artifact.version")
  ),
  "artifact.human_edited": hook(
    "artifact.human_edited",
    "subject",
    ofA("artifact.human_edited"),
    `${internal("docs/edit_notices.go#sendEditNotice")}: the notice follows a person's edit, which is itself an artifact.version`
  ),
  "artifact.removed": hook(
    "artifact.removed",
    "subject",
    ofSpec("artifact.removed"),
    noHelper("api/artifact_removal.go#removeArtifact", "removes a document")
  ),
  "artifact.renamed": write(
    "artifact.renamed",
    "renameArtifact",
    (api, context) =>
      api.renameArtifact(
        context.targets.documentToRename,
        { name: `Tab work notes ${context.round}` },
        AS_BOB(context)
      ),
    "a rename of a document of A that no page reads by its slug writes one event (api/artifact_rename.go#renameArtifactTo)"
  ),
  "artifact.restored": hook(
    "artifact.restored",
    "subject",
    ofSpec("artifact.restored"),
    needsRow("api/artifact_removal.go#restoreArtifact", "a deleted document of A")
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
        AS_SESSION(context)
      ),
    "an insert of prose into A's spec by a session writes one version (api/artifacts.go#commitArtifactVersionEvent) and opens no question block; a person's insert is followed, some windows later, by its artifact.human_edited notice (docs/edit_notices.go#sendEditNotice), a second event in another class's window"
  ),
  "ask.anchor_refreshed": hook(
    "ask.anchor_refreshed",
    "subject",
    ofAsk("ask.anchor_refreshed"),
    `${internal("docs/anchor_refresh.go#anchorRefreshEvent")}: it follows a version that moves an anchored ask's quote`
  ),
  "ask.answered": write(
    "ask.answered",
    "answerAsk",
    (api, context) =>
      api.answerAsk(
        context.targets.askToAnswer,
        {
          expected_edited_at: context.targets.askToAnswerEditedAt,
          text: `Answered in tab work round ${context.round}.`,
        },
        AS_READER(context)
      ),
    "an answer of an ask of A on no block writes one event (api/ask_transitions.go#answerTransition): no settlement follows it"
  ),
  "ask.asked_of": write(
    "ask.asked_of",
    "handAskOn",
    (api, context) => api.handAskOn(context.targets.askToHand, context.readerLogin),
    "handing an ask of A on to the reader writes one event (api/ask_asked_of.go#handAskOn)"
  ),
  "ask.edited": write(
    "ask.edited",
    "editAsk",
    (api, context) =>
      api.editAsk(
        context.targets.askToEdit,
        { question: `Which way does round ${context.round} of the tab work measure go?` },
        AS_BOB(context)
      ),
    "its author's edit of an ask of A on no block writes one event (api/asks.go#writeAskEdit)"
  ),
  "ask.follower_added": write(
    "ask.follower_added",
    "followAsk",
    (api, context) =>
      api.followAsk(context.targets.askToFollow, context.otherSession, {
        id: context.otherSession,
        kind: "session",
      }),
    "a session that follows an ask of A writes one event (api/ask_followers.go#writeAskFollower)"
  ),
  "ask.follower_removed": hook(
    "ask.follower_removed",
    "subject",
    ofA("ask.follower_removed"),
    noHelper("api/ask_followers.go#writeAskFollower", "removes a follower of an ask")
  ),
  "ask.handed_back": hook(
    "ask.handed_back",
    "subject",
    ofAsk("ask.handed_back"),
    needsRow("api/reviews.go#handBackApprovalAsk", "an approval ask handed to a reviewer")
  ),
  "ask.opened": hook(
    "ask.opened",
    "second",
    // A new id for each window that publishes it, so no ask row holds one.
    (context) => inboxAskOpened(context, randomUUID()),
    "the Inbox's ask.opened line needs an ask that the Inbox answer holds no row of, which no write can make (the Inbox lists every open ask on an open issue)"
  ),
  "ask.resolved": write(
    "ask.resolved",
    "resolveAsk",
    (api, context) =>
      api.resolveAsk(
        context.targets.askToResolve,
        { kind: "resolved", reason: `Settled in tab work round ${context.round}.` },
        AS_BOB(context)
      ),
    "its author's resolution of an ask of A on no block writes one event (api/ask_transitions.go#recordResolution)"
  ),
  "ask.rewrite_failed": hook(
    "ask.rewrite_failed",
    "subject",
    ofAsk("ask.rewrite_failed"),
    manyEvents(
      "a person's Rewrite ending at api/ask_rewrite.go#writeAskRewriteFailure",
      "ask.rewriting first (api/ask_rewrite.go#startAskRewrite)"
    )
  ),
  "ask.rewriting": hook(
    "ask.rewriting",
    "subject",
    ofAsk("ask.rewriting"),
    manyEvents(
      "a person's Rewrite starting at api/ask_rewrite.go#startAskRewrite",
      "ask.edited or ask.rewrite_failed at its end"
    )
  ),
  "block.invalid": hook(
    "block.invalid",
    "subject",
    ofA("block.invalid"),
    `${internal("docs/ask_blocks.go#reconcileAskBlocks")}: it follows the version that breaks the block`
  ),
  "block.repaired": hook(
    "block.repaired",
    "subject",
    ofA("block.repaired"),
    `${internal("docs/ask_blocks.go#reconcileAskBlocks")}: it follows the version that mends the block`
  ),
  "child.added": hook(
    "child.added",
    "subject",
    ofA("child.added"),
    manyEvents("api/issue_patch.go#writeIssue", "the patch's own issue.updated first")
  ),
  "child.removed": hook(
    "child.removed",
    "subject",
    ofA("child.removed"),
    manyEvents("api/issue_patch.go#writeIssue", "the patch's own issue.updated first")
  ),
  "child.status": hook(
    "child.status",
    "subject",
    ofA("child.status"),
    manyEvents("api/issue_patch.go#writeIssue", "the patch's own issue.updated first")
  ),
  "comment.anchor_refreshed": hook(
    "comment.anchor_refreshed",
    "subject",
    ofComment("comment.anchor_refreshed"),
    `${internal("api/comment_projection.go#commentAnchorRefreshEvent")}: it follows a version that moves an anchored comment's quote`
  ),
  "comment.answered": hook(
    "comment.answered",
    "subject",
    ofComment("comment.answered"),
    manyEvents("api/comment_delivery.go#answerCommentDelivery", "the reply's comment.created")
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
    "a root comment by a person that names no one writes one event (api/comment_create.go#queueCommentCreated) and one new reference, to B"
  ),
  "comment.deleted": write(
    "comment.deleted",
    "deleteComment",
    (api, context) => api.deleteComment(context.targets.commentToDelete, AS_BOB(context)),
    "its author's withdrawal of a comment of A older than the one the issue page's mark waits for writes one event (api/comment_delete.go#deleteCommentAs)"
  ),
  "comment.delivery": hook(
    "comment.delivery",
    "subject",
    ofA("comment.delivery"),
    `${internal("api/comment_delivery.go#commentDeliveryReceipt")}: it records a delivery to a session, which the fake listener does not acknowledge`
  ),
  "comment.edited": write(
    "comment.edited",
    "editComment",
    (api, context) =>
      api.editComment(
        context.targets.commentToEdit,
        { body: `A note the tab work measure edited in round ${context.round}.` },
        AS_BOB(context)
      ),
    "its author's edit of a comment of A writes one event (api/comment_actions.go#editCommentAs)"
  ),
  "comment.reopened": hook(
    "comment.reopened",
    "subject",
    ofComment("comment.reopened"),
    noHelper("api/comment_actions.go#reopenCommentAs", "reopens a resolved comment")
  ),
  "comment.resolved": write(
    "comment.resolved",
    "resolveComment",
    (api, context) => api.resolveComment(context.targets.commentToResolve, AS_BOB(context)),
    "resolving a root comment of A older than the one the issue page's mark waits for writes one event (api/comment_actions.go#commentActionAs)"
  ),
  "decision.kept": hook(
    "decision.kept",
    "subject",
    ofA("decision.kept"),
    needsRow("api/decisions.go#writeDecisionKeep", "a decision block in A's spec")
  ),
  "deploy.recorded": hook(
    "deploy.recorded",
    "project",
    ofA("deploy.recorded"),
    internal("delivery/deploy_fan_out.go#fanOutBatch")
  ),
  "document.retired": hook(
    "document.retired",
    "subject",
    // A's spec, which plays no role, so the payload names none.
    (context) => templatedPayload("document.retired", { ...rowIds(context), role: undefined }),
    `${internal("docs/retire.go#retireDocument")}: the server retires a document only in the decisions step (docs/decision_restore.go#restoreIssueDecisions), once it has converted every section of an issue's decisions document, and no write makes a decisions document now (409 DECISIONS_ARE_NODES)`
  ),
  "handoff.recorded": hook(
    "handoff.recorded",
    "subject",
    (context) =>
      templatedPayload("handoff.recorded", { ...rowIds(context), handoff_id: randomUUID() }),
    "its write (api/handoffs.go#recordHandoff) records a phase of the issue's Legion route, and the shape seeds no Legion route"
  ),
  "issue.claimed": write(
    "issue.claimed",
    "claimIssue",
    (api, context) => api.claimIssue(context.targets.issueToClaim, AS_SESSION(context)),
    "a session's claim of an unclaimed scratch issue of P writes one event (api/issue_claim.go#claimIssueAs)"
  ),
  "issue.closed": write(
    "issue.closed",
    "changeIssueStatus",
    (api, context) =>
      api.changeIssueStatus(context.targets.issueToClose, { status: "done" }, AS_BOB(context)),
    "closing a scratch issue of P that holds no open ask and no child writes one event (api/issue_patch.go#writeIssue)"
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
    "a plain issue whose spec holds no ask block writes one event (api/issue_create.go#createIssueFrom)"
  ),
  "issue.deployed": hook(
    "issue.deployed",
    "subject",
    ofPullRequest("issue.deployed"),
    internal("delivery/deployed.go#recordDeployedEvent")
  ),
  "issue.pull_request_attribution_changed": hook(
    "issue.pull_request_attribution_changed",
    "subject",
    ofPullRequest("issue.pull_request_attribution_changed"),
    internal("delivery/pull_request_heads.go#writeHeadAttributionAndLinkRead")
  ),
  "issue.pull_request_closed": hook(
    "issue.pull_request_closed",
    "subject",
    ofPullRequest("issue.pull_request_closed"),
    internal("prclose/records.go#recordClose")
  ),
  "issue.released": write(
    "issue.released",
    "releaseClaim",
    (api, context) => api.releaseClaim(context.targets.issueToRelease, AS_SESSION(context)),
    "the holder's release of its claim of a scratch issue of P writes one event (api/issue_claim.go#releaseIssueClaimAs)"
  ),
  "issue.role_holders_changed": hook(
    "issue.role_holders_changed",
    "subject",
    ofA("issue.role_holders_changed"),
    "its write (api/issue_role_holders.go#putIssueRoleHoldersFrom) is the Legion daemon's of the issue's project, and the shape configures no Legion deployment"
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
    "a patch of B's title alone writes the patch's own event (api/issue_patch.go#writeIssue) and no child event, which only a change of parent writes"
  ),
  // The server writes a message's events on the message's issue, and with no owner for a message on
  // no issue (api/messages.go#messageEvent). The payload of a message names A (`issue_key`), so its
  // events are A's; a receipt's payload names no issue, so it is the receipt of a message to a
  // session on no issue.
  "message.accepted": hook(
    "message.accepted",
    "none",
    ofA("message.accepted"),
    `${internal("api/message_delivery.go#acceptDeliveryAs")}: a session accepts a delivery the fake listener carried`
  ),
  "message.answered": hook(
    "message.answered",
    "subject",
    ofA("message.answered"),
    manyEvents("api/messages.go#createStoredMessage", "the reply's message.created")
  ),
  "message.created": hook(
    "message.created",
    "subject",
    ofA("message.created"),
    manyEvents("api/messages.go#createStoredMessage", "its delivery's message.delivery")
  ),
  "message.deleted": hook(
    "message.deleted",
    "subject",
    ofA("message.deleted"),
    needsRow("api/message_corrections.go#deleteMessageAs", "a message of the writer's to a session")
  ),
  "message.delivery": hook(
    "message.delivery",
    "none",
    ofA("message.delivery"),
    internal("api/message_delivery.go#messageDeliveryReceipt")
  ),
  "message.edited": hook(
    "message.edited",
    "subject",
    ofA("message.edited"),
    needsRow("api/message_corrections.go#editMessageAs", "a message of the writer's to a session")
  ),
  "message.withdrawn": hook(
    "message.withdrawn",
    "none",
    ofA("message.withdrawn"),
    `${noHelper("api/agent_interrupts.go#recordWithdrawals", "stops a session's turn")}: the stop withdraws a message only when a session on the agent stream answers it naming that message`
  ),
  "priority.updated": write(
    "priority.updated",
    "createPriority",
    (api, context) =>
      api.createPriority({ title: `Tab work priority ${context.round}` }, AS_BOB(context)),
    "a new priority writes one event (api/priorities.go#priorityEvent)"
  ),
  "project.access_changed": hook(
    "project.access_changed",
    "project",
    ofA("project.access_changed"),
    `${internal("access/store.go#projectChangeEvent")}: no route changes a project's access`
  ),
  "project.controller_changed": hook(
    "project.controller_changed",
    "project",
    ofA("project.controller_changed"),
    "its write (api/project_controller.go#storeProjectController) is the Legion daemon's, and the shape configures no Legion deployment"
  ),
  "project.created": write(
    "project.created",
    "createProject",
    (api, context) =>
      api.createProject({
        key: projectKeyOf(context.round),
        name: `Tab work project ${context.round}`,
      }),
    "a new project with no default assignee named writes one event (api/projects.go#createProjectFrom)"
  ),
  "project.updated": write(
    "project.updated",
    "setGatedSteps",
    async (api, context) => {
      const { targets } = context;
      const answer = await api.setGatedSteps(
        targets.scratchProject,
        targets.scratchGatedSteps.length === 0 ? ["spec"] : []
      );
      targets.scratchGatedSteps = answer.steps;
    },
    "a change of a scratch project's gated steps writes one event, and a list the row holds writes none (api/project_gated_steps.go#writeProjectGatedSteps), so the write sends the list the row does not hold: the server's own answers give it, createProject's and then each setGatedSteps', since no e2e/api.ts helper reads the list and this class is the row's only writer in a run"
  ),
  "references.published": hook(
    "references.published",
    "none",
    ofA("references.published"),
    internal("docs/block_index.go#indexStoredVersion")
  ),
  "result.recorded": hook(
    "result.recorded",
    "subject",
    ofA("result.recorded"),
    needsRow("api/results.go#recordResultUnderOwnerLocks", "a check block in A's spec")
  ),
  "result.retracted": hook(
    "result.retracted",
    "subject",
    ofA("result.retracted"),
    needsRow("api/results_retract.go#retractCheckResultAs", "a recorded result of A")
  ),
  "role.undelivered": hook(
    "role.undelivered",
    "subject",
    ofA("role.undelivered"),
    internal("outbox/role_expiry.go#appendUndelivered")
  ),
  "settings.architecture_source.updated": hook(
    "settings.architecture_source.updated",
    "project",
    ofA("settings.architecture_source.updated"),
    "its write (api/architecture_source.go#putArchitectureSourceFrom) names P's architecture source, which starts a sync whose events follow it"
  ),
  "settings.project_default_assignee.updated": write(
    "settings.project_default_assignee.updated",
    "putProjectDefaultAssignee",
    async (api, context) => {
      const project = context.targets.scratchProject;
      const reader = AS_READER(context);
      const held = (await api.listProjectDefaultAssignees(reader)).find(
        (row) => row.project === project
      );
      if (held === undefined) throw new Error(`listProjectDefaultAssignees answered no ${project}`);
      return api.putProjectDefaultAssignee(
        project,
        {
          assignee: held.assignee === context.otherLogin ? context.readerLogin : context.otherLogin,
        },
        reader
      );
    },
    "naming a scratch project's default assignee writes one event (api/project_default_assignee.go#writeProjectDefaultAssignee), and the project holds no ask; it names whichever of the other person and the reader is not the default that listProjectDefaultAssignees reads first, as the reader, so the default moves between two people"
  ),
  "settings.repo_project.updated": hook(
    "settings.repo_project.updated",
    "project",
    ofA("settings.repo_project.updated"),
    "no writer: the type is kept for the events an earlier build stored"
  ),
  "settings.spec_source.updated": hook(
    "settings.spec_source.updated",
    "project",
    ofA("settings.spec_source.updated"),
    "its write (api/spec_source.go#putSpecSource) names a spec source, which reads a repository through the fake GitHub"
  ),
  "subscription.remove_requested": hook(
    "subscription.remove_requested",
    "subject",
    ofA("subscription.remove_requested"),
    needsRow("api/subscribers.go#unsubscribeSession", "a subscription of a session")
  ),
  "subscription.removed": hook(
    "subscription.removed",
    "subject",
    ofA("subscription.removed"),
    needsRow("api/subscribers.go#completeSubscriptionRemoval", "a subscription of a session")
  ),
  "suggestion.accepted": hook(
    "suggestion.accepted",
    "subject",
    ofComment("suggestion.accepted"),
    manyEvents(
      "api/comment_actions.go#commentActionAs",
      "the version that applies the suggestion to A's spec"
    )
  ),
  "suggestion.rejected": hook(
    "suggestion.rejected",
    "subject",
    ofComment("suggestion.rejected"),
    needsRow("api/comment_actions.go#commentActionAs", "a suggestion on A's spec")
  ),
  "thread.follower_added": hook(
    "thread.follower_added",
    "subject",
    ofA("thread.follower_added"),
    needsRow(
      "api/thread_followers.go#changeThreadFollower",
      "a session that does not yet follow the thread"
    )
  ),
  "thread.follower_removed": hook(
    "thread.follower_removed",
    "subject",
    ofA("thread.follower_removed"),
    needsRow("api/thread_followers.go#changeThreadFollower", "a session that follows the thread")
  ),
  "user_agent_state.updated": write(
    "user_agent_state.updated",
    "putAgentState",
    async (api, context) => {
      const reader = AS_READER(context);
      const held = (await api.getAgentStates(reader))[context.otherSession];
      return api.putAgentState(
        context.otherSession,
        { pinned: typeof held?.pinned_at !== "string" },
        reader
      );
    },
    "the reader's pin of a second listed session, set to the other of the pin that getAgentStates reads first, as the reader, writes one event (api/state.go#userAgentStateEvent)"
  ),
  "user_state.updated": write(
    "user_state.updated",
    "putIssueState",
    async (api, context) => {
      const reader = AS_READER(context);
      const held = (await api.getMyState(reader.login))[context.secondIssue];
      return api.putIssueState(context.secondIssue, { pinned: held?.pinned !== true }, reader);
    },
    "the reader's pin of B, set to the other of the pin that getMyState reads first, as the reader, writes one event (api/state.go#writeUserIssueStateIn) whose changed names the pin"
  ),
  "user_thread_state.updated": hook(
    "user_thread_state.updated",
    "subject",
    ofA("user_thread_state.updated"),
    "its write (api/inbox_read.go#markInboxReadThreads) marks only threads the reader holds unread, and the shape seeds no thread that waits unread on the reader, so the write could make no event"
  ),
};

/** Makes the one event of class `type` in `context`: its product write, or the hook's publish. */
export async function makeClassEvent<T extends EventType>(
  api: TabWorkApi,
  type: T,
  context: ClassContext
): Promise<void> {
  const source: ClassSource<T> = TAB_WORK_CLASSES[type];
  if (source.source === "write") {
    await source.write(api, context);
    return;
  }
  await api.publishTestEvent(type, hookOwner(source.owner, context), source.payload(context));
}

/** The call a class's line names: its `e2e/api.ts` helper, or the hook and its owner. */
export function classCall(type: EventType): string {
  const source = TAB_WORK_CLASSES[type];
  return source.source === "write" ? source.helper : `publishTestEvent(${type}, ${source.owner})`;
}
