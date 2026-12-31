import { type QueryKey, queryOptions, useQueries, useQuery } from "@tanstack/react-query";
import { useMemo } from "react";

import { api } from "../../api/client";
import { useRefusedReads } from "../../api/page-error";
import {
  askThreadQuery,
  issueCoverageQuery,
  issueOpenAsksQuery,
  issueQuery,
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
import { dashboardRepliesQuery, isDaemon, threadQuery } from "./unread-replies";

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

export function readableAsks<Row extends Pick<IssueAskRow, "id">>(
  rows: readonly Row[] | undefined,
  source: QueryKey,
  refused: (keys: readonly QueryKey[]) => boolean
): readonly Row[] | undefined {
  if (refused([source])) return [];
  return rows?.filter((ask) => !refused([askThreadQuery(ask.id).queryKey]));
}

export interface WaitingView {
  readonly asks: readonly IssueAskRow[] | undefined;
  readonly items: readonly WaitingItem[];
  readonly loaded: boolean;
}

export interface WaitingOptions {
  readonly trees?: boolean;
}

export function useWaitingItems(
  issueKey: string,
  { trees = false }: WaitingOptions = {}
): WaitingView {
  const whoAmI = useQuery({ ...whoAmIQuery(), ...EVENT_FRESH }).data;
  const viewer = whoAmI?.login;
  const reads = useMemo(
    () => ({
      asks: issueOpenAsksQuery(issueKey),
      decisions: issueDecisionsQuery(issueKey, true),
      issue: issueQuery(issueKey, trees),
      replies: dashboardRepliesQuery(issueKey),
    }),
    [issueKey, trees]
  );
  const issue = useQuery({ ...reads.issue, ...EVENT_FRESH }).data;
  const openAsks = useQuery({ ...reads.asks, ...EVENT_FRESH }).data;
  const decisions = useQuery({ ...reads.decisions, ...EVENT_FRESH }).data;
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
  const replies = useQuery({ ...reads.replies, ...EVENT_FRESH }).data;
  const refused = useRefusedReads();
  return useMemo(() => {
    const asks = readableAsks(openAsks, reads.asks.queryKey, refused);
    const askIds = new Set(asks?.map((ask) => ask.id));
    const decisionsRefused = refused([reads.decisions.queryKey]);
    const repliesRefused = refused([reads.replies.queryKey]);
    const issueRefused = refused([reads.issue.queryKey]);
    const items = waitingItems({
      asks: openAsks,
      changes,
      coverage,
      decisions: decisionsRefused ? undefined : decisions,
      issue,
      replies: repliesRefused ? undefined : replies,
      viewer,
    }).filter((item) => {
      if (item.kind === "thread") return !refused([threadQuery(issueKey, item.row).queryKey]);
      if (item.kind === "stale") return !issueRefused;
      if (item.kind === "decision") return true;
      return askIds.has(item.id);
    });
    return {
      asks,
      items,
      loaded:
        whoAmI !== undefined &&
        issue !== undefined &&
        asks !== undefined &&
        (decisionsRefused || decisions !== undefined) &&
        coverage !== undefined &&
        (repliesRefused || replies !== undefined),
    };
  }, [
    changes,
    coverage,
    decisions,
    issue,
    issueKey,
    openAsks,
    reads,
    refused,
    replies,
    viewer,
    whoAmI,
  ]);
}

export type WaitingRequest = Extract<WaitingItem, { kind: "approval" }>;

export function useWaitingRequests(issueKey: string): readonly WaitingRequest[] {
  const viewer = useQuery({ ...whoAmIQuery(), ...EVENT_FRESH }).data?.login;
  const read = useMemo(() => issueOpenAsksQuery(issueKey), [issueKey]);
  const openAsks = useQuery({ ...read, ...EVENT_FRESH }).data;
  const refused = useRefusedReads();
  return useMemo(
    () =>
      waitingItems({
        asks: readableAsks(openAsks, read.queryKey, refused),
        changes: undefined,
        coverage: undefined,
        decisions: undefined,
        issue: undefined,
        replies: undefined,
        viewer,
      }).filter((item): item is WaitingRequest => item.kind === "approval"),
    [openAsks, read, refused, viewer]
  );
}
