import { hashKey, type QueryClient } from "@tanstack/react-query";

import { type BoardReadScope, boardPageQuery } from "../../api/board-reads";
import { failedRead } from "../../api/query-client";
import { afterComponents } from "../../components/after-components";
import { fieldWritesOf } from "../issue/issue-field-writes";
import { writesOf } from "../writes/write-store";
import { boardCells } from "./board-cache";
import type { IssueStatus } from "./board-model";

export function followPickAnswers(
  client: QueryClient,
  scope: BoardReadScope,
  card: { readonly key: string; readonly status: IssueStatus },
  allAnswered: () => void
): () => void {
  const cache = client.getQueryCache();
  const lanes = boardCells(scope)
    .filter(({ status }) => status === card.status)
    .map((cell) => hashKey(boardPageQuery(scope.project, scope.filters, cell).queryKey));
  const writeOut = () =>
    fieldWritesOf(client, { field: "priority", issueKey: card.key }).some(({ live }) => live);
  const readCountsByOwedLane = new Map<string, boolean>();
  const oweEveryLane = () => {
    for (const lane of lanes) readCountsByOwedLane.set(lane, false);
  };
  if (writeOut()) oweEveryLane();
  else {
    for (const lane of lanes) {
      const query = cache.get(lane);
      if (query === undefined) continue;
      const readOut = query.state.fetchStatus !== "idle";
      const unanswered = failedRead(client, query.queryKey)?.refused === false;
      if (readOut || unanswered) readCountsByOwedLane.set(lane, readOut);
    }
  }
  let ending: (() => void) | undefined;
  const settle = () => {
    ending?.();
    const over = readCountsByOwedLane.size === 0 && !writeOut();
    ending = over ? afterComponents(allAnswered) : undefined;
  };
  const stopWrites = writesOf(client).subscribe(() => {
    if (writeOut()) oweEveryLane();
    settle();
  }, [{ target: `issue:${card.key}` }]);
  const stopReads = cache.subscribe((event) => {
    if (event.type !== "updated") return;
    const { action, query } = event;
    const readCounts = readCountsByOwedLane.get(query.queryHash);
    if (readCounts === undefined) return;
    if (action.type === "fetch") {
      const readsWholeLane = action.meta?.fetchMore === undefined;
      readCountsByOwedLane.set(query.queryHash, readsWholeLane && !writeOut());
      return;
    }
    const answered =
      (action.type === "success" && action.manual !== true) ||
      (action.type === "error" && failedRead(client, query.queryKey)?.refused === true);
    if (!readCounts || !answered) return;
    readCountsByOwedLane.delete(query.queryHash);
    settle();
  });
  settle();
  return () => {
    ending?.();
    stopWrites();
    stopReads();
  };
}
