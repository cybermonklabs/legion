import { useRef, useState } from "react";

import {
  api,
  apiErrorCodeIn,
  apiErrorMessage,
  type WriteBounds,
  type WriteMethod,
} from "../../api/client";
import type { ReadHold } from "../../api/query-client";
import type { EditPrecondition } from "../../api/types";
import { useSubmitGuard } from "../../hooks/useSubmitGuard";
import { stoppedNote, useKeyedWrite } from "../writes/useKeyedWrite";

export type CommentAction = "accept" | "reject" | "resolve" | "reopen";

export interface CommentActionInput {
  id: string;
  kind: CommentAction;
  /** A reject's hold on the blocks its suggestion spans, at the tokens the reader's view read
   *  them at (`rejectComment`): read when the press is made, so a queued reject and a Retry send
   *  what the reader saw then. Absent for every other action. */
  precondition?: EditPrecondition;
}

/** The comment action that last failed, as the card that offered it shows it. */
export interface CommentActionFailure {
  id: string;
  message: string;
  /** False for a refusal of what the action would write, which the same request never gets past. */
  retryable: boolean;
}

/** Refusals the same request never gets past: of the document an accept would write, where the
 *  suggestion itself has to change, and of a reject held to blocks that changed after the view
 *  read them, where a new press reads their tokens again and a Retry would send the old ones. */
const permanentRefusals = new Set([
  "CAP_EXCEEDED",
  "INVALID_ASK_BLOCK",
  "INVALID_MARKDOWN",
  "INVALID_OP",
  "PRECONDITION_FAILED",
]);

/** What the card says of `action`'s failed press, of the comment `id`. One the reader stopped may
 *  have been saved, and the card's Retry makes it again under its key (`retryItem`). */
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
  /** The issue whose comments these are, which the actions' requests do not name. */
  issue?: string;
  /** The queries `onMutate`'s optimistic value stands in, whose reads wait until Dispatch has
   *  taken the action (`KeyedWriteOptions.holds`). */
  holds?(input: CommentActionInput): ReadHold;
  onError?(error: Error, input: CommentActionInput, context: TContext | undefined): void;
  onMutate?(input: CommentActionInput): TContext | Promise<TContext>;
  /** The server took `input`; the next queued action starts after this. */
  onSuccess?(input: CommentActionInput): void;
}

/** What the card that offered `kind` calls it, for the shell's indicator. */
const ACTION_LABELS: Record<CommentAction, string> = {
  accept: "Suggestion accepted",
  reject: "Suggestion rejected",
  reopen: "Comment reopened",
  resolve: "Comment resolved",
};

function submitCommentAction({ id, kind, precondition }: CommentActionInput, bounds: WriteBounds) {
  if (kind === "accept") return api.acceptComment(id, bounds);
  if (kind === "reject") return api.rejectComment(id, bounds, precondition);
  if (kind === "reopen") return api.reopenComment(id, bounds);
  return api.resolveComment(id, bounds);
}

/**
 * Serializes comment state changes everywhere comments render. A second click on the same action
 * is ignored; a click on another thread is retained until the current request settles. A failure
 * clears that pending work so the reader can correct or retry the failed action explicitly.
 */
export function useCommentActionQueue<TContext = undefined>({
  holds,
  issue,
  onError,
  onMutate,
  onSuccess,
}: CommentActionQueueOptions<TContext>) {
  const actionGuard = useSubmitGuard();
  const inFlight = useRef<CommentActionInput | undefined>(undefined);
  const queued = useRef(new Map<string, CommentActionInput>());
  const [queuedIds, setQueuedIds] = useState<ReadonlySet<string>>(() => new Set());
  const syncQueuedIds = () => setQueuedIds(new Set(queued.current.keys()));
  const action = useKeyedWrite<unknown, CommentActionInput, TContext>({
    // The card that offered the action shows its refusal (`CommentActionFailure`).
    inline: true,
    issue,
    label: ({ kind }) => ACTION_LABELS[kind],
    holds,
    // Every action is a `POST` of its own route (`submitCommentAction`).
    method: "POST",
    write: submitCommentAction,
    onError,
    onMutate,
    onSettled: (_data, error, input) => {
      actionGuard.release();
      inFlight.current = undefined;
      if (error !== null) {
        queued.current.clear();
        syncQueuedIds();
        return;
      }
      onSuccess?.(input);
      const next = queued.current.entries().next();
      if (next.done) return;
      const [id, queuedInput] = next.value;
      queued.current.delete(id);
      syncQueuedIds();
      start(queuedInput);
    },
  });
  /** Makes `press` under the guard, with `input` the action in flight: a new press of `input`, or
   *  the card's Retry of the newest press (`retry`), which goes under that press's key where the
   *  reader stopped it. */
  function start(input: CommentActionInput, press = () => action.mutate(input)): boolean {
    return actionGuard.guard(() => {
      inFlight.current = input;
      press();
    });
  }

  const activeId = action.isPending ? action.variables?.id : undefined;
  const pendingActionIds =
    activeId === undefined ? queuedIds : new Set<string>([activeId, ...queuedIds]);

  return {
    actionFailure:
      action.isError && action.variables !== undefined
        ? actionFailure(action.variables.id, action)
        : undefined,
    mutateItem: (input: CommentActionInput) => {
      if (start(input)) return;
      const current = inFlight.current;
      if (current !== undefined && current.id === input.id && current.kind === input.kind) return;
      queued.current.set(input.id, input);
      syncQueuedIds();
    },
    pendingActionIds,
    retryItem: () => {
      if (action.variables !== undefined) start(action.variables, action.retry);
    },
  };
}
