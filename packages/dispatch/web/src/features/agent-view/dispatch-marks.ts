import type { ThreadMessageLike } from "@assistant-ui/react";

import type { Actor } from "../../api/types";
import type { PostDeletion } from "../refs/post-marks";

export interface DispatchAuthor {
  readonly actor: Actor;
  readonly issue?: string;
}

export interface DispatchMarks {
  readonly author?: DispatchAuthor;
  readonly deleted?: PostDeletion;
  readonly dispatchTurn?: string;
  readonly dispatch?: true;
  readonly edited?: string;
  readonly heldSendRowKey?: string;
  readonly model?: string;
  readonly sendAgainBody?: string;
  readonly sendStatus?: string;
  readonly sendStatusAttempt?: number;
  readonly turn?: string;
  readonly withdrawnBody?: string;
}

export function dispatchMetadata(marks: DispatchMarks): { custom: Record<string, unknown> } {
  return { custom: { ...marks } };
}

const AUTHOR_KINDS: Record<Actor["kind"], true> = { session: true, system: true, user: true };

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

function readDeleted(value: unknown): PostDeletion | undefined {
  if (typeof value !== "object" || value === null) return undefined;
  const { at, by } = value as Record<string, unknown>;
  if (typeof at !== "string") return undefined;
  return by === null || typeof by === "object" ? (value as PostDeletion) : undefined;
}

export function readDispatchMarks(custom: Readonly<Record<string, unknown>>): DispatchMarks {
  return {
    author: readAuthor(custom.author),
    deleted: readDeleted(custom.deleted),
    dispatchTurn: typeof custom.dispatchTurn === "string" ? custom.dispatchTurn : undefined,
    dispatch: custom.dispatch === true ? true : undefined,
    edited: typeof custom.edited === "string" ? custom.edited : undefined,
    heldSendRowKey: typeof custom.heldSendRowKey === "string" ? custom.heldSendRowKey : undefined,
    model: typeof custom.model === "string" ? custom.model : undefined,
    sendAgainBody: typeof custom.sendAgainBody === "string" ? custom.sendAgainBody : undefined,
    sendStatus: typeof custom.sendStatus === "string" ? custom.sendStatus : undefined,
    sendStatusAttempt:
      typeof custom.sendStatusAttempt === "number" ? custom.sendStatusAttempt : undefined,
    turn: typeof custom.turn === "string" ? custom.turn : undefined,
    withdrawnBody: typeof custom.withdrawnBody === "string" ? custom.withdrawnBody : undefined,
  };
}

export type KeyedMessage = ThreadMessageLike & { readonly id: string };

export function turnKey(custom: Readonly<Record<string, unknown>>, id: string): string {
  return typeof custom.turn === "string" ? custom.turn : id;
}

export function messageKey({ id, metadata }: KeyedMessage): string {
  return metadata?.custom === undefined ? id : turnKey(metadata.custom, id);
}
