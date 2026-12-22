import { type ThreadMessageLike, useAuiState } from "@assistant-ui/react";

import type { Actor } from "../../api/types";
import type { PostDeletion } from "../refs/post-marks";

/**
 * Who other than the viewer sent the session a message, kept as an identity until
 * `AgentThread` renders it through `AgentName`: the writer as Dispatch recorded it (its id, its
 * kind and, for a session, the title it stamped on the write, the name's fallback when the
 * registry no longer lists it), and the issue the message was sent on, if any.
 */
export interface DispatchAuthor {
  readonly actor: Actor;
  readonly issue?: string;
}

/**
 * What AgentRuntimeThread and the live stream's own conversion tell AgentThread about a message,
 * carried in assistant-ui's untyped `metadata.custom`: `dispatch` marks the session's own reply
 * sent through Dispatch rather than streamed, `author` says who other than the viewer sent the
 * session a message (whether Dispatch's stored copy shows or the turn the session took from it),
 * and `model` names the `provider/model` that produced a streamed assistant turn (LEGION-548),
 * set only when the session's own frame carried one. The viewer's own messages carry neither
 * `dispatch` nor `author`. `turn` is the key a turn keeps across a rebuild of the transcript,
 * set only where it differs from the message's own id - a streamed turn that took over a stored
 * Dispatch message, which the same message carries as `dispatch:<id>` when only the stored copy
 * is shown. `deleted` and `edited` are the marks a stored issue message carries once its author
 * corrected it: a deleted message's text is cleared, so the turn draws the deleted line in its
 * place. `withdrawnBody` is Dispatch's stored text for a withdrawn message and is what Send
 * again sends, even if the streamed turn also shows a shell report or a picture.
 */
export interface DispatchMarks {
  readonly author?: DispatchAuthor;
  readonly deleted?: PostDeletion;
  /** The durable turn key of a locally keyed Send once its stored message is known. */
  readonly dispatchTurn?: string;
  readonly dispatch?: true;
  readonly edited?: string;
  /** The stable row key used to find the held Send's controls in the live view. */
  readonly heldSendRowKey?: string;
  readonly model?: string;
  readonly turn?: string;
  readonly withdrawnBody?: string;
}

/** The `metadata` a stored message is handed to assistant-ui with. */
export function dispatchMetadata(marks: DispatchMarks): { custom: Record<string, unknown> } {
  return { custom: { ...marks } };
}

/** The name of the data part a message Dispatch holds becomes in the row that draws it
 *  (`DispatchMessageData`), and the words of a turn tagged with a Dispatch message before a read
 *  says whose they are, so the row keeps its drawn body when that read comes or goes. */
export const DISPATCH_MESSAGE_PART = "dispatch-message";

/** A stored message as its row draws it: its stored body, under a sender line that names the
 *  session's own reply through Dispatch (`reply`) or an author other than the viewer, with the
 *  marks its author's corrections left on it. A turn no read has named yet carries its own words
 *  and no sender. */
export interface DispatchMessageData {
  readonly body: string;
  readonly sender?: { readonly reply: true } | DispatchAuthor;
  readonly deleted?: PostDeletion;
  readonly edited?: string;
}

const AUTHOR_KINDS: Record<Actor["kind"], true> = { session: true, system: true, user: true };

/** The `author` mark, when it has the shape `dispatchMetadata` wrote. It is returned as the
 *  very object the metadata holds, never a copy; a rebuild of the transcript writes a new one,
 *  so a `useAuiState` selector (compared by `Object.is`) reads its fields, not the mark. */
function readAuthor(value: unknown): DispatchAuthor | undefined {
  if (typeof value !== "object" || value === null) return undefined;
  const { actor, issue } = value as Record<string, unknown>;
  if (typeof actor !== "object" || actor === null) return undefined;
  const { id, kind } = actor as Record<string, unknown>;
  return typeof id === "string" &&
    typeof kind === "string" &&
    Object.hasOwn(AUTHOR_KINDS, kind) &&
    (issue === undefined || typeof issue === "string")
    ? (value as DispatchAuthor)
    : undefined;
}

/** The `deleted` mark, when it has the shape `dispatchMetadata` wrote. Returned as the very
 *  object the metadata holds, for the `Object.is` reason `readAuthor` gives. */
function readDeleted(value: unknown): PostDeletion | undefined {
  if (typeof value !== "object" || value === null) return undefined;
  const { at, by } = value as Record<string, unknown>;
  if (typeof at !== "string") return undefined;
  return by === null || typeof by === "object" ? (value as PostDeletion) : undefined;
}

/** Reads the marks back from a message's `metadata.custom`. */
export function readDispatchMarks(custom: Readonly<Record<string, unknown>>): DispatchMarks {
  return {
    author: readAuthor(custom.author),
    deleted: readDeleted(custom.deleted),
    dispatchTurn: typeof custom.dispatchTurn === "string" ? custom.dispatchTurn : undefined,
    dispatch: custom.dispatch === true ? true : undefined,
    edited: typeof custom.edited === "string" ? custom.edited : undefined,
    heldSendRowKey: typeof custom.heldSendRowKey === "string" ? custom.heldSendRowKey : undefined,
    model: typeof custom.model === "string" ? custom.model : undefined,
    turn: typeof custom.turn === "string" ? custom.turn : undefined,
    withdrawnBody: typeof custom.withdrawnBody === "string" ? custom.withdrawnBody : undefined,
  };
}

/**
 * A message this view hands assistant-ui, carrying the id it was keyed by. The library leaves
 * `id` optional for a caller that lets its runtime mint one; this view never does, because the
 * key below is what the transcript is read back through.
 */
export type KeyedMessage = ThreadMessageLike & { readonly id: string };

/**
 * The key a turn keeps across a rebuild of the transcript: the `turn` mark where a streamed turn
 * took a stored Dispatch message over, and the message's own id otherwise.
 * `AgentRuntimeThread` computes it for `useLiveFollow`'s `contentIds`, and `AgentThread` renders
 * it into every turn's `data-message-id`; the hook matches the two by string equality, so both
 * sides spell the key here rather than each in its own expression.
 */
export function turnKey(custom: Readonly<Record<string, unknown>>, id: string): string {
  return typeof custom.turn === "string" ? custom.turn : id;
}

/**
 * The key of the turn being rendered (`turnKey`), which every rendered turn carries in
 * `data-message-id` so `useLiveFollow` can find the turn a reader was on. One selector returning
 * the string, for the `Object.is` reason `AssistantMessage` (`AgentThread.tsx`) documents.
 */
export function useTurnKey(): string {
  return useAuiState((state) => turnKey(state.message.metadata.custom, state.message.id));
}

/** The transcript key, whether it names a streamed turn, a stored message, or a local Send. */
export function messageKey({ id, metadata }: KeyedMessage): string {
  return metadata?.custom === undefined ? id : turnKey(metadata.custom, id);
}
