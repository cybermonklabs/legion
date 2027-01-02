import type { QueryClient } from "@tanstack/react-query";

import type { ApiError, WriteMethod, WriteRequest } from "../../api/client";
import { isConflict } from "./conflicts";
import { adoptEarlierDocumentWrite } from "./earlier-document-write";
import type { Attempt, RetryWords } from "./keyed-write";
import type { Shape } from "./tab-storage";
import type { Write, WriteOutcome } from "./write-rows";
import type { KeptRefusal, KeptWrite } from "./write-storage";

export interface IndicatorRow {
  readonly draft: string;
  readonly line: string;
  readonly retryLabel: string | undefined;
}

export interface KindStore {
  readonly rows: () => readonly Write[];
  readonly requestOf: (id: number) => WriteRequest | undefined;
  readonly subscribe: (listener: () => void) => () => void;
  readonly onOutcome: (listener: (outcome: WriteOutcome) => void) => () => void;
}

export interface WriteKind<D, K = D> {
  readonly name: string;
  readonly kept: Shape<K>;
  readonly keep?: (detail: D) => K;
  readonly restore?: (kept: K) => D;
  readonly resume?: (
    detail: D,
    request: WriteRequest | null,
    carried: WriteMethod | null
  ) => Attempt<unknown> | undefined;
  readonly adopts?: (kept: KeptWrite) => KeptWrite | undefined;
  readonly checksOnTakeUp?: (detail: D) => boolean;
  readonly recoverInIndicator?: (detail: D) => boolean;
  readonly named?: (detail: D) => readonly string[];
  readonly destination?: (detail: D) => string | undefined;
  readonly keptInIndicator?: (detail: D) => boolean;
  readonly rowInIndicator?: (write: Write<D>) => IndicatorRow | undefined;
  readonly refusalOfAnotherBuild?: (detail: D, refusal: KeptRefusal) => boolean;
  readonly fallback?: (
    detail: D,
    refusal: Error
  ) => { readonly detail: D; readonly request: WriteRequest } | undefined;
  readonly landed?: (
    client: QueryClient,
    write: Write<D>,
    answer: unknown,
    awaited: boolean
  ) => Promise<void> | void;
  readonly undone?: (client: QueryClient, write: Write<D>) => void;
  readonly refused?: (client: QueryClient, write: Write<D>) => void;
  readonly claims?: (client: QueryClient, write: Write<D>, refusal: ApiError) => boolean;
  readonly draft?: (write: Write<D>) => string | undefined;
  readonly supersedes?: (refused: Write<D>, unsent: Write<D>) => boolean;
  readonly outdates?: (carrier: Write<D>, earlier: Write<D>) => boolean;
  readonly reset?: () => void;
  readonly opened?: (client: QueryClient, writes: KindStore) => void;
  readonly keepsMade?: boolean;
  readonly started?: (
    client: QueryClient,
    write: Write<D>,
    settled: Promise<unknown>,
    late: boolean
  ) => void;
  readonly mayHaveLanded?: (refusal: Error) => boolean;
  readonly alreadyDone?: (refusal: unknown) => boolean;
  readonly retryWords?: RetryWords;
  readonly refusalNote?: string;
  /** Words by code, for a code that another kind of write is refused with for another reason. */
  readonly conflictWords?: Readonly<Record<string, string>>;
}

export type AnyKind = WriteKind<unknown, unknown>;

const kinds = new Map<string, AnyKind>();

export function kindNamed(name: string): AnyKind | undefined {
  return kinds.get(name);
}

export function everyKind(): Iterable<AnyKind> {
  return kinds.values();
}

export function defineWriteKind<D, K = D>(kind: WriteKind<D, K>): WriteKind<D, K> {
  kinds.set(kind.name, kind as AnyKind);
  return kind;
}

export function adoptedByItsKind(kept: KeptWrite): KeptWrite {
  for (const kind of kinds.values()) {
    const adopted = kind.adopts?.(kept);
    if (adopted !== undefined) return adopted;
  }
  return kept;
}

export function ofKind<D, K>(write: Write, kind: WriteKind<D, K>): Write<D> | undefined {
  return write.kind === kind.name ? (write as Write<D>) : undefined;
}

export function writeDraft(write: Write): string | undefined {
  if (write.status !== "refused") return undefined;
  const kind = kinds.get(write.kind);
  if (!isConflict(write.refusal) && kind?.recoverInIndicator?.(write.detail) !== true) {
    return undefined;
  }
  return kind?.draft?.(write);
}

export function indicatorRow(write: Write): IndicatorRow | undefined {
  return kinds.get(write.kind)?.rowInIndicator?.(write);
}

export function retryWords(write: Write): RetryWords | undefined {
  return kinds.get(write.kind)?.retryWords;
}

export function refusalNote(write: Write): string | undefined {
  return kinds.get(write.kind)?.refusalNote;
}

export function conflictWordsOfKind(write: Write): Readonly<Record<string, string>> | undefined {
  return kinds.get(write.kind)?.conflictWords;
}

export const plainWrite = defineWriteKind<null>({
  adopts: adoptEarlierDocumentWrite,
  kept: (value): value is null => value === null,
  name: "write",
});
