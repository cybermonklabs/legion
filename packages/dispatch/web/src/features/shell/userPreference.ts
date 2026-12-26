import { useQuery } from "@tanstack/react-query";
import { useCallback, useRef, useSyncExternalStore } from "react";

import { whoAmIQuery } from "../../api/queries";

export type UserPreference =
  | "inbox.folded-groups"
  | "inbox.pane-width"
  | "inbox.thread-order"
  | "issue.details"
  | "issue.margin-sections"
  | "issue.page"
  | "issues.across"
  | "project.board-edges"
  | "project.board-lanes"
  | "project.issue-filters"
  | "project.issue-view"
  | "search.answer-card"
  | "search.recents"
  | "shell.margin"
  | "shell.margin-width"
  | "shell.sidebar";

export function userPreferenceStorageKey(login: string, preference: UserPreference): string {
  return `dispatch.${preference}:${login}`;
}

/** Whether any reader of this browser has turned a preview on, which no login is needed to read. */
export function previewStoredOn(preference: UserPreference): boolean {
  const prefix = `dispatch.${preference}:`;
  try {
    for (let index = 0; index < window.localStorage.length; index++) {
      const key = window.localStorage.key(index);
      if (key?.startsWith(prefix) === true && window.localStorage.getItem(key) === "on")
        return true;
    }
  } catch {}
  return false;
}

export function legacyPinnedAgentsKey(login: string): string {
  return `dispatch.agents.pinned:${login}`;
}

type UserPreferenceIdentity = "failed" | "pending" | "resolved";

interface UserPreferenceOptions<T> {
  failed?: T;
  pending?: T;
}

function preferenceValue<T>(
  identity: UserPreferenceIdentity,
  login: string | undefined,
  preference: UserPreference,
  read: (stored: string | null) => T,
  options: UserPreferenceOptions<T> | undefined
): T {
  const fallback = read(
    identity === "resolved" && login !== undefined
      ? window.localStorage.getItem(userPreferenceStorageKey(login, preference))
      : null
  );
  if (identity === "resolved") return fallback;
  return identity === "pending" ? (options?.pending ?? fallback) : (options?.failed ?? fallback);
}

type PreferenceChange =
  | { readonly kind: "written"; readonly value: unknown }
  | { readonly kind: "stored"; readonly text: string | null };

interface PreferenceStore {
  change: PreferenceChange | undefined;
  readonly listeners: Set<() => void>;
  readonly stored: boolean;
}

const stores = new Map<string, PreferenceStore>();

let mountedReaders = 0;

function storeOf(key: string, stored: boolean): PreferenceStore {
  let store = stores.get(key);
  if (store === undefined) {
    store = { change: undefined, listeners: new Set(), stored };
    stores.set(key, store);
  }
  return store;
}

function publish(store: PreferenceStore, change: PreferenceChange): void {
  store.change = change;
  for (const listener of store.listeners) listener();
}

function onStorage(event: StorageEvent): void {
  const key = event.key;
  if (key === null) {
    for (const store of stores.values()) {
      if (store.stored) publish(store, { kind: "stored", text: null });
    }
  } else {
    const store = stores.get(key);
    if (store?.stored) publish(store, { kind: "stored", text: event.newValue });
  }
}

function subscribe(key: string, stored: boolean, listener: () => void): () => void {
  const store = storeOf(key, stored);
  store.listeners.add(listener);
  mountedReaders += 1;
  if (mountedReaders === 1) window.addEventListener("storage", onStorage);
  return () => {
    store.listeners.delete(listener);
    if (store.listeners.size === 0 && stores.get(key) === store) stores.delete(key);
    mountedReaders -= 1;
    if (mountedReaders === 0) window.removeEventListener("storage", onStorage);
  };
}

interface Held<T> {
  readonly change: PreferenceChange | undefined;
  readonly key: string;
  readonly value: T;
}

export function useUserPreference<T>(
  preference: UserPreference,
  read: (stored: string | null) => T,
  write: (value: T) => string,
  options?: UserPreferenceOptions<T>
): [T, (next: T) => void] {
  const whoAmI = useQuery(whoAmIQuery());
  const login = whoAmI.data?.login;
  const identity: UserPreferenceIdentity =
    login !== undefined ? "resolved" : whoAmI.isPending ? "pending" : "failed";
  const readRef = useRef(read);
  readRef.current = read;
  const optionsRef = useRef(options);
  optionsRef.current = options;
  const stored = login !== undefined;
  const key = stored ? userPreferenceStorageKey(login, preference) : `${identity}:${preference}`;
  const held = useRef<Held<T>>(undefined);
  const subscribeKey = useCallback(
    (listener: () => void) => subscribe(key, stored, listener),
    [key, stored]
  );
  const value = useSyncExternalStore(subscribeKey, () => {
    const change = stores.get(key)?.change;
    let current = held.current;
    if (current === undefined || current.key !== key) {
      const first = preferenceValue(
        identity,
        login,
        preference,
        readRef.current,
        optionsRef.current
      );
      current = { change, key, value: first };
    } else if (change !== undefined && change !== current.change) {
      current = {
        change,
        key,
        value: change.kind === "written" ? (change.value as T) : readRef.current(change.text),
      };
    }
    held.current = current;
    return current.value;
  });
  const setAndPersist = useCallback(
    (next: T) => {
      if (login !== undefined) {
        const text = write(next);
        if (window.localStorage.getItem(key) !== text) window.localStorage.setItem(key, text);
      }
      publish(storeOf(key, stored), { kind: "written", value: next });
    },
    [key, login, stored, write]
  );
  return [value, setAndPersist];
}
