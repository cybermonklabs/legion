import { DISPATCH_LIVE_VIEW_MESSAGE_SOURCE } from "@legion/contracts/dispatch-api-limits";

import {
  ApiError,
  goesUnderKey,
  type SentRequest,
  WRITE_METHODS,
  type WriteMethod,
  type WriteRequest,
} from "../../api/client";
import {
  keySpent,
  leftOpenBy,
  SendAnewError,
  SendExpiredError,
  SendInterruptedError,
  SendStoppedError,
  stoppedErrorFor,
  type Unseen,
} from "./keyed-write";
import { entryNames, pageStorage, readEntry, removeEntry, type Shape, shape } from "./tab-storage";
import { DEFAULT_MADE } from "./write-words";

const ENTRY_PREFIX = "dispatch.write:";

const FORMAT_VERSION = 1;

export const KEPT_SEND_RESUME_MS = 5 * 60_000;

export function resumesOnItsOwn(pressedAt: number, now = Date.now()): boolean {
  return now - pressedAt <= KEPT_SEND_RESUME_MS;
}

export const PRESENTATIONS = ["composer", "indicator", "quiet"] as const;

export type Presentation = (typeof PRESENTATIONS)[number];

export type KeptRefusal =
  | { readonly kind: "interrupted" }
  | { readonly kind: "stopped" }
  | {
      readonly kind: "api";
      readonly status: number;
      readonly code: string | null;
      readonly message: string;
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
  "ifMatch" | "issueComposer" | "messageSource" | "method" | "path" | "underKey"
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
  readonly draftPressedAt?: number;
  readonly replaySince?: number;
  readonly state: KeptState;
  readonly request: KeptRequest | null;
  readonly sent: boolean;
  readonly carried: WriteMethod | null;
  readonly unseen?: Unseen;
  readonly issue?: string | null;
  readonly keyed: boolean;
  readonly made: string;
  readonly subject?: string;
  readonly detail: unknown;
}

const keptRefusalShape = shape.either(
  shape.record({ kind: shape.oneOf("interrupted", "stopped") }),
  shape.record({
    code: shape.nullable(shape.string),
    kind: shape.oneOf("api"),
    message: shape.string,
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
  underKey: shape.optional(shape.oneOf(true)),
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
  carried: shape.optional(shape.nullable(shape.oneOf(...WRITE_METHODS))),
  detail: shape.unknown,
  draftPressedAt: shape.optional(shape.number),
  issue: shape.optional(shape.nullable(shape.string)),
  key: shape.string,
  keyed: shape.optional(shape.boolean),
  kind: shape.string,
  label: shape.string,
  login: shape.string,
  made: shape.optional(shape.string),
  presentation: shape.oneOf(...PRESENTATIONS),
  pressedAt: shape.number,
  replaySince: shape.optional(shape.number),
  request: shape.nullable(keptRequestShape),
  sent: shape.boolean,
  state: keptStateShape,
  subject: shape.optional(shape.string),
  target: shape.nullable(shape.string),
  unseen: shape.optional(shape.oneOf("elsewhere", "under-key")),
  version: shape.oneOf(FORMAT_VERSION),
}) satisfies Shape<KeptEntry>;

export function keptRefusal(error: Error): KeptRefusal {
  if (error instanceof SendInterruptedError) return { kind: "interrupted" };
  if (error instanceof SendStoppedError) return { kind: "stopped" };
  if (error instanceof ApiError) {
    return { code: error.code ?? null, kind: "api", message: error.message, status: error.status };
  }
  return { kind: "error", message: error.message };
}

export function refusalFrom(
  kept: KeptRefusal,
  key: string,
  carried: SentRequest | null,
  now: number,
  unseen?: Unseen
): Error {
  const refusal = rebuiltRefusal(kept, key, carried, now, unseen);
  return unseen === undefined ? refusal : leftOpenBy(refusal, unseen);
}

function rebuiltRefusal(
  kept: KeptRefusal,
  key: string,
  carried: SentRequest | null,
  now: number,
  unseen: Unseen | undefined
): Error {
  switch (kept.kind) {
    case "interrupted":
    case "stopped":
      if (keySpent(carried, key, now)) return new SendExpiredError();
      if (carried !== null) return stoppedErrorFor(carried);
      if (unseen === "elsewhere") return new SendAnewError();
      return kept.kind === "interrupted" ? new SendInterruptedError() : new SendStoppedError();
    case "api":
      return new ApiError(kept.status, { code: kept.code ?? undefined, error: kept.message });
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
  readonly #unconfirmed = new Set<string>();
  #retired = false;
  #leavingToSignIn = false;

  constructor(storage: Storage | undefined, unload: EventTarget) {
    this.#storage = storage;
    this.#unload = unload;
  }

  static #settled(write: Pick<KeptWrite, "presentation" | "state">, kept: boolean): boolean {
    return write.presentation === "quiet" || (kept && write.state.status === "refused");
  }

  keep(write: KeptWrite): boolean;
  keep(write: KeptWrite, retainRefusedLabel: boolean): boolean | "label";
  keep(write: KeptWrite, retainRefusedLabel = false): boolean | "label" {
    if (this.#retired) return false;
    const name = `${ENTRY_PREFIX}${write.key}`;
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
    let kept = this.#storage !== undefined;
    let keptLabel = false;
    try {
      this.#storage?.setItem(name, JSON.stringify({ ...snapshot, state, version: FORMAT_VERSION }));
    } catch {
      kept = false;
      if (stopping) {
        const fallback = previous?.request == null ? snapshot : previous;
        try {
          this.#storage?.setItem(
            name,
            JSON.stringify({ ...fallback, state, version: FORMAT_VERSION })
          );
          kept = this.#storage !== undefined;
        } catch {}
      } else if (
        retainRefusedLabel &&
        write.request !== null &&
        state.status === "refused" &&
        state.refusal.kind === "api"
      ) {
        const refusal = { ...state.refusal, message: "Reload to recover your Search draft." };
        try {
          this.#storage?.setItem(
            name,
            JSON.stringify({
              ...snapshot,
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
    this.#confirm(write.key, WriteStorage.#settled(write, kept || keptLabel));
    return keptLabel ? "label" : kept;
  }

  keepNothing(
    write: Pick<KeptWrite, "key" | "presentation" | "state">,
    preservePrevious = false
  ): void {
    if (this.#retired) return;
    if (!preservePrevious) removeEntry(this.#storage, `${ENTRY_PREFIX}${write.key}`);
    this.#confirm(write.key, WriteStorage.#settled(write, false));
  }

  forget(key: string): void {
    if (this.#retired) return;
    removeEntry(this.#storage, `${ENTRY_PREFIX}${key}`);
    this.#confirm(key, true);
  }

  holdsUnconfirmed(): boolean {
    return this.#unconfirmed.size > 0;
  }

  load(login: string): KeptWrite[] {
    const storage = this.#storage;
    if (storage === undefined || this.#retired) return [];
    const loaded: KeptWrite[] = [];
    for (const name of entryNames(storage, ENTRY_PREFIX)) {
      const entry = readEntry(storage, name);
      if (
        !keptEntryShape(entry) ||
        `${ENTRY_PREFIX}${entry.key}` !== name ||
        entry.login !== login
      ) {
        removeEntry(storage, name);
        continue;
      }
      const { carried: keptCarried, keyed, made, subject, version: _version, ...write } = entry;
      const derived = write.sent && write.request !== null ? write.request.method : null;
      const carried = keptCarried === undefined ? derived : keptCarried;
      const request = write.request ?? (carried === null ? null : { method: carried });
      loaded.push({
        ...write,
        carried,
        keyed: keyed ?? (request === null || goesUnderKey(request)),
        made: made ?? DEFAULT_MADE,
        ...(subject === undefined ? {} : { subject }),
      });
    }
    return loaded.sort((a, b) => a.pressedAt - b.pressedAt);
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
    for (const name of entryNames(storage, ENTRY_PREFIX)) removeEntry(storage, name);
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

let pageWrites: WriteStorage | undefined;

export function writeStorage(): WriteStorage {
  pageWrites ??= new WriteStorage(pageStorage(), window);
  return pageWrites;
}

export function resetWriteStorage(): void {
  pageWrites?.retire();
  pageWrites = undefined;
}
