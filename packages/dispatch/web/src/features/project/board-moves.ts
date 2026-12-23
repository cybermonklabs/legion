import { useMutation, useQueryClient } from "@tanstack/react-query";
import { useCallback, useState } from "react";

import { ApiError, issuePatchRequest } from "../../api/client";
import { boardMoveMutationKey, projectIssuesQueryKey } from "../../api/queries";
import type { Issue, IssueSummary, StatusChangeAnswer, UpdateIssueInput } from "../../api/types";
import {
  cardClosesOverOpenChild,
  isParentStatusConflict,
  type ParentStatusQuestion,
  useParentStatusMove,
} from "../issue/parent-status/useParentStatusMove";
import { SendStoppedError, stoppedWriteNote } from "../writes/keyed-write";
import { useKeyedWrite } from "../writes/useKeyedWrite";
import { type IssueStatus, moveIssue, moveIssueToLane, type PriorityLane } from "./board-model";

export const staleBoardMessage =
  "The board changed while you were moving this card - refreshed, try again.";

const everyIssue = () => true;

export interface BoardMoveVariables {
  readonly input: UpdateIssueInput;
  readonly key: string;
}

type MovePlan = (
  issues: readonly IssueSummary[]
) => { issues: IssueSummary[]; input: UpdateIssueInput } | undefined;

type MoveWrite = (variables: BoardMoveVariables) => Promise<Issue | null>;

/** What a move tells its caller as it goes, so focus can follow a keyboard move or a drag. */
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
  labels: readonly string[] = [],
  isVisible: (issue: IssueSummary) => boolean = everyIssue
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
  const queryClient = useQueryClient();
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
  const check = useMutation({
    mutationKey: boardMoveMutationKey(project),
    mutationFn: (turn: () => Promise<void>) => turn(),
    networkMode: "always",
    scope: { id: `board:${project}` },
  });
  const { mutateAsync: patchMove } = patch;
  const { mutateAsync: placedMove } = placed;
  const { mutateAsync: inScope } = check;
  const queryKey = projectIssuesQueryKey(project, labels);
  const refetch = useCallback(
    async (landed: boolean) => {
      if (landed && labels.length > 0) {
        await queryClient.invalidateQueries({ queryKey: projectIssuesQueryKey(project, []) });
      }
      await queryClient.invalidateQueries({ queryKey });
    },
    [labels, project, queryClient, queryKey]
  );
  const place = useCallback(
    async (
      key: string,
      plan: MovePlan,
      send: MoveWrite,
      listener?: MoveListener
    ): Promise<{ landed: boolean; refusal?: unknown }> => {
      const previous = queryClient.getQueryData<IssueSummary[]>(queryKey);
      const moved = previous === undefined ? undefined : plan(previous);
      if (previous === undefined || moved === undefined) {
        return { landed: false };
      }
      void queryClient.cancelQueries({ queryKey, exact: true });
      queryClient.setQueryData(queryKey, moved.issues);
      listener?.placed();
      try {
        await send({ input: moved.input, key });
        setError(undefined);
        return { landed: true };
      } catch (cause) {
        listener?.restored();
        queryClient.setQueryData(queryKey, previous);
        if (!isParentStatusConflict(cause)) setError(moveFailure(cause, key));
        return { landed: false, refusal: cause };
      }
    },
    [queryClient, queryKey]
  );
  const placeAfterChange = useCallback(
    async (
      key: string,
      plan: MovePlan,
      answer: StatusChangeAnswer | null,
      listener?: MoveListener
    ) => {
      const { landed } = await place(
        key,
        (issues) => {
          const moved = plan(withStatusChange(issues, key, answer));
          if (moved === undefined) return undefined;
          const { status: _status, ...input } = moved.input;
          return { ...moved, input };
        },
        placedMove,
        listener
      );
      void refetch(landed);
    },
    [place, placedMove, refetch]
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
          const { landed, refusal } = await place(key, plan, placedMove, listener);
          void refetch(landed);
          if (isParentStatusConflict(refusal)) await asked(key, status, plan, refusal, listener);
        },
        refusable: true,
        status,
      });
      if (end.kind === "refused") setError(moveFailure(end.refusal, key));
      if (end.kind === "changed") await placeAfterChange(key, plan, end.answer, listener);
    },
    [asked, move, place, placeAfterChange, placedMove, refetch]
  );
  const commit = useCallback(
    async (key: string, plan: MovePlan, listener?: MoveListener) => {
      const previous = queryClient.getQueryData<IssueSummary[]>(queryKey);
      const moved = previous === undefined ? undefined : plan(previous);
      if (moved === undefined) {
        listener?.placed();
        return;
      }
      const status = moved.input.status ?? undefined;
      const card = previous?.find((issue) => issue.key === key);
      if (status !== undefined && card !== undefined && cardClosesOverOpenChild(card, status)) {
        await inScope(() => checked(key, status, plan, listener));
        return;
      }
      const { landed, refusal } = await place(key, () => moved, patchMove, listener);
      await refetch(landed);
      if (status !== undefined && isParentStatusConflict(refusal)) {
        await inScope(() => asked(key, status, plan, refusal, listener));
      }
    },
    [asked, checked, inScope, patchMove, place, queryClient, queryKey, refetch]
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
