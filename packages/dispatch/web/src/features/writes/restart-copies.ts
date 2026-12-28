import { newSendKey } from "../../lib/send-key";
import { entryNames, pageStorage, readEntry, removeEntry } from "./tab-storage";

const TAB = "dispatch.tab-owner";
const COPY = "dispatch.restart:";
const MIRRORED = "dispatch.mirrored:";
const OWNER = "dispatch.owner:";
const LEASE_MS = 5000;
let tabStorage: Storage | undefined;
let owner: string | undefined;
let release: (() => void) | undefined;
let database: Promise<IDBDatabase> | undefined;
const lost = new Set<string>();
const notifications = new EventTarget();

function warn(event: BeforeUnloadEvent) {
  event.preventDefault();
  event.returnValue = true;
}

function recordLoss(key: string, failed: boolean) {
  const before = lost.size;
  if (failed) lost.add(key);
  else lost.delete(key);
  if (before === lost.size) return;
  if (before === 0) window.addEventListener("beforeunload", warn);
  if (lost.size === 0) window.removeEventListener("beforeunload", warn);
  notifications.dispatchEvent(new Event("change"));
}

export function listenForCopies(notify: () => void) {
  const changed = (event: StorageEvent) => {
    if (event.key === null || event.key.startsWith(COPY)) notify();
  };
  notifications.addEventListener("change", notify);
  window.addEventListener("storage", changed);
  return () => {
    notifications.removeEventListener("change", notify);
    window.removeEventListener("storage", changed);
  };
}

export function hasLostCopy() {
  return lost.size !== 0;
}

function openLeases(): Promise<IDBDatabase> {
  if (database) return database;
  const { promise, resolve, reject } = Promise.withResolvers<IDBDatabase>();
  const request = indexedDB.open("dispatch-tab-leases", 1);
  request.onupgradeneeded = () => request.result.createObjectStore("leases");
  request.onerror = () => reject(request.error);
  request.onblocked = () => reject(new Error("The browser could not open the tab leases."));
  request.onsuccess = () => resolve(request.result);
  database = promise;
  return promise;
}

async function lease(id: string, token: string, operation: "claim" | "release" | "renew") {
  const db = await openLeases();
  const { promise, resolve, reject } = Promise.withResolvers<boolean>();
  const tx = db.transaction("leases", "readwrite");
  const store = tx.objectStore("leases");
  const read = store.get(id);
  let acquired = false;
  read.onsuccess = () => {
    const held = read.result as { token: string; until: number } | undefined;
    if (operation === "release") {
      if (held?.token === token) store.delete(id);
      return;
    }
    if (operation === "renew" && held?.token !== token) return;
    if (held !== undefined && held.token !== token && held.until > Date.now()) return;
    store.put({ token, until: Date.now() + LEASE_MS }, id);
    acquired = true;
  };
  tx.oncomplete = () => resolve(acquired);
  tx.onabort = () => reject(tx.error);
  return promise;
}

async function acquire(id: string, hold: boolean): Promise<(() => void) | undefined> {
  if (navigator.locks !== undefined) {
    const claimed = Promise.withResolvers<(() => void) | undefined>();
    const done = Promise.withResolvers<void>();
    void navigator.locks.request(OWNER + id, { ifAvailable: true }, (lock) => {
      claimed.resolve(lock === null ? undefined : done.resolve);
      if (lock !== null) return done.promise;
    }).catch(claimed.reject);
    return claimed.promise;
  }
  const token = newSendKey();
  if (!(await lease(id, token, "claim"))) return undefined;
  const timer = hold ? window.setInterval(() => {
    void lease(id, token, "renew").then((ok) => {
      if (!ok) window.clearInterval(timer);
    }).catch(() => window.clearInterval(timer));
  }, LEASE_MS / 3) : undefined;
  return () => {
    window.clearInterval(timer);
    void lease(id, token, "release").catch(() => undefined);
  };
}

function reconcileOwnCopies(session: Storage, tab: string) {
  for (const marker of entryNames(session, MIRRORED)) {
    const name = marker.slice(MIRRORED.length);
    try {
      if (localStorage.getItem(`${COPY}${tab}:${name}`) === null) {
        session.removeItem(name);
        session.removeItem(marker);
      }
    } catch {
      recordLoss(name, true);
    }
  }
}

export async function startTab() {
  const session = pageStorage();
  if (session === undefined) return;
  tabStorage = session;
  try {
    const previous = session.getItem(TAB);
    let id = previous ?? newSendKey();
    let unlock = await acquire(id, true);
    if (unlock === undefined) {
      id = newSendKey();
      unlock = await acquire(id, true);
      if (unlock === undefined) return;
      for (const prefix of ["dispatch.write:", "dispatch.draft:", MIRRORED]) {
        for (const key of entryNames(session, prefix)) removeEntry(session, key);
      }
    }
    owner = id;
    release = unlock;
    session.setItem(TAB, id);
    if (id === previous) reconcileOwnCopies(session, id);
    window.addEventListener("pagehide", () => {
      release?.();
      release = undefined;
    }, { once: true });
    window.addEventListener("pageshow", (event) => {
      if (event.persisted) window.location.reload();
    });
  } catch {
    release?.();
    owner = undefined;
  }
}

export function saveCopy(storage: Storage, name: string, bytes: string) {
  storage.setItem(name, bytes);
  if (storage !== tabStorage) return;
  const key = `${COPY}${owner}:${name}`;
  const marker = `${MIRRORED}${name}`;
  try {
    if (owner === undefined) throw new Error("No tab owner");
    localStorage.setItem(key, bytes);
    storage.setItem(marker, "");
    recordLoss(name, false);
  } catch {
    removeEntry(storage, marker);
    try { localStorage.removeItem(key); } catch {}
    recordLoss(name, true);
  }
}

export function removeCopy(storage: Storage | undefined, name: string) {
  removeEntry(storage, name);
  if (storage === undefined || storage !== tabStorage) return;
  removeEntry(storage, `${MIRRORED}${name}`);
  try {
    localStorage.removeItem(`${COPY}${owner}:${name}`);
    recordLoss(name, false);
  } catch {
    recordLoss(name, true);
  }
}

export function clearCopies(login: string) {
  if (tabStorage === undefined) return;
  try {
    for (const key of entryNames(localStorage, COPY)) {
      const value = readEntry(localStorage, key);
      if (value && typeof value === "object" && Reflect.get(value, "login") === login) {
        localStorage.removeItem(key);
      }
    }
    notifications.dispatchEvent(new Event("change"));
  } catch {
    recordLoss(login, true);
  }
}

export interface Copy {
  key: string;
  tab: string;
  name: string;
  bytes: string;
  value: unknown;
  occupied: boolean;
}

export async function copiesFor(login: string, prefix: string): Promise<Copy[]> {
  if (owner === undefined) return [];
  const copies: Copy[] = [];
  const live = new Map<string, boolean>();
  for (const key of entryNames(localStorage, COPY)) {
    const separator = key.indexOf(":", COPY.length);
    const tab = key.slice(COPY.length, separator);
    const name = key.slice(separator + 1);
    if (separator < 0 || tab === owner || !name.startsWith(prefix)) continue;
    const bytes = localStorage.getItem(key);
    if (bytes === null) continue;
    let value: unknown;
    try { value = JSON.parse(bytes); } catch { continue; }
    if (!value || typeof value !== "object" || Reflect.get(value, "login") !== login) continue;
    if (!live.has(tab)) {
      if (navigator.locks !== undefined) {
        const snapshot = await navigator.locks.query();
        live.set(tab, snapshot.held?.some((lock) => lock.name === OWNER + tab) !== false);
      } else {
        const unlock = await acquire(tab, false);
        live.set(tab, unlock === undefined);
        unlock?.();
      }
    }
    copies.push({ key, tab, name, bytes, value, occupied: live.get(tab) === true });
  }
  return copies;
}

export async function takeCopy(copy: Copy, take: () => boolean) {
  if (copy.occupied) return;
  const unlock = await acquire(copy.tab, false);
  if (unlock === undefined) return;
  try {
    if (localStorage.getItem(copy.key) === copy.bytes && take()) {
      localStorage.removeItem(copy.key);
      notifications.dispatchEvent(new Event("change"));
    }
  } finally {
    unlock();
  }
}
