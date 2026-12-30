import { useEffect, useMemo, useRef, useState } from "react";

import {
  api,
  apiErrorCodeIn,
  apiErrorMessage,
  type WriteBounds,
  type WriteMethod,
} from "../../api/client";
import type { ReadHold } from "../../api/query-client";
import { pressOfWrite, pressWriteOut } from "../../components/focus-place";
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

interface QueuedAction {
  readonly kind: CommentAction;
  readonly releasePress: () => void;
}

function releasePresses(queued: ReadonlyMap<string, QueuedAction>): void {
  for (const { releasePress } of queued.values()) releasePress();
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
  const queued = useRef(new Map<string, QueuedAction>());
  const [queuedIds, setQueuedIds] = useState<ReadonlySet<string>>(() => new Set());
  const [lostIds, setLostIds] = useState<ReadonlySet<string>>(() => new Set());
  const syncQueuedIds = () => setQueuedIds(new Set(queued.current.keys()));
  useEffect(() => {
    const waiting = queued.current;
    return () => releasePresses(waiting);
  }, []);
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
      if (error === null && input.kind === "accept" && lostAccept(answer))
        setLostIds((ids) => new Set(ids).add(input.id));
      if (error !== null) {
        actionGuard.release();
        inFlight.current = undefined;
        releasePresses(queued.current);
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
      const [id, { kind, releasePress }] = next.value;
      queued.current.delete(id);
      syncQueuedIds();
      start({ id, kind });
      releasePress();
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
  const actionFailures = useMemo(() => {
    const failures = new Map<string, CommentActionFailure>();
    for (const id of lostIds)
      failures.set(id, { id, message: LOST_ACCEPT_WORDS, retryable: false });
    if (failedId !== undefined && error !== null)
      failures.set(failedId, actionFailure(failedId, { error, method }));
    return failures;
  }, [error, failedId, lostIds, method]);
  const clearLost = () => {
    if (lostIds.size > 0) setLostIds(new Set());
  };

  return {
    actionFailures,
    mutateItem: (input: CommentActionInput) => {
      clearLost();
      if (start(input)) return;
      const current = inFlight.current;
      if (current !== undefined && current.id === input.id && current.kind === input.kind) return;
      const replaced = queued.current.get(input.id);
      queued.current.set(input.id, {
        kind: input.kind,
        releasePress: pressWriteOut(pressOfWrite()),
      });
      replaced?.releasePress();
      syncQueuedIds();
    },
    pendingActionIds,
    retryItem: () => {
      clearLost();
      if (action.variables !== undefined) start(action.variables, action.retry);
    },
  };
}
