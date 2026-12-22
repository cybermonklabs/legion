import {
  notifyManager,
  queryOptions,
  useQueries,
  useQuery,
  useQueryClient,
} from "@tanstack/react-query";
import { useCallback, useMemo, useSyncExternalStore } from "react";

import { api } from "../../api/client";
import { issueCoverageQuery, issueQuery, myRepliesKey, whoAmIQuery } from "../../api/queries";
import type {
  AskApprovalDocument,
  Comment,
  DecisionEntry,
  IssueAskRow,
  IssueCoverage,
  IssueDecisions,
  IssueDetails,
  MyRepliesResponse,
  MyReplyRow,
} from "../../api/types";
import { compareTimestamps, isTimestamp, newestTimeFirst } from "../../lib/timestamps";
import { decisionBlockId } from "../decision-card/change-anchor";
import {
  type ChangeComment,
  changeDocumentIds,
  decisionChanges,
  inReviewList,
} from "../decision-card/decision-changes";
import { approvalDocuments } from "../doc/form-refusals";
import { issueDecisionsQuery } from "../doc/spec-marks";
import { waitingOnHuman } from "../inbox/BlockedOnYou";
import { coverageStatements } from "../issue-page/statement-rules";
import { EVENT_FRESH } from "../refs/reference-target";

/**
 * What waits on the reader (dispatch://INFRA-5702/spec#b-r-waiting): R4's items over R8's reads,
 * each listed once, newest first. Dashboard's list and the new page's header count read this one
 * rule (R10), so the count is the number of items and never the `total` of a read.
 *
 * - The questions: each open ask of `asks?state=open` other than an approval request whose turn
 *   is the reader's, by the turn rule `readersTurn` reads: it waits on a person
 *   (`waitingOnHuman`) and that person (`waiting_on_person`) is the reader.
 * - The decisions: each decision of the review list (`inReviewList`, over the statements of the
 *   coverage read, `coverageStatements`), less one a person asked to change since it last changed
 *   (`decisionChanges`, a Change matched to its decision by its anchor, with no blocks read). A
 *   decision is an entry of the decisions read (`DecisionEntry`), a `decision` block of one of the
 *   issue's documents; a person's decision waits for no review (`waiting_review`) and is never an
 *   item.
 * - The approval requests: one item for each open approval request whose turn is the reader's,
 *   naming each document it covers with its version, so one request on the spec and the
 *   Verification document together is one item.
 * - The stale approvals: one item for the spec and one for the Verification document whose
 *   approval in the issue read reads `stale` by the reader, where no such request covers the
 *   document. An approval the server carried to the newest version reads `approved`.
 * - The threads: each unread row of the reader's `me/replies` of the issue, less a row whose root
 *   the Legion daemon of the issue's project wrote (`legion-daemon:<PROJECT>`, R11), and less a
 *   row of an ask the questions or the approval requests hold, so an item is listed once.
 *
 * Where a read gives a node's state (R9), an ask or a decision whose node reads `overtaken` is no
 * item. No read of this `main` gives one, so the hook hands none.
 */

/** The fields of the issue read the rule reads. */
export type WaitingIssue = Pick<
  IssueDetails,
  "artifacts" | "key" | "primary_artifact_id" | "project" | "verification_artifact_id"
>;

/** A node's state as a read that gives one names the node: by its id, and by its block's id for
 *  a block (`GET /api/v1/issues/{key}/tree`'s nodes, dispatch://INFRA-1253). */
export interface NodeStateRead {
  readonly id: string;
  readonly block_id?: string;
  readonly state: string;
}

/** The reads the rule reads, each undefined while it has not answered. */
export interface WaitingReads {
  /** The reader's login (`/auth/whoami`): nothing waits on a reader whose login has not
   *  resolved. */
  readonly viewer: string | undefined;
  readonly issue: WaitingIssue | undefined;
  /** The issue's open asks (`asks?state=open`). */
  readonly asks: readonly IssueAskRow[] | undefined;
  readonly decisions: IssueDecisions | undefined;
  /** The comments of each document a decision a Change can be asked of stands in
   *  (`changeDocumentIds`, `comments?artifact=`), which hold the Changes, undefined until each of
   *  them has answered. No decision is an item until they answer, so no item is drawn that leaves
   *  as they answer. */
  readonly changes: readonly ChangeComment[] | undefined;
  readonly coverage: IssueCoverage | undefined;
  /** The reader's unread threads of the issue (`me/replies?issue=<KEY>&state=unread`). */
  readonly replies: Pick<MyRepliesResponse, "rows"> | undefined;
  /** The node states a read gives (R9), where one does. */
  readonly nodes?: readonly NodeStateRead[];
}

/** A document of the issue read. */
type IssueDocument = NonNullable<IssueDetails["artifacts"]>[number];

/** What every item carries: the id the item is drawn under (an ask's id for a question and an
 *  approval request, the document's id for a stale approval, the decision's block id, the
 *  thread's root id), which with its kind is its test id, `dashboard-item-<kind>-<id>`, and its
 *  time, the newest moment its records give, which orders the list. */
interface ItemBase {
  readonly id: string;
  readonly at: string;
}

export type WaitingItem =
  | (ItemBase & { readonly kind: "question"; readonly ask: IssueAskRow })
  | (ItemBase & {
      readonly kind: "approval";
      readonly ask: IssueAskRow;
      readonly documents: readonly AskApprovalDocument[];
    })
  | (ItemBase & { readonly kind: "stale"; readonly document: IssueDocument })
  | (ItemBase & { readonly kind: "decision"; readonly decision: DecisionEntry })
  | (ItemBase & { readonly kind: "thread"; readonly row: MyReplyRow });

/** The newest of `moments` that is a time, or "" where none is. */
function newest(moments: readonly (string | null | undefined)[]): string {
  return moments
    .filter((moment): moment is string => typeof moment === "string" && isTimestamp(moment))
    .reduce(
      (held, moment) => (held === "" || compareTimestamps(moment, held) > 0 ? moment : held),
      ""
    );
}

/**
 * The one document an approval request is on, by artifact id: the ask's own (`artifact_id`),
 * else the document of `issue` its approval names by slug (`approval_artifact`), else the issue's
 * spec (`primary_artifact_id`). The header's approval control for that document carries Approve
 * and Request changes (`issue-page/IssuePropertiesRow.tsx`).
 *
 * It is not `approvalDocuments`, and the two are not one rule, since each answers its own
 * question from other fields: `approvalDocuments` gives every document the request covers
 * (`approval.documents`), each with the version it asks the reader to approve, which the item
 * names and which keeps a stale approval of the same document off the list, and none where the
 * read carries no `approval`; this gives the one document the ask itself is on, read against the
 * issue's documents, and the spec where the ask names none. Read by `approvalDocuments`, the
 * header would offer the two controls on every document one request covers, and on none for a
 * request whose read carries no `approval`.
 */
export function requestedDocument(
  ask: Pick<IssueAskRow, "approval_artifact" | "artifact_id">,
  issue: Pick<IssueDetails, "artifacts" | "primary_artifact_id">
): string {
  return (
    ask.artifact_id ??
    issue.artifacts?.find((artifact) => artifact.slug === ask.approval_artifact?.slug)?.id ??
    issue.primary_artifact_id
  );
}

/** Whether `author` is the Legion daemon's session of `project` (R11). */
function isDaemon(author: MyReplyRow["root_author"], project: string): boolean {
  return author?.kind === "session" && author.id === `legion-daemon:${project}`;
}

/** The asks of `asks` whose turn is the reader's: each waits on a person (`waitingOnHuman`), and
 *  that person (`waiting_on_person`) is the reader. While the reader's login has not resolved, no
 *  ask is the reader's turn. Dashboard's list and its tiles read the turn by this one rule, so no
 *  ask counts on both. */
export function readersTurn(
  asks: readonly IssueAskRow[],
  viewer: string | undefined
): IssueAskRow[] {
  return viewer === undefined
    ? []
    : waitingOnHuman(asks).filter((ask) => ask.waiting_on_person === viewer);
}

/** R4's items over `reads`, newest first. */
export function waitingItems(reads: WaitingReads): readonly WaitingItem[] {
  const { viewer, issue } = reads;
  if (viewer === undefined) return [];
  // A node by its id, and a block's node by its block's id too, which a decision is drawn under.
  const overtaken = new Set(
    (reads.nodes ?? [])
      .filter((node) => node.state === "overtaken")
      .flatMap((node) => (node.block_id === undefined ? [node.id] : [node.id, node.block_id]))
  );

  const readersAsks = readersTurn(
    (reads.asks ?? []).filter((ask) => ask.state === "open" && !overtaken.has(ask.id)),
    viewer
  );
  const askTime = (ask: IssueAskRow) =>
    newest([ask.created_at, ask.edited_at, ask.asked_of_at, ask.last_reply?.created_at]);
  const questions: WaitingItem[] = readersAsks
    .filter((ask) => ask.kind !== "approval")
    .map((ask) => ({ ask, at: askTime(ask), id: ask.id, kind: "question" }));
  const approvals: Extract<WaitingItem, { kind: "approval" }>[] = readersAsks
    .filter((ask) => ask.kind === "approval")
    .map((ask) => ({
      ask,
      at: askTime(ask),
      documents: approvalDocuments(ask.approval),
      id: ask.id,
      kind: "approval",
    }));

  const covered = new Set(
    approvals.flatMap((item) => item.documents.map((one) => one.artifact_id))
  );
  const documents = issue?.artifacts ?? [];
  const stale: WaitingItem[] = [
    ...new Set([issue?.primary_artifact_id, issue?.verification_artifact_id]),
  ].flatMap((id) => {
    const document = documents.find((one) => id !== "" && one.id === id);
    const approval = document?.approval;
    if (
      document === undefined ||
      approval?.state !== "stale" ||
      approval.by?.id !== viewer ||
      covered.has(document.id)
    ) {
      return [];
    }
    const latest = document.versions?.find((version) => version.number === approval.latest_version);
    return [
      {
        at: newest([latest?.created_at, approval.at, document.created_at]),
        document,
        id: document.id,
        kind: "stale",
      },
    ];
  });

  const changesRead = reads.changes !== undefined;
  const changed =
    issue === undefined
      ? new Map<string, ChangeComment>()
      : decisionChanges(reads.decisions, reads.changes, issue);
  const isStatement = issue === undefined ? () => false : coverageStatements(issue, reads.coverage);
  const decisions: WaitingItem[] = changesRead
    ? (reads.decisions?.entries ?? []).flatMap((decision) => {
        const block = decisionBlockId(decision) ?? decision.node.id;
        return inReviewList(decision, isStatement, changed.has(decision.ref)) &&
          !overtaken.has(block)
          ? [
              {
                at: newest([
                  decision.changed_at,
                  ...(decision.shaped ?? []).map((link) => link.created_at),
                ]),
                decision,
                id: block,
                kind: "decision" as const,
              },
            ]
          : [];
      })
    : [];

  const asked = new Set(readersAsks.map((ask) => ask.id));
  const threads: WaitingItem[] =
    issue === undefined
      ? []
      : (reads.replies?.rows ?? [])
          .filter((row) => !isDaemon(row.root_author, issue.project) && !asked.has(row.thread_id))
          .map((row) => ({ at: row.reply.created_at, id: row.thread_id, kind: "thread", row }));

  return [...questions, ...approvals, ...stale, ...decisions, ...threads].sort((first, second) =>
    newestTimeFirst(first.at, second.at)
  );
}

/** The issue's open asks, under the key R12 names, so an ask event's refresh of the prefix
 *  `["asks", key]` (`api/event-refresh.ts`) reaches it. */
export const openAsksQuery = (key: string) =>
  queryOptions({
    queryKey: ["asks", key, "open"],
    queryFn: () => api.listIssueAsks(key, "open"),
  });

/** The comments of one document a decision of the issue stands in, which hold the Changes asked
 *  of it: one document's comments, never the issue's whole list, read through the issue's route,
 *  since the document's own refuses an issue's document (`400 ARTIFACT_LINKED`). A comment event's
 *  refresh of the prefix `["comments", key]` reaches it. */
const decisionChangesQuery = (key: string, artifact: string) =>
  queryOptions({
    queryKey: ["comments", key, { artifact }],
    queryFn: () => api.listComments(key, artifact),
  });

/** The comments of every document a Change can be anchored in, once each has answered. */
function everyDocumentsChanges(
  answers: readonly { readonly data: readonly Comment[] | undefined }[]
): readonly Comment[] | undefined {
  return answers.some((answer) => answer.data === undefined)
    ? undefined
    : answers.flatMap((answer) => answer.data ?? []);
}

/** The reader's unread threads of the issue, every one, with no `limit`, under a key of its own
 *  beneath `myRepliesKey`, so each refresh of that prefix reaches it and it replaces no other
 *  reader's data (`myRepliesOwnerQuery` reads 200 under `[...myRepliesKey, {issue}]`). */
const dashboardRepliesQuery = (key: string) =>
  queryOptions({
    queryKey: [...myRepliesKey, "dashboard", key],
    queryFn: () => api.listMyReplies({ issue: key, state: "unread" }),
  });

export { dashboardRepliesQuery, isDaemon };

/** What waits on the reader, as `useWaitingItems` answers it. */
export interface WaitingView {
  /** R4's items over the reads that have answered, newest first. */
  readonly items: readonly WaitingItem[];
  /** Whether every read the items come from has answered - the reader's login, the issue, its
   *  open asks, its decisions, its coverage and the reader's unread threads - so no item drawn
   *  leaves, and no count moves, as a read lands. The comments of the documents the decisions
   *  stand in are waited on by `waitingItems` itself. */
  readonly loaded: boolean;
}

/**
 * What waits on the reader on issue `issueKey`, newest first: `waitingItems` over R8's reads. The
 * count of what waits is the length of its items. Each read is kept fresh by the events that name
 * its key, never by its age (`EVENT_FRESH`), so a part that mounts again sends none of them a
 * second time.
 */
export function useWaitingItems(issueKey: string, fetch = true): WaitingView {
  const whoAmI = useQuery({ ...whoAmIQuery(), ...EVENT_FRESH }).data;
  const viewer = whoAmI?.login;
  const issue = useQuery({ ...issueQuery(issueKey), ...EVENT_FRESH }).data;
  const askOptions = openAsksQuery(issueKey);
  const decisionOptions = issueDecisionsQuery(issueKey, fetch);
  const coverageOptions = issueCoverageQuery(issueKey);
  const replyOptions = dashboardRepliesQuery(issueKey);
  const asks = useQuery({ ...askOptions, ...EVENT_FRESH, enabled: fetch }).data;
  const decisions = useQuery({ ...decisionOptions, ...EVENT_FRESH }).data;
  // The documents a Change of one of the decisions can be anchored in, whose comments hold them.
  const changeReads = useMemo(
    () =>
      issue === undefined
        ? []
        : [...changeDocumentIds(issue, decisions)].map((id) => ({
            ...decisionChangesQuery(issueKey, id),
            ...EVENT_FRESH,
            enabled: fetch,
          })),
    [decisions, fetch, issue, issueKey]
  );
  const changes = useQueries({
    combine: everyDocumentsChanges,
    queries: changeReads,
  });
  const coverage = useQuery({ ...coverageOptions, ...EVENT_FRESH, enabled: fetch }).data;
  const replies = useQuery({ ...replyOptions, ...EVENT_FRESH, enabled: fetch }).data;
  const client = useQueryClient();
  // The refresh scheduler marks inactive reads invalid on events without fetching them. An
  // observer with `enabled: false` does not report that through its `isStale` property.
  const subscribe = useCallback(
    (onChange: () => void) => {
      if (fetch) return () => undefined;
      return client.getQueryCache().subscribe(notifyManager.batchCalls(onChange));
    },
    [client, fetch]
  );
  const cacheInvalid = useSyncExternalStore(subscribe, () => {
    if (fetch) return false;
    return (
      client.getQueryState(askOptions.queryKey)?.isInvalidated === true ||
      client.getQueryState(decisionOptions.queryKey)?.isInvalidated === true ||
      client.getQueryState(coverageOptions.queryKey)?.isInvalidated === true ||
      client.getQueryState(replyOptions.queryKey)?.isInvalidated === true ||
      changeReads.some(({ queryKey }) => client.getQueryState(queryKey)?.isInvalidated)
    );
  });
  const loaded =
    !cacheInvalid &&
    whoAmI !== undefined &&
    issue !== undefined &&
    asks !== undefined &&
    decisions !== undefined &&
    (fetch || changes !== undefined) &&
    coverage !== undefined &&
    replies !== undefined;
  return useMemo(
    () => ({
      items: waitingItems({ asks, changes, coverage, decisions, issue, replies, viewer }),
      loaded,
    }),
    [asks, changes, coverage, decisions, issue, loaded, replies, viewer]
  );
}

/** An approval request that waits on the reader, as `waitingItems` answers it. */
export type WaitingRequest = Extract<WaitingItem, { kind: "approval" }>;

/**
 * The approval requests that wait on the reader on issue `issueKey`: the approval-request items
 * of the one rule (`waitingItems`), over the two reads they come from alone - the reader's login
 * and the issue's open asks - so Details, which places the approval controls by them
 * (`issue-page/IssueMargin.tsx`, dispatch://INFRA-5702/spec#b-r-header-count), sends none of the
 * rule's other reads. A stale approval is no request.
 */
export function useWaitingRequests(issueKey: string): readonly WaitingRequest[] {
  const viewer = useQuery({ ...whoAmIQuery(), ...EVENT_FRESH }).data?.login;
  const asks = useQuery({ ...openAsksQuery(issueKey), ...EVENT_FRESH }).data;
  return useMemo(
    () =>
      waitingItems({
        asks,
        changes: undefined,
        coverage: undefined,
        decisions: undefined,
        issue: undefined,
        replies: undefined,
        viewer,
      }).filter((item): item is WaitingRequest => item.kind === "approval"),
    [asks, viewer]
  );
}
