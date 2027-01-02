import { DISPATCH_LOGIN_CHANGED } from "@legion/contracts/dispatch-api-constants";
import { hashKey, type QueryClient, type QueryKey, useQueryClient } from "@tanstack/react-query";
import { useCallback, useRef, useSyncExternalStore } from "react";

import {
  ApiError,
  alwaysUnderKey,
  api,
  goesUnderKey,
  isBuildRetired,
  removedEvenIfGone,
  type SentRequest,
  type WriteBounds,
  type WriteMethod,
  type WriteRequest,
} from "../../api/client";
import { askSignInAgain, invalidateWaitingForPaused } from "../../api/query-client";
import type { AuthenticatedUser } from "../../api/types";
import {
  ACTION_BOUND_MS,
  holdHandOff,
  pressLive,
  pressOfWrite,
  pressWriteOut,
  type WritePress,
} from "../../components/focus-place";
import { endNamedWrite } from "../../lib/browser-timings";
import { newSendKey } from "../../lib/send-key";
import { isConflict } from "./conflicts";
import { indexedDbFiles, type KeptFiles } from "./kept-files";
import {
  DiscardRefusedError,
  EarlierTryKeptError,
  endedWithoutVerdict,
  endingOf,
  KEYED_SEND_ATTEMPT_MS,
  type RetryWords,
  refusedByDispatch,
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
import { type ReplayStamp, replayClock } from "./replay-ledger";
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
  | {
      readonly status: "refused";
      readonly refusal: Error;
      readonly claimed: boolean;
      readonly draftOnly?: string;
    }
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
  readonly draftPressedAt?: number;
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
    draftPressedAt: write.draftPressedAt,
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
  if (write.draftOnly !== undefined) return write.draftOnly;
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
  kept: (value): value is null => value === null,
  name: "write",
});

function isAutomaticSearchMessage({
  detail,
  kind,
  label,
  presentation,
  request,
}: KeptWrite): boolean {
  if (request?.method !== "POST") return false;
  if (/^\/api\/v2\/issues\/[^/]+\/search-intake$/.test(request.path)) return true;
  if (kind !== plainWrite.name || detail !== null || presentation !== "indicator") return false;
  const issue = /^\/api\/v1\/issues\/([^/]+)\/messages$/.exec(request.path)?.[1];
  return issue !== undefined && label === `The first message on ${issue}`;
}

function savedSearchWords({
  detail,
  issue,
  kind,
  label,
  presentation,
}: Pick<KeptWrite, "detail" | "issue" | "kind" | "label" | "presentation">): string | undefined {
  if (
    kind !== plainWrite.name ||
    detail !== null ||
    presentation !== "indicator" ||
    issue == null
  ) {
    return undefined;
  }
  const suffix = `” to the agent on ${issue}`;
  return label.startsWith("“") && label.endsWith(suffix)
    ? label.slice(1, -suffix.length)
    : undefined;
}

const BODY_AUTO_REPLAY_MS = SEND_DEADLINE_MS;

function replaysRetiredSend(request: Pick<WriteRequest, "method" | "path"> | null): boolean {
  return (
    request?.method === "POST" &&
    (request.path === "/api/v1/broadcasts" ||
      /^\/api\/v1\/(?:agents\/[^/]+\/messages|issues\/[^/]+\/(?:messages|comments))$/.test(
        request.path
      ))
  );
}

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

interface WriteRecovery {
  readonly draftPressedAt?: number;
  readonly onRefusedLabelKept?: () => void;
  /** Called once the complete request is recoverable, so the previous draft can be removed. */
  readonly onRequestKept?: () => void;
  /** Return true only if a durable copy replaced this definitively refused request. */
  readonly keepRefusedDraft: (refusal: Error) => boolean;
}

type WriteShown =
  | {
      readonly presentation: "quiet";
      readonly endsAfterMs?: number;
      readonly recovery?: never;
    }
  | {
      readonly presentation: Exclude<Presentation, "quiet">;
      readonly endsAfterMs?: undefined;
      readonly recovery?: WriteRecovery;
    };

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
  readonly takesPlaceOf?: number | readonly number[];
  readonly earlierTriesRetired?: true;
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
  mayHaveLanded?: (refusal: Error) => boolean
): (end: WriteEnd) => void {
  const out = pressWriteOut(press);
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
    out();
  };
}

function pressAtStart(given: WritePress | undefined): WritePress {
  return given === undefined ? pressOfWrite() : given;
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
  checking?: boolean;
}

interface Keeping {
  readonly key: string;
  readonly settled: Promise<void>;
}

interface Place {
  readonly login: string;
  readonly target: string | undefined;
  readonly joined: number;
  withdrawn: boolean;
}

interface Recheck {
  readonly key: string;
  readonly login: string;
  readonly stamp: ReplayStamp;
}

interface Entry {
  write: Write;
  attempt: Attempt<unknown> | undefined;
  replaySince: number | undefined;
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
  singleReplay?: boolean;
  stagedFor?: string;
  readonly endsWithSession: boolean;
  readonly inline: InlineRefusal;
  readonly keepRefusedDraft?: WriteRecovery["keepRefusedDraft"];
  onRefusedLabelKept?: () => void;
  onRequestKept?: () => void;
  out: boolean;
  recheck?: Recheck;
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
  readonly #signingOut = new Set<string>();
  readonly #signingOutElsewhere = new Map<string, number>();
  #heldMark = 0;
  readonly #unsettledSignOuts = new Map<string, number>();
  readonly #places = new Set<Place>();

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
    const press = Promise.withResolvers<unknown>();
    const login = signedInLogin(this.#client);
    const key = spec.key ?? newSendKey();
    const ids = this.#earlierTries(spec.takesPlaceOf, key);
    if (spec.earlierTriesRetired !== true && !this.#retiresEarlierTries(ids, key)) {
      return Promise.reject(new EarlierTryKeptError());
    }
    const handed = ids.flatMap((id) => this.#handOver(id) ?? []);
    const replaces = handed.flatMap(({ keys }) => keys);
    const firstPressedAt =
      handed.length === 0 ? undefined : Math.min(...handed.map((tried) => tried.firstPressedAt));
    if (spec.endsWithSession === true && login !== undefined) {
      this.#signingOut.add(login);
      this.#holdWritesOf(login);
    }
    const entry: Entry = {
      attempt:
        request === undefined
          ? spec.write
          : (spec.write ?? ((bounds: WriteBounds) => api.send(request, bounds))),
      endsAfterMs: spec.endsAfterMs,
      endsWithSession: spec.endsWithSession ?? false,
      expiry: undefined,
      file: spec.file,
      follows: pressFollowsWrite(pressAtStart(spec.press), spec.kind.mayHaveLanded),
      held: false,
      inline: spec.inline ?? false,
      keepRefusedDraft: spec.recovery?.keepRefusedDraft,
      onRefusedLabelKept: spec.recovery?.onRefusedLabelKept,
      onRequestKept: spec.recovery?.onRequestKept,
      keeping: undefined,
      out: false,
      outdated: false,
      press,
      refreshesUnanswered: spec.refreshesUnanswered,
      refused: spec.refused,
      rereads: spec.rereads,
      replaces,
      replaySince: replayClock(),
      request: request ?? null,
      stop: new AbortController(),
      stored: spec.stored,
      takenUpFrom: undefined,
      turn: undefined,
      unkept: false,
      write: {
        about: spec.about,
        detail: spec.detail,
        draftPressedAt: spec.recovery?.draftPressedAt,
        firstPressedAt,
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

  retry(id: number, press?: WritePress): boolean {
    return this.#pressAgain(id, press, false);
  }

  awaitRetry<T>(id: number, press?: WritePress): Promise<T | null> | undefined {
    const entry = this.#entries.get(id);
    if (entry === undefined || entry.write.status === "made") return undefined;
    if (
      entry.write.status === "refused" &&
      (!retriesUnderItsKey(entry.write.refusal) || entry.outdated || entry.keeping !== undefined)
    ) {
      return undefined;
    }
    entry.press ??= Promise.withResolvers<unknown>();
    const { promise } = entry.press;
    if (!this.retry(id, press)) {
      entry.press.reject(new EarlierTryKeptError());
      entry.press = undefined;
    }
    return promise as Promise<T | null>;
  }

  pressAnew(id: number, press?: WritePress): boolean {
    return this.#pressAgain(id, press, true);
  }

  #pressAgain(id: number, press: WritePress | undefined, anew: boolean): boolean {
    const pressed = pressAtStart(press);
    const entry = this.#entries.get(id);
    if (entry?.write.status !== "refused" || entry.keeping !== undefined) return true;
    if (entry.attempt === undefined) return true;
    if (isConflict(entry.write.refusal)) return true;
    if (entry.outdated) {
      this.#remove(entry);
      return true;
    }
    if (entry.stagedFor !== undefined) {
      const old = entry.stagedFor;
      this.#kept.releaseForRetry(old);
      if (
        this.#kept.hasSavedRequest(old) !== false ||
        !this.#kept.promoteStagedRetry(entry.write.key, old)
      ) {
        return false;
      }
      entry.stagedFor = undefined;
      this.#retryUnder(entry, entry.write.key, entry.write.sent, pressed);
      return true;
    }
    const old = entry.write.key;
    const { refusal } = entry.write;
    const search = savedSearchWords(entry.write) !== undefined;
    if (
      !anew &&
      (retriesUnderItsKey(refusal) || (search && refusal instanceof ApiError && refusal.beforeKey))
    ) {
      this.#retryUnder(entry, old, entry.write.sent, pressed);
      return true;
    }
    if (search && !this.#kept.disableReplay(old)) return false;
    if (!this.#replaced(entry, old)) return false;
    const key = newSendKey();
    if (search && this.#kept.hasSavedRequest(old) !== false) {
      const replacement: Entry = {
        ...entry,
        replaces: [...entry.replaces, old],
        write: { ...entry.write, unseen: unseenUnderANewKey(refusal) },
      };
      return this.#retryUnder(replacement, key, false, pressed, old);
    }
    entry.replaces = [...entry.replaces, old];
    entry.write = { ...entry.write, unseen: unseenUnderANewKey(refusal) };
    const { file } = entry;
    const { login } = entry.write;
    if (file !== undefined && login !== undefined) {
      this.#keepFile(entry, key, login, file, () => {
        this.#retryUnder(entry, key, false, pressed);
      });
      return true;
    }
    this.#retryUnder(entry, key, false, pressed);
    return true;
  }

  #retryUnder(
    entry: Entry,
    key: string,
    sent: boolean,
    press: WritePress,
    replacesSaved?: string
  ): boolean {
    entry.stop = new AbortController();
    const replaySince = replayClock();
    entry.replaySince = replacesSaved === undefined ? replaySince : undefined;
    entry.singleReplay = undefined;
    entry.recheck = undefined;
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
    if (replacesSaved !== undefined) {
      this.#keep(entry, replacesSaved);
      if (!entry.write.stored) return false;
      this.#kept.releaseForRetry(replacesSaved);
      const stillSaved = this.#kept.hasSavedRequest(replacesSaved);
      if (stillSaved === true) {
        this.#kept.abandonStagedRetry(replacesSaved);
        return false;
      }
      if (stillSaved === undefined || !this.#kept.promoteStagedRetry(key, replacesSaved)) {
        entry.stagedFor = replacesSaved;
        this.#entries.set(entry.write.id, entry);
        this.#show(entry, {
          ...baseOf(entry.write),
          claimed: false,
          refusal: new SendInterruptedError(),
          status: "refused",
        });
        return true;
      }
      entry.replaySince = replaySince;
    }
    this.#join(entry, "sending");
    return true;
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
    const replaced = [entry.takenUpFrom?.key, ...entry.replaces].filter(
      (key): key is string => key !== undefined && key !== entry.write.key
    );
    if (
      !this.#closeReplays(entry) ||
      !this.#kept.discardSaved(entry.write.key, entry.stagedFor, replaced)
    ) {
      if (waiting) {
        const interrupted = new DiscardRefusedError();
        entry.turn?.settled.reject(interrupted);
        entry.turn = undefined;
        this.#refused(entry, interrupted);
        if (entry.write.stored === false) {
          this.#kept.discardSaved(entry.write.key, entry.stagedFor, replaced);
        }
      }
      return false;
    }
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
    id: number
  ): { readonly firstPressedAt: number; readonly keys: readonly string[] } | undefined {
    const entry = this.#entries.get(id);
    if (entry?.write.status !== "refused") return undefined;
    clearTimeout(entry.expiry);
    this.#entries.delete(id);
    this.#publish([entry]);
    const kept = [entry.write.key, entry.takenUpFrom?.key, ...entry.replaces];
    return {
      firstPressedAt: firstPress(entry.write),
      keys: kept.filter((name): name is string => name !== undefined),
    };
  }

  retireEarlierTries(takesPlaceOf: number | readonly number[] | undefined, key: string): boolean {
    return this.#retiresEarlierTries(this.#earlierTries(takesPlaceOf, key), key);
  }

  #earlierTries(takesPlaceOf: number | readonly number[] | undefined, key: string): number[] {
    const login = signedInLogin(this.#client);
    const chosen = typeof takesPlaceOf === "number" ? [takesPlaceOf] : [...(takesPlaceOf ?? [])];
    const sameKey = this.picked({ key }).find(
      (row) => row.login === login && row.status === "refused"
    );
    return sameKey === undefined ? chosen : [...chosen, sameKey.id];
  }

  #retiresEarlierTries(ids: readonly number[], key: string): boolean {
    let retired = true;
    for (const id of ids) {
      const entry = this.#entries.get(id);
      if (entry?.write.status !== "refused") continue;
      for (const old of new Set([entry.write.key, entry.takenUpFrom?.key, ...entry.replaces])) {
        if (old !== undefined && old !== key && !this.#replaced(entry, old)) retired = false;
      }
    }
    return retired;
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
    const login = signedInLogin(this.#client);
    const key = newSendKey();
    const entry: Entry = {
      attempt: (bounds) => api.send(request, bounds),
      endsWithSession: false,
      expiry: undefined,
      file: undefined,
      follows: undefined,
      held: false,
      inline: false,
      keeping: undefined,
      out: false,
      outdated: false,
      press: undefined,
      replaySince: replayClock(),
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

  signedIn(login: string | undefined): void {
    const before = this.#login;
    const changed = login !== before;
    if (changed) this.#signingOut.clear();
    this.#login = login;
    if (login === undefined) {
      this.#lapsed = true;
      const unsettledUntil = before === undefined ? undefined : this.#unsettledSignOuts.get(before);
      this.#unsettledSignOuts.clear();
      const landed =
        before !== undefined &&
        (this.#signingOutElsewhere.has(before) ||
          (unsettledUntil !== undefined && Date.now() <= unsettledUntil));
      if (landed) this.dropLogin(before);
      if (changed) this.#resetKinds();
      for (const entry of [...this.#entries.values()]) this.#hold(entry);
      return;
    }
    this.#unsettledSignOuts.clear();
    this.#lapsed = false;
    this.#takeWritesOf((of) => of !== login);
    this.#withdraw((asking) => asking !== login);
    if (changed) this.#resetKinds();
    void this.#files.keepOnly(login);
    this.#advanceEvery();
  }

  clear(): void {
    this.#take([...this.#entries.values()]);
    this.#withdraw(() => true);
    this.#signingOut.clear();
    this.#resetKinds();
    void this.#files.keepOnly(undefined);
    this.#kept.clear();
  }

  signedOut(login: string): void {
    this.#kept.fenceReplays(login);
    this.clear();
    for (const listener of this.#signedOut) listener(login);
  }

  dropLogin(login: string): void {
    this.#signingOut.delete(login);
    this.#signingOutElsewhere.delete(login);
    const entries = [...this.#entries.values()].filter((entry) => entry.write.login === login);
    for (const target of this.#take(entries)) this.#advance(target);
    this.#withdraw((asking) => asking === login);
    this.#kept.dropLogin(login);
    for (const listener of this.#signedOut) listener(login);
  }

  #withdraw(withdraws: (login: string) => boolean): void {
    for (const place of this.#places) if (withdraws(place.login)) place.withdrawn = true;
  }

  #release(place: Place): void {
    this.#places.delete(place);
    this.#advance(place.target);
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
    const held = new Set([...this.#entries.values()].map((entry) => entry.write.key));
    for (const loaded of this.#kept.load(login)) {
      if (held.has(loaded.key)) continue;
      if (isAutomaticSearchMessage(loaded)) {
        this.#kept.forget(loaded.key);
        continue;
      }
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
      const place: Place = {
        joined: this.#nextJoin(),
        login: kept.login,
        target: kept.target ?? undefined,
        withdrawn: false,
      };
      this.#places.add(place);
      if (kept.request !== null && "form" in kept.request) {
        void this.#files.get(kept.key).then(
          (file) => this.#resume(kept, kind, detail, place, file),
          () => this.#release(place)
        );
      } else {
        this.#resume(kept, kind, detail, place, undefined);
      }
    }
    this.#supersedeUnsent("all");
    void this.#files.keepOnly(login);
  }

  #resume(
    kept: KeptWrite,
    kind: AnyKind,
    detail: unknown,
    place: Place,
    file?: File,
    taken?: boolean
  ): void {
    const now = Date.now();
    if (place.withdrawn) {
      this.#release(place);
      this.#kept.forget(kept.key);
      if (file !== undefined) void this.#files.delete(kept.key);
      return;
    }
    const request = kept.request === null ? null : (requestFrom(kept.request, file) ?? null);
    let attempt: Attempt<unknown> | undefined;
    if (kind.resume !== undefined) attempt = kind.resume(detail, request);
    else if (request !== null) attempt = (bounds) => api.send(request, bounds);
    const keptRefusal = kept.state.status === "refused" ? kept.state.refusal : undefined;
    const retired =
      keptRefusal?.kind === "api" &&
      keptRefusal.status === 410 &&
      keptRefusal.code === "BUILD_RETIRED";
    const searchWords = savedSearchWords(kept);
    const refusedSearch = retired && kept.unseen === undefined && searchWords !== undefined;
    const refused =
      keptRefusal !== undefined &&
      !(retired && !refusedSearch && replaysRetiredSend(request)) &&
      kind.refusalOfAnotherBuild?.(detail, keptRefusal) !== true
        ? keptRefusal
        : undefined;
    const out = refused === undefined;
    const checks = kind.checksOnTakeUp?.(detail) === true;
    const replaySince = searchWords === undefined ? kept.replaySince : kept.replayPermit;
    const replayAge = replaySince === undefined ? undefined : replayClock() - replaySince;
    const mayHaveStopped =
      kept.presentation !== "quiet" &&
      ((kept.request !== null && ("body" in kept.request || "form" in kept.request)) ||
        kind.draft !== undefined) &&
      ((kept.unseen === "elsewhere" && kept.keyed) ||
        kept.state.status === "late" ||
        replayAge === undefined ||
        !(replayAge >= 0 && replayAge < BODY_AUTO_REPLAY_MS));
    const replayPermit = kept.replayPermit;
    const mayReplay =
      kept.stagedFor === undefined &&
      !checks &&
      out &&
      !mayHaveStopped &&
      resumesOnItsOwn(kept.pressedAt, now) &&
      attempt !== undefined;
    const asksPermit =
      mayReplay && replayPermit !== undefined && kept.sent && searchWords !== undefined;
    const asksLedger = mayReplay && replayPermit === undefined;
    const stamp = { clock: replaySince, wall: kept.pressedAt };
    if ((asksPermit || asksLedger) && taken === undefined) {
      const answered = (took: boolean) => this.#resume(kept, kind, detail, place, file, took);
      const asked =
        replayPermit === undefined
          ? this.#kept.mayReplay(kept.key, kept.login, stamp)
          : this.#kept.takeReplayPermit(kept.key, kept.login, replayPermit, kept.pressedAt);
      void asked.then(answered, () => answered(false));
      return;
    }
    this.#places.delete(place);
    const onItsOwn =
      kept.stagedFor === undefined && (checks || ((asksPermit || asksLedger) && taken === true));
    if (
      (kept.stagedFor === undefined && !this.#kept.holds(kept.key)) ||
      (this.#login !== undefined && this.#login !== kept.login) ||
      (kept.presentation === "quiet" && !onItsOwn)
    ) {
      this.#kept.forget(kept.key);
      if (file !== undefined) void this.#files.delete(kept.key);
      this.#advance(place.target);
      return;
    }
    const key = checks ? newSendKey() : kept.key;
    const entry: Entry = {
      attempt,
      endsWithSession: false,
      expiry: undefined,
      file,
      follows: undefined,
      held: false,
      inline: false,
      keeping: undefined,
      out: false,
      outdated: false,
      press: undefined,
      request: checks ? null : request,
      stop: new AbortController(),
      replaySince: searchWords === undefined ? kept.replaySince : undefined,
      replaces: kept.stagedFor === undefined ? [] : [kept.stagedFor],
      singleReplay: onItsOwn && kept.replayPermit !== undefined,
      stagedFor: kept.stagedFor,
      takenUpFrom: checks ? { detail, key: kept.key } : undefined,
      turn: undefined,
      unkept: false,
      write: {
        about: kept.about,
        detail,
        done: kept.done,
        draftPressedAt: kept.draftPressedAt,
        firstPressedAt: kept.firstPressedAt,
        id: this.#nextId(),
        issue: kept.issue ?? issueOfPath(request?.path),
        joined: place.joined,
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
        stored: refusedSearch || kept.stagedFor !== undefined,
        subject: kept.subject,
        target: kept.target ?? undefined,
        unseen: kept.unseen,
        uploaded: undefined,
      },
    };
    if (attempt !== undefined && onItsOwn) {
      this.#join(entry, checks ? "sending" : resumedFrom(kept.state));
      if (!checks && entry.turn !== undefined) {
        entry.recheck = { key: kept.key, login: kept.login, stamp };
      }
      return;
    }
    const draftOnly =
      refusedSearch || attempt === undefined
        ? (kind.draft?.(entry.write) ?? searchWords)
        : undefined;
    if (attempt === undefined && draftOnly === undefined) {
      this.#kept.forget(kept.key);
      if (file !== undefined) void this.#files.delete(kept.key);
      this.#advance(place.target);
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
    const write: Write = {
      ...entry.write,
      claimed: false,
      refusal,
      status: "refused",
      ...(draftOnly === undefined ? {} : { draftOnly }),
    };
    this.#entries.set(entry.write.id, entry);
    const recovered = { ...write, claimed: this.#claimed(write, refusal) };
    if (refusedSearch) this.#show(entry, recovered);
    else this.#update(entry, recovered);
    this.#advance(place.target);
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
        if (!this.#placeBefore(entry) && this.#starts(entry)) this.#start(entry);
        if (target !== undefined) return;
      } else if (target !== undefined && (status === "sending" || status === "late")) {
        return;
      }
    }
  }

  #placeBefore({ write }: Entry): boolean {
    if (write.target === undefined) return false;
    for (const place of this.#places) {
      if (!place.withdrawn && place.target === write.target && place.joined < write.joined) {
        return true;
      }
    }
    return false;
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
    const { recheck, turn } = entry;
    if (turn === undefined || turn.checking === true) return;
    if (recheck !== undefined) {
      this.#recheck(entry, turn, recheck);
      return;
    }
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

  #recheck(entry: Entry, turn: Turn, recheck: Recheck): void {
    turn.checking = true;
    const { stop } = entry;
    const answered = (allowed: boolean) => {
      turn.checking = false;
      const current =
        this.#entries.get(entry.write.id) === entry && entry.stop === stop && entry.turn === turn;
      if (!current) return;
      if (!allowed) {
        entry.recheck = undefined;
        const interrupted = new SendInterruptedError();
        turn.settled.reject(interrupted);
        entry.turn = undefined;
        this.#refused(entry, interrupted);
        return;
      }
      if (!this.#starts(entry)) return;
      entry.recheck = undefined;
      this.#start(entry);
    };
    void this.#kept
      .mayReplay(recheck.key, recheck.login, recheck.stamp)
      .then(answered, () => answered(false));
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
      const send = entry.attempt;
      if (send === undefined) return Promise.reject(new SendInterruptedError());
      return alreadyDone === undefined
        ? send(bounds)
        : removedEvenIfGone(send(bounds), alreadyDone);
    };
    const decided = (): Promise<void> =>
      writeUnderKey(attempt, entry.write.key, {
        carried: this.#carried.get(entry.write.key) ?? null,
        login: entry.write.login,
        leftOpen: (unseen) => {
          if (current()) this.#update(entry, { ...entry.write, unseen });
        },
        once: entry.singleReplay,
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
          else this.#closeReplays(entry);
          turn.settled.resolve(answer);
        },
        (error: unknown) => {
          let refusal = error instanceof Error ? error : new Error(String(error));
          const held = entry.held;
          entry.held = false;
          if (current()) {
            const fellBack = entry.singleReplay !== true && this.#fallBack(entry, refusal);
            if (fellBack && !held) {
              if (!stop.signal.aborted) return decided();
              refusal = endingOf(new SendStoppedError(), entry.write.unseen, entry.request);
            }
            if (held && entry.singleReplay !== true && (fellBack || retriesUnderItsKey(refusal)))
              this.#rejoin(entry);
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
    if (!this.#replaced(entry, entry.write.key)) return false;
    const { detail, request } = made;
    entry.replaces = [...entry.replaces, entry.write.key];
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
    this.#closeReplays(entry);
    this.#ended(entry, { answer });
    const kind = kinds.get(entry.write.kind);
    const awaited = entry.press !== undefined;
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
    const readBack =
      kind?.landed?.(this.#client, entry.write, answer, awaited) ??
      this.#reread(refreshedAll ? undefined : entry.rereads);
    const landed = { answer, kind: "landed", write: entry.write } as const;
    const request = entry.request === null ? {} : { request: entry.request };
    this.#emit(
      readBack === undefined ? { ...landed, ...request } : { ...landed, ...request, readBack }
    );
    if (refreshedAll) void this.#client.invalidateQueries();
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
      void askSignInAgain(this.#client);
      return;
    }
    const awaited = press !== undefined;
    const draftKept = refusedByDispatch(refusal) && entry.keepRefusedDraft?.(refusal) === true;
    const savedDraft = kinds.get(entry.write.kind)?.draft?.(entry.write);
    const retiringBody = isBuildRetired(refusal) && entry.request?.body !== undefined;
    const inline =
      typeof entry.inline === "function" ? entry.inline(refusal, awaited) : awaited && entry.inline;
    const stays =
      refusal instanceof DiscardRefusedError ||
      (!draftKept &&
        entry.write.presentation !== "quiet" &&
        (entry.keepRefusedDraft !== undefined ||
          inline !== true ||
          savedDraft !== undefined ||
          retiringBody));
    const unseen = endedWithoutVerdict(refusal) ? entry.write.unseen : undefined;
    const done = entry.write.done?.filter((act) => act !== FOR_ITS_REFUSAL);
    entry.write = { ...entry.write, done, unseen };
    const refused: Write = { ...baseOf(entry.write), claimed: false, refusal, status: "refused" };
    const claimed = stays && ((inline === "claim" && awaited) || this.#claimed(refused, refusal));
    const write = claimed ? { ...refused, claimed } : refused;
    if (stays) this.#update(entry, write);
    else this.#remove(entry);
    if (stays && isConflict(refusal)) this.#supersedeUnsent("all");
    kinds.get(write.kind)?.undone?.(this.#client, write);
    kinds.get(write.kind)?.refused?.(this.#client, write);
    const readBack = this.#reread(entry.rereads);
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
    if (entry.stagedFor !== undefined && !this.#kept.abandonStagedRetry(entry.stagedFor)) return;
    this.#kept.forget(entry.write.key);
    if (entry.takenUpFrom !== undefined) this.#forgetReplaced([entry.takenUpFrom.key]);
    this.#forgetReplaced(entry.replaces);
    if (entry.file !== undefined) void this.#files.delete(entry.write.key);
    const { keeping } = entry;
    if (keeping !== undefined && keeping.key !== entry.write.key) {
      void this.#files.delete(keeping.key);
    }
  }

  #replaced(entry: Entry, key: string): boolean {
    return entry.stored === false || this.#kept.closeReplays(key);
  }

  #closeReplays(entry: Entry): boolean {
    if (entry.stored === false) return true;
    const keys = new Set([entry.write.key, entry.takenUpFrom?.key, ...entry.replaces]);
    let closed = true;
    for (const key of keys) {
      if (key !== undefined && !this.#kept.closeReplays(key)) closed = false;
    }
    return closed;
  }

  #forgetReplaced(keys: readonly string[]): void {
    for (const key of keys) {
      this.#kept.forget(key);
      void this.#files.delete(key);
    }
  }

  #update(entry: Entry, write: Write): void {
    entry.write = write;
    if (this.#entries.get(write.id) !== entry) return;
    this.#keep(entry);
    this.#publish([entry]);
  }

  #keep(entry: Entry, stagedFor?: string): void {
    if (entry.stagedFor !== undefined) return;
    const { takenUpFrom, write } = entry;
    const state = keptState(write);
    if (write.login === undefined || state === undefined || entry.outdated) return;
    const standsFor = takenUpFrom !== undefined && takenUpFrom.detail === write.detail;
    if (entry.stored === false || entry.unkept || entry.keeping?.key === write.key || standsFor) {
      this.#kept.keepNothing(
        { key: write.key, presentation: write.presentation, state },
        entry.replaces.includes(write.key)
      );
      if (write.stored !== standsFor) entry.write = { ...write, stored: standsFor };
      return;
    }
    const kind = kinds.get(write.kind);
    const refusedSearch =
      write.status === "refused" &&
      isBuildRetired(write.refusal) &&
      refusedByDispatch(write.refusal) &&
      savedSearchWords(write) !== undefined;
    if (refusedSearch) this.#carried.delete(write.key);
    const snapshot: KeptWrite = {
      carried: this.#carried.get(write.key)?.method ?? null,
      detail: kind?.keep === undefined ? write.detail : kind.keep(write.detail),
      ...(write.about === undefined ? {} : { about: write.about }),
      ...(write.done === undefined ? {} : { done: write.done }),
      ...(write.draftPressedAt === undefined ? {} : { draftPressedAt: write.draftPressedAt }),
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
      ...(!refusedSearch && entry.replaySince !== undefined
        ? { replaySince: entry.replaySince }
        : {}),
      request: entry.request === null ? null : keptRequest(entry.request),
      sent: write.sent,
      state,
      ...(write.subject === undefined ? {} : { subject: write.subject }),
      target: write.target ?? null,
      ...(write.unseen === undefined ? {} : { unseen: write.unseen }),
    };
    const kept = this.#kept.keep(snapshot, {
      keepRefusedLabel: refusedSearch,
      separateReplay: savedSearchWords(write) !== undefined,
      stagedFor,
    });
    const stored = kept !== false && (entry.request !== null || kind?.resume !== undefined);
    if (write.stored !== stored) entry.write = { ...write, stored };
    if (stagedFor !== undefined) return;
    if (kept === "label") {
      const onRefusedLabelKept = entry.onRefusedLabelKept;
      entry.onRefusedLabelKept = undefined;
      onRefusedLabelKept?.();
      return;
    }
    if (!stored) return;
    const replaced =
      takenUpFrom === undefined ? entry.replaces : [takenUpFrom.key, ...entry.replaces];
    entry.takenUpFrom = undefined;
    entry.replaces = [];
    this.#forgetReplaced(replaced.filter((key) => key !== write.key));
    if (entry.request !== null && entry.onRequestKept !== undefined) {
      const onRequestKept = entry.onRequestKept;
      entry.onRequestKept = undefined;
      onRequestKept();
    }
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
