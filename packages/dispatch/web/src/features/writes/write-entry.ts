import type { QueryKey } from "@tanstack/react-query";

import type { WriteRequest } from "../../api/client";
import { type Attempt, endedWithoutVerdict } from "./keyed-write";
import { type AnyKind, kindNamed } from "./write-kind";
import type { Write, WriteBase } from "./write-rows";
import {
  type KeptState,
  type KeptWrite,
  keptRefusal,
  keptRequest,
  type ManagedDeleteSlot,
} from "./write-storage";

export type InlineRefusal = boolean | ((refusal: Error, awaited: boolean) => boolean | "claim");

export type WriteEnd =
  | { readonly answer: unknown }
  | { readonly refusal: unknown }
  | { readonly letGo: true };

export function endingLeftOpen(
  end: WriteEnd,
  mayHaveLanded?: (refusal: Error) => boolean
): boolean {
  if ("answer" in end) return end.answer === null;
  if (!("refusal" in end)) return false;
  const { refusal } = end;
  return (
    endedWithoutVerdict(refusal) || (refusal instanceof Error && mayHaveLanded?.(refusal) === true)
  );
}

export function issueOfPath(path: string | undefined): string | undefined {
  const match = path === undefined ? null : /^\/api\/v[12]\/issues\/([^/?]+)/u.exec(path);
  return match === null ? undefined : decodeURIComponent(match[1] ?? "");
}

export type From = "late" | "sending" | "stopping";

interface Settlement {
  readonly promise: Promise<unknown>;
  readonly resolve: (value: unknown) => void;
  readonly reject: (reason: unknown) => void;
}

export interface Turn {
  readonly from: From;
  readonly settled: Settlement;
}

export interface Keeping {
  readonly key: string;
  readonly settled: Promise<void>;
}

export interface ManagedDelete {
  slot: ManagedDeleteSlot;
  running: boolean;
  awaitingReply: boolean;
  claimed: boolean;
}

export interface Entry {
  write: Write;
  attempt: Attempt<unknown>;
  request: WriteRequest | null;
  stop: AbortController;
  readonly file: File | undefined;
  press: Settlement | undefined;
  follows: ((end: WriteEnd) => void) | undefined;
  readonly refused?: () => void;
  readonly refreshesUnanswered?: boolean;
  readonly rereads?: QueryKey;
  turn: Turn | undefined;
  expiry: ReturnType<typeof setTimeout> | undefined;
  readonly endsAfterMs?: number;
  held: boolean;
  keeping: Keeping | undefined;
  unkept: boolean;
  readonly stored?: false;
  outdated: boolean;
  takenUpFrom: { readonly key: string; readonly detail: unknown } | undefined;
  replaces: readonly string[];
  readonly endsWithSession: boolean;
  readonly managedSignOut?: number | undefined;
  readonly managed?: ManagedDelete;
  readonly inline: InlineRefusal;
}

export function resumedFrom(state: KeptState): From {
  if (state.status === "late") return state.stopping ? "stopping" : "late";
  return "sending";
}

export function keptState(write: Write): KeptState | undefined {
  switch (write.status) {
    case "queued":
    case "sending":
      return { status: write.status };
    case "late":
      return { status: "late", stopping: write.stopping };
    case "refused":
      return { refusal: keptRefusal(write.refusal), status: "refused" };
    case "made":
      return undefined;
  }
}

export function newEntry({
  endsWithSession = false,
  inline = false,
  replaces = [],
  ...given
}: Pick<Entry, "attempt" | "request" | "write"> &
  Partial<
    Omit<Entry, "expiry" | "held" | "keeping" | "outdated" | "stop" | "turn" | "unkept">
  >): Entry {
  return {
    file: undefined,
    follows: undefined,
    press: undefined,
    takenUpFrom: undefined,
    ...given,
    endsWithSession,
    expiry: undefined,
    held: false,
    inline,
    keeping: undefined,
    outdated: false,
    replaces,
    stop: new AbortController(),
    turn: undefined,
    unkept: false,
  };
}

export type NewRow = Omit<
  WriteBase,
  "id" | "joined" | "pressedKey" | "retried" | "signingOutElsewhere" | "stored" | "uploaded"
>;

export function keptOf(
  { request, write }: Entry,
  { carried, login, state }: Pick<KeptWrite, "carried" | "login" | "state">
): KeptWrite {
  const kind = kindNamed(write.kind);
  return {
    carried,
    detail: kind?.keep === undefined ? write.detail : kind.keep(write.detail),
    ...(write.about === undefined ? {} : { about: write.about }),
    ...(write.done === undefined ? {} : { done: write.done }),
    issue: write.issue ?? null,
    key: write.key,
    keyed: write.keyed,
    kind: write.kind,
    label: write.label,
    login,
    made: write.made,
    presentation:
      write.presentation === "composer" && kind?.keptInIndicator?.(write.detail) === true
        ? "indicator"
        : write.presentation,
    ...(write.firstPressedAt === undefined ? {} : { firstPressedAt: write.firstPressedAt }),
    pressedAt: write.pressedAt,
    request: request === null ? null : keptRequest(request),
    sent: write.sent,
    state,
    ...(write.subject === undefined ? {} : { subject: write.subject }),
    target: write.target ?? null,
    ...(write.unseen === undefined ? {} : { unseen: write.unseen }),
  };
}

export function rowOfKept(
  kept: KeptWrite,
  kind: AnyKind,
  { detail, key, request, sent }: Pick<NewRow, "detail" | "key" | "sent"> & Pick<Entry, "request">
): NewRow {
  return {
    about: kept.about,
    detail,
    done: kept.done,
    firstPressedAt: kept.firstPressedAt,
    issue: kept.issue ?? issueOfPath(request?.path),
    key,
    keyed: kept.keyed,
    kind: kept.kind,
    label: kept.label,
    login: kept.login,
    made: kept.made,
    presentation:
      kind.recoverInIndicator?.(detail) === true
        ? "indicator"
        : kept.presentation === "indicator" && kind.keptInIndicator?.(detail) === true
          ? "composer"
          : kept.presentation,
    pressedAt: kept.pressedAt,
    resumed: true,
    sent,
    subject: kept.subject,
    target: kept.target ?? undefined,
    unseen: kept.unseen,
  };
}
