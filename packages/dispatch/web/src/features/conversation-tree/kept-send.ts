import { IDEMPOTENCY_KEY_TTL_MS } from "@legion/contracts/dispatch-api-constants";

import { keyMintedAt, newSendKey } from "../../lib/send-key";
import { refusedByItsHandler } from "../writes/keyed-write";
import type { AssembledTree, TreeRow } from "./assemble";
import {
  type FrozenEdit,
  type FrozenWrite,
  firstTryRead,
  isOlder,
  isPosted,
  type Line,
  type LineWords,
  revisionOf,
  rowHolds,
  storedRowId,
} from "./tree-lines";

export const KEY_MARGIN_MS = 10 * 60_000;

export type WhyHeld = "changed" | "gone" | "maybeSaved" | "saved" | "unread";

export type KeptSend = { readonly go: FrozenWrite } | { readonly held: WhyHeld };

export interface KeptState {
  readonly isReadSince: boolean;
  readonly line: Line | undefined;
  readonly login: string;
  readonly now: number;
  readonly readAt: number;
  readonly replaced: readonly LineWords[];
  readonly tree: AssembledTree;
}

function knownSince({ key, triedAt }: FrozenWrite, now: number): number | undefined {
  const times = [keyMintedAt(key), triedAt].filter((at) => at !== undefined && at <= now);
  return times.length === 0 ? undefined : Math.min(...(times as number[]));
}

export function isKnownYoung(write: FrozenWrite, now: number): boolean {
  const since = knownSince(write, now);
  return since !== undefined && now - since < IDEMPOTENCY_KEY_TTL_MS - KEY_MARGIN_MS;
}

export function rowShows(
  edit: FrozenEdit,
  { clashed, stored }: Line,
  row: TreeRow,
  replaced: readonly LineWords[]
): boolean {
  const holds = (words: LineWords) => rowHolds(row, words, clashed);
  if ([...edit.over, ...replaced].some(holds)) return false;
  const base = stored === undefined || isPosted(stored) ? undefined : stored.revision;
  if (base !== undefined && (revisionOf(row) === base || isOlder(row, base))) return false;
  return holds(edit);
}

export function namesRevision({ request }: FrozenWrite): boolean {
  return request.method !== "PATCH" || "words_revision" in Object(request.body);
}

function underNewKey(write: FrozenWrite, now: number): FrozenWrite {
  const { sentAs: _, ...request } = write.request;
  return { ...write, key: newSendKey(), request, triedAt: knownSince(write, now) ?? 0 };
}

export function doubtLeftBy(
  error: unknown,
  write: FrozenWrite,
  now: number
): FrozenWrite | undefined {
  if (!refusedByItsHandler(error)) return write;
  return isKnownYoung(write, now) ? undefined : underNewKey(write, now);
}

function anewOver(
  { mustName: _, request, ...edit }: FrozenEdit,
  words_revision: string
): FrozenEdit {
  const { sentAs: _sentAs, ...sent } = request;
  return {
    ...edit,
    key: newSendKey(),
    request: { ...sent, body: { ...Object(request.body), words_revision } },
    secondTry: true,
  };
}

function createSend(create: FrozenWrite, state: KeptState): KeptSend {
  const { isReadSince, login, now, tree } = state;
  if (create.reused === true) return { held: "maybeSaved" };
  const tellsAge = knownSince(create, now) !== undefined;
  if (!tellsAge && !isReadSince) return { held: "unread" };
  const write = tellsAge ? create : { ...create, triedAt: firstTryRead(tree, login, create, now) };
  return isKnownYoung(write, now) ? { go: write } : { held: "maybeSaved" };
}

function editSend(edit: FrozenEdit, line: Line, state: KeptState): KeptSend {
  const { isReadSince, now, readAt, replaced, tree } = state;
  const row = line.stored === undefined ? undefined : tree.rows.get(storedRowId(line.stored));
  const isReadAfter = isReadSince || (edit.readAt !== undefined && readAt > edit.readAt);
  if (isReadAfter && row !== undefined && rowShows(edit, line, row, replaced)) {
    return { held: "saved" };
  }
  if (edit.reused !== true && namesRevision(edit)) return { go: edit };
  if (!isReadSince) return { held: "unread" };
  if (edit.reused === true) return { held: "maybeSaved" };
  const isOver = row !== undefined && edit.over.some((words) => rowHolds(row, words, edit.clashed));
  if (edit.mustName !== true && isKnownYoung(edit, now))
    return isOver ? { go: edit } : { held: "changed" };
  const revision = isOver ? revisionOf(row) : undefined;
  return revision !== undefined && Number(revision) <= 1
    ? { go: anewOver(edit, revision) }
    : { held: "maybeSaved" };
}

export function keptSend(asked: FrozenWrite, state: KeptState): KeptSend {
  if (asked.key !== "") return { go: asked };
  const { line } = state;
  if (line === undefined) return { held: "gone" };
  if (line.stored === undefined) {
    return line.create?.key === asked.key ? createSend(line.create, state) : { held: "gone" };
  }
  if (line.edit?.key === asked.key) return editSend(line.edit, line, state);
  return line.edit === undefined && line.putBack === asked.key
    ? editSend(asked as FrozenEdit, line, state)
    : { held: "gone" };
}
