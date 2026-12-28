import { type Dispatch, type SetStateAction, useCallback, useSyncExternalStore } from "react";

import { keyedListeners } from "../../lib/keyed-listeners";
import { ownWords } from "../threads/quote-reply";
import { copiesFor, removeCopy, saveCopy, takeCopy } from "../writes/restart-copies";
import {
  entryNames,
  pageStorage,
  readEntry,
  removeEntry,
  type Shape,
  shape,
} from "../writes/tab-storage";

export const EMPTY_DRAFT_REFUSAL = "Write something first.";

export function emptyDraftRefusal(text: string): string | null {
  return ownWords(text).trim() === "" ? EMPTY_DRAFT_REFUSAL : null;
}

type DraftFact = string | number | boolean | null | undefined;

export interface DraftStore<D = string> {
  read(key: string): D;
  reload(): void;
  reset(): void;
  set(key: string, next: SetStateAction<D>): void;
  updateKept(login: string, key: string, update: (draft: D) => D): void;
  signedIn(login: string | undefined): void;
  signedOut(login: string): void;
  subscribe(key: string, listener: () => void): () => void;
  useDraft(key: string): [D, Dispatch<SetStateAction<D>>];
  useSelected<T extends DraftFact>(key: string, select: (draft: D) => T): T;
}

export interface DraftKind<D> {
  readonly empty: D;
  readonly isEmpty: (draft: D) => boolean;
  readonly kept: (draft: D) => string;
  readonly fields?: (draft: D) => Readonly<Record<string, boolean | string | readonly string[]>>;
  readonly parse: (text: string, entry: Readonly<Record<string, unknown>>) => D | undefined;
  readonly same: (left: D, right: D) => boolean;
}

const TEXT_DRAFTS: DraftKind<string> = {
  empty: "",
  isEmpty: (text) => text === "",
  kept: (text) => text,
  parse: (text) => text,
  same: (left, right) => left === right,
};

const ENTRY_PREFIX = "dispatch.draft:";

export const STORE_NAMES = ["unsent", "away", "answer", "reply", "live"] as const;

export type StoreName = (typeof STORE_NAMES)[number];

const swept = new WeakSet<Storage>();

const FORMAT_VERSION = 1;

const keptDraftShape = shape.record({
  login: shape.string,
  text: shape.string,
  version: shape.oneOf(FORMAT_VERSION),
}) satisfies Shape<{ readonly login: string; readonly text: string; readonly version: 1 }>;

export const DRAFT_KEPT_UNITS = 65_536;

export const STORE_KEPT_UNITS = 262_144;

export type NotKeptReason = "too long" | "store full" | "refused" | "occupied";

const REASONS: readonly NotKeptReason[] = ["too long", "store full", "refused", "occupied"];

const notKept = new Map<string, NotKeptReason>();
const notKeptListeners = new Set<() => void>();
let notKeptReasons: readonly NotKeptReason[] = [];

function confirmLeavingWithDraft(event: BeforeUnloadEvent): void {
  event.preventDefault();
  event.returnValue = true;
}

function noteNotKept(entry: string, reason: NotKeptReason | undefined): void {
  if (notKept.get(entry) === reason) return;
  const hadUnkeptDrafts = notKept.size > 0;
  if (reason === undefined) notKept.delete(entry);
  else notKept.set(entry, reason);
  if (typeof window !== "undefined") {
    if (!hadUnkeptDrafts && notKept.size > 0) {
      window.addEventListener("beforeunload", confirmLeavingWithDraft);
    } else if (hadUnkeptDrafts && notKept.size === 0) {
      window.removeEventListener("beforeunload", confirmLeavingWithDraft);
    }
  }
  const reasons = new Set(notKept.values());
  notKeptReasons = REASONS.filter((each) => reasons.has(each));
  for (const listener of notKeptListeners) listener();
}

const subscribeNotKept = (listener: () => void): (() => void) => {
  notKeptListeners.add(listener);
  return () => notKeptListeners.delete(listener);
};

export function useDraftsNotKept(): readonly NotKeptReason[] {
  return useSyncExternalStore(subscribeNotKept, () => notKeptReasons);
}

function dropUnknownStores(storage: Storage): void {
  if (swept.has(storage)) return;
  swept.add(storage);
  const known = STORE_NAMES.map((name) => `${ENTRY_PREFIX}${name}:`);
  for (const entry of entryNames(storage, ENTRY_PREFIX)) {
    if (!known.some((prefix) => entry.startsWith(prefix))) removeEntry(storage, entry);
  }
}

export function createDraftStore(
  name: StoreName,
  storage: Storage | undefined = pageStorage()
): DraftStore {
  return draftStore(name, TEXT_DRAFTS, storage);
}

export function draftStore<D>(
  name: StoreName,
  kind: DraftKind<D>,
  storage: Storage | undefined = pageStorage()
): DraftStore<D> {
  const drafts = new Map<string, D>();
  const { subscribe, tell } = keyedListeners();
  let owner: string | undefined;
  let ended = false;
  const prefix = `${ENTRY_PREFIX}${name}:`;
  const keptUnits = new Map<string, number>();
  let keptTotal = 0;
  const waiting = new Set<string>();

  const read = (key: string): D => drafts.get(key) ?? kind.empty;

  const write = (key: string, draft: D, text: string): NotKeptReason | undefined => {
    const entry = `${prefix}${key}`;
    const saved = storage === undefined ? undefined : readEntry(storage, entry);
    if (keptDraftShape(saved) && saved.login !== owner) return "occupied";
    const before = keptUnits.get(key) ?? 0;
    if (text.length > DRAFT_KEPT_UNITS) return "too long";
    if (keptTotal - before + text.length > STORE_KEPT_UNITS) return "store full";
    if (storage === undefined || saved === undefined) return "refused";
    try {
      saveCopy(
        storage,
        entry,
        JSON.stringify({
          ...kind.fields?.(draft),
          login: owner,
          text,
          version: FORMAT_VERSION,
        })
      );
    } catch {
      return "refused";
    }
    keptUnits.set(key, text.length);
    keptTotal += text.length - before;
    return undefined;
  };

  const unkeep = (key: string): void => {
    const units = keptUnits.get(key);
    if (storage !== undefined) {
      const entry = `${prefix}${key}`;
      const saved = readEntry(storage, entry);
      if (saved !== undefined && (!keptDraftShape(saved) || saved.login === owner)) {
        removeCopy(storage, entry);
      }
    }
    if (units === undefined) return;
    keptUnits.delete(key);
    keptTotal -= units;
  };

  const keep = (key: string, draft: D): void => {
    if (owner === undefined) return;
    const before = keptUnits.get(key) ?? 0;
    const empty = kind.isEmpty(draft);
    const reason = empty ? undefined : write(key, draft, kind.kept(draft));
    if (empty || reason !== undefined) unkeep(key);
    noteNotKept(`${prefix}${key}`, reason);
    if (reason === "store full" || reason === "refused") waiting.add(key);
    else waiting.delete(key);
    if ((keptUnits.get(key) ?? 0) >= before) return;
    for (const other of [...waiting]) {
      const waited = read(other);
      if (other === key || write(other, waited, kind.kept(waited)) !== undefined) continue;
      waiting.delete(other);
      noteNotKept(`${prefix}${other}`, undefined);
    }
  };

  const set = (key: string, next: SetStateAction<D>): void => {
    if (ended) return;
    const current = read(key);
    const update = next as (previous: D) => D;
    const draft = typeof next === "function" ? update(current) : next;
    if (kind.same(current, draft)) return;
    if (kind.isEmpty(draft)) drafts.delete(key);
    else drafts.set(key, draft);
    keep(key, draft);
    tell(key);
  };

  const load = (login: string): void => {
    const loaded = new Set<string>();
    if (storage !== undefined) {
      dropUnknownStores(storage);
      for (const entry of entryNames(storage, prefix)) {
        const key = entry.slice(prefix.length);
        const kept = readEntry(storage, entry);
        if (!keptDraftShape(kept)) {
          removeEntry(storage, entry);
          continue;
        }
        if (kept.login !== login) continue;
        const draft = kind.parse(kept.text, kept);
        if (draft === undefined || kind.isEmpty(draft)) {
          removeEntry(storage, entry);
          continue;
        }
        keptUnits.set(key, kept.text.length);
        keptTotal += kept.text.length;
        if (drafts.has(key)) continue;
        loaded.add(key);
        drafts.set(key, draft);
        tell(key);
      }
    }
    for (const [key, draft] of drafts) {
      if (!loaded.has(key)) keep(key, draft);
    }
  };

  const recover = async (login: string) => {
    if (storage === undefined || storage !== pageStorage()) return;
    for (const copy of await copiesFor(login, prefix)) {
      const kept = copy.value;
      if (copy.occupied || !keptDraftShape(kept)) continue;
      const key = copy.name.slice(prefix.length);
      await takeCopy(copy, () => {
        if (owner !== login || ended || drafts.has(key) || storage.getItem(copy.name) !== null) {
          return false;
        }
        const draft = kind.parse(kept.text, kept);
        if (draft === undefined || kind.isEmpty(draft)) return false;
        if (write(key, draft, kept.text) !== undefined) return false;
        drafts.set(key, draft);
        tell(key);
        return true;
      });
    }
  };

  function useSelected<T>(key: string, select: (draft: D) => T): T {
    const subscribeToKey = useCallback((listener: () => void) => subscribe(key, listener), [key]);
    return useSyncExternalStore(subscribeToKey, () => select(read(key)));
  }

  function useDraft(key: string): [D, Dispatch<SetStateAction<D>>] {
    const draft = useSelected(key, (whole) => whole);
    const setDraft = useCallback((next: SetStateAction<D>) => set(key, next), [key]);
    return [draft, setDraft];
  }

  const forget = (): void => {
    owner = undefined;
    for (const key of [...drafts.keys()]) set(key, kind.empty);
    for (const entry of [...notKept.keys()]) {
      if (entry.startsWith(prefix)) noteNotKept(entry, undefined);
    }
    keptUnits.clear();
    keptTotal = 0;
    waiting.clear();
  };

  const reset = (): void => {
    ended = false;
    forget();
    if (storage !== undefined) {
      for (const entry of entryNames(storage, prefix)) removeCopy(storage, entry);
    }
  };

  return {
    read,
    reload: () => {
      ended = false;
      forget();
    },
    reset,
    set,
    updateKept: (login, key, update) => {
      if (owner === login) {
        set(key, update);
        return;
      }
      if (storage === undefined) return;
      const entry = `${prefix}${key}`;
      const kept = readEntry(storage, entry);
      if (!keptDraftShape(kept) || kept.login !== login) return;
      const current = kind.parse(kept.text, kept);
      if (current === undefined) return;
      const next = update(current);
      if (kind.same(current, next)) return;
      if (kind.isEmpty(next)) {
        removeCopy(storage, entry);
        return;
      }
      try {
        saveCopy(
          storage,
          entry,
          JSON.stringify({ ...kept, ...kind.fields?.(next), text: kind.kept(next) })
        );
      } catch {}
    },
    signedIn: (login) => {
      if (login === undefined || login === owner) return;
      if (owner !== undefined) forget();
      ended = false;
      owner = login;
      load(login);
      void recover(login).catch(() => noteNotKept(prefix, "refused"));
    },
    signedOut: (login) => {
      if (login === owner) {
        forget();
        ended = true;
      }
      if (storage === undefined) return;
      for (const entry of entryNames(storage, prefix)) {
        const kept = readEntry(storage, entry);
        if (typeof kept === "object" && kept !== null && Reflect.get(kept, "login") === login) {
          removeCopy(storage, entry);
        }
      }
    },
    subscribe,
    useDraft,
    useSelected,
  };
}

export function resetDraftStorage(): void {
  const storage = pageStorage();
  if (storage !== undefined) {
    for (const entry of entryNames(storage, ENTRY_PREFIX)) removeEntry(storage, entry);
  }
  for (const entry of [...notKept.keys()]) noteNotKept(entry, undefined);
}
