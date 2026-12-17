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
  judgeEntry,
  loginOf,
  pageStorage,
  readEntry,
  removeEntry,
  type Shape,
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
 * An entry the page cannot read - another version's, one filed under another key, or one of a
 * shape or a kind it does not know - is left byte for byte as it stands: the page never resumes
 * it, deletes it or writes another under its name. An entry whose text does not parse, and every
 * entry of another person's, is dropped when the page loads. While any write the reader sees is
 * unconfirmed the page asks the browser to confirm leaving (`beforeunload`), since a closed tab
 * would lose it; a quiet one (a read mark) is never shown, so it never asks.
 */

const ENTRY_PREFIX = "dispatch.write:";

/** The format's version: an entry of any other is left as it stands, never read. */
const FORMAT_VERSION = 1;

/** How long after its press a write a reload interrupted is made again on its own. One kept longer
 *  comes back refused (`refusalFrom`) - not sent (`SendInterruptedError`) where no request of it
 *  went out, not confirmed (`SendStoppedError`) where one did - for the reader to Retry under its
 *  key or discard: something they did that long ago may no longer be what they mean. A write the
 *  reader never sees (`quiet`) is let go instead. */
export const KEPT_SEND_RESUME_MS = 5 * 60_000;

/** Whether a write pressed at `pressedAt` that a reload interrupted is made again on its own now. */
export function resumesOnItsOwn(pressedAt: number, now = Date.now()): boolean {
  return now - pressedAt <= KEPT_SEND_RESUME_MS;
}

/** Where a write shows: a composer's own held state (`composer`), the shell's pending-writes
 *  indicator (`indicator`), or nowhere at all (`quiet`: a read mark, tried and kept like any write,
 *  and let go unconfirmed five minutes after its press). */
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
   *  such field, and `load` is the one place that converts a missing one (`KeptEntry`), so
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

const keptRequestShape = shape.either(
  shape.record({ ...keptRequestFields, form: shape.array(keptFieldShape) }),
  shape.record({ ...keptRequestFields, body: shape.unknown })
) satisfies Shape<KeptRequest>;

/** An entry as it is read back: a kept write, whose `carried`, `keyed`, `made` and `subject` can
 *  be missing, and the format's version. The version stands still while a field is only added:
 *  the release before this one writes `carried` and `keyed` and no `made` or `subject`, the one
 *  before that `carried` alone, and the one before that none of them, so an entry of theirs holds
 *  every other field this shape names and still loads here, and an entry this one writes holds
 *  every field those releases read, and so still loads there. Every entry this release writes
 *  holds `carried`, `keyed` and `made`, and `subject` only where its press named one
 *  (`KeptWrite.subject`); a missing one of the first three is an entry of an older shape, and
 *  `load` is the one place that converts it, so this shape is the only one that has any of them
 *  absent and nothing downstream of `load` reads one. */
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
  /** The keys of the writes still out - queued, sending, late or stopping - that the reader sees:
   *  a quiet one (a read mark) is never shown, so leaving never asks for it. */
  readonly #unconfirmed = new Set<string>();
  /** The names of the entries of this format the store left as they stand: each holds a write of
   *  a kind, or a record, this page does not read (`leave`). */
  readonly #left = new Set<string>();
  #retired = false;
  /** Whether the page is leaving for the sign-in and coming back to this tab (`letLeave`). */
  #leavingToSignIn = false;

  /** `storage` is undefined where the browser gives the page none: writes are then not kept
   *  across a reload, and leaving is still confirmed while one is out. */
  constructor(storage: Storage | undefined, unload: EventTarget) {
    this.#storage = storage;
    this.#unload = unload;
  }

  /** Whether leaving no longer asks for `write`: one Dispatch has refused is the reader's to
   *  retry or discard rather than one still out, and a quiet one is never shown at all. */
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

  /** Keeps nothing of `write`, and confirms leaving while it is out all the same: an upload
   *  whose file this browser did not keep, which no record may name, since a record naming a
   *  file that is not there is one a reload drops with nothing shown and nothing sent. What was
   *  kept under its key before goes, as it does for a write the storage refuses. A page with no
   *  storage at all has always behaved this way for every write. It takes the three fields it
   *  reads rather than a whole record, since its caller has no reason to build one. */
  keepNothing(write: Pick<KeptWrite, "key" | "presentation" | "state">): void {
    if (this.#retired) return;
    const name = `${ENTRY_PREFIX}${write.key}`;
    if (this.#mayReplace(name, undefined)) removeEntry(this.#storage, name);
    this.#confirm(write.key, WriteStorage.#settled(write));
  }

  /** Drops the write kept under `key`: it landed, or the reader dropped its refusal. An entry
   *  under the key this page cannot read stays as it stands (`#mayReplace`). */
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

  /** Every write `login` kept, in press order. An entry whose text does not parse, and one
   *  another person kept, is dropped; one this page cannot read - another version's, one filed
   *  under another key, or one of a shape it does not know - is left as it stands and not read.
   *  The one place an entry of an older shape becomes a write of
   *  this one: it holds no `carried`, no `keyed`, or no `made`, and each is read as the release
   *  that wrote it read it, so none of the writes it kept is decided differently here, and one
   *  with no `made` is `saved`, the word that release said of every write. A write is marked
   *  `sent` only as `writeUnderKey` tells the store an attempt's request has gone out, while its
   *  request is kept from the press, before its turn comes: so a kept request says what went out
   *  only where `sent` says one did, and a key nothing went out under has never been seen by
   *  Dispatch. An entry this release wrote holds every field, `null` included, and is read as it
   *  was written. */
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
      // What that older release derived, read only where the entry itself holds no record: one
      // this release wrote is read as written, the `null` of a key nothing went out under too.
      const derived = write.sent && write.request !== null ? write.request.method : null;
      const carried = keptCarried === undefined ? derived : keptCarried;
      // The method the write makes is its kept request's - the one its press named, or the one
      // it last went out as - else the one its key carried. With neither, it is a write its kind
      // makes again from its own record (`WriteKind.resume`) that nothing has gone out under, and
      // the release that kept it said of every such write that its Retry asks again under its
      // key, which it is read as here.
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
      if (verdict !== "damaged" && verdict !== "another person's") continue;
      removeEntry(storage, name);
      this.#left.delete(name);
    }
  }

  /** Drops every entry that names `login`, of whatever format, one this page cannot read or left
   *  as it stands (`leave`) included: that person's sign-out landed (`Writes.dropLogin`). */
  dropLogin(login: string): void {
    const storage = this.#storage;
    if (storage === undefined || this.#retired) return;
    for (const name of entryNames(storage, ENTRY_PREFIX)) {
      if (loginOf(readEntry(storage, name)) !== login) continue;
      removeEntry(storage, name);
      this.#left.delete(name);
    }
  }

  /** Lets every kept write go, and stops asking to confirm leaving: the person who pressed them
   *  signed out. Every entry of this format goes, and every one whose text does not parse, and of
   *  the entries this page cannot read, every one that names a person; one that names nobody
   *  stays as it stands. */
  clear(): void {
    if (this.#retired) return;
    this.#forgetUnconfirmed();
    const storage = this.#storage;
    if (storage === undefined) return;
    for (const name of entryNames(storage, ENTRY_PREFIX)) {
      const judged = judgeEntry(storage, name, WriteStorage.#readableAt(name), undefined);
      if (judged.verdict === "unreadable" && loginOf(judged.value) === undefined) continue;
      removeEntry(storage, name);
      this.#left.delete(name);
    }
  }

  /** Ends this storage, for the unit-test preload between tests: what it kept goes, and it keeps
   *  nothing more and asks nothing on leaving, whatever the store it served still sends. */
  retire(): void {
    this.#retired = true;
    this.#dropAll();
  }

  /** Stops asking to confirm leaving for every write. */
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

  /** Marks the write under `key` confirmed - landed, refused or dropped - or still out, and asks
   *  to confirm leaving exactly while one is still out. */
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

  /** Lets the page leave without asking: the person follows the sign-in link of a lapsed session,
   *  and the writes kept here resume in this tab once they are back. Leaving asks again once the
   *  page is plainly still theirs - a press on it, or the page shown again. */
  letLeave(): void {
    if (this.#leavingToSignIn) return;
    this.#leavingToSignIn = true;
    const staying = () => {
      this.#leavingToSignIn = false;
      for (const type of STAYING) this.#unload.removeEventListener(type, staying, true);
    };
    for (const type of STAYING) this.#unload.addEventListener(type, staying, true);
  }

  /** Asks the browser to confirm leaving the page, unless it is leaving for the sign-in
   *  (`letLeave`). This storage's own listener, so another's adding and removing its own leaves
   *  it be. */
  readonly #confirmLeaving = (event: Event): void => {
    if (this.#leavingToSignIn) return;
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
