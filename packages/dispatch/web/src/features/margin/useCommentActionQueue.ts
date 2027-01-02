import type { Comment } from "@legion/contracts";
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
import { stoppedNote, writeFailure } from "../writes/keyed-write";
import { useKeyedWrite, useRefusalOfSubject } from "../writes/useKeyedWrite";
import { type MarkedSentence, mayAccept, useOpenSentence } from "./open-sentences";

export type CommentAction = "accept" | "reject" | "resolve" | "reopen";

export interface CommentActionInput {
  id: string;
  kind: CommentAction;
}

export interface CommentActionFailure {
  id: string;
  kind: CommentAction;
  message: string;
  messageWithoutRetry?: string | undefined;
  retryable: boolean;
  decided?: true;
}

export interface PendingAction {
  readonly kind: CommentAction;
  readonly sent: boolean;
}

const decidedRefusals = new Set(["ALREADY_ACTIONED"]);

function actionFailure(
  { id, kind }: CommentActionInput,
  action: { readonly error: Error; readonly method: WriteMethod | undefined }
): CommentActionFailure {
  const fail = (reason: string, final?: string) =>
    writeFailure(action, "this action", "saved", reason, final);
  if (apiErrorCodeIn(action.error, decidedRefusals)) {
    const words = "This suggestion was already decided.";
    return { decided: true, id, kind, ...fail(words, words) };
  }
  const reason = apiErrorMessage(action.error, "Could not save this action.");
  const unretried = { error: action.error, method: undefined };
  return {
    id,
    kind,
    ...fail(reason),
    messageWithoutRetry:
      kind === "accept" ? (stoppedNote(unretried, "this action", "saved") ?? reason) : undefined,
  };
}

const NO_ACTIONS: readonly CommentAction[] = [];

export function offeredActions(
  { anchor, resolved, suggestion }: Pick<Comment, "anchor" | "resolved" | "suggestion">,
  failure: CommentActionFailure | undefined,
  acceptable: boolean,
  pending?: PendingAction
): readonly CommentAction[] {
  if (suggestion?.accepted === null) {
    if (failure?.decided === true) return NO_ACTIONS;
    if (!resolved && anchor?.orphaned !== true) {
      return acceptable || pending?.kind === "accept" ? ["accept", "reject"] : ["reject"];
    }
  }
  if (!resolved) return ["resolve"];
  return typeof suggestion?.accepted === "boolean" ? NO_ACTIONS : ["reopen"];
}

export interface OfferedActions {
  readonly actions: readonly CommentAction[];
  readonly failure: CommentActionFailure | undefined;
  readonly sentence: MarkedSentence | undefined;
  readonly acceptInDocument: boolean;
}

export function useOfferedActions(
  comment: Pick<Comment, "anchor" | "resolved" | "suggestion">,
  failure: CommentActionFailure | undefined,
  pending: PendingAction | undefined,
  actable: boolean
): OfferedActions {
  const now = useOpenSentence(comment.anchor?.mark_id);
  const [atPress, setAtPress] = useState(now);
  const sent = pending?.sent === true;
  if (!sent && atPress !== now) setAtPress(now);
  const sentence = sent ? atPress : now;
  const actions = actable
    ? offeredActions(comment, failure, mayAccept(comment, sentence), pending)
    : NO_ACTIONS;
  return {
    actions,
    failure:
      failure?.kind === "accept" && failure.retryable && !actions.includes("accept")
        ? {
            ...failure,
            message: failure.messageWithoutRetry ?? failure.message,
            retryable: false,
          }
        : failure,
    sentence: actions.includes("reject") ? sentence : undefined,
    acceptInDocument: actions.includes("reject") && !actions.includes("accept"),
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
  const [queuedActions, setQueuedActions] = useState<ReadonlyMap<string, CommentAction>>(
    () => new Map()
  );
  const [lostIds, setLostIds] = useState<ReadonlySet<string>>(() => new Set());
  const syncQueued = () => setQueuedActions(new Map(queued.current));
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
        queued.current.clear();
        syncQueued();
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
      syncQueued();
      start({ id, kind });
    },
  });
  function start(input: CommentActionInput, press = () => action.mutate(input)): boolean {
    return actionGuard.guard(() => {
      inFlight.current = input;
      press();
    });
  }

  const active = action.isPending ? action.variables : undefined;
  const pendingActions = useMemo<ReadonlyMap<string, PendingAction>>(() => {
    const pending = new Map<string, PendingAction>();
    if (active !== undefined) pending.set(active.id, { kind: active.kind, sent: true });
    for (const [id, kind] of queuedActions) {
      if (id !== active?.id) pending.set(id, { kind, sent: false });
    }
    return pending;
  }, [active, queuedActions]);
  const stands = useRefusalOfSubject(action, ({ id, kind }) => {
    if (apiErrorCodeIn(action.error, decidedRefusals)) return true;
    const comment = comments?.find((one) => one.id === id);
    return comment === undefined || !SETTLED[kind](comment);
  });
  const failedInput = stands ? action.variables : undefined;
  const { error, method } = action;
  const actionFailures = useMemo(() => {
    const failures = new Map<string, CommentActionFailure>();
    for (const id of lostIds)
      failures.set(id, { id, kind: "accept", message: LOST_ACCEPT_WORDS, retryable: false });
    if (failedInput !== undefined && error !== null)
      failures.set(failedInput.id, actionFailure(failedInput, { error, method }));
    return failures;
  }, [error, failedInput, lostIds, method]);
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
      queued.current.set(input.id, input.kind);
      syncQueued();
    },
    pendingActions,
    retryItem: () => {
      clearLost();
      if (action.variables !== undefined) start(action.variables, action.retry);
    },
  };
}
