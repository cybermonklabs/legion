import type { WriteMethod } from "../api/client";
import type { KeptFiles } from "../features/writes/kept-files";
import {
  KEPT_SEND_RESUME_MS,
  type KeptState,
  resetWriteStorage,
  WriteStorage,
} from "../features/writes/write-storage";
import { plainWrite } from "../features/writes/write-store";

export interface MemoryFiles extends KeptFiles {
  readonly rows: Map<string, File>;
}

export function memoryFiles(): MemoryFiles {
  const rows = new Map<string, { login: string; file: File }>();
  const files = new Map<string, File>();
  return {
    delete: async (key) => {
      rows.delete(key);
      files.delete(key);
    },
    get: async (key) => rows.get(key)?.file,
    keepOnly: async (login) => {
      for (const [key, row] of rows) {
        if (row.login !== login) {
          rows.delete(key);
          files.delete(key);
        }
      }
    },
    put: async (key, login, file) => {
      rows.set(key, { file, login });
      files.set(key, file);
      return true;
    },
    rows: files,
  };
}

export class UnloadTarget extends EventTarget {
  listeners = 0;

  override addEventListener(
    type: string,
    listener: EventListenerOrEventListenerObject | null,
    options?: AddEventListenerOptions | boolean
  ): void {
    if (type === "beforeunload") this.listeners += 1;
    super.addEventListener(type, listener, options);
  }

  override removeEventListener(
    type: string,
    listener: EventListenerOrEventListenerObject | null,
    options?: EventListenerOptions | boolean
  ): void {
    if (type === "beforeunload") this.listeners -= 1;
    super.removeEventListener(type, listener, options);
  }

  asks(): boolean {
    const leaving = new Event("beforeunload", { cancelable: true });
    this.dispatchEvent(leaving);
    return leaving.defaultPrevented;
  }
}

export interface KeptTab {
  readonly storage: Storage;
  page: (unload?: EventTarget) => WriteStorage;
  kept: (key: string) => unknown;
  close: () => void;
}

export function keptTab(): KeptTab {
  const items = new Map<string, string>();
  const storage: Storage = {
    clear: () => items.clear(),
    getItem: (name) => items.get(name) ?? null,
    key: (index) => [...items.keys()][index] ?? null,
    get length() {
      return items.size;
    },
    removeItem: (name) => {
      items.delete(name);
    },
    setItem: (name, value) => {
      items.set(name, String(value));
    },
  };
  const pages: WriteStorage[] = [];
  return {
    close: () => {
      for (const page of pages) page.retire();
    },
    kept: (key) => {
      const value = items.get(`dispatch.write:${key}`);
      return value === undefined ? undefined : JSON.parse(value);
    },
    page: (unload = new UnloadTarget()) => {
      const page = new WriteStorage(storage, unload);
      pages.push(page);
      return page;
    },
    storage,
  };
}

export function pressedLongAgo(tab: KeptTab, key: string): void {
  const kept = tab.kept(key) as object;
  tab.storage.setItem(
    `dispatch.write:${key}`,
    JSON.stringify({ ...kept, pressedAt: Date.now() - KEPT_SEND_RESUME_MS - 1 })
  );
}

export function keptLongAgo(
  key: string,
  label: string,
  made: string,
  carried: WriteMethod | null,
  state: KeptState
): void {
  window.sessionStorage.setItem(
    `dispatch.write:${key}`,
    JSON.stringify({
      carried,
      detail: null,
      key,
      keyed: true,
      kind: plainWrite.name,
      label,
      login: "alice",
      made,
      presentation: "indicator",
      pressedAt: Date.now() - KEPT_SEND_RESUME_MS - 1,
      request: { body: { body: "Yes" }, method: "POST", path: "/api/v1/asks/ask-1/comments" },
      sent: carried !== null,
      state,
      target: null,
      version: 1,
    })
  );
}

export const sameKeyRetryWords = (made: string): string =>
  `Retry sends it again. If you retry within 24 hours of the first try, Dispatch keeps it only once. After 24 hours, a Retry is a new write, and it can be ${made} twice.`;

export function keptWrites(): string[] {
  return Array.from({ length: window.sessionStorage.length }, (_, index) =>
    window.sessionStorage.key(index)
  ).filter((name): name is string => name?.startsWith("dispatch.write:") === true);
}

/** A reload of the page `leave` takes down, as far as its kept writes go: the tab keeps each write
 *  as it stood when the page went, before any cleanup of the page's view, which a reload never
 *  runs; the page's store keeps nothing more; and the next page's store takes them up once it
 *  resumes (`Writes.resume`). `pressedAgo` moves each one's press that much further back, as a
 *  page that reloads that much later finds it. */
export function reloadKeepingWrites(leave: () => void, pressedAgo = 0): void {
  const kept = keptWrites().map((name) => {
    const write = JSON.parse(window.sessionStorage.getItem(name) ?? "") as { pressedAt: number };
    return [name, { ...write, pressedAt: write.pressedAt - pressedAgo }] as const;
  });
  leave();
  resetWriteStorage();
  for (const [name, write] of kept) window.sessionStorage.setItem(name, JSON.stringify(write));
}

export function keyMinted(at: number): string {
  const hex = at.toString(16).padStart(12, "0");
  return `${hex.slice(0, 8)}-${hex.slice(8)}-7abc-9def-0123456789ab`;
}
