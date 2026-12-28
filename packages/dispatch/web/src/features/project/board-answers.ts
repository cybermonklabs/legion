import { hashKey, type QueryClient } from "@tanstack/react-query";

import { type BoardReadScope, boardPageQuery } from "../../api/board-reads";
import { failedRead } from "../../api/query-client";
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
  const cells = boardCells(scope)
    .filter(({ status }) => card.statuses.has(status))
    .map((cell) => hashKey(boardPageQuery(scope.project, scope.filters, cell).queryKey));
  const pickOut = () =>
    fieldWritesOf(client, { field: "priority", issueKey: card.key }).some(({ live }) => live);
  const readCountsByOwedCell = new Map<string, boolean>();
  const oweEveryCell = () => {
    for (const cell of cells) readCountsByOwedCell.set(cell, false);
  };
  if (pickOut()) oweEveryCell();
  else {
    for (const cell of cells) {
      const query = cache.get(cell);
      if (query === undefined) continue;
      const readOut = query.state.fetchStatus !== "idle";
      const unanswered = failedRead(client, query.queryKey)?.refused === false;
      if (readOut || unanswered) readCountsByOwedCell.set(cell, readOut);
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
    if (event.type !== "updated") return;
    const { action, query } = event;
    const readCounts = readCountsByOwedCell.get(query.queryHash);
    if (readCounts === undefined) return;
    if (action.type === "fetch") {
      const readsWholeCell = action.meta?.fetchMore === undefined;
      readCountsByOwedCell.set(query.queryHash, readsWholeCell && !pickOut());
      return;
    }
    const answered =
      (action.type === "success" && action.manual !== true) ||
      (action.type === "error" && failedRead(client, query.queryKey)?.refused === true);
    if (!readCounts || !answered) return;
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
