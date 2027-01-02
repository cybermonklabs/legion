import type { IssueSummary } from "@legion/contracts";
import type { QueryClient } from "@tanstack/react-query";
import { projectIssuesQueryKey } from "../api/queries";
import type { BoardMoveView } from "../features/project/board-moves";

export function testBoardMoveView(
  client: QueryClient,
  project: string,
  labels: readonly string[] = []
): BoardMoveView {
  const queryKey = projectIssuesQueryKey(project, labels);
  return {
    cards: () => client.getQueryData<IssueSummary[]>(queryKey) ?? [],
    place: (next, previous) => {
      void client.cancelQueries({ queryKey, exact: true });
      client.setQueryData(queryKey, next);
      return {
        restore: () => {
          client.setQueryData(queryKey, previous);
        },
        refresh: async (landed) => {
          if (landed && labels.length > 0) {
            await client.invalidateQueries({ queryKey: projectIssuesQueryKey(project, []) });
          }
          await client.invalidateQueries({ queryKey });
        },
      };
    },
  };
}
