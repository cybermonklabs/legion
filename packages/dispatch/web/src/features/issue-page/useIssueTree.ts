import type { IssueDetails } from "@legion/contracts";
import {
  hashKey,
  type QueryKey,
  type QueryObserverResult,
  queryOptions,
  useQueries,
  useQuery,
} from "@tanstack/react-query";
import { useMemo, useRef } from "react";
import { api } from "../../api/client";
import { primarySpec, roleDocument } from "../../api/issue-cache";
import { type RowAnswer, useRowAnswers } from "../../api/page-error";
import {
  artifactBlocksQuery,
  issueAsksQuery,
  issueCommentsKey,
  issueCoverageQuery,
  issueResultsQuery,
  referenceTargetsQuery,
  whoAmIQuery,
} from "../../api/queries";
import { errorOf } from "../../hooks/read-button";
import { issueDecisionsQuery } from "../doc/spec-marks";
import { addAskedReference } from "../refs/asked-references";
import { type PublishedReferences, usePublishReferenceNames } from "../refs/reference-names";
import { EVENT_FRESH } from "../refs/reference-queries";
import {
  buildIssueTree,
  type DocumentBlocks,
  type IssueTreeReads,
  nodeWords,
  type TreeAsk,
  type TreeNode,
} from "./issue-tree";
import { citedReferences } from "./row-references";
import { NO_TARGET_NAMING, targetNaming } from "./target-naming";
import { askState } from "./tree-drafts";
import {
  blocksKey,
  blocksUnreadable,
  type FailedRead,
  failedLines,
  NO_FAILED_READS,
  type ReadKey,
  SOURCE_LINES,
} from "./tree-read-state";
import { useLineRefusals } from "./useLineRefusals";

export interface IssueTreeView {
  readonly failed: readonly FailedRead[];
  readonly reads: {
    readonly asks: IssueTreeReads["asks"];
    readonly comments: IssueTreeReads["comments"];
    readonly held: boolean;
  };
  readonly readsSettled: boolean;
  readonly blocksHeld: boolean;
  readonly blocksRead: boolean;
  readonly namesFailure: NamesFailure | undefined;
  readonly namesHeld: boolean;
  readonly published: PublishedReferences;
  readonly root: TreeNode;
}

export interface NamesFailure {
  readonly error?: unknown;
  readonly failure: number;
  readonly retry: () => void;
  readonly retrying: boolean;
  readonly speaks: boolean;
}

export function treeDocumentIds(issue: IssueDetails): string[] {
  const ids = new Set<string>();
  for (const document of [
    primarySpec(issue),
    roleDocument(issue, "plan"),
    roleDocument(issue, "verification"),
  ]) {
    if (document !== undefined) ids.add(document.id);
  }
  return [...ids];
}

function treeReferences(root: TreeNode, asks: readonly TreeAsk[] = []): string[] {
  const refs = new Set<string>();
  const walk = (node: TreeNode): void => {
    if (node.reference !== undefined) addAskedReference(refs, node.reference);
    for (const chip of [...node.chips, ...node.alsoUnder]) addAskedReference(refs, chip.ref);
    for (const reference of citedReferences(nodeWords(node))) addAskedReference(refs, reference);
    for (const reference of citedReferences(node.answer?.text ?? "", { wholeText: true })) {
      addAskedReference(refs, reference);
    }
    for (const child of node.children) walk(child);
  };
  walk(root);
  for (const ask of asks) {
    if (askState(ask) !== "declined") continue;
    for (const reference of citedReferences(ask.resolution?.reason ?? "", { wholeText: true })) {
      addAskedReference(refs, reference);
    }
  }
  return [...refs];
}

const NO_REFS: readonly string[] = [];
const NO_ROW_READS: readonly ReadKey[] = [];

function useLastAnswer<T>(value: T | undefined): T | undefined {
  const last = useRef(value);
  if (value !== undefined) last.current = value;
  return last.current;
}

function useLastAnswered(refs: readonly string[], answered: boolean): readonly string[] {
  const last = useRef<readonly string[]>([]);
  if (answered) last.current = refs;
  return last.current;
}

export const issueCommentsQuery = (key: string) =>
  queryOptions({
    queryKey: issueCommentsKey(key),
    queryFn: () => api.listComments(key),
  });

<<<<<<< 0a8ae54a4482e5d8e377eecf16a1e59e3ff3fe1f
export const issueMessagesQuery = (key: string) =>
  queryOptions({
    queryKey: ["issue-messages", key],
    queryFn: () => api.listIssueMessages(key),
  });

export function treeReadKeys(issue: IssueDetails): readonly QueryKey[] {
  const { key } = issue;
  return [
    issueCoverageQuery(key),
    issueDecisionsQuery(key, true),
    issueResultsQuery(key),
    issueAsksQuery(key),
    issueCommentsQuery(key),
    issueMessagesQuery(key),
    ...treeDocumentIds(issue).map(artifactBlocksQuery),
  ].map(({ queryKey }) => queryKey);
}

export function treeReads(issue: IssueDetails): readonly ReadKey[] {
  return [
    ...Object.values(SOURCE_LINES).map((line) => line.key),
    ...treeDocumentIds(issue).map(blocksKey),
  ];
}

export function useIssueTree(
  issue: IssueDetails,
  rowReads: readonly ReadKey[] = NO_ROW_READS
): IssueTreeView {
=======
export function useIssueTree(issue: IssueDetails): IssueTreeView {
>>>>>>> 1fa43df4aac76f2b7f6b3053e8e7335e5fea6238
  const key = issue.key;
  const rowAnswer = useRowAnswers(treeReadKeys(issue));
  const drawn = <T>(
    line: ReadKey,
    { queryKey }: { readonly queryKey: QueryKey },
    read: QueryObserverResult<T>
  ): RowAnswer<QueryObserverResult<T>> =>
    rowReads.includes(line) ? rowAnswer(queryKey, read) : read;
  const own = useQueries({
    combine: (
      answers
    ): {
      data: Pick<IssueTreeReads, keyof typeof SOURCE_LINES>;
      failed: readonly FailedRead[];
      held: boolean;
      pending: boolean;
    } => {
<<<<<<< 0a8ae54a4482e5d8e377eecf16a1e59e3ff3fe1f
      const coverage = drawn("coverage", issueCoverageQuery(key), answers[0]);
      const decisions = drawn("issue-decisions", issueDecisionsQuery(key, true), answers[1]);
      const results = drawn("results", issueResultsQuery(key), answers[2]);
      const asks = drawn("asks", issueAsksQuery(key), answers[3]);
      const comments = drawn("comments", issueCommentsQuery(key), answers[4]);
      const messages = drawn("messages", issueMessagesQuery(key), answers[5]);
=======
      const [coverage, decisions, results, asks, comments] = answers;
>>>>>>> 1fa43df4aac76f2b7f6b3053e8e7335e5fea6238
      return {
        data: {
          asks: asks.data,
          comments: comments.data,
          coverage: coverage.data,
          decisions: decisions.data,
          results: results.data,
        },
        failed: failedLines([
<<<<<<< 0a8ae54a4482e5d8e377eecf16a1e59e3ff3fe1f
          [coverage, SOURCE_LINES.coverage, issueCoverageQuery(key)],
          [decisions, SOURCE_LINES.decisions, issueDecisionsQuery(key, true)],
          [results, SOURCE_LINES.results, issueResultsQuery(key)],
          [asks, SOURCE_LINES.asks, issueAsksQuery(key)],
          [comments, SOURCE_LINES.comments, issueCommentsQuery(key)],
          [messages, SOURCE_LINES.messages, issueMessagesQuery(key)],
=======
          [coverage, SOURCE_LINES.coverage],
          [decisions, SOURCE_LINES.decisions],
          [results, SOURCE_LINES.results],
          [asks, SOURCE_LINES.asks],
          [comments, SOURCE_LINES.comments],
>>>>>>> 1fa43df4aac76f2b7f6b3053e8e7335e5fea6238
        ]),
        held: [coverage, decisions, results, asks, comments, messages].every(
          (answer) => answer.data !== undefined
        ),
        pending: answers.some((answer) => answer.isPending),
      };
    },
    queries: [
      { ...issueCoverageQuery(key), ...EVENT_FRESH },
      { ...issueDecisionsQuery(key, true), ...EVENT_FRESH },
      { ...issueResultsQuery(key), ...EVENT_FRESH },
      { ...issueAsksQuery(key), ...EVENT_FRESH },
      { ...issueCommentsQuery(key), ...EVENT_FRESH },
    ],
  });
  const who = useQuery({ ...whoAmIQuery(), ...EVENT_FRESH });
  const viewer = who.data?.login;
  const documentIds = treeDocumentIds(issue);
  const documents = useQueries({
    combine: (
      reads
    ): {
      blocks: DocumentBlocks[];
      failed: readonly FailedRead[];
      held: boolean;
      pending: boolean;
      read: boolean;
    } => {
      const answers = reads.map((read, index) => {
        const id = documentIds[index] ?? "";
        return { id, read: drawn(blocksKey(id), artifactBlocksQuery(id), read) };
      });
      return {
        blocks: answers.map(({ id, read }) => ({ artifactId: id, blocks: read.data ?? [] })),
        failed: failedLines(
          answers.map(({ id, read }) => [
            read,
            {
              bringsQuestions: false,
              key: blocksKey(id),
              message: blocksUnreadable(issue, id),
            },
            artifactBlocksQuery(id),
          ])
        ),
        held: answers.every(({ read }) => read.data !== undefined),
        pending: reads.some((read) => read.isPending),
        read: reads.every((read) => read.isSuccess),
      };
    },
    queries: documentIds.map((id) => ({ ...artifactBlocksQuery(id), ...EVENT_FRESH })),
  });
  const reads = useMemo<IssueTreeReads>(
    () => ({
      ...own.data,
      documents: documents.blocks,
      issue,
      viewer,
    }),
    [documents.blocks, issue, own.data, viewer]
  );
  const unnamed = useMemo(() => buildIssueTree(reads), [reads]);
  const refs = useMemo(() => treeReferences(unnamed, own.data.asks), [unnamed, own.data.asks]);
  const readsSettled = !own.pending && !documents.pending;
  const treeRead = readsSettled && !who.isPending;
  const askedFor = useLastAnswer(treeRead ? refs : undefined) ?? NO_REFS;
  const targetsQuery = useMemo(() => referenceTargetsQuery(askedFor), [askedFor]);
  const targetsHash = useMemo(() => hashKey(targetsQuery.queryKey), [targetsQuery]);
  const targets = useQuery({ ...targetsQuery, ...EVENT_FRESH });
  const targetsAnswered = targets.data !== undefined;
  const firstAnsweredSet = useLastAnswered(askedFor, targetsAnswered);
  const firstHeld = useQuery({
    ...referenceTargetsQuery(firstAnsweredSet),
    ...EVENT_FRESH,
    enabled: false,
  });
  const firstAnswer = targets.data ?? firstHeld.data;
  const first = useMemo(
    () => (firstAnswer === undefined ? undefined : (firstAnswer.targets ?? [])),
    [firstAnswer]
  );
  const firstTree = useMemo(
    () => (first === undefined ? unnamed : buildIssueTree({ ...reads, targets: first })),
    [first, reads, unnamed]
  );
  const kept = useRef<readonly string[]>([]);
  const extra = useMemo(() => {
    if (first === undefined) return [];
    const asked = new Set(askedFor);
    const held = new Set(refs);
    const before = new Set(kept.current);
    return treeReferences(firstTree).filter(
      (reference) => !asked.has(reference) && (!held.has(reference) || before.has(reference))
    );
  }, [askedFor, first, firstTree, refs]);
  kept.current = extra;
  const moreQuery = useMemo(() => referenceTargetsQuery(extra), [extra]);
  const moreHash = useMemo(() => hashKey(moreQuery.queryKey), [moreQuery]);
  const more = useQuery({ ...moreQuery, ...EVENT_FRESH });
  const moreAnswered = extra.length === 0 || more.data !== undefined;
  const moreAnsweredSet = useLastAnswered(extra, moreAnswered);
  const moreHeld = useQuery({
    ...referenceTargetsQuery(moreAnsweredSet),
    ...EVENT_FRESH,
    enabled: false,
  });
  const moreAnswer = more.data ?? moreHeld.data;
  const named = useMemo(() => {
    const added = moreAnswer?.targets ?? [];
    if (first === undefined || added.length === 0) return first;
    const asked = new Set(extra);
    const ordered = [
      ...added.filter((target) => !asked.has(target.ref)),
      ...first,
      ...added.filter((target) => asked.has(target.ref)),
    ];
    return [...new Map(ordered.map((target) => [target.ref, target])).values()];
  }, [extra, first, moreAnswer]);
  const namesHeld = first !== undefined;
  const [{ refusals: failure, speaks, stands }] = useLineRefusals([
    [
      { errorUpdateCount: targets.errorUpdateCount, failing: !targetsAnswered, hash: targetsHash },
      { errorUpdateCount: more.errorUpdateCount, failing: !moreAnswered, hash: moreHash },
    ],
  ]);
  const retrying =
    (!targetsAnswered && targets.fetchStatus !== "idle") ||
    (!moreAnswered && more.fetchStatus !== "idle");
  const error = errorOf([...(targetsAnswered ? [] : [targets]), ...(moreAnswered ? [] : [more])]);
  const { refetch: refetchTargets } = targets;
  const { refetch: refetchMore } = more;
  const namesFailure = useMemo(
    (): NamesFailure | undefined =>
      stands
        ? {
            error,
            failure,
            retry: () => {
              if (!targetsAnswered) void refetchTargets();
              if (!moreAnswered) void refetchMore();
            },
            retrying,
            speaks,
          }
        : undefined,
    [
      error,
      failure,
      moreAnswered,
      refetchMore,
      refetchTargets,
      retrying,
      speaks,
      stands,
      targetsAnswered,
    ]
  );
  const naming = useMemo(
    () =>
      named === undefined
        ? NO_TARGET_NAMING
        : targetNaming({ documents: documents.blocks, issue, targets: named }),
    [documents.blocks, issue, named]
  );
  const published = useMemo<PublishedReferences>(
    () => ({ ...naming, asked: new Set([...refs, ...extra]) }),
    [extra, naming, refs]
  );
  usePublishReferenceNames(published);
  const root = useMemo(
    () =>
      named === undefined || named === first
        ? firstTree
        : buildIssueTree({ ...reads, targets: named }),
    [first, firstTree, named, reads]
  );
  const conversation = useMemo(
    (): IssueTreeView["reads"] => ({
      asks: own.data.asks,
      comments: own.data.comments,
      held: own.held,
    }),
    [own.data.asks, own.data.comments, own.held]
  );
  const failed = useMemo(
    () =>
      own.failed.length + documents.failed.length === 0
        ? NO_FAILED_READS
        : [...own.failed, ...documents.failed],
    [documents.failed, own.failed]
  );
  return useMemo(
    () => ({
      blocksHeld: documents.held,
      blocksRead: documents.read,
      failed,
      namesFailure,
      namesHeld,
      published,
      root,
      reads: conversation,
      readsSettled,
    }),
    [
      conversation,
      documents.held,
      documents.read,
      failed,
      namesFailure,
      namesHeld,
      published,
      readsSettled,
      root,
    ]
  );
}
