import type { AskThreadPage, CommentThreadPage, MessageThreadPage } from "@legion/contracts";
import { hashKey, type InfiniteData, type QueryKey, useQueryClient } from "@tanstack/react-query";
import { useLayoutEffect } from "react";

import { watchListItemRecovery } from "../../api/query-client";
import { readRefusedItem } from "../refs/refused-item-read";

type ThreadPages = InfiniteData<AskThreadPage | CommentThreadPage | MessageThreadPage>;

function* threadReadKeys(issue: string, data: ThreadPages): Iterable<QueryKey> {
  for (const page of data.pages) {
    for (const row of page.threads ?? []) {
      if ("message" in row) {
        yield ["issue-message", issue, row.message.id];
        yield ["issue-message", issue, "thread", row.message.id];
        for (const reply of row.replies ?? []) yield ["issue-message", issue, reply.id];
      } else if ("comment" in row) {
        yield ["comment", row.comment.id];
        for (const reply of row.replies ?? []) yield ["comment", reply.id];
      } else {
        yield ["ask", row.id];
        if ("thread" in row) {
          for (const reply of row.thread?.replies ?? []) yield ["comment", reply.id];
        }
      }
    }
  }
}

export function useThreadItemRecovery(issue: string, listKeys: readonly QueryKey[]): void {
  const client = useQueryClient();
  const hashes = [...new Set(listKeys.map(hashKey))].join("\n");
  useLayoutEffect(() => {
    if (hashes === "") return;
    const stops = hashes.split("\n").map((listHash) =>
      watchListItemRecovery<ThreadPages>(
        client,
        listHash,
        (data) => threadReadKeys(issue, data),
        (key) => readRefusedItem(client, key)
      )
    );
    return () => {
      for (const stop of stops) stop();
    };
  }, [client, hashes, issue]);
}
