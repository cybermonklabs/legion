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
  entryNames,
  pageStorage,
  readEntry,
  removeEntry,
  type Shape,
  type ShapeOf,
  shape,
} from "./tab-storage";
import { DEFAULT_MADE } from "./write-words";

/**
 * Where every write to Dispatch waits out a reload (`write-store.ts`). Every `POST` and `PATCH`
 * names itself to Dispatch by a key (`Idempotency-Key`), so making it again is safe - Dispatch
 * answers a repeat of the key with what the first request did - and a `PUT` or a `DELETE` is the
 * same write however often it is made, so the page keeps each write in `sessionStorage`, which a
 * reload keeps and closing the tab drops, from its press until Dispatch answers it, and the store
 * resumes it on load under its key. Each write is one entry, `dispatch.write:<key>`, in one
 * versioned format for every kind (`KeptWrite`): its key and whether it goes under it, its kind
 * and how it is shown, the login of the person who pressed it and when, the target its line is
 * ordered on, where it stood and its refusal, the request as it last went out, what its key has
 * carried, what it does once it lands, and its kind's own record.
 * Entries this build cannot read stay in storage until discarded. On load only another login's
 * entries are dropped. The page asks to confirm leaving (`beforeunload`) while a visible write
 * is unconfirmed, including one the reader stopped, or while any write could not be kept.
 */

const ENTRY_PREFIX = "dispatch.write:";

/** The storage slot the write under `key` is kept in. */
export function keptSlot(key: string): string {
  return `${ENTRY_PREFIX}${key}`;
}

function keyOfSlot(name: string): string {
  return name.slice(ENTRY_PREFIX.length);
}

/** The format this build reads and writes. Other versions stay in storage unread. */
const FORMAT_VERSION = 1;

/** How long after its press a visible write a reload interrupted is made again on its own.
 *  One kept longer comes back refused (`refusalFrom`) - not sent (`SendInterruptedError`) where
 *  no request of it went out, not confirmed (`SendStoppedError`) where one did - for the reader
 *  to Retry under its key or discard. A quiet read mark resumes regardless of age. */
export const KEPT_SEND_RESUME_MS = 5 * 60_000;

/** Whether a write pressed at `pressedAt` that a reload interrupted is made again on its own now. */
export function resumesOnItsOwn(pressedAt: number, now = Date.now()): boolean {
  return now - pressedAt <= KEPT_SEND_RESUME_MS;
}

/** Where a write normally shows: in its composer, in Pending changes (`indicator`), or out of
 *  sight (`quiet`). A quiet read mark keeps trying until Dispatch answers. Pending changes also
 *  shows a write that storage refused or the reader stopped. */
export const PRESENTATIONS = ["composer", "indicator", "quiet"] as const;

export type Presentation = (typeof PRESENTATIONS)[number];

/** A refusal as it is kept: the reader stopped the write, a reload interrupted it too long ago to
 *  be made again on its own, Dispatch refused it, or another error. */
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

/** Where a kept write stood when it was last written: waiting its turn behind an earlier write to
 *  its target, out within its deadline, out past it (`stopping` once the reader pressed Stop
 *  trying), or refused. */
export type KeptState =
  | { readonly status: "queued" }
  | { readonly status: "sending" }
  | { readonly status: "late"; readonly stopping: boolean }
  | { readonly status: "refused"; readonly refusal: KeptRefusal };

/** One field of an upload's multipart form as it is kept: a value, or the place of its file, which
 *  is kept apart (`kept-files.ts`) since no entry can hold one. */
export type KeptField =
  | { readonly name: string; readonly value: string }
  | { readonly name: string; readonly file: true };

/** The request's method, path, precondition (`ifMatch`) and optional message source, with its
 *  JSON body or upload form. */
export type KeptRequest = Pick<WriteRequest, "ifMatch" | "messageSource" | "method" | "path"> &
  ({ readonly body?: unknown } | { readonly form: readonly KeptField[] });

/** One write as it is kept: everything a reload needs to make it again, show it and order it. */
export interface KeptWrite {
  readonly key: string;
  /** The kind of write (`WriteKind.name`), whose record `detail` is. */
  readonly kind: string;
  readonly login: string;
  readonly label: string;
  /** What the storage-refused note says the browser could not keep. Older entries omit it. */
  readonly what?: string;
  readonly presentation: Presentation;
  readonly target: string | null;
  readonly pressedAt: number;
  readonly state: KeptState;
  /** The request it makes: as it last went out, or, for one waiting its turn that has not gone
   *  out yet, as it will (`Writes`); `null` only for a kind that makes its writes again from its
   *  own record. */
  readonly request: KeptRequest | null;
  /** Whether an attempt of it went out under its key: one that never did is the reader's to
   *  discard while it waits its turn. */
  readonly sent: boolean;
  /** The method of the request this write's key has already carried, which decides whether the
   *  key is spent (`keySpent`), or `null` for a key nothing has gone out under. It is the
   *  store's own record of the key (`Writes` `#carried`), not what `sent` and `request` say: a
   *  write re-pressed under the key of the one it replaces (a composer's Retry, `supersede`) is
   *  kept as a write that has sent nothing and holds no request, while its key has carried that
   *  earlier press's request all the same. Every write kept here holds the field, and every one
   *  `load` hands back: the release before this one writes it too, the one before that wrote no
   *  such field, and `carriedOf` is the one place that converts a missing one (`KeptEntry`), so
   *  nowhere else is absence a case. */
  readonly carried: WriteMethod | null;
  /** The issue the write changes (`WriteBase.issue`), or `null` for none. An entry written before
   *  the field existed holds none, and a reload names the issue of its request's path instead. */
  readonly issue?: string | null;
  /** Whether the write goes under its key (`Write.keyed`), as its press registered it, which
   *  the indicator reads for what its Retry does. Every write kept here holds the field, which
   *  this release is the first to write; `load` is the one place that reads an entry an older
   *  release wrote, which holds none (`KeptEntry`). */
  readonly keyed: boolean;
  /** What the write does once it lands, in the reader's words (`Write.made`), which a row says it
   *  may have been once it ends without Dispatch's verdict. Every write kept here holds the field,
   *  which this release is the first to write; `load` is the one place that reads an entry an
   *  older release wrote, which holds none (`KeptEntry`). */
  readonly made: string;
  /** The surface subject the write belongs to (`WriteBase.subject`), when its press named one,
   *  so a surface drawn after a reload can take its kept write up again (`useKeyedWrite`).
   *  Missing on writes that name none and on entries an older release kept. */
  readonly subject?: string;
  readonly detail: unknown;
}

/** A slot this build cannot read. Without a readable login, no label from the entry is used. */
export interface UnreadableKeptWrite {
  readonly key: string;
  readonly label: string | undefined;
  readonly login: string | undefined;
}

/** What `WriteStorage.load` reads of one login's slots: the writes it can read, in press order,
 *  and the slots it cannot read and does not remove, in storage order. */
export interface LoadedKeptWrites {
  readonly writes: KeptWrite[];
  readonly unreadable: UnreadableKeptWrite[];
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
  // The entity tag a conditional write is held to (`WriteRequest.ifMatch`), which a reload sends
  // again as it was read: an entry an older release wrote holds none, and one whose tag is not a
  // string is dropped rather than made without it.
  ifMatch: shape.optional(shape.string),
  messageSource: shape.optional(shape.oneOf(DISPATCH_LIVE_VIEW_MESSAGE_SOURCE)),
  method: shape.oneOf(...WRITE_METHODS),
  path: shape.string,
};

const keptJsonRequestShape = shape.record({ ...keptRequestFields, body: shape.unknown });

const keptRequestShape = shape.either(
  shape.record({ ...keptRequestFields, form: shape.array(keptFieldShape) }),
  // A malformed multipart form is not a JSON request.
  (value): value is ShapeOf<typeof keptJsonRequestShape> =>
    keptJsonRequestShape(value) && !("form" in value)
) satisfies Shape<KeptRequest>;

/** An entry as it is read back: a kept write, whose `carried`, `keyed`, `made` and `subject` can
 *  be missing, and the format's version. The version stands still while a field is only added:
 *  the release before this one writes `carried` and `keyed` and no `made` or `subject`, the one
 *  before that `carried` alone, and the one before that none of them, so an entry of theirs holds
 *  every other field this shape names and still loads here, and an entry this one writes holds
 *  every field those releases read, and so still loads there. Every entry this release writes
 *  holds `carried`, `keyed` and `made`, and `subject` only where its press named one
 *  (`KeptWrite.subject`); a missing one of the first three is an entry of an older shape, and
 *  `load` is the one place that converts it - `carried` through `carriedOf`, which
 *  `forgetMisread` reads an earlier entry's with too - so this shape is the only one that has any
 *  of them absent and nothing downstream of those reads one. */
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
  what: shape.optional(shape.string),
}) satisfies Shape<KeptEntry>;

/** Whether an entry with a readable login fits this build and belongs in this slot. */
function readableEntry(entry: unknown, key: string): entry is KeptEntry {
  return keptEntryShape(entry) && entry.key === key;
}

/** What the key of `entry` carried (`KeptWrite.carried`): the entry's own record where it holds
 *  one - one this release wrote is read as written, the `null` of a key nothing went out under
 *  too - else what the older release that wrote it derived. */
function carriedOf(entry: KeptEntry): WriteMethod | null {
  if (entry.carried !== undefined) return entry.carried;
  return entry.sent && entry.request !== null ? entry.request.method : null;
}

const nonBlankString: Shape<string> = (value): value is string =>
  typeof value === "string" && value.trim() !== "";
const loginShape = shape.record({ login: nonBlankString });
const labelShape = shape.record({ label: nonBlankString });

/** The owner of an entry, even one this build cannot read as a write. */
function readableLogin(entry: unknown): string | undefined {
  return loginShape(entry) ? entry.login : undefined;
}

/** How `error`, a write's refusal, is kept. */
export function keptRefusal(error: Error): KeptRefusal {
  if (error instanceof SendInterruptedError) return { kind: "interrupted" };
  if (error instanceof SendStoppedError) return { kind: "stopped" };
  if (error instanceof ApiError) {
    return { code: error.code ?? null, kind: "api", message: error.message, status: error.status };
  }
  return { kind: "error", message: error.message };
}

/** The refusal `kept` names, rebuilt as the error the write was refused with. `key` is the key of
 *  the write it refused, `carried` the method of the request that went out under that key -
 *  `null` where nothing went out, which is the store's own record of the key
 *  (`KeptWrite.carried`) and not what a kept request says, since a write waiting its turn is kept
 *  with the request it is planned as - and `now` the time it is read back. A write a reload
 *  interrupted is not sent (`SendInterruptedError`) only where nothing went out under its key:
 *  one whose request went out may have landed, so it comes back as one the reader stopped
 *  (`SendStoppedError`), with a Retry under the same key for a keyed method and, for a `PUT` or a
 *  `DELETE` (which sends no key and may have been made all the same), the unkeyed change and
 *  Retry wording (`unkeyedStoppedError`). A write that ended without Dispatch's
 *  verdict under a key Dispatch has forgotten since comes back expired, since a Retry of it is
 *  now a new write rather than the same one asked again. Which writes those are is `keySpent`'s
 *  to say, the same question the retry loop asks before each attempt: a `PUT` or a `DELETE`
 *  sends no key, and a key nothing went out under has never been seen by Dispatch. */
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

/** `request` as it is kept: an upload's form by its fields, its file's place among them. */
export function keptRequest({ body, ...request }: WriteRequest): KeptRequest {
  if (body === undefined) return request;
  if (!(body instanceof FormData)) return { ...request, body };
  const form: KeptField[] = [];
  for (const [name, value] of body) {
    form.push(typeof value === "string" ? { name, value } : { file: true, name });
  }
  return { ...request, form };
}

/** The request `kept` names, whole again: an upload's form with `file` in its file's place, or
 *  `undefined` when it names a file and none is given. */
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

/** The kept writes of one page: `storage` holds them across a reload, and `unload` is where the
 *  page asks to confirm leaving while any of them is unconfirmed. */
export class WriteStorage {
  readonly #storage: Storage | undefined;
  readonly #unload: EventTarget;
  /** The visible writes still out, or stopped without Dispatch's verdict. */
  readonly #unconfirmed = new Set<string>();
  /** The writes with no record a reload can use, as the store reports them. */
  readonly #storageRefused = new Set<string>();
  /** Stopped writes the sign-in link must still ask about. */
  readonly #stopped = new Set<string>();
  #confirming = false;
  #retired = false;
  /** Whether the page is leaving for the sign-in and coming back to this tab (`letLeave`). */
  #leavingToSignIn = false;

  /** `storage` is undefined where the browser gives the page none. */
  constructor(storage: Storage | undefined, unload: EventTarget) {
    this.#storage = storage;
    this.#unload = unload;
  }

  /** Quiet writes and refusals other than Stop trying do not count as unconfirmed. */
  static #settled(write: Pick<KeptWrite, "presentation" | "state">): boolean {
    return (
      write.presentation === "quiet" ||
      (write.state.status === "refused" && write.state.refusal.kind !== "stopped")
    );
  }

  /** Replaces the record under `write.key` and answers whether a reload will find it there:
   *  `false` where the page has no storage, once this storage is retired, or where the browser
   *  refused the write. Refusal leaves the earlier record intact. The store can clear the warning
   *  if that record still suffices, and lets it go where it would mislead (`forgetMisread`). */
  keep(write: KeptWrite): boolean {
    if (this.#retired) return false;
    const storage = this.#storage;
    let written = false;
    if (storage !== undefined) {
      try {
        storage.setItem(keptSlot(write.key), JSON.stringify({ ...write, version: FORMAT_VERSION }));
        written = true;
      } catch {
        // The browser can refuse a write without losing what it already has.
      }
    }
    this.#track(write, WriteStorage.#settled(write));
    return written;
  }

  /** Removes the record but still tracks the write. A sign-out can override whether it is
   *  `settled`. */
  keepNothing(
    write: Pick<KeptWrite, "key" | "presentation" | "state">,
    { settled = WriteStorage.#settled(write) }: { readonly settled?: boolean } = {}
  ): void {
    if (this.#retired) return;
    removeEntry(this.#storage, keptSlot(write.key));
    this.#track(write, settled);
  }

  /** Whether the record under `key` has a request or belongs to a kind that can remake it. */
  holds(key: string, resumes: (kind: string) => boolean): boolean {
    return this.#held(key, resumes) !== undefined;
  }

  /** Removes the record under `key` where a reload would take a write up from it (`holds`) and
   *  read another `carried` from it than `carried`: after a keep the browser refused, such a
   *  record would come back as a write whose request never went out, and be made again under a
   *  key Dispatch may have forgotten, while the request that did go out may have landed. The
   *  write stays tracked, so leaving the page still asks first: it is still in flight. */
  forgetMisread(
    key: string,
    carried: WriteMethod | null,
    resumes: (kind: string) => boolean
  ): void {
    const entry = this.#held(key, resumes);
    if (entry !== undefined && carriedOf(entry) !== carried) {
      removeEntry(this.#storage, keptSlot(key));
    }
  }

  /** The record under `key` where it has a request or belongs to a kind that can remake it. */
  #held(key: string, resumes: (kind: string) => boolean): KeptEntry | undefined {
    const storage = this.#storage;
    if (storage === undefined || this.#retired) return undefined;
    const entry = readEntry(storage, keptSlot(key));
    return readableLogin(entry) !== undefined &&
      readableEntry(entry, key) &&
      (entry.request !== null || resumes(entry.kind))
      ? entry
      : undefined;
  }

  /** Records whether the store has no record a reload can use for `key`. */
  markUnkept(key: string, unkept: boolean): void {
    if (this.#retired) return;
    if (unkept) this.#storageRefused.add(key);
    else this.#storageRefused.delete(key);
    this.#syncConfirm();
  }

  /** Drops the write kept under `key`: it landed, or the reader discarded it. */
  forget(key: string): void {
    if (this.#retired) return;
    removeEntry(this.#storage, keptSlot(key));
    this.#unconfirmed.delete(key);
    this.#storageRefused.delete(key);
    this.#stopped.delete(key);
    this.#syncConfirm();
  }

  /** Reads each slot in storage order, from the names captured before any slot is removed. */
  *#slots() {
    const storage = this.#storage;
    if (storage === undefined || this.#retired) return;
    for (const name of entryNames(storage, ENTRY_PREFIX)) {
      const entry = readEntry(storage, name);
      yield { name, entry, owner: readableLogin(entry) };
    }
  }

  /** Whether any write is unconfirmed or could not be kept. A page reloads itself only while
   *  this is false (`DeploymentResilience`). */
  holdsUnconfirmed(): boolean {
    return this.#unconfirmed.size > 0 || this.#storageRefused.size > 0;
  }

  /** What `login` kept, in one pass over the slots: every readable write, in press order, and
   *  every slot this build cannot read and does not remove, in storage order. An entry with no
   *  readable login is unreadable and shows no label; one of another login is dropped; one of
   *  `login` that this build cannot read shows its label where the entry gives one. The one place
   *  an entry of an older shape becomes a write of
   *  this one: it holds no `carried`, no `keyed`, or no `made`, and each is read as the release
   *  that wrote it read it, so none of the writes it kept is decided differently here, and one
   *  with no `made` is `saved`, the word that release said of every write. A write is marked
   *  `sent` only as `writeUnderKey` tells the store an attempt's request has gone out, while its
   *  request is kept from the press, before its turn comes: so a kept request says what went out
   *  only where `sent` says one did, and a key nothing went out under has never been seen by
   *  Dispatch. An entry this release wrote holds every field, `null` included, and is read as it
   *  was written. */
  load(login: string): LoadedKeptWrites {
    const writes: KeptWrite[] = [];
    const unreadable: UnreadableKeptWrite[] = [];
    for (const { name, entry, owner } of this.#slots()) {
      const key = keyOfSlot(name);
      if (owner === undefined) {
        unreadable.push({ key, label: undefined, login: undefined });
        continue;
      }
      if (owner !== login) {
        this.forget(key);
        continue;
      }
      if (!readableEntry(entry, key)) {
        unreadable.push({ key, label: labelShape(entry) ? entry.label : undefined, login });
        continue;
      }
      const { carried: _carried, keyed, made, subject, version: _version, ...write } = entry;
      const carried = carriedOf(entry);
      // The method the write makes is its kept request's - the one its press named, or the one
      // it last went out as - else the one its key carried. With neither, it is a write its kind
      // makes again from its own record (`WriteKind.resume`) that nothing has gone out under, and
      // the release that kept it said of every such write that its Retry asks again under its
      // key, which it is read as here.
      const method = write.request?.method ?? carried;
      writes.push({
        ...write,
        carried,
        keyed: keyed ?? (method === null || goesUnderKey(method)),
        made: made ?? DEFAULT_MADE,
        ...(subject === undefined ? {} : { subject }),
      });
    }
    return { unreadable, writes: writes.sort((a, b) => a.pressedAt - b.pressedAt) };
  }

  /** Drops every entry known to belong to another login. */
  dropOtherLogins(login: string): void {
    for (const { name, owner } of this.#slots()) {
      if (owner !== undefined && owner !== login) this.forget(keyOfSlot(name));
    }
  }

  /** Drops `login`'s entries and those with no readable login, and returns their key suffixes. */
  dropLogin(login: string): string[] {
    const dropped: string[] = [];
    for (const { name, owner } of this.#slots()) {
      if (owner !== undefined && owner !== login) continue;
      const key = keyOfSlot(name);
      this.forget(key);
      dropped.push(key);
    }
    return dropped;
  }

  /** Drops every kept write and stops asking to confirm leaving. */
  clear(): void {
    if (this.#retired) return;
    this.#dropAll();
  }

  /** Ends this storage, for the unit-test preload between tests: what it kept goes, and it keeps
   *  nothing more and asks nothing on leaving, whatever the store it served still sends. */
  retire(): void {
    this.#retired = true;
    this.#dropAll();
  }

  #dropAll(): void {
    this.#unconfirmed.clear();
    this.#storageRefused.clear();
    this.#stopped.clear();
    this.#syncConfirm();
    const storage = this.#storage;
    if (storage === undefined) return;
    for (const name of entryNames(storage, ENTRY_PREFIX)) removeEntry(storage, name);
  }

  #track({ key, state }: Pick<KeptWrite, "key" | "state">, settled: boolean): void {
    if (settled) this.#unconfirmed.delete(key);
    else this.#unconfirmed.add(key);
    if (!settled && state.status === "refused" && state.refusal.kind === "stopped") {
      this.#stopped.add(key);
    } else {
      this.#stopped.delete(key);
    }
    this.#syncConfirm();
  }

  /** Installs or removes this page's listener when its need for a warning changes. */
  #syncConfirm(): void {
    const held = this.holdsUnconfirmed();
    if (held === this.#confirming) return;
    this.#confirming = held;
    if (held) this.#unload.addEventListener("beforeunload", this.#confirmLeaving);
    else this.#unload.removeEventListener("beforeunload", this.#confirmLeaving);
  }

  /** Lets the person follow the sign-in link of a lapsed session without a warning for writes
   *  that are still out and kept. Leaving asks again once the page is plainly still theirs:
   *  a press on it, or the page shown again. */
  letLeave(): void {
    if (this.#leavingToSignIn) return;
    this.#leavingToSignIn = true;
    const staying = () => {
      this.#leavingToSignIn = false;
      for (const type of STAYING) this.#unload.removeEventListener(type, staying, true);
    };
    for (const type of STAYING) this.#unload.addEventListener(type, staying, true);
  }

  /** Asks the browser to confirm leaving, except on a trip to sign-in with no stopped or
   *  storage-refused write. This listener belongs to this storage alone. */
  readonly #confirmLeaving = (event: Event): void => {
    if (this.#leavingToSignIn && this.#storageRefused.size === 0 && this.#stopped.size === 0)
      return;
    event.preventDefault();
    // A browser older than the `preventDefault` form (Chrome before 119) asks only for this.
    (event as BeforeUnloadEvent).returnValue = true;
  };
}

/** What says the page is plainly still the person's after a navigation that did not happen: a
 *  press on it, or the page shown again. */
const STAYING = ["keydown", "pageshow", "pointerdown"] as const;

let pageWrites: WriteStorage | undefined;

/** The page's kept writes: its `sessionStorage`, and its window's `beforeunload`. */
export function writeStorage(): WriteStorage {
  pageWrites ??= new WriteStorage(pageStorage(), window);
  return pageWrites;
}

/** Lets the page's kept writes go (`retire`), and the next store keeps its own afresh. The
 *  unit-test preload calls it after each test, since a store outlives its test while a write of
 *  it is out, and a later test's app would take up what it kept. */
export function resetWriteStorage(): void {
  pageWrites?.retire();
  pageWrites = undefined;
}
