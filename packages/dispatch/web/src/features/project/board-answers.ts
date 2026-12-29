import { hashKey, type QueryClient } from "@tanstack/react-query";

import { type BoardReadScope, boardPageQuery } from "../../api/board-reads";
import { endsRead, failedRead } from "../../api/query-client";
import { afterComponents } from "../../components/after-components";
import { fieldWritesOf } from "../issue/issue-field-writes";
import { writesOf } from "../writes/write-store";
import { boardCells } from "./board-cache";

export function followCardAnswers(
  client: QueryClient,
  scope: BoardReadScope,
  card: { readonly key: string; readonly statuses: ReadonlySet<string> },
  allAnswered: () => void
): () => void {
  const cache = client.getQueryCache();
  const cells = new Set(
    boardCells(scope)
      .filter(({ status }) => card.statuses.has(status))
      .map((cell) => hashKey(boardPageQuery(scope.project, scope.filters, cell).queryKey))
  );
  const drawnCells = () =>
    cache.findAll({ predicate: ({ queryHash }) => cells.has(queryHash), type: "active" });
  const pickOut = () =>
    fieldWritesOf(client, { field: "priority", issueKey: card.key }).some(({ live }) => live);
  const readCountsByOwedCell = new Map<string, boolean>();
  const oweEveryCell = () => {
    for (const { queryHash } of drawnCells()) readCountsByOwedCell.set(queryHash, false);
  };
  if (pickOut()) oweEveryCell();
  else {
    for (const { queryHash, queryKey, state } of drawnCells()) {
      const readOut = state.fetchStatus !== "idle";
      const unanswered = failedRead(client, queryKey)?.refused === false;
      if (readOut || unanswered) readCountsByOwedCell.set(queryHash, readOut);
    }
  }
  let ending: (() => void) | undefined;
  const settle = () => {
    ending?.();
    const over = readCountsByOwedCell.size === 0 && !pickOut();
    ending = over ? afterComponents(allAnswered) : undefined;
  };
  const stopWrites = writesOf(client).subscribe(() => {
    if (pickOut()) oweEveryCell();
    settle();
  }, [{ target: `issue:${card.key}` }]);
  const stopReads = cache.subscribe((event) => {
    const { query } = event;
    const readCounts = readCountsByOwedCell.get(query.queryHash);
    if (readCounts === undefined) return;
    if (event.type === "updated" && event.action.type === "fetch") {
      const readsWholeCell = event.action.meta?.fetchMore === undefined;
      readCountsByOwedCell.set(query.queryHash, readsWholeCell && !pickOut());
      return;
    }
    const answered =
      readCounts && endsRead(event) && failedRead(client, query.queryKey)?.refused !== false;
    if (!answered && query.isActive()) return;
    readCountsByOwedCell.delete(query.queryHash);
    settle();
  });
  settle();
  return () => {
    ending?.();
    stopWrites();
    stopReads();
  };
}
