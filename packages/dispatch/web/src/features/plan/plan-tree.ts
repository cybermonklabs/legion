import type { IssueTreeRead } from "@legion/contracts/dispatch-api-v2";

import { api } from "../../api/client";
import { treeRetry } from "../conversation-tree/useConversationTree";
import { estimateMinutes } from "../issue-page/plan-filter/gantt-rows";
import type { ItemReference } from "../refs/routes";
import type { PlanTask } from "./plan-tasks";

export type PlanTreePage = Pick<IssueTreeRead, "cursor" | "nodes" | "tuples">;

async function readPlanTree(
  issueKey: string,
  signal: AbortSignal
): Promise<readonly PlanTreePage[]> {
  const pages: PlanTreePage[] = [];
  let cursor: string | null = null;
  do {
    const query: { view: "plan"; cursor?: string } =
      cursor === null ? { view: "plan" } : { cursor, view: "plan" };
    const page = (await api.get("/api/v2/issues/{key}/tree", { key: issueKey }, query, {
      signal,
    })) as PlanTreePage;
    pages.push(page);
    cursor = page.cursor ?? null;
  } while (cursor !== null);
  return pages;
}

export function planTreeQuery(issueKey: string) {
  return {
    queryFn: ({ signal }: { signal: AbortSignal }) => readPlanTree(issueKey, signal),
    queryKey: ["issue-plan-tree", issueKey] as const,
    retry: treeRetry,
  };
}

export function blockNodeReference(id: string): ItemReference | undefined {
  const hash = id.indexOf("#");
  const slash = id.indexOf("/");
  if (hash < 0 || slash <= 0 || slash > hash) return undefined;
  return `dispatch://${id.slice(0, slash)}/artifact/${id.slice(slash + 1, hash)}#b-${id.slice(hash + 1)}`;
}

export function childPlanTasks(
  issueKey: string,
  pages: readonly PlanTreePage[],
  childOrder: readonly string[]
): readonly PlanTask[] {
  const nodes = pages.flatMap((page) => page.nodes);
  const tuples = pages.flatMap((page) => page.tuples);
  const issueRank = new Map(childOrder.map((key, index) => [key, index]));
  for (const node of nodes) {
    if (node.issue !== undefined && !issueRank.has(node.issue)) {
      issueRank.set(node.issue, issueRank.size);
    }
  }
  const pointers = (id: string, kind: string): readonly string[] =>
    tuples.flatMap((tuple) =>
      tuple.kind === kind &&
      tuple.from.kind === "block" &&
      tuple.from.id === id &&
      tuple.to.kind === "block"
        ? (blockNodeReference(tuple.to.id) ?? [])
        : []
    );
  return nodes
    .flatMap((node) => {
      const reference = blockNodeReference(node.id);
      if (
        node.kind !== "block" ||
        node.supertag !== "plan_task" ||
        node.issue === undefined ||
        node.issue === issueKey ||
        node.block_id === undefined ||
        reference === undefined
      ) {
        return [];
      }
      const size = estimateMinutes(Number(node.attributes.size));
      const task: PlanTask = {
        child: node.issue,
        id: node.block_id,
        needs: pointers(node.id, "needs"),
        reference,
        serves: pointers(node.id, "serves"),
        words: node.text,
        ...(size === undefined ? {} : { size }),
      };
      return [
        { position: node.document?.position ?? 0, rank: issueRank.get(node.issue) ?? 0, task },
      ];
    })
    .sort((one, other) => one.rank - other.rank || one.position - other.position)
    .map((held) => held.task);
}
