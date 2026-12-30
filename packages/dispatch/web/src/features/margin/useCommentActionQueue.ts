import { useMemo, useRef, useState } from "react";

import {
  api,
  apiErrorCodeIn,
  apiErrorMessage,
  type WriteBounds,
  type WriteMethod,
} from "../../api/client";
import type { ReadHold } from "../../api/query-client";
import { useSubmitGuard } from "../../hooks/useSubmitGuard";
import { stoppedNote, useKeyedWrite } from "../writes/useKeyedWrite";

export type CommentAction = "accept" | "reject" | "resolve" | "reopen";

export interface CommentActionInput {
  id: string;
  kind: CommentAction;
}

export interface CommentActionFailure {
  id: string;
  message: string;
  retryable: boolean;
}

const permanentRefusals = new Set([
  "CAP_EXCEEDED",
  "INVALID_ASK_BLOCK",
  "INVALID_MARKDOWN",
  "INVALID_OP",
]);

function actionFailure(
  id: string,
  action: { readonly error: Error; readonly method: WriteMethod | undefined }
): CommentActionFailure {
  return {
    id,
    message:
      stoppedNote(action, "this action", "saved") ??
      apiErrorMessage(action.error, "Could not save this action."),
    retryable: !apiErrorCodeIn(action.error, permanentRefusals),
  };
}

interface CommentActionQueueOptions<TContext> {
  issue?: string;
  holds?(input: CommentActionInput): ReadHold;
  onError?(error: Error, input: CommentActionInput, context: TContext | undefined): void;
  onMutate?(input: CommentActionInput): TContext | Promise<TContext>;
  onSuccess?(input: CommentActionInput): void | Promise<void>;
}

export const LOST_ACCEPT_WORDS =
  "Accepted, but another edit removed the new text from the document.";

function lostAccept(answer: unknown): boolean {
  return typeof answer === "object" && answer !== null && "lost" in answer && answer.lost === true;
}

const ACTION_LABELS: Record<CommentAction, string> = {
  accept: "Suggestion accepted",
  reject: "Suggestion rejected",
  reopen: "Comment reopened",
  resolve: "Comment resolved",
};

function submitCommentAction({ id, kind }: CommentActionInput, bounds: WriteBounds) {
  if (kind === "accept") return api.acceptComment(id, bounds);
  if (kind === "reject") return api.rejectComment(id, bounds);
  if (kind === "reopen") return api.reopenComment(id, bounds);
  return api.resolveComment(id, bounds);
}

export function useCommentActionQueue<TContext = undefined>({
  holds,
  issue,
  onError,
  onMutate,
  onSuccess,
}: CommentActionQueueOptions<TContext>) {
  const actionGuard = useSubmitGuard();
  const inFlight = useRef<CommentActionInput | undefined>(undefined);
  const queued = useRef(new Map<string, CommentAction>());
  const [queuedIds, setQueuedIds] = useState<ReadonlySet<string>>(() => new Set());
  const [lostId, setLostId] = useState<string | undefined>(undefined);
  const syncQueuedIds = () => setQueuedIds(new Set(queued.current.keys()));
  const action = useKeyedWrite<unknown, CommentActionInput, TContext>({
    inline: true,
    issue,
    label: ({ kind }) => ACTION_LABELS[kind],
    holds,
    method: "POST",
    write: submitCommentAction,
    onError,
    onMutate,
    onSettled: async (answer, error, input) => {
      if (error === null && input.kind === "accept" && lostAccept(answer)) setLostId(input.id);
      if (error !== null) {
        actionGuard.release();
        inFlight.current = undefined;
        queued.current.clear();
        syncQueuedIds();
        return;
      }
      const reading = onSuccess?.(input);
      if (reading !== undefined) await reading;
      actionGuard.release();
      inFlight.current = undefined;
      const next = queued.current.entries().next();
      if (next.done) return;
      const [id, kind] = next.value;
      queued.current.delete(id);
      syncQueuedIds();
      start({ id, kind });
    },
  });
  function start(input: CommentActionInput, press = () => action.mutate(input)): boolean {
    return actionGuard.guard(() => {
      inFlight.current = input;
      press();
    });
  }

  const activeId = action.isPending ? action.variables?.id : undefined;
  const pendingActionIds =
    activeId === undefined ? queuedIds : new Set<string>([activeId, ...queuedIds]);
  const failedId = action.isError ? action.variables?.id : undefined;
  const { error, method } = action;
  const failure = useMemo(
    () =>
      failedId === undefined || error === null
        ? lostId === undefined
          ? undefined
          : { id: lostId, message: LOST_ACCEPT_WORDS, retryable: false }
        : actionFailure(failedId, { error, method }),
    [error, failedId, lostId, method]
  );

  return {
    actionFailure: failure,
    mutateItem: (input: CommentActionInput) => {
      if (lostId !== undefined) setLostId(undefined);
      if (start(input)) return;
      const current = inFlight.current;
      if (current !== undefined && current.id === input.id && current.kind === input.kind) return;
      queued.current.set(input.id, input.kind);
      syncQueuedIds();
    },
    pendingActionIds,
    retryItem: () => {
      if (lostId !== undefined) setLostId(undefined);
      if (action.variables !== undefined) start(action.variables, action.retry);
    },
  };
}
