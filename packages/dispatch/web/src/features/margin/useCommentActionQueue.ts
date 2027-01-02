import type { Comment } from "@legion/contracts";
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
import { writeFailure } from "../writes/keyed-write";
import { useKeyedWrite, useRefusalOfSubject } from "../writes/useKeyedWrite";

export type CommentAction = "accept" | "reject" | "resolve" | "reopen";

export const ACTING_WORDS: Readonly<Record<CommentAction, string>> = {
  accept: "Accepting…",
  reject: "Rejecting…",
  reopen: "Reopening…",
  resolve: "Resolving…",
};

export interface CommentActionInput {
  id: string;
  kind: CommentAction;
}

export interface CommentActionFailure {
  id: string;
  kind: CommentAction;
  message: string;
  retryable: boolean;
  decided?: true;
}

const decidedRefusals = new Set(["ALREADY_ACTIONED"]);

export function alreadyDecided(error: Error | null): boolean {
  return apiErrorCodeIn(error, decidedRefusals);
}

function actionFailure(
  { id, kind }: CommentActionInput,
  action: { readonly error: Error; readonly method: WriteMethod | undefined }
): CommentActionFailure {
  const fail = (reason: string, final?: string) =>
    writeFailure(action, "this action", "saved", reason, final);
  if (alreadyDecided(action.error)) {
    const words = "This suggestion was already decided.";
    return { decided: true, id, kind, ...fail(words, words) };
  }
  return { id, kind, ...fail(apiErrorMessage(action.error, "Could not save this action.")) };
}

interface QueuedAction {
  readonly kind: CommentAction;
  readonly releasePress: () => void;
}

function releasePresses(queued: ReadonlyMap<string, QueuedAction>): void {
  for (const { releasePress } of queued.values()) releasePress();
}

const NO_ACTIONS: readonly CommentAction[] = [];

export function offeredActions(
  { anchor, resolved, suggestion }: Pick<Comment, "anchor" | "resolved" | "suggestion">,
  failure: CommentActionFailure | undefined
): readonly CommentAction[] {
  if (suggestion?.accepted === null) {
    if (failure?.decided === true) return NO_ACTIONS;
    if (!resolved && anchor?.orphaned !== true) {
      return anchor === null ? ["reject"] : ["accept", "reject"];
    }
  }
  if (!resolved) return ["resolve"];
  return typeof suggestion?.accepted === "boolean" ? NO_ACTIONS : ["reopen"];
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
  const queued = useRef(new Map<string, QueuedAction>());
  const [waiting, setWaiting] = useState<ReadonlyMap<string, CommentAction>>(() => new Map());
  const [lostIds, setLostIds] = useState<ReadonlySet<string>>(() => new Set());
  const syncWaiting = () =>
    setWaiting(new Map([...queued.current].map(([id, { kind }]) => [id, kind])));
  useEffect(() => {
    const presses = queued.current;
    return () => releasePresses(presses);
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
        syncWaiting();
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
      syncWaiting();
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

  const active = action.isPending ? action.variables : undefined;
  const pendingActions: ReadonlyMap<string, CommentAction> =
    active === undefined
      ? waiting
      : new Map([[active.id, active.kind], ...[...waiting].filter(([id]) => id !== active.id)]);
  const stands = useRefusalOfSubject(action, ({ id, kind }) => {
    if (alreadyDecided(action.error)) return true;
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
      const replaced = queued.current.get(input.id);
      queued.current.set(input.id, {
        kind: input.kind,
        releasePress: pressWriteOut(pressOfWrite()),
      });
      replaced?.releasePress();
      syncWaiting();
    },
    pendingActions,
    retryItem: () => {
      clearLost();
      if (action.variables !== undefined) start(action.variables, action.retry);
    },
  };
}
