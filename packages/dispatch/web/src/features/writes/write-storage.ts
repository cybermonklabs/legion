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
import { artifactDeleteSegment } from "../../api/paths";
import {
  DOCUMENT_DELETE,
  type DurableDeleteRecord,
  deleteHoldsUnload,
  isDurableDelete,
  migrateDocumentDelete,
} from "../artifacts/document-delete-kind";
import {
  endingOfRequest,
  isKeyOfAnotherRequest,
  keySpent,
  leftOpenBy,
  SendAnewError,
  SendExpiredError,
  SendInterruptedError,
  SendStoppedError,
  stoppedErrorFor,
  type Unseen,
  WriteConfirmationRequiredError,
  WriteUnconfirmedError,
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
  | { readonly kind: "stopped"; readonly message?: string | undefined }
  | { readonly kind: "confirmation-required"; readonly message: string }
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
  "ifMatch" | "messageSource" | "method" | "path" | "repeatActsAgain"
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
  shape.record({ kind: shape.oneOf("interrupted") }),
  shape.record({ kind: shape.oneOf("stopped"), message: shape.optional(shape.string) }),
  shape.record({ kind: shape.oneOf("confirmation-required"), message: shape.string }),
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
  request: shape.nullable(keptRequestShape),
  sent: shape.boolean,
  state: keptStateShape,
  subject: shape.optional(shape.string),
  target: shape.nullable(shape.string),
  unseen: shape.optional(shape.oneOf("elsewhere", "under-key")),
  version: shape.oneOf(FORMAT_VERSION),
}) satisfies Shape<KeptEntry>;

export function keptRefusal(error: Error): KeptRefusal {
  if (error instanceof WriteConfirmationRequiredError) {
    return { kind: "confirmation-required", message: error.message };
  }
  if (error instanceof SendInterruptedError) return { kind: "interrupted" };
  if (error instanceof WriteUnconfirmedError) return { kind: "stopped", message: error.message };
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
      if (kept.kind === "stopped" && kept.message !== undefined) {
        return new WriteUnconfirmedError(kept.message);
      }
      if (carried !== null) return stoppedErrorFor(carried);
      if (unseen === "elsewhere") return new SendAnewError();
      return kept.kind === "interrupted" ? new SendInterruptedError() : stoppedErrorFor(planned);
    case "confirmation-required":
      return new WriteConfirmationRequiredError(kept.message);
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

export interface ManagedDeleteSlot {
  readonly raw: string;
  readonly record: DurableDeleteRecord;
  readonly migrationFailed?: true;
}

function isManagedEnvelope(value: unknown): boolean {
  return (
    typeof value === "object" &&
    value !== null &&
    !Array.isArray(value) &&
    Reflect.get(value, "kind") === DOCUMENT_DELETE &&
    (!("version" in value) || value.version !== FORMAT_VERSION)
  );
}
function readEntryIfPresent(storage: Storage | undefined, name: string): unknown {
  return storage === undefined ? undefined : readEntry(storage, name);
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

  static #settled(write: Pick<KeptWrite, "presentation" | "state">): boolean {
    return write.state.status === "refused" || write.presentation === "quiet";
  }

  keep(write: KeptWrite): boolean {
    if (
      this.#retired ||
      write.kind === DOCUMENT_DELETE ||
      (write.request !== null && artifactDeleteSegment(write.request) !== undefined)
    )
      return false;
    const name = `${ENTRY_PREFIX}${write.key}`;
    if (isManagedEnvelope(readEntryIfPresent(this.#storage, name))) return false;
    let kept = this.#storage !== undefined;
    try {
      this.#storage?.setItem(name, JSON.stringify({ ...write, version: FORMAT_VERSION }));
    } catch {
      removeEntry(this.#storage, name);
      kept = false;
    }
    this.#confirm(write.key, WriteStorage.#settled(write));
    return kept;
  }

  keepNothing(write: Pick<KeptWrite, "key" | "presentation" | "state">): void {
    if (this.#retired) return;
    const name = `${ENTRY_PREFIX}${write.key}`;
    if (isManagedEnvelope(readEntryIfPresent(this.#storage, name))) return;
    removeEntry(this.#storage, name);
    this.#confirm(write.key, WriteStorage.#settled(write));
  }

  forget(key: string): void {
    if (this.#retired) return;
    const name = `${ENTRY_PREFIX}${key}`;
    if (isManagedEnvelope(readEntryIfPresent(this.#storage, name))) return;
    removeEntry(this.#storage, name);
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

  readManaged(key: string, login: string): ManagedDeleteSlot | undefined {
    if (this.#retired || this.#storage === undefined) return undefined;
    try {
      const raw = this.#storage.getItem(`${ENTRY_PREFIX}${key}`);
      if (raw === null) return undefined;
      const record: unknown = JSON.parse(raw);
      if (isDurableDelete(record) && record.key === key && record.login === login) {
        return { raw, record };
      }
    } catch {}
    return undefined;
  }

  replaceManaged(
    expected: ManagedDeleteSlot | undefined,
    record: DurableDeleteRecord
  ): ManagedDeleteSlot | undefined {
    if (
      expected !== undefined &&
      (expected.record.key !== record.key ||
        expected.record.login !== record.login ||
        record.revision !== expected.record.revision + 1)
    ) {
      return undefined;
    }
    return this.#saveManaged(expected?.raw ?? null, record);
  }

  #saveManaged(
    expected: string | null,
    record: DurableDeleteRecord
  ): ManagedDeleteSlot | undefined {
    const storage = this.#storage;
    if (this.#retired || storage === undefined || !isDurableDelete(record)) return undefined;
    const name = `${ENTRY_PREFIX}${record.key}`;
    try {
      if (storage.getItem(name) !== expected) return undefined;
      const raw = JSON.stringify(record);
      storage.setItem(name, raw);
      this.#confirm(record.key, !deleteHoldsUnload(record));
      return { raw, record };
    } catch {
      return undefined;
    }
  }

  removeManaged({ raw, record }: ManagedDeleteSlot): boolean {
    if (this.#retired || this.#storage === undefined) return false;
    const name = `${ENTRY_PREFIX}${record.key}`;
    try {
      if (this.#storage.getItem(name) !== raw) return false;
      this.#storage.removeItem(name);
      this.#confirm(record.key, true);
      return true;
    } catch {
      return false;
    }
  }

  managedInactive(key: string): void {
    this.#confirm(key, true);
  }

  load(login: string, managed?: (slot: ManagedDeleteSlot) => void, ordinary = true): KeptWrite[] {
    const storage = this.#storage;
    if (storage === undefined || this.#retired) return [];
    const loaded: KeptWrite[] = [];
    for (const name of entryNames(storage, ENTRY_PREFIX)) {
      let raw: string | null;
      let entry: unknown;
      try {
        raw = storage.getItem(name);
      } catch {
        continue;
      }
      if (raw === null) continue;
      try {
        entry = JSON.parse(raw);
      } catch {
        removeEntry(storage, name);
        continue;
      }
      if (isManagedEnvelope(entry)) {
        if (!isDurableDelete(entry) || `${ENTRY_PREFIX}${entry.key}` !== name)
          removeEntry(storage, name);
        else if (entry.login === login) managed?.({ raw, record: entry });
        continue;
      }
      if (!keptEntryShape(entry) || `${ENTRY_PREFIX}${entry.key}` !== name) {
        removeEntry(storage, name);
        continue;
      }
      const { carried: keptCarried, made, subject, version: _version, ...write } = entry;
      const derived = write.sent && write.request !== null ? write.request.method : null;
      const carried = keptCarried === undefined ? derived : keptCarried;
      const method = write.request?.method ?? carried;
      const keyed = write.keyed ?? (method === null || alwaysUnderKey(method));
      const withoutKey = sentWithoutTheKeyItsRouteReads(write, carried, keyed);
      const unseen = withoutKey && !refusedOutright(write.state) ? "elsewhere" : write.unseen;
      const normalized: KeptWrite = {
        ...write,
        carried: withoutKey ? null : carried,
        keyed,
        made: made ?? DEFAULT_MADE,
        ...(subject === undefined ? {} : { subject }),
        ...(unseen === undefined ? {} : { unseen }),
      };
      const record = migrateDocumentDelete(normalized);
      if (record !== undefined) {
        if (entry.login === login) {
          if (record === null) removeEntry(storage, name);
          else {
            const migrated = this.#saveManaged(raw, record);
            managed?.(migrated ?? { raw, record, migrationFailed: true });
          }
        }
      } else if (ordinary) {
        if (entry.login === login) loaded.push(normalized);
        else removeEntry(storage, name);
      }
    }
    return loaded.sort((a, b) => a.pressedAt - b.pressedAt);
  }

  clear(): void {
    if (this.#retired) return;
    this.#dropAll();
  }

  dropManagedLogin(login: string): void {
    const storage = this.#storage;
    if (storage === undefined || this.#retired) return;
    for (const name of entryNames(storage, ENTRY_PREFIX)) {
      const key = name.slice(ENTRY_PREFIX.length);
      const slot = this.readManaged(key, login);
      if (slot !== undefined) this.removeManaged(slot);
      else {
        const entry = readEntry(storage, name);
        if (
          keptEntryShape(entry) &&
          entry.key === key &&
          entry.login === login &&
          (entry.kind === DOCUMENT_DELETE ||
            (entry.request !== null && artifactDeleteSegment(entry.request) !== undefined))
        ) {
          removeEntry(storage, name);
        }
      }
    }
  }

  clearOrdinary(): void {
    if (this.#retired || this.#storage === undefined) return;
    for (const name of entryNames(this.#storage, ENTRY_PREFIX)) {
      let raw: string | null;
      try {
        raw = this.#storage.getItem(name);
      } catch {
        continue;
      }
      if (raw === null) continue;
      let entry: unknown;
      try {
        entry = JSON.parse(raw);
      } catch {}
      if (
        isManagedEnvelope(entry) ||
        (keptEntryShape(entry) &&
          (entry.kind === DOCUMENT_DELETE ||
            (entry.request !== null && artifactDeleteSegment(entry.request) !== undefined)))
      )
        continue;
      removeEntry(this.#storage, name);
      this.#confirm(name.slice(ENTRY_PREFIX.length), true);
    }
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
