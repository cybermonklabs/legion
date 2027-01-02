import type { IssueDetails } from "@legion/contracts";
import { useQueries, useQuery } from "@tanstack/react-query";
import { useCallback, useMemo } from "react";
import { usePageRead } from "../../../api/page-error";
import { artifactBlocksQuery, issueAsksQuery } from "../../../api/queries";
import { readOut } from "../../../hooks/read-button";
import type { PageRead } from "../../../lib/page-read";
import { compareTimestamps } from "../../../lib/timestamps";
import { issueDecisionsQuery } from "../../doc/spec-marks";
import { EVENT_FRESH } from "../../refs/reference-queries";
import { standsFailed } from "../../refs/reference-target";
import { changeDocumentIds, decisionChanges } from "../decision-review";
import type { DocumentBlocks, TreeNode } from "../issue-tree";
import { treeContext } from "../target-naming";
import { nodesInOrder } from "../tree-keys";
import { blocksKey, SOURCE_LINES } from "../tree-read-state";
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
  readonly changeReads: ReadonlySet<string>;
  readonly errors: Readonly<Record<DecisionsRead, unknown>>;
  readonly failures: Readonly<Record<DecisionsRead, number>>;
  readonly parts: DecisionsParts;
  readonly reads: Readonly<Record<DecisionsRead, PageRead>>;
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
  const decisionsQuery = issueDecisionsQuery(issue.key, true);
  const decisionsRead = useQuery({ ...decisionsQuery, ...EVENT_FRESH });
  const decisions = decisionsRead.data;
  const asksQuery = issueAsksQuery(issue.key);
  const asksRead = useQuery({ ...asksQuery, ...EVENT_FRESH });
  const asks = asksRead.data;
  const reads = {
    asks: usePageRead(asksQuery.queryKey, asksRead),
    "issue-decisions": usePageRead(decisionsQuery.queryKey, decisionsRead),
  };
  const comments = useQuery({ ...issueCommentsQuery(issue.key), ...EVENT_FRESH }).data;
  const decided = changeDocumentIds(issue, decisions);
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
  const decisionsFetching = readOut(decisionsRead);
  const asksFetching = readOut(asksRead);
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
  const errors = { asks: asksRead.error, "issue-decisions": decisionsRead.error };
  const refetchDecisions = decisionsRead.refetch;
  const refetchAsks = asksRead.refetch;
  const retry = useCallback(
    (read: DecisionsRead) => {
      void (read === "issue-decisions" ? refetchDecisions() : refetchAsks());
    },
    [refetchAsks, refetchDecisions]
  );
  const changeReads = new Set<string>([SOURCE_LINES.comments.key, ...documentIds.map(blocksKey)]);
  const changes = useMemo(
    () => decisionChanges(decisions, comments, issue, documents),
    [decisions, comments, issue, documents]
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
  return {
    changeReads,
    errors,
    failures,
    parts,
    reads,
    readsHeld,
    retry,
    retrying,
    unreadable,
    writeUps,
  };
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
