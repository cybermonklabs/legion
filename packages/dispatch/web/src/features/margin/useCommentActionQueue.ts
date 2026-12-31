import { useMemo, useRef, useState } from "react";

import {
  api,
  apiErrorCodeIn,
  apiErrorMessage,
  commentStateRequest,
  isCapExceeded,
  type SentRequest,
  type WriteBounds,
} from "../../api/client";
import type { ReadHold } from "../../api/query-client";
import type { Comment } from "../../api/types";
import { useSubmitGuard } from "../../hooks/useSubmitGuard";
import { stoppedNote, useKeyedWrite, useRefusalOfSubject } from "../writes/useKeyedWrite";
import { commentActionWrite, decidedRefusals } from "./comment-action-write";

export type CommentAction = "accept" | "reject" | "resolve" | "reopen";

export interface CommentActionInput {
  id: string;
  kind: CommentAction;
}

export interface CommentActionFailure {
  id: string;
  message: string;
  retryable: boolean;
  decided?: true;
}

const permanentRefusals = new Set(["INVALID_ASK_BLOCK", "INVALID_MARKDOWN", "INVALID_OP"]);

function actionFailure(
  { id }: CommentActionInput,
  action: Pick<SentRequest, "underKey"> & {
    readonly error: Error;
    readonly method: SentRequest["method"] | undefined;
  }
): CommentActionFailure {
  return {
    id,
    message:
      stoppedNote(action, "this action", "saved") ??
      apiErrorMessage(action.error, "Could not save this action."),
    retryable: !isCapExceeded(action.error) && !apiErrorCodeIn(action.error, permanentRefusals),
  };
}

type ActedComment = Pick<Comment, "id" | "resolved" | "suggestion">;

const decided = ({ suggestion }: ActedComment) => typeof suggestion?.accepted === "boolean";

const SETTLED: Record<CommentAction, (comment: ActedComment) => boolean> = {
  accept: decided,
  reject: decided,
  reopen: ({ resolved }) => !resolved,
  resolve: ({ resolved }) => resolved,
};

interface CommentActionQueueOptions<TContext> {
  comments: readonly ActedComment[] | undefined;
  issue?: string;
  holds?(input: CommentActionInput): ReadHold;
  onError?(
    error: Error,
    input: CommentActionInput,
    context: TContext | undefined
  ): void | Promise<void>;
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

const REQUESTED_STATES = {
  accept: "accepted",
  reject: "rejected",
  reopen: "open",
  resolve: "resolved",
} as const;

function submitCommentAction({ id, kind }: CommentActionInput, bounds: WriteBounds) {
  if (kind === "accept") return api.acceptComment(id, bounds);
  if (kind === "reject") return api.rejectComment(id, bounds);
  if (kind === "reopen") return api.reopenComment(id, bounds);
  return api.resolveComment(id, bounds);
}

export function useCommentActionQueue<TContext = undefined>({
  comments,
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
  const [notices, setNotices] = useState<ReadonlyMap<string, CommentActionFailure>>(
    () => new Map()
  );
  const addNotice = (notice: CommentActionFailure) =>
    setNotices((shown) => new Map(shown).set(notice.id, notice));
  const syncQueuedIds = () => setQueuedIds(new Set(queued.current.keys()));
  const action = useKeyedWrite<unknown, CommentActionInput, TContext, CommentAction>({
    ...commentActionWrite,
    inline: true,
    issue,
    label: ({ kind }) => ACTION_LABELS[kind],
    holds,
    request: ({ id, kind }) => commentStateRequest(id, REQUESTED_STATES[kind]),
    target: () => undefined,
    write: submitCommentAction,
    onError: (error, input, context) => {
      const reading = onError?.(error, input, context);
      return input.kind === "resolve" && apiErrorCodeIn(error, decidedRefusals)
        ? reading
        : undefined;
    },
    onMutate,
    onSettled: async (answer, error, input) => {
      if (error !== null && !apiErrorCodeIn(error, decidedRefusals)) {
        actionGuard.release();
        inFlight.current = undefined;
        queued.current.clear();
        syncQueuedIds();
        return;
      }
      if (error === null) {
        if (input.kind === "accept" && lostAccept(answer))
          addNotice({ id: input.id, message: LOST_ACCEPT_WORDS, retryable: false });
        const reading = onSuccess?.(input);
        if (reading !== undefined) await reading;
      } else if (input.kind !== "resolve") {
        addNotice({
          decided: true,
          id: input.id,
          message: "This suggestion was already decided.",
          retryable: false,
        });
      }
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
  const stands = useRefusalOfSubject(action, ({ id, kind }) => {
    if (apiErrorCodeIn(action.error, decidedRefusals)) return false;
    const comment = comments?.find((one) => one.id === id);
    return comment === undefined || !SETTLED[kind](comment);
  });
  const failedInput = stands ? action.variables : undefined;
  const { error, method, underKey } = action;
  const actionFailures = useMemo(() => {
    const failures = new Map(notices);
    if (failedInput !== undefined && error !== null)
      failures.set(failedInput.id, actionFailure(failedInput, { error, method, underKey }));
    return failures;
  }, [error, failedInput, method, notices, underKey]);
  const clearNotices = () => {
    if (notices.size > 0) setNotices(new Map());
  };

  return {
    actionFailures,
    mutateItem: (input: CommentActionInput) => {
      clearNotices();
      if (start(input)) return;
      const current = inFlight.current;
      if (current !== undefined && current.id === input.id && current.kind === input.kind) return;
      queued.current.set(input.id, input.kind);
      syncQueuedIds();
    },
    pendingActionIds,
    retryItem: () => {
      clearNotices();
      if (action.variables !== undefined) start(action.variables, action.retry);
    },
  };
}
