import { useMutation } from "@tanstack/react-query";
import { useCallback, useState } from "react";

import { ApiError, issuePatchRequest } from "../../api/client";
import { boardMoveMutationKey } from "../../api/queries";
import type { Issue, IssueSummary, StatusChangeAnswer, UpdateIssueInput } from "../../api/types";
import { pressForLaterWrite, writtenByThePage } from "../../components/focus-place";
import {
  cardClosesOverOpenChild,
  isParentStatusConflict,
  type ParentStatusQuestion,
  useParentStatusMove,
} from "../issue/parent-status/useParentStatusMove";
import { SendStoppedError, stoppedWriteNote } from "../writes/keyed-write";
import { useStableMutationOptions } from "../writes/stable-mutation-options";
import { useKeyedWrite } from "../writes/useKeyedWrite";
import { type IssueStatus, moveIssue, moveIssueToLane, type PriorityLane } from "./board-model";

export const staleBoardMessage =
  "The board changed while you were moving this card - refreshed, try again.";

export interface BoardMoveView {
  readonly cards: () => readonly IssueSummary[];
  readonly place: (
    next: readonly IssueSummary[],
    previous: readonly IssueSummary[]
  ) => { restore: () => void; refresh: (landed: boolean) => Promise<unknown> };
}

export interface BoardMoveVariables {
  readonly input: UpdateIssueInput;
  readonly key: string;
}

type MovePlan = (
  issues: readonly IssueSummary[]
) => { issues: IssueSummary[]; input: UpdateIssueInput } | undefined;

type MoveWrite = (variables: BoardMoveVariables) => Promise<Issue | null>;

interface MoveListener {
  readonly placed: () => void;
  readonly restored: () => void;
}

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

function withStatusChange(
  issues: readonly IssueSummary[],
  key: string,
  answer: StatusChangeAnswer | null
): readonly IssueSummary[] {
  const moved = new Map(
    (answer?.changed ?? []).filter((entry) => entry.key !== key).map((entry) => [entry.key, entry])
  );
  if (moved.size === 0) return issues;
  return issues.map((issue) => {
    const entry = moved.get(issue.key);
    return entry === undefined ? issue : { ...issue, parent: entry.parent, status: entry.status };
  });
}

export function useBoardMoves(
  project: string,
  view: BoardMoveView,
  isVisible?: (issue: IssueSummary) => boolean
): {
  error: string | undefined;
  moveCard: (
    key: string,
    targetStatus: IssueStatus,
    insertionIndex: number,
    listener?: MoveListener
  ) => Promise<void>;
  moveCardToLane: (
    key: string,
    targetStatus: IssueStatus,
    targetLane: PriorityLane,
    insertionIndex: number,
    listener?: MoveListener
  ) => Promise<void>;
  question: ParentStatusQuestion | undefined;
} {
  const [error, setError] = useState<string>();
  const parentStatus = useParentStatusMove();
  const { ask, move } = parentStatus;
  const write = {
    inline: true,
    label: ({ key }: BoardMoveVariables) => `${key} moved on the board`,
    target: ({ key }: BoardMoveVariables) => `issue:${key}`,
    request: ({ input, key }: BoardMoveVariables) => issuePatchRequest(key, input),
    mutationKey: boardMoveMutationKey(project),
  };
  const patch = useKeyedWrite({ ...write, scope: { id: `board:${project}` } });
  const placed = useKeyedWrite(write);
  const check = useMutation(
    useStableMutationOptions({
      mutationKey: boardMoveMutationKey(project),
      mutationFn: (turn: () => Promise<void>) => turn(),
      networkMode: "always",
      scope: { id: `board:${project}` },
    })
  );
  const { mutateAsync: patchMove } = patch;
  const { mutateAsync: placedMove } = placed;
  const { mutateAsync: inScope } = check;
  const place = useCallback(
    async (
      key: string,
      plan: MovePlan,
      send: MoveWrite,
      listener?: MoveListener
    ): Promise<{ refusal?: unknown; refresh?: Promise<unknown> }> => {
      const previous = view.cards();
      const moved = plan(previous);
      if (moved === undefined) return {};
      const placement = view.place(moved.issues, previous);
      listener?.placed();
      try {
        await send({ input: moved.input, key });
        setError(undefined);
        return { refresh: placement.refresh(true) };
      } catch (cause) {
        listener?.restored();
        placement.restore();
        if (!isParentStatusConflict(cause)) setError(moveFailure(cause, key));
        return { refusal: cause, refresh: placement.refresh(false) };
      }
    },
    [view]
  );
  const placeAfterChange = useCallback(
    async (
      key: string,
      plan: MovePlan,
      answer: StatusChangeAnswer | null,
      listener?: MoveListener
    ) => {
      await writtenByThePage(() =>
        place(
          key,
          (issues) => {
            const moved = plan(withStatusChange(issues, key, answer));
            if (moved === undefined) return undefined;
            const { status: _status, ...input } = moved.input;
            return { ...moved, input };
          },
          placedMove,
          listener
        )
      );
    },
    [place, placedMove]
  );
  const asked = useCallback(
    async (
      key: string,
      status: string,
      plan: MovePlan,
      conflict: ApiError,
      listener?: MoveListener
    ) => {
      const end = await ask({ key, status }, conflict);
      if (end.kind === "changed") await placeAfterChange(key, plan, end.answer, listener);
    },
    [ask, placeAfterChange]
  );
  const checked = useCallback(
    async (key: string, status: string, plan: MovePlan, listener?: MoveListener) => {
      const end = await move({
        key,
        patch: async () => {
          const { refusal } = await place(key, plan, placedMove, listener);
          if (isParentStatusConflict(refusal)) await asked(key, status, plan, refusal, listener);
        },
        refusable: true,
        status,
      });
      if (end.kind === "refused") setError(moveFailure(end.refusal, key));
      if (end.kind === "changed") await placeAfterChange(key, plan, end.answer, listener);
    },
    [asked, move, place, placeAfterChange, placedMove]
  );
  const commit = useCallback(
    async (key: string, plan: MovePlan, listener?: MoveListener) => {
      const previous = view.cards();
      const moved = plan(previous);
      if (moved === undefined) {
        listener?.placed();
        return;
      }
      const status = moved.input.status ?? undefined;
      const card = previous.find((issue) => issue.key === key);
      if (status !== undefined && card !== undefined && cardClosesOverOpenChild(card, status)) {
        const press = pressForLaterWrite();
        try {
          await inScope(() => {
            const done = press.write(() => checked(key, status, plan, listener));
            press.end();
            return done;
          });
        } finally {
          press.end();
        }
        return;
      }
      const { refusal, refresh } = await place(key, () => moved, patchMove, listener);
      await refresh;
      if (status !== undefined && isParentStatusConflict(refusal)) {
        await inScope(() => asked(key, status, plan, refusal, listener));
      }
    },
    [asked, checked, inScope, patchMove, place, view]
  );
  const moveCard = useCallback(
    (key: string, targetStatus: IssueStatus, insertionIndex: number, listener?: MoveListener) =>
      commit(
        key,
        (issues) => moveIssue(issues, key, targetStatus, insertionIndex, isVisible),
        listener
      ),
    [commit, isVisible]
  );
  const moveCardToLane = useCallback(
    (
      key: string,
      targetStatus: IssueStatus,
      targetLane: PriorityLane,
      insertionIndex: number,
      listener?: MoveListener
    ) =>
      commit(
        key,
        (issues) =>
          moveIssueToLane(issues, key, targetStatus, targetLane, insertionIndex, isVisible),
        listener
      ),
    [commit, isVisible]
  );
  return { error, moveCard, moveCardToLane, question: parentStatus.question };
}
