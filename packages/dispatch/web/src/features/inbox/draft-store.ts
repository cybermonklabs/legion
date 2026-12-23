import { type Dispatch, type SetStateAction, useCallback, useSyncExternalStore } from "react";

import { keyedListeners } from "../../lib/keyed-listeners";
import { ownWords } from "../threads/quote-reply";
import {
  dropsEntry,
  type EntryVerdict,
  entryNames,
  judgeEntry,
  loginOf,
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

/** The format's version: an entry of any other is left as it stands, never read. */
const FORMAT_VERSION = 1;

const keptDraftShape = shape.record({
  login: shape.string,
  text: shape.string,
  version: shape.oneOf(FORMAT_VERSION),
}) satisfies Shape<{ readonly login: string; readonly text: string; readonly version: 1 }>;

/** What a store makes of one of its entries (`judgeEntry`), the draft its kind reads in it where
 *  it reads one, with the words it was kept as. */
type EntryJudged<D> =
  | Exclude<EntryVerdict<unknown>, { readonly verdict: "read" }>
  | { readonly verdict: "read"; readonly draft: D; readonly text: string };

/**
 * The longest draft a store keeps for a reload, in UTF-16 code units of the words it keeps for a
 * key (`DraftKind.kept`): a composer's draft, an answer and a reply as they were typed. It is
 * twice the longest block Dispatch takes in a body (32,000 units). A longer draft stays in the
 * page while it is open, and the page says it is not kept (`DraftsNotKept`).
 */
export const DRAFT_KEPT_UNITS = 65_536;

export const STORE_KEPT_UNITS = 262_144;

/** Why the tab does not keep a draft for a reload, which the page says (`DraftsNotKept`): it is
 *  longer than `DRAFT_KEPT_UNITS`, its store holds `STORE_KEPT_UNITS` already, the browser
 *  refused the write (its storage for the tab is full, or the page has none), or its key holds an
 *  entry this page cannot read, which it leaves as it stands (`taken`). */
export type NotKeptReason = "too long" | "store full" | "refused" | "taken";

/** The order the page names the reasons in. */
const REASONS: readonly NotKeptReason[] = ["too long", "store full", "refused", "taken"];

const notKept = new Map<string, NotKeptReason>();
const notKeptListeners = new Set<() => void>();
let notKeptReasons: readonly NotKeptReason[] = [];

function noteNotKept(entry: string, reason: NotKeptReason | undefined): void {
  if (notKept.get(entry) === reason) return;
  if (reason === undefined) notKept.delete(entry);
  else notKept.set(entry, reason);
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

/** The names of the entries under a store name none of `STORE_NAMES` is: a later build's store,
 *  or one the app no longer has. No store of this page reads them. */
function unknownStoreEntries(storage: Storage): string[] {
  const known = STORE_NAMES.map((name) => `${ENTRY_PREFIX}${name}:`);
  return entryNames(storage, ENTRY_PREFIX).filter(
    (entry) => !known.some((prefix) => entry.startsWith(prefix))
  );
}

/** Drops every entry of a store name none of `STORE_NAMES` is that no build can read (its text
 *  does not parse) or that another person than `login` kept, and leaves every other as it stands:
 *  an entry of a store the app has is that store's own load to judge. */
function dropUnknownStores(storage: Storage, login: string): void {
  for (const entry of unknownStoreEntries(storage)) {
    const { verdict } = judgeEntry(storage, entry, shape.unknown, login);
    if (dropsEntry(verdict)) removeEntry(storage, entry);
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

  /** What the store makes of the entry `entry` holds, as kept for `login` (undefined where the
   *  caller names nobody): an entry of its format is one it reads only where its kind reads the
   *  draft in it, and is otherwise one it cannot read, as an entry of another format is. */
  const judge = (entry: string, login: string | undefined): EntryJudged<D> => {
    if (storage === undefined) return { verdict: "absent" };
    const judged = judgeEntry(storage, entry, keptDraftShape, login);
    if (judged.verdict !== "read") return judged;
    const draft = kind.parse(judged.value.text, judged.value);
    return draft === undefined
      ? { value: judged.value, verdict: "unreadable" }
      : { draft, text: judged.value.text, verdict: "read" };
  };

  /** Writes the key's entry for `draft`, whose words are `text`, or says why the tab does not
   *  keep it: an entry under the key this page cannot read stays as it stands, and the draft is
   *  not kept (`taken`), whatever room the store has. A key whose entry the store wrote or read
   *  (`keptUnits`) holds its own, so only another key's entry is judged. The kind's own fields
   *  come first, so none of them can stand for the entry's own. */
  const write = (key: string, draft: D, text: string): NotKeptReason | undefined => {
    const before = keptUnits.get(key) ?? 0;
    if (text.length > DRAFT_KEPT_UNITS) return "too long";
    if (!keptUnits.has(key) && judge(`${prefix}${key}`, owner).verdict === "unreadable") {
      return "taken";
    }
    if (keptTotal - before + text.length > STORE_KEPT_UNITS) return "store full";
    if (storage === undefined) return "refused";
    try {
      storage.setItem(
        `${prefix}${key}`,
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
    if (units !== undefined || judge(`${prefix}${key}`, owner).verdict !== "unreadable") {
      removeEntry(storage, `${prefix}${key}`);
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
    if (empty || (reason !== undefined && reason !== "taken")) unkeep(key);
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
      dropUnknownStores(storage, login);
      for (const entry of entryNames(storage, prefix)) {
        const key = entry.slice(prefix.length);
        const judged = judge(entry, login);
        if (dropsEntry(judged.verdict)) {
          removeEntry(storage, entry);
          continue;
        }
        if (judged.verdict !== "read") continue;
        if (kind.isEmpty(judged.draft)) {
          removeEntry(storage, entry);
          continue;
        }
        keptUnits.set(key, judged.text.length);
        keptTotal += judged.text.length;
        if (drafts.has(key)) continue;
        loaded.add(key);
        drafts.set(key, judged.draft);
        tell(key);
      }
    }
    for (const [key, draft] of drafts) {
      if (!loaded.has(key)) keep(key, draft);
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

  /** Forgets every draft, in the page and every entry of this store's in the tab but one it
   *  cannot read, which stays as it stands: another person's sign-in, and the unit-test preload. */
  const reset = (): void => {
    ended = false;
    forget();
    if (storage !== undefined) {
      for (const entry of entryNames(storage, prefix)) {
        if (judge(entry, undefined).verdict !== "unreadable") removeEntry(storage, entry);
      }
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
        removeEntry(storage, entry);
        return;
      }
      try {
        storage.setItem(
          entry,
          JSON.stringify({ ...kept, ...kind.fields?.(next), text: kind.kept(next) })
        );
      } catch {}
    },
    signedIn: (login) => {
      if (login === undefined || login === owner) return;
      if (owner !== undefined) reset();
      ended = false;
      owner = login;
      load(login);
    },
    signedOut: (login) => {
      if (login === owner) {
        forget();
        ended = true;
      }
      if (storage === undefined) return;
      for (const entry of [...entryNames(storage, prefix), ...unknownStoreEntries(storage)]) {
        if (loginOf(readEntry(storage, entry)) === login) removeEntry(storage, entry);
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
