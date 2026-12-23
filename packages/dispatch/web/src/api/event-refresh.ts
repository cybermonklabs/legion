import { ISSUE_KEY_PATTERN } from "@legion/contracts/dispatch-block-ref";
import { isIdPrefix } from "@legion/contracts/dispatch-text-rules";
import { PROJECT_KEY_PATTERN } from "@legion/contracts/dispatch-tools-constants";
import type { QueryClient } from "@tanstack/react-query";

import { askProject } from "../features/inbox/list-row";
import { routeItem } from "../features/refs/block-reference";
import { buildDispatchReference, parseNodeReference } from "../features/refs/routes";
import { issueProject } from "../lib/issue-key";
import { isArtifactDeleted } from "./client";
import { pageReadRefreshTargets } from "./page-read-refresh";
import {
  agentCommentsQuery,
  architectureSourcesQuery,
  inboxQuery,
  inboxThreadsKey,
  myAsksKey,
  myRepliesKey,
  projectArchitectureSourcesQuery,
  projectDefaultAssigneesQuery,
  projectsQuery,
  userAgentStateQuery,
  userStateQuery,
} from "./queries";
import { answeredNotFound, type RefreshCheck, type RefreshTarget } from "./query-refresh";
import type {
  AgentCommentRow,
  ArchitectureTree,
  ArchitectureTreeComponent,
  ArchitectureTreeIssueRef,
  Artifact,
  Ask,
  AskRead,
  ChangedReference,
  DispatchEvent,
  DocumentReferenceSummary,
  EventType,
  GraphEdge,
  GraphReferences,
  InboxRow,
  IssueDetails,
  IssueReferenceSummary,
  IssueReferencesAnswer,
  IssueSummary,
  MyRepliesResponse,
  MyReplyRow,
  ReferenceQuestions,
} from "./types";
import { isViewer } from "./write-events";

/**
 * Which cached reads one event of the feed can change, and nothing else: `eventRefreshTargets`
 * for an event this build reads, `unknownEventTargets` for one it cannot, and
 * `api/query-refresh.ts` decides when each read is fetched. Query keys are the literal arrays
 * their readers use (the reference reads' builders live in `features/refs/reference-target.ts`;
 * `__tests__/event-feed.test.ts` holds the two in step).
 *
 * The server says what a write moved where a rule needs it: `changed` and `ancestors` on
 * `issue.created|updated|closed`, `thread_logins` on the writes that can move someone's Replies
 * count, `changed` on `user_state.updated`. An event without the field - written before it
 * existed, or by an older server mid-rollout - falls back to what any value could have moved.
 */

const inboxKey = inboxQuery().queryKey;
const projectsKey = projectsQuery().queryKey;
const pinnedKey = ["issues", "pinned"] as const;

/** The reader's ask counts (`myAsksKey`): the asks waiting on them over the whole Inbox and over
 *  one project, and each session's counts. They hold no row, so no test of cached rows decides
 *  them (`inboxRowsOf`, `inboxRowsDecidedByDefault`), and each rule below that can move one of
 *  them refreshes the whole prefix: an ask event, a reply in an ask's thread, a review of an
 *  approval request, a decision block's repair, an issue's close or reopen, an assignee or a
 *  project default moved from or to the viewer, the viewer's snooze, and an issue event of a type
 *  no branch routes. */
const ASK_COUNTS: RefreshTarget = { queryKey: myAsksKey };

/** The Inbox and the reader's ask counts, pushed together, in this order, for document events
 *  that move Inbox rows, a project-default move that moves the viewer's threads, the viewer's
 *  snooze, a decision block's repair or invalidation, a reply in an ask's issue thread, and an
 *  issue event no branch routes. The ask and review rules push `ASK_COUNTS` beside their own
 *  Inbox target (`inboxRowsOf(key)` or `{ queryKey: inboxKey }`), not this pair. */
const INBOX_AND_ASK_COUNTS: readonly RefreshTarget[] = [{ queryKey: inboxKey }, ASK_COUNTS];

/** An id as Dispatch stores it and every read of it writes it, a post's or a document's: a uuid,
 *  canonical and in lower case. */
const STORED_ID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/;

/** A field of JSON this build reads without its type; undefined on anything but an object. */
function field(value: unknown, key: string): unknown {
  return typeof value === "object" && value !== null ? Reflect.get(value, key) : undefined;
}

/**
 * The reads an event this build cannot read changes, as far as the ids its JSON carries say:
 * every read whose key names its issue or document, the backlink panels whose node is in either,
 * and the reads keyed by their own id whose answer belongs to the issue (a question map's, where a
 * read the page holds lists its document as the issue's) or, when the event names a document, sits
 * in that document. An event naming only a project reaches the reads keyed by the project alone
 * and the project's own. An event naming none reaches nothing.
 */
export function unknownEventTargets(raw: unknown): RefreshTarget[] {
  const payload = field(raw, "payload");
  const issue = [field(raw, "issue_key"), field(payload, "issue_key"), field(payload, "key")].find(
    (value): value is string => typeof value === "string" && ISSUE_KEY_PATTERN.test(value)
  );
  const document = [
    field(raw, "artifact_id"),
    field(payload, "artifact_id"),
    field(field(payload, "artifact"), "id"),
    field(field(payload, "block_artifact"), "id"),
    field(field(payload, "anchor"), "artifact_id"),
  ].find((value): value is string => typeof value === "string" && STORED_ID.test(value));
  const content =
    document !== undefined
      ? documentContentTargets(document)
      : issue !== undefined
        ? issueContentTargets(issue)
        : undefined;
  if (content === undefined) {
    const project = [field(raw, "project"), field(payload, "project")].find(
      (value): value is string => typeof value === "string" && PROJECT_KEY_PATTERN.test(value)
    );
    // A key that names something in the project after it - a document's slug, a search's text, a
    // board's missing parents - reads issues or documents the project id does not name.
    return project === undefined
      ? []
      : [
          {
            queryKey: [],
            when: (_data, { queryKey }) =>
              queryKey[1] === project && (queryKey.length === 2 || queryKey[0] === "project"),
          },
        ];
  }
  return [
    {
      queryKey: [],
      when: (_data, query) =>
        query.queryKey.slice(1).some((part) => keyPartNames(part, issue, document)),
    },
    referencePanels(
      ({ node }) =>
        (issue !== undefined && node.issue_key === issue) ||
        (document !== undefined &&
          ((node.kind === "artifact" && node.id === document) ||
            (node.parent?.kind === "artifact" && node.parent.id === document)))
    ),
    ...content,
  ];
}

/**
 * Whether a part of a query key, after its family, names `issue` or `document`: the id itself, an
 * address `parseNodeReference` reads as the issue or as something of it, or a list or an object
 * holding such a part (`["reference-targets", <addresses>]`, `[...myRepliesKey, { issue }]`). A
 * project document's address names it by its slug, which the event does not carry, so a document
 * is named here by its id alone.
 */
function keyPartNames(
  part: unknown,
  issue: string | undefined,
  document: string | undefined
): boolean {
  if (typeof part === "string") {
    if (part === issue || part === document) return true;
    const route = issue === undefined ? undefined : parseNodeReference(part);
    return route !== undefined && "key" in route && route.key === issue;
  }
  return (
    typeof part === "object" &&
    part !== null &&
    Object.values(part).some((each) => keyPartNames(each, issue, document))
  );
}

/**
 * The reads keyed by their own id whose answer belongs to `issue`: its asks, ask threads and
 * comments, its documents, and the question maps of the documents the cache lists for it
 * (`cachedIssueDocumentIds`), since a map answers its document's id and not the issue's key.
 */
function issueContentTargets(issue: string): RefreshTarget[] {
  const ownedBy = (data: unknown) => field(data, "issue_key") === issue;
  return contentTargets(ownedBy, ownedBy, (data, _query, client) => {
    const id = field(data, "document");
    return typeof id === "string" && cachedIssueDocumentIds(issue, client).includes(id);
  });
}

/**
 * The same families' reads that sit in `document`. An issue's ask or comment names no owning
 * document (`asks_one_owner`, `comments_one_owner` in the server's
 * store/migrations/0009_project_artifacts.up.sql): its anchor, its block's document or the
 * documents it asks approval of tie it to one.
 */
function documentContentTargets(document: string): RefreshTarget[] {
  const inDocument = (row: unknown) => {
    const approval = field(row, "approval");
    return [
      field(row, "artifact_id"),
      field(field(row, "anchor"), "artifact_id"),
      field(field(row, "block_artifact"), "id"),
      field(approval, "artifact_id"),
      ...rowsOf(field(approval, "documents")).map((each) => field(each, "artifact_id")),
    ].includes(document);
  };
  return contentTargets(
    inDocument,
    (data) => field(data, "id") === document,
    (data) => field(data, "document") === document
  );
}

/** The reads keyed by their own id, each reached when its answer passes the test for its kind: a
 *  row's (`ask`, `ask-thread`, `comment`), a document's, and a question map's. */
function contentTargets(
  row: (row: unknown) => boolean,
  document: RefreshCheck,
  map: RefreshCheck
): RefreshTarget[] {
  return [
    { queryKey: ["ask"], when: (data) => row(field(data, "ask")) },
    { queryKey: ["ask-thread"], when: (data) => row(field(data, "ask")) },
    { queryKey: ["comment"], when: (data) => row(field(data, "comment")) },
    { queryKey: ["artifact"], when: document },
    { queryKey: ["artifact-ref"], when: document },
    { queryKey: ["doc-summary"], when: document },
    { queryKey: QUESTION_MAPS, when: map },
  ];
}

/** The ids of `issue`'s documents the cache holds, from each read that lists them: its summary,
 *  its details and its documents list. A document none of these lists is not known here. */
function cachedIssueDocumentIds(issue: string, client: QueryClient | undefined): string[] {
  return [
    ...(client?.getQueryData<IssueReferenceSummary>(["issue-summary", issue])?.documents ?? []),
    ...(client?.getQueryData<IssueDetails>(["issue", issue])?.artifacts ?? []),
    ...(client?.getQueryData<Artifact[]>(["artifacts", issue]) ?? []),
  ].map((document) => document.id);
}

/** One untyped-payload read for the fields the rules take off an event. */
function payloadValue(event: DispatchEvent, key: string): unknown {
  return field(event.payload, key);
}

function payloadString(event: DispatchEvent, key: string): string | undefined {
  const value = payloadValue(event, key);
  return typeof value === "string" ? value : undefined;
}

/** A list field the server writes, or undefined on an event written before it existed. */
function payloadStrings(event: DispatchEvent, key: string): readonly string[] | undefined {
  const value = payloadValue(event, key);
  return Array.isArray(value)
    ? value.filter((item): item is string => typeof item === "string")
    : undefined;
}

/** The items of the payload's `key` list; none where it holds no list. */
function payloadArray(event: DispatchEvent, key: string): readonly unknown[] {
  const value = payloadValue(event, key);
  return Array.isArray(value) ? value : [];
}

/** A list read's rows, as the reader that holds the query wrote them; none for a query with no
 *  list (an error, or not loaded), or a read of another shape. The caller names the rows' type
 *  (`Row`): a cached answer is the one its own read returned. */
export function rowsOf<Row>(data: unknown): readonly Row[] {
  return Array.isArray(data) ? (data as Row[]) : [];
}

/** The sidebar's pinned list, when it holds `key`: an issue the viewer has not pinned shows in no
 *  row of it. */
function pinnedRow(key: string): RefreshTarget {
  return {
    exact: true,
    queryKey: pinnedKey,
    when: (data) => rowsOf<IssueSummary>(data).some((issue) => issue.key === key),
  };
}

/**
 * The issue summary read behind every reference to `key`: the title and status a link to the
 * issue shows, the name and version of each of its documents, and the one read that says
 * whether a key a body writes bare names an issue at all (`useTextReferences`).
 *
 * A 404 is that last answer - no issue holds the key - and it is final: a key-shaped word a body
 * writes (`UTF-8`, a key of another workspace) names no issue until someone creates one, so an
 * update, a close or a document version asks nothing about it, where each would otherwise cost
 * one request per such word on screen. `issue.created` asks whatever the last answer was, and so
 * does the whole-cache refresh the stream's reconnect runs (`refreshQueries` with no targets).
 */
function issueSummaryOf(key: string, event: DispatchEvent): RefreshTarget {
  const target = { exact: true, queryKey: ["issue-summary", key] } as const;
  return event.type === "issue.created"
    ? target
    : { ...target, when: (_data, query) => !answeredNotFound(query) };
}

/** The Inbox read (`inboxQuery`), when it holds a row of issue `key`'s open asks that `matches`
 *  passes, where a test is given. */
function inboxRowsOf(key: string, matches?: (row: InboxRow) => boolean): RefreshTarget {
  return {
    queryKey: inboxKey,
    when: (data) =>
      rowsOf<InboxRow>(data).some((row) => row.issue_key === key && (matches?.(row) ?? true)),
  };
}

/** Every Inbox read that holds the row of ask `id`. */
function inboxRowOfAsk(id: string): RefreshTarget {
  return {
    queryKey: inboxKey,
    when: (data) => rowsOf<InboxRow>(data).some((row) => row.id === id),
  };
}

/** Whether an ask is an open question without an explicit recipient: the person it waits on is its
 *  issue's assignee, or its project's default while nobody holds the issue or the ask is on a
 *  project document (`coalesce(a.asked_of, i.assignee, p.default_assignee)`), so an assignee move
 *  or a default move changes it. An answered or closed ask's card names nobody it waits on
 *  (`AskBody`'s turn line, which `askTurnHolder` draws for an open ask alone), so neither move
 *  changes what a read of it shows. Every target below that tests a read for a question one of
 *  those moves carries tests it with this. */
function openWithoutExplicitRecipient(ask: Pick<Ask, "asked_of" | "state">): boolean {
  return ask.state === "open" && ask.asked_of === null;
}

/** Every Inbox read that holds an open ask of `project` whose person that project's default
 *  decides: the last step of `coalesce(a.asked_of, i.assignee, p.default_assignee)`, so an ask
 *  without an explicit recipient, on an issue nobody holds or on a project document. The Inbox read names no
 *  assignee (`inboxQuery`), so a reader's list holds every open ask she can see with the person
 *  the server resolved for it (`waiting_on_person`), whoever that is, and the assignee filter and
 *  the Asked-of badge read that field: moving the default moves it in every list holding such a
 *  row, not only in the two the event names. An issue row that does not say who holds its issue
 *  is counted as one nobody holds. */
function inboxRowsDecidedByDefault(project: string): RefreshTarget {
  return {
    queryKey: inboxKey,
    when: (data) =>
      rowsOf<InboxRow>(data).some(
        (row) =>
          openWithoutExplicitRecipient(row) &&
          askProject(row) === project &&
          (row.issue_key === null || (row.issue?.assignee ?? null) === null)
      ),
  };
}

/** Every ask list of an issue of `project` that holds an open question without an explicit recipient
 *  (`openWithoutExplicitRecipient`): the issue's (`["asks", key]`, which the margin and a document's ask
 *  blocks read) and the Conversation tab's (`["asks", key, "thread"]`, beneath it). Each row
 *  carries the person the server resolved for it (`waiting_on_person`), which the Asked-of badge
 *  on the issue's page reads, so a default move changes it for every such question on an issue
 *  nobody holds. An issue key's project is the part before its first hyphen (`issueProject`).
 *  The rows do not say who holds their issue, so the list of an issue a person holds reads again
 *  too, which answers the same rows. */
function issueAskListsDecidedByDefault(project: string): RefreshTarget {
  return {
    queryKey: ["asks"],
    when: (data, query) => {
      const key = query.queryKey[1];
      return (
        typeof key === "string" &&
        issueProject(key) === project &&
        rowsOf<Ask>(data).some(openWithoutExplicitRecipient)
      );
    },
  };
}

/** Every project document's ask list (`["artifact", id, "asks"]`, which the document's page reads
 *  its ask blocks and its margin's cards from) that holds an open question without an explicit
 *  recipient (`openWithoutExplicitRecipient`): that question waits on the project's default.
 *  A document of an issue reads its issue's list instead (`ProofDocument`).
 *  Of any project, since the cache cannot tell which: the key names the document by id alone, a
 *  row names its project only for an anchored ask (`anchor_artifact`), and the document's own
 *  read, which carries it, is another query, which a test of this one cannot see. A list of
 *  another project's document reads again and answers the same rows. */
const DOCUMENT_ASK_LISTS_DECIDED_BY_DEFAULT: RefreshTarget = {
  queryKey: ["artifact"],
  when: (data, query) =>
    query.queryKey.length === 3 &&
    query.queryKey[2] === "asks" &&
    rowsOf<Ask>(data).some(openWithoutExplicitRecipient),
};

/** Every document's live text (`["artifact", id, "text"]`) that holds a copy of an ask on another
 *  document: an entry of its `asks` naming the source (`copied_from`), or, from a Dispatch of the
 *  release before, which sends no `asks`, a `copied_from` on an ask block's opening line. A
 *  project document's page reads a copy's source from that text (`liveAskOf`), since no route
 *  lists a project's asks, and an answer, a resolution or a reopening of the source changes no
 *  byte of the copy's document, so no event of that document refreshes it. Of any document, since
 *  the key names the document by id alone; a text that holds no copy is not read again. */
const LIVE_TEXTS_RENDERING_COPIES: RefreshTarget = {
  queryKey: ["artifact"],
  when: (data, query) => {
    if (query.queryKey.length !== 3 || query.queryKey[2] !== "text") return false;
    if (typeof data !== "object" || data === null) return false;
    if ("asks" in data && Array.isArray(data.asks)) {
      return data.asks.some(
        (entry: unknown) =>
          typeof entry === "object" &&
          entry !== null &&
          "copied_from" in entry &&
          typeof entry.copied_from === "string"
      );
    }
    // kept for one release: release-before-text
    return (
      "markdown" in data &&
      typeof data.markdown === "string" &&
      data.markdown.includes("copied_from=")
    );
  },
};

/** The project the ask of a cached thread names, or undefined when it names none: its issue's
 *  (`issueProject`), else the project of the document an anchored ask or an approval request sits
 *  on. A block ask on a project document names its document by id alone (`block_artifact`). */
function threadAskProject(ask: AskRead["ask"]): string | undefined {
  if (ask.issue_key !== null) return issueProject(ask.issue_key);
  return ask.anchor_artifact?.project ?? ask.approval_artifact?.project;
}

/** Every cached ask thread (`["ask-thread", id]`, from which the Inbox's Reply-thread card draws
 *  its question's Asked-of badge, and which never goes stale on its own) whose question of
 *  `project` is open without an explicit recipient (`openWithoutExplicitRecipient`). The thread does not say who
 *  holds its issue, so the thread of an issue a person holds reads again too, which answers the
 *  same badge. A thread whose ask names no project (`threadAskProject`) reads again whichever
 *  project's it is: its project is in the document's own read, another query, which a test of
 *  this one cannot see. A thread holding no ask (an error, never fetched) draws no badge. */
function askThreadsDecidedByDefault(project: string): RefreshTarget {
  return {
    queryKey: ["ask-thread"],
    when: (data) => {
      const ask = (data as AskRead | undefined)?.ask;
      if (ask === undefined || !openWithoutExplicitRecipient(ask)) return false;
      const named = threadAskProject(ask);
      return named === undefined || named === project;
    },
  };
}

/** Every cached ask thread (`["ask-thread", id]`, the Reply-thread card's) whose question is on
 *  issue `key` and is open without an explicit recipient (`openWithoutExplicitRecipient`): the issue's assignee is
 *  the person it waits on, so moving the assignee changes its Asked-of badge. */
function askThreadsDecidedByAssignee(key: string): RefreshTarget {
  return {
    queryKey: ["ask-thread"],
    when: (data) => {
      const ask = (data as AskRead | undefined)?.ask;
      return ask !== undefined && ask.issue_key === key && openWithoutExplicitRecipient(ask);
    },
  };
}

/** Match the Inbox's unpaged thread read and the Dismissed view's cached pages independently. */
function inboxThreadRowsWhere(matches: (row: MyReplyRow) => boolean): RefreshTarget {
  return {
    queryKey: inboxThreadsKey,
    when: (data) => {
      const read = data as { pages?: readonly MyRepliesResponse[]; rows?: unknown } | undefined;
      return Array.isArray(read?.pages)
        ? read.pages.some((page) => rowsOf<MyReplyRow>(page.rows).some(matches))
        : rowsOf<MyReplyRow>(read?.rows).some(matches);
    },
  };
}

/** The Inbox's own thread reads (`inboxThreadsQuery` and `dismissedThreadsQuery`, so both the
 *  Inbox and Done), when one of their rows is a thread on issue `key`: a Reply row
 *  shows its issue's title and priority, and whether it is listed at all turns on who waits on
 *  the ask (`myRepliesOwner` in the server's replies.go leaves out an open ask on an open issue
 *  that waits on the reader, which the Inbox lists under Waiting on you instead), which an
 *  assignee move changes for every ask without an explicit recipient. Built like
 *  `inboxRowsOf`: it needs no field of the event's, so an older server's event reaches it too. */
function inboxThreadRowsOf(key: string, matches?: (row: MyReplyRow) => boolean): RefreshTarget {
  return inboxThreadRowsWhere(
    (row) => row.kind !== "agent" && row.issue?.key === key && (matches?.(row) ?? true)
  );
}

/** Whether a request or review can move the approval gate of its owning issue. */
function movesApprovalGate(event: DispatchEvent): boolean {
  switch (event.type) {
    case "artifact.approved":
    case "artifact.changes_requested":
      return true;
    case "ask.opened":
    case "ask.edited":
    case "ask.resolved":
      return payloadString(event, "kind") === "approval";
    default:
      return false;
  }
}

/** A version can move only a gate that names its document, or that has a line with no document.
 *  A row read before its gate's document existed holds such a line, and a later version of that
 *  document can change the approval the row shows: a new version makes an approval stale. That
 *  version's id matches no line, so the row is refreshed. The document's first version comes as
 *  `artifact.created`, which refreshes no Inbox read. A row with no gate shows no approval. */
function gateMayUse(artifactId: string) {
  return ({ approval_gate }: Pick<InboxRow, "approval_gate">): boolean =>
    approval_gate?.some((line) => line.artifact_id == null || line.artifact_id === artifactId) ===
    true;
}

/** The Architecture page's tree of `project`, when it lists issue `key`: in a component's work
 *  list, which shows the issue's title, status, priority, parent, links and `updated_at`, or among
 *  the unassigned, the not-architectural and the retired links, which show its title and status. */
function architectureListing(project: string, key: string): RefreshTarget {
  const lists = (rows: unknown) =>
    rowsOf<ArchitectureTreeIssueRef>(rows).some((issue) => issue.key === key);
  return {
    exact: true,
    queryKey: ["architecture", project],
    when: (data) => {
      const tree = data as Partial<ArchitectureTree> | undefined;
      return (
        rowsOf<ArchitectureTreeComponent>(tree?.components).some((component) =>
          lists(component.issues)
        ) ||
        lists(tree?.unassigned) ||
        lists(tree?.not_architectural) ||
        lists(tree?.retired_links)
      );
    },
  };
}

/** Every backlink panel (`ReferencedBy`'s `["references", "to", ref]`) whose read `matches`. */
function referencePanels(matches: (references: GraphReferences) => boolean): RefreshTarget {
  return {
    queryKey: ["references", "to"],
    when: (data) => data !== undefined && matches(data as GraphReferences),
  };
}

/** The backlink panel of exactly one reference, as `ReferencedBy` keys it. */
function referencePanel(reference: string): RefreshTarget {
  return { exact: true, queryKey: ["references", "to", reference] };
}

// The document an ask or comment event touches: a block ask names the document that holds its
// block, an anchored ask or comment names the document its mark lives in, and an ask or comment
// with neither touches no document at all.
function eventDocument(event: DispatchEvent): string | undefined {
  switch (event.type) {
    case "ask.opened":
    case "ask.edited":
    case "ask.handed_back":
    case "ask.answered":
    case "ask.resolved":
    case "ask.anchor_refreshed":
      return event.payload.block_artifact?.id ?? event.payload.anchor?.artifact_id;
    case "comment.created":
    case "comment.delivery":
    case "comment.answered":
    case "comment.resolved":
    case "comment.reopened":
    case "comment.edited":
    case "comment.deleted":
    case "comment.anchor_refreshed":
    case "suggestion.accepted":
    case "suggestion.rejected":
      return "anchor" in event.payload ? event.payload.anchor?.artifact_id : undefined;
    default:
      return undefined;
  }
}

// Follower events carry the ask under `ask_id`; every other ask event is the ask itself and
// carries its `id`. Both refresh the ask's read (a reference to it, an ask page) and its thread,
// which lists followers.
function appendAskReads(targets: RefreshTarget[], event: DispatchEvent): void {
  const id =
    event.type === "ask.follower_added" || event.type === "ask.follower_removed"
      ? payloadString(event, "ask_id")
      : payloadString(event, "id");
  if (id !== undefined) {
    targets.push({ queryKey: ["ask", id] }, { queryKey: ["ask-thread", id] });
  }
}

// A comment event names the comment (a delivery receipt, a take and a withdrawal as
// `comment_id`), the root it replies to, whose read carries its replies, and the ask whose thread
// holds it. An edit rewrites the comment's blocks, so every read of one of them; a reply that
// names a block moves that block's read, which lists the reply.
function appendCommentReads(targets: RefreshTarget[], event: DispatchEvent): void {
  const id =
    event.type === "comment.delivery" ||
    event.type === "comment.accepted" ||
    event.type === "comment.withdrawn"
      ? event.payload.comment_id
      : payloadString(event, "id");
  if (id !== undefined) {
    targets.push({ queryKey: ["comment", id] });
    if (event.type === "comment.edited" || event.type === "comment.deleted") {
      targets.push(itemBlockReads("comment", id));
    }
  }
  const root = payloadString(event, "reply_to");
  if (root !== undefined) {
    targets.push({ queryKey: ["comment", root] });
  }
  const askID = payloadString(event, "ask_id");
  if (askID !== undefined) {
    targets.push({ queryKey: ["ask", askID] }, { queryKey: ["ask-thread", askID] });
  }
  appendRepliedBlock(targets, event);
}

/**
 * The Agents page's conversations a comment event moves: the Agents page lists under a session
 * each post of its direct conversation (`direct_session_id`), each comment that mentions it, and
 * each comment one of whose attempts reached it, so the event refreshes the conversation of each
 * session it names in those: its direct session, each session it mentions, and the target and
 * session of the attempt a receipt, a take or a withdrawal is about. A withdrawal also looks for
 * the post in every other cached conversation (`appendWithdrawalConversations`).
 */
function appendCommentConversations(targets: RefreshTarget[], event: DispatchEvent): void {
  const direct = payloadString(event, "direct_session_id");
  if (direct !== undefined) appendAgentConversation(targets, `session:${direct}`);
  if (event.type === "comment.withdrawn") {
    appendWithdrawalConversations(targets, event.payload.session_id, event.payload.comment_id);
  }
  if (event.type === "comment.accepted") {
    appendAgentConversation(targets, `session:${event.payload.session_id}`);
  }
  if (event.type === "comment.delivery") {
    appendAgentConversation(targets, event.payload.target);
    if (event.payload.session_id !== null) {
      appendAgentConversation(targets, `session:${event.payload.session_id}`);
    }
  }
  for (const mention of payloadArray(event, "mentions")) {
    const target = field(mention, "target");
    if (typeof target === "string") appendAgentConversation(targets, target);
  }
}

/**
 * Every read of a block of comment or issue message `id` (`blockQuery`, which each link to the
 * block and its own panel share, pinned or not), found by its node, `<kind>/<id>#<block id>`.
 * The node carries the block's text, which the read keeps until an event refreshes it
 * (`staleTime: Infinity`), and the server names no block of a post in `references_changed`: the
 * post's own edit does, and its delete, which re-indexes the post with an empty body. A message
 * has both since the post corrections gave it them.
 */
function itemBlockReads(kind: "comment" | "message", id: string): RefreshTarget {
  const prefix = `${kind}/${id}#`;
  return referencePanels(({ node }) => node.kind === "block" && node.id.startsWith(prefix));
}

/**
 * Every graph read keyed by the address `document` of a document: its Referenced by panel
 * (`["references", "to", <document>]`), the read of its parts (`[…, "part_of"]`), and each read of
 * one of its blocks (`blockQuery`, `["references", "to", "<document>#b-<block>[@vN]"]`, pinned or
 * not), matched by the address in the query key rather than by its answer data. A delete marks
 * the document's node and leaves out every edge at one of its blocks, and a block read made while
 * its document was deleted answered `410 ARTIFACT_DELETED` and holds no data, so matching by the
 * key reaches both live reads on a delete and failed reads on a restore, while leaving another
 * document's, a comment's or a message's alone (a comment on a project document has `/comment/`
 * between the document address and `#b-`).
 */
function documentAddressReads(document: string): RefreshTarget {
  const blocks = `${document}#b-`;
  return {
    queryKey: ["references", "to"],
    when: (_data, query) => {
      const reference = query.queryKey[2];
      return (
        typeof reference === "string" && (reference === document || reference.startsWith(blocks))
      );
    },
  };
}

/**
 * Every graph read whose answer holds the document `id`, whatever it is keyed by: a Referenced by
 * read (`referencesQuery`, `blockQuery`) whose node, or the other end of one of whose edges, is the
 * document or a block of it, and an issue's references read (the Artifacts tab's
 * `["issue", <key>, "references"]`) whose links, linked-from rows or members hold the document. The
 * document's node in each carries the delete's mark (`ReferencedBy` draws it on a row), and an edge
 * at one of its blocks is left out while it is deleted, so a delete and a restore change each such
 * answer. The match is on the answer, so a read that holds no data is not reached here, and nor
 * is a read whose only edge or row at the document was at one of its blocks, which the answer left
 * out while the document was deleted: the document's own reads are reached by their key
 * (`documentAddressReads`), an issue document's own issue's references read by its key, and on a
 * restore every graph read that can list such an edge or row (`RESTORED_GRAPH_READS`).
 */
function readsHoldingDocument(id: string): RefreshTarget[] {
  const isDocument = (node: Pick<GraphEdge["node"], "id" | "kind" | "parent">) =>
    (node.kind === "artifact" && node.id === id) ||
    (node.kind === "block" && node.parent?.kind === "artifact" && node.parent.id === id);
  return [
    referencePanels(
      ({ edges, node }) => isDocument(node) || (edges ?? []).some((edge) => isDocument(edge.node))
    ),
    {
      queryKey: ["issue"],
      when: (data, query) => {
        if (query.queryKey.length !== 3 || query.queryKey[2] !== "references") {
          return false;
        }
        const answer = data as IssueReferencesAnswer | undefined;
        return (
          (answer?.members ?? []).some((member) => member.artifact.id === id) ||
          [...(answer?.links ?? []), ...(answer?.linked_from ?? [])].some((row) =>
            isDocument(row.node)
          )
        );
      },
    },
  ];
}

/**
 * Every graph read that can list an edge or a row at a block of a document, whatever it holds:
 * each Referenced by read and block read (`["references", "to", …]`) and each issue's references
 * read (`["issue", <key>, "references"]`). It is what a document's restore reads again. The delete
 * left every edge and row at one of the document's blocks out of every answer, so a read whose
 * only edge or row at the document was at one of its blocks holds nothing that names it, and the
 * page cannot tell which reads the restore gives such an edge or row back to. A restore is rare,
 * so the cost is one read of each of these the page has open, and a stale mark on each it holds
 * closed, which reads it again when it is drawn (`refreshQueries`).
 */
const RESTORED_GRAPH_READS: readonly RefreshTarget[] = [
  { queryKey: ["references", "to"] },
  {
    queryKey: ["issue"],
    when: (_data, query) => query.queryKey.length === 3 && query.queryKey[2] === "references",
  },
];

/** The read of the block of a comment or message a reply names (`reply_block`, its node id),
 *  which lists the reply under the block. */
function appendRepliedBlock(targets: RefreshTarget[], event: DispatchEvent): void {
  const replied = payloadValue(event, "reply_block");
  const node = field(replied, "node");
  if (typeof node === "string") {
    targets.push(referencePanels((read) => read.node.kind === "block" && read.node.id === node));
  }
}

/** The signed-in person's answers read (`myAnswersQuery`), Done's second read, lists every answer
 *  and every reply on an ask, with each ask's question, state and who it waits on now, and Done
 *  prints each reply's body with its edit and delete marks and each answer's reason from the
 *  ask's state. So the events that write an answer or a reply refresh it, as do the edit and the
 *  delete of a reply on an ask, and so do the events that move an ask's state or its question -
 *  its resolution, its reopening, its edit - or who it waits on - a hand-on, a hand-back. A
 *  project's new default assignee and an issue's new assignee refresh it from their own branches
 *  (`ownerTargets`'s default-assignee branch, `issueWriteTargets`). The query exists only while
 *  Done is open. */
function appendMyAnswers(targets: RefreshTarget[], event: DispatchEvent): void {
  if (
    event.type === "ask.answered" ||
    event.type === "ask.resolved" ||
    event.type === "ask.opened" ||
    event.type === "ask.edited" ||
    event.type === "ask.asked_of" ||
    event.type === "ask.handed_back" ||
    ((event.type === "comment.created" ||
      event.type === "comment.edited" ||
      event.type === "comment.deleted") &&
      payloadString(event, "ask_id") !== undefined)
  ) {
    targets.push({ queryKey: ["me", "answers"] });
  }
}

/** A person's page (`["people", <login>, "nodes"]`) lists each comment its person wrote or was
 *  delivered, with the first line of its words and its edit and delete marks (INFRA-1523, R2 and
 *  R3). An edit or a delete of a comment refreshes every person's page, so a page that is open
 *  reads the new words: the cached correction (corrected-post.ts) writes the mark at once, but not
 *  the words, which an edit event can carry cut short. The query exists only while a person's page
 *  is open. */
function appendPersonPages(targets: RefreshTarget[], event: DispatchEvent): void {
  if (event.type === "comment.edited" || event.type === "comment.deleted") {
    targets.push({ queryKey: ["people"] });
  }
}

// An ask or comment that is written, re-anchored or edited in a document is an `anchored_to` edge
// into it, and one a project document owns an `owned_by` edge: that document's backlink panel
// lists both, each row showing the head of the item's text, which an edit moves and a comment's
// delete clears. A resolution, a reopen, an answer, a hand-back or a suggestion's verdict moves
// neither the edge nor its text.
function appendDocumentPanel(targets: RefreshTarget[], event: DispatchEvent): void {
  if (
    event.type !== "ask.opened" &&
    event.type !== "ask.edited" &&
    event.type !== "ask.anchor_refreshed" &&
    event.type !== "comment.created" &&
    event.type !== "comment.answered" &&
    event.type !== "comment.edited" &&
    event.type !== "comment.deleted" &&
    event.type !== "comment.anchor_refreshed"
  ) {
    return;
  }
  const documents = new Set([eventDocument(event), event.artifact_id ?? undefined]);
  for (const id of documents) {
    if (id !== undefined) {
      targets.push(referencePanels(({ node }) => node.kind === "artifact" && node.id === id));
    }
  }
}

// The ask lifecycle events, listed rather than matched on the `ask.` prefix so a new one falls
// to the default branch instead of silently routing here. A person's Rewrite starting or failing
// (`ask.rewriting`, `ask.rewrite_failed`) moves the `rewrite` every read of the ask carries, so an
// open card follows it; a Rewrite that is applied is the ask's `ask.edited`.
function isAskEvent(event: DispatchEvent): boolean {
  return (
    event.type === "ask.opened" ||
    event.type === "ask.anchor_refreshed" ||
    event.type === "ask.edited" ||
    event.type === "ask.handed_back" ||
    event.type === "ask.asked_of" ||
    event.type === "ask.answered" ||
    event.type === "ask.resolved" ||
    event.type === "ask.follower_added" ||
    event.type === "ask.follower_removed" ||
    event.type === "ask.rewriting" ||
    event.type === "ask.rewrite_failed"
  );
}

/** The ask events that open or close an ask: the sidebar's per-project open-ask counts and an
 *  issue's pinned row (`open_asks`) move with them. An edit, a hand-back, a hand-on to another
 *  person, an anchor refresh or a follower change moves neither: the ask stays open, and only
 *  whose list it sits in can change. A block event can open or retract a decision block's ask. */
function movesOpenAsks(event: DispatchEvent): boolean {
  return (
    event.type === "ask.opened" ||
    event.type === "ask.answered" ||
    event.type === "ask.resolved" ||
    event.type === "block.repaired" ||
    event.type === "block.invalid"
  );
}

// The events that change a comment thread: creation, deliveries, a session's take of an attempt
// and a stop's withdrawal of one, lifecycle, suggestion verdicts, and a cascaded anchor refresh
// (a document version orphaned or re-anchored it).
function isCommentLikeEvent(event: DispatchEvent): boolean {
  return (
    event.type === "comment.created" ||
    event.type === "comment.delivery" ||
    event.type === "comment.accepted" ||
    event.type === "comment.withdrawn" ||
    event.type === "comment.answered" ||
    event.type === "comment.resolved" ||
    event.type === "comment.reopened" ||
    event.type === "comment.edited" ||
    event.type === "comment.deleted" ||
    event.type === "comment.anchor_refreshed" ||
    event.type === "suggestion.accepted" ||
    event.type === "suggestion.rejected"
  );
}

/** What an Inbox row reads of an ask or comment event: every ask event moves its ask's row (a
 *  follower, a hand-back between sections, an edit), and a reply in an ask's thread moves its
 *  `last_reply` and `waiting_on`. A comment outside every ask thread, and every message, moves no
 *  row: both write paths file a reply under the ask at the head of its thread (`ask_id`), and a
 *  delivery receipt names that ask too. A citation of an ask moves its row's backlink count, which
 *  the targets the event names restore (`changedReferenceTargets`). */
function movesInboxRows(event: DispatchEvent): boolean {
  return (
    isAskEvent(event) ||
    (isCommentLikeEvent(event) && payloadString(event, "ask_id") !== undefined) ||
    event.type === "artifact.approved" ||
    event.type === "artifact.changes_requested" ||
    event.type === "block.repaired" ||
    event.type === "block.invalid"
  );
}

// The Agents page holds one conversation per session; `session:<id>` with an id after the prefix
// is the only target shape that names one. Every other target (a role, a name that never
// resolved) belongs to no conversation on that page.
function agentConversationKey(target: string | undefined): readonly unknown[] | undefined {
  if (target?.startsWith("session:") && target.length > "session:".length) {
    return agentCommentsQuery(target.slice("session:".length)).queryKey;
  }
  return undefined;
}

function appendAgentConversation(targets: RefreshTarget[], target: string | undefined): void {
  const queryKey = agentConversationKey(target);
  if (queryKey !== undefined) {
    targets.push({ queryKey });
  }
}

function appendWithdrawalConversations(
  targets: RefreshTarget[],
  sessionId: string,
  postId: string
): void {
  targets.push(
    { exact: true, queryKey: agentCommentsQuery(sessionId).queryKey },
    {
      queryKey: ["agents"],
      // A reply may be shown under a root posted to another session. The receipt names the post,
      // not the root, so look for it in the other cached conversations.
      when: (data, { queryKey }) => {
        const session = queryKey[1];
        if (
          queryKey.length !== 3 ||
          queryKey[2] !== "comments" ||
          typeof session !== "string" ||
          session === sessionId ||
          !Array.isArray(data)
        ) {
          return false;
        }
        const rows = data as readonly AgentCommentRow[];
        for (let index = 0; index < rows.length; index += 1) {
          const row = rows[index];
          if (row === undefined) continue;
          if (row.id === postId) return true;
          const { replies } = row;
          if (replies == null) continue;
          for (let replyIndex = 0; replyIndex < replies.length; replyIndex += 1) {
            const reply = replies[replyIndex];
            if (reply !== undefined && reply.id === postId) return true;
          }
        }
        return false;
      },
    }
  );
}

function isMessageEvent(event: DispatchEvent): boolean {
  return (
    event.type === "message.created" ||
    event.type === "message.delivery" ||
    event.type === "message.accepted" ||
    event.type === "message.withdrawn" ||
    event.type === "message.answered" ||
    event.type === "message.edited" ||
    event.type === "message.deleted"
  );
}

/** The comment reads a stored or a base process's message event moves, since every message is a
 *  comment with the same id: the read of the message's id (`message_id` on a receipt, a take and
 *  a withdrawal), the read of the message it answers, which carries its replies, and, for an edit
 *  or a delete, every read of its blocks under either kind's node. */
function appendMovedPostReads(targets: RefreshTarget[], event: DispatchEvent): void {
  const id = payloadString(event, "id") ?? payloadString(event, "message_id");
  if (id !== undefined) {
    targets.push({ queryKey: ["comment", id] });
    if (event.type === "message.edited" || event.type === "message.deleted") {
      targets.push(itemBlockReads("message", id), itemBlockReads("comment", id));
    }
  }
  const answered = payloadString(event, "in_reply_to");
  if (answered !== undefined) {
    targets.push({ queryKey: ["comment", answered] });
  }
}

/**
 * What an event of a direct conversation moves beside the session's own conversation, whether a
 * comment of this build or a message of the build before writes it: every recipient of a
 * broadcast holds a post of its own direct conversation, so every event that moves a broadcast's
 * recipient table arrives here. The open broadcast views are refreshed by key prefix rather than
 * by threading a broadcast id through the post, delivery and reply payloads; nothing else is
 * keyed under ["broadcast"], and the queries only exist while a broadcast page is mounted. A reply
 * in a direct conversation can be unread for its asker, and the count lives in the viewer's
 * per-agent state, which only an answer moves. The Inbox's Agent rows are the post that opens one
 * and the reply that makes it unread, and `thread_logins` names the root's author, whose row it
 * is.
 */
function directConversationTargets(
  event: DispatchEvent,
  viewer: string | undefined
): RefreshTarget[] {
  const targets: RefreshTarget[] = [{ queryKey: ["broadcast"] }];
  if (event.type === "message.answered" || event.type === "comment.answered") {
    targets.push({ queryKey: userAgentStateQuery().queryKey });
  }
  if (movesInboxThreads(event, viewer)) {
    targets.push({ queryKey: myRepliesKey });
  }
  return targets;
}

// The writes that fire a `user_threads` trigger - a comment, a session's reply to a mention
// (`comment.answered`), an issue message or a reply to one, an answer - and an ask opening
// (settlement restoring one) or being resolved, which decides whether the Inbox lists its thread
// instead. A resolution of a comment, a delivery or a claim moves no row.
//
// An edit or a delete of a comment or an issue message (`comment.edited`, `comment.deleted`,
// `message.edited`, `message.deleted`) moves no row either, but it changes what a row prints: a
// Reply row draws its thread's root (`subject`, with the root's edit time and its delete marks,
// `ThreadTitle`) and its newest reply (`reply.first_line`), so an Inbox that did not read its rows
// again would go on printing a post's old words after its edit, and a deleted post's words after
// its delete (R2 and R3 of dispatch://INFRA-1523). The correction's `thread_logins` decides whose
// rows read again, as a create's does, and every viewer's do where it carries none.
//
// A hand-on (`ask.asked_of`) is here for the same reason an assignee move is: the Inbox leaves
// out the Reply row of an open ask it already lists (`myRepliesOwner` in the server's
// replies.go, over `coalesce(a.asked_of, i.assignee, p.default_assignee)`), so handing the ask
// from one person to another makes that row appear for the person who gave it up and disappear
// for the person who took it. The event names both of them in its `thread_logins`, which is
// what decides whose list refreshes below.
//
// An issue-less `message.created` or `message.answered` is here for the Inbox's Agent rows: a
// one-off message to a session, and that session's reply to one.
//
// A project's default assignee (`settings.project_default_assignee.updated`) is here for the
// third step of the same expression: an open ask without an explicit recipient on an unassigned
// issue reaches that person (`coalesce(a.asked_of, i.assignee, p.default_assignee)`), and the
// Replies list leaves out an ask the Inbox already shows the reader, so moving the default moves
// those threads from one person's Reply rows into the other's. Its `thread_logins` names the
// previous default and the new one.
const INBOX_THREAD_WRITES: Partial<Record<EventType, true>> = {
  "comment.created": true,
  "comment.answered": true,
  "comment.edited": true,
  "comment.deleted": true,
  "message.created": true,
  "message.answered": true,
  "message.edited": true,
  "message.deleted": true,
  "ask.opened": true,
  "ask.answered": true,
  "ask.asked_of": true,
  "ask.resolved": true,
  "settings.project_default_assignee.updated": true,
};

/**
 * Whether the viewer's Inbox thread rows (`["me", "replies"]`: both states of the unpaged read,
 * the unread count and every owner's unread set) can have moved, or changed what they print (a
 * correction of a post a row draws): a write above, or an issue closing, reopening or being
 * reassigned. A reassignment, a hand-on (`ask.asked_of`, among the writes above) and a project's
 * default moving all move the same rows for the same reason: whom an open ask waits on is one
 * expression, `coalesce(a.asked_of, i.assignee, p.default_assignee)`, and the Reply rows leave out
 * an ask the Inbox already lists for the viewer (`myRepliesOwner` in the server's replies.go), so
 * moving that person moves the ask's thread into one person's Reply rows and out of the other's.
 *
 * A project-default write moves the person without touching the thread or naming an issue, so
 * it reads it for the two named people's whole Inbox as well, and every other reader's Inbox
 * tests the rows it holds (`inboxRowsDecidedByDefault`, from the project-default branch of
 * `ownerTargets`). An assignee write needs no such read: every reader's Inbox holds every open
 * ask of the issue, so the test against its rows (`inboxRowsOf`) finds each list it moves.
 *
 * `thread_logins` names whose rows the write moved or reprinted - for an issue-less message the
 * thread root's author, which is the person whose Agent row it is, for a hand-on the person it
 * moved from and the one it moved to, and for a project default the previous default and the new
 * one - so only theirs, and the writer's own, refresh. Without it every one of those writes
 * refreshes, except an `issue.updated` that says it moved neither status nor assignee: the server
 * names the logins on every status move, a close and a reopen among them, and on every assignee
 * move.
 *
 * The known limit: an older server mid-deploy writes no `thread_logins` on a reassignment, so a
 * Reply row that should appear here - an open ask on an issue assigned away from the viewer -
 * does not until the next list read. The conditional target beside this rule
 * (`inboxThreadRowsOf`) covers the other direction, where a listed row carries the issue's key.
 */
function movesInboxThreads(event: DispatchEvent, viewer: string | undefined): boolean {
  const issueWrite = event.type === "issue.closed" || event.type === "issue.updated";
  if (INBOX_THREAD_WRITES[event.type] !== true && !issueWrite) {
    return false;
  }
  if (event.type === "issue.updated" && payloadStrings(event, "thread_logins") === undefined) {
    const changes = issueChanges(event);
    return changes === undefined || changes.has("status") || changes.has("assignee");
  }
  return namesViewer(event, viewer);
}

/** Whether a write moved the viewer's rows by whom it names (`thread_logins`): it names them, or
 *  they wrote it. Every viewer's, where it names nobody (an event an older server wrote) or the
 *  viewer is not known yet. */
function namesViewer(event: DispatchEvent, viewer: string | undefined): boolean {
  const logins = payloadStrings(event, "thread_logins");
  if (logins === undefined || viewer === undefined) {
    return true;
  }
  return (
    logins.some((login) => isViewer(login, viewer)) ||
    (event.actor.kind === "user" && isViewer(event.actor.id, viewer))
  );
}

/** The fields an `issue.created|updated|closed` write moved, or undefined when the event does not
 *  say, in which case any of them may have. */
function issueChanges(event: DispatchEvent): ReadonlySet<string> | undefined {
  const changed = payloadStrings(event, "changed");
  return changed === undefined ? undefined : new Set(changed);
}

/**
 * Every event whose server path rewrites the issue's own reference edges: a document version,
 * upload or title correction, which moves the title every reference to the document shows; an
 * ask's creation or edit (a settled ask block among them), a comment or message body -
 * an answer's reply body is indexed like any other - an anchor refresh, a follower change, a child
 * link, and an issue write that moved a structural edge (its parent, its blockers, its components)
 * or the title every one of them shows as its excerpt.
 */
function changesReferenceGraph(event: DispatchEvent): boolean {
  switch (event.type) {
    case "artifact.created":
    case "artifact.renamed":
    case "artifact.version":
    case "ask.anchor_refreshed":
    case "ask.edited":
    case "ask.follower_added":
    case "ask.follower_removed":
    case "ask.opened":
    case "child.added":
    case "child.removed":
    case "comment.answered":
    case "comment.anchor_refreshed":
    case "comment.created":
    case "comment.edited":
    case "comment.deleted":
    case "issue.created":
    case "message.answered":
    case "message.created":
    case "message.edited":
    case "message.deleted":
      return true;
    case "issue.updated": {
      const changes = issueChanges(event);
      return (
        changes === undefined ||
        ["parent", "blocked_by", "components", "title"].some((field) => changes.has(field))
      );
    }
    default:
      return false;
  }
}

/** Every map the app holds (`issueMapQuery`, `api/issue-map.ts`), which an event refreshes where
 *  it says nothing of the trees whose maps draw it: a reparent, whose event names the chain the
 *  issue ended under and not the one it left, and an event of a server that writes no `changed`
 *  or no `ancestors`. */
const EVERY_ISSUE_MAP: RefreshTarget = { queryKey: ["issue-map"] };

/**
 * The maps one event of issue `key` can move: the map of each issue above it, which draws the
 * issue, or the issue above it that is its child or grandchild, as a card that counts and dates
 * its whole subtree, and the issue's own, whose cards are its children and grandchildren.
 * `ancestors` is the event's, parent first; an event that names none takes `EVERY_ISSUE_MAP`
 * instead.
 */
function issueMapTargets(ancestors: readonly string[], key: string): RefreshTarget[] {
  return [...ancestors, key].map((owner) => ({ exact: true, queryKey: ["issue-map", owner] }));
}

/**
 * What an `issue.created`, `issue.updated` or `issue.closed` of `key` refreshes beyond what every
 * event of the issue does.
 */
function issueWriteTargets(
  event: DispatchEvent,
  key: string,
  project: string | undefined,
  viewer: string | undefined
): RefreshTarget[] {
  const changes = issueChanges(event);
  const moved = (field: string) => changes === undefined || changes.has(field);
  // The priority an issue works at, and the issue it comes from, which every Inbox row and
  // thread row of the issue shows: its own, or an event of its own when a write to an issue above
  // it moves what it inherits (`changed` naming only `resolved_priority` and `priority_from`),
  // which refreshes the issue's own detail as every event of it does.
  const priorityMoved = moved("priority") || moved("resolved_priority") || moved("priority_from");
  const created = event.type === "issue.created";
  const closed = event.type === "issue.closed";
  const ancestors = payloadStrings(event, "ancestors");
  const targets: RefreshTarget[] = [];

  // Issue details, and the maps the write shows in (`issueMapTargets`). Components, the
  // repository and the parent chain are resolved on read and inherited downward, so moving one
  // changes every descendant's detail, which gets no event of its own: every loaded detail
  // refreshes. A reparent takes every map with it, since the event names the chain the issue
  // ended under and not the one it left; a components or repository move takes the maps above the
  // issue and its own, and no other tree's, since no card draws either field. Otherwise every
  // write moves the issue's `updated_at`, the newest of which each ancestor's Children tab shows
  // as its child's activity (`active_at` of the whole subtree), and a status rolls up into every
  // ancestor's progress and child counts: every ancestor's detail and map refreshes, and the
  // issue's own map with them. A new issue has no descendants.
  if (changes === undefined || ancestors === undefined) {
    targets.push({ queryKey: ["issue"] }, EVERY_ISSUE_MAP);
  } else if (!created && (moved("parent") || moved("components") || moved("repo"))) {
    targets.push({ queryKey: ["issue"] });
    targets.push(...(moved("parent") ? [EVERY_ISSUE_MAP] : issueMapTargets(ancestors, key)));
  } else {
    for (const ancestor of ancestors) {
      targets.push({ exact: true, queryKey: ["issue", ancestor] });
    }
    targets.push(...issueMapTargets(ancestors, key));
  }

  const titleOrStatus = moved("title") || moved("status");
  // A reference to the issue, or to one of its documents, shows its title and status.
  if (titleOrStatus) {
    targets.push(issueSummaryOf(key, event));
  }
  // The Agents page's open-issue picker lists titles and whether an issue is open.
  if (created || closed || titleOrStatus) {
    targets.push({ exact: true, queryKey: ["agents", "issue-picker"] });
  }
  if (!created && titleOrStatus) {
    targets.push(pinnedRow(key));
  }
  // Thread rows show their issue's title, priority and approval gate. A parent move can
  // put the issue into or out of its project's gate. The assignee move can change membership
  // for an ask without an explicit recipient; this also catches a listed row when an older event
  // omits the viewer from thread_logins.
  if (!created && (moved("title") || priorityMoved || moved("assignee") || moved("parent"))) {
    targets.push(inboxThreadRowsOf(key));
  }

  // Ask rows show the same gate as well as the issue's title, status, priority and assignee.
  // A close drops the issue's rows. A reopen puts its open asks back, so the Inbox must
  // refresh even if it has no row of the issue to test.
  if (!created) {
    if (moved("closed_at") && !closed) {
      targets.push({ queryKey: inboxKey });
    } else if (
      closed ||
      moved("title") ||
      moved("status") ||
      priorityMoved ||
      moved("assignee") ||
      moved("parent")
    ) {
      targets.push(inboxRowsOf(key));
    }
  }
  // The ask counts list an open ask only while its issue is open, so a close and a reopen move
  // every reader's, each session's entry among them. An assignee move hands the open asks nobody
  // handed on from the old assignee to the new one, both of whom the server names in
  // `thread_logins`, so it moves only theirs (`namesViewer`). A move of the title, the status or
  // the priority alone moves none: the Inbox lists an ask by its issue's `closed_at`, not its
  // status. A new issue has no ask.
  if (
    !created &&
    (closed || moved("closed_at") || (moved("assignee") && namesViewer(event, viewer)))
  ) {
    targets.push(ASK_COUNTS);
  }

  // The Reply-thread card draws a question's Asked-of badge from its thread (`["ask-thread", id]`,
  // never stale on its own), and an open question of the issue without an explicit recipient
  // waits on its assignee. Done's answers read names who each answered ask waits on now, which
  // its Assignee filter reads, so it is read again too.
  if (!created && moved("assignee")) {
    targets.push(askThreadsDecidedByAssignee(key), { queryKey: ["me", "answers"] });
  }

  // The sidebar's per-project open-ask count counts the open asks of open issues: only a close and
  // a reopen move it. A new issue has no asks.
  if (closed || (created ? changes === undefined : moved("closed_at"))) {
    targets.push({ queryKey: projectsKey });
  }
  // A status move, a new attachment or a new parent moves a count in the component tree. Any
  // other write moves at least the issue's `updated_at`, which the tree shows where it lists the
  // issue.
  if (project !== undefined) {
    if (moved("status") || moved("parent") || moved("components")) {
      targets.push({ queryKey: ["components", project] }, { queryKey: ["architecture", project] });
    } else if (!created) {
      targets.push(architectureListing(project, key));
    }
  }

  // The Priorities page's rows and the rail's two counts (`["priorities"]`, both the full body
  // and the summary under it), and the work listed under one priority (`["issues", "advances",
  // <id>]`, every scoped issues table's read). What the work under a priority is moves with the
  // relation itself, with the status each row counts by, and with the parent, which is what an
  // issue inherits its priorities down. The scoped listing is refreshed by its prefix rather
  // than by the priority the event names: an issue carries its own relations and the ones it
  // inherits, so a write can move the work under a priority the payload never names. The
  // relation is no edge of the reference graph (`changesReferenceGraph` leaves `advances` out),
  // so no backlink panel reads it.
  if (moved("advances") || moved("status") || moved("parent")) {
    targets.push({ queryKey: ["priorities"] }, { queryKey: ["issues", "advances"] });
  }

  // A `child_of` edge into the parent and a `blocked_by` edge into each blocker are rows of their
  // backlink panels: the new parent and blockers are the payload's, the old ones are the panels
  // that still list an edge from this issue.
  if (moved("parent") || moved("blocked_by")) {
    const parent = payloadString(event, "parent");
    const blockers = payloadStrings(event, "blocked_by") ?? [];
    targets.push(
      referencePanels(
        ({ edges, node }) =>
          node.kind === "issue" &&
          (node.id === parent ||
            blockers.includes(node.id) ||
            (edges ?? []).some(
              (edge) =>
                edge.node.kind === "issue" &&
                edge.node.id === key &&
                (edge.kind === "child_of" || edge.kind === "blocked_by")
            ))
      )
    );
  }
  return targets;
}

/**
 * What one write of priority `id` changes, by which of the three writes it was. Every one moves
 * the priorities reads (`["priorities"]`: the Priorities page's body `["priorities", "full"]`,
 * the rail's two counts `["priorities", "summary"]`, and the priority page's margin
 * `["priorities", "history", id]`), which is also where every page reads a priority's title and
 * its place in the order from. A create, a rename, a move or a description moves nothing else:
 * an issue row carries a priority by its id alone (`{id, inherited}`), so no issue listing
 * reads again on them, and the description's autosave refetches no fault list.
 *
 * A delete takes the priority out of every relation, and the server writes no issue event for
 * the issues it leaves, so it also moves:
 *
 * - the work listed under it (`["issues", "advances", id]`), which the priority page's work
 *   table and its scope links read, now empty;
 * - the work under no priority (`["issues", "advances", "none"]`): an issue that advanced only
 *   this priority joins it, and the cache cannot tell which issues those are, since no row of
 *   that listing names the priority;
 * - every read that holds an issue advancing it, by its own relation or one it inherits
 *   (`advances` lists both): an issue read (`["issue", key]`; an issue's references or its
 *   collaborators under that prefix carry no `advances`), and a list of issue rows (every
 *   `["issues", ...]` listing, its whole read and the first page read beside it, and the Agents
 *   page's issue picker). That is the parked fault list (`advances=any`), whose rows under this
 *   priority alone leave it and whose other rows drop it, every other issue listing that draws
 *   the row, another priority's work on its page among them, and above all each open issue read,
 *   whose header would otherwise keep naming the priority and send it back in the next whole-set
 *   write of its `advances`, which the server refuses (`400 ADVANCES_INPUT`, a priority that is
 *   gone).
 *   A row of `advances=any` that does not name it stays, since it still advances another.
 */
function priorityWriteTargets(
  event: Extract<DispatchEvent, { type: "priority.updated" }>
): RefreshTarget[] {
  const { change, id } = event.payload;
  const targets: RefreshTarget[] = [{ queryKey: ["priorities"] }];
  if (change !== "deleted") {
    return targets;
  }
  const advancesIt = (row: unknown): boolean =>
    typeof row === "object" &&
    row !== null &&
    ((row as Pick<IssueSummary, "advances">).advances ?? []).some((entry) => entry.id === id);
  // The first page of a listing read in pages (`listingFirstPageQuery`, an infinite read of one
  // page) holds that page under `pages`, its rows under `issues`, as `threadRowsOf` reads the
  // Inbox's dismissed threads.
  const when: RefreshCheck = (data) => {
    const pages = (data as { pages?: readonly { issues?: unknown }[] } | undefined)?.pages;
    if (Array.isArray(pages)) return pages.some((page) => rowsOf(page?.issues).some(advancesIt));
    return Array.isArray(data) ? data.some(advancesIt) : advancesIt(data);
  };
  targets.push(
    { queryKey: ["issues", "advances", id] },
    { queryKey: ["issues", "advances", "none"] },
    { queryKey: ["issue"], when },
    { queryKey: ["issues"], when },
    { exact: true, queryKey: ["agents", "issue-picker"], when }
  );
  return targets;
}

/**
 * Which question maps each event type can change, each rule one that `questionMapTargets`
 * applies. A record over every type the feed carries (`EventType`), so a type added to the union
 * fails the typecheck until it is given its rule here.
 * - `version`: a new version of a document decides which `:::ask{#id}` blocks its latest version
 *   declares, and so can change that document's map.
 * - `ask`: an ask settling into a block, leaving one or moving - every ask event but a
 *   follower's arrival or departure, a hand-on to another person (`ask.asked_of`) and a
 *   Rewrite starting or failing (`ask.rewriting`, `ask.rewrite_failed`), which move no block -
 *   can change the map of its document and of each document whose copied block carries it.
 * - `access`: a change of who may see a project - its owner, visibility or access list, or a group
 *   such a list names - can change every map the reader holds, and which document a source's text
 *   belongs to for that reader.
 * - `delete`: a document's delete (`artifact.removed`) and its restore (`artifact.restored`) move
 *   no block, but turn the map of that document, and of every source whose text belongs to it,
 *   between the map and `410 ARTIFACT_DELETED`, which names no document (`readQuestionMap` in
 *   packages/envoy/internal/dispatch/api/references.go).
 * - `none`: every other event moves no question block and leaves every map readable as it was.
 */
export const QUESTION_MAP_RULES: Record<
  EventType,
  "none" | "version" | "ask" | "access" | "delete"
> = {
  "access_group.changed": "access",
  "architecture.sync_failed": "none",
  "architecture.synced": "none",
  "artifact.approved": "none",
  "artifact.changes_requested": "none",
  "artifact.created": "none",
  "artifact.human_edited": "none",
  "artifact.removed": "delete",
  "artifact.renamed": "none",
  "artifact.restored": "delete",
  "artifact.version": "version",
  "ask.anchor_refreshed": "ask",
  "ask.answered": "ask",
  "ask.asked_of": "none",
  "ask.edited": "ask",
  "ask.follower_added": "none",
  "ask.follower_removed": "none",
  "ask.rewriting": "none",
  "ask.rewrite_failed": "none",
  "ask.handed_back": "ask",
  "ask.opened": "ask",
  "ask.resolved": "ask",
  "block.invalid": "none",
  "block.repaired": "none",
  "check.state_changed": "none",
  "child.added": "none",
  "child.removed": "none",
  "child.status": "none",
  "comment.accepted": "none",
  "comment.anchor_refreshed": "none",
  "comment.answered": "none",
  "comment.created": "none",
  "comment.deleted": "none",
  "comment.delivery": "none",
  "comment.edited": "none",
  "comment.reopened": "none",
  "comment.resolved": "none",
  "comment.withdrawn": "none",
  "decision.kept": "none",
  "deploy.recorded": "none",
  "deploy.written": "none",
  "document.retired": "none",
  "github_repository.invalidated": "none",
  "handoff.recorded": "none",
  "issue.claimed": "none",
  "issue.closed": "none",
  "issue.created": "none",
  "issue.deployed": "none",
  "issue.pull_request_attribution_changed": "none",
  "issue.pull_request_closed": "none",
  "issue.released": "none",
  "issue.role_holders_changed": "none",
  "issue.updated": "none",
  "merge_bot.group_recorded": "none",
  "merge_window.stack_lending_changed": "none",
  "message.accepted": "none",
  "message.answered": "none",
  "message.created": "none",
  "message.deleted": "none",
  "message.delivery": "none",
  "message.edited": "none",
  "message.withdrawn": "none",
  "plan.recorded": "none",
  "priority.updated": "none",
  "project.access_changed": "access",
  "project.controller_changed": "none",
  "project.created": "none",
  "project.updated": "none",
  "references.published": "none",
  "result.recorded": "none",
  "result.retracted": "none",
  "role.undelivered": "none",
  "settings.architecture_source.updated": "none",
  "settings.project_default_assignee.updated": "none",
  "settings.repo_project.updated": "none",
  "settings.spec_source.updated": "none",
  "step.recorded": "none",
  "subscription.remove_requested": "none",
  "subscription.removed": "none",
  "suggestion.accepted": "none",
  "suggestion.rejected": "none",
  "thread.follower_added": "none",
  "thread.follower_removed": "none",
  "user_agent_state.updated": "none",
  "user_state.updated": "none",
  "user_thread_state.updated": "none",
};

/** Every question-map read, a document's own and each source's (`questionsQuery`, keyed
 *  `["references", "questions", <kind>, <id>]`), each answering the id of the document its
 *  source's text belongs to. */
const QUESTION_MAPS = ["references", "questions"] as const;

/** The read of every document's question map (`questionsQuery` of the document as a source,
 *  keyed `["references", "questions", "artifact", <id>]`), the one read each text bound to that
 *  document draws its `#id`s from (`useQuestionMap`). */
const DOCUMENT_MAPS = [...QUESTION_MAPS, "artifact"] as const;

/**
 * The question-map reads the event can change, by its type's rule (`QUESTION_MAP_RULES`). A
 * version reads its document's map; with no document named, every document's. An ask event of a
 * block ask reads the map of its document (`eventDocument`: its block's, or, from a server that
 * writes no `block_artifact`, its anchor's); one that names a block and no document can change any
 * map, as far as the page can tell, and reads every document's. An ask on no block is in no map,
 * so its events read no document's map. Every ask event reads each document map that holds the
 * ask: a copied block carries its source's ask, so the map of each document that copied it is
 * among them. A change of access reads every question-map read, the read of each source among
 * them. A document's delete and its restore read the document's own map and each source read that
 * names the document, and the restore each source read refused for a deleted document, which names
 * none. The read of a source (`questionsQuery`) says only which document its text belongs to, so
 * nothing else reads it again but an event this build cannot read (`unknownEventTargets`) that
 * names that document, or names its issue where a read the page holds lists that document, and
 * the whole-cache refresh after a gap (`refreshQueries` with no targets).
 */
export function questionMapTargets(event: DispatchEvent): RefreshTarget[] {
  switch (QUESTION_MAP_RULES[event.type]) {
    case "version": {
      const document = payloadString(event, "artifact_id") ?? event.artifact_id ?? undefined;
      return document === undefined
        ? [{ queryKey: DOCUMENT_MAPS }]
        : [{ exact: true, queryKey: [...DOCUMENT_MAPS, document] }];
    }
    case "ask": {
      const targets: RefreshTarget[] = [];
      const block = payloadString(event, "block_id");
      const document = block === undefined ? undefined : eventDocument(event);
      if (document !== undefined) {
        targets.push({ exact: true, queryKey: [...DOCUMENT_MAPS, document] });
      }
      const ask = payloadString(event, "id");
      if (ask !== undefined) {
        targets.push({
          queryKey: DOCUMENT_MAPS,
          when: (data) =>
            ((data as ReferenceQuestions | undefined)?.questions ?? []).some(
              (question) => question.ask === ask
            ),
        });
      }
      if (block !== undefined && document === undefined) {
        targets.push({ queryKey: DOCUMENT_MAPS });
      }
      return targets;
    }
    case "access":
      return [{ queryKey: QUESTION_MAPS }];
    case "delete": {
      // Only these two types take the rule; the test narrows the payload to theirs.
      if (event.type !== "artifact.removed" && event.type !== "artifact.restored") {
        return [];
      }
      const document = event.payload.artifact.id;
      // The document's own read, whatever it holds, and each source read whose answer names the
      // document. A read that answered the map before the delete keeps that answer through the
      // delete's refusal, so the restore reaches it by the document it names.
      const targets: RefreshTarget[] = [
        { exact: true, queryKey: [...DOCUMENT_MAPS, document] },
        {
          queryKey: QUESTION_MAPS,
          when: (data) => (data as ReferenceQuestions | undefined)?.document === document,
        },
      ];
      // A source first read while the document was deleted holds no answer, and its refusal,
      // `410 ARTIFACT_DELETED`, names no document: its body is the code, the message and the
      // delete's mark. The page cannot tell which document such a read was refused for, so the
      // restore reads again every source read that holds no answer and was refused so. A
      // document's own read is left out of that, since its key names its document, and so is the
      // delete: while this document was live, no read was refused for it.
      if (event.type === "artifact.restored") {
        targets.push({
          queryKey: QUESTION_MAPS,
          when: (data, query) =>
            data === undefined &&
            query.queryKey[2] !== "artifact" &&
            isArtifactDeleted(query.state.error),
        });
      }
      return targets;
    }
    case "none":
      return [];
  }
}

/**
 * Whether the event can change who the issue's collaborators are, the server's own list of what
 * makes one (`collaboratorEventReasons` in
 * packages/envoy/internal/dispatch/api/issue_collaborators.go): a claim, a
 * comment, a message, an ask, a document version, and an answer to any of them. An issue
 * document's events carry the issue's key, so the version here is that issue's.
 *
 * The server's view also reads its Legion agents from the issue's role-holder events
 * (`issueCollaboratorsOf`, in the same file), so a change of the role holders changes the list
 * too.
 *
 * The assignee is a collaborator with no write of their own, so an `issue.updated` that moved
 * `assignee` - or that does not say what it moved - changes the list too.
 */
function changesCollaborators(event: DispatchEvent): boolean {
  switch (event.type) {
    case "artifact.version":
    case "ask.answered":
    case "ask.opened":
    case "comment.answered":
    case "comment.created":
    case "issue.claimed":
    case "issue.role_holders_changed":
    case "message.answered":
    case "message.created":
      return true;
    case "issue.updated": {
      const changes = issueChanges(event);
      return changes === undefined || changes.has("assignee");
    }
    default:
      return false;
  }
}

/**
 * Whether the event comes with the Legion daemon writing a step record of the issue. A step write
 * appends no event of its own (packages/envoy/internal/dispatch/api/steps.go), so the Steps tab
 * is refreshed by what the daemon writes beside it as a phase moves: a claim or a release, as a
 * role's run starts or ends; a handoff, the report a role writes as its step ends; a close, which
 * ends the merge; and an issue write that moved the status or the route, or that does not say
 * what it moved.
 */
function changesSteps(event: DispatchEvent): boolean {
  switch (event.type) {
    case "handoff.recorded":
    case "issue.claimed":
    case "issue.closed":
    case "issue.released":
      return true;
    case "issue.updated": {
      const changes = issueChanges(event);
      return changes === undefined || changes.has("status") || changes.has("route");
    }
    default:
      return false;
  }
}

/** What a project document's event refreshes: an ask, a comment, a version or a review on a
 *  document that belongs to no issue. */
function documentTargets(event: DispatchEvent, viewer: string | undefined): RefreshTarget[] {
  if (event.artifact_id === null || event.artifact_id === undefined) {
    throw new Error("document event is missing its artifact id");
  }
  if (event.project === undefined) {
    throw new Error("document event is missing its project");
  }
  const id = event.artifact_id;
  const targets: RefreshTarget[] = [
    { queryKey: ["artifact", id] },
    { queryKey: ["project", event.project, "artifacts"] },
    // The document page reads the document by `project/slug`, which the event does not name; its
    // id is the one the event does.
    {
      queryKey: ["artifact-ref"],
      when: (data) => data === undefined || (data as Artifact).id === id,
    },
  ];
  // A reference to the document shows its name, kind and latest version. A correction moves the
  // name it shows, and a delete and a restore whether it shows the document or its delete. A new
  // document can be the one a reference that found nothing named, and a restored one the one a
  // reference read while it was deleted named (a 410, with no data to test either way), so those
  // two refresh such a reference too.
  if (
    event.type === "artifact.version" ||
    event.type === "artifact.created" ||
    event.type === "artifact.renamed" ||
    event.type === "artifact.removed" ||
    event.type === "artifact.restored" ||
    event.type === "document.retired"
  ) {
    const appears = event.type === "artifact.created" || event.type === "artifact.restored";
    targets.push({
      queryKey: ["doc-summary", event.project],
      when: (data) =>
        (appears && data === undefined) ||
        (data as DocumentReferenceSummary | undefined)?.id === id,
    });
  }
  if (event.type === "artifact.removed" || event.type === "artifact.restored") {
    // While the document is deleted every graph read that holds it carries its node with the
    // delete's mark and leaves out each edge at one of its blocks, its block reads are refused,
    // and the read of its subscribers (`DocumentPage`, an ask card's recipients) answers
    // `410 ARTIFACT_DELETED`; the restore takes each back. Its reviews
    // (`["artifact-reviews", id]`), comments, asks and events read as they did, and its question
    // maps have their own rule (`questionMapTargets`).
    targets.push({ queryKey: ["subscribers", id] }, ...readsHoldingDocument(id));
    const { slug } = event.payload.artifact;
    if (slug !== undefined) {
      targets.push(
        documentAddressReads(
          buildDispatchReference({ kind: "document", project: event.project, slug })
        )
      );
    }
    if (event.type === "artifact.restored") {
      targets.push(...RESTORED_GRAPH_READS);
    }
  }
  if (isAskEvent(event)) {
    appendAskReads(targets, event);
    // A copy of the ask on another of the project's documents reads its source's state from that
    // document's live text.
    if (
      event.type === "ask.answered" ||
      event.type === "ask.resolved" ||
      event.type === "ask.opened"
    ) {
      targets.push(LIVE_TEXTS_RENDERING_COPIES);
    }
  }
  if (isCommentLikeEvent(event)) {
    appendCommentReads(targets, event);
    appendCommentConversations(targets, event);
  }
  if (movesInboxRows(event)) {
    targets.push(...INBOX_AND_ASK_COUNTS);
  }
  if (movesOpenAsks(event)) {
    targets.push({ queryKey: projectsKey });
  }
  if (movesInboxThreads(event, viewer)) {
    targets.push({ queryKey: myRepliesKey });
  }
  appendMyAnswers(targets, event);
  appendPersonPages(targets, event);
  appendDocumentPanel(targets, event);
  if (event.type === "subscription.removed") {
    targets.push({ queryKey: ["subscribers", id] });
  }
  return targets;
}

function ownerTargets(event: DispatchEvent, viewer: string | undefined): RefreshTarget[] {
  if (event.type === "project.created" || event.type === "project.updated") {
    if (event.project === undefined) {
      throw new Error("project event is missing its project");
    }
    return [
      { queryKey: projectsKey },
      { queryKey: ["project", event.project] },
      ...(event.type === "project.created"
        ? [
            { queryKey: ["issues", "project", event.project] },
            // The project list carries no default assignee: a new project's is in the defaults
            // read alone, which the Settings table reads it from and was answered before it
            // existed.
            { queryKey: projectDefaultAssigneesQuery().queryKey },
          ]
        : [
            // An update can change the project's default repository. Each issue of the project
            // that names no repository, and whose parent issues name none, resolves to it, and
            // every issue list and issue detail shows `resolved_repo`. Not every key of those
            // reads names a project, so every loaded list and detail reads again. A project
            // changes only when a person or a daemon changes one of its settings, which is rare.
            { queryKey: ["issues"] },
            { queryKey: ["issue"] },
            // The issue detail also carries the gate. The row reads need a separate target.
            {
              queryKey: inboxKey,
              when: (data: unknown) =>
                rowsOf<InboxRow>(data).some((row) => askProject(row) === event.project),
            },
            inboxThreadRowsWhere((row) => row.kind !== "agent" && row.project === event.project),
          ]),
    ];
  }
  // A retained event: no build writes it now, and the events an earlier build stored stay as
  // history. A project's default repository is on the project now, so it changes nothing that a
  // page reads.
  if (event.type === "settings.repo_project.updated") {
    return [];
  }
  // A project's spec sources: no page reads them yet, so the write moves nothing a page reads.
  if (event.type === "settings.spec_source.updated") {
    return [];
  }
  // The Settings table always, and the Inbox, issue, document and Reply-thread reads of a question
  // the move carries: a project's default is the last step of the chain that decides who a
  // question reaches, so every open ask of the project without an explicit recipient, on an issue nobody holds
  // or on a project document, now waits on the new default. Every reader's Inbox holds those rows
  // with the person they wait on, which its assignee filter and Asked-of badge read, so a reader
  // whose list holds one reads it again whoever she is (`inboxRowsDecidedByDefault`). The issue
  // page and the document page draw the same badge from their own ask lists, which read again
  // when they hold such a question (`issueAskListsDecidedByDefault`,
  // `DOCUMENT_ASK_LISTS_DECIDED_BY_DEFAULT`), and the Inbox's Reply-thread card draws it from the
  // question's thread, which reads again when it holds one (`askThreadsDecidedByDefault`). The
  // two people `thread_logins` names (`movesInboxThreads`) read their whole Inbox and their Reply
  // rows as well, since the move carries those threads between their Replies, and a reader whose
  // reads hold no such question and whom the write does not name sends no read.
  if (event.type === "settings.project_default_assignee.updated") {
    const targets: RefreshTarget[] = [
      { queryKey: projectDefaultAssigneesQuery().queryKey },
      inboxRowsDecidedByDefault(event.payload.project),
      issueAskListsDecidedByDefault(event.payload.project),
      DOCUMENT_ASK_LISTS_DECIDED_BY_DEFAULT,
      askThreadsDecidedByDefault(event.payload.project),
      // Done's answers read names who each answered ask waits on now (`appendMyAnswers`).
      { queryKey: ["me", "answers"] },
    ];
    if (movesInboxThreads(event, viewer)) {
      targets.push(...INBOX_AND_ASK_COUNTS, { queryKey: myRepliesKey });
    }
    return targets;
  }
  if (
    event.type === "settings.architecture_source.updated" ||
    event.type === "architecture.synced" ||
    event.type === "architecture.sync_failed"
  ) {
    if (event.project === undefined) {
      throw new Error("project event is missing its project");
    }
    return [
      { queryKey: architectureSourcesQuery().queryKey },
      { queryKey: projectArchitectureSourcesQuery(event.project).queryKey },
      { queryKey: ["components", event.project] },
      // A re-import changes which components exist, so every count in the tree.
      { queryKey: ["architecture", event.project] },
    ];
  }
  if (event.type === "user_state.updated") {
    // A pin, a read mark, a dismissal or a snooze in another tab or device of this viewer: the
    // state's own read always (its `seq` moved), the pinned list only for a pin. Of these the Inbox
    // reads only a snooze, its row's `snoozed_until`, from which its Snoozed band, its banner and the
    // Needs-you badge are all counted: every Inbox read, since the event names no ask (every
    // signed-in feed carries it). An event without `changed` predates snooze events.
    if (!isViewer(payloadString(event, "login"), viewer)) {
      return [];
    }
    const changed = payloadStrings(event, "changed");
    const targets: RefreshTarget[] = [{ queryKey: userStateQuery().queryKey }];
    if (changed === undefined || changed.includes("pinned")) {
      targets.push({ exact: true, queryKey: pinnedKey });
    }
    if (changed?.includes("snoozed") === true) {
      targets.push(...INBOX_AND_ASK_COUNTS);
    }
    return targets;
  }
  if (event.type === "user_agent_state.updated") {
    // Another tab or device of this viewer read or cleared a conversation: refresh the badge,
    // and the Inbox's thread rows with it - an Agent row's unread replies are that state's, so
    // a read made on the Agents page or in the live view takes the row out of the list here.
    return isViewer(payloadString(event, "login"), viewer)
      ? [{ queryKey: userAgentStateQuery().queryKey }, { queryKey: myRepliesKey }]
      : [];
  }
  if (event.type === "user_thread_state.updated") {
    // Another tab or device of this viewer read a thread: drop its row and its count here too.
    // The event names one thread, or none at all - a Mark all read names its project and no
    // thread - and either way every one of the viewer's thread reads is refreshed.
    return isViewer(payloadString(event, "login"), viewer) ? [{ queryKey: myRepliesKey }] : [];
  }
  if (event.type === "references.published") {
    // This positions cursor readers; it changes no page's content.
    return [];
  }
  if (event.type === "step.recorded" || event.type === "plan.recorded") {
    // A record of a run is a row of the event log no issue owns, published on its own family
    // (`notifications.dispatch.record.<PROJECT>.<KEY>.<type>`): the events view carries it to
    // every page with no issue key and no document, and no read of this page shows it. The Steps
    // tab and the Legion block read the runs again on their own (`StepsTab`'s catch-up,
    // `LegionBlock`'s `runs_revision`). Read as a document's event below, it would throw for its
    // missing artifact id, and the page would offer a reload on every write of a step.
    return [];
  }
  if (event.type === "priority.updated") {
    // A create, a rename, a move, a description or a delete of a priority, by anybody.
    return priorityWriteTargets(event);
  }
  if (event.type === "project.access_changed" || event.type === "access_group.changed") {
    // An owner given, a group written, or another change of who may see a project: no read of the
    // dashboard carries a project's owner, visibility or access list, or a group, yet, so nothing
    // is refreshed here. What the reader may see of each question map is read again by
    // `questionMapTargets`.
    return [];
  }
  if (event.type === "github_repository.invalidated") {
    // An ownerless event that moves no read: the feed drops the snippets of the repositories it
    // names before it asks for these targets (`useEventFeed` in `event-feed.ts`).
    return [];
  }
  if (event.type === "project.controller_changed") {
    // No dashboard read includes the controller binding.
    return [];
  }
  if (event.type === "deploy.written") {
    // A deploy's write on a project that names its repository: no dashboard read lists deploys,
    // and the open issues that check the program live refresh on their deploy.recorded.
    return [];
  }
  if (
    event.type === "merge_bot.group_recorded" ||
    event.type === "merge_window.stack_lending_changed"
  ) {
    // A repository's merge bot group or stack lending, on a project that names it: no dashboard
    // read lists either.
    return [];
  }
  if (event.type === "subscription.remove_requested") {
    return [];
  }
  // The outbox's report that an event's copy for a role reached no session. On a project itself
  // it moves no read, since no page reads a project's own log; on a project document it takes the
  // document's path below, and on an issue it is a line in the issue's log.
  if (
    event.type === "role.undelivered" &&
    event.issue_key === null &&
    (event.artifact_id === null || event.artifact_id === undefined)
  ) {
    return [];
  }
  if (event.issue_key === null && isMessageEvent(event)) {
    const targets: RefreshTarget[] = [];
    if (event.type === "message.withdrawn") {
      appendWithdrawalConversations(targets, event.payload.session_id, event.payload.message_id);
    } else {
      const queryKey = agentConversationKey(payloadString(event, "target"));
      if (queryKey === undefined) {
        throw new Error("issue-less message event is missing its session target");
      }
      targets.push({ queryKey });
    }
    appendMovedPostReads(targets, event);
    targets.push(...directConversationTargets(event, viewer));
    return targets;
  }
  // A direct post names no issue and no document: the session whose conversation it is owns it
  // (`direct_session_id`). So does a carried post to a role that no session has taken yet, which
  // names none of the three.
  if (
    event.issue_key === null &&
    (event.artifact_id === null || event.artifact_id === undefined) &&
    isCommentLikeEvent(event)
  ) {
    const targets: RefreshTarget[] = [];
    appendCommentReads(targets, event);
    appendCommentConversations(targets, event);
    targets.push(...directConversationTargets(event, viewer));
    return targets;
  }
  if (event.issue_key === null) {
    return documentTargets(event, viewer);
  }

  const key = event.issue_key;
  const project = event.project;
  const issueReference = buildDispatchReference({ key, kind: "issue" });
  const targets: RefreshTarget[] = [
    // The issue's own detail; a read under it (`["issue", key, "references"]`) has its own rule.
    { exact: true, queryKey: ["issue", key] },
    { queryKey: ["events", key] },
    // Every event an issue owns moves its `last_seq`, which a project list's unread dot reads.
    { queryKey: project === undefined ? ["issues", "project"] : ["issues", "project", project] },
  ];
  const approvalGateMoved = movesApprovalGate(event);
  if (movesInboxThreads(event, viewer)) {
    targets.push({ queryKey: myRepliesKey });
  } else if (event.type === "artifact.version") {
    targets.push(inboxThreadRowsOf(key, gateMayUse(event.payload.artifact_id)));
  } else if (approvalGateMoved) {
    targets.push(inboxThreadRowsOf(key));
  }
  if (changesReferenceGraph(event)) {
    targets.push({ exact: true, queryKey: ["issue", key, "references"] });
  }
  if (changesCollaborators(event)) {
    // The Collaborators tab's read and the composer's "Not running" options, named here because
    // every issue target is `exact` and because the branches below return before this point - a
    // claim's among them, and a claim is what makes a Legion agent a collaborator.
    targets.push({ exact: true, queryKey: ["issue", key, "collaborators"] });
  }
  if (changesSteps(event)) {
    // The Steps tab's read, named here for the same two reasons as the collaborators above.
    targets.push({ exact: true, queryKey: ["issue", key, "steps"] });
  }
  if (event.type === "decision.kept") {
    // A Keep moves one decision's row of the issue's Decisions view and nothing else: it writes
    // no document version, no ask and no issue field.
    targets.push({ exact: true, queryKey: ["decisions", key] });
    return targets;
  }

  if (
    event.type === "issue.created" ||
    event.type === "issue.updated" ||
    event.type === "issue.closed"
  ) {
    targets.push(...issueWriteTargets(event, key, project, viewer));
    return targets;
  }
  if (
    event.type === "issue.claimed" ||
    event.type === "issue.released" ||
    event.type === "issue.deployed" ||
    event.type === "issue.role_holders_changed"
  ) {
    // A claim changes who holds the issue, and its holder is a collaborator from then on: the
    // detail, the log, the project lists that render the claim, and the collaborators and the
    // steps the branches above named. No rollup, ask count or component attachment moves with it.
    // A card of the map names who holds its claim, and a claim moves the issue's `updated_at`,
    // which is the activity each card above it shows, so a claim and a release refresh the maps
    // above the issue and its own, from the `ancestors` they carry as `issue.created`,
    // `issue.updated` and `issue.closed` do; one from a server that writes none refreshes every map.
    // A deploy adds only a line to the issue's log, and a change of the sessions the Legion daemon
    // gave the issue's roles a line and the collaborators above. They still refresh the issue's
    // project list, as every issue event does, because they move the issue's `last_seq` and
    // `updated_at` (events.Broker.QueueAppend, envoy's internal/dispatch/events/broker.go). So a
    // role change lights the issue's unread dot (`issueIsUnread`, UnreadDot.tsx), and counts as
    // activity of the priorities the issue advances, as the quiet `comment.delivery`,
    // `comment.anchor_refreshed` and `ask.edited` do.
    if (event.type === "issue.claimed" || event.type === "issue.released") {
      const ancestors = payloadStrings(event, "ancestors");
      targets.push(
        ...(ancestors === undefined ? [EVERY_ISSUE_MAP] : issueMapTargets(ancestors, key))
      );
    }
    return targets;
  }
  if (event.type === "issue.pull_request_closed") {
    // The close event adds a log entry; only the pull_request webhook changes the stored head.
    return targets;
  }
  if (event.type === "artifact.human_edited") {
    // The notice a person's settled edits send to the document's agents, after each edit's own
    // `artifact.version` refreshed what it changed: a line in the issue's log and nothing more.
    return targets;
  }
  if (event.type === "role.undelivered") {
    // The outbox's report that an event's copy for a role reached no session: a line in the
    // issue's log and nothing more.
    return targets;
  }
  if (event.type === "artifact.created" || event.type === "artifact.version") {
    targets.push(
      { queryKey: ["artifacts", key] },
      { queryKey: ["comments", key] },
      // A reference to one of the issue's documents shows its name, kind and latest version.
      issueSummaryOf(key, event),
      // A version of the spec moves which requirements it marks and what serves them, and a
      // version of the Verification document moves which checks there are: the two reads hang
      // under the issue's key but are named here, since every issue target is `exact`.
      { exact: true, queryKey: ["issue", key, "coverage"] },
      { exact: true, queryKey: ["issue", key, "results"] }
    );
    if (event.type === "artifact.version") {
      const artifactId = event.payload.artifact_id;
      targets.push(inboxRowsOf(key, gateMayUse(artifactId)), {
        queryKey: ["artifact", artifactId],
      });
      // The Decisions view reads every document of the issue - each one's decision blocks and
      // the spec nodes they shaped - and the event names its document by name alone, so every
      // version of the issue refreshes it. The query exists only while that tab is open.
      targets.push({ exact: true, queryKey: ["decisions", key] });
    } else {
      // An uploaded document is an `attached_to` edge into its issue.
      targets.push(referencePanel(issueReference));
    }
    return targets;
  }
  if (
    event.type === "artifact.renamed" ||
    event.type === "artifact.removed" ||
    event.type === "artifact.restored"
  ) {
    // A correction moves the title the issue's document list, the document's own read and every
    // reference to it show; a delete takes the row out of them, and its address then draws the
    // deleted page, read from the list with its deleted documents (`["artifacts", key,
    // "include_deleted"]`, under the list's key); a restore puts the row back, and the address
    // draws the document again. Each names the document itself, and each moves the
    // `attached_to` edge the issue's backlink panel lists. None touches a version, so the
    // coverage and the results stand. A delete and a restore also move the mark the document's
    // node carries, which every graph read that holds it shows - its own, another node's
    // Referenced by that lists an edge from it, and an issue's references read (the Artifacts
    // tab's) - and every edge at one of its blocks, which those reads leave out while it is
    // deleted and which its block reads then refuse. Its reviews, comments, asks and events read
    // as they did, and its question maps have their own rule (`questionMapTargets`).
    const { id, slug } = event.payload.artifact;
    targets.push(
      { queryKey: ["artifacts", key] },
      { queryKey: ["artifact", id] },
      issueSummaryOf(key, event),
      referencePanel(issueReference)
    );
    if (event.type === "artifact.removed" || event.type === "artifact.restored") {
      targets.push(
        { exact: true, queryKey: ["issue", key, "references"] },
        ...readsHoldingDocument(id)
      );
      if (slug !== undefined) {
        targets.push(documentAddressReads(buildDispatchReference({ key, kind: "artifact", slug })));
      }
      if (event.type === "artifact.restored") {
        targets.push(...RESTORED_GRAPH_READS);
      }
    }
    return targets;
  }
  if (event.type === "document.retired") {
    // A retirement takes the document out of the issue's document list, summary and Decisions
    // view, states its artifact node gone (moving the backlink panel), and supersedes any
    // standing approval on its own read.
    targets.push(
      { queryKey: ["artifacts", key] },
      { queryKey: ["artifact", event.payload.artifact_id] },
      { exact: true, queryKey: ["decisions", key] },
      issueSummaryOf(key, event),
      referencePanel(issueReference)
    );
    return targets;
  }
  if (event.type === "artifact.approved" || event.type === "artifact.changes_requested") {
    targets.push(
      { queryKey: ["artifacts", key] },
      { queryKey: ["artifact", event.payload.artifact_id] },
      { queryKey: ["asks", key] },
      inboxRowsOf(key),
      // A review can settle its request, which moves the counts: they hold no row to test.
      ASK_COUNTS
    );
    if (event.payload.ask_id !== null) {
      targets.push(
        { queryKey: ["ask", event.payload.ask_id] },
        { queryKey: ["ask-thread", event.payload.ask_id] }
      );
    }
    return targets;
  }
  // A result is recorded against a check of this issue's Verification document, by the issue the
  // payload names, which is this one only when the result was recorded here. Both issues' results
  // reads move: the check's issue lists the new result under its check, and the recording issue
  // lists the results it recorded. Nothing else reads a result — no document, ask, inbox or
  // issue detail carries one — and this switch has a default, so the branch is deliberate and
  // its test pins it.
  //
  // A retraction moves the same two reads: the result stays in both listings and stops counting
  // as evidence there, so a page that did not refetch would keep showing it as proof.
  if (event.type === "result.recorded" || event.type === "result.retracted") {
    targets.push({ exact: true, queryKey: ["issue", key, "results"] });
    if (event.payload.issue !== key) {
      targets.push({ exact: true, queryKey: ["issue", event.payload.issue, "results"] });
    }
    return targets;
  }
  // A check's new state at a head is on the check's issue, and the results read of that issue is
  // the one read that carries each check's state at each head. The event names no other issue.
  if (event.type === "check.state_changed") {
    targets.push({ exact: true, queryKey: ["issue", key, "results"] });
    return targets;
  }
  // Attribution changes arrive at both issues. Deploy events name each affected result owner.
  // Each receiver refetches only its own verification results.
  if (event.type === "issue.pull_request_attribution_changed" || event.type === "deploy.recorded") {
    targets.push({ exact: true, queryKey: ["issue", key, "results"] });
    return targets;
  }
  if (isAskEvent(event)) {
    // Opening a request can bring an ask into a read that has no row for its issue yet. A
    // resolution of an approval request only changes reads that already hold that issue. Every
    // ask event can move the reader's counts, which hold no row to test.
    targets.push(
      event.type === "ask.resolved" && approvalGateMoved
        ? inboxRowsOf(key)
        : { queryKey: inboxKey },
      ASK_COUNTS
    );
    appendAskReads(targets, event);
    if (event.type === "ask.follower_added" || event.type === "ask.follower_removed") {
      return targets;
    }
    targets.push({ queryKey: ["asks", key] });
    // The view lists the spec's open questions beside the decisions, and a decision's turn is
    // its ask's.
    targets.push({ exact: true, queryKey: ["decisions", key] });
    if (movesOpenAsks(event)) {
      targets.push({ queryKey: projectsKey }, pinnedRow(key));
    }
    const document = eventDocument(event);
    if (document !== undefined) {
      targets.push({ queryKey: ["artifact", document] });
    }
    appendMyAnswers(targets, event);
    appendPersonPages(targets, event);
    appendDocumentPanel(targets, event);
    return targets;
  }
  if (event.type === "block.repaired" || event.type === "block.invalid") {
    targets.push(
      { queryKey: ["asks", key] },
      { queryKey: projectsKey },
      ...INBOX_AND_ASK_COUNTS,
      pinnedRow(key)
    );
    return targets;
  }
  if (isCommentLikeEvent(event)) {
    targets.push({ queryKey: ["comments", key] });
    // A reply on an ask moves its `waiting_on`; the issue's ask list carries it, and a decision
    // block reads its turn from that list rather than from the Inbox. The Conversation's card
    // for that ask carries the reply itself.
    if (payloadString(event, "ask_id") !== undefined) {
      targets.push({ queryKey: ["asks", key] }, ...INBOX_AND_ASK_COUNTS);
    }
    const document = eventDocument(event);
    if (document !== undefined) {
      targets.push({ queryKey: ["artifact", document] });
    }
    appendCommentReads(targets, event);
    appendCommentConversations(targets, event);
    appendMyAnswers(targets, event);
    appendPersonPages(targets, event);
    appendDocumentPanel(targets, event);
    return targets;
  }
  if (isMessageEvent(event)) {
    if (event.type === "message.withdrawn") {
      appendWithdrawalConversations(targets, event.payload.session_id, event.payload.message_id);
    } else {
      const target = payloadString(event, "target");
      appendAgentConversation(targets, target);
      // The Agents page groups a conversation under its thread root, so a reply belongs to that
      // root's conversation and not to a target of its own: a session answering a message aimed
      // at itself names no target at all, and the event carries the root's as `thread_target`.
      const threadTarget = payloadString(event, "thread_target");
      if (threadTarget !== target) {
        appendAgentConversation(targets, threadTarget);
      }
    }
    // Every message is a comment with the same id, which the issue's comment list holds: a
    // message a process of the build before appends moves the comment reads of its id.
    targets.push({ queryKey: ["comments", key] });
    appendMovedPostReads(targets, event);
    appendRepliedBlock(targets, event);
    return targets;
  }
  if (event.type === "handoff.recorded") {
    // A handoff write lands in the issue's handoff list; its log line is the `["events", key]`
    // target above, and the step it ended the steps target above.
    targets.push({ queryKey: ["handoffs", key] });
    return targets;
  }
  if (event.type === "thread.follower_added" || event.type === "thread.follower_removed") {
    // A session following or leaving a comment thread: a line in the issue's log and nothing
    // more, since no read of the dashboard lists a thread's followers.
    return targets;
  }
  if (event.type === "subscription.removed") {
    targets.push({ queryKey: ["subscribers", key] });
    return targets;
  }
  if (event.type === "child.added" || event.type === "child.removed") {
    // The child's `child_of` edge into this issue is a row of its backlink panel. Its detail
    // (the Children tab, the rollups), above, is all a child's status move changes here: the
    // child's own event names the ancestors further up.
    targets.push(referencePanel(issueReference));
    return targets;
  }
  if (event.type === "child.status") {
    return targets;
  }
  // The branches above name every type an issue owns, so only a type added later reaches here,
  // and it refreshes what any issue write could have moved.
  targets.push({ queryKey: ["issue"] }, { queryKey: projectsKey }, ...INBOX_AND_ASK_COUNTS);
  return targets;
}

/** What the server says one write moved in the reference graph, read the same way on every
 *  event; an event recorded before the field existed carries nothing. */
function changedReferences(event: DispatchEvent): readonly ChangedReference[] {
  const changed = payloadValue(event, "references_changed");
  return Array.isArray(changed) ? (changed as ChangedReference[]) : [];
}

/** Every read that holds a count or a panel: what an event that cut a kind this build does not
 *  know refreshes, since any of them may count it. */
const EVERY_REFERENCE_READ: readonly RefreshTarget[] = [
  { queryKey: ["issue"] },
  { queryKey: ["ask"] },
  { queryKey: ["asks"] },
  { queryKey: ["ask-thread"] },
  { queryKey: ["artifact"] },
  { queryKey: inboxKey },
  { queryKey: ["references", "to"] },
];

/** The reads that carry the backlinks of every target of one kind, which an event that cut that
 *  kind from `references_changed` refreshes in place of the targets it no longer names: every
 *  issue's detail and references tab and every issue panel; every ask's read and thread, every
 *  ask list (an issue's, and a document's, the `["artifact", id, "asks"]` read whose rows are
 *  asks), the Inbox and every ask panel; every document panel; every graph read of a block of a
 *  document and every document panel, which lists the edges at its blocks. A block of a comment,
 *  a message or an ask is counted as its item (`refs.CountedChanges`), so no cut of blocks moves
 *  its read. */
const TRUNCATED_KIND_READS: Readonly<Partial<Record<string, readonly RefreshTarget[]>>> = {
  artifact: [referencePanels(({ node }) => node.kind === "artifact")],
  ask: [
    { queryKey: ["ask"] },
    { queryKey: ["ask-thread"] },
    { queryKey: ["asks"] },
    {
      queryKey: ["artifact"],
      when: (data) => rowsOf<{ question?: unknown }>(data).some((row) => "question" in row),
    },
    { queryKey: inboxKey },
    referencePanels(({ node }) => node.kind === "ask"),
  ],
  block: [
    referencePanels(
      ({ node }) =>
        node.kind === "artifact" || (node.kind === "block" && node.parent?.kind === "artifact")
    ),
  ],
  issue: [{ queryKey: ["issue"] }, referencePanels(({ node }) => node.kind === "issue")],
};

/** The kinds a server written before `references_changed_truncated_kinds` counted, and so the
 *  kinds an event it cut without that list may have cut: the list came with the document and
 *  block kinds, and before it the server counted issues and asks alone. */
const UNLISTED_TRUNCATED_KINDS: readonly string[] = ["issue", "ask"];

/**
 * The reads that carry a changed target's backlinks, which `refs.CountedChanges` names in the
 * transaction that appends the event: an issue's detail (its count), its references tab and its
 * panel; an ask's read, its thread, the list its row lives in (its issue's asks, or its
 * document's), the Inbox row showing its count, and its panel; a document's panel; a block's
 * graph read, which its panel and every link to it share (pinned or not), and its document's
 * panel, which lists the edges at its blocks. Past the server's cap of one kind the event names
 * none of that kind's targets and lists the kind in `references_changed_truncated_kinds`, so every
 * read of that kind refreshes beside the targets of the other kinds; an event that is truncated
 * without the list (an older server) cut issues or asks, and one that lists a kind this build
 * does not know refreshes every read that holds a count or a panel.
 */
function changedReferenceTargets(event: DispatchEvent): RefreshTarget[] {
  const listedKinds = payloadStrings(event, "references_changed_truncated_kinds");
  if (listedKinds?.some((kind) => TRUNCATED_KIND_READS[kind] === undefined) === true) {
    return [...EVERY_REFERENCE_READ];
  }
  const truncatedKinds =
    listedKinds ??
    (payloadValue(event, "references_changed_truncated") === true ? UNLISTED_TRUNCATED_KINDS : []);
  const targets: RefreshTarget[] = truncatedKinds.flatMap(
    (kind) => TRUNCATED_KIND_READS[kind] ?? []
  );
  for (const target of changedReferences(event)) {
    if (target.kind === "issue") {
      targets.push(
        { exact: true, queryKey: ["issue", target.id] },
        { exact: true, queryKey: ["issue", target.id, "references"] },
        referencePanel(buildDispatchReference({ key: target.id, kind: "issue" }))
      );
      continue;
    }
    if (target.kind === "artifact") {
      // A cited document's panel: the one opened on the address the server names (`ref`, as
      // `ReferencedBy` keys it), and one opened on another spelling of the same document, or any
      // when the entry names no address, found by the node its read reports.
      if (target.ref !== undefined) {
        targets.push(referencePanel(target.ref));
      }
      const id = target.id;
      targets.push(referencePanels(({ node }) => node.kind === "artifact" && node.id === id));
      continue;
    }
    if (target.kind === "block") {
      // The read opened on the address the server names, and every read of the same block node
      // (a pinned reference's, or another spelling), found by the node its read reports.
      if (target.ref !== undefined) {
        targets.push(referencePanel(target.ref));
      }
      const id = target.id;
      targets.push(referencePanels(({ node }) => node.kind === "block" && node.id === id));
      const document = target.artifact_id;
      if (document !== undefined && document !== null) {
        targets.push(
          referencePanels(({ node }) => node.kind === "artifact" && node.id === document)
        );
      }
      continue;
    }
    const id = target.id;
    // An answered card reads its ask from the thread, which is fetched once (staleTime
    // Infinity): without it a citation added after the answer never moves its control.
    targets.push({ queryKey: ["ask", id] }, { queryKey: ["ask-thread", id] }, inboxRowOfAsk(id));
    if (target.issue_key !== undefined && target.issue_key !== null) {
      targets.push(
        { queryKey: ["asks", target.issue_key] },
        referencePanel(buildDispatchReference({ id, key: target.issue_key, kind: "ask" }))
      );
      continue;
    }
    // An ask on a project document is referenced under the document's slug, which the event
    // does not carry: its panel is found by the node it reads.
    if (target.artifact_id !== undefined && target.artifact_id !== null) {
      targets.push({ queryKey: ["artifact", target.artifact_id, "asks"] });
    }
    targets.push(referencePanels(({ node }) => node.kind === "ask" && node.id === id));
  }
  return targets;
}

/**
 * The issue whose every cached ask thread an event moves, or null. Each open ask card lists who a
 * person's answer reaches through the ask's issue, read from its thread (`["ask-thread", id]`):
 * the session holding the issue's claim and the session its route reaches. A claim or a release
 * moves the claimant. A close that releases a claim appends its own `issue.released`, so an update
 * or a close moves the threads only when it changed the route (one PATCH that sets the route and
 * the status `done` emits `issue.closed` alone). Without `changed` (an older server) every update
 * and close may have. A deploy moves neither.
 */
export function askThreadsIssue(event: DispatchEvent): string | null {
  switch (event.type) {
    case "issue.claimed":
    case "issue.released":
      return event.issue_key;
    case "issue.updated":
    case "issue.closed": {
      const changes = issueChanges(event);
      return changes === undefined || changes.has("route") ? event.issue_key : null;
    }
    default:
      return null;
  }
}

/**
 * Every cached ask thread whose ask is on `issue`. The thread key holds only the ask id, so the
 * test reads the thread: one still on its first load is judged on the response that lands
 * (`refreshQueries`), and a thread that holds nothing to read (an error) refreshes too.
 */
function askThreadsOn(issue: string): RefreshTarget {
  return {
    queryKey: ["ask-thread"],
    when: (data) => {
      const thread = data as AskRead | undefined;
      return thread === undefined || thread.ask.issue_key === issue;
    },
  };
}

/** The kind of post each correction is of: the segment an address names it under
 *  (`/comment/<id>`, `/message/<id>`).
 *
 *  The search palette keeps each answer under the words it was asked for and the request it
 *  sent, never under the posts it holds, for its `staleTime` (`useTieredSearch.ts`, `["search",
 *  words, request]`), and an answer holds a post's text or a block of it with the post's marks.
 *  So an edit or a delete of a post reads every kept answer again: the post may be in any of
 *  them, and its words may be gone. An idle search held after a timeout is the exception
 *  (`heldAfterSearchTimeout` in `query-client.ts`). A
 *  create needs none: a kept answer that misses a post written since shows no text of it. The
 *  names reads (`referenceTargetsQuery`) hold a post's words and marks too, but under the
 *  addresses they name, so a correction reads again only those whose key names an address of the
 *  issue or the project document the post is on, or names the post by its id under any other
 *  owner (`referenceNameTargets`). */
const POST_CORRECTIONS: Partial<Record<EventType, "comment" | "message">> = {
  "comment.edited": "comment",
  "comment.deleted": "comment",
  "message.edited": "message",
  "message.deleted": "message",
};

const SEARCH_ANSWERS: RefreshTarget = { queryKey: ["search"] };

/**
 * Whether `address` is `owner` or an address under it: `owner`, then the end of the address or
 * one of `next`, the characters that may stand after an owner of that kind in an address
 * (`buildDispatchReference`), so that `dispatch://CORE-1` is never read as the start of
 * `dispatch://CORE-12`.
 */
function addressUnder(address: string, owner: string, next: string): boolean {
  return (
    address.startsWith(owner) &&
    (address.length === owner.length || next.includes(address.charAt(owner.length)))
  );
}

/** The slug of the project document `event` is on, where its payload carries it: a created,
 *  renamed, removed or restored document's own, a retired document's (its `ref_key` after the
 *  owner's `/`), an edited or a deleted comment's document's
 *  (`artifact_slug`, which the read of a deleted comment's event keeps beside its delete marks),
 *  and an edited ask's document's, the one its anchor quotes (`anchor_artifact`), for an edit
 *  through the ask's own route or a document version's rewording of a block ask, whose event the
 *  document's settlement writes with it (`documentAskEvent` in the server's `docs/ask_blocks.go`),
 *  the one that holds its typed block (`block_artifact`), or for an approval request's rewording
 *  the one it asks approval of (`approval_artifact`, which the server's read of the event log
 *  attaches to every ask event carrying `approval`), each the document the ask is on. Three events
 *  carry none, and name the document by its id alone, which no address is written with: a new
 *  version, a comment's edit written before `artifact_slug` existed, and the edit of a question
 *  asked of the document as a whole, with no anchor, no block and no approval. */
function projectDocumentSlug(event: DispatchEvent): string | undefined {
  switch (event.type) {
    case "artifact.created":
    case "artifact.removed":
    case "artifact.restored":
    case "artifact.renamed":
      return event.payload.artifact.slug;
    case "document.retired": {
      const slash = event.payload.ref_key.indexOf("/");
      return slash === -1 ? undefined : event.payload.ref_key.slice(slash + 1);
    }
    case "ask.edited":
      return (
        event.payload.anchor_artifact?.slug ??
        event.payload.block_artifact?.slug ??
        event.payload.approval_artifact?.slug
      );
    case "comment.edited":
    case "comment.deleted":
      return event.payload.artifact_slug;
    default:
      return undefined;
  }
}

/**
 * Which addresses `event` can change the words or the name under, or undefined for an event on
 * neither an issue nor a project document. An issue's event is on the issue or on something it
 * owns - a comment, an ask, a message, a document and its blocks - each written under
 * `dispatch://<KEY>`, with `/` or `#` next. The issue's own address, `dispatch://<KEY>`, is
 * named by the issue's title and its status and by nothing else, since the names read names an
 * issue by its title and its status alone and every other target by its own words, a document by
 * its name and a block by its text (the server's `refs.TargetNames`). So a write of the issue
 * itself (`issue.updated`, `issue.closed`) is on that one address, and every other event is on
 * the addresses under it and never on that one, since none of them changes the title or the
 * status: a child's page cites its parent by its bare address, and a new version of the parent's
 * spec leaves the name of that address as it was. A project
 * document's event is on the document or on an ask, a comment or a block of it, each written
 * under `dispatch://<PROJECT>/artifact/<slug>`, with `@`, `/` or `#` next. An event whose payload
 * carries that slug (`projectDocumentSlug`) is on those addresses, and one that names the
 * document by its id alone, as `projectDocumentSlug` lists, is on the addresses of every document
 * of the project.
 */
function eventAddresses(event: DispatchEvent): ((address: string) => boolean) | undefined {
  if (event.issue_key !== null) {
    const issue = buildDispatchReference({ key: event.issue_key, kind: "issue" });
    if (event.type === "issue.updated" || event.type === "issue.closed") {
      return (address) => address === issue;
    }
    return (address) => address !== issue && addressUnder(address, issue, "/#");
  }
  const project = event.project;
  if (event.artifact_id === null || event.artifact_id === undefined || project === undefined) {
    return undefined;
  }
  const slug = projectDocumentSlug(event);
  if (slug === undefined) {
    const documents = buildDispatchReference({ kind: "document", project, slug: "" });
    return (address) => address.startsWith(documents);
  }
  const document = buildDispatchReference({ kind: "document", project, slug });
  return (address) => addressUnder(address, document, "@/#");
}

/**
 * Whether an address names the post a correction (`POST_CORRECTIONS`) is of, the post itself or a
 * block of it, as GET /api/v1/reference-targets reads the address; undefined for every other
 * event, and for a correction whose payload names no post by an id Dispatch stores (`id`,
 * `STORED_ID`), which no address can name. The read names a comment and a message by the id the
 * address writes, whatever owner it is written under: in the issue's form
 * (`dispatch://<KEY>/comment/<id>`, `dispatch://<KEY>/message/<id>`), in a project document's
 * (`dispatch://<PROJECT>/artifact/<slug>/comment/<id>`, with or without a version after the
 * slug), and as a block's (`…#b-<block id>`, pinned or not). That id is the post's whole id as it
 * is stored: the server looks the post up by that text, so an id spelled any other way, in upper
 * case or without its hyphens, names nothing. An id written short - a hex digit, then seven or
 * more hex digits or hyphens, read without case, and no whole id (`isIdPrefix`) - names the post
 * only in an address under what the post is on (`eventAddresses`): the server resolves a short id
 * among the items of the owner the address names and no other, so the same prefix under another
 * owner names one of that owner's items or nothing. An address that writes no post's id - an
 * issue, a document, a block of a document - names no post. A dashboard URL, which the server
 * reads too, is not read here: the issue page names every read by its `dispatch://` address.
 */
export function correctedPostAddresses(
  event: DispatchEvent
): ((address: string) => boolean) | undefined {
  const kind = POST_CORRECTIONS[event.type];
  const id = payloadString(event, "id");
  if (kind === undefined || id === undefined || !STORED_ID.test(id)) {
    return undefined;
  }
  const owned = eventAddresses(event);
  return (address) => {
    const route = parseNodeReference(address);
    const item = route === undefined ? undefined : routeItem(route);
    if (item?.kind !== kind) {
      return false;
    }
    return (
      item.id === id ||
      (isIdPrefix(item.id) && id.startsWith(item.id.toLowerCase()) && owned?.(address) === true)
    );
  };
}

/**
 * Every names read whose key (`["reference-targets", <sorted addresses>]`) holds an address
 * `event` can change the words under (`eventAddresses`), one that names the post a correction is
 * of under any owner (`correctedPostAddresses`), or one written in a form other than
 * `dispatch://` and its owner, which could name anything and so is refreshed for rather than
 * missed. An event on neither an issue nor a project document refreshes every names read.
 */
function namesReadsNaming(event: DispatchEvent): RefreshTarget[] {
  const touched = eventAddresses(event);
  if (touched === undefined) {
    return [{ queryKey: ["reference-targets"] }, prioritiesCiting(() => true)];
  }
  const post = correctedPostAddresses(event);
  const names = (address: unknown) =>
    typeof address === "string" &&
    (!address.startsWith("dispatch://") || touched(address) || post?.(address) === true);
  return [
    {
      queryKey: ["reference-targets"],
      when: (_data, query) => rowsOf<unknown>(query.queryKey[1]).some(names),
    },
    prioritiesCiting(names),
  ];
}

/**
 * Every priorities read (`["priorities"]`) whose descriptions cite an address `names` holds, as
 * the read answers each reference a description cites (`description_references`, the batched
 * reference read's answer). The priority page and the priorities table draw each of those titles
 * from that answer, and the description's editor reads none of them again (`referenceSeed`), so a
 * change of the words under a cited address reads the priorities again, or the title keeps the
 * words it had when the page loaded. A read whose descriptions cite nothing the event changes is
 * not read again.
 */
function prioritiesCiting(names: (address: unknown) => boolean): RefreshTarget {
  return {
    queryKey: ["priorities"],
    when: (data) =>
      rowsOf<unknown>(field(data, "priorities")).some((row) =>
        rowsOf<unknown>(field(row, "description_references")).some((member) =>
          names(field(member, "ref"))
        )
      ),
  };
}

/**
 * Which names reads (`referenceTargetsQuery`, `["reference-targets", <sorted addresses>]`) an
 * event refreshes: those whose key holds an address it changes the words under, on an edit or a
 * delete of a comment or an issue message (its body, which a delete empties, and the marks the
 * read answers for the post, `edited_at`, `deleted_at` and `deleted_by`), an ask's edit (its
 * question) and a document's new version (its blocks' words), and none on any other event. The
 * issue page's names reads are kept fresh by events (`reference-target.ts`'s `EVENT_FRESH`),
 * never by their age, and a names read's key is the set of addresses it names, so a page that
 * comes to hold another set reads again under a key of its own: only a change of words under the
 * same address needs a rule.
 * An issue's write that changes its title or its status (`issue.updated` naming `title`,
 * `status` or `closed_at` among its changes - a reopen among them - or naming none, as an older
 * server sends it, and every `issue.closed`) renames the issue's own address, since a names read
 * names an issue by its title and answers its status beside it (a status change costs the reads a
 * title change costs), so it refreshes the reads naming that address, and only those
 * (`eventAddresses`).
 * A document's creation (`artifact.created`) gives words to an address a page cited before the
 * document existed, its rename (`artifact.renamed`) moves the name the read answers for an
 * address to the document, its delete (`artifact.removed`) marks the address to it and every
 * address to its blocks deleted, and its restore (`artifact.restored`) takes the mark off again
 * and gives its blocks back their words, so each refreshes them too.
 *
 * Of the names reads the app holds, each event refreshes those whose key holds an address it can
 * change: one of the issue or the project document it is on (`eventAddresses`), and, for a
 * post's correction, one that names the post by its id under any owner
 * (`correctedPostAddresses`). The test reads the query's key, not the page's issue, since a
 * page's words can cite another issue's target. Every address the issue page names a read by is
 * written `dispatch://` and its owner (`treeReferences`): a node's own, a chip's, each one its
 * words cite, a bare key asked as its issue's own address, and an item id or a block id written
 * short still under its owner. So the key alone ties each address to what owns it, but for a
 * comment's or a message's whole id: the server names a post by that id whatever owner the
 * address is written under, so a page on CORE-2 whose words cite a CORE-1 comment as
 * `dispatch://CORE-2/comment/<id>` holds that comment's words under a CORE-2 address. A comment
 * or ask event on neither an issue nor a project document never reaches this rule:
 * `documentTargets` refuses it first, and the feed then refreshes every read the app holds. A
 * message correction always carries its issue, since the server refuses to correct any other
 * message (`message_corrections.go`).
 *
 * A person's edit of a document (`artifact.human_edited`) is none of them: it is the notice sent
 * once the document has been quiet after those edits, each of which wrote a version that sent
 * its own `artifact.version` (the notice's branch of `ownerTargets`), so it changes no text. A
 * post's correction is on what owns the post: a comment's on its issue, or on the project
 * document it belongs to, whose slug its payload carries (`projectDocumentSlug`), and a
 * message's on its issue, since the server corrects an issue message and refuses any other. So
 * each reaches every names read whose key names anything of that owner, the post and its blocks
 * among them, and every one whose key names the post or a block of it by its whole id under
 * another owner, and no other: an id written short under another owner names one of that
 * owner's items or nothing.
 * The search palette's answers, which a post's words are kept under too, are keyed by no
 * address, so a correction reads every one of them again (`POST_CORRECTIONS`).
 *
 * The feed is the workspace's (`api/event-feed.ts`): these events arrive for every issue and
 * project document of the workspace, a document's new version above all, and one that can
 * change no address a names read the app holds names costs nothing. One that can change an
 * address a read's key holds - an event of the open issue itself, whose tree holds its
 * addresses, or of an issue or a project document its words cite - costs one read per such
 * query the app holds and renders (one request per batch of its addresses, which no ordinary
 * issue passes), at most two for an open issue page - the tree's own and the one naming what a
 * typed block's words cite (`useIssueTree`) - and marks stale one the app holds and renders not.
 * A project document's event that names the document by its id alone (`projectDocumentSlug`)
 * reaches a read naming any document of its project, since it does not carry the slug its
 * addresses are written with (`eventAddresses`). It refreshes through the same `refreshQueries`
 * every other rule does, so a read already out, or begun under a second ago, is fetched again
 * once those rules allow; since the rule tests the read's key against the answer that lands, a
 * first read out at the event that then fails holds no answer to test and is not read again by
 * it, and window focus or a later event reads it again (`refetchFailedOnFocus`). A refetch that
 * fails keeps the answer it would have replaced, so a post's correction writes its own marks
 * into each answer the cache holds as it arrives (`markCorrectedPost`): a read that then fails
 * names a deleted post by the deleted line and an edited one with its mark. An answer that a
 * read already out at an event lands was composed before it, and a refetch of it that fails
 * keeps it, which stands for every refresh but a correction's own facts: the feed puts each
 * answer it marks over every read of that query still out, and reads the query again
 * (`replaceQueryData`), and keeps a correction while a read out at its arrival of a query it
 * marked nothing in is out, writing its marks into the answer that read lands (`keepCorrection`
 * in `corrected-post.ts`).
 */
function referenceNameTargets(event: DispatchEvent): RefreshTarget[] {
  switch (event.type) {
    case "artifact.created":
    case "artifact.removed":
    case "artifact.restored":
    case "artifact.renamed":
    case "artifact.version":
    case "document.retired":
    case "ask.edited":
    case "comment.edited":
    case "comment.deleted":
    case "message.edited":
    case "message.deleted":
    case "issue.closed":
      return namesReadsNaming(event);
    case "issue.updated": {
      const changes = issueChanges(event);
      return changes === undefined ||
        changes.has("title") ||
        changes.has("status") ||
        changes.has("closed_at")
        ? namesReadsNaming(event)
        : [];
    }
    default:
      return [];
  }
}

/**
 * The reads one event of the feed can change, each a query key (a prefix unless `exact`) and, where
 * only some of a family's reads can have moved, a test of the read's data. `signedInLogin` is the
 * viewer's: the per-viewer events and the Replies rule read it.
 */
export function eventRefreshTargets(event: DispatchEvent, signedInLogin?: string): RefreshTarget[] {
  const targets = [...ownerTargets(event, signedInLogin), ...changedReferenceTargets(event)];
  targets.push(...pageReadRefreshTargets(event, signedInLogin));
  targets.push(...referenceNameTargets(event), ...questionMapTargets(event));
  const threadsIssue = askThreadsIssue(event);
  if (threadsIssue !== null) {
    targets.push(askThreadsOn(threadsIssue));
  }
  if (POST_CORRECTIONS[event.type] !== undefined) {
    targets.push(SEARCH_ANSWERS);
  }
  return targets;
}
