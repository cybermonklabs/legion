import { type QueryClient, useQuery, useQueryClient } from "@tanstack/react-query";
import { useMemo, useRef, useState } from "react";

import {
  api,
  apiErrorCodeIn,
  apiErrorMessage,
  type WriteBounds,
  type WriteMethod,
} from "../../api/client";
import { artifactBlocksQuery } from "../../api/queries";
import type { ReadHold } from "../../api/query-client";
import type { Anchor, Comment, EditPrecondition, WriteTokens } from "../../api/types";
import { useSubmitGuard } from "../../hooks/useSubmitGuard";
import { liveTextQueryOptions } from "../doc/live-text";
import { stoppedNote, useKeyedWrite, useRefusalOfSubject } from "../writes/useKeyedWrite";

export type CommentAction = "accept" | "reject" | "resolve" | "reopen";

export type CommentActionInput =
  | { readonly id: string; readonly kind: Exclude<CommentAction, "reject"> }
  | {
      readonly id: string;
      readonly kind: "reject";
      readonly anchor: Anchor | null | undefined;
      readonly blocks?: readonly string[];
    };

type SentCommentAction = CommentActionInput & { readonly precondition?: EditPrecondition };

export interface CommentActionFailure {
  id: string;
  kind: CommentAction;
  message: string;
  retryable: boolean;
  decided?: true;
}

const decidedRefusals = new Set(["ALREADY_ACTIONED"]);

const permanentRefusals = new Set([
  "CAP_EXCEEDED",
  "INVALID_ASK_BLOCK",
  "INVALID_MARKDOWN",
  "INVALID_OP",
  "INVALID_PRECONDITION",
  "PRECONDITION_FAILED",
]);

const heldRefusals = new Set(["INVALID_PRECONDITION", "PRECONDITION_FAILED"]);

export const DOCUMENT_STILL_READ =
  "The document is still being read, so this reject cannot be held to it yet. Try again.";

function actionFailure(
  { id, kind }: CommentActionInput,
  action: { readonly error: Error; readonly method: WriteMethod | undefined }
): CommentActionFailure {
  if (apiErrorCodeIn(action.error, decidedRefusals)) {
    return {
      decided: true,
      id,
      kind,
      message: "This suggestion was already decided.",
      retryable: false,
    };
  }
  return {
    id,
    kind,
    message:
      stoppedNote(action, "this action", "saved") ??
      apiErrorMessage(action.error, "Could not save this action."),
    retryable: !apiErrorCodeIn(action.error, permanentRefusals),
  };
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

export function useHeldDocumentRead(document: string | undefined): void {
  useQuery({ ...liveTextQueryOptions(document ?? ""), enabled: document !== undefined });
}

function heldPrecondition(
  queryClient: QueryClient,
  anchor: Anchor,
  blocks: readonly string[] | undefined
): EditPrecondition | undefined {
  const document = anchor.artifact_id;
  if (blocks !== undefined && blocks.length > 0) {
    const read = queryClient.getQueryData(artifactBlocksQuery(document).queryKey);
    const held = blocks.map((id) => ({
      id,
      token: read?.find((block) => block.id === id)?.token ?? "",
    }));
    if (held.every(({ token }) => token !== "")) return { blocks: held };
  }
  const token = queryClient.getQueryData(liveTextQueryOptions(document).queryKey)?.token;
  return token === undefined || token === "" ? undefined : { document: token };
}

function rebasedToken(
  token: string,
  change: { readonly before: string; readonly after: string } | undefined
): string {
  return change !== undefined && change.before === token ? change.after : token;
}

function blockChange(tokens: WriteTokens, id: string) {
  return tokens.blocks?.find((changed) => changed.id === id);
}

function rebased(precondition: EditPrecondition, tokens: WriteTokens): EditPrecondition {
  const { blocks, document } = precondition;
  if (document !== undefined && document !== "") {
    return { document: rebasedToken(document, tokens.document) };
  }
  return {
    blocks: (blocks ?? []).map((block) => ({
      id: block.id,
      token: rebasedToken(block.token, blockChange(tokens, block.id)),
    })),
  };
}

type CommentActionAnswer = Awaited<ReturnType<typeof submitCommentAction>>;

function writtenTokens(
  answer: CommentActionAnswer | null | undefined
): { readonly document: string; readonly tokens: WriteTokens } | undefined {
  if (typeof answer !== "object" || answer === null || !("tokens" in answer)) return undefined;
  const { anchor, tokens } = answer;
  if (anchor === null || anchor === undefined || !isWriteTokens(tokens)) return undefined;
  return { document: anchor.artifact_id, tokens };
}

function isWriteTokens(value: unknown): value is WriteTokens {
  return typeof value === "object" && value !== null && "document" in value;
}

function rebaseCachedReads(queryClient: QueryClient, document: string, tokens: WriteTokens) {
  queryClient.setQueryData(artifactBlocksQuery(document).queryKey, (read) =>
    read?.map((block) => ({
      ...block,
      token: rebasedToken(block.token, blockChange(tokens, block.id)),
    }))
  );
  queryClient.setQueryData(liveTextQueryOptions(document).queryKey, (read) =>
    read === undefined ? read : { ...read, token: rebasedToken(read.token, tokens.document) }
  );
}

function readHeldAgain(queryClient: QueryClient, input: SentCommentAction) {
  if (input.kind !== "reject" || input.precondition === undefined) return;
  const { anchor, precondition } = input;
  if (anchor === null || anchor === undefined) return;
  const document = anchor.artifact_id;
  const read =
    typeof precondition.document === "string" && precondition.document !== ""
      ? queryClient.fetchQuery({ ...liveTextQueryOptions(document), staleTime: 0 })
      : queryClient.fetchQuery({ ...artifactBlocksQuery(document), staleTime: 0 });
  void read.catch(() => undefined);
}

function submitCommentAction(input: SentCommentAction, bounds: WriteBounds) {
  const { id } = input;
  if (input.kind === "accept") return api.acceptComment(id, bounds);
  if (input.kind === "reject") {
    return input.precondition === undefined
      ? api.rejectComment(id, bounds)
      : api.rejectCommentHeld(id, input.precondition, bounds);
  }
  if (input.kind === "reopen") return api.reopenComment(id, bounds);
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
  const queryClient = useQueryClient();
  const actionGuard = useSubmitGuard();
  const inFlight = useRef<SentCommentAction | undefined>(undefined);
  const queued = useRef(new Map<string, SentCommentAction>());
  const [queuedIds, setQueuedIds] = useState<ReadonlySet<string>>(() => new Set());
  const [lostIds, setLostIds] = useState<ReadonlySet<string>>(() => new Set());
  const [unheld, setUnheld] = useState<CommentActionInput | undefined>(undefined);
  const syncQueuedIds = () => setQueuedIds(new Set(queued.current.keys()));
  const action = useKeyedWrite<CommentActionAnswer, SentCommentAction, TContext>({
    inline: true,
    issue,
    label: ({ kind }) => ACTION_LABELS[kind],
    holds,
    method: "POST",
    write: submitCommentAction,
    onError: (error, input, context) => {
      if (apiErrorCodeIn(error, heldRefusals)) readHeldAgain(queryClient, input);
      onError?.(error, input, context);
    },
    onMutate,
    onSettled: async (answer, error, input) => {
      if (error === null && input.kind === "accept" && lostAccept(answer))
        setLostIds((ids) => new Set(ids).add(input.id));
      if (error !== null) {
        actionGuard.release();
        inFlight.current = undefined;
        queued.current.clear();
        syncQueuedIds();
        return;
      }
      const reading = onSuccess?.(input);
      const written = writtenTokens(answer);
      if (written !== undefined) {
        rebaseCachedReads(queryClient, written.document, written.tokens);
        for (const [id, waiting] of queued.current) {
          if (
            waiting.kind === "reject" &&
            waiting.anchor?.artifact_id === written.document &&
            waiting.precondition !== undefined
          ) {
            queued.current.set(id, {
              ...waiting,
              precondition: rebased(waiting.precondition, written.tokens),
            });
          }
        }
      }
      if (reading !== undefined) await reading;
      actionGuard.release();
      inFlight.current = undefined;
      const next = queued.current.entries().next();
      if (next.done) return;
      const [id, queuedInput] = next.value;
      queued.current.delete(id);
      syncQueuedIds();
      start(queuedInput);
    },
  });
  function start(input: SentCommentAction, press = () => action.mutate(input)): boolean {
    return actionGuard.guard(() => {
      inFlight.current = input;
      press();
    });
  }
  function sent(input: CommentActionInput): SentCommentAction | undefined {
    if (input.kind !== "reject" || input.anchor === null) return input;
    if (input.anchor === undefined) return undefined;
    const precondition = heldPrecondition(queryClient, input.anchor, input.blocks);
    return precondition === undefined ? undefined : { ...input, precondition };
  }
  const clearLost = () => {
    if (lostIds.size > 0) setLostIds(new Set());
  };
  function press(input: CommentActionInput): void {
    clearLost();
    const held = sent(input);
    if (held === undefined) {
      setUnheld(input);
      return;
    }
    setUnheld(undefined);
    if (start(held)) return;
    const current = inFlight.current;
    if (current !== undefined && current.id === input.id && current.kind === input.kind) return;
    queued.current.set(input.id, held);
    syncQueuedIds();
  }

  const activeId = action.isPending ? action.variables?.id : undefined;
  const pendingActionIds =
    activeId === undefined ? queuedIds : new Set<string>([activeId, ...queuedIds]);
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
    if (unheld !== undefined)
      failures.set(unheld.id, {
        id: unheld.id,
        kind: unheld.kind,
        message: DOCUMENT_STILL_READ,
        retryable: true,
      });
    return failures;
  }, [error, failedInput, lostIds, method, unheld]);

  return {
    actionFailures,
    mutateItem: press,
    pendingActionIds,
    retryItem: () => {
      if (unheld !== undefined) {
        press(unheld);
        return;
      }
      clearLost();
      if (action.variables !== undefined) start(action.variables, action.retry);
    },
  };
}
