import { queryOptions, useQueries, useQuery } from "@tanstack/react-query";
import { useMemo } from "react";

import { api } from "../../api/client";
import {
  issueCoverageQuery,
  issueOpenAsksQuery,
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
  IssueDecisions,
  IssueDetails,
  MyRepliesResponse,
  MyReplyRow,
} from "../../api/types";
import { compareTimestamps, isTimestamp, newestTimeFirst } from "../../lib/timestamps";
import { decisionBlockId } from "../decision-card/change-anchor";
import { approvalDocuments } from "../doc/form-refusals";
import { issueDecisionsQuery } from "../doc/spec-marks";
import { waitingOnHuman } from "../inbox/BlockedOnYou";
import {
  type ChangeComment,
  changeDocumentIds,
  decisionChanges,
  inReviewList,
} from "../issue-page/decision-review";
import { coverageStatements } from "../issue-page/statement-rules";
import { EVENT_FRESH } from "../refs/reference-target";

export type WaitingIssue = Pick<
  IssueDetails,
  "artifacts" | "key" | "primary_artifact_id" | "project" | "verification_artifact_id"
>;

export interface NodeStateRead {
  readonly id: string;
  readonly block_id?: string;
  readonly state: string;
}

export interface WaitingReads {
  readonly viewer: string | undefined;
  readonly issue: WaitingIssue | undefined;
  readonly asks: readonly IssueAskRow[] | undefined;
  readonly decisions: IssueDecisions | undefined;
  readonly changes: readonly ChangeComment[] | undefined;
  readonly coverage: IssueCoverage | undefined;
  readonly replies: Pick<MyRepliesResponse, "rows"> | undefined;
  readonly nodes?: readonly NodeStateRead[];
}

type IssueDocument = NonNullable<IssueDetails["artifacts"]>[number];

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

function newest(moments: readonly (string | null | undefined)[]): string {
  return moments
    .filter((moment): moment is string => typeof moment === "string" && isTimestamp(moment))
    .reduce(
      (held, moment) => (held === "" || compareTimestamps(moment, held) > 0 ? moment : held),
      ""
    );
}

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

function isDaemon(author: MyReplyRow["root_author"], project: string): boolean {
  return author?.kind === "session" && author.id === `legion-daemon:${project}`;
}

export function readersTurn(
  asks: readonly IssueAskRow[],
  viewer: string | undefined
): IssueAskRow[] {
  return viewer === undefined
    ? []
    : waitingOnHuman(asks).filter((ask) => ask.waiting_on_person === viewer);
}

export function waitingItems(reads: WaitingReads): readonly WaitingItem[] {
  const { viewer, issue } = reads;
  if (viewer === undefined) return [];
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
      : decisionChanges(reads.decisions, reads.changes, issue, undefined);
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

const decisionChangesQuery = (key: string, artifact: string) =>
  queryOptions({
    queryKey: ["comments", key, { artifact }],
    queryFn: () => api.listComments(key, artifact),
  });

function everyDocumentsChanges(
  answers: readonly { readonly data: readonly Comment[] | undefined }[]
): readonly Comment[] | undefined {
  return answers.some((answer) => answer.data === undefined)
    ? undefined
    : answers.flatMap((answer) => answer.data ?? []);
}

const dashboardRepliesQuery = (key: string) =>
  queryOptions({
    queryKey: [...myRepliesKey, "dashboard", key],
    queryFn: () => api.listMyReplies({ issue: key, state: "unread" }),
  });

export { dashboardRepliesQuery, isDaemon };

export interface WaitingView {
  readonly items: readonly WaitingItem[];
  readonly loaded: boolean;
}

export interface WaitingOptions {
  readonly fullIssue?: boolean;
  readonly trees?: boolean;
}

export function useWaitingItems(
  issueKey: string,
  { fullIssue = false, trees = false }: WaitingOptions = {}
): WaitingView {
  const whoAmI = useQuery({ ...whoAmIQuery(), ...EVENT_FRESH }).data;
  const viewer = whoAmI?.login;
  const issue = useQuery({ ...issueQuery(issueKey, fullIssue), ...EVENT_FRESH }).data;
  const asks = useQuery({ ...issueOpenAsksQuery(issueKey), ...EVENT_FRESH }).data;
  const decisions = useQuery({ ...issueDecisionsQuery(issueKey, true), ...EVENT_FRESH }).data;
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
  const coverage = useQuery({ ...issueCoverageQuery(issueKey, trees), ...EVENT_FRESH }).data;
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

export type WaitingRequest = Extract<WaitingItem, { kind: "approval" }>;

export function useWaitingRequests(issueKey: string): readonly WaitingRequest[] {
  const viewer = useQuery({ ...whoAmIQuery(), ...EVENT_FRESH }).data?.login;
  const asks = useQuery({ ...issueOpenAsksQuery(issueKey), ...EVENT_FRESH }).data;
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
