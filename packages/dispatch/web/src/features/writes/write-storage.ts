import { DISPATCH_LIVE_VIEW_MESSAGE_SOURCE } from "@legion/contracts/dispatch-api-limits";

import {
  ApiError,
  goesUnderKey,
  WRITE_METHODS,
  type WriteMethod,
  type WriteRequest,
} from "../../api/client";
import {
  keySpent,
  SendExpiredError,
  SendInterruptedError,
  SendStoppedError,
  stoppedErrorFor,
} from "./keyed-write";
import {
  dropsEntry,
  entryNames,
  judgeEntry,
  loginOf,
  pageStorage,
  removeEntry,
  type Shape,
  shape,
} from "./tab-storage";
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

export type KeptRequest = Pick<WriteRequest, "ifMatch" | "messageSource" | "method" | "path"> &
  ({ readonly body?: unknown } | { readonly form: readonly KeptField[] });

export interface KeptWrite {
  readonly key: string;
  readonly kind: string;
  readonly login: string;
  readonly label: string;
  readonly presentation: Presentation;
  readonly target: string | null;
  readonly pressedAt: number;
  readonly state: KeptState;
  readonly request: KeptRequest | null;
  readonly sent: boolean;
  readonly carried: WriteMethod | null;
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
  messageSource: shape.optional(shape.oneOf(DISPATCH_LIVE_VIEW_MESSAGE_SOURCE)),
  method: shape.oneOf(...WRITE_METHODS),
  path: shape.string,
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
  issue: shape.optional(shape.nullable(shape.string)),
  key: shape.string,
  keyed: shape.optional(shape.boolean),
  kind: shape.string,
  label: shape.string,
  login: shape.string,
  made: shape.optional(shape.string),
  presentation: shape.oneOf(...PRESENTATIONS),
  pressedAt: shape.number,
  request: shape.nullable(keptRequestShape),
  sent: shape.boolean,
  state: keptStateShape,
  subject: shape.optional(shape.string),
  target: shape.nullable(shape.string),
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
  carried: WriteMethod | null,
  now: number
): Error {
  const spent = keySpent(carried, key, now);
  switch (kept.kind) {
    case "interrupted":
      if (spent) return new SendExpiredError();
      return carried === null ? new SendInterruptedError() : stoppedErrorFor(carried);
    case "stopped":
      return spent ? new SendExpiredError() : stoppedErrorFor(carried);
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
  /** The names of the entries of this format the store left as they stand: each holds a write of
   *  a kind, or a record, this page does not read (`leave`). */
  readonly #left = new Set<string>();
  #retired = false;
  #leavingToSignIn = false;

  constructor(storage: Storage | undefined, unload: EventTarget) {
    this.#storage = storage;
    this.#unload = unload;
  }

  static #settled(write: Pick<KeptWrite, "presentation" | "state">): boolean {
    return write.state.status === "refused" || write.presentation === "quiet";
  }

  /** The page's own format for the entry `name`: an entry of this version filed under its key. */
  static #readableAt(name: string): Shape<KeptEntry> {
    return (value): value is KeptEntry =>
      keptEntryShape(value) && `${ENTRY_PREFIX}${value.key}` === name;
  }

  /** Whether the page may write over or remove the entry `name` holds, as kept for `login`
   *  (undefined where the caller names nobody): anything but an entry it cannot read (`load`),
   *  or one it left as it stands (`leave`). */
  #mayReplace(name: string, login: string | undefined): boolean {
    const storage = this.#storage;
    if (storage === undefined) return true;
    if (this.#left.has(name)) return false;
    return (
      judgeEntry(storage, name, WriteStorage.#readableAt(name), login).verdict !== "unreadable"
    );
  }

  /** Keeps `write` under its key, replacing what was kept there, and says whether a reload will
   *  find it there: `false` where the page has no storage, once this storage is retired, or where
   *  its key holds an entry this page cannot read, which stays as it stands (`#mayReplace`). One
   *  the storage refuses to write (full, or refused the page) removes what was kept under its key
   *  before rather than leaving it to stand for it, so a reload never resumes a state the write has
   *  left - a write the reader stopped never comes back as one still being tried - and is `false`
   *  too. */
  keep(write: KeptWrite): boolean {
    if (this.#retired) return false;
    const name = `${ENTRY_PREFIX}${write.key}`;
    let kept = this.#storage !== undefined;
    if (!this.#mayReplace(name, write.login)) {
      kept = false;
    } else {
      try {
        this.#storage?.setItem(name, JSON.stringify({ ...write, version: FORMAT_VERSION }));
      } catch {
        // The write is still made; only its reload is lost.
        removeEntry(this.#storage, name);
        kept = false;
      }
    }
    this.#confirm(write.key, WriteStorage.#settled(write));
    return kept;
  }

  keepNothing(write: Pick<KeptWrite, "key" | "presentation" | "state">): void {
    if (this.#retired) return;
    const name = `${ENTRY_PREFIX}${write.key}`;
    if (this.#mayReplace(name, undefined)) removeEntry(this.#storage, name);
    this.#confirm(write.key, WriteStorage.#settled(write));
  }

  forget(key: string): void {
    if (this.#retired) return;
    const name = `${ENTRY_PREFIX}${key}`;
    if (this.#mayReplace(name, undefined)) removeEntry(this.#storage, name);
    this.#confirm(key, true);
  }

  /** Leaves the entry under `key` as it stands, for good: it holds a write of a kind, or a record
   *  of its kind, this page does not read (`Writes.resume`). Nothing this page keeps, keeps
   *  nothing of, or forgets under the key removes it or writes over it. */
  leave(key: string): void {
    this.#left.add(`${ENTRY_PREFIX}${key}`);
  }

  /** Whether a write the reader sees is still out, which is while leaving the page asks to confirm:
   *  a page that reloads by itself does so only while this is false (`DeploymentResilience`). */
  holdsUnconfirmed(): boolean {
    return this.#unconfirmed.size > 0;
  }

  load(login: string): KeptWrite[] {
    const storage = this.#storage;
    if (storage === undefined || this.#retired) return [];
    const loaded: KeptWrite[] = [];
    this.keepOnly(login);
    for (const name of entryNames(storage, ENTRY_PREFIX)) {
      const judged = judgeEntry(storage, name, WriteStorage.#readableAt(name), login);
      if (judged.verdict !== "read") continue;
      const entry = judged.value;
      const { carried: keptCarried, keyed, made, subject, version: _version, ...write } = entry;
      const derived = write.sent && write.request !== null ? write.request.method : null;
      const carried = keptCarried === undefined ? derived : keptCarried;
      const method = write.request?.method ?? carried;
      loaded.push({
        ...write,
        carried,
        keyed: keyed ?? (method === null || goesUnderKey(method)),
        made: made ?? DEFAULT_MADE,
        ...(subject === undefined ? {} : { subject }),
      });
    }
    return loaded.sort((a, b) => a.pressedAt - b.pressedAt);
  }

  /** Drops every entry whose text does not parse, which no build can read, and every one another
   *  person than `login` kept, of whatever format, and leaves every other as it stands: what a
   *  load does first, and what a sign-in of another person does (`Writes.signedIn`). */
  keepOnly(login: string): void {
    const storage = this.#storage;
    if (storage === undefined || this.#retired) return;
    for (const name of entryNames(storage, ENTRY_PREFIX)) {
      const { verdict } = judgeEntry(storage, name, WriteStorage.#readableAt(name), login);
      if (!dropsEntry(verdict)) continue;
      removeEntry(storage, name);
      this.#left.delete(name);
    }
  }

  /** Drops every entry that names `login`, of whatever format, one this page cannot read or left
   *  as it stands (`leave`) included, and every one whose text does not parse, which no build can
   *  read; one that names nobody, or another person, stays as it stands. That person's sign-out
   *  landed: in this page (`Writes.signedOut`), or in another tab of the browser or under a lapse
   *  here (`Writes.dropLogin`). */
  dropLogin(login: string): void {
    const storage = this.#storage;
    if (storage === undefined || this.#retired) return;
    for (const name of entryNames(storage, ENTRY_PREFIX)) {
      const judged = judgeEntry(storage, name, shape.unknown, undefined);
      const goes =
        judged.verdict === "damaged" || ("value" in judged && loginOf(judged.value) === login);
      if (!goes) continue;
      removeEntry(storage, name);
      this.#left.delete(name);
    }
  }

  /** Lets every kept write go, every entry of this format with it, and stops asking to confirm
   *  leaving: the unit-test preload, and a test's page that goes (`Writes.clear`). A sign-out goes
   *  by `dropLogin`. */
  clear(): void {
    if (this.#retired) return;
    this.#dropAll();
  }

  retire(): void {
    this.#retired = true;
    this.#dropAll();
  }

  #forgetUnconfirmed(): void {
    if (this.#unconfirmed.size > 0) {
      this.#unload.removeEventListener("beforeunload", this.#confirmLeaving);
    }
    this.#unconfirmed.clear();
  }

  #dropAll(): void {
    this.#forgetUnconfirmed();
    this.#left.clear();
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
