import { DISPATCH_LOGIN_CHANGED } from "@legion/contracts/dispatch-api-constants";
import { hashKey, type QueryClient, type QueryKey, useQueryClient } from "@tanstack/react-query";
import { useCallback, useRef, useSyncExternalStore } from "react";

import {
  ApiError,
  ArtifactDeleteCheckChanged,
  alwaysUnderKey,
  api,
  goesUnderKey,
  isNoIdentity,
  isNoRoute,
  removedEvenIfGone,
  type SentRequest,
  type WriteBounds,
  type WriteMethod,
  type WriteRequest,
  WriteRetryCheckError,
} from "../../api/client";
import { artifactDeleteSegment } from "../../api/paths";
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
import {
  type DeleteEvent,
  type DeleteIntent,
  DOCUMENT_DELETE,
  type DurableDeleteRecord,
  deleteAbortsReadOnRevoke,
  deleteActive,
  deleteCanVerifyOnRestore,
  deleteIsPrunableCancel,
  deleteWasSent,
  newDeleteRecord,
  projectDelete,
  transitionDelete,
} from "../artifacts/document-delete-kind";
import {
  DELETE_CHANGE_NOT_SAVED,
  DELETE_NOT_KEPT,
  deleteRefusal,
  driveDocumentDelete,
  verifySavedDelete,
} from "../artifacts/document-delete-write";
import { watchClarificationLandings } from "../inbox/clarification-write";
import { isConflict } from "./conflicts";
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
  WriteConfirmationRequiredError,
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
  type ManagedDeleteSlot,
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
  readonly managed?: { readonly stop: boolean; readonly discard: boolean };
}

export type Write<D = unknown> = WriteBase<D> & WriteState;

export function isLive(write: Write): boolean {
  return write.status === "queued" || write.status === "sending" || write.status === "late";
}

<<<<<<< branch
function isStopping(write: WriteState): boolean {
  return write.status === "late" && write.stopping;
}

||||||| below both
=======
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

>>>>>>> main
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
    ...(write.managed === undefined ? {} : { managed: write.managed }),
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

export interface WriteKind<D, K = D> {
  readonly name: string;
  readonly kept: Shape<K>;
  readonly keep?: (detail: D) => K;
  readonly restore?: (kept: K) => D;
  readonly resume?: (
    detail: D,
    request: WriteRequest | null,
    sent: boolean
  ) => Attempt<unknown> | undefined;
  readonly adopts?: (kept: KeptWrite) => KeptWrite | undefined;
  readonly checksOnTakeUp?: (detail: D) => boolean;
  readonly recoverInIndicator?: (detail: D) => boolean;
  readonly named?: (detail: D) => readonly string[];
  readonly destination?: (detail: D) => string | undefined;
  readonly keptInIndicator?: (detail: D) => boolean;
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

export function canRetryWrite(refusal: Error): boolean {
  return !(refusal instanceof WriteConfirmationRequiredError) && !isConflict(refusal);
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
}

interface Keeping {
  readonly key: string;
  readonly settled: Promise<void>;
}

interface ManagedDelete {
  slot: ManagedDeleteSlot;
  running: boolean;
  awaitingReply: boolean;
  claimed: boolean;
}

export interface ManagedDeletePress {
  readonly id: number;
  readonly settled: Promise<void>;
}

interface Entry {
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
  readonly inline: InlineRefusal;
  out: boolean;
  readonly managed?: ManagedDelete;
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

let watcher: ((store: Writes) => void) | undefined;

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
  readonly #managedHolds = new Map<
    string,
    {
      readonly generation: number;
      readonly wait: ReturnType<typeof Promise.withResolvers<void>>;
      verifySame: boolean;
    }
  >();
  readonly #deleteChecks = new Map<string, AbortController>();
  readonly #managedLoaded = new Set<string>();
  readonly #signedOutDeletes = new Set<string>();
  #deleteViewer: string | undefined;

  constructor(
    client: QueryClient,
    kept: WriteStorage = writeStorage(),
    files: KeptFiles = indexedDbFiles()
  ) {
    this.#client = client;
    this.#kept = kept;
    this.#files = files;
    watchClarificationLandings(this);
    watcher?.(this);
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
    if (
      spec.kind.name === DOCUMENT_DELETE ||
      (request !== undefined && artifactDeleteSegment(request) !== undefined)
    ) {
      return Promise.reject(
        new WriteConfirmationRequiredError("Open the document and confirm Delete.")
      );
    }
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
<<<<<<< branch
    const replaces = spec.takesPlaceOf === undefined ? [] : this.#handOver(spec.takesPlaceOf, key);
    let managedSignOut: number | undefined;
||||||| below both
    const replaces = spec.takesPlaceOf === undefined ? [] : this.#handOver(spec.takesPlaceOf, key);
=======
    const replaced =
      spec.takesPlaceOf === undefined ? undefined : this.#handOver(spec.takesPlaceOf, key);
>>>>>>> main
    if (spec.endsWithSession === true && login !== undefined) {
      managedSignOut = this.#holdManaged(login);
      this.#signingOut.add(login);
      this.#holdWritesOf(login);
    }
    const entry: Entry = {
      managedSignOut,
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
      keeping: undefined,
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
    if (entry?.managed !== undefined) return this.#revokeDelete(entry, "stop");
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
    if (
      entry.write.status === "refused" &&
      (!retriesUnderItsKey(entry.write.refusal) || entry.outdated || entry.keeping !== undefined)
    ) {
      return undefined;
    }
    entry.press ??= Promise.withResolvers<unknown>();
    this.retry(id, press);
    return entry.press.promise as Promise<T | null>;
  }

  pressAnew(id: number, press?: WritePress): void {
    this.#pressAgain(id, press, true);
  }

  #pressAgain(id: number, press: WritePress | undefined, anew: boolean): void {
    const pressed = pressAtStart(press);
    const entry = this.#entries.get(id);
    if (entry?.write.status !== "refused" || entry.keeping !== undefined) return;
    if (entry.managed !== undefined) {
      this.#retryDelete(entry, false, pressed);
      return;
    }
    if (!canRetryWrite(entry.write.refusal)) return;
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
    if (entry.managed !== undefined) return this.#discardDelete(entry);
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
    if (entry?.write.status !== "refused" || entry.managed !== undefined) return false;
    this.#remove(entry);
    return true;
  }

  #handOver(
    id: number,
    key: string
  ): { readonly firstPressedAt: number; readonly keys: readonly string[] } | undefined {
    const entry = this.#entries.get(id);
<<<<<<< branch
    if (entry?.write.status !== "refused" || entry.managed !== undefined) return [];
||||||| below both
    if (entry?.write.status !== "refused") return [];
=======
    if (entry?.write.status !== "refused") return undefined;
>>>>>>> main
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
    if (entry.managed !== undefined) entry.managed.claimed = true;
    this.#show(entry, { ...entry.write, claimed: true });
    return true;
  }

  claimUnsent<D, K>(spec: UnsentClaimSpec<D, K>): number {
    const { refusal, request } = spec;
    if (spec.kind.name === DOCUMENT_DELETE || artifactDeleteSegment(request) !== undefined) {
      throw new WriteConfirmationRequiredError("Open the document and confirm Delete.");
    }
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
    if (entry.managed !== undefined) entry.managed.claimed = false;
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
    if (entry?.write.status !== "refused" || !entry.write.claimed || entry.managed !== undefined)
      return false;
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
    if (entry === undefined || entry.managed !== undefined || write?.status !== "refused") return;
    this.#update(entry, { ...write, detail: change(write.detail) });
  }

  signedIn(login: string | undefined): void {
    const before = this.#login;
    const changed = login !== before;
    if (changed) this.#signingOut.clear();
    this.#login = login;
    if (
      before !== undefined &&
      (login === undefined || login !== before) &&
      !this.#managedHolds.has(before)
    ) {
      this.#holdManaged(before, true);
    }
    if (login === undefined) {
      this.#lapsed = true;
      const unsettledUntil = before === undefined ? undefined : this.#unsettledSignOuts.get(before);
      this.#unsettledSignOuts.clear();
      const landed =
        before !== undefined &&
        (this.#signingOutElsewhere.has(before) ||
          (unsettledUntil !== undefined && Date.now() <= unsettledUntil));
      if (landed) this.dropLogin(before, false);
      if (changed) this.#resetKinds();
      for (const entry of [...this.#entries.values()]) this.#hold(entry);
      return;
    }
    this.#unsettledSignOuts.clear();
    this.#lapsed = false;
    this.#signedOutDeletes.delete(login);
    this.#takeWritesOf((of) => of !== login);
    if (this.#deleteViewer !== login) {
      this.#deleteViewer = login;
      this.#publish([...this.#entries.values()].filter((entry) => entry.managed !== undefined));
    }
    if (changed) this.#resetKinds();
    void this.#files.keepOnly(login);
    this.#advanceEvery();
  }

  clear(): void {
    this.#take([...this.#entries.values()]);
    for (const { wait } of this.#managedHolds.values()) wait.resolve();
    this.#managedHolds.clear();
    for (const check of this.#deleteChecks.values()) check.abort();
    this.#deleteChecks.clear();
    this.#managedLoaded.clear();
    this.#signedOutDeletes.clear();
    this.#deleteViewer = undefined;
    this.#signingOut.clear();
    this.#resetKinds();
    void this.#files.keepOnly(undefined);
    this.#kept.clear();
  }

  signedOut(login: string, managed = true): void {
    if (managed) this.#dropManagedLogin(login);
    this.#take([...this.#entries.values()].filter((entry) => entry.managed === undefined));
    this.#signingOut.clear();
    this.#resetKinds();
    void this.#files.keepOnly(undefined);
    this.#kept.clearOrdinary();
    for (const listener of this.#signedOut) listener(login);
  }

  dropLogin(login: string, managed = true): void {
    this.#signingOut.delete(login);
    this.#signingOutElsewhere.delete(login);
    if (managed) this.#dropManagedLogin(login);
    this.#dropWritesOf(login);
    for (const listener of this.#signedOut) listener(login);
  }

  signedOutElsewhere(login: string): void {
    this.#holdManaged(login, true);
    this.dropLogin(login, false);
  }

  holdFor(login: string): void {
    this.#heldMark += 1;
    this.#signingOutElsewhere.set(login, this.#heldMark);
    this.#holdManaged(login);
    this.#holdWritesOf(login);
    this.#markHeld();
  }

  heldSignOut(login: string): number | undefined {
    return this.#signingOutElsewhere.get(login);
  }

  managedHold(login: string): number | undefined {
    return this.#managedHolds.get(login)?.generation;
  }

  managedIdentityRead(): (identity: string | null | undefined) => void {
    const login = this.#login;
    const stamp = this.#heldMark;
    const holds = [...this.#managedHolds].map(([person, hold]) => ({
      person,
      generation: hold.generation,
      verifySame: hold.verifySame,
    }));
    return (identity) => {
      for (const { person, generation, verifySame } of holds) {
        if (identity !== person || verifySame)
          this.resolveManagedHold(person, generation, identity);
      }
      if (
        typeof identity === "string" &&
        login !== undefined &&
        login !== identity &&
        stamp === this.#heldMark &&
        login === this.#login &&
        !holds.some(({ person }) => person === login)
      ) {
        this.#dropManagedLogin(login);
      }
    };
  }

  expectManagedIdentity(login: string, generation: number | undefined): void {
    const hold = this.#managedHolds.get(login);
    if (hold !== undefined && hold.generation === generation) hold.verifySame = true;
  }

  async verifyManagedIdentity(login: string, generation = this.managedHold(login)): Promise<void> {
    if (generation === undefined || this.managedHold(login) !== generation) return;
    this.expectManagedIdentity(login, generation);
    const identity = await api.whoAmI().then(
      (user) => user.login,
      (error: unknown) => (isNoIdentity(error) ? null : undefined)
    );
    this.resolveManagedHold(login, generation, identity);
  }

  resolveManagedHold(
    login: string,
    generation: number | undefined,
    identity: string | null | undefined
  ): void {
    const hold = this.#managedHolds.get(login);
    if (identity === undefined || hold === undefined || hold.generation !== generation) return;
    if (identity !== login) {
      this.#dropManagedLogin(login);
      return;
    }
    if (this.#signingOut.has(login)) {
      hold.verifySame = true;
      return;
    }
    this.#managedHolds.delete(login);
    hold.wait.resolve();
    this.#markHeld();
    this.#advanceEvery();
  }

  #holdManaged(login: string, verifySame = false): number {
    const old = this.#managedHolds.get(login);
    const generation = ++this.#heldMark;
    this.#managedHolds.set(login, { generation, wait: Promise.withResolvers(), verifySame });
    old?.wait.resolve();
    this.#deleteChecks.get(login)?.abort();
    this.#markHeld();
    return generation;
  }

  #dropManagedLogin(login: string): void {
    this.#signedOutDeletes.add(login);
    this.#take(
      [...this.#entries.values()].filter(
        (entry) => entry.managed !== undefined && entry.write.login === login
      )
    );
    const hold = this.#managedHolds.get(login);
    this.#managedHolds.delete(login);
    hold?.wait.resolve();
    this.#deleteChecks.get(login)?.abort();
    this.#deleteChecks.delete(login);
    this.#managedLoaded.delete(login);
    this.#kept.dropManagedLogin(login);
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
      const held =
        login !== undefined &&
        (entry.managed === undefined
          ? this.#signingOutElsewhere.has(login)
          : this.#managedHolds.has(login));
      if (entry.write.signingOutElsewhere === held) continue;
      entry.write =
        entry.managed !== undefined && entry.turn !== undefined
          ? this.#deleteProjection(entry, entry.managed)
          : { ...entry.write, signingOutElsewhere: held };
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

  confirmDocumentDelete(
    intent: DeleteIntent,
    replaces?: number,
    press?: WritePress
  ): ManagedDeletePress {
    const login = signedInLogin(this.#client);
    const key = newSendKey();
    if (login === undefined || this.#signedOutDeletes.has(login)) {
      return { id: 0, settled: Promise.reject(new Error("Sign in to delete the document.")) };
    }
    const earlier = replaces === undefined ? undefined : this.#entries.get(replaces);
    const predecessor = earlier?.managed?.slot.record;
    const replace =
      earlier?.write.status === "refused" &&
      predecessor?.login === login &&
      predecessor.id === intent.id
        ? { key: predecessor.key, revision: predecessor.revision }
        : undefined;
    const slot = this.#kept.replaceManaged(
      undefined,
      newDeleteRecord(intent, key, login, Date.now(), replace)
    );
    if (slot === undefined) return { id: 0, settled: Promise.reject(new Error(DELETE_NOT_KEPT)) };
    const entry = this.#deleteEntry(slot, false);
    if (replace !== undefined && earlier !== undefined) this.unclaim(earlier.write.id);
    return this.#joinDelete(entry, true, pressAtStart(press));
  }

  retryDocumentDelete(id: number, press?: WritePress): ManagedDeletePress | undefined {
    const entry = this.#entries.get(id);
    return entry === undefined ? undefined : this.#retryDelete(entry, true, pressAtStart(press));
  }

  closeDocumentDelete(id: number): void {
    const entry = this.#entries.get(id);
    if (entry?.managed === undefined) return;
    entry.managed.claimed = false;
    this.#revokeDelete(entry, "cancel");
    this.unclaim(id);
  }

  #deleteEntry(slot: ManagedDeleteSlot, resumed: boolean): Entry {
    const { record } = slot;
    const { key, login, label, pressedAt, owner } = record;
    return {
      attempt: () =>
        Promise.reject(new WriteConfirmationRequiredError("Delete needs a live confirmation.")),
      managed: { slot, running: false, awaitingReply: false, claimed: false },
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
      request: null,
      replaces: [],
      stop: new AbortController(),
      takenUpFrom: undefined,
      turn: undefined,
      unkept: false,
      write: {
        detail: record,
        id: this.#nextId(),
        issue: owner?.kind === "issue" ? owner.key : undefined,
        joined: this.#nextJoin(),
        key,
        keyed: false,
        kind: DOCUMENT_DELETE,
        label,
        login,
        made: DEFAULT_MADE,
        presentation: "indicator",
        pressedAt,
        pressedKey: key,
        resumed,
        retried: false,
        sent: deleteWasSent(record),
        signingOutElsewhere: this.#managedHolds.has(login),
        status: "queued",
        stored: true,
        subject: undefined,
        target: JSON.stringify([DOCUMENT_DELETE, login, record.id]),
        unseen: undefined,
        uploaded: undefined,
      },
    };
  }

  #joinDelete(entry: Entry, claimed: boolean, press: WritePress): ManagedDeletePress {
    const pending = claimed ? Promise.withResolvers<void>() : undefined;
    if (pending !== undefined) {
      pending.promise.catch(() => {});
      entry.press = { ...pending, resolve: () => pending.resolve() };
    }
    const managed = entry.managed;
    if (managed === undefined) throw new TypeError("Expected a managed Delete.");
    managed.claimed = claimed;
    entry.follows = pressFollowsWrite(press);
    entry.stop = new AbortController();
    entry.write = this.#deleteProjection(entry, managed);
    this.#join(entry, "sending");
    const settled =
      pending?.promise ?? entry.turn?.settled.promise.then(() => undefined) ?? Promise.resolve();
    settled.catch(() => {});
    return { id: entry.write.id, settled };
  }

  #deleteProjection(entry: Entry, managed: ManagedDelete, storageProblem?: string): Write {
    const { record } = managed.slot;
    const held = this.#managedHolds.has(record.login);
    const { status, stop, discard } = projectDelete(record, {
      enabled: storageProblem === undefined && !entry.stop.signal.aborted,
      awaitingReply: storageProblem === undefined && managed.awaitingReply,
      running: managed.running,
      held,
    });
    const write = {
      ...baseOf(entry.write),
      detail: record,
      pressedAt: record.pressedAt,
      sent: deleteWasSent(record),
      signingOutElsewhere: held,
      managed: { stop, discard },
    };
    if (status === "late") return { ...write, status, stopping: true };
    if (status !== "refused") return { ...write, status };
    return {
      ...write,
      status: "refused",
      refusal: deleteRefusal(record, storageProblem),
      claimed: managed.claimed,
    };
  }

  #retryDelete(entry: Entry, claimed: boolean, press: WritePress): ManagedDeletePress | undefined {
    const { managed, write } = entry;
    if (
      managed === undefined ||
      entry.turn !== undefined ||
      write.status !== "refused" ||
      !canRetryWrite(write.refusal) ||
      signedInLogin(this.#client) !== write.login
    )
      return undefined;
    if (write.login === undefined || this.#signedOutDeletes.has(write.login)) return undefined;
    const next = transitionDelete(managed.slot.record, { type: "retry", pressedAt: Date.now() });
    if (next === undefined) return undefined;
    const saved = this.#kept.replaceManaged(managed.slot, next);
    if (saved === undefined) {
      this.#deleteStorageFailure(entry, managed);
      return undefined;
    }
    entry.stop.abort();
    managed.slot = saved;
    entry.write = { ...write, joined: this.#nextJoin(), retried: true };
    return this.#joinDelete(entry, claimed, press);
  }

  #startDelete(entry: Entry, managed: ManagedDelete, active: Turn): void {
    if (managed.running) return;
    managed.running = true;
    this.#show(entry, this.#deleteProjection(entry, managed));
    const stop = entry.stop.signal;
    const { id, login, key } = managed.slot.record;
    const owns = () => this.#entries.get(entry.write.id) === entry && entry.turn === active;
    const interrupted = () => new WriteRetryCheckError(new SendInterruptedError());
    const finish = (event: DeleteEvent) => {
      if (owns()) this.#applyDelete(entry, managed, event);
    };
    void driveDocumentDelete(
      id,
      { key, login, deadlineMs: KEYED_SEND_ATTEMPT_MS, stopSignal: stop },
      {
        ready: async (deadline) => {
          const waiting = deadline === undefined ? stop : AbortSignal.any([stop, deadline]);
          for (;;) {
            if (!owns() || waiting.aborted) throw interrupted();
            const hold = this.#managedHolds.get(login);
            if (hold === undefined) break;
            const ready = Promise.withResolvers<void>();
            const ended = () => {
              waiting.removeEventListener("abort", ended);
              ready.resolve();
            };
            waiting.addEventListener("abort", ended, { once: true });
            void hold.wait.promise.then(ended);
            await ready.promise;
          }
          if (!this.#starts(entry)) throw interrupted();
          return {
            record: managed.slot.record,
            signal: AbortSignal.any([waiting, this.#deleteCheckSignal(login)]),
          };
        },
        checked: (check) =>
          owns() &&
          !check.signal.aborted &&
          this.#starts(entry) &&
          managed.slot.record === check.record,
        commit: (check) => {
          if (
            !owns() ||
            stop.aborted ||
            managed.slot.record !== check.record ||
            signedInLogin(this.#client) !== login
          )
            throw interrupted();
          if (check.signal.aborted || !this.#starts(entry)) throw new ArtifactDeleteCheckChanged();
          const next = transitionDelete(check.record, { type: "wire" });
          if (next === undefined) throw interrupted();
          const saved = this.#kept.replaceManaged(managed.slot, next);
          if (saved === undefined) {
            this.#deleteStorageFailure(entry, managed);
            throw interrupted();
          }
          managed.slot = saved;
          managed.awaitingReply = true;
          const wire = next.wireRevision;
          return {
            wire,
            receipt: {
              started: () => {
                if (!owns()) return;
                this.#show(entry, this.#deleteProjection(entry, managed));
                this.#goOut(entry);
              },
              routeNotOffered: (error) => {
                if (!owns() || managed.slot.record.wireRevision !== wire || !isNoRoute(error))
                  throw interrupted();
                managed.awaitingReply = false;
                finish({ type: "route", wire });
                if (!owns()) throw interrupted();
              },
            },
          };
        },
        readingBack: (wire) => {
          const { record } = managed.slot;
          if (!owns() || record.wireRevision !== wire) return undefined;
          managed.awaitingReply = false;
          return stop.aborted || !this.#starts(entry)
            ? undefined
            : { record, signal: AbortSignal.any([stop, this.#deleteCheckSignal(login)]) };
        },
        finish,
      }
    );
  }

  #deleteCheckSignal(login: string): AbortSignal {
    let controller = this.#deleteChecks.get(login);
    if (controller === undefined || controller.signal.aborted) {
      controller = new AbortController();
      this.#deleteChecks.set(login, controller);
    }
    return controller.signal;
  }

  #applyDelete(entry: Entry, managed: ManagedDelete, event: DeleteEvent): boolean {
    const next = transitionDelete(managed.slot.record, event);
    if (next === undefined) return false;
    const saved = this.#kept.replaceManaged(managed.slot, next);
    if (saved === undefined) {
      this.#deleteStorageFailure(entry, managed);
      return false;
    }
    managed.slot = saved;
    if (event.type === "revoke" && deleteAbortsReadOnRevoke(next)) entry.stop.abort();
    if (deleteActive(next) || (managed.awaitingReply && event.type === "revoke")) {
      this.#show(entry, this.#deleteProjection(entry, managed));
      return true;
    }
    managed.running = false;
    managed.awaitingReply = false;
    entry.stop.abort();
    if (next.phase === "C") {
      const { turn } = entry;
      entry.turn = undefined;
      this.#replaceDeleteNotice(next);
      this.#kept.removeManaged(saved);
      turn?.settled.resolve(undefined);
      this.#landed(entry, undefined);
    } else {
      this.#endDelete(entry, managed);
      if (deleteIsPrunableCancel(next) && this.#kept.removeManaged(saved)) this.#remove(entry);
      const outcome = event.type === "check" || event.type === "reply" ? event.outcome : undefined;
      if (
        outcome?.kind === "api" &&
        (outcome.status === 401 || outcome.code === DISPATCH_LOGIN_CHANGED)
      ) {
        void askSignInAgain(this.#client);
      }
    }
    return true;
  }

  #endDelete(entry: Entry, managed: ManagedDelete, storageProblem?: string): void {
    const write = this.#deleteProjection(entry, managed, storageProblem);
    if (write.status !== "refused") return;
    const { refusal } = write;
    const { press, turn } = entry;
    entry.press = undefined;
    entry.turn = undefined;
    this.#ended(entry, { refusal });
    this.#show(entry, write);
    press?.reject(refusal);
    turn?.settled.reject(refusal);
    this.#emit({ kind: "refused", write, refusal });
    this.#settleOut(entry, "refused");
    this.#advance(write.target);
  }

  #deleteStorageFailure(entry: Entry, managed: ManagedDelete): void {
    managed.running = false;
    managed.awaitingReply = false;
    this.#kept.managedInactive(entry.write.key);
    entry.stop.abort();
    this.#endDelete(entry, managed, DELETE_CHANGE_NOT_SAVED);
  }

  #revokeDelete(entry: Entry, action: "cancel" | "stop"): boolean {
    const { managed } = entry;
    return (
      managed !== undefined &&
      entry.turn !== undefined &&
      this.#applyDelete(entry, managed, {
        type: "revoke",
        action,
        awaitingReply: managed.awaitingReply,
      })
    );
  }

  #discardDelete(entry: Entry): boolean {
    const { managed, write } = entry;
    if (managed === undefined || write.managed?.discard !== true) return false;
    if (entry.turn !== undefined) {
      if (!this.#revokeDelete(entry, "cancel")) return false;
      if (!this.#entries.has(write.id)) {
        this.#emit({ kind: "discarded", write });
        return true;
      }
    }
    if (!this.#kept.removeManaged(managed.slot)) {
      this.#deleteStorageFailure(entry, managed);
      return false;
    }
    entry.stop.abort();
    this.#remove(entry);
    this.#emit({ kind: "discarded", write });
    this.#advance(write.target);
    return true;
  }

  #replaceDeleteNotice(record: DurableDeleteRecord): void {
    const { replaces, login } = record;
    if (replaces === undefined) return;
    const slot = this.#kept.readManaged(replaces.key, login);
    if (
      slot?.record.revision !== replaces.revision ||
      slot.record.id !== record.id ||
      deleteActive(slot.record) ||
      !this.#kept.removeManaged(slot)
    )
      return;
    const earlier = [...this.#entries.values()].find(
      (entry) => entry.managed?.slot.raw === slot.raw
    );
    if (earlier !== undefined) this.#remove(earlier);
  }

  #restoreDelete(slot: ManagedDeleteSlot, now: number): void {
    const original = slot.record;
    const next = transitionDelete(original, { type: "restore" });
    const saved =
      slot.migrationFailed === true
        ? undefined
        : next === undefined
          ? slot
          : this.#kept.replaceManaged(slot, next);
    const record = saved?.record ?? next ?? original;
    if (record.phase === "C" || deleteIsPrunableCancel(record)) {
      if (record.phase === "C") this.#replaceDeleteNotice(record);
      if (saved !== undefined) this.#kept.removeManaged(saved);
      return;
    }
    const entry = this.#deleteEntry(saved ?? slot, true);
    const managed = entry.managed;
    if (managed === undefined) return;
    this.#entries.set(entry.write.id, entry);
    entry.stop.abort();
    this.#show(
      entry,
      this.#deleteProjection(
        entry,
        managed,
        saved === undefined ? DELETE_CHANGE_NOT_SAVED : undefined
      )
    );
    if (
      saved === undefined ||
      !deleteCanVerifyOnRestore(original, record) ||
      !resumesOnItsOwn(record.pressedAt, now) ||
      !this.#starts(entry)
    )
      return;
    const proof = new AbortController();
    entry.stop = proof;
    const signal = AbortSignal.any([
      proof.signal,
      this.#deleteCheckSignal(record.login),
      AbortSignal.timeout(KEYED_SEND_ATTEMPT_MS),
    ]);
    void verifySavedDelete(record, signal).then(
      (confirmed) => {
        if (
          confirmed &&
          !signal.aborted &&
          this.#entries.get(entry.write.id) === entry &&
          managed.slot === saved &&
          entry.turn === undefined &&
          this.#starts(entry)
        ) {
          this.#applyDelete(entry, managed, { type: "proof" });
        }
      },
      () => {}
    );
  }

  resume(login: string): void {
    const ordinary = !this.#resumed;
    const managed = !this.#managedLoaded.has(login);
    if (!ordinary && !managed) return;
    this.#resumed = true;
    this.#managedLoaded.add(login);
    const now = Date.now();
    const held = new Set([...this.#entries.values()].map((entry) => entry.write.key));
    const loaded = this.#kept.load(
      login,
      (slot) => {
        if (managed && !held.has(slot.record.key)) this.#restoreDelete(slot, now);
      },
      ordinary
    );
    if (!ordinary) return;
    for (const saved of loaded) {
      if (held.has(saved.key)) continue;
      const kept = adoptedByItsKind(saved);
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
    if (kind.resume !== undefined) attempt = kind.resume(detail, request, kept.sent);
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
    if (entry.managed === undefined) this.#goOut(entry);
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
    if (entry.managed !== undefined)
      return (
        login !== undefined &&
        signedInLogin(this.#client) === login &&
        !this.#managedHolds.has(login) &&
        !this.#signingOut.has(login) &&
        !this.#signedOutDeletes.has(login)
      );
    return (
      entry.endsWithSession ||
      login === undefined ||
      !(this.#signingOut.has(login) || this.#signingOutElsewhere.has(login))
    );
  }

  #start(entry: Entry): void {
    const { turn } = entry;
    if (turn === undefined) return;
    if (entry.managed !== undefined) {
      this.#startDelete(entry, entry.managed, turn);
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
      const stopping = isStopping(entry.write);
      if (stopping || !this.#starts(entry)) {
        entry.held = false;
        const { key, unseen } = entry.write;
        const carried = this.#carried.get(key);
        const refusal = stopping
          ? refusalFrom(
              { kind: "interrupted" },
              key,
              carried === undefined ? null : { ...entry.request, method: carried },
              Date.now(),
              unseen
            )
          : new SendStoppedError();
        turn.settled.reject(refusal);
        this.#rejoin(entry, refusal);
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
    const attempt: Attempt<unknown> = (bounds) =>
      alreadyDone === undefined
        ? entry.attempt(bounds)
        : removedEvenIfGone(entry.attempt(bounds), alreadyDone);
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
            const fellBack = !isStopping(entry.write) && this.#fallBack(entry, refusal);
            if (fellBack && !held) {
              if (!stop.signal.aborted) return decided();
              refusal = endingOf(new SendStoppedError(), entry.write.unseen, entry.request);
            }
            if (held && !isStopping(entry.write) && (fellBack || retriesUnderItsKey(refusal))) {
              this.#rejoin(entry, refusal);
            } else {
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
    if (entry.managed !== undefined) return;
    if (entry.endsWithSession) {
      const { login } = entry.write;
      if (login !== undefined) this.expectManagedIdentity(login, entry.managedSignOut);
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

  #rejoin(entry: Entry, refusal: Error): void {
    if (isStopping(entry.write)) {
      this.#refused(entry, refusal);
      return;
    }
    const late = entry.write.status === "late";
    entry.stop = new AbortController();
    entry.write = { ...baseOf(entry.write), status: "queued" };
    this.#join(entry, late ? "late" : "sending");
  }

  #landed(entry: Entry, answer: unknown): void {
    this.#ended(entry, { answer });
    const kind = kinds.get(entry.write.kind);
    const awaited = entry.press !== undefined;
    entry.press?.resolve(answer);
    entry.press = undefined;
    if (entry.endsWithSession && answer !== null && entry.write.login !== undefined) {
      this.resolveManagedHold(entry.write.login, entry.managedSignOut, null);
    }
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

  #signOutEnded({ endsWithSession, managedSignOut, write }: Entry): void {
    if (endsWithSession && write.login !== undefined && this.#signingOut.delete(write.login)) {
      const hold = this.#managedHolds.get(write.login);
      if (hold !== undefined && (hold.generation === managedSignOut || hold.verifySame)) {
        void this.verifyManagedIdentity(write.login, hold.generation);
      }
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
    const entries = [...this.#entries.values()].filter(
      (entry) => entry.managed === undefined && gone(entry.write.login)
    );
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
    if (entry.managed !== undefined) {
      this.#kept.managedInactive(entry.write.key);
      return;
    }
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
    if (entry.managed !== undefined) return;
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
    const kept = this.#kept.keep({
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
    });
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
        this.#entries.get(entry.write.id) === entry &&
        (entry.managed === undefined ||
          this.#deleteViewer === undefined ||
          entry.write.login === this.#deleteViewer)
          ? entry.write
          : undefined,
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

export function captureManagedIdentityRead(client: QueryClient) {
  return stores.get(client)?.managedIdentityRead();
}

export function writesOf(client: QueryClient): Writes {
  let store = stores.get(client);
  if (store === undefined) {
    store = new Writes(client);
    stores.set(client, store);
  }
  return store;
}

export function watchWriteStores(watch: ((store: Writes) => void) | undefined): void {
  watcher = watch;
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
