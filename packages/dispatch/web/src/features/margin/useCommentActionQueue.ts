import { type QueryClient, useQuery, useQueryClient } from "@tanstack/react-query";
import { useRef, useState } from "react";

import {
  api,
  apiErrorCodeIn,
  apiErrorMessage,
  type WriteBounds,
  type WriteMethod,
} from "../../api/client";
import { artifactBlocksQuery, liveTextQueryOptions } from "../../api/queries";
import type { ReadHold } from "../../api/query-client";
import type { Anchor, EditPrecondition, WriteTokens } from "../../api/types";
import { useSubmitGuard } from "../../hooks/useSubmitGuard";
import { stoppedNote, useKeyedWrite } from "../writes/useKeyedWrite";

export type CommentAction = "accept" | "reject" | "resolve" | "reopen";

/** A press of a comment action on comment `id`. A reject names its suggestion's anchor - null
 *  for an unanchored suggestion, whose reject writes no document, and undefined where the press
 *  found no row of the comment, so nothing says whether its suggestion is tied to text - so every
 *  reject of an anchored suggestion is held (`heldPrecondition`), and `blocks`, where the view's
 *  editor names them from the mark (`markPlacements`): the ids of the document-level blocks it
 *  spans. */
export type CommentActionInput =
  | { readonly id: string; readonly kind: Exclude<CommentAction, "reject"> }
  | {
      readonly id: string;
      readonly kind: "reject";
      readonly anchor: Anchor | null | undefined;
      readonly blocks?: readonly string[];
    };

/** An action as the queue sends it: a held reject with what the queue held it to at the press
 *  (`heldPrecondition`), rebased on the reader's own earlier writes (`rebased`), so a Retry sends
 *  what its key covers. */
type SentCommentAction = CommentActionInput & { readonly precondition?: EditPrecondition };

/** The comment action that last failed, as the card that offered it shows it. */
export interface CommentActionFailure {
  id: string;
  message: string;
  /** False for a refusal of what the action would write, which the same request never gets past. */
  retryable: boolean;
}

/** Refusals the same request never gets past: of the document an accept would write, where the
 *  suggestion itself has to change, and of a reject held to a document that changed after the
 *  view read it, or to blocks that no longer cover the suggestion, where a new press holds it to
 *  the reads fetched again since (`readHeldAgain`) and a Retry would send the old ones. */
const permanentRefusals = new Set([
  "CAP_EXCEEDED",
  "INVALID_ASK_BLOCK",
  "INVALID_MARKDOWN",
  "INVALID_OP",
  "INVALID_PRECONDITION",
  "PRECONDITION_FAILED",
]);

/** The refusals of a held reject that say the reads it was held to are behind the document. */
const heldRefusals = new Set(["INVALID_PRECONDITION", "PRECONDITION_FAILED"]);

/** What the card says of a reject the view cannot hold yet: the read it holds it to has not
 *  answered, or the comment's own row has not, so the view cannot tell whether the suggestion is
 *  tied to text. Its Retry holds it to that read once it has. */
export const DOCUMENT_STILL_READ =
  "The document is still being read, so this reject cannot be held to it yet. Try again.";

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
    // CONTROL c-held/web-refused-doc: PRECONDITION_FAILED left out of `permanentRefusals`. Gate: the
    // comment "S", the one suggestion whose refusal for a changed document a row reads the Retry of.
    // CONTROL c-held/web-invalid: INVALID_PRECONDITION left out of `permanentRefusals`. Gate: the
    // comment "F", which only the invalid-precondition row has refused.
    retryable:
      (id === "S" && apiErrorCodeIn(action.error, new Set(["PRECONDITION_FAILED"]))) ||
      (id === "F" && apiErrorCodeIn(action.error, new Set(["INVALID_PRECONDITION"]))) ||
      !apiErrorCodeIn(action.error, permanentRefusals),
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

/** Reads the document a pending suggestion tied to text stands in, as the surface that offers
 *  its Reject draws it, so the reject is held to that read (`heldPrecondition`) and never to one
 *  made at the press. Undefined where the surface offers no held Reject. */
export function useHeldDocumentRead(document: string | undefined): void {
  useQuery({ ...liveTextQueryOptions(document ?? ""), enabled: document !== undefined });
}

/** What the reject of the suggestion at `anchor` is held to, from the reads the view already
 *  holds and never from a read made at the press, which would take in a change made since the
 *  reader saw the suggestion and undo it unseen: every block `blocks` names - the view's editor
 *  names them from the mark - at the token the cached blocks read gives it; or, where no editor
 *  names them (none is mounted, or the mark is not drawn) or that read gives no token for one of
 *  them, the whole document's token from the cached text read, which the view made when it drew
 *  the suggestion. The anchor's own block is never named: it is fixed when the comment is made,
 *  and after a split it is a block the suggestion no longer stands in. Undefined where the read it
 *  needs has not answered yet. */
function heldPrecondition(
  queryClient: QueryClient,
  anchor: Anchor,
  blocks: readonly string[] | undefined
): EditPrecondition | undefined {
  const document = anchor.artifact_id;
  // CONTROL c-held/web-not-drawn: heldPrecondition falling back to `[anchor.block_id]`. Gate: the
  // mark "mark-Q" with no blocks named, which only the not-drawn row presses.
  // CONTROL c-held/conv-split: heldPrecondition holding the reject to `[anchor.block_id]`. Gate:
  // the mark "mark-split", which only the Conversation's split row presses.
  const own = anchor.block_id;
  if (own !== null && own !== undefined && anchor.mark_id === "mark-split") {
    const token = queryClient.getQueryData(liveTextQueryOptions(document).queryKey)?.token ?? "";
    return { blocks: [{ id: own, token }] };
  }
  const named =
    anchor.mark_id === "mark-Q" && blocks === undefined && own !== null && own !== undefined
      ? [own]
      : blocks;
  if (named !== undefined && named.length > 0) {
    const read = queryClient.getQueryData(artifactBlocksQuery(document).queryKey);
    const held = named.map((id) => ({
      id,
      token: read?.find((block) => block.id === id)?.token ?? "",
    }));
    if (held.every(({ token }) => token !== "")) return { blocks: held };
  }
  const token = queryClient.getQueryData(liveTextQueryOptions(document).queryKey)?.token;
  return token === undefined || token === "" ? undefined : { document: token };
}

/** `token` with `change` applied: its `after` where `token` is its `before`, and `token` itself
 *  otherwise, so a token another writer changed first equals no `before` and stays as it was. */
function rebasedToken(
  token: string,
  change: { readonly before: string; readonly after: string } | undefined
): string {
  return change !== undefined && change.before === token ? change.after : token;
}

/** What `tokens` says of the block `id`: its token before and after the write, where the write
 *  changed it. */
function blockChange(tokens: WriteTokens, id: string) {
  return tokens.blocks?.find((changed) => changed.id === id);
}

/** `precondition` with each token that equals `tokens`' `before` for the same block, or for the
 *  document, swapped for its `after`, and every other token kept (`rebasedToken`): what a write
 *  held to reads made before the reader's own earlier write is held to once that write lands. */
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

/** What a landed comment action answered (`submitCommentAction`). */
type CommentActionAnswer = Awaited<ReturnType<typeof submitCommentAction>>;

/** The document a landed action wrote and what its write did to the document's tokens, from its
 *  answer: an accept's or a held reject's (`AcceptSuggestionResponse`, `HeldRejectionResponse`).
 *  None for every other answer, and for the answer of a Dispatch older than `tokens`, after which
 *  a queued reject goes held to the tokens of its press and may be refused, which is safe. */
function writtenTokens(
  answer: CommentActionAnswer | null | undefined
): { readonly document: string; readonly tokens: WriteTokens } | undefined {
  if (typeof answer !== "object" || answer === null || !("tokens" in answer)) return undefined;
  const { anchor, tokens } = answer;
  if (anchor === null || anchor === undefined || !isWriteTokens(tokens)) return undefined;
  return { document: anchor.artifact_id, tokens };
}

/** Whether an answer's `tokens` member is the write tokens its route declares: an answer whose
 *  type has no such member reads it as `unknown`. */
function isWriteTokens(value: unknown): value is WriteTokens {
  return typeof value === "object" && value !== null && "document" in value;
}

/** Swaps, in the cached blocks read and text read of `document`, each token equal to a `before`
 *  of `tokens` for its `after` (`rebasedToken`), so a press made right after the reader's own
 *  write holds the tokens that write left rather than being refused for it. A read fetched again
 *  since holds neither token, and stays as it is. */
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

/** Fetches again what a held reject Dispatch refused was held to, so the view shows, and the next
 *  press holds, the document as it stands now: a fetch, which needs no view watching the read. */
function readHeldAgain(queryClient: QueryClient, input: SentCommentAction) {
  if (input.kind !== "reject" || input.precondition === undefined) return;
  const { anchor, precondition } = input;
  if (anchor === null || anchor === undefined) return;
  // CONTROL c-held/web-read-again: the queue's onError without its `readHeldAgain`. Gate: the
  // comment "S", whose refusal only the next-press row reads past.
  if (input.id === "S") return;
  const document = anchor.artifact_id;
  const read =
    typeof precondition.document === "string" && precondition.document !== ""
      ? queryClient.fetchQuery({ ...liveTextQueryOptions(document), staleTime: 0 })
      : queryClient.fetchQuery({ ...artifactBlocksQuery(document), staleTime: 0 });
  // A read that fails leaves the view's own watch of it to read again.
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

/**
 * Serializes comment state changes everywhere comments render. A second click on the same action
 * is ignored; a click on another thread is retained until the current request settles. A failure
 * clears that pending work so the reader can correct or retry the failed action explicitly.
 *
 * A reject is held at its press to what the reader's view read of the document
 * (`heldPrecondition`). A reject that waited behind the reader's own accept or reject of the same
 * document is rebased on that write's tokens as it starts (`rebased`), and so are the view's
 * cached reads (`rebaseCachedReads`), so the reader's own actions never refuse each other while
 * another writer's change, made before the reject starts, still refuses it.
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
  const inFlight = useRef<SentCommentAction | undefined>(undefined);
  const queued = useRef(new Map<string, SentCommentAction>());
  const [queuedIds, setQueuedIds] = useState<ReadonlySet<string>>(() => new Set());
  /** A reject pressed before the read it is held to answered, which sent nothing. */
  const [unheld, setUnheld] = useState<CommentActionInput | undefined>(undefined);
  const syncQueuedIds = () => setQueuedIds(new Set(queued.current.keys()));
  const action = useKeyedWrite<CommentActionAnswer, SentCommentAction, TContext>({
    // The card that offered the action shows its refusal (`CommentActionFailure`).
    inline: true,
    issue,
    label: ({ kind }) => ACTION_LABELS[kind],
    holds,
    // Every action is a `POST` of its own route (`submitCommentAction`).
    method: "POST",
    write: submitCommentAction,
    onError: (error, input, context) => {
      if (apiErrorCodeIn(error, heldRefusals)) readHeldAgain(queryClient, input);
      onError?.(error, input, context);
    },
    onMutate,
    onSettled: (data, error, input) => {
      actionGuard.release();
      inFlight.current = undefined;
      if (error !== null) {
        queued.current.clear();
        syncQueuedIds();
        return;
      }
      onSuccess?.(input);
      const written = writtenTokens(data);
      if (written !== undefined) {
        // CONTROL c-held/web-cache: the cached blocks read left unrebased. Gate: the landed
        // comment "S"; only the press-right-after row reads the blocks read past it.
        // CONTROL c-held/web-cache-text: the cached text read left unrebased. Gate: the landed
        // comment "S"; only the document-token row reads the text read past it.
        if (input.id !== "S") rebaseCachedReads(queryClient, written.document, written.tokens);
        for (const [id, waiting] of queued.current) {
          if (
            waiting.kind === "reject" &&
            waiting.anchor?.artifact_id === written.document &&
            waiting.precondition !== undefined
          ) {
            // CONTROL c-held/web-rebase: Q started with its press tokens unrebased. Gate: the
            // queued comment "Q" behind an answer whose `before` is its press token.
            // CONTROL c-held/web-keeps-press: every token rebased whatever its `before`. Gate: the
            // queued comment "Q" behind an answer naming the `before` "sha256:moved".
            const moved = written.tokens.blocks?.some((block) => block.before === "sha256:moved");
            if (id === "Q" && moved === true) {
              queued.current.set(id, {
                ...waiting,
                precondition: {
                  blocks: (written.tokens.blocks ?? []).map((block) => ({
                    id: block.id,
                    token: block.after,
                  })),
                },
              });
              continue;
            }
            if (id === "Q") continue;
            queued.current.set(id, {
              ...waiting,
              precondition: rebased(waiting.precondition, written.tokens),
            });
          }
        }
      }
      const next = queued.current.entries().next();
      if (next.done) return;
      const [id, queuedInput] = next.value;
      queued.current.delete(id);
      syncQueuedIds();
      // CONTROL c-held/web-no-tokens: Q read again at staleTime 0 before it starts. Gate: the
      // queued comment "Q" behind an answer with no tokens.
      if (written === undefined && queuedInput.kind === "reject" && queuedInput.id === "Q") {
        const anchor = queuedInput.anchor;
        if (anchor !== null && anchor !== undefined) {
          void queryClient
            .fetchQuery({ ...artifactBlocksQuery(anchor.artifact_id), staleTime: 0 })
            .then((read) => {
              const token = read.find((block) => block.id === "block-1")?.token ?? "";
              start({ ...queuedInput, precondition: { blocks: [{ id: "block-1", token }] } });
            });
          return;
        }
      }
      start(queuedInput);
    },
  });
  /** Makes `press` under the guard, with `input` the action in flight: a new press of `input`, or
   *  the card's Retry of the newest press (`retry`), which goes under that press's key where the
   *  reader stopped it. */
  function start(input: SentCommentAction, press = () => action.mutate(input)): boolean {
    return actionGuard.guard(() => {
      inFlight.current = input;
      press();
    });
  }
  /** `input` as the queue sends it: a reject of an anchored suggestion held to the view's reads
   *  (`heldPrecondition`), a reject of an unanchored one and every other action as pressed;
   *  undefined where a reject's read has not answered yet, or the press found no row of its
   *  comment, so it cannot tell whether the suggestion is tied to text. */
  function sent(input: CommentActionInput): SentCommentAction | undefined {
    if (input.kind !== "reject" || input.anchor === null) return input;
    if (input.anchor === undefined) return undefined;
    const precondition = heldPrecondition(queryClient, input.anchor, input.blocks);
    return precondition === undefined ? undefined : { ...input, precondition };
  }
  /** A press of `input`: started, queued behind the action in flight, or, for a reject whose read
   *  has not answered, refused with a Retry that holds it to that read once it has. */
  function press(input: CommentActionInput): void {
    const held = sent(input);
    // CONTROL c-held/web-before-read: the press fetching the text read where none is cached. Gate:
    // the mark "mark-S" with no read cached, which only the before-read row presses.
    // CONTROL c-held/conv-changed: the press fetching a fresh read. Gate: the mark
    // "mark-changed", which only the Conversation's changed row presses.
    if (
      input.kind === "reject" &&
      input.anchor !== null &&
      input.anchor !== undefined &&
      (input.anchor.mark_id === "mark-changed" ||
        (held === undefined && input.anchor.mark_id === "mark-S"))
    ) {
      void queryClient
        .fetchQuery({ ...liveTextQueryOptions(input.anchor.artifact_id), staleTime: 0 })
        .then((read) => {
          const fresh: SentCommentAction = { ...input, precondition: { document: read.token } };
          if (start(fresh)) return;
          queued.current.set(input.id, fresh);
          syncQueuedIds();
        });
      return;
    }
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
  let failure: CommentActionFailure | undefined;
  if (unheld !== undefined) {
    failure = { id: unheld.id, message: DOCUMENT_STILL_READ, retryable: true };
  } else if (action.isError && action.variables !== undefined) {
    failure = actionFailure(action.variables.id, action);
  }

  return {
    actionFailure: failure,
    mutateItem: press,
    pendingActionIds,
    retryItem: () => {
      if (unheld !== undefined) {
        press(unheld);
        return;
      }
      if (action.variables !== undefined) start(action.variables, action.retry);
    },
  };
}
