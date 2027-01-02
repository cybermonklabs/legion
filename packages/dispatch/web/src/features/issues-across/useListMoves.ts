import type { UpdateIssueInput } from "@legion/contracts";
import { useQueryClient } from "@tanstack/react-query";
import { useCallback, useRef, useState } from "react";
import { ApiError, issuePatchRequest } from "../../api/client";
import { doubtedNote } from "../writes/keyed-write";
import { useKeyedWrite } from "../writes/useKeyedWrite";
import {
  type IssuesAcrossData,
  listedIssues,
  planListMove,
  withListOrder,
} from "./issues-across-model";

interface ListMoveVariables {
  readonly key: string;
  readonly input: UpdateIssueInput;
}

function moveFailure(cause: unknown, key: string): string {
  const doubted = doubtedNote(
    cause,
    `the move of ${key}`,
    "made",
    "The list is read again from Dispatch, and moving the issue again sends a new move."
  );
  if (doubted !== undefined) return doubted;
  if (cause instanceof ApiError) {
    return cause.code === "RANK_INPUT"
      ? "The list changed while you were moving this issue. It is read again; try again."
      : cause.message;
  }
  return "Could not move the issue.";
}

export function useListMoves(listKey: readonly unknown[]): {
  error: string | undefined;
  pending: boolean;
  move: (key: string, to: number) => void;
} {
  const client = useQueryClient();
  const [error, setError] = useState<string>();
  const [pending, setPending] = useState(0);
  const inFlight = useRef(0);
  const write = useKeyedWrite({
    inline: true,
    label: ({ key }: ListMoveVariables) => `${key} moved in the Issues list`,
    target: ({ key }: ListMoveVariables) => `issue:${key}`,
    request: ({ input, key }: ListMoveVariables) => issuePatchRequest(key, input),
    scope: { id: "issues-across-moves" },
  });
  const { mutateAsync } = write;
  const move = useCallback(
    (key: string, to: number) => {
      const data = client.getQueryData<IssuesAcrossData>(listKey);
      if (data === undefined) return;
      const planned = planListMove(listedIssues(data.pages), key, to);
      if (planned === undefined) return;
      void client.cancelQueries({ exact: true, queryKey: listKey });
      client.setQueryData<IssuesAcrossData>(listKey, withListOrder(data, planned.rows));
      setError(undefined);
      inFlight.current += 1;
      setPending(inFlight.current);
      mutateAsync({ input: planned.input, key })
        .then(
          () => undefined,
          (cause: unknown) => setError(moveFailure(cause, key))
        )
        .finally(() => {
          inFlight.current -= 1;
          setPending(inFlight.current);
          if (inFlight.current === 0) {
            void client.invalidateQueries({ exact: true, queryKey: listKey });
          }
        });
    },
    [client, listKey, mutateAsync]
  );
  return { error, pending: pending > 0, move };
}
