import { useMutation } from "@tanstack/react-query";
import { useCallback, useState } from "react";

import { ApiError, issuePatchRequest } from "../../api/client";
import { boardMoveMutationKey } from "../../api/queries";
import type { Issue, UpdateIssueInput } from "../../api/types";
import { SendStoppedError, stoppedWriteNote } from "../writes/keyed-write";
import { useKeyedWrite } from "../writes/useKeyedWrite";

export const staleBoardMessage =
  "The board changed while you were moving this card - refreshed, try again.";

/** What one move sends: the issue (`key`) and its change (`input`). The board can also change
 *  status and priority; a list move sends only rank. */
export interface BoardMoveVariables {
  readonly input: UpdateIssueInput;
  readonly key: string;
}

/** The cache a move changes. Rows can be one list or a snapshot of several pages: the adapter
 *  owns their query keys and restores that same snapshot on rollback. `cancel` takes effect
 *  synchronously, before `write`; `refetch` reads the affected rows after the answer. */
export interface RankMoveAdapter<Rows> {
  read(): Rows | undefined;
  write(rows: Rows): void;
  cancel(): void;
  refetch(landed: boolean): Promise<void>;
}

/** Places an issue in the rows as they stand now, or does nothing when it cannot move. */
export type RankMovePlan<Rows> = (
  rows: Rows
) => { rows: Rows; input: UpdateIssueInput } | undefined;

type RankMoveWrite = (variables: BoardMoveVariables) => Promise<Issue | null>;

/** How a move ended: whether its PATCH landed, and the refusal that rolled it back. */
export interface MoveResult {
  readonly landed: boolean;
  readonly refusal?: unknown;
}

interface RankMoveOptions {
  /** One scope for every move of a listing, even where its rows belong to several projects.
   *  The board's default is shared with its parent-status turns. */
  readonly scope?: string;
  readonly label?: (variables: BoardMoveVariables) => string;
  /** A refusal the caller handles by asking its own question instead of showing an error. */
  readonly asks?: (cause: unknown) => boolean;
}

/** A stopped send may have been made: rollback shows the last read until the new read answers. */
function moveFailure(cause: unknown, key: string): string {
  if (cause instanceof SendStoppedError) {
    return stoppedWriteNote(`the move of ${key}`, "made", {
      anew: "The board is read again from Dispatch, and moving the card again sends a new move.",
    });
  }
  if (cause instanceof ApiError) {
    return cause.code === "RANK_INPUT" ? staleBoardMessage : cause.message;
  }
  return "Could not move the card.";
}

const boardMoveLabel = ({ key }: BoardMoveVariables) => `${key} moved on the board`;

/** The placement, keyed PATCH, scope and rollback shared by the board and the Issues list.
 *  `project` is the moved issue's project, not a neighbour's: that project's board reads wait
 *  on the one `boardMoveMutationKey`. A listing across projects gives all its row hooks the
 *  same `scope`. Placements are synchronous, so a second press plans from the first placement;
 *  their PATCHes run in scope order. `move` also reads again after the answer. The board uses
 *  `place` and the two sends separately around its parent-status question, whose turn already
 *  holds the scope (`inScope`), and schedules its reads without awaiting that held turn. */
export function useRankMove<Rows>(
  project: string,
  adapter: RankMoveAdapter<Rows>,
  { scope = `board:${project}`, label = boardMoveLabel, asks }: RankMoveOptions = {}
) {
  const [error, setError] = useState<string>();
  const write = {
    inline: true,
    label,
    target: ({ key }: BoardMoveVariables) => `issue:${key}`,
    request: ({ input, key }: BoardMoveVariables) => issuePatchRequest(key, input),
    mutationKey: boardMoveMutationKey(project),
  };
  const { mutateAsync: patchMove } = useKeyedWrite({ ...write, scope: { id: scope } });
  // Inside a question's turn the scope is already held: a second scoped write would deadlock.
  const { mutateAsync: placedMove } = useKeyedWrite(write);
  const { mutateAsync: inScope } = useMutation({
    mutationKey: boardMoveMutationKey(project),
    mutationFn: (turn: () => Promise<void>) => turn(),
    networkMode: "always",
    scope: { id: scope },
  });
  const refuse = useCallback(
    (cause: unknown, key: string) => setError(moveFailure(cause, key)),
    []
  );
  const place = useCallback(
    async (
      key: string,
      plan: RankMovePlan<Rows>,
      send: RankMoveWrite,
      onPlaced?: () => void
    ): Promise<MoveResult> => {
      const previous = adapter.read();
      const moved = previous === undefined ? undefined : plan(previous);
      if (previous === undefined || moved === undefined) return { landed: false };
      // Cancel is deliberately not awaited: no older read may overwrite this tick's placement.
      adapter.cancel();
      adapter.write(moved.rows);
      onPlaced?.();
      try {
        await send({ input: moved.input, key });
        setError(undefined);
        return { landed: true };
      } catch (cause) {
        adapter.write(previous);
        if (!asks?.(cause)) refuse(cause, key);
        return { landed: false, refusal: cause };
      }
    },
    [adapter, asks, refuse]
  );
  const move = useCallback(
    async (key: string, plan: RankMovePlan<Rows>, onPlaced?: () => void): Promise<MoveResult> => {
      const result = await place(key, plan, patchMove, onPlaced);
      await adapter.refetch(result.landed);
      return result;
    },
    [adapter, patchMove, place]
  );
  return { error, inScope, move, patchMove, place, placedMove, refuse };
}
