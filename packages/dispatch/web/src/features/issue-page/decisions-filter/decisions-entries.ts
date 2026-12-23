import { useQueries, useQuery } from "@tanstack/react-query";
import { useCallback, useMemo } from "react";

import { artifactBlocksQuery, issueAsksQuery } from "../../../api/queries";
import type { IssueDetails } from "../../../api/types";
import { compareTimestamps } from "../../../lib/timestamps";
import { issueDecisionsQuery } from "../../doc/spec-marks";
import { EVENT_FRESH, standsFailed } from "../../refs/reference-target";
import { changeDocumentIds, decisionChanges } from "../decision-review";
import type { DocumentBlocks, TreeNode } from "../issue-tree";
import { treeContext } from "../target-naming";
import { nodesInOrder } from "../tree-keys";
import { issueCommentsQuery, treeDocumentIds } from "../useIssueTree";
import {
  askIdOf,
  type DecisionsEntry,
  type DecisionsParts,
  decisionsParts,
  placements,
} from "./decisions-parts";

type DecisionsRead = "issue-decisions" | "asks";

interface DecisionsEntries {
  readonly failures: Readonly<Record<DecisionsRead, number>>;
  readonly parts: DecisionsParts;
  readonly readsHeld: boolean;
  readonly retry: (read: DecisionsRead) => void;
  readonly retrying: readonly DecisionsRead[];
  readonly unreadable: readonly DecisionsRead[];
  readonly writeUps: ReadonlyMap<string, ReadonlySet<string>> | undefined;
}

export function useDecisionsEntries({
  issue,
  reader,
  root,
  view,
}: {
  issue: IssueDetails;
  reader: string | undefined;
  root: TreeNode;
  view: TreeNode;
}): DecisionsEntries {
  const decisionsRead = useQuery({ ...issueDecisionsQuery(issue.key, true), ...EVENT_FRESH });
  const decisions = decisionsRead.data;
  const asksRead = useQuery({ ...issueAsksQuery(issue.key), ...EVENT_FRESH });
  const asks = asksRead.data;
  const comments = useQuery({ ...issueCommentsQuery(issue.key), ...EVENT_FRESH }).data;
  // The blocks of each document the tree reads that a decision's block stands in, which name the
  // decision whose block holds each Change's anchor and so the decision it changes, under the
  // key the tree reads them by, as the header's count reads them (`IssuePropertiesRow.tsx`). A
  // document no decision stands in is not read here. `combine` keeps one value for them,
  // replaced only when a document's own read changes, as the tree's does (`useIssueTree`).
  const decided = changeDocumentIds(decisions);
  const documentIds = treeDocumentIds(issue).filter((id) => decided.has(id));
  const documents = useQueries({
    combine: (answers): DocumentBlocks[] =>
      answers.flatMap((answer, index) => {
        const artifactId = documentIds[index];
        return artifactId === undefined || answer.data === undefined
          ? []
          : [{ artifactId, blocks: answer.data }];
      }),
    queries: documentIds.map((id) => ({ ...artifactBlocksQuery(id), ...EVENT_FRESH })),
  });
  const readsHeld = decisions !== undefined && asks !== undefined;
  const decisionsRefused = standsFailed(decisionsRead);
  const asksRefused = standsFailed(asksRead);
  const unreadable = useMemo<readonly DecisionsRead[]>(
    () => [
      ...(decisionsRefused ? (["issue-decisions"] as const) : []),
      ...(asksRefused ? (["asks"] as const) : []),
    ],
    [asksRefused, decisionsRefused]
  );
  const decisionsFetching = decisionsRead.isFetching;
  const asksFetching = asksRead.isFetching;
  const retrying = useMemo<readonly DecisionsRead[]>(
    () => [
      ...(decisionsFetching ? (["issue-decisions"] as const) : []),
      ...(asksFetching ? (["asks"] as const) : []),
    ],
    [asksFetching, decisionsFetching]
  );
  const decisionsFailures = decisionsRead.errorUpdateCount;
  const asksFailures = asksRead.errorUpdateCount;
  const failures = useMemo<Readonly<Record<DecisionsRead, number>>>(
    () => ({ asks: asksFailures, "issue-decisions": decisionsFailures }),
    [asksFailures, decisionsFailures]
  );
  const refetchDecisions = decisionsRead.refetch;
  const refetchAsks = asksRead.refetch;
  const retry = useCallback(
    (read: DecisionsRead) => {
      void (read === "issue-decisions" ? refetchDecisions() : refetchAsks());
    },
    [refetchAsks, refetchDecisions]
  );
  const changes = useMemo(
    () => decisionChanges(decisions, comments, documents),
    [decisions, comments, documents]
  );
  const nodeIdOf = useMemo(() => treeContext({ issue }).nodeIdOf, [issue]);
  const restating = useMemo(() => {
    const placed = placements(root);
    const found = new Map<string, ReadonlySet<string>>();
    for (const { node, parent } of placed.values()) {
      if (node.type !== "reading" || parent === undefined) continue;
      const held = placed.get(parent.id)?.node;
      if (held === undefined || askIdOf(held) === undefined || held.answer === undefined) continue;
      found.set(node.id, new Set([held.id]));
    }
    return found;
  }, [root]);
  const parts = useMemo<DecisionsParts>(() => {
    const model = decisionsParts({
      asks,
      changes,
      decisions,
      issueKey: issue.key,
      nodeIdOf,
      reader,
      root,
      view,
    });
    return {
      ...model,
      named: model.named.filter((entry) => !restating.has(entry.node.id)),
      others: [],
      yours:
        model.others.length === 0
          ? model.yours
          : newestFirst([...model.yours, ...model.others], root),
    };
  }, [asks, changes, decisions, issue.key, nodeIdOf, reader, restating, root, view]);
  const writeUps =
    (asks === undefined && !asksRefused) || (decisions === undefined && !decisionsRefused)
      ? undefined
      : restating;
  return { failures, parts, readsHeld, retry, retrying, unreadable, writeUps };
}

function newestFirst(
  entries: readonly DecisionsEntry[],
  root: TreeNode
): readonly DecisionsEntry[] {
  const place = new Map<string, number>();
  for (const node of nodesInOrder(root)) if (!place.has(node.id)) place.set(node.id, place.size);
  return [...entries].sort((one, other) => {
    const left = one.at;
    const right = other.at;
    if (left !== undefined && right !== undefined) {
      const newer = compareTimestamps(right, left);
      if (newer !== 0) return newer;
    } else if (left !== right) {
      return left === undefined ? 1 : -1;
    }
    return (place.get(one.node.id) ?? place.size) - (place.get(other.node.id) ?? place.size);
  });
}
