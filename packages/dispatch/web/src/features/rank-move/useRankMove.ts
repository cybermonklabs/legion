import { useMutation, useQueryClient } from "@tanstack/react-query";
import { useState } from "react";

import { ApiError, issuePatchRequest } from "../../api/client";
import type { IssueSummary, UpdateIssueInput } from "../../api/types";
import { useKeyedWrite } from "../writes/useKeyedWrite";

export interface MoveCache<Snapshot> {
  readonly queryKey: readonly unknown[];
  read(): Snapshot | undefined;
  rows(snapshot: Snapshot): readonly IssueSummary[];
  place(snapshot: Snapshot, rows: readonly IssueSummary[]): void;
  restore(snapshot: Snapshot): void;
}

interface RankWrite {
  key: string;
  input: UpdateIssueInput;
}

export type RankDestination = (shown: readonly IssueSummary[], from: number) => number;

interface MoveIntent {
  key: string;
  destination: RankDestination;
}

export function useRankMove<Snapshot>(scope: string, cache: MoveCache<Snapshot>) {
  const client = useQueryClient();
  const [error, setError] = useState<string>();
  const write = useKeyedWrite({
    inline: true,
    label: ({ key }: RankWrite) => `Move ${key} in the Issues list`,
    request: ({ key, input }: RankWrite) => issuePatchRequest(key, input),
    target: ({ key }: RankWrite) => `issue:${key}`,
  });
  const turn = useMutation({
    networkMode: "always",
    scope: { id: `rank:${scope}` },
    mutationFn: async ({ key, destination }: MoveIntent) => {
      await client.cancelQueries({ exact: true, queryKey: cache.queryKey });
      const snapshot = cache.read();
      if (snapshot === undefined) return;
      const shown = cache.rows(snapshot);
      const from = shown.findIndex((issue) => issue.key === key);
      const issue = shown[from];
      if (issue === undefined) return;
      const to = destination(shown, from);
      if (to < 0 || to >= shown.length || to === from) return;
      const rows = shown.slice();
      rows.splice(from, 1);
      rows.splice(to, 0, issue);
      setError(undefined);
      cache.place(snapshot, rows);
      try {
        await write.mutateAsync({
          key,
          input: {
            expected_sequence: issue.last_seq,
            rank: { after: rows[to - 1]?.key, before: rows[to + 1]?.key },
          },
        });
      } catch (cause) {
        cache.restore(snapshot);
        setError(
          cause instanceof ApiError &&
            (cause.code === "RANK_INPUT" || cause.code === "ISSUE_CHANGED")
            ? "The list changed while you were moving this issue. Try again."
            : cause instanceof Error
              ? cause.message
              : "Could not move the issue."
        );
      }
      await client.invalidateQueries({ exact: true, queryKey: cache.queryKey });
    },
  });
  return { move: turn.mutate, error, pending: turn.isPending };
}
