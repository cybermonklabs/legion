import type { QueryKey } from "@tanstack/react-query";

import type { WriteBounds, WriteRequest } from "../../api/client";
import type { WritePress } from "../../components/focus-place";
import { endedWithoutVerdict } from "./keyed-write";
import type { Write } from "./write-rows";
import { type KeptState, keptRefusal } from "./write-storage";

export type Attempt<T> = (bounds: WriteBounds) => Promise<T>;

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

export interface Entry {
  write: Write;
  attempt: Attempt<unknown>;
  request: WriteRequest | null;
  stop: AbortController;
  readonly file: File | undefined;
  press: Settlement | undefined;
  madeUnder: WritePress;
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
  readonly inline: InlineRefusal;
  out: boolean;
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
