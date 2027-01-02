import type {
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
} from "@legion/contracts";
import { isLegionDaemonSession } from "@legion/contracts/actor-label";
import type {
  ArchitectureTree,
  ArchitectureTreeComponent,
  ArchitectureTreeIssueRef,
  IssueTimeline,
  MilestoneRead,
} from "@legion/contracts/dispatch-api-v2";
import { ISSUE_KEY_PATTERN } from "@legion/contracts/dispatch-block-ref";
import { isIdPrefix } from "@legion/contracts/dispatch-text-rules";
import { PROJECT_KEY_PATTERN } from "@legion/contracts/dispatch-tools-constants";
import { partialMatchKey, type QueryClient, type QueryState } from "@tanstack/react-query";
import { askProject } from "../features/inbox/list-row";
import { routeItem } from "../features/refs/block-reference";
import { edgeCase } from "../features/refs/edge-names";
import { knownSessionQuery } from "../features/refs/known-sessions";
import { buildDispatchReference, parseNodeReference } from "../features/refs/routes";
import { issueProject } from "../lib/issue-key";
import { checkInsKey, checkInThreadsKey, issueCheckInQuery } from "./check-ins";
import { isArtifactDeleted } from "./client";
import { doneIssuesKey } from "./done-issues";
import { issueRowsIn } from "./issue-list-refresh";
import { issueQueryListKey } from "./issue-query";
import { pageReadRefreshTargets } from "./page-read-refresh";
import {
  agentCommentsQuery,
  artifactReviewsQuery,
  heldIssueQuery,
  inboxKey,
  inboxThreadsKey,
  myAsksKey,
  myInboxKey,
  myRepliesKey,
  projectAccessQuery,
  projectArchitectureSourcesQuery,
  projectDefaultAssigneesQuery,
  projectLabelsQuery,
  projectsQuery,
  userAgentStateQuery,
  userStateQuery,
} from "./queries";
import {
  answeredNotFound,
  type RefreshCheck,
  type RefreshTarget,
  type RowNames,
} from "./query-refresh";
import type { AgentCommentRow, ShownArtifact } from "./read-shapes";
import { isViewer } from "./write-events";

const projectsKey = projectsQuery().queryKey;
const pinnedKey = ["issues", "pinned"] as const;
const documentIssueQueries: RefreshTarget = { queryKey: issueQueryListKey };

const ASK_COUNTS: RefreshTarget = { queryKey: myAsksKey };

const INBOX_AND_ASK_COUNTS: readonly RefreshTarget[] = [{ queryKey: inboxKey }, ASK_COUNTS];

const STORED_ID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/;

function field(value: unknown, key: string): unknown {
  return typeof value === "object" && value !== null ? Reflect.get(value, key) : undefined;
}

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
        query.queryKey[0] !== "referenced-by-count" &&
        query.queryKey.slice(1).some((part) => keyPartNames(part, issue, document)),
    },
    ...referencePanels(
      (node) =>
        (issue !== undefined && node.issue_key === issue) ||
        (document !== undefined &&
          ((node.kind === "artifact" && node.id === document) ||
            (node.parent?.kind === "artifact" && node.parent.id === document)))
    ),
    ...content,
  ];
}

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

function issueContentTargets(issue: string): RefreshTarget[] {
  const ownedBy = (data: unknown) => field(data, "issue_key") === issue;
  return contentTargets(ownedBy, ownedBy, (data, _query, client) => {
    const id = field(data, "document");
    return typeof id === "string" && cachedIssueDocumentIds(issue, client).includes(id);
  });
}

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

function cachedIssueDocumentIds(issue: string, client: QueryClient | undefined): string[] {
  return [
    ...new Set(
      [
        ...(client?.getQueryData<IssueReferenceSummary>(["issue-summary", issue])?.documents ?? []),
        ...(client?.getQueryData<IssueDetails>(["issue", issue])?.artifacts ?? []),
        ...(client?.getQueryData<IssueDetails>(["issue", issue, "full"])?.artifacts ?? []),
        ...(client?.getQueryData<Artifact[]>(["artifacts", issue]) ?? []),
      ].map((document) => document.id)
    ),
  ];
}

function payloadValue(event: DispatchEvent, key: string): unknown {
  return field(event.payload, key);
}

function payloadString(event: DispatchEvent, key: string): string | undefined {
  const value = payloadValue(event, key);
  return typeof value === "string" ? value : undefined;
}

function payloadStrings(event: DispatchEvent, key: string): readonly string[] | undefined {
  const value = payloadValue(event, key);
  return Array.isArray(value)
    ? value.filter((item): item is string => typeof item === "string")
    : undefined;
}

function payloadArray(event: DispatchEvent, key: string): readonly unknown[] {
  const value = payloadValue(event, key);
  return Array.isArray(value) ? value : [];
}
export function rowsOf<Row>(data: unknown): readonly Row[] {
  return Array.isArray(data) ? (data as Row[]) : [];
}

function pinnedRow(key: string): RefreshTarget {
  return {
    exact: true,
    queryKey: pinnedKey,
    when: (data) => rowsOf<IssueSummary>(data).some((issue) => issue.key === key),
  };
}

function issueSummaryOf(key: string, event: DispatchEvent): RefreshTarget {
  const target = { exact: true, queryKey: ["issue-summary", key] } as const;
  return event.type === "issue.created"
    ? target
    : { ...target, when: (_data, query) => !answeredNotFound(query) };
}

function inboxRowsOf(key: string, matches?: (row: InboxRow) => boolean): RefreshTarget {
  return {
    queryKey: inboxKey,
    when: (data) =>
      rowsOf<InboxRow>(data).some((row) => row.issue_key === key && (matches?.(row) ?? true)),
  };
}

function inboxRowOfAsk(id: string): RefreshTarget {
  return {
    queryKey: inboxKey,
    when: (data) => rowsOf<InboxRow>(data).some((row) => row.id === id),
  };
}

function openWithoutExplicitRecipient(ask: Pick<Ask, "asked_of" | "state">): boolean {
  return ask.state === "open" && ask.asked_of === null;
}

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

const DOCUMENT_ASK_LISTS_DECIDED_BY_DEFAULT: RefreshTarget = {
  queryKey: ["artifact"],
  when: (data, query) =>
    query.queryKey.length === 3 &&
    query.queryKey[2] === "asks" &&
    rowsOf<Ask>(data).some(openWithoutExplicitRecipient),
};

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

function threadAskProject(ask: AskRead["ask"]): string | undefined {
  if (ask.issue_key !== null) return issueProject(ask.issue_key);
  return ask.anchor_artifact?.project ?? ask.approval_artifact?.project;
}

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

function askThreadsDecidedByAssignee(key: string): RefreshTarget {
  return {
    queryKey: ["ask-thread"],
    when: (data) => {
      const ask = (data as AskRead | undefined)?.ask;
      return ask !== undefined && ask.issue_key === key && openWithoutExplicitRecipient(ask);
    },
  };
}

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

function inboxThreadRowsOf(key: string, matches?: (row: MyReplyRow) => boolean): RefreshTarget {
  return inboxThreadRowsWhere(
    (row) => row.kind !== "agent" && row.issue?.key === key && (matches?.(row) ?? true)
  );
}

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

function gateMayUse(artifactId: string) {
  return ({ approval_gate }: Pick<InboxRow, "approval_gate">): boolean =>
    approval_gate?.some((line) => line.artifact_id == null || line.artifact_id === artifactId) ===
    true;
}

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

type NodeTest = (node: GraphReferences["node"]) => boolean;

type EdgeTest = (edge: GraphEdge) => boolean;

function heldPagesChosen(data: unknown, node: NodeTest, edge: EdgeTest | undefined): boolean {
  const pages = rowsOf(field(data, "pages"));
  const issue = field(pages[0], "node");
  if (typeof issue !== "object" || issue === null) return false;
  if (node(issue as GraphReferences["node"])) return true;
  return (
    edge !== undefined && pages.some((page) => rowsOf<GraphEdge>(field(page, "items")).some(edge))
  );
}

const countOfNoHeldPage: RefreshCheck = (_data, query, client) => {
  const [, reference, surface] = query.queryKey;
  const pages = client?.getQueryData(["referenced-by", reference, surface]);
  return rowsOf(field(pages, "pages")).length === 0;
};

function referencePanels(node: NodeTest, edge?: EdgeTest): RefreshTarget[] {
  return [
    {
      queryKey: ["references", "to"],
      when: (data) => {
        const read = data as GraphReferences | undefined;
        return (
          read !== undefined &&
          (node(read.node) || (edge !== undefined && (read.edges ?? []).some(edge)))
        );
      },
    },
    {
      queryKey: ["referenced-by"],
      when: (data) => heldPagesChosen(data, node, edge),
    },
    { queryKey: ["referenced-by-count"], when: countOfNoHeldPage },
  ];
}

function referencePanel(reference: string): RefreshTarget[] {
  return [
    {
      queryKey: ["references", "to", reference],
      when: (_data, query) => query.queryKey.length === 3 || query.queryKey[3] === "node",
    },
    { queryKey: ["referenced-by", reference] },
    { queryKey: ["referenced-by-count", reference], when: countOfNoHeldPage },
  ];
}

const EVERY_REFERENCED_BY_LIST: readonly RefreshTarget[] = [
  { queryKey: ["referenced-by"] },
  { queryKey: ["referenced-by-count"], when: countOfNoHeldPage },
];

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

function askEventId(event: DispatchEvent): string | undefined {
  return event.type === "ask.follower_added" || event.type === "ask.follower_removed"
    ? payloadString(event, "ask_id")
    : payloadString(event, "id");
}

function appendAskReads(targets: RefreshTarget[], event: DispatchEvent): void {
  const id = askEventId(event);
  if (id !== undefined) {
    targets.push({ queryKey: ["ask", id] }, { queryKey: ["ask-thread", id] });
  }
}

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
      targets.push(...postBlockReads(id));
    }
    if (event.type === "comment.delivery") {
      targets.push({
        queryKey: ["comment"],
        when: (data) => rowsOf(field(data, "replies")).some((reply) => field(reply, "id") === id),
      });
    }
  }
  const found =
    event.type === "comment.delivery"
      ? event.payload.session_id
      : event.type === "comment.answered" && event.actor.kind === "session"
        ? event.actor.id
        : null;
  if (found !== null) {
    targets.push({
      exact: true,
      queryKey: knownSessionQuery(found).queryKey,
      when: (data) => field(data, "known") !== true,
    });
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

function appendCommentConversations(targets: RefreshTarget[], event: DispatchEvent): void {
  const direct = payloadString(event, "direct_session_id");
  if (direct !== undefined) appendAgentConversation(targets, `session:${direct}`);
  targets.push(conversationsHolding(payloadString(event, "id"), payloadString(event, "reply_to")));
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

export function isBlockOfPost(node: string, id: string): boolean {
  return node.startsWith(`comment/${id}#`) || node.startsWith(`message/${id}#`);
}

function postBlockReads(id: string): RefreshTarget[] {
  return referencePanels((node) => node.kind === "block" && isBlockOfPost(node.id, id));
}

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

const BLOCK_READS: ReadonlySet<unknown> = new Set(["coverage", "references", "results"]);

/** The reads that can still show the blocks a document had before its newest text was indexed. An answer that was
 *  behind names its documents in `index_owed`, and they can be another issue's. */
function indexedDocumentTargets(id: string): RefreshTarget[] {
  const ofDocument: RefreshCheck = (data, { queryKey }, client) => {
    const owed = field(data, "index_owed");
    return (
      field(owed, "more") !== undefined ||
      rowsOf(field(owed, "documents")).some((document) => field(document, "artifact_id") === id) ||
      (typeof queryKey[1] === "string" && cachedIssueDocumentIds(queryKey[1], client).includes(id))
    );
  };
  return [
    {
      queryKey: ["issue"],
      when: (data, query, client) =>
        BLOCK_READS.has(query.queryKey[2]) && ofDocument(data, query, client),
    },
    { queryKey: ["decisions"], when: ofDocument },
    {
      queryKey: ["reference-targets"],
      when: (data) => rowsOf<unknown>(field(data, "targets")).some(targetOwesItsIndex),
    },
    prioritiesCiting(targetOwesItsIndex),
  ];
}

function targetOwesItsIndex(target: unknown): boolean {
  return field(target, "index_owed") === true;
}

function readsHoldingDocument(id: string): RefreshTarget[] {
  const isDocument = (node: Pick<GraphEdge["node"], "id" | "kind" | "parent">) =>
    (node.kind === "artifact" && node.id === id) ||
    (node.kind === "block" && node.parent?.kind === "artifact" && node.parent.id === id);
  return [
    ...referencePanels(isDocument, (edge) => isDocument(edge.node)),
    {
      queryKey: ["issue"],
      when: (data, query) => {
        if (query.queryKey[2] !== "references") {
          return false;
        }
        if (
          query.queryKey[3] === "out" ||
          query.queryKey[3] === "in" ||
          field(data, "references_count") !== undefined
        ) {
          return true;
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

const RESTORED_GRAPH_READS: readonly RefreshTarget[] = [
  { queryKey: ["references", "to"] },
  ...EVERY_REFERENCED_BY_LIST,
  {
    queryKey: ["issue"],
    when: (_data, query) => query.queryKey[2] === "references",
  },
];

function appendRepliedBlock(targets: RefreshTarget[], event: DispatchEvent): void {
  const replied = payloadValue(event, "reply_block");
  const node = field(replied, "node");
  if (typeof node === "string") {
    targets.push(...referencePanels((held) => held.kind === "block" && held.id === node));
  }
}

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

function appendPersonPages(targets: RefreshTarget[], event: DispatchEvent): void {
  if (POST_CORRECTIONS[event.type] === true) {
    targets.push({ queryKey: ["people"] });
  }
}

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
      targets.push(...referencePanels((node) => node.kind === "artifact" && node.id === id));
    }
  }
}

function isAskEvent(event: DispatchEvent) {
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

function movesOpenAsks(event: DispatchEvent): boolean {
  return (
    event.type === "ask.opened" ||
    event.type === "ask.answered" ||
    event.type === "ask.resolved" ||
    event.type === "block.repaired" ||
    event.type === "block.invalid"
  );
}

function isCommentLikeEvent(event: DispatchEvent) {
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

function inboxAskEventTarget(event: DispatchEvent): RefreshTarget {
  const rowOnly =
    (event.type === "ask.edited" && event.payload.kind === "question") ||
    event.type === "ask.anchor_refreshed" ||
    event.type === "ask.follower_added" ||
    event.type === "ask.follower_removed" ||
    event.type === "ask.rewriting" ||
    event.type === "ask.rewrite_failed";
  const id = rowOnly ? askEventId(event) : undefined;
  return id === undefined ? { queryKey: inboxKey } : inboxRowOfAsk(id);
}

function movesDocumentInboxRows(event: DispatchEvent): boolean {
  return (
    event.type === "artifact.approved" ||
    event.type === "artifact.changes_requested" ||
    event.type === "block.repaired" ||
    event.type === "block.invalid"
  );
}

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

function conversationsHolding(...posts: readonly (string | undefined)[]): RefreshTarget {
  return {
    queryKey: ["agents"],
    when: (data, { queryKey }) =>
      queryKey.length === 3 &&
      queryKey[2] === "comments" &&
      rowsOf<AgentCommentRow>(data).some((row) =>
        [row, ...(row.replies ?? [])].some((post) => posts.includes(post.id))
      ),
  };
}

function appendWithdrawalConversations(
  targets: RefreshTarget[],
  sessionId: string,
  postId: string
): void {
  targets.push(
    { exact: true, queryKey: agentCommentsQuery(sessionId).queryKey },
    conversationsHolding(postId)
  );
}

function isMessageEvent(event: DispatchEvent) {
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

function appendMovedPostReads(targets: RefreshTarget[], event: DispatchEvent): void {
  const id = payloadString(event, "id") ?? payloadString(event, "message_id");
  if (id !== undefined) {
    targets.push({ queryKey: ["comment", id] });
    if (event.type === "message.edited" || event.type === "message.deleted") {
      targets.push(...postBlockReads(id));
    }
  }
  const answered = payloadString(event, "in_reply_to");
  if (answered !== undefined) {
    targets.push({ queryKey: ["comment", answered] });
  }
}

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

function issueChanges(event: DispatchEvent): ReadonlySet<string> | undefined {
  const changed = payloadStrings(event, "changed");
  return changed === undefined ? undefined : new Set(changed);
}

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

function movesIssueCounts(event: DispatchEvent): boolean {
  if (event.type !== "issue.updated")
    return event.type === "issue.created" || event.type === "issue.closed";
  return issueChanges(event)?.has("status") !== false;
}

const EVERY_ISSUE_MAP: RefreshTarget = { queryKey: ["issue-map"] };

function issueMapTargets(ancestors: readonly string[], key: string): RefreshTarget[] {
  return [...ancestors, key].map((owner) => ({ exact: true, queryKey: ["issue-map", owner] }));
}

function rowsNamedBy(event: DispatchEvent, key: string): RowNames | undefined {
  const ancestors = payloadStrings(event, "ancestors");
  const written = event.type === "issue.updated" || event.type === "issue.closed";
  if (ancestors === undefined && (written || event.type === "issue.created")) return undefined;
  const changes = issueChanges(event);
  const reachesBelow =
    written &&
    (changes === undefined ||
      ["advances", "components", "parent", "repo"].some((field) => changes.has(field)));
  return { keys: [key, ...(ancestors ?? [])], roots: reachesBelow ? [key] : [] };
}

const PRIORITY_ISSUES_LIST = ["priority-issues", "list"];

function listsIssue(key: string): (data: unknown) => boolean {
  return (data) =>
    ((data as { issues?: readonly { key: string }[] } | undefined)?.issues ?? []).some(
      (issue) => issue.key === key
    );
}

function listIsCut(data: unknown): boolean {
  const read = data as { issues?: readonly unknown[]; total?: number } | undefined;
  return (read?.total ?? 0) > (read?.issues?.length ?? 0);
}

const milestoneReads: RefreshTarget = {
  queryKey: ["issue"],
  matchesKey: (key) => key.length === 3 && key[2] === "milestones",
};

function milestoneRows(match: (row: MilestoneRead) => boolean): RefreshTarget {
  return { ...milestoneReads, when: (data) => rowsOf<MilestoneRead>(data).some(match) };
}

function issueWriteTargets(
  event: DispatchEvent,
  key: string,
  project: string | undefined,
  viewer: string | undefined,
  rows: RowNames | undefined
): RefreshTarget[] {
  const changes = issueChanges(event);
  const moved = (field: string) => changes === undefined || changes.has(field);
  const priorityMoved = moved("priority") || moved("resolved_priority") || moved("priority_from");
  const created = event.type === "issue.created";
  const closed = event.type === "issue.closed";
  const ancestors = payloadStrings(event, "ancestors");
  const targets: RefreshTarget[] = [];
  if (
    created ||
    closed ||
    priorityMoved ||
    moved("parent") ||
    moved("status") ||
    moved("labels") ||
    moved("closed_at")
  ) {
    targets.push({ ...documentIssueQueries, rows });
  }

  if (changes === undefined || ancestors === undefined) {
    targets.push({ queryKey: ["issue"] }, EVERY_ISSUE_MAP);
  } else if (!created && (moved("parent") || moved("components") || moved("repo"))) {
    targets.push({ queryKey: ["issue"] });
    targets.push(...(moved("parent") ? [EVERY_ISSUE_MAP] : issueMapTargets(ancestors, key)));
  } else {
    for (const ancestor of ancestors) {
      targets.push({ exact: true, queryKey: ["issue", ancestor] });
      targets.push({ exact: true, queryKey: ["issue", ancestor, "full"] });
    }
    targets.push(...issueMapTargets(ancestors, key));
  }

  const titleOrStatus = moved("title") || moved("status");
  if (titleOrStatus) {
    targets.push(issueSummaryOf(key, event));
  }
  if (created || closed || titleOrStatus || moved("rank")) {
    targets.push({ queryKey: ["agents", "issue-picker"] });
  }
  if (!created && (titleOrStatus || moved("rank"))) {
    targets.push(pinnedRow(key));
  }
  if (!created && (closed || moved("status") || moved("closed_at"))) {
    targets.push({ exact: true, queryKey: issueCheckInQuery(key).queryKey });
  }
  if (
    !created &&
    (closed ||
      moved("title") ||
      moved("status") ||
      moved("closed_at") ||
      priorityMoved ||
      moved("assignee") ||
      moved("parent") ||
      moved("labels"))
  ) {
    targets.push(inboxThreadRowsOf(key));
  }

  if (!created) {
    if ((moved("closed_at") && !closed) || (moved("assignee") && namesViewer(event, viewer))) {
      targets.push({ queryKey: inboxKey });
    } else if (
      closed ||
      moved("title") ||
      moved("status") ||
      priorityMoved ||
      moved("assignee") ||
      moved("parent") ||
      moved("labels")
    ) {
      targets.push(inboxRowsOf(key));
    }
  }
  if (
    !created &&
    (closed || moved("closed_at") || (moved("assignee") && namesViewer(event, viewer)))
  ) {
    targets.push(ASK_COUNTS);
  }

  if (!created && moved("assignee")) {
    targets.push(askThreadsDecidedByAssignee(key), { queryKey: ["me", "answers"] });
  }

  if (closed || (created ? changes === undefined : moved("closed_at"))) {
    targets.push({ queryKey: projectsKey });
  }
  if (project !== undefined) {
    if (moved("labels")) {
      targets.push({ exact: true, queryKey: projectLabelsQuery(project).queryKey });
    } else if (moved("status") || moved("rank")) {
      const names = payloadStrings(event, "labels");
      targets.push({
        exact: true,
        queryKey: projectLabelsQuery(project).queryKey,
        when: (data) => {
          if (!Array.isArray(data)) return true;
          if (data.length < 2 || names?.length === 0) return false;
          // A status or rank change matters only when two options tie in the picker.
          return data.some((label: unknown, index) => {
            if (typeof label !== "string" || names?.includes(label) === false) return false;
            const spelling = label.trim();
            const key = spelling.toLowerCase();
            return data.some((other: unknown, otherIndex: number) => {
              if (otherIndex === index || typeof other !== "string") return false;
              const otherSpelling = other.trim();
              return (
                otherSpelling.toLowerCase() === key || spelling.localeCompare(otherSpelling) === 0
              );
            });
          });
        },
      });
    }
    if (moved("status") || moved("parent") || moved("components")) {
      targets.push({ queryKey: ["components", project] }, { queryKey: ["architecture", project] });
    } else if (!created) {
      targets.push(architectureListing(project, key));
    }
  }

  if (moved("advances") || moved("status") || moved("parent")) {
    targets.push({ queryKey: ["priorities"] }, { queryKey: ["issues", "advances"], rows });
  } else if (moved("rank")) {
    targets.push({ queryKey: ["issues", "advances"], rows });
  }
  const priority = payloadStrings(event, "labels")?.includes("priority");
  const shown = closed || moved("rank") || moved("title") || moved("status") || moved("closed_at");
  if (created ? priority !== false : moved("labels") && priority === undefined) {
    targets.push({ queryKey: PRIORITY_ISSUES_LIST });
  } else if (moved("labels") || shown) {
    targets.push({
      queryKey: PRIORITY_ISSUES_LIST,
      when: (data) => {
        const listed = listsIssue(key)(data);
        return (
          (moved("labels") && listed !== priority) ||
          (shown && listed) ||
          (moved("rank") && priority === true && listIsCut(data))
        );
      },
    });
  }

  if (moved("parent") || moved("blocked_by")) {
    const parent = payloadString(event, "parent");
    const blockers = payloadStrings(event, "blocked_by") ?? [];
    targets.push(
      ...referencePanels(
        (node) => node.kind === "issue" && (node.id === parent || blockers.includes(node.id)),
        (edge) =>
          edge.node.kind === "issue" &&
          edge.node.id === key &&
          ["child_of", "blocked_by"].includes(edgeCase(edge.kind, edge.node.kind))
      )
    );
  }
  return targets;
}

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
  const when: RefreshCheck = (data) => issueRowsIn(data).some(advancesIt) || advancesIt(data);
  targets.push(
    { queryKey: ["issues", "advances", id] },
    { queryKey: ["issues", "advances", "none"] },
    { queryKey: ["issue"], when },
    { queryKey: ["issues"], when },
    { queryKey: ["agents", "issue-picker"], when }
  );
  return targets;
}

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
  "check_in.changed": "none",
  "check_in.reminded": "none",
  "node.changed": "none",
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
  "controller.feed": "none",
  "decision.kept": "none",
  "deploy.recorded": "none",
  "deploy.written": "none",
  "document.retired": "none",
  "github_repository.invalidated": "none",
  "handoff.recorded": "none",
  "issue.claim_plan_changed": "none",
  "issue.claim_step_changed": "none",
  "issue.claimed": "none",
  "issue.closed": "none",
  "issue.created": "none",
  "issue.deployed": "none",
  "issue.eligibility_changed": "none",
  "issue.pull_request_attribution_changed": "none",
  "issue.pull_request_closed": "none",
  "issue.released": "none",
  "issue.role_failed": "none",
  "issue.role_holders_changed": "none",
  "issue.stopped": "none",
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
  "milestone.recorded": "none",
  "plan.recorded": "none",
  "priority.updated": "none",
  "project.access_changed": "access",
  "project.controller_changed": "none",
  "project.created": "none",
  "project.updated": "none",
  "pull_request.finalized": "none",
  "references.published": "none",
  "result.recorded": "none",
  "result.retracted": "none",
  "result.superseded": "none",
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
  "workflow.report.accepted": "none",
  "workflow.task.changed": "none",
  "workflow.task.github_readiness.changed": "none",
  "workflow.wait.acknowledged": "none",
  "workflow.wait.declared": "none",
};

const QUESTION_MAPS = ["references", "questions"] as const;

const DOCUMENT_MAPS = [...QUESTION_MAPS, "artifact"] as const;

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
      if (event.type !== "artifact.removed" && event.type !== "artifact.restored") {
        return [];
      }
      const document = event.payload.artifact.id;
      const targets: RefreshTarget[] = [
        { exact: true, queryKey: [...DOCUMENT_MAPS, document] },
        {
          queryKey: QUESTION_MAPS,
          when: (data) => (data as ReferenceQuestions | undefined)?.document === document,
        },
      ];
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

function movesLegionLabel(event: DispatchEvent): boolean {
  if (event.type !== "issue.updated" && event.type !== "issue.closed") return false;
  const change = payloadValue(event, "legion_label_change");
  return change === "added" || change === "removed";
}

function claimReadsOnDescendants(key: string, project: string | undefined): RefreshTarget {
  return {
    queryKey: ["issue"],
    matchesKey: (read) =>
      typeof read[1] === "string" &&
      read[1] !== key &&
      (read.length === 2 ||
        (read.length === 3 &&
          (read[2] === "full" ||
            read[2] === "steps" ||
            read[2] === "timeline" ||
            read[2] === "milestones"))),
    when: (_data, query, client) => {
      if (client === undefined) return true;
      let issue = query.queryKey[1];
      const seen = new Set<string>();
      while (typeof issue === "string" && !seen.has(issue)) {
        if (issue === key) return true;
        seen.add(issue);
        const held = client.getQueryState<IssueDetails>(heldIssueQuery(client, issue).queryKey);
        if (held?.data === undefined || held.isInvalidated || held.fetchStatus !== "idle") {
          return true;
        }
        if (project !== undefined && held.data.project !== project) return false;
        if (held.data.parent === null) return false;
        issue = held.data.parent;
      }
      return true;
    },
  };
}

function changesClaimPlanSource(event: DispatchEvent): boolean {
  switch (event.type) {
    case "issue.claim_plan_changed":
      return true;
    case "issue.closed":
    case "issue.updated":
      return movesLegionLabel(event);
    case "workflow.task.changed":
      return event.payload.task === "@plan";
    default:
      return false;
  }
}

function changesSteps(event: DispatchEvent): boolean {
  switch (event.type) {
    case "handoff.recorded":
    case "issue.claim_plan_changed":
    case "issue.claim_step_changed":
    case "issue.claimed":
    case "issue.closed":
    case "issue.released":
    case "workflow.report.accepted":
    case "workflow.task.changed":
      return true;
    case "issue.updated": {
      const changes = issueChanges(event);
      return (
        changesClaimPlanSource(event) ||
        changes === undefined ||
        changes.has("status") ||
        changes.has("route")
      );
    }
    default:
      return false;
  }
}

function movesChild(
  event: DispatchEvent
): event is Extract<DispatchEvent, { type: "child.added" | "child.removed" | "child.status" }> {
  return (
    event.type === "child.added" || event.type === "child.removed" || event.type === "child.status"
  );
}

function mayBeAncestor(client: QueryClient, ancestor: string, child: string): boolean {
  const seen = new Set<string>();
  let issue: string | null = child;
  while (issue !== null && !seen.has(issue)) {
    if (issue === ancestor) return true;
    seen.add(issue);
    const held: QueryState<IssueDetails> | undefined = client.getQueryState(
      heldIssueQuery(client, issue).queryKey
    );
    if (held?.data === undefined || held.isInvalidated || held.fetchStatus !== "idle") return true;
    issue = held.data.parent;
  }
  return issue !== null;
}

function timelinesListing(keys: readonly string[], claimChild?: string): RefreshTarget {
  return {
    queryKey: ["issue"],
    matchesKey: (queryKey) => queryKey.length === 3 && queryKey[2] === "timeline",
    when: (data, query, client) => {
      const timeline = data as IssueTimeline | undefined;
      if (timeline?.child_issues.some((child) => keys.includes(child.key))) return true;
      if (timeline === undefined || claimChild === undefined) return false;
      if (timeline.tasks?.some((task) => task.issue_key === claimChild)) return true;
      const issue = query?.queryKey[1];
      return (
        timeline.omitted_child_issues > 0 &&
        typeof issue === "string" &&
        issue !== claimChild &&
        client !== undefined &&
        mayBeAncestor(client, issue, claimChild)
      );
    },
  };
}

// The timeline counts the writes of sessions that Legion did not launch, and the server counts
// nearly every kind a session writes on an issue (timeline_write_types.go), so each reads again.
function writtenBySession(event: DispatchEvent): boolean {
  return event.actor.kind === "session" && !isLegionDaemonSession(event.actor.id);
}

function changesTimeline(event: DispatchEvent): boolean {
  if (movesChild(event)) return true;
  switch (event.type) {
    case "artifact.created":
    case "artifact.removed":
    case "artifact.renamed":
    case "artifact.restored":
    case "artifact.version":
    case "document.retired":
    case "issue.pull_request_attribution_changed":
    case "issue.pull_request_closed":
    case "pull_request.finalized":
    case "workflow.task.github_readiness.changed":
      return true;
    case "issue.updated": {
      const changes = issueChanges(event);
      return (
        changesSteps(event) || changes?.has("due_date") === true || changes?.has("title") === true
      );
    }
    default:
      return changesSteps(event);
  }
}

function changesListedTimeline(event: DispatchEvent): boolean {
  switch (event.type) {
    case "artifact.created":
    case "artifact.removed":
    case "artifact.renamed":
    case "artifact.restored":
    case "artifact.version":
    case "document.retired":
    case "issue.claim_plan_changed":
    case "issue.claim_step_changed":
    case "issue.closed":
    case "workflow.report.accepted":
    case "workflow.task.changed":
      return true;
    case "issue.updated": {
      const changes = issueChanges(event);
      return (
        changesClaimPlanSource(event) ||
        changes === undefined ||
        changes.has("title") ||
        changes.has("status")
      );
    }
    default:
      return false;
  }
}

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
    {
      queryKey: ["artifact-ref"],
      when: (data) => data === undefined || (data as Artifact).id === id,
    },
  ];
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
    targets.push(inboxAskEventTarget(event), ASK_COUNTS);
    appendAskReads(targets, event);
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
    const askId = payloadString(event, "ask_id");
    if (askId !== undefined) targets.push(inboxRowOfAsk(askId), ASK_COUNTS);
  }
  if (event.type === "artifact.approved" || event.type === "artifact.changes_requested") {
    targets.push({ queryKey: artifactReviewsQuery(id).queryKey });
  }
  if (movesDocumentInboxRows(event)) {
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
  if (event.type === "subscription.remove_requested" || event.type === "subscription.removed") {
    targets.push({ queryKey: ["subscribers", id] });
  }
  return targets;
}

function conversationTree(key: string): RefreshTarget {
  return { queryKey: ["conversation-tree", key] };
}

function rankOrderOnly(event: Extract<DispatchEvent, { type: "project.updated" }>): boolean {
  const changed = event.payload.changed;
  return changed?.length === 1 && changed[0] === "rank_order";
}

export const lostConnectionReads: readonly RefreshTarget[] = [
  { queryKey: issueQueryListKey, discardData: true },
  { queryKey: ["priority-issues"], discardData: true },
  {
    queryKey: ["issues", "project"],
    matchesKey: (key) => key[3] === "done" || key[3] === "count",
    discardData: true,
  },
  { queryKey: ["handoffs"], discardData: true },
  { queryKey: ["handoff"], discardData: true },
  {
    queryKey: ["events"],
    matchesKey: (key) =>
      (key.length === 3 && key[2] === "history") ||
      (key.length === 4 && key[2] === "margin-pinned"),
    discardData: true,
  },
  {
    queryKey: ["issue"],
    matchesKey: (key) =>
      key.length === 3 && (key[2] === "steps" || key[2] === "timeline" || key[2] === "milestones"),
    discardData: true,
  },
];

export const accessChangeReads: readonly RefreshTarget[] = [
  ...lostConnectionReads,
  { queryKey: ["issues", "advances"], discardData: true },
  { queryKey: checkInsKey, discardData: true },
  { queryKey: checkInThreadsKey, discardData: true },
  { queryKey: ["referenced-by"], discardData: true },
  { queryKey: ["referenced-by-count"], discardData: true },
  {
    queryKey: ["references", "to"],
    matchesKey: (key) => key[3] !== "node",
    discardData: true,
  },
  {
    queryKey: ["issue"],
    matchesKey: (key) => key[2] === "references",
    discardData: true,
  },
];

function ownerTargets(event: DispatchEvent, viewer: string | undefined): RefreshTarget[] {
  if (event.type === "project.updated" && rankOrderOnly(event)) {
    return [{ queryKey: projectsKey }];
  }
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
            { queryKey: projectDefaultAssigneesQuery().queryKey },
          ]
        : [
            { queryKey: ["issues"] },
            { queryKey: ["issue"] },
            {
              queryKey: inboxKey,
              when: (data: unknown) =>
                rowsOf<InboxRow>(data).some((row) => askProject(row) === event.project),
            },
            inboxThreadRowsWhere((row) => row.kind !== "agent" && row.project === event.project),
          ]),
    ];
  }
  if (event.type === "settings.repo_project.updated") {
    return [];
  }
  if (event.type === "settings.spec_source.updated") {
    return [];
  }
  if (event.type === "settings.project_default_assignee.updated") {
    const targets: RefreshTarget[] = [
      { queryKey: projectDefaultAssigneesQuery().queryKey },
      inboxRowsDecidedByDefault(event.payload.project),
      issueAskListsDecidedByDefault(event.payload.project),
      DOCUMENT_ASK_LISTS_DECIDED_BY_DEFAULT,
      askThreadsDecidedByDefault(event.payload.project),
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
      { queryKey: projectArchitectureSourcesQuery(event.project).queryKey },
      { queryKey: ["components", event.project] },
      { queryKey: ["architecture", event.project] },
    ];
  }
  if (event.type === "user_state.updated") {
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
    return isViewer(payloadString(event, "login"), viewer)
      ? [{ queryKey: userAgentStateQuery().queryKey }, { queryKey: myRepliesKey }]
      : [];
  }
  if (event.type === "user_thread_state.updated") {
    return isViewer(payloadString(event, "login"), viewer) ? [{ queryKey: myRepliesKey }] : [];
  }
  if (event.type === "references.published") {
    const document = payloadString(event, "artifact_id");
    return document === undefined ? [] : indexedDocumentTargets(document);
  }
  if (event.type === "check_in.reminded") {
    const { issue, thread_id: thread } = event.payload;
    return [
      { queryKey: issueCheckInQuery(issue).queryKey },
      inboxThreadRowsWhere((row) => row.thread_id === thread),
    ];
  }
  if (event.type === "step.recorded" || event.type === "plan.recorded") {
    const issue = event.payload.issue;
    return [
      {
        matchesKey: (key) => key[4] !== "every",
        queryKey: doneIssuesKey(event.project || issueProject(issue)),
      },
      { exact: true, queryKey: ["issue", issue, "timeline"] },
      timelinesListing([issue]),
      ...(event.type === "plan.recorded"
        ? [{ exact: true, queryKey: ["issue", issue, "milestones"] }]
        : []),
    ];
  }
  if (event.type === "milestone.recorded") {
    const key = event.payload.issue;
    return [
      { exact: true, queryKey: ["issue", key] },
      { exact: true, queryKey: ["issue", key, "full"] },
      { exact: true, queryKey: ["issue", key, "milestones"] },
      milestoneRows(
        (row) => row.waits_for?.milestones?.includes(`${key}/${event.payload.id}`) === true
      ),
    ];
  }
  if (event.type === "priority.updated") {
    return priorityWriteTargets(event);
  }
  if (event.type === "project.access_changed") {
    const project = payloadString(event, "project") ?? event.project;
    return project === undefined
      ? [...accessChangeReads]
      : [
          { exact: true, queryKey: projectAccessQuery(project).queryKey },
          { queryKey: projectsKey },
          ...accessChangeReads,
        ];
  }
  if (event.type === "access_group.changed") {
    return [{ queryKey: projectsKey }, ...accessChangeReads];
  }
  if (event.type === "github_repository.invalidated") {
    return [];
  }
  if (event.type === "project.controller_changed") {
    return [];
  }
  if (event.type === "controller.feed") {
    return [];
  }
  if (event.type === "deploy.written") {
    return [];
  }
  if (
    event.type === "merge_bot.group_recorded" ||
    event.type === "merge_window.stack_lending_changed"
  ) {
    return [];
  }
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
  const rows = rowsNamedBy(event, key);
  const issueReference = buildDispatchReference({ key, kind: "issue" });
  const targets: RefreshTarget[] = [
    { exact: true, queryKey: ["issue", key] },
    { exact: true, queryKey: ["issue", key, "full"] },
    { queryKey: ["events", key] },
    {
      ...(movesIssueCounts(event) ? undefined : { matchesKey: (read) => read[3] !== "count" }),
      queryKey: project === undefined ? ["issues", "project"] : ["issues", "project", project],
      rows,
    },
    {
      ...documentIssueQueries,
      rows,
      when: (data) => rowsOf<Pick<IssueSummary, "key">>(data).some((row) => row.key === key),
    },
    {
      queryKey: ["issues", "advances"],
      rows,
      when: (data) => issueRowsIn(data).some((row) => row.key === key),
    },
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
    targets.push({ queryKey: ["issue", key, "references"] });
  }
  if (changesCollaborators(event)) {
    targets.push({ exact: true, queryKey: ["issue", key, "collaborators"] });
  }
  if (changesSteps(event)) {
    targets.push({ exact: true, queryKey: ["issue", key, "steps"] });
  }
  if (changesClaimPlanSource(event)) {
    targets.push({ exact: true, queryKey: ["issue", key, "milestones"] });
  }
  if (movesLegionLabel(event)) {
    targets.push(claimReadsOnDescendants(key, project));
    for (const ancestor of payloadStrings(event, "ancestors") ?? []) {
      targets.push({ exact: true, queryKey: ["issue", ancestor, "timeline"] });
    }
  }
  const written = writtenBySession(event);
  if (changesTimeline(event) || written) {
    targets.push({ exact: true, queryKey: ["issue", key, "timeline"] });
  }
  if (movesChild(event)) targets.push(timelinesListing([key, event.payload.child_key]));
  else if (changesListedTimeline(event) || written) {
    const claimChild =
      event.type === "issue.claim_plan_changed" || event.type === "issue.claim_step_changed"
        ? key
        : undefined;
    targets.push(timelinesListing([key], claimChild));
  }
  if (event.type === "decision.kept") {
    targets.push({ queryKey: ["decisions", key] });
    return targets;
  }

  if (
    event.type === "issue.created" ||
    event.type === "issue.updated" ||
    event.type === "issue.closed"
  ) {
    targets.push(...issueWriteTargets(event, key, project, viewer, rows));
    return targets;
  }
  if (
    event.type === "issue.claimed" ||
    event.type === "issue.released" ||
    event.type === "issue.deployed" ||
    event.type === "issue.stopped" ||
    event.type === "issue.role_holders_changed" ||
    event.type === "issue.role_failed"
  ) {
    if (event.type === "issue.claimed" || event.type === "issue.released") {
      const ancestors = payloadStrings(event, "ancestors");
      targets.push(
        ...(ancestors === undefined ? [EVERY_ISSUE_MAP] : issueMapTargets(ancestors, key)),
        {
          queryKey: ["priority-issues", "members"],
          when: (data) => data instanceof Map && data.has(key),
        }
      );
    }
    return targets;
  }
  if (event.type === "issue.pull_request_closed") {
    return targets;
  }
  if (event.type === "artifact.human_edited") {
    return targets;
  }
  if (event.type === "role.undelivered") {
    return targets;
  }
  if (event.type === "artifact.created" || event.type === "artifact.version") {
    targets.push(
      { queryKey: ["artifacts", key] },
      { queryKey: ["comments", key] },
      issueSummaryOf(key, event),
      { queryKey: ["issue", key, "coverage"] },
      { queryKey: ["issue", key, "results"] }
    );
    if (event.type === "artifact.version") {
      const artifactId = event.payload.artifact_id;
      targets.push(inboxRowsOf(key, gateMayUse(artifactId)), {
        queryKey: ["artifact", artifactId],
      });
      targets.push({
        queryKey: ["comment"],
        when: (_data, query) => query.meta?.positionArtifactId === artifactId,
      });
      targets.push({ queryKey: ["decisions", key] });
    } else {
      targets.push(...referencePanel(issueReference));
    }
    return targets;
  }
  if (
    event.type === "artifact.renamed" ||
    event.type === "artifact.removed" ||
    event.type === "artifact.restored"
  ) {
    const { id, slug } = event.payload.artifact;
    targets.push(
      { queryKey: ["artifacts", key] },
      { queryKey: ["artifact", id] },
      issueSummaryOf(key, event),
      ...referencePanel(issueReference)
    );
    if (event.type === "artifact.removed" || event.type === "artifact.restored") {
      targets.push({ queryKey: ["issue", key, "references"] }, ...readsHoldingDocument(id));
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
    targets.push(
      { queryKey: ["artifacts", key] },
      { queryKey: ["artifact", event.payload.artifact_id] },
      { queryKey: ["decisions", key] },
      issueSummaryOf(key, event),
      ...referencePanel(issueReference)
    );
    return targets;
  }
  if (event.type === "artifact.approved" || event.type === "artifact.changes_requested") {
    targets.push(
      { queryKey: ["artifacts", key] },
      { queryKey: ["artifact", event.payload.artifact_id] },
      { queryKey: artifactReviewsQuery(event.payload.artifact_id).queryKey },
      { queryKey: ["asks", key] },
      inboxRowsOf(key),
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
  if (event.type === "result.recorded" || event.type === "result.retracted") {
    targets.push({ queryKey: ["issue", key, "results"] });
    if (event.payload.issue && event.payload.issue !== key) {
      targets.push({ queryKey: ["issue", event.payload.issue, "results"] });
    }
    return targets;
  }
  if (event.type === "check.state_changed" || event.type === "result.superseded") {
    targets.push({ queryKey: ["issue", key, "results"] });
    return targets;
  }
  if (
    event.type === "issue.pull_request_attribution_changed" ||
    event.type === "pull_request.finalized" ||
    event.type === "deploy.recorded"
  ) {
    targets.push({ queryKey: ["issue", key, "results"] });
    return targets;
  }
  if (isAskEvent(event)) {
    const inbox =
      event.type === "ask.resolved" && approvalGateMoved
        ? inboxRowsOf(key)
        : inboxAskEventTarget(event);
    targets.push(inbox, ASK_COUNTS);
    appendAskReads(targets, event);
    if (event.type === "ask.follower_added" || event.type === "ask.follower_removed") {
      return targets;
    }
    targets.push({ queryKey: ["asks", key] });
    targets.push({ queryKey: ["decisions", key] });
    targets.push(conversationTree(key));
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
    targets.push({ queryKey: ["comments", key] }, conversationTree(key));
    const thread = payloadString(event, "reply_to");
    if (thread !== undefined) {
      targets.push({
        exact: true,
        queryKey: issueCheckInQuery(key).queryKey,
        when: (data) => field(field(data, "check_in"), "thread_id") === thread,
      });
    }
    const askId = payloadString(event, "ask_id");
    if (askId !== undefined) {
      targets.push({ queryKey: ["asks", key] }, inboxRowOfAsk(askId), ASK_COUNTS);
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
      const threadTarget = payloadString(event, "thread_target");
      if (threadTarget !== target) {
        appendAgentConversation(targets, threadTarget);
      }
    }
    targets.push({ queryKey: ["comments", key] }, conversationTree(key));
    appendMovedPostReads(targets, event);
    appendPersonPages(targets, event);
    appendRepliedBlock(targets, event);
    return targets;
  }
  if (event.type === "handoff.recorded") {
    targets.push({ queryKey: ["handoffs", key] });
    return targets;
  }
  if (event.type === "check_in.changed") {
    targets.push(
      { queryKey: issueCheckInQuery(key).queryKey },
      { queryKey: checkInThreadsKey },
      inboxThreadRowsOf(key)
    );
    return targets;
  }
  if (event.type === "thread.follower_added" || event.type === "thread.follower_removed") {
    return targets;
  }
  if (event.type === "subscription.remove_requested" || event.type === "subscription.removed") {
    targets.push({ queryKey: ["subscribers", key] });
    return targets;
  }
  if (event.type === "child.added" || event.type === "child.removed") {
    targets.push(...referencePanel(issueReference));
    return targets;
  }
  if (
    event.type === "child.status" ||
    event.type === "issue.claim_plan_changed" ||
    event.type === "issue.claim_step_changed" ||
    event.type === "workflow.report.accepted" ||
    event.type === "issue.eligibility_changed" ||
    event.type === "workflow.task.changed" ||
    event.type === "workflow.task.github_readiness.changed" ||
    event.type === "workflow.wait.declared" ||
    event.type === "workflow.wait.acknowledged"
  ) {
    return targets;
  }
  if (event.type === "node.changed") {
    targets.push(conversationTree(key));
    return targets;
  }
  return event satisfies never;
}

function changedReferences(event: DispatchEvent): readonly ChangedReference[] {
  const changed = payloadValue(event, "references_changed");
  return Array.isArray(changed) ? (changed as ChangedReference[]) : [];
}

const EVERY_REFERENCE_READ: readonly RefreshTarget[] = [
  { queryKey: ["issue"] },
  { queryKey: ["ask"] },
  { queryKey: ["asks"] },
  { queryKey: ["ask-thread"] },
  { queryKey: ["artifact"] },
  { queryKey: inboxKey },
  { queryKey: ["references", "to"] },
  ...EVERY_REFERENCED_BY_LIST,
];

const TRUNCATED_KIND_READS: Readonly<Partial<Record<string, readonly RefreshTarget[]>>> = {
  artifact: referencePanels((node) => node.kind === "artifact"),
  ask: [
    { queryKey: ["ask"] },
    { queryKey: ["ask-thread"] },
    { queryKey: ["asks"] },
    {
      queryKey: ["artifact"],
      when: (data) => rowsOf<{ question?: unknown }>(data).some((row) => "question" in row),
    },
    { queryKey: inboxKey },
    ...referencePanels((node) => node.kind === "ask"),
  ],
  block: referencePanels(
    (node) =>
      node.kind === "artifact" || (node.kind === "block" && node.parent?.kind === "artifact")
  ),
  issue: [
    { queryKey: ["issue"], when: (_data, query) => query.queryKey[2] === "references" },
    ...referencePanels((node) => node.kind === "issue"),
  ],
};

const UNLISTED_TRUNCATED_KINDS: readonly string[] = ["issue", "ask"];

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
        { queryKey: ["issue", target.id, "references"] },
        ...referencePanel(buildDispatchReference({ key: target.id, kind: "issue" }))
      );
      continue;
    }
    if (target.kind === "artifact") {
      if (target.ref !== undefined) {
        targets.push(...referencePanel(target.ref));
      }
      const id = target.id;
      targets.push(...referencePanels((node) => node.kind === "artifact" && node.id === id));
      continue;
    }
    if (target.kind === "block") {
      if (target.ref !== undefined) {
        targets.push(...referencePanel(target.ref));
      }
      const id = target.id;
      targets.push(...referencePanels((node) => node.kind === "block" && node.id === id));
      const document = target.artifact_id;
      if (document !== undefined && document !== null) {
        targets.push(
          ...referencePanels((node) => node.kind === "artifact" && node.id === document)
        );
      }
      continue;
    }
    const id = target.id;
    targets.push({ queryKey: ["ask", id] }, { queryKey: ["ask-thread", id] }, inboxRowOfAsk(id));
    if (target.issue_key !== undefined && target.issue_key !== null) {
      targets.push(
        { queryKey: ["asks", target.issue_key] },
        ...referencePanel(buildDispatchReference({ id, key: target.issue_key, kind: "ask" }))
      );
      continue;
    }
    if (target.artifact_id !== undefined && target.artifact_id !== null) {
      targets.push({ queryKey: ["artifact", target.artifact_id, "asks"] });
    }
    targets.push(...referencePanels((node) => node.kind === "ask" && node.id === id));
  }
  return targets;
}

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

function askThreadsOn(issue: string): RefreshTarget {
  return {
    queryKey: ["ask-thread"],
    when: (data) => {
      const thread = data as AskRead | undefined;
      return thread === undefined || thread.ask.issue_key === issue;
    },
  };
}

const POST_CORRECTIONS: Partial<Record<EventType, true>> = {
  "comment.edited": true,
  "comment.deleted": true,
  "message.edited": true,
  "message.deleted": true,
};

const SEARCH_ANSWERS: RefreshTarget = { queryKey: ["search"] };

function addressUnder(address: string, owner: string, next: string): boolean {
  return (
    address.startsWith(owner) &&
    (address.length === owner.length || next.includes(address.charAt(owner.length)))
  );
}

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

export function correctedPostAddresses(
  event: DispatchEvent
): ((address: string) => boolean) | undefined {
  const id = payloadString(event, "id");
  if (POST_CORRECTIONS[event.type] !== true || id === undefined || !STORED_ID.test(id)) {
    return undefined;
  }
  const owned = eventAddresses(event);
  return (address) => {
    const route = parseNodeReference(address);
    const item = route === undefined ? undefined : routeItem(route);
    if (item?.kind !== "comment" && item?.kind !== "message") {
      return false;
    }
    return (
      item.id === id ||
      (isIdPrefix(item.id) && id.startsWith(item.id.toLowerCase()) && owned?.(address) === true)
    );
  };
}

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
    prioritiesCiting((target) => names(field(target, "ref"))),
  ];
}

function prioritiesCiting(cites: (target: unknown) => boolean): RefreshTarget {
  return {
    queryKey: ["priorities"],
    when: (data) =>
      rowsOf<unknown>(field(data, "items")).some((row) =>
        rowsOf<unknown>(field(row, "description_references")).some(cites)
      ),
  };
}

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

export function newVersionTargets(
  document: ShownArtifact,
  signedInLogin?: string
): RefreshTarget[] {
  const version = {
    authors: [],
    created_at: document.created_at,
    named: false,
    number: 0,
    summary: null,
  };
  return eventRefreshTargets(
    {
      actor: document.created_by,
      artifact_id: document.id,
      created_at: document.created_at,
      id: 0,
      issue_key: document.issue_key,
      notify: false,
      payload: { artifact_id: document.id, name: document.name, version },
      project: document.project,
      seq: 0,
      type: "artifact.version",
    },
    signedInLogin
  );
}

function milestoneMemberTargets(event: DispatchEvent): RefreshTarget[] {
  const key = event.issue_key;
  if ((event.type !== "issue.updated" && event.type !== "issue.closed") || typeof key !== "string")
    return [];
  return [
    milestoneRows(
      (row) =>
        row.issues?.includes(key) === true ||
        row.issue_details?.some((member) => member.key === key) === true ||
        row.waits_for?.issues?.includes(key) === true ||
        row.waits_for?.milestones?.some((ref) => ref.startsWith(`${key}/`)) === true
    ),
  ];
}

const MILESTONE_ASK_EVENTS: ReadonlySet<string> = new Set([
  "ask.answered",
  "ask.asked_of",
  "ask.edited",
  "ask.opened",
  "ask.resolved",
]);

function milestoneAskTargets(event: DispatchEvent): RefreshTarget[] {
  if (!MILESTONE_ASK_EVENTS.has(event.type)) return [];
  const id = payloadString(event, "id");
  if (id === undefined) return [];
  return [milestoneRows((row) => row.waits_for?.asks?.includes(id) === true)];
}

export function eventRefreshTargets(event: DispatchEvent, signedInLogin?: string): RefreshTarget[] {
  const targets = [...ownerTargets(event, signedInLogin), ...changedReferenceTargets(event)];
  targets.push(...milestoneMemberTargets(event), ...milestoneAskTargets(event));
  targets.push(...pageReadRefreshTargets(event, signedInLogin));
  targets.push(...referenceNameTargets(event), ...questionMapTargets(event));
  const threadsIssue = askThreadsIssue(event);
  if (threadsIssue !== null) {
    targets.push(askThreadsOn(threadsIssue));
  }
  if (POST_CORRECTIONS[event.type] === true) {
    targets.push(SEARCH_ANSWERS);
  }
  const movesCounts = targets.some(
    ({ exact, queryKey, when }) =>
      when === undefined &&
      exact !== true &&
      (partialMatchKey(myAsksKey, queryKey) || partialMatchKey(myRepliesKey, queryKey))
  );
  if (movesCounts) targets.push({ queryKey: myInboxKey });
  return targets;
}
