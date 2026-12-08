import type { IssueCoverageWordsOmitted } from "@legion/contracts";
import { type QueryKey, queryOptions, useQueries, useQuery } from "@tanstack/react-query";
import { useMemo } from "react";

import { api } from "../../api/client";
import { type DocumentOf, isDocument } from "../../api/issue-cache";
import {
  issueBriefQuery,
  issueCoverageQuery,
  issueQuery,
  myRepliesKey,
  whoAmIQuery,
} from "../../api/queries";
import type {
  AskApprovalDocument,
  Comment,
  DecisionEntry,
  IssueAskRow,
  IssueCoverage,
  MyRepliesResponse,
  MyReplyRow,
} from "../../api/types";
import { compareTimestamps, isTimestamp, newestTimeFirst } from "../../lib/timestamps";
import { decisionBlockId } from "../decision-card/change-anchor";
import { approvalDocuments } from "../doc/form-refusals";
import { pageDecisionsQuery } from "../doc/spec-marks";
import { waitingOnHuman } from "../inbox/BlockedOnYou";
import { type DecisionEntries, wordsHeld } from "../issue/decision-entries";
import {
  type ChangeComment,
  changeDocumentIds,
  decisionChanges,
  inReviewList,
} from "../issue-page/decision-review";
import type { PageIssue } from "../issue-page/slot-props";
import { coverageStatements } from "../issue-page/statement-rules";
import type { ViewRead } from "../issue-page/view-reads";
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

/** The fields of the issue read the rule reads, in either read's shape (`PageIssue`): the brief
 *  read the new page holds lists each document with its newest version alone and its
 *  `version_count`, which is the version a stale approval names. */
export type WaitingIssue = Pick<
  PageIssue,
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
  /** The decisions read, whole or the new issue page's outline (`DecisionEntries`): the rule reads
   *  no ask's words of it, and an agent's decision is whole in either. */
  readonly decisions: DecisionEntries | undefined;
  /** The comments of each document a decision a Change can be asked of stands in
   *  (`changeDocumentIds`, `comments?artifact=`), which hold the Changes, undefined until each of
   *  them has answered. No decision is an item until they answer, so no item is drawn that leaves
   *  as they answer. */
  readonly changes: readonly ChangeComment[] | undefined;
  /** The coverage read, whole or without the requirements' words (`WaitingCoverage`). */
  readonly coverage: WaitingCoverage | undefined;
  /** The reader's unread threads of the issue (`me/replies?issue=<KEY>&state=unread`). */
  readonly replies: Pick<MyRepliesResponse, "rows"> | undefined;
  /** The node states a read gives (R9), where one does. */
  readonly nodes?: readonly NodeStateRead[];
}

/** The coverage as the rule reads it: whole, or without the requirements' words
 *  (`coverage?words=none`, dispatch://INFRA-6679 K8), since the rule reads each requirement's
 *  block id alone (`coverageStatements`). */
export type WaitingCoverage = IssueCoverage | IssueCoverageWordsOmitted;

/** A document of the issue read, in either read's shape (`WaitingIssue`): a stale approval is a
 *  document's, never a file's or a picture's. */
type IssueDocument = DocumentOf<NonNullable<WaitingIssue["artifacts"]>[number]>;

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
  issue: Pick<WaitingIssue, "artifacts" | "primary_artifact_id">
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
    if (document === undefined || !isDocument(document)) return [];
    const approval = document.approval;
    if (approval?.state !== "stale" || approval.by?.id !== viewer || covered.has(document.id)) {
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
      : decisionChanges(reads.decisions, reads.changes, issue, undefined);
  const isStatement = issue === undefined ? () => false : coverageStatements(issue, reads.coverage);
  const decisions: WaitingItem[] = changesRead
    ? (reads.decisions?.entries ?? []).flatMap((decision) => {
        // An entry without its words is an ask's, which is no review's: an agent's decision is
        // whole in either shape of the read.
        if (!wordsHeld(decision)) return [];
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

export { dashboardRepliesQuery, decisionChangesQuery, isDaemon };

/** The whole coverage (`issueCoverageQuery`, under its key) as the rule's read of the coverage
 *  (`WaitingCoverage`): what `useWaitingItems` reads where its host names no read of its own. */
export function wholeCoverageRead(key: string): ViewRead<WaitingCoverage> {
  const queryKey: QueryKey = issueCoverageQuery(key).queryKey;
  return queryOptions<WaitingCoverage>({ queryFn: () => api.getIssueCoverage(key), queryKey });
}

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
 *
 * `reads` says which issue read the items come from: `whole` (the default, `main`'s) the issue
 * with every version of every artifact, and `brief` the new page's read of it, which holds every
 * field this rule reads. A host passes `brief` only where the page it is drawn on reads the issue
 * so, and the two then share one read; the decisions then come from the page's outline of them
 * (`pageDecisionsQuery`), and from the whole read otherwise.
 *
 * `coverageRead` is the read of the coverage the items come from: the whole coverage by default,
 * as on `main`. A host on the new page passes the read its view makes of it
 * (`features/issue-page/view-reads.ts`), whole where the view reads it whole and without the
 * requirements' words where it reads that, so the rule sends no coverage read beyond the view's
 * own.
 */
export function useWaitingItems(
  issueKey: string,
  reads: "brief" | "whole" = "whole",
  coverageRead: ViewRead<WaitingCoverage> = wholeCoverageRead(issueKey)
): WaitingView {
  const whoAmI = useQuery({ ...whoAmIQuery(), ...EVENT_FRESH }).data;
  const viewer = whoAmI?.login;
  // The issue as `reads` says the page holds it. Each read is observed under its own key and
  // only the page's is sent, so neither host asks for an issue read its page does not make.
  const whole = useQuery({
    ...issueQuery(issueKey),
    ...EVENT_FRESH,
    enabled: reads === "whole",
  }).data;
  const brief = useQuery({
    ...issueBriefQuery(issueKey),
    ...EVENT_FRESH,
    enabled: reads === "brief",
  }).data;
  const issue: WaitingIssue | undefined = reads === "brief" ? brief : whole;
  const asks = useQuery({ ...openAsksQuery(issueKey), ...EVENT_FRESH }).data;
  const decisions = useQuery({
    ...pageDecisionsQuery(issueKey, true, reads === "brief"),
    ...EVENT_FRESH,
  }).data;
  // The documents a Change of one of the decisions can be anchored in, whose comments hold them:
  // each document's own comments (`comments?artifact=<id>`), never the issue's whole list.
  const changeDocuments = useMemo(
    () => (issue === undefined ? [] : [...changeDocumentIds(issue, decisions)]),
    [decisions, issue]
  );
  const changes = useQueries({
    combine: everyDocumentsChanges,
    queries: changeDocuments.map((artifact) => ({
      ...decisionChangesQuery(issueKey, artifact),
      ...EVENT_FRESH,
    })),
  });
  const coverage = useQuery({ ...coverageRead, ...EVENT_FRESH }).data;
  const replies = useQuery({ ...dashboardRepliesQuery(issueKey), ...EVENT_FRESH }).data;
  const loaded =
    whoAmI !== undefined &&
    issue !== undefined &&
    asks !== undefined &&
    decisions !== undefined &&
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
