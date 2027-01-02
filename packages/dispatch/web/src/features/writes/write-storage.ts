import { DISPATCH_LIVE_VIEW_MESSAGE_SOURCE } from "@legion/contracts/dispatch-api-limits";

import {
  ApiError,
  alwaysUnderKey,
  goesUnderKey,
  type SentRequest,
  WRITE_METHODS,
  type WriteMethod,
  type WriteRequest,
} from "../../api/client";
import {
  DiscardRefusedError,
  endingOfRequest,
  isKeyOfAnotherRequest,
  KEPT_SEND_RESUME_MS,
  keySpent,
  leftOpenBy,
  SendAnewError,
  SendExpiredError,
  SendInterruptedError,
  SendStoppedError,
  stoppedErrorFor,
  type Unseen,
} from "./keyed-write";
import {
  indexedDbReplayLedger,
  type ReplayLedger,
  type ReplayStamp,
  replayNow,
} from "./replay-ledger";
import {
  entryNames,
  pageStorage,
  readEntry,
  removeEntry,
  retriedOnce,
  type Shape,
  shape,
} from "./tab-storage";
import { DEFAULT_MADE } from "./write-words";

const ENTRY_PREFIX = "dispatch.write:";
const REPLAY_PREFIX = "dispatch.write-replay:";
const STAGED_RETRY_PREFIX = "dispatch.write-retry:";
const CANCELED_RECOVERY = "null";
const replayMarkerShape = shape.record({ login: shape.string, at: shape.number });

const FORMAT_VERSION = 1;

export { KEPT_SEND_RESUME_MS };

export function resumesOnItsOwn(pressedAt: number, now = Date.now()): boolean {
  return now - pressedAt <= KEPT_SEND_RESUME_MS;
}

export const PRESENTATIONS = ["composer", "indicator", "quiet"] as const;

export type Presentation = (typeof PRESENTATIONS)[number];

export type KeptRefusal =
  | { readonly kind: "interrupted"; readonly notDiscarded?: true }
  | { readonly kind: "stopped" }
  | {
      readonly kind: "api";
      readonly status: number;
      readonly code: string | null;
      readonly message: string;
      readonly beforeKey?: boolean | undefined;
      readonly changesReason?: string | undefined;
      readonly refusal?: string | undefined;
    }
  | { readonly kind: "error"; readonly message: string };

export type KeptState =
  | { readonly status: "queued" }
  | { readonly status: "sending" }
  | { readonly status: "late"; readonly stopping: boolean }
  | { readonly status: "refused"; readonly refusal: KeptRefusal };

export type KeptField =
  | { readonly name: string; readonly value: string }
  | { readonly name: string; readonly file: true };

export type KeptRequest = Pick<
  WriteRequest,
  "ifMatch" | "issueComposer" | "messageSource" | "method" | "path" | "repeatActsAgain"
> &
  ({ readonly body?: unknown } | { readonly form: readonly KeptField[] });

export interface KeptWrite {
  readonly key: string;
  readonly kind: string;
  readonly login: string;
  readonly label: string;
  readonly presentation: Presentation;
  readonly target: string | null;
  readonly pressedAt: number;
  readonly firstPressedAt?: number;
  readonly draftPressedAt?: number;
  readonly replaySince?: number;
  readonly replayPermit?: number;
  readonly stagedFor?: string;
  readonly state: KeptState;
  readonly request: KeptRequest | null;
  readonly sent: boolean;
  readonly carried: WriteMethod | null;
  readonly unseen?: Unseen;
  readonly issue?: string | null;
  readonly keyed: boolean;
  readonly made: string;
  readonly subject?: string;
  readonly about?: string;
  readonly done?: readonly string[];
  readonly detail: unknown;
}

const keptRefusalShape = shape.either(
  shape.record({
    kind: shape.oneOf("interrupted"),
    notDiscarded: shape.optional(shape.oneOf(true)),
  }),
  shape.record({ kind: shape.oneOf("stopped") }),
  shape.record({
    beforeKey: shape.optional(shape.boolean),
    changesReason: shape.optional(shape.string),
    code: shape.nullable(shape.string),
    kind: shape.oneOf("api"),
    message: shape.string,
    refusal: shape.optional(shape.string),
    status: shape.number,
  }),
  shape.record({ kind: shape.oneOf("error"), message: shape.string })
) satisfies Shape<KeptRefusal>;

const keptStateShape = shape.either(
  shape.record({ status: shape.oneOf("queued", "sending") }),
  shape.record({ status: shape.oneOf("late"), stopping: shape.boolean }),
  shape.record({ refusal: keptRefusalShape, status: shape.oneOf("refused") })
) satisfies Shape<KeptState>;

const keptFieldShape = shape.either(
  shape.record({ name: shape.string, value: shape.string }),
  shape.record({ file: shape.oneOf(true), name: shape.string })
) satisfies Shape<KeptField>;

const keptRequestFields = {
  ifMatch: shape.optional(shape.string),
  issueComposer: shape.optional(shape.oneOf(true)),
  messageSource: shape.optional(shape.oneOf(DISPATCH_LIVE_VIEW_MESSAGE_SOURCE)),
  method: shape.oneOf(...WRITE_METHODS),
  path: shape.string,
  repeatActsAgain: shape.optional(shape.oneOf(true)),
};

const keptRequestShape = shape.either(
  shape.record({ ...keptRequestFields, form: shape.array(keptFieldShape) }),
  shape.record({ ...keptRequestFields, body: shape.unknown })
) satisfies Shape<KeptRequest>;

type KeptEntry = Omit<KeptWrite, "carried" | "keyed" | "made"> & {
  readonly carried?: WriteMethod | null;
  readonly keyed?: boolean;
  readonly made?: string;
  readonly version: typeof FORMAT_VERSION;
};

const keptEntryShape = shape.record({
  about: shape.optional(shape.string),
  carried: shape.optional(shape.nullable(shape.oneOf(...WRITE_METHODS))),
  detail: shape.unknown,
  done: shape.optional(shape.array(shape.string)),
  draftPressedAt: shape.optional(shape.number),
  issue: shape.optional(shape.nullable(shape.string)),
  key: shape.string,
  keyed: shape.optional(shape.boolean),
  kind: shape.string,
  label: shape.string,
  login: shape.string,
  made: shape.optional(shape.string),
  presentation: shape.oneOf(...PRESENTATIONS),
  firstPressedAt: shape.optional(shape.number),
  pressedAt: shape.number,
  replayPermit: shape.optional(shape.number),
  replaySince: shape.optional(shape.number),
  request: shape.nullable(keptRequestShape),
  sent: shape.boolean,
  stagedFor: shape.optional(shape.string),
  state: keptStateShape,
  subject: shape.optional(shape.string),
  target: shape.nullable(shape.string),
  unseen: shape.optional(shape.oneOf("elsewhere", "under-key")),
  version: shape.oneOf(FORMAT_VERSION),
}) satisfies Shape<KeptEntry>;

export function keptRefusal(error: Error): KeptRefusal {
  if (error instanceof DiscardRefusedError) return { kind: "interrupted", notDiscarded: true };
  if (error instanceof SendInterruptedError) return { kind: "interrupted" };
  if (error instanceof SendStoppedError) return { kind: "stopped" };
  if (error instanceof ApiError) {
    const { beforeKey, changesReason, code = null, message, refusal, status } = error;
    return { beforeKey, changesReason, code, kind: "api", message, refusal, status };
  }
  return { kind: "error", message: error.message };
}

export function refusalFrom(
  kept: KeptRefusal,
  key: string,
  carried: SentRequest | null,
  now: number,
  unseen?: Unseen,
  planned: SentRequest | null = carried
): Error {
  const refusal = endingOfRequest(
    rebuiltRefusal(kept, key, carried, now, unseen, planned),
    planned
  );
  const open = isKeyOfAnotherRequest(refusal) ? "elsewhere" : unseen;
  return open === undefined ? refusal : leftOpenBy(refusal, open);
}

function rebuiltRefusal(
  kept: KeptRefusal,
  key: string,
  carried: SentRequest | null,
  now: number,
  unseen: Unseen | undefined,
  planned: SentRequest | null
): Error {
  switch (kept.kind) {
    case "interrupted":
    case "stopped":
      if (keySpent(carried, key, now)) return new SendExpiredError(carried);
      if (kept.kind === "interrupted" && kept.notDiscarded === true)
        return new DiscardRefusedError();
      if (carried !== null) return stoppedErrorFor(carried);
      if (unseen === "elsewhere") return new SendAnewError();
      return kept.kind === "interrupted" ? new SendInterruptedError() : stoppedErrorFor(planned);
    case "api":
      return new ApiError(
        kept.status,
        {
          changes_reason: kept.changesReason,
          code: kept.code ?? undefined,
          error: kept.message,
          refusal: kept.refusal,
        },
        undefined,
        undefined,
        kept.beforeKey ?? unseen !== undefined
      );
    case "error":
      return new Error(kept.message);
  }
}

export function keptRequest({ body, ...request }: WriteRequest): KeptRequest {
  if (body === undefined) return request;
  if (!(body instanceof FormData)) return { ...request, body };
  const form: KeptField[] = [];
  for (const [name, value] of body) {
    form.push(typeof value === "string" ? { name, value } : { file: true, name });
  }
  return { ...request, form };
}

function sentWithoutTheKeyItsRouteReads(
  { request }: Pick<KeptWrite, "request">,
  carried: WriteMethod | null,
  keyed: boolean
): boolean {
  return (
    !keyed &&
    request !== null &&
    carried !== null &&
    !alwaysUnderKey(carried) &&
    goesUnderKey({ method: carried, path: request.path })
  );
}

function refusedOutright(state: KeptState): boolean {
  return (
    state.status === "refused" && (state.refusal.kind === "api" || state.refusal.kind === "error")
  );
}

export function requestFrom(kept: KeptRequest, file?: File): WriteRequest | undefined {
  if (!("form" in kept)) return kept;
  const { form, ...request } = kept;
  const body = new FormData();
  for (const field of form) {
    if ("value" in field) body.append(field.name, field.value);
    else if (file === undefined) return undefined;
    else body.append(field.name, file);
  }
  return { ...request, body };
}

export class WriteStorage {
  readonly #storage: Storage | undefined;
  readonly #unload: EventTarget;
  readonly #ledger: ReplayLedger;
  readonly #unconfirmed = new Set<string>();
  #retired = false;
  #leavingToSignIn = false;

  constructor(storage: Storage | undefined, unload: EventTarget, ledger: ReplayLedger) {
    this.#storage = storage;
    this.#unload = unload;
    this.#ledger = ledger;
  }

  static #settled(write: Pick<KeptWrite, "presentation" | "state">, kept: boolean): boolean {
    return write.presentation === "quiet" || (kept && write.state.status === "refused");
  }

  keep(write: KeptWrite): boolean;
  keep(
    write: KeptWrite,
    options: { keepRefusedLabel: boolean; separateReplay: boolean; stagedFor?: string }
  ): boolean | "label";
  keep(
    write: KeptWrite,
    {
      keepRefusedLabel = false,
      separateReplay = false,
      stagedFor,
    }: {
      keepRefusedLabel?: boolean;
      separateReplay?: boolean;
      stagedFor?: string;
    } = {}
  ): boolean | "label" {
    if (this.#retired || (stagedFor !== undefined && write.request === null)) return false;
    const name =
      stagedFor === undefined
        ? `${ENTRY_PREFIX}${write.key}`
        : `${STAGED_RETRY_PREFIX}${stagedFor}`;
    const stopping = write.state.status === "late" && write.state.stopping;
    const saved =
      this.#storage !== undefined && (write.request === null || stopping)
        ? readEntry(this.#storage, name)
        : undefined;
    const previous = keptEntryShape(saved) && saved.login === write.login ? saved : undefined;
    let snapshot: KeptWrite | KeptEntry = write;
    if (write.request === null && previous?.request != null) {
      const stopped = write.state.status === "refused" && write.state.refusal.kind === "stopped";
      if (!stopping && !stopped) {
        this.#confirm(write.key, WriteStorage.#settled(write, false));
        return false;
      }
      snapshot = { ...previous, state: write.state };
    }
    const state: KeptState = stopping
      ? { status: "refused", refusal: { kind: "stopped" } }
      : snapshot.state;
    const replayPermit =
      stagedFor === undefined &&
      separateReplay &&
      snapshot.request !== null &&
      snapshot.sent &&
      state.status !== "refused"
        ? snapshot.replaySince
        : undefined;
    const replayName = `${REPLAY_PREFIX}${write.key}`;
    const storage = this.#storage;
    if (separateReplay && stopping) removeEntry(storage, replayName);
    if (storage !== undefined && replayPermit !== undefined) {
      const marker = readEntry(storage, replayName);
      if (
        !replayMarkerShape(marker) ||
        marker.login !== write.login ||
        marker.at !== replayPermit
      ) {
        try {
          storage.setItem(replayName, JSON.stringify({ login: write.login, at: replayPermit }));
        } catch {}
      }
    }
    const record = separateReplay
      ? { ...snapshot, replaySince: undefined, replayPermit }
      : snapshot;
    let kept = this.#storage !== undefined;
    let keptLabel = false;
    try {
      storage?.setItem(name, JSON.stringify({ ...record, state, version: FORMAT_VERSION }));
    } catch {
      kept = false;
      if (stopping) {
        const fallback = separateReplay || previous?.request == null ? record : previous;
        try {
          this.#storage?.setItem(
            name,
            JSON.stringify({ ...fallback, state, version: FORMAT_VERSION })
          );
          kept = this.#storage !== undefined;
        } catch {}
      } else if (
        keepRefusedLabel &&
        write.request !== null &&
        state.status === "refused" &&
        state.refusal.kind === "api"
      ) {
        const refusal = { ...state.refusal, message: "Reload to recover your Search draft." };
        try {
          this.#storage?.setItem(
            name,
            JSON.stringify({
              ...record,
              carried: null,
              request: null,
              sent: false,
              state: { status: "refused", refusal },
              version: FORMAT_VERSION,
            })
          );
          keptLabel = this.#storage !== undefined;
        } catch {}
      }
    }
    if (separateReplay && (kept || keptLabel) && replayPermit === undefined) {
      removeEntry(storage, replayName);
    }
    if (stagedFor === undefined)
      this.#confirm(write.key, WriteStorage.#settled(write, kept || keptLabel));
    return keptLabel ? "label" : kept;
  }

  async takeReplayPermit(
    key: string,
    login: string,
    expected: number,
    pressedAt: number
  ): Promise<boolean> {
    const storage = this.#storage;
    if (storage === undefined) return false;
    const name = `${REPLAY_PREFIX}${key}`;
    const marker = readEntry(storage, name);
    if (!(replayMarkerShape(marker) && marker.login === login && marker.at === expected)) {
      return false;
    }
    if (!this.disableReplay(key)) return false;
    return this.#ledger.take(key, login, { clock: expected, wall: pressedAt }, replayNow());
  }

  fenceReplays(login: string): void {
    if (this.#retired) return;
    void this.#ledger.signedOut(login, replayNow());
  }

  mayReplay(key: string, login: string, stamp: ReplayStamp): Promise<boolean> {
    if (this.#storage === undefined || this.#retired) return Promise.resolve(false);
    return this.#ledger.mayReplay(key, login, stamp);
  }

  closeReplays(key: string): boolean {
    if (this.#storage === undefined) return true;
    if (this.#retired) return false;
    return this.#ledger.close(key, replayNow());
  }

  disableReplay(key: string): boolean {
    return this.#removeVerified(`${REPLAY_PREFIX}${key}`);
  }

  hasSavedRequest(key: string): boolean | undefined {
    const storage = this.#storage;
    if (storage === undefined) return false;
    const entry = readEntry(storage, `${ENTRY_PREFIX}${key}`);
    return entry === undefined ? undefined : keptEntryShape(entry) && entry.request !== null;
  }

  #removeVerified(name: string, inactive?: string): boolean {
    const storage = this.#storage;
    if (storage === undefined) return true;
    let saved: string | null | undefined;
    try {
      saved = retriedOnce(() => storage.getItem(name));
    } catch {}
    if (saved === null) return true;
    const alreadyInactive = saved !== undefined && saved === inactive;
    try {
      retriedOnce(() => storage.removeItem(name));
      return alreadyInactive || storage.getItem(name) === null;
    } catch {
      return alreadyInactive;
    }
  }

  discardStagedRetry(key: string): boolean {
    return this.#removeVerified(`${STAGED_RETRY_PREFIX}${key}`, CANCELED_RECOVERY);
  }

  abandonStagedRetry(key: string): boolean {
    return this.#cancelRecovery(`${STAGED_RETRY_PREFIX}${key}`);
  }

  discardSaved(key: string, stagedFor?: string, replaced: readonly string[] = []): boolean {
    if (!replaced.every((name) => this.#cancelRecovery(`${ENTRY_PREFIX}${name}`))) return false;
    const active = `${ENTRY_PREFIX}${key}`;
    if (stagedFor === undefined) {
      return this.#cancelRecovery(`${STAGED_RETRY_PREFIX}${key}`) && this.#cancelRecovery(active);
    }
    return (
      this.#cancelRecovery(`${ENTRY_PREFIX}${stagedFor}`) &&
      this.#cancelRecovery(active) &&
      this.#cancelRecovery(`${STAGED_RETRY_PREFIX}${stagedFor}`)
    );
  }

  #cancelRecovery(name: string): boolean {
    if (this.#removeVerified(name, CANCELED_RECOVERY)) return true;
    try {
      retriedOnce(() => this.#storage?.setItem(name, CANCELED_RECOVERY));
    } catch {
      return false;
    }
    return true;
  }

  #disarmReplay(key: string): void {
    if (this.#cancelRecovery(`${REPLAY_PREFIX}${key}`)) return;
    const storage = this.#storage;
    if (storage === undefined) return;
    const name = `${ENTRY_PREFIX}${key}`;
    const entry = readRetried(storage, name);
    if (entry !== undefined) {
      if (!keptEntryShape(entry) || entry.replayPermit === undefined) return;
      try {
        retriedOnce(() =>
          storage.setItem(name, JSON.stringify({ ...entry, replayPermit: undefined }))
        );
        return;
      } catch {}
    }
    this.#cancelRecovery(name);
  }

  promoteStagedRetry(key: string, stagedFor: string): boolean {
    const storage = this.#storage;
    if (storage === undefined) return false;
    const name = `${ENTRY_PREFIX}${key}`;
    const staged = readEntry(storage, `${STAGED_RETRY_PREFIX}${stagedFor}`);
    if (staged === null) {
      const active = readEntry(storage, name);
      return (
        keptEntryShape(active) &&
        active.key === key &&
        active.stagedFor === stagedFor &&
        active.request !== null
      );
    }
    if (!keptEntryShape(staged) || staged.key !== key || staged.request === null) return false;
    try {
      storage.setItem(name, JSON.stringify({ ...staged, stagedFor }));
    } catch {
      return false;
    }
    return this.discardStagedRetry(stagedFor);
  }

  releaseForRetry(key: string): void {
    this.#remove(key);
    this.#confirm(key, true);
  }

  #remove(key: string): void {
    removeEntry(this.#storage, `${REPLAY_PREFIX}${key}`);
    removeEntry(this.#storage, `${ENTRY_PREFIX}${key}`);
  }

  keepNothing(
    write: Pick<KeptWrite, "key" | "presentation" | "state">,
    preservePrevious = false
  ): void {
    if (this.#retired) return;
    if (!preservePrevious && this.discardStagedRetry(write.key)) this.#remove(write.key);
    this.#confirm(write.key, WriteStorage.#settled(write, false));
  }

  forget(key: string): void {
    if (this.#retired) return;
    if (this.discardStagedRetry(key)) {
      this.#disarmReplay(key);
      this.#cancelRecovery(`${ENTRY_PREFIX}${key}`);
    } else this.#disarmReplay(key);
    this.#confirm(key, true);
  }

  holds(key: string): boolean {
    return this.#storage !== undefined && readEntry(this.#storage, `${ENTRY_PREFIX}${key}`) != null;
  }

  forgetWritesOf(gone: (login: string) => boolean): void {
    const storage = this.#storage;
    if (storage === undefined) return;
    for (const name of entryNames(storage, ENTRY_PREFIX)) {
      const entry = readEntry(storage, name);
      if (keptEntryShape(entry) && gone(entry.login)) {
        this.forget(name.slice(ENTRY_PREFIX.length));
      }
    }
  }

  holdsUnconfirmed(): boolean {
    return this.#unconfirmed.size > 0;
  }

  load(login: string): KeptWrite[] {
    const storage = this.#storage;
    if (storage === undefined || this.#retired) return [];
    const loaded = new Map<string, KeptWrite>();
    const restore = (entry: KeptEntry, stagedFor = entry.stagedFor) => {
      const { carried: keptCarried, made, subject, version: _version, ...write } = entry;
      const derived = write.sent && write.request !== null ? write.request.method : null;
      const carried = keptCarried === undefined ? derived : keptCarried;
      const method = write.request?.method ?? carried;
      const keyed = write.keyed ?? (method === null || alwaysUnderKey(method));
      const withoutKey = sentWithoutTheKeyItsRouteReads(write, carried, keyed);
      const unseen = withoutKey && !refusedOutright(write.state) ? "elsewhere" : write.unseen;
      loaded.set(write.key, {
        ...write,
        carried: withoutKey ? null : carried,
        keyed,
        made: made ?? DEFAULT_MADE,
        ...(subject === undefined ? {} : { subject }),
        ...(unseen === undefined ? {} : { unseen }),
        ...(stagedFor === undefined ? {} : { stagedFor }),
      });
    };
    for (const name of entryNames(storage, ENTRY_PREFIX)) {
      const key = name.slice(ENTRY_PREFIX.length);
      const entry = readRetried(storage, name, null);
      if (entry === undefined) {
        const marker = readRetried(storage, `${REPLAY_PREFIX}${key}`);
        if (marker === undefined || (replayMarkerShape(marker) && marker.login !== login)) {
          this.#disarmReplay(key);
        }
        continue;
      }
      if (
        !keptEntryShape(entry) ||
        `${ENTRY_PREFIX}${entry.key}` !== name ||
        entry.login !== login
      ) {
        this.#disarmReplay(key);
        this.#cancelRecovery(name);
        continue;
      }
      restore(entry);
    }
    for (const name of entryNames(storage, STAGED_RETRY_PREFIX)) {
      const stagedFor = name.slice(STAGED_RETRY_PREFIX.length);
      const entry = readRetried(storage, name, null);
      if (entry === undefined) continue;
      if (!keptEntryShape(entry) || entry.login !== login) {
        this.discardStagedRetry(stagedFor);
        continue;
      }
      if (loaded.has(entry.key) || loaded.has(stagedFor)) continue;
      const original = readRetried(storage, `${ENTRY_PREFIX}${stagedFor}`, null);
      if (original !== undefined && (!keptEntryShape(original) || original.request === null)) {
        restore(entry, stagedFor);
      }
    }
    return [...loaded.values()].sort((a, b) => a.pressedAt - b.pressedAt);
  }

  dropLogin(login: string): void {
    this.fenceReplays(login);
    const storage = this.#storage;
    if (storage === undefined || this.#retired) return;
    const replayOwners = new Map<string, string>();
    for (const name of entryNames(storage, REPLAY_PREFIX)) {
      const marker = readEntry(storage, name);
      if (!replayMarkerShape(marker)) continue;
      replayOwners.set(name.slice(REPLAY_PREFIX.length), marker.login);
      if (marker.login === login) this.#cancelRecovery(name);
    }
    for (const name of entryNames(storage, STAGED_RETRY_PREFIX)) {
      const entry = readRetried(storage, name);
      if (keptEntryShape(entry) && entry.login === login) this.#cancelRecovery(name);
    }
    for (const name of entryNames(storage, ENTRY_PREFIX)) {
      const entry = readRetried(storage, name);
      const key = name.slice(ENTRY_PREFIX.length);
      const owner = keptEntryShape(entry) ? entry.login : replayOwners.get(key);
      if (owner === login) this.forget(key);
      else if (entry === undefined && owner === undefined) this.#disarmReplay(key);
    }
  }

  clear(): void {
    if (this.#retired) return;
    this.#dropAll();
  }

  retire(): void {
    this.#retired = true;
    this.#dropAll();
  }

  #dropAll(): void {
    if (this.#unconfirmed.size > 0) {
      this.#unload.removeEventListener("beforeunload", this.#confirmLeaving);
    }
    this.#unconfirmed.clear();
    const storage = this.#storage;
    if (storage === undefined) return;
    for (const name of entryNames(storage, STAGED_RETRY_PREFIX)) this.#cancelRecovery(name);
    for (const name of entryNames(storage, ENTRY_PREFIX)) {
      if (this.discardStagedRetry(name.slice(ENTRY_PREFIX.length))) this.#cancelRecovery(name);
    }
    for (const name of entryNames(storage, REPLAY_PREFIX)) {
      this.#disarmReplay(name.slice(REPLAY_PREFIX.length));
    }
  }

  #confirm(key: string, confirmed: boolean): void {
    const before = this.#unconfirmed.size;
    if (confirmed) this.#unconfirmed.delete(key);
    else this.#unconfirmed.add(key);
    if (before === 0 && this.#unconfirmed.size > 0) {
      this.#unload.addEventListener("beforeunload", this.#confirmLeaving);
    } else if (before > 0 && this.#unconfirmed.size === 0) {
      this.#unload.removeEventListener("beforeunload", this.#confirmLeaving);
    }
  }

  letLeave(): void {
    if (this.#leavingToSignIn) return;
    this.#leavingToSignIn = true;
    const staying = () => {
      this.#leavingToSignIn = false;
      for (const type of STAYING) this.#unload.removeEventListener(type, staying, true);
    };
    for (const type of STAYING) this.#unload.addEventListener(type, staying, true);
  }

  readonly #confirmLeaving = (event: Event): void => {
    if (this.#leavingToSignIn) return;
    event.preventDefault();
    (event as BeforeUnloadEvent).returnValue = true;
  };
}

const STAYING = ["keydown", "pageshow", "pointerdown"] as const;

function readRetried(storage: Storage, name: string, invalid?: null): unknown {
  const entry = readEntry(storage, name, invalid);
  return entry === undefined ? readEntry(storage, name, invalid) : entry;
}

let pageWrites: WriteStorage | undefined;

export function writeStorage(): WriteStorage {
  pageWrites ??= new WriteStorage(pageStorage(), window, indexedDbReplayLedger());
  return pageWrites;
}

export function resetWriteStorage(): void {
  pageWrites?.retire();
  pageWrites = undefined;
}
