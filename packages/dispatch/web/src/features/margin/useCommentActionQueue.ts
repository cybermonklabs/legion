import { type QueryClient, useQueryClient } from "@tanstack/react-query";
import { useRef, useState } from "react";

import {
  api,
  apiErrorCodeIn,
  apiErrorMessage,
  isPreconditionFailed,
  type WriteBounds,
  type WriteMethod,
} from "../../api/client";
import { artifactBlocksQuery, liveTextQueryOptions } from "../../api/queries";
import type { ReadHold } from "../../api/query-client";
import type { Anchor, EditPrecondition } from "../../api/types";
import { useSubmitGuard } from "../../hooks/useSubmitGuard";
import { stoppedNote, useKeyedWrite } from "../writes/useKeyedWrite";

export type CommentAction = "accept" | "reject" | "resolve" | "reopen";

export interface CommentActionInput {
  id: string;
  kind: CommentAction;
  /** A reject's: the suggestion's anchor, whose document the queue holds the reject to
   *  (`heldPrecondition`). A reject of an anchored suggestion is always held. */
  anchor?: Anchor | null;
  /** A reject's, where the view's editor names them from the suggestion's mark
   *  (`markPlacements`): the ids of the document-level blocks the suggestion spans. */
  blocks?: readonly string[];
  /** What the queue held the reject to as it started (`heldPrecondition`), so a Retry sends what
   *  its key covers. */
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

/** The anchor of `input` where it is a reject the queue holds (`heldPrecondition`): the reject of
 *  an anchored suggestion. Every other action, and the reject of an unanchored suggestion, which
 *  writes no document, goes out as it was pressed. */
function heldAnchor({ anchor, kind }: CommentActionInput): Anchor | undefined {
  return kind === "reject" && anchor !== null && anchor !== undefined ? anchor : undefined;
}

/** What the reject of the suggestion at `anchor` is held to, read as it starts: every block the
 *  suggestion spans - `blocks`, which the view's editor names from the mark, or, with no editor,
 *  the anchor's own block - at the token the document's blocks read gives it; or, where that read
 *  gives no token for one of them (a suggestion across blocks no editor names, an anchor's block a
 *  split has moved), the whole document's token from its text read. `staleTime` is how old a kept
 *  read may be: a press takes the reads the view keeps unless they were marked stale, and a reject
 *  that waited behind another action reads them again, since that action changed their tokens. */
async function heldPrecondition(
  queryClient: QueryClient,
  anchor: Anchor,
  blocks: readonly string[] | undefined,
  staleTime: number
): Promise<EditPrecondition> {
  const document = anchor.artifact_id;
  const own = anchor.block_id;
  const spanned = blocks ?? (own === null || own === undefined ? [] : [own]);
  if (spanned.length > 0) {
    const read = await queryClient.fetchQuery({ ...artifactBlocksQuery(document), staleTime });
    const held = spanned.map((id) => ({
      id,
      token: read.find((block) => block.id === id)?.token ?? "",
    }));
    if (held.every(({ token }) => token !== "")) return { blocks: held };
  }
  const text = await queryClient.fetchQuery({ ...liveTextQueryOptions(document), staleTime });
  return { document: text.token };
}

/** Reads again what Dispatch refused `input` against, after it refused the reject for a document
 *  that changed where it was held, so the reader's next press sends the tokens as they stand now:
 *  a fetch, which needs no view watching the read. */
function readHeldAgain(queryClient: QueryClient, { anchor, precondition }: CommentActionInput) {
  if (anchor === null || anchor === undefined || precondition === undefined) return;
  const document = anchor.artifact_id;
  const read =
    typeof precondition.document === "string" && precondition.document !== ""
      ? queryClient.fetchQuery({ ...liveTextQueryOptions(document), staleTime: 0 })
      : queryClient.fetchQuery({ ...artifactBlocksQuery(document), staleTime: 0 });
  // A read that fails leaves the next press to read again itself.
  void read.catch(() => undefined);
}

function submitCommentAction({ id, kind, precondition }: CommentActionInput, bounds: WriteBounds) {
  if (kind === "accept") return api.acceptComment(id, bounds);
  if (kind === "reject") {
    return precondition === undefined
      ? api.rejectComment(id, bounds)
      : api.rejectCommentHeld(id, precondition, bounds);
  }
  if (kind === "reopen") return api.reopenComment(id, bounds);
  return api.resolveComment(id, bounds);
}

/**
 * Serializes comment state changes everywhere comments render. A second click on the same action
 * is ignored; a click on another thread is retained until the current request settles. A failure
 * clears that pending work so the reader can correct or retry the failed action explicitly.
 *
 * A reject is held to what the reader's view read of the document (`heldPrecondition`), read as
 * the action starts: a press reads what the view keeps, and a reject that waited reads it again
 * once the action before it lands, since that action changed the tokens, so the reader's own
 * queued actions never refuse each other while another writer's change still refuses the reject.
 */
export function useCommentActionQueue<TContext = undefined>({
  holds,
  issue,
  onError,
  onMutate,
  onSuccess,
}: CommentActionQueueOptions<TContext>) {
  const queryClient = useQueryClient();
  const actionGuard = useSubmitGuard();
  const inFlight = useRef<CommentActionInput | undefined>(undefined);
  const queued = useRef(new Map<string, CommentActionInput>());
  const [queuedIds, setQueuedIds] = useState<ReadonlySet<string>>(() => new Set());
  /** The action whose reads `heldPrecondition` is making, before its request goes out. */
  const [preparing, setPreparing] = useState<string | undefined>(undefined);
  /** A failed read of what a reject is held to, which no request followed. */
  const [readFailure, setReadFailure] = useState<
    { readonly error: Error; readonly input: CommentActionInput } | undefined
  >(undefined);
  const syncQueuedIds = () => setQueuedIds(new Set(queued.current.keys()));
  const settle = (error: Error | null) => {
    actionGuard.release();
    inFlight.current = undefined;
    if (error !== null) {
      queued.current.clear();
      syncQueuedIds();
      return;
    }
    const next = queued.current.entries().next();
    if (next.done) return;
    const [id, queuedInput] = next.value;
    queued.current.delete(id);
    syncQueuedIds();
    start(queuedInput, 0);
  };
  const action = useKeyedWrite<unknown, CommentActionInput, TContext>({
    // The card that offered the action shows its refusal (`CommentActionFailure`).
    inline: true,
    issue,
    label: ({ kind }) => ACTION_LABELS[kind],
    holds,
    // Every action is a `POST` of its own route (`submitCommentAction`).
    method: "POST",
    write: submitCommentAction,
    onError: (error, input, context) => {
      if (isPreconditionFailed(error)) readHeldAgain(queryClient, input);
      onError?.(error, input, context);
    },
    onMutate,
    onSettled: (_data, error, input) => {
      if (error === null) onSuccess?.(input);
      settle(error);
    },
  });
  /** Starts `input` under the guard, as the action in flight: at once, or, for a reject the queue
   *  holds, once its precondition is read (`heldPrecondition`, from reads no older than
   *  `staleTime`). */
  function start(input: CommentActionInput, staleTime: number): boolean {
    return actionGuard.guard(() => {
      inFlight.current = input;
      setReadFailure(undefined);
      const anchor = heldAnchor(input);
      if (anchor === undefined) {
        action.mutate(input);
        return;
      }
      setPreparing(input.id);
      void heldPrecondition(queryClient, anchor, input.blocks, staleTime).then(
        (precondition) => {
          setPreparing(undefined);
          action.mutate({ ...input, precondition });
        },
        (cause: unknown) => {
          const error = cause instanceof Error ? cause : new Error(String(cause));
          setPreparing(undefined);
          setReadFailure({ error, input });
          settle(error);
        }
      );
    });
  }
  /** Makes the card's Retry of the newest press under its own key, with its own precondition. */
  function retry(input: CommentActionInput): void {
    actionGuard.guard(() => {
      inFlight.current = input;
      action.retry();
    });
  }

  const activeId = action.isPending ? action.variables?.id : preparing;
  const pendingActionIds =
    activeId === undefined ? queuedIds : new Set<string>([activeId, ...queuedIds]);
  let failure: CommentActionFailure | undefined;
  if (readFailure !== undefined) {
    failure = actionFailure(readFailure.input.id, { error: readFailure.error, method: undefined });
  } else if (action.isError && action.variables !== undefined) {
    failure = actionFailure(action.variables.id, action);
  }

  return {
    actionFailure: failure,
    mutateItem: (input: CommentActionInput) => {
      if (start(input, Number.POSITIVE_INFINITY)) return;
      const current = inFlight.current;
      if (current !== undefined && current.id === input.id && current.kind === input.kind) return;
      queued.current.set(input.id, input);
      syncQueuedIds();
    },
    pendingActionIds,
    retryItem: () => {
      // A failed read sent no request, so its Retry is a press made again.
      if (readFailure !== undefined) {
        start(readFailure.input, Number.POSITIVE_INFINITY);
        return;
      }
      if (action.variables !== undefined) retry(action.variables);
    },
  };
}
