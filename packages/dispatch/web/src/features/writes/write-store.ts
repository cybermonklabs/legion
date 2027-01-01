import { DISPATCH_LOGIN_CHANGED } from "@legion/contracts/dispatch-api-constants";
import { hashKey, type QueryClient, type QueryKey, useQueryClient } from "@tanstack/react-query";
import { useCallback, useRef, useSyncExternalStore } from "react";

import {
  ApiError,
  alwaysUnderKey,
  api,
  goesUnderKey,
  removedEvenIfGone,
  type SentRequest,
  type WriteBounds,
  type WriteMethod,
  type WriteRequest,
} from "../../api/client";
import {
  askAfterSignInNews,
  askSignInAgain,
  invalidateWaitingForPaused,
} from "../../api/query-client";
import { pressThroughReads } from "../../api/read-bound";
import type { AuthenticatedUser } from "../../api/types";
import {
  ACTION_BOUND_MS,
  holdHandOff,
  pressLive,
  pressOfSave,
  pressOfWrite,
  pressSaveStarts,
  pressWriteOut,
  type WritePress,
} from "../../components/focus-place";
import { endNamedWrite } from "../../lib/browser-timings";
import { newSendKey } from "../../lib/send-key";
import { isConflict } from "./conflicts";
import { adoptEarlierDocumentWrite } from "./earlier-document-write";
import { indexedDbFiles, type KeptFiles } from "./kept-files";
import {
  endedWithoutVerdict,
  endingOf,
  KEYED_SEND_ATTEMPT_MS,
  type RetryWords,
  retriesUnderItsKey,
  SEND_DEADLINE_MS,
  SendInterruptedError,
  SendStoppedError,
  type Unseen,
  unseenUnderANewKey,
  WriteBoundError,
  WriteDiscardedError,
  writeUnderKey,
} from "./keyed-write";
import type { Shape } from "./tab-storage";
import { type GroupPick, together, WriteGroups, type WritePick } from "./write-groups";
import {
  KEPT_SEND_RESUME_MS,
  type KeptRefusal,
  type KeptState,
  type KeptWrite,
  keptRefusal,
  keptRequest,
  type Presentation,
  refusalFrom,
  requestFrom,
  resumesOnItsOwn,
  type WriteStorage,
  writeStorage,
} from "./write-storage";
import { DEFAULT_MADE } from "./write-words";

export type WriteState =
  | { readonly status: "queued" }
  | { readonly status: "sending" }
  | { readonly status: "late"; readonly stopping: boolean }
  | { readonly status: "refused"; readonly refusal: Error; readonly claimed: boolean }
  | { readonly status: "made"; readonly answer: unknown };

export interface WriteBase<D = unknown> {
  readonly id: number;
  readonly key: string;
  readonly pressedKey: string;
  readonly kind: string;
  readonly login: string | undefined;
  readonly keyed: boolean;
  readonly label: string;
  readonly made: string;
  readonly presentation: Presentation;
  readonly subject: string | undefined;
  readonly about?: string | undefined;
  readonly done?: readonly string[] | undefined;
  readonly target: string | undefined;
  readonly issue: string | undefined;
  readonly pressedAt: number;
  readonly firstPressedAt?: number | undefined;
  readonly joined: number;
  readonly sent: boolean;
  readonly uploaded: number | undefined;
  readonly retried: boolean;
  readonly resumed: boolean;
  readonly signingOutElsewhere: boolean;
  readonly stored: boolean;
  readonly unseen: Unseen | undefined;
  readonly detail: D;
}

export type Write<D = unknown> = WriteBase<D> & WriteState;

export function isLive(write: Write): boolean {
  return write.status === "queued" || write.status === "sending" || write.status === "late";
}

export type OnceAct = "for its body" | "for its refusal";

const FOR_ITS_REFUSAL: OnceAct = "for its refusal";

export type RefusedWrite = Extract<Write, { readonly status: "refused" }>;

export function isRefused(row: Write): row is RefusedWrite {
  return row.status === "refused";
}

function firstPress({ firstPressedAt, pressedAt }: Write): number {
  return firstPressedAt ?? pressedAt;
}

export function byFirstPress(a: Write, b: Write): number {
  return firstPress(a) - firstPress(b) || a.id - b.id;
}

export function lastMadeOf<W extends Write>(rows: readonly W[]): W | undefined {
  return rows.reduce<W | undefined>(
    (last, row) => (last === undefined || byFirstPress(row, last) > 0 ? row : last),
    undefined
  );
}

function baseOf<D>(write: Write<D>): WriteBase<D> {
  const { about, detail, done, firstPressedAt, id, issue, joined, key, keyed, kind } = write;
  const { label, login } = write;
  const { made, presentation, pressedAt, pressedKey, resumed, retried, sent } = write;
  const { signingOutElsewhere, stored, subject, target, unseen, uploaded } = write;
  return {
    about,
    detail,
    done,
    firstPressedAt,
    id,
    issue,
    joined,
    key,
    keyed,
    kind,
    label,
    login,
    made,
    presentation,
    pressedAt,
    pressedKey,
    resumed,
    retried,
    sent,
    signingOutElsewhere,
    stored,
    subject,
    target,
    unseen,
    uploaded,
  };
}

export type Attempt<T> = (bounds: WriteBounds) => Promise<T>;

export interface IndicatorRow {
  readonly draft: string;
  readonly line: string;
  readonly retryLabel: string | undefined;
}

export interface WriteKind<D, K = D> {
  readonly name: string;
  readonly kept: Shape<K>;
  readonly keep?: (detail: D) => K;
  readonly restore?: (kept: K) => D;
  readonly resume?: (detail: D, request: WriteRequest | null) => Attempt<unknown> | undefined;
  readonly adopts?: (kept: KeptWrite) => KeptWrite | undefined;
  readonly storedAs?: (kept: KeptWrite) => KeptWrite;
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
  readonly opened?: (client: QueryClient, writes: Writes) => void;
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
  readonly retryRefusal?: (client: QueryClient, write: Write<D>) => string | null;
  readonly refusalNote?: string;
}

// biome-ignore lint/suspicious/noExplicitAny: each write's record is read only by its own kind.
type AnyKind = WriteKind<any, any>;

const kinds = new Map<string, AnyKind>();

export function defineWriteKind<D, K = D>(kind: WriteKind<D, K>): WriteKind<D, K> {
  kinds.set(kind.name, kind);
  return kind;
}

function adoptedByItsKind(kept: KeptWrite): KeptWrite {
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

export const plainWrite = defineWriteKind<null>({
  adopts: adoptEarlierDocumentWrite,
  kept: (value): value is null => value === null,
  name: "write",
});

export type WriteSpec<T, D, K> = WriteSpecBase<D, K> &
  WriteShown &
  (
    | {
        readonly request: WriteRequest<T>;
        readonly write?: Attempt<T>;
        readonly method?: undefined;
      }
    | {
        readonly request?: undefined;
        readonly write: Attempt<T>;
        readonly method: WriteMethod;
      }
  );

type InlineRefusal = boolean | ((refusal: Error, awaited: boolean) => boolean | "claim");

type WriteShown =
  | {
      readonly presentation: "quiet";
      readonly endsAfterMs?: number;
    }
  | { readonly presentation: Exclude<Presentation, "quiet">; readonly endsAfterMs?: undefined };

interface WriteSpecBase<D, K> {
  readonly kind: WriteKind<D, K>;
  readonly detail: D;
  readonly label: string;
  readonly made?: string;
  readonly inline?: InlineRefusal;
  readonly subject?: string;
  readonly about?: string;
  readonly refreshesUnanswered?: boolean;
  readonly rereads?: QueryKey;
  readonly target?: string;
  readonly issue?: string;
  readonly key?: string;
  readonly file?: File;
  readonly endsWithSession?: boolean;
  readonly keyed?: false;
  readonly stored?: false;
  readonly takesPlaceOf?: number;
  readonly onRow?: (id: number) => void;
  readonly press?: WritePress;
  readonly refused?: () => void;
  readonly unseen?: Unseen;
}

export interface UnsentClaimSpec<D, K>
  extends Pick<WriteSpecBase<D, K>, "detail" | "kind" | "label" | "target"> {
  readonly refusal: ApiError;
  readonly request: WriteRequest;
}

export type WriteOutcome =
  | {
      readonly kind: "landed";
      readonly write: Write;
      readonly answer: unknown;
      readonly readBack?: Promise<void>;
      readonly request?: WriteRequest;
    }
  | {
      readonly kind: "refused";
      readonly write: Write;
      readonly refusal: Error;
      readonly readBack?: Promise<void>;
    }
  | { readonly kind: "discarded"; readonly write: Write };

export type IssueWritePhase = "out" | "landed" | "refused" | "discarded";

export type IssueWriteListener = (
  phase: IssueWritePhase,
  write: Write,
  refreshedAll: boolean
) => void;

export type WriteEnd =
  | { readonly answer: unknown }
  | { readonly refusal: unknown }
  | { readonly letGo: true };

export function openEndingBound(endedAt: number = Date.now()): number {
  return endedAt + ACTION_BOUND_MS;
}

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

const writesOfPresses = new WeakMap<
  NonNullable<WritePress>,
  { out: number; mayHaveMade: boolean }
>();

export function pressFollowsWrite(
  press: WritePress,
  mayHaveLanded?: (refusal: Error) => boolean,
  quiet = false
): (end: WriteEnd) => void {
  const out: (landed: boolean) => void = quiet ? pressWriteOut(press) : pressSaveStarts(press);
  let seen: { out: number; mayHaveMade: boolean } | undefined;
  if (press !== null) {
    seen = writesOfPresses.get(press) ?? { mayHaveMade: false, out: 0 };
    writesOfPresses.set(press, seen);
    seen.out += 1;
  }
  return (end) => {
    const leftOpen = endingLeftOpen(end, mayHaveLanded);
    if (seen !== undefined) {
      seen.out -= 1;
      if ("answer" in end || leftOpen) seen.mayHaveMade = true;
    }
    if (leftOpen) holdHandOff(press);
    out("answer" in end || leftOpen);
  };
}

function pressAtStart(given: WritePress | undefined, quiet = false): WritePress {
  if (given !== undefined) return given;
  return quiet ? pressOfWrite() : pressOfSave();
}

export function pressStillReaders(press: WritePress): boolean {
  if (press === null || !pressLive(press)) return false;
  const seen = writesOfPresses.get(press);
  return seen !== undefined && (seen.out > 0 || seen.mayHaveMade);
}

function issueOfPath(path: string | undefined): string | undefined {
  const match = path === undefined ? null : /^\/api\/v[12]\/issues\/([^/?]+)/u.exec(path);
  return match === null ? undefined : decodeURIComponent(match[1] ?? "");
}

type From = "late" | "sending" | "stopping";

interface Settlement {
  readonly promise: Promise<unknown>;
  readonly resolve: (value: unknown) => void;
  readonly reject: (reason: unknown) => void;
}

interface Turn {
  readonly from: From;
  readonly settled: Settlement;
}

interface Keeping {
  readonly key: string;
  readonly settled: Promise<void>;
}

interface Entry {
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

function picksOf(write: Write): GroupPick[] {
  const picks: GroupPick[] = [
    { id: write.id },
    { key: write.key },
    { pressedKey: write.pressedKey },
    { kind: write.kind },
  ];
  if (write.subject !== undefined) picks.push({ subject: write.subject });
  if (write.target !== undefined) picks.push({ target: write.target });
  if (write.status === "late") picks.push({ late: true });
  const kind = kinds.get(write.kind);
  const destination = kind?.destination?.(write.detail);
  if (destination !== undefined) picks.push({ destination });
  const name = kind?.named?.(write.detail);
  if (name !== undefined) {
    picks.push({ named: name });
    for (let length = 0; length <= name.length; length += 1) {
      picks.push({ under: name.slice(0, length) });
    }
  }
  return picks;
}

export function signedInLogin(client: QueryClient): string | undefined {
  return client.getQueryData<AuthenticatedUser>(["whoami"])?.login;
}

const watchers = new Set<(store: Writes) => void>();

export class Writes {
  readonly #carried = new Map<string, SentRequest>();
  readonly #client: QueryClient;
  readonly #kept: WriteStorage;
  readonly #files: KeptFiles;
  readonly #entries = new Map<number, Entry>();
  readonly #groups = new WriteGroups(picksOf);
  readonly #outcomes = new Set<(outcome: WriteOutcome) => void>();
  readonly #issueWrites = new Map<string, Set<IssueWriteListener>>();
  readonly #signedOut = new Set<(login: string) => void>();
  #ids = 0;
  #joins = 0;
  #resumed = false;
  #lapsed = false;
  #login: string | undefined;
  #firstLogin: string | undefined;
  readonly #signingOut = new Set<string>();
  readonly #signingOutElsewhere = new Map<string, number>();
  #heldMark = 0;
  readonly #unsettledSignOuts = new Map<string, number>();
  #unconfirmedEndAt: number | undefined;

  constructor(
    client: QueryClient,
    kept: WriteStorage = writeStorage(),
    files: KeptFiles = indexedDbFiles()
  ) {
    this.#client = client;
    this.#kept = kept;
    this.#files = files;
    for (const watch of watchers) watch(this);
    for (const kind of kinds.values()) kind.opened?.(client, this);
  }

  readonly rows = (): readonly Write[] => this.#groups.rows();

  readonly pressOf = (id: number): WritePress => this.#entries.get(id)?.madeUnder ?? null;

  readonly requestOf = (id: number): WriteRequest | undefined =>
    this.#entries.get(id)?.request ?? undefined;

  requestUnderKey(id: number, key: string): WriteRequest | undefined {
    const entry = this.#entries.get(id);
    return entry?.write.key === key ? (entry.request ?? undefined) : undefined;
  }

  readonly subscribe = (listener: () => void, picks?: readonly WritePick[]): (() => void) =>
    this.#groups.subscribe(listener, picks);

  picked(pick: WritePick): readonly Write[] {
    return this.#groups.picked(pick);
  }

  readonly onOutcome = (listener: (outcome: WriteOutcome) => void): (() => void) => {
    this.#outcomes.add(listener);
    return () => this.#outcomes.delete(listener);
  };

  readonly onIssueWrite = (issue: string, listener: IssueWriteListener): (() => void) => {
    let listeners = this.#issueWrites.get(issue);
    if (listeners === undefined) {
      listeners = new Set();
      this.#issueWrites.set(issue, listeners);
    }
    listeners.add(listener);
    return () => {
      listeners.delete(listener);
      if (listeners.size === 0 && this.#issueWrites.get(issue) === listeners)
        this.#issueWrites.delete(issue);
    };
  };

  writesOutOf(issue: string): readonly Write[] {
    const out: Write[] = [];
    for (const entry of this.#entries.values()) {
      if (entry.out && entry.write.issue === issue) out.push(entry.write);
    }
    return out;
  }

  readonly onSignedOut = (listener: (login: string) => void): (() => void) => {
    this.#signedOut.add(listener);
    return () => this.#signedOut.delete(listener);
  };

  run<T, D, K>(spec: WriteSpec<T, D, K>): Promise<T | null> {
    const { request } = spec;
    if (spec.target !== undefined && request === undefined && spec.kind.resume === undefined) {
      return Promise.reject(
        new TypeError(
          `${spec.label}: a write on a line is made from its request (WriteSpec.request)`
        )
      );
    }
    if (this.#takesNoWrite()) return Promise.reject(new SendStoppedError());
    const press = Promise.withResolvers<unknown>();
    const login = signedInLogin(this.#client);
    const key = spec.key ?? newSendKey();
    const replaced =
      spec.takesPlaceOf === undefined ? undefined : this.#handOver(spec.takesPlaceOf, key);
    if (spec.endsWithSession === true && login !== undefined) {
      this.#signingOut.add(login);
      this.#holdWritesOf(login);
    }
    const madeUnder = pressAtStart(spec.press, spec.presentation === "quiet");
    const entry: Entry = {
      attempt:
        request === undefined
          ? spec.write
          : (spec.write ?? ((bounds: WriteBounds) => api.send(request, bounds))),
      endsAfterMs: spec.endsAfterMs,
      endsWithSession: spec.endsWithSession ?? false,
      expiry: undefined,
      file: spec.file,
      follows: pressFollowsWrite(madeUnder, spec.kind.mayHaveLanded, spec.presentation === "quiet"),
      held: false,
      inline: spec.inline ?? false,
      keeping: undefined,
      madeUnder,
      out: false,
      outdated: false,
      press,
      refreshesUnanswered: spec.refreshesUnanswered,
      refused: spec.refused,
      rereads: spec.rereads,
      replaces: replaced?.keys ?? [],
      request: request ?? null,
      stop: new AbortController(),
      stored: spec.stored,
      takenUpFrom: undefined,
      turn: undefined,
      unkept: false,
      write: {
        about: spec.about,
        detail: spec.detail,
        firstPressedAt: replaced?.firstPressedAt,
        id: this.#nextId(),
        issue: spec.issue ?? issueOfPath(request?.path),
        joined: this.#nextJoin(),
        key,
        keyed:
          spec.keyed ??
          (request === undefined ? alwaysUnderKey(spec.method) : goesUnderKey(request)),
        kind: spec.kind.name,
        label: spec.label,
        login,
        made: spec.made ?? DEFAULT_MADE,
        presentation: spec.presentation,
        pressedAt: Date.now(),
        pressedKey: key,
        resumed: false,
        retried: false,
        sent: false,
        signingOutElsewhere: login !== undefined && this.#signingOutElsewhere.has(login),
        status: "queued",
        stored: false,
        subject: spec.subject,
        target: spec.target,
        unseen: spec.unseen,
        uploaded: undefined,
      },
    };
    if (spec.file !== undefined && login !== undefined) {
      this.#keepFile(entry, key, login, spec.file, () => this.#update(entry, entry.write));
    }
    spec.onRow?.(entry.write.id);
    this.#join(entry, "sending");
    return press.promise as Promise<T | null>;
  }

  stop(id: number): boolean {
    const entry = this.#entries.get(id);
    if (entry?.write.status !== "late" || entry.write.stopping) return false;
    entry.stop.abort();
    this.#update(entry, { ...baseOf(entry.write), status: "late", stopping: true });
    return true;
  }

  retry(id: number, press?: WritePress): void {
    this.#pressAgain(id, press, false);
  }

  awaitRetry<T>(id: number, press?: WritePress): Promise<T | null> | undefined {
    const entry = this.#entries.get(id);
    if (entry === undefined || entry.write.status === "made") return undefined;
    if (entry.write.status === "refused") {
      const { refusal } = entry.write;
      if (this.retryRefusal(id) !== null) return Promise.reject(refusal);
      if (!retriesUnderItsKey(refusal) || entry.outdated || entry.keeping !== undefined) {
        return undefined;
      }
    }
    entry.press ??= Promise.withResolvers<unknown>();
    this.retry(id, press);
    return entry.press.promise as Promise<T | null>;
  }

  pressAnew(id: number, press?: WritePress): void {
    this.#pressAgain(id, press, true);
  }

  retryRefusal(id: number): string | null {
    const write = this.#entries.get(id)?.write;
    return write === undefined
      ? null
      : (kinds.get(write.kind)?.retryRefusal?.(this.#client, write) ?? null);
  }

  #pressAgain(id: number, press: WritePress | undefined, anew: boolean): void {
    const pressed = pressAtStart(press);
    const entry = this.#entries.get(id);
    if (entry?.write.status !== "refused" || entry.keeping !== undefined) return;
    if (isConflict(entry.write.refusal)) return;
    if (this.retryRefusal(id) !== null) return;
    if (entry.outdated) {
      this.#remove(entry);
      return;
    }
    const old = entry.write.key;
    const { refusal } = entry.write;
    if (!anew && retriesUnderItsKey(refusal)) {
      this.#retryUnder(entry, old, entry.write.sent, pressed);
      return;
    }
    const key = newSendKey();
    entry.write = { ...entry.write, unseen: unseenUnderANewKey(refusal) };
    const { file } = entry;
    const { login } = entry.write;
    if (file !== undefined && login !== undefined) {
      this.#keepFile(entry, key, login, file, () => {
        this.#kept.forget(old);
        void this.#files.delete(old);
        this.#retryUnder(entry, key, false, pressed);
      });
      return;
    }
    this.#kept.forget(old);
    this.#retryUnder(entry, key, false, pressed);
  }

  #retryUnder(entry: Entry, key: string, sent: boolean, press: WritePress): void {
    entry.stop = new AbortController();
    entry.madeUnder = press;
    entry.follows = pressFollowsWrite(press, kinds.get(entry.write.kind)?.mayHaveLanded);
    entry.write = {
      ...baseOf(entry.write),
      firstPressedAt: firstPress(entry.write),
      joined: this.#nextJoin(),
      key,
      pressedAt: Date.now(),
      pressedKey: key === entry.write.key ? entry.write.pressedKey : key,
      retried: false,
      sent,
      status: "queued",
      uploaded: undefined,
    };
    this.#join(entry, "sending");
  }

  #keepFile(entry: Entry, key: string, login: string, file: File, landed: () => void): void {
    const answered = (kept: boolean) => {
      if (entry.keeping !== keeping) return;
      entry.keeping = undefined;
      entry.unkept = !kept;
      if (this.#entries.get(entry.write.id) === entry) landed();
    };
    const keeping: Keeping = {
      key,
      settled: this.#files.put(key, login, file).then(answered, () => answered(false)),
    };
    entry.keeping = keeping;
  }

  discard(id: number): boolean {
    const entry = this.#entries.get(id);
    if (entry === undefined) return false;
    const waiting = entry.write.status === "queued" && !entry.write.sent;
    if (entry.write.status !== "refused" && !waiting) return false;
    const discarded = new WriteDiscardedError();
    this.#ended(entry, { refusal: discarded });
    entry.press?.reject(discarded);
    entry.press = undefined;
    entry.turn?.settled.reject(discarded);
    entry.turn = undefined;
    this.#remove(entry);
    kinds.get(entry.write.kind)?.undone?.(this.#client, entry.write);
    this.#emit({ kind: "discarded", write: entry.write });
    this.#settleOut(entry, "discarded");
    this.#advance(entry.write.target);
    this.#signOutEnded(entry);
    return true;
  }

  once(id: number, act: OnceAct): boolean {
    const entry = this.#entries.get(id);
    if (entry === undefined || entry.write.done?.includes(act) === true) return false;
    this.#update(entry, { ...entry.write, done: [...(entry.write.done ?? []), act] });
    return true;
  }

  refusedWith(refusal: unknown): RefusedWrite | undefined {
    for (const { write } of this.#entries.values()) {
      if (write.status === "refused" && write.refusal === refusal) return write;
    }
    return undefined;
  }

  supersede(id: number): boolean {
    const entry = this.#entries.get(id);
    if (entry?.write.status !== "refused") return false;
    this.#remove(entry);
    return true;
  }

  #handOver(
    id: number,
    key: string
  ): { readonly firstPressedAt: number; readonly keys: readonly string[] } | undefined {
    const entry = this.#entries.get(id);
    if (entry?.write.status !== "refused") return undefined;
    clearTimeout(entry.expiry);
    this.#entries.delete(id);
    if (entry.file !== undefined) void this.#files.delete(entry.write.key);
    this.#publish([entry]);
    const kept = [entry.write.key, entry.takenUpFrom?.key, ...entry.replaces];
    return {
      firstPressedAt: firstPress(entry.write),
      keys: kept.filter((name): name is string => name !== undefined && name !== key),
    };
  }

  claim(id: number): boolean {
    const entry = this.#entries.get(id);
    if (entry?.write.status !== "refused" || entry.write.claimed) return false;
    if (!isConflict(entry.write.refusal)) return false;
    this.#show(entry, { ...entry.write, claimed: true });
    return true;
  }

  claimUnsent<D, K>(spec: UnsentClaimSpec<D, K>): number {
    const { refusal, request } = spec;
    if (!isConflict(refusal)) {
      throw new TypeError(
        `${spec.label}: an unsent claim stands for a conflict (UnsentClaimSpec.refusal)`
      );
    }
    if (this.#takesNoWrite()) return this.#nextId();
    const login = signedInLogin(this.#client);
    const key = newSendKey();
    const entry: Entry = {
      attempt: (bounds) => api.send(request, bounds),
      endsWithSession: false,
      expiry: undefined,
      file: undefined,
      follows: undefined,
      madeUnder: null,
      held: false,
      inline: false,
      keeping: undefined,
      out: false,
      outdated: false,
      press: undefined,
      replaces: [],
      request,
      stop: new AbortController(),
      takenUpFrom: undefined,
      turn: undefined,
      unkept: false,
      write: {
        claimed: true,
        detail: spec.detail,
        id: this.#nextId(),
        issue: issueOfPath(request.path),
        joined: this.#nextJoin(),
        key,
        keyed: goesUnderKey(request),
        kind: spec.kind.name,
        label: spec.label,
        login,
        made: DEFAULT_MADE,
        presentation: "indicator",
        pressedAt: Date.now(),
        pressedKey: key,
        refusal,
        resumed: false,
        retried: false,
        sent: false,
        signingOutElsewhere: login !== undefined && this.#signingOutElsewhere.has(login),
        status: "refused",
        stored: false,
        subject: undefined,
        target: spec.target,
        unseen: undefined,
        uploaded: undefined,
      },
    };
    this.#entries.set(entry.write.id, entry);
    this.#update(entry, entry.write);
    return entry.write.id;
  }

  unclaim(id: number): void {
    const entry = this.#entries.get(id);
    if (entry?.write.status !== "refused" || !entry.write.claimed) return;
    this.#show(entry, { ...entry.write, claimed: false });
    this.#supersedeUnsent("unclaimed");
  }

  releaseComposer<D, K>(id: number, kind: WriteKind<D, K>, detail: D): void {
    const entry = this.#entries.get(id);
    const write = entry === undefined ? undefined : ofKind(entry.write, kind);
    if (entry === undefined || write?.presentation !== "composer" || write.status === "made")
      return;
    const presentation = kind.recoverInIndicator?.(detail) === true ? "indicator" : "composer";
    const released: Write<D> = { ...write, detail, presentation };
    this.#update(entry, released.status === "refused" ? { ...released, claimed: false } : released);
  }

  settle(id: number): boolean {
    const entry = this.#entries.get(id);
    if (entry?.write.status !== "refused" || !entry.write.claimed) return false;
    this.#remove(entry);
    return true;
  }

  letGo(id: number): void {
    const entry = this.#entries.get(id);
    if (entry?.write.status === "made") this.#remove(entry);
  }

  amend<D, K>(id: number, kind: WriteKind<D, K>, change: (detail: D) => D): void {
    const entry = this.#entries.get(id);
    const write = entry === undefined ? undefined : ofKind(entry.write, kind);
    if (entry === undefined || write?.status !== "refused") return;
    this.#update(entry, { ...write, detail: change(write.detail) });
  }

  takenOver(): boolean {
    const first = this.#firstLogin;
    if (first === undefined) return false;
    return [this.#login, signedInLogin(this.#client)].some(
      (login) => login !== undefined && login !== first
    );
  }

  #takesNoWrite(): boolean {
    if (this.takenOver()) return true;
    return this.#firstLogin !== undefined && signedInLogin(this.#client) === undefined;
  }

  signedIn(login: string | undefined, confirmed = true): void {
    const before = this.#login;
    const changed = login !== before;
    const endedAt = this.#unconfirmedEndAt ?? Date.now();
    this.#unconfirmedEndAt = confirmed ? undefined : endedAt;
    if (changed) this.#signingOut.clear();
    if (confirmed) this.#login = login;
    this.#firstLogin ??= login;
    if (login === undefined) {
      this.#lapsed = true;
      const unsettledUntil = before === undefined ? undefined : this.#unsettledSignOuts.get(before);
      if (confirmed) this.#unsettledSignOuts.clear();
      const landed =
        confirmed &&
        before !== undefined &&
        (this.#signingOutElsewhere.has(before) ||
          (unsettledUntil !== undefined && endedAt <= unsettledUntil));
      if (landed) this.dropLogin(before);
      if (changed) this.#resetKinds();
      for (const entry of [...this.#entries.values()]) this.#hold(entry);
      return;
    }
    if (changed) this.#unsettledSignOuts.clear();
    this.#lapsed = false;
    this.#takeWritesOf((of) => of !== login);
    if (changed) this.#resetKinds();
    void this.#files.keepOnly(login);
    this.#advanceEvery();
  }

  clear(): void {
    this.#take([...this.#entries.values()]);
    this.#signingOut.clear();
    this.#resetKinds();
    void this.#files.keepOnly(undefined);
    this.#kept.clear();
  }

  signedOut(login: string): void {
    this.clear();
    for (const listener of this.#signedOut) listener(login);
  }

  dropLogin(login: string): void {
    this.#signingOut.delete(login);
    this.#signingOutElsewhere.delete(login);
    this.#dropWritesOf(login);
    for (const listener of this.#signedOut) listener(login);
  }

  holdFor(login: string): void {
    this.#heldMark += 1;
    this.#signingOutElsewhere.set(login, this.#heldMark);
    this.#holdWritesOf(login);
    this.#markHeld();
  }

  heldSignOut(login: string): number | undefined {
    return this.#signingOutElsewhere.get(login);
  }

  release(login: string, held?: number): void {
    const mark = this.#signingOutElsewhere.get(login);
    if (mark === undefined || (held !== undefined && mark !== held)) return;
    this.#signingOutElsewhere.delete(login);
    this.#markHeld();
    this.#advanceEvery();
  }

  releaseUnsettled(login: string, held?: number): void {
    const mark = this.#signingOutElsewhere.get(login);
    if (mark === undefined || (held !== undefined && mark !== held)) return;
    this.#unsettledSignOuts.set(login, Date.now() + KEYED_SEND_ATTEMPT_MS);
    this.release(login, held);
  }

  #holdWritesOf(login: string): void {
    for (const entry of this.#entries.values()) {
      if (entry.write.login === login && !entry.endsWithSession) this.#hold(entry);
    }
  }

  #markHeld(): void {
    const changed: Entry[] = [];
    for (const entry of this.#entries.values()) {
      const { login } = entry.write;
      const held = login !== undefined && this.#signingOutElsewhere.has(login);
      if (entry.write.signingOutElsewhere === held) continue;
      entry.write = { ...entry.write, signingOutElsewhere: held };
      changed.push(entry);
    }
    if (changed.length > 0) this.#publish(changed);
  }

  #advanceEvery(): void {
    const targets = new Set([...this.#entries.values()].map((entry) => entry.write.target));
    for (const target of targets) this.#advance(target);
  }

  leavingToSignIn(): void {
    this.#kept.letLeave();
  }

  #resetKinds(): void {
    for (const kind of kinds.values()) kind.reset?.();
  }

  resume(login: string): void {
    if (this.#resumed) return;
    this.#resumed = true;
    const now = Date.now();
    const held = new Set([...this.#entries.values()].map((entry) => entry.write.key));
    for (const loaded of this.#kept.load(login)) {
      if (held.has(loaded.key)) continue;
      const kept = adoptedByItsKind(loaded);
      if (kept.carried !== null) {
        this.#carried.set(kept.key, { method: kept.carried, path: kept.request?.path ?? "" });
      }
      const kind = kinds.get(kept.kind);
      if (kind === undefined || !kind.kept(kept.detail)) {
        this.#kept.forget(kept.key);
        continue;
      }
      const detail = kind.restore === undefined ? kept.detail : kind.restore(kept.detail);
      if (kept.request !== null && "form" in kept.request) {
        void this.#files.get(kept.key).then((file) => this.#resume(kept, kind, detail, now, file));
      } else {
        this.#resume(kept, kind, detail, now, undefined);
      }
    }
    this.#supersedeUnsent("all");
    void this.#files.keepOnly(login);
  }

  #resume(kept: KeptWrite, kind: AnyKind, detail: unknown, now: number, file?: File): void {
    const request = kept.request === null ? null : (requestFrom(kept.request, file) ?? null);
    let attempt: Attempt<unknown> | undefined;
    if (kind.resume !== undefined) attempt = kind.resume(detail, request);
    else if (request !== null) attempt = (bounds) => api.send(request, bounds);
    const refused =
      kept.state.status === "refused" &&
      kind.refusalOfAnotherBuild?.(detail, kept.state.refusal) !== true
        ? kept.state.refusal
        : undefined;
    const out = refused === undefined;
    const checks = kind.checksOnTakeUp?.(detail) === true;
    const onItsOwn = checks || (out && resumesOnItsOwn(kept.pressedAt, now));
    if (
      attempt === undefined ||
      this.takenOver() ||
      !this.#kept.holds(kept.key) ||
      (this.#login !== undefined && this.#login !== kept.login) ||
      (kept.presentation === "quiet" && !onItsOwn)
    ) {
      this.#kept.forget(kept.key);
      if (file !== undefined) void this.#files.delete(kept.key);
      return;
    }
    const key = checks ? newSendKey() : kept.key;
    const entry: Entry = {
      attempt,
      endsWithSession: false,
      expiry: undefined,
      file,
      follows: undefined,
      madeUnder: null,
      held: false,
      inline: false,
      keeping: undefined,
      out: false,
      outdated: false,
      press: undefined,
      request: checks ? null : request,
      stop: new AbortController(),
      replaces: [],
      takenUpFrom: checks ? { detail, key: kept.key } : undefined,
      turn: undefined,
      unkept: false,
      write: {
        about: kept.about,
        detail,
        done: kept.done,
        firstPressedAt: kept.firstPressedAt,
        id: this.#nextId(),
        issue: kept.issue ?? issueOfPath(request?.path),
        joined: this.#nextJoin(),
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
        pressedKey: key,
        resumed: true,
        retried: false,
        sent: checks ? false : kept.sent,
        signingOutElsewhere: this.#signingOutElsewhere.has(kept.login),
        status: "queued",
        stored: false,
        subject: kept.subject,
        target: kept.target ?? undefined,
        unseen: kept.unseen,
        uploaded: undefined,
      },
    };
    if (onItsOwn) {
      this.#join(entry, checks ? "sending" : resumedFrom(kept.state));
      return;
    }
    const refusal = refusalFrom(
      refused ?? { kind: "interrupted" },
      kept.key,
      this.#carried.get(kept.key) ?? null,
      now,
      entry.write.unseen,
      kept.keyed ? kept.request : null
    );
    const write: Write = { ...entry.write, claimed: false, refusal, status: "refused" };
    this.#entries.set(entry.write.id, entry);
    this.#update(entry, { ...write, claimed: this.#claimed(write, refusal) });
  }

  #join(entry: Entry, from: From): void {
    this.#entries.set(entry.write.id, entry);
    this.#goOut(entry);
    const settled = Promise.withResolvers<unknown>();
    settled.promise.catch(() => {});
    entry.turn = { from, settled };
    if (entry.write.presentation === "quiet" && entry.expiry === undefined) {
      const { endsAfterMs } = entry;
      const left = entry.write.pressedAt + (endsAfterMs ?? KEPT_SEND_RESUME_MS) - Date.now();
      entry.expiry = setTimeout(
        () => {
          const ended = endsAfterMs === undefined ? undefined : new WriteBoundError(endsAfterMs);
          for (const target of this.#take([entry], ended)) this.#advance(target);
        },
        Math.max(0, left)
      );
    }
    this.#update(entry, entry.write);
    kinds
      .get(entry.write.kind)
      ?.started?.(this.#client, entry.write, settled.promise, from !== "sending");
    this.#advance(entry.write.target);
  }

  #advance(target: string | undefined): void {
    if (this.#lapsed) return;
    const line = [...this.#entries.values()]
      .filter((entry) => entry.write.target === target)
      .sort((a, b) => a.write.joined - b.write.joined);
    for (const entry of line) {
      const { status } = entry.write;
      if (status === "queued") {
        if (this.#starts(entry)) this.#start(entry);
        if (target !== undefined) return;
      } else if (target !== undefined && (status === "sending" || status === "late")) {
        return;
      }
    }
  }

  #starts(entry: Entry): boolean {
    if (this.#lapsed) return false;
    const { login } = entry.write;
    return (
      entry.endsWithSession ||
      login === undefined ||
      !(this.#signingOut.has(login) || this.#signingOutElsewhere.has(login))
    );
  }

  #start(entry: Entry): void {
    const { turn } = entry;
    if (turn === undefined) return;
    entry.turn = undefined;
    const { stop } = entry;
    if (turn.from === "stopping") stop.abort();
    this.#update(
      entry,
      turn.from === "sending"
        ? { ...baseOf(entry.write), status: "sending" }
        : { ...baseOf(entry.write), status: "late", stopping: turn.from === "stopping" }
    );
    const current = () => this.#entries.get(entry.write.id) === entry && entry.stop === stop;
    const { keeping } = entry;
    if (keeping === undefined) {
      this.#send(entry, turn, stop, current);
      return;
    }
    void keeping.settled.then(() => {
      if (!current()) {
        turn.settled.reject(new SendStoppedError());
        return;
      }
      if (!this.#starts(entry)) {
        entry.held = false;
        turn.settled.reject(new SendStoppedError());
        this.#rejoin(entry);
        return;
      }
      this.#send(entry, turn, stop, current);
    });
  }

  #send(entry: Entry, turn: Turn, stop: AbortController, current: () => boolean): void {
    const deadline =
      turn.from === "sending"
        ? setTimeout(() => {
            if (current() && entry.write.status === "sending") {
              this.#update(entry, { ...baseOf(entry.write), status: "late", stopping: false });
            }
          }, SEND_DEADLINE_MS)
        : undefined;
    const alreadyDone = kinds.get(entry.write.kind)?.alreadyDone;
    const attempt: Attempt<unknown> = (bounds) => {
      if (this.retryRefusal(entry.write.id) !== null) {
        const { resumed, sent } = entry.write;
        return Promise.reject(
          resumed && !sent ? new SendInterruptedError() : new SendStoppedError()
        );
      }
      return alreadyDone === undefined
        ? entry.attempt(bounds)
        : removedEvenIfGone(entry.attempt(bounds), alreadyDone);
    };
    const decided = (): Promise<void> =>
      writeUnderKey(attempt, entry.write.key, {
        carried: this.#carried.get(entry.write.key) ?? null,
        login: entry.write.login,
        leftOpen: (unseen) => {
          if (current()) this.#update(entry, { ...entry.write, unseen });
        },
        planned: entry.request ?? undefined,
        sent: (request) => {
          const { method, path } = request;
          this.#carried.set(entry.write.key, { method, path });
          if (!current()) return;
          entry.request = request;
          const issue = entry.write.issue ?? issueOfPath(request.path);
          const keyed = goesUnderKey(request);
          const { write } = entry;
          const told = write.sent && issue === write.issue && keyed === write.keyed;
          this.#update(entry, told ? write : { ...write, issue, keyed, sent: true });
          this.#goOut(entry);
        },
        uploading: (loaded, total) => {
          if (!current() || total <= 0) return;
          const uploaded = Math.min(100, Math.floor((loaded * 100) / total));
          if (uploaded !== entry.write.uploaded) this.#show(entry, { ...entry.write, uploaded });
        },
        failed: () => {
          if (current() && (!entry.write.retried || entry.write.uploaded !== undefined)) {
            this.#show(entry, { ...entry.write, retried: true, uploaded: undefined });
          }
        },
        refused: () => {
          this.#carried.delete(entry.write.key);
          if (current()) this.#update(entry, entry.write);
        },
        signal: stop.signal,
        unseen: entry.write.unseen,
        unauthorized: async () => {
          await askSignInAgain(this.#client);
          const state = this.#client.getQueryState<AuthenticatedUser>(["whoami"]);
          return (
            state?.status === "success" &&
            !state.isInvalidated &&
            state.data?.login === entry.write.login
          );
        },
      }).then(
        (answer) => {
          entry.held = false;
          if (current()) this.#landed(entry, answer);
          turn.settled.resolve(answer);
        },
        (error: unknown) => {
          let refusal = error instanceof Error ? error : new Error(String(error));
          const held = entry.held;
          entry.held = false;
          if (current()) {
            const fellBack = this.#fallBack(entry, refusal);
            if (fellBack && !held) {
              if (!stop.signal.aborted) return decided();
              refusal = endingOf(new SendStoppedError(), entry.write.unseen, entry.request);
            }
            if (held && (fellBack || retriesUnderItsKey(refusal))) this.#rejoin(entry);
            else {
              if (refusal instanceof SendStoppedError && refusal.cause instanceof ApiError) {
                refusal = refusal.cause;
              }
              this.#refused(entry, refusal);
            }
          }
          turn.settled.reject(refusal);
        }
      );
    void decided().finally(() => clearTimeout(deadline));
  }

  #fallBack(entry: Entry, refusal: Error): boolean {
    const made = kinds.get(entry.write.kind)?.fallback?.(entry.write.detail, refusal);
    if (made === undefined) return false;
    const { detail, request } = made;
    this.#kept.forget(entry.write.key);
    entry.attempt = (bounds) => api.send(request, bounds);
    entry.request = request;
    const key = newSendKey();
    const unseen = unseenUnderANewKey(refusal);
    this.#update(entry, { ...entry.write, detail, key, retried: false, sent: false, unseen });
    return true;
  }

  #hold(entry: Entry): void {
    if (entry.endsWithSession) {
      entry.stop.abort();
      const { press, turn } = entry;
      entry.press = undefined;
      entry.turn = undefined;
      this.#remove(entry);
      this.#ended(entry, { answer: null });
      press?.resolve(null);
      turn?.settled.resolve(null);
      this.#emit({ answer: null, kind: "landed", write: entry.write });
      this.#settleOut(entry, "landed");
      return;
    }
    const { write } = entry;
    if (write.status === "sending" || (write.status === "late" && !write.stopping)) {
      entry.held = true;
      entry.stop.abort();
    }
  }

  #rejoin(entry: Entry): void {
    const late = entry.write.status === "late";
    entry.stop = new AbortController();
    entry.write = { ...baseOf(entry.write), status: "queued" };
    this.#join(entry, late ? "late" : "sending");
  }

  #landed(entry: Entry, answer: unknown): void {
    this.#ended(entry, { answer });
    const kind = kinds.get(entry.write.kind);
    const awaited = entry.press !== undefined;
    const press = entry.write.presentation === "quiet" ? null : entry.madeUnder;
    entry.press?.resolve(answer);
    entry.press = undefined;
    if (kind?.keepsMade === true && answer !== null) {
      clearTimeout(entry.expiry);
      this.#forget(entry);
      this.#update(entry, { ...baseOf(entry.write), answer, status: "made" });
    } else {
      this.#remove(entry);
    }
    this.#outdate(entry.write);
    const refreshedAll =
      kind?.landed === undefined && (!awaited || (answer === null && !entry.refreshesUnanswered));
    const readBack = pressThroughReads(
      this.#client,
      press,
      () =>
        kind?.landed?.(this.#client, entry.write, answer, awaited) ??
        this.#reread(refreshedAll ? undefined : entry.rereads)
    );
    const landed = { answer, kind: "landed", write: entry.write } as const;
    const request = entry.request === null ? {} : { request: entry.request };
    this.#emit(
      readBack === undefined ? { ...landed, ...request } : { ...landed, ...request, readBack }
    );
    if (refreshedAll) {
      void pressThroughReads(this.#client, press, () => this.#client.invalidateQueries());
    }
    this.#settleOut(entry, "landed", refreshedAll);
    this.#advance(entry.write.target);
  }

  #reread(queryKey: QueryKey | undefined): Promise<void> | undefined {
    return queryKey === undefined ? undefined : invalidateWaitingForPaused(this.#client, queryKey);
  }

  #refused(entry: Entry, refusal: Error): void {
    this.#ended(entry, { refusal });
    const press = entry.press;
    press?.reject(refusal);
    entry.press = undefined;
    if (!retriesUnderItsKey(refusal)) entry.refused?.();
    if (
      refusal instanceof ApiError &&
      refusal.status === 409 &&
      refusal.code === DISPATCH_LOGIN_CHANGED
    ) {
      this.#dropWritesOf(entry.write.login);
      void askAfterSignInNews(this.#client);
      return;
    }
    const awaited = press !== undefined;
    const inline =
      typeof entry.inline === "function" ? entry.inline(refusal, awaited) : awaited && entry.inline;
    const stays = inline !== true && entry.write.presentation !== "quiet";
    const unseen = endedWithoutVerdict(refusal) ? entry.write.unseen : undefined;
    const done = entry.write.done?.filter((act) => act !== FOR_ITS_REFUSAL);
    entry.write = { ...entry.write, done, unseen };
    const refused: Write = { ...baseOf(entry.write), claimed: false, refusal, status: "refused" };
    const claimed = stays && ((inline === "claim" && awaited) || this.#claimed(refused, refusal));
    const write = claimed ? { ...refused, claimed } : refused;
    if (stays) this.#update(entry, write);
    else this.#remove(entry);
    if (stays && isConflict(refusal)) this.#supersedeUnsent("all");
    const kind = kinds.get(write.kind);
    const undone = () => {
      kind?.undone?.(this.#client, write);
      kind?.refused?.(this.#client, write);
      return this.#reread(entry.rereads);
    };
    const readBack = endingLeftOpen({ refusal }, kind?.mayHaveLanded)
      ? pressThroughReads(this.#client, entry.madeUnder, undone)
      : undone();
    this.#emit({
      kind: "refused",
      refusal,
      write,
      ...(readBack === undefined ? {} : { readBack }),
    });
    this.#settleOut(entry, "refused");
    this.#advance(write.target);
    this.#signOutEnded(entry);
  }

  #signOutEnded({ endsWithSession, write }: Entry): void {
    if (endsWithSession && write.login !== undefined && this.#signingOut.delete(write.login)) {
      this.#advanceEvery();
    }
  }

  #claimed(write: Write, refusal: Error): boolean {
    if (!isConflict(refusal)) return false;
    return kinds.get(write.kind)?.claims?.(this.#client, write, refusal) === true;
  }

  #supersedeUnsent(which: "all" | "unclaimed"): void {
    const conflicts = [...this.#entries.values()].filter(
      ({ write }) => write.status === "refused" && isConflict(write.refusal)
    );
    for (const entry of conflicts) {
      const unsent = entry.write;
      const supersedes = kinds.get(unsent.kind)?.supersedes;
      if (unsent.status !== "refused" || unsent.sent || supersedes === undefined) continue;
      if (which === "unclaimed" && unsent.claimed) continue;
      const carried = conflicts.some(
        ({ write }) => write.sent && write.kind === unsent.kind && supersedes(write, unsent)
      );
      if (carried) this.#remove(entry);
    }
  }

  #outdate(landed: Write): void {
    const outdates = kinds.get(landed.kind)?.outdates;
    if (outdates === undefined) return;
    const reached = new Set<number>();
    const carriers = [landed];
    for (let carrier = carriers.pop(); carrier !== undefined; carrier = carriers.pop()) {
      for (const entry of this.#entries.values()) {
        const { write } = entry;
        if (reached.has(write.id) || write.kind !== carrier.kind) continue;
        if (write.status !== "refused" || !outdates(carrier, write)) continue;
        reached.add(write.id);
        carriers.push(write);
        if (entry.outdated || isConflict(write.refusal)) continue;
        if (!endedWithoutVerdict(write.refusal)) continue;
        entry.outdated = true;
        this.#forget(entry);
        this.#show(entry, { ...write, stored: false });
      }
    }
  }

  #dropWritesOf(login: string | undefined): void {
    for (const target of this.#takeWritesOf((of) => of === login)) this.#advance(target);
  }

  #takeWritesOf(gone: (login: string | undefined) => boolean): Set<string | undefined> {
    const entries = [...this.#entries.values()].filter((entry) => gone(entry.write.login));
    const targets = this.#take(entries);
    this.#kept.forgetWritesOf(gone);
    return targets;
  }

  #take(entries: readonly Entry[], ended?: Error): Set<string | undefined> {
    const taken = entries.filter((entry) => this.#entries.get(entry.write.id) === entry);
    for (const entry of taken) this.#entries.delete(entry.write.id);
    for (const entry of taken) {
      clearTimeout(entry.expiry);
      entry.stop.abort();
      this.#ended(entry, { letGo: true });
      entry.press?.reject(ended ?? new SendStoppedError());
      entry.press = undefined;
      entry.turn?.settled.reject(ended ?? new SendStoppedError());
      entry.turn = undefined;
      this.#forget(entry);
      kinds.get(entry.write.kind)?.undone?.(this.#client, entry.write);
      endNamedWrite(entry.write.pressedKey);
      this.#settleOut(entry, "discarded");
    }
    if (taken.length > 0) this.#publish(taken);
    return new Set(taken.map((entry) => entry.write.target));
  }

  #remove(entry: Entry): void {
    clearTimeout(entry.expiry);
    if (this.#entries.get(entry.write.id) !== entry) return;
    this.#entries.delete(entry.write.id);
    this.#forget(entry);
    this.#publish([entry]);
  }

  #forget(entry: Entry): void {
    this.#kept.forget(entry.write.key);
    if (entry.takenUpFrom !== undefined) this.#kept.forget(entry.takenUpFrom.key);
    for (const name of entry.replaces) this.#kept.forget(name);
    if (entry.file !== undefined) void this.#files.delete(entry.write.key);
    const { keeping } = entry;
    if (keeping !== undefined && keeping.key !== entry.write.key) {
      void this.#files.delete(keeping.key);
    }
  }

  #update(entry: Entry, write: Write): void {
    entry.write = write;
    if (this.#entries.get(write.id) !== entry) return;
    this.#keep(entry);
    this.#publish([entry]);
  }

  #keep(entry: Entry): void {
    const { takenUpFrom, write } = entry;
    const state = keptState(write);
    if (write.login === undefined || state === undefined || entry.outdated) return;
    const standsFor = takenUpFrom !== undefined && takenUpFrom.detail === write.detail;
    if (entry.stored === false || entry.unkept || entry.keeping?.key === write.key || standsFor) {
      this.#kept.keepNothing({ key: write.key, presentation: write.presentation, state });
      if (write.stored !== standsFor) entry.write = { ...write, stored: standsFor };
      return;
    }
    const kind = kinds.get(write.kind);
    const row: KeptWrite = {
      carried: this.#carried.get(write.key)?.method ?? null,
      detail: kind?.keep === undefined ? write.detail : kind.keep(write.detail),
      ...(write.about === undefined ? {} : { about: write.about }),
      ...(write.done === undefined ? {} : { done: write.done }),
      issue: write.issue ?? null,
      key: write.key,
      keyed: write.keyed,
      kind: write.kind,
      label: write.label,
      login: write.login,
      made: write.made,
      presentation:
        write.presentation === "composer" && kind?.keptInIndicator?.(write.detail) === true
          ? "indicator"
          : write.presentation,
      ...(write.firstPressedAt === undefined ? {} : { firstPressedAt: write.firstPressedAt }),
      pressedAt: write.pressedAt,
      request: entry.request === null ? null : keptRequest(entry.request),
      sent: write.sent,
      state,
      ...(write.subject === undefined ? {} : { subject: write.subject }),
      target: write.target ?? null,
      ...(write.unseen === undefined ? {} : { unseen: write.unseen }),
    };
    const kept = this.#kept.keep(kind?.storedAs?.(row) ?? row);
    const stored = kept && (entry.request !== null || kind?.resume !== undefined);
    if (write.stored !== stored) entry.write = { ...write, stored };
    if (!kept) return;
    const replaced =
      takenUpFrom === undefined ? entry.replaces : [takenUpFrom.key, ...entry.replaces];
    entry.takenUpFrom = undefined;
    entry.replaces = [];
    for (const name of replaced) this.#kept.forget(name);
  }

  #show(entry: Entry, write: Write): void {
    entry.write = write;
    if (this.#entries.get(write.id) === entry) this.#publish([entry]);
  }

  #publish(changed: readonly Entry[]): void {
    this.#groups.publish(
      changed.map((entry): readonly [number, Write | undefined] => [
        entry.write.id,
        this.#entries.get(entry.write.id) === entry ? entry.write : undefined,
      ])
    );
  }

  #ended(entry: Entry, end: WriteEnd): void {
    const { follows } = entry;
    entry.follows = undefined;
    follows?.(end);
  }

  #emit(outcome: WriteOutcome): void {
    endNamedWrite(outcome.write.pressedKey);
    for (const listener of this.#outcomes) listener(outcome);
  }

  #goOut(entry: Entry): void {
    const { issue } = entry.write;
    if (entry.out || issue === undefined) return;
    entry.out = true;
    for (const listener of this.#issueWrites.get(issue) ?? []) listener("out", entry.write, false);
  }

  #settleOut(entry: Entry, phase: Exclude<IssueWritePhase, "out">, refreshedAll = false): void {
    const { issue } = entry.write;
    if (!entry.out || issue === undefined) return;
    entry.out = false;
    for (const listener of this.#issueWrites.get(issue) ?? []) {
      listener(phase, entry.write, refreshedAll);
    }
  }

  #nextId(): number {
    this.#ids += 1;
    return this.#ids;
  }

  #nextJoin(): number {
    this.#joins += 1;
    return this.#joins;
  }
}

function resumedFrom(state: KeptState): From {
  if (state.status === "late") return state.stopping ? "stopping" : "late";
  return "sending";
}

function keptState(write: Write): KeptState | undefined {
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

const stores = new WeakMap<QueryClient, Writes>();

export function writesOf(client: QueryClient): Writes {
  let store = stores.get(client);
  if (store === undefined) {
    store = new Writes(client);
    stores.set(client, store);
  }
  return store;
}

export function watchWriteStores(watch: (store: Writes) => void): void {
  watchers.add(watch);
}

export function useWrites(): Writes {
  return writesOf(useQueryClient());
}

export function useWriteSelection<R>(
  key: string,
  picks: readonly WritePick[],
  select: (rows: readonly Write[]) => R
): R {
  const store = useWrites();
  const picked = hashKey(picks);
  const subscribe = useCallback(
    (listener: () => void) => store.subscribe(listener, JSON.parse(picked) as WritePick[]),
    [picked, store]
  );
  const last = useRef<{
    readonly key: string;
    readonly picked: string;
    readonly groups: readonly (readonly Write[])[];
    readonly value: R;
  }>(undefined);
  const pick = useRef(select);
  pick.current = select;
  const read = (): R => {
    const groups = picks.map((each) => store.picked(each));
    const before = last.current;
    if (
      before !== undefined &&
      before.key === key &&
      before.picked === picked &&
      groups.every((group, index) => group === before.groups[index])
    ) {
      return before.value;
    }
    const value = pick.current(together(groups));
    const same =
      before !== undefined &&
      (Object.is(before.value, value) ||
        (Array.isArray(before.value) &&
          Array.isArray(value) &&
          before.value.length === value.length &&
          before.value.every((item, index) => Object.is(item, value[index]))));
    const kept = same ? before.value : value;
    last.current = { groups, key, picked, value: kept };
    return kept;
  };
  return useSyncExternalStore(subscribe, read, read);
}
