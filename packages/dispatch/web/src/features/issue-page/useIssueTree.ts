import { hashKey, queryOptions, useQueries, useQuery } from "@tanstack/react-query";
import { useMemo, useRef } from "react";

import { api } from "../../api/client";
import { primarySpec, roleDocument } from "../../api/issue-cache";
import { noteOpening } from "../../lib/opening-diagnostic";
import {
  artifactBlocksQuery,
  issueAsksQuery,
  issueCommentsKey,
  issueCoverageQuery,
  issueResultsQuery,
  referenceTargetsQuery,
  whoAmIQuery,
} from "../../api/queries";
import type { IssueDetails } from "../../api/types";
import { issueDecisionsQuery } from "../doc/spec-marks";
import { type PublishedReferences, usePublishReferenceNames } from "../refs/reference-names";
import { EVENT_FRESH, standsFailed } from "../refs/reference-target";
import {
  buildIssueTree,
  type DocumentBlocks,
  type IssueTreeReads,
  nodeWords,
  type TreeAsk,
  type TreeNode,
} from "./issue-tree";
import { addAskedReference, citedReferences } from "./row-references";
import { NO_TARGET_NAMING, targetNaming } from "./target-naming";
import { askState } from "./tree-drafts";
import {
  blocksKey,
  blocksUnreadable,
  type FailedRead,
  failedLines,
  NO_FAILED_READS,
  SOURCE_LINES,
} from "./tree-read-state";
import { useLineRefusals } from "./useLineRefusals";

export interface IssueTreeView {
  readonly failed: readonly FailedRead[];
  readonly reads: {
    readonly asks: IssueTreeReads["asks"];
    readonly comments: IssueTreeReads["comments"];
    readonly held: boolean;
    readonly messages: IssueTreeReads["messages"];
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

export const issueMessagesQuery = (key: string) =>
  queryOptions({
    queryKey: ["issue-messages", key],
    queryFn: () => api.listIssueMessages(key),
  });

export function useIssueTree(issue: IssueDetails): IssueTreeView {
  const key = issue.key;
  const own = useQueries({
    combine: (
      answers
    ): {
      data: Pick<IssueTreeReads, keyof typeof SOURCE_LINES>;
      failed: readonly FailedRead[];
      held: boolean;
      pending: boolean;
    } => {
      const [coverage, decisions, results, asks, comments, messages] = answers;
      noteOpening("tree-own-reads", {
        issue: key,
        sources: answers.map((answer, index) => ({
          dataHeld: answer.data !== undefined,
          error: answer.error instanceof Error ? answer.error.message : answer.error,
          fetchStatus: answer.fetchStatus,
          isPending: answer.isPending,
          source: ["coverage", "decisions", "results", "asks", "comments", "messages"][index],
          status: answer.status,
        })),
      });
      return {
        data: {
          asks: asks.data,
          comments: comments.data,
          coverage: coverage.data,
          decisions: decisions.data,
          messages: messages.data,
          results: results.data,
        },
        failed: failedLines([
          [coverage, SOURCE_LINES.coverage],
          [decisions, SOURCE_LINES.decisions],
          [results, SOURCE_LINES.results],
          [asks, SOURCE_LINES.asks],
          [comments, SOURCE_LINES.comments],
          [messages, SOURCE_LINES.messages],
        ]),
        held: answers.every((answer) => answer.data !== undefined),
        pending: answers.some((answer) => answer.isPending),
      };
    },
    queries: [
      { ...issueCoverageQuery(key), ...EVENT_FRESH },
      { ...issueDecisionsQuery(key, true), ...EVENT_FRESH },
      { ...issueResultsQuery(key), ...EVENT_FRESH },
      { ...issueAsksQuery(key), ...EVENT_FRESH },
      { ...issueCommentsQuery(key), ...EVENT_FRESH },
      { ...issueMessagesQuery(key), ...EVENT_FRESH },
    ],
  });
  const who = useQuery({ ...whoAmIQuery(), ...EVENT_FRESH });
  const viewer = who.data?.login;
  const documentIds = treeDocumentIds(issue);
  const documents = useQueries({
    combine: (
      answers
    ): {
      blocks: DocumentBlocks[];
      failed: readonly FailedRead[];
      held: boolean;
      pending: boolean;
      read: boolean;
    } => {
      noteOpening("tree-document-reads", {
        issue: key,
        sources: answers.map((answer, index) => ({
          artifactId: documentIds[index],
          dataHeld: answer.data !== undefined,
          error: answer.error instanceof Error ? answer.error.message : answer.error,
          fetchStatus: answer.fetchStatus,
          isPending: answer.isPending,
          status: answer.status,
        })),
      });
      return {
        blocks: answers.map((answer, index) => ({
          artifactId: documentIds[index] ?? "",
          blocks: answer.data ?? [],
        })),
        failed: failedLines(
          answers.flatMap((answer, index) => {
            if (!standsFailed(answer)) return [];
            const id = documentIds[index] ?? "";
            const line = {
              bringsQuestions: false,
              key: blocksKey(id),
              message: blocksUnreadable(issue, id),
            };
            return [[answer, line] as const];
          })
        ),
        held: answers.every((answer) => answer.data !== undefined),
        pending: answers.some((answer) => answer.isPending),
        read: answers.every((answer) => answer.isSuccess),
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
  noteOpening("tree-read-settlement", {
    documentsHeld: documents.held,
    documentsPending: documents.pending,
    issue: key,
    ownHeld: own.held,
    ownPending: own.pending,
    readsSettled,
  });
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
  const retrying = (!targetsAnswered && targets.isFetching) || (!moreAnswered && more.isFetching);
  const { refetch: refetchTargets } = targets;
  const { refetch: refetchMore } = more;
  const namesFailure = useMemo(
    (): NamesFailure | undefined =>
      stands
        ? {
            failure,
            retry: () => {
              if (!targetsAnswered) void refetchTargets();
              if (!moreAnswered) void refetchMore();
            },
            retrying,
            speaks,
          }
        : undefined,
    [failure, moreAnswered, refetchMore, refetchTargets, retrying, speaks, stands, targetsAnswered]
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
      messages: own.data.messages,
    }),
    [own.data.asks, own.data.comments, own.data.messages, own.held]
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
