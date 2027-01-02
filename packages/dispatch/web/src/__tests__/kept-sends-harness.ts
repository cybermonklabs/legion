import type { WriteMethod } from "../api/client";
import type { KeptFiles } from "../features/writes/kept-files";
import {
  laterReplayTime,
  type ReplayLedger,
  type ReplayStamp,
  type ReplayTime,
  replayRefuses,
} from "../features/writes/replay-ledger";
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

interface MemoryTake {
  readonly login: string;
  readonly permit: ReplayTime;
}

export class MemoryReplayLedger implements ReplayLedger {
  readonly #taken = new Map<string, MemoryTake>();
  readonly #fences = new Map<string, ReplayTime>();
  readonly #closed = new Map<string, ReplayTime>();
  refuseTakes = false;
  refuseFences = false;
  refuseCloses = false;
  takes = 0;

  copy(): MemoryReplayLedger {
    const copy = new MemoryReplayLedger();
    for (const [id, take] of this.#taken) copy.#taken.set(id, take);
    for (const [login, at] of this.#fences) copy.#fences.set(login, at);
    for (const [key, at] of this.#closed) copy.#closed.set(key, at);
    return copy;
  }

  #refuses(key: string, login: string, stamp: ReplayStamp): boolean {
    return (
      replayRefuses(this.#fences.get(login), stamp) || replayRefuses(this.#closed.get(key), stamp)
    );
  }

  async mayReplay(key: string, login: string, stamp: ReplayStamp): Promise<boolean> {
    return !this.refuseTakes && !this.#refuses(key, login, stamp);
  }

  close(key: string, now: ReplayTime): boolean {
    if (this.refuseCloses) return false;
    this.#closed.set(key, laterReplayTime(now, this.#closed.get(key)));
    return true;
  }

  async take(key: string, login: string, permit: ReplayTime): Promise<boolean> {
    this.takes += 1;
    const id = JSON.stringify([key, permit.clock]);
    if (this.refuseTakes || this.#refuses(key, login, permit) || this.#taken.has(id)) {
      return false;
    }
    this.#taken.set(id, { login, permit });
    return true;
  }

  evict(): void {
    this.#taken.clear();
    this.#fences.clear();
    this.#closed.clear();
  }

  async signedOut(login: string, now: ReplayTime): Promise<boolean> {
    if (this.refuseFences) return false;
    const fence = laterReplayTime(now, this.#fences.get(login));
    this.#fences.set(login, fence);
    for (const [id, take] of this.#taken) {
      if (take.login === login && replayRefuses(fence, take.permit)) this.#taken.delete(id);
    }
    return true;
  }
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
  readonly ledger: MemoryReplayLedger;
  page: (unload?: EventTarget) => WriteStorage;
  kept: (key: string) => unknown;
  close: () => void;
}

export function keptTab(ledger = new MemoryReplayLedger()): KeptTab {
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
    ledger,
    page: (unload = new UnloadTarget()) => {
      const page = new WriteStorage(storage, unload, ledger);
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
