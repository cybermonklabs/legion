import { DISPATCH_LOGIN_CHANGED } from "@legion/contracts/dispatch-api-constants";
import type { QueryClient } from "@tanstack/react-query";
import type { RefObject } from "react";

import {
  AnswerNotKeptError,
  ApiError,
  api,
  isKeyCommitted,
  isKeyInFlight,
  isUnauthorized,
} from "../../api/client";
import { askSignInAgain } from "../../api/query-client";
import { type AssembledTree, assembleTree } from "./assemble";
import { keptLinesEntry, keptLinesSignedOut } from "./kept-lines";
import {
  afterAddress,
  createRequest,
  editRequest,
  type FrozenWrite,
  isLineKey,
  type Line,
  type LineKind,
  landedRow,
  linesOfKept,
  needsFailsWhen,
  onlyAKind,
  placedFirst,
  refusalWords,
  respondsToAddress,
  type StoredNode,
  storedAddress,
  storedFrom,
  storedRowId,
  underAddress,
  withOpened,
  withoutLine,
} from "./tree-lines";
import { TREE_WORDS } from "./tree-words";

export const POST_PAUSE_MS = 10_000;

const RETRY_MS = [2_000, 5_000, 10_000, 30_000] as const;

export interface LinePlace {
  readonly parent: string | null;
  readonly after: string | null;
}

export interface LiftPlace {
  readonly parent: string | null;
  readonly after: string;
}

export interface LinesPage {
  readonly client: QueryClient;
  readonly treeNow: RefObject<AssembledTree>;
  readonly readAt: number;
  readonly readAgain: () => void;
  readonly onCreated?: (key: string, stored: StoredNode) => void;
  readonly live: string | null;
}

export interface LinesShown {
  readonly lines: readonly Line[];
  readonly sending: ReadonlySet<string>;
}

export interface TreeLineStore {
  readonly snapshot: () => LinesShown;
  readonly subscribe: (listener: () => void) => () => void;
  readonly attach: (page: { readonly current: LinesPage }) => () => void;
  readonly treeRead: (readAt: number) => void;
  readonly open: (line: Line) => void;
  readonly type: (key: string, text: string) => void;
  readonly setNegative: (key: string, negative: string) => void;
  readonly setKind: (key: string, kind: LineKind, text: string, place?: LiftPlace) => void;
  readonly move: (key: string, place: LinePlace) => void;
  readonly leave: (key: string) => void;
  readonly remove: (key: string) => void;
  readonly drop: (keys: readonly string[]) => void;
}

interface HeldStore extends TreeLineStore {
  readonly login: string | undefined;
  readonly ended: () => boolean;
  readonly end: () => void;
}

type Answer = { readonly made: StoredNode | undefined } | { readonly error: unknown };

interface Landing {
  readonly readAt: number | undefined;
  readonly again: boolean;
}

function isNotTheirSignIn(error: unknown): boolean {
  return (
    isUnauthorized(error) ||
    (error instanceof ApiError && error.status === 409 && error.code === DISPATCH_LOGIN_CHANGED)
  );
}

function refusedOutright(error: unknown): boolean {
  return (
    error instanceof ApiError &&
    error.status >= 400 &&
    error.status < 500 &&
    error.status !== 408 &&
    error.status !== 429 &&
    !isKeyInFlight(error)
  );
}

function landedBefore(answer: Answer): boolean {
  return (
    "error" in answer &&
    (isKeyCommitted(answer.error) || answer.error instanceof AnswerNotKeptError)
  );
}

const NO_TREE = assembleTree([]);

function createStore(login: string | undefined, issueKey: string): HeldStore {
  const entry = login === undefined ? undefined : keptLinesEntry(login, issueKey);
  const readKept = (fallback: string | null): string | null => {
    if (entry === undefined) return null;
    try {
      return window.localStorage.getItem(entry);
    } catch {
      return fallback;
    }
  };
  let written = readKept(null);
  let shown: LinesShown = { lines: linesOfKept(written), sending: new Set() };
  let ended = false;
  let lastLive: string | null = null;
  let lastTree: AssembledTree | undefined;
  const listeners = new Set<() => void>();
  const pages = new Set<{ readonly current: LinesPage }>();
  const flying = new Map<string, string>();
  const again = new Set<string>();
  const pauses = new Map<string, number>();
  const retries = new Map<string, { readonly timer: number; readonly tries: number }>();
  const unseen = new Map<string, Landing>();

  const lines = () => shown.lines;
  const lineOf = (key: string) => shown.lines.find((line) => line.key === key);
  const notify = () => {
    for (const listener of listeners) listener();
  };
  const show = (next: LinesShown) => {
    shown = next;
    notify();
  };
  const page = (): LinesPage | undefined => {
    let last: LinesPage | undefined;
    for (const each of pages) last = each.current;
    return last;
  };
  const treeOf = () => page()?.treeNow.current ?? lastTree ?? NO_TREE;
  const isLive = (key: string) =>
    pages.size === 0 ? lastLive === key : [...pages].some((each) => each.current.live === key);

  const stopTimers = () => {
    for (const timer of pauses.values()) window.clearTimeout(timer);
    pauses.clear();
    for (const retry of retries.values()) window.clearTimeout(retry.timer);
    retries.clear();
  };

  const emptied = () => {
    written = null;
    stopTimers();
    again.clear();
    unseen.clear();
    show({ ...shown, lines: [] });
  };

  const sync = () => {
    if (ended || entry === undefined) return;
    const raw = readKept(written);
    if (raw === written) return;
    if (raw === null) {
      emptied();
      return;
    }
    written = raw;
    show({ ...shown, lines: linesOfKept(raw) });
  };

  const keep = (next: readonly Line[]) => {
    if (entry === undefined) return;
    const raw = next.length === 0 ? null : JSON.stringify(next);
    try {
      if (raw === null) window.localStorage.removeItem(entry);
      else window.localStorage.setItem(entry, raw);
      written = raw;
    } catch {
      return;
    }
  };

  const commit = (change: (before: readonly Line[]) => readonly Line[]) => {
    if (ended) return;
    sync();
    const before = lines();
    const after = change(before);
    if (after === before || (after.length === 0 && before.length === 0)) return;
    keep(after);
    show({ ...shown, lines: after });
  };

  const patch = (key: string, change: Partial<Line> | ((line: Line) => Partial<Line>)) => {
    commit((before) =>
      before.map((line) =>
        line.key === key
          ? { ...line, ...(typeof change === "function" ? change(line) : change) }
          : line
      )
    );
  };

  const flight = (key: string, writeKey: string | undefined) => {
    if (writeKey === undefined) flying.delete(key);
    else flying.set(key, writeKey);
    show({ ...shown, sending: new Set(flying.keys()) });
  };

  const placeOf = (
    line: Line
  ): { readonly row: string | null; readonly under: string | undefined } | undefined => {
    if (line.parent === null || !isLineKey(line.parent)) {
      return { row: line.parent, under: underAddress(issueKey, line.parent, treeOf()) };
    }
    const parent = lineOf(line.parent);
    if (parent?.stored === undefined) return undefined;
    return { row: storedRowId(parent.stored), under: storedAddress(issueKey, parent.stored) };
  };

  const createOf = (line: Line): FrozenWrite | undefined => {
    if (line.create !== undefined) return line.create;
    const place = placeOf(line);
    if (place === undefined) return undefined;
    const above = line.after !== null && isLineKey(line.after) ? lineOf(line.after) : undefined;
    if (above !== undefined && above.stored === undefined) return undefined;
    const tree = treeOf();
    const built =
      place.under === undefined
        ? undefined
        : createRequest(
            issueKey,
            line,
            place.under,
            afterAddress(issueKey, line, place.under, tree, lines()),
            respondsToAddress(issueKey, line, place.row, tree)
          );
    if (built === undefined) {
      patch(line.key, { failed: TREE_WORDS.notes.nowhere });
      return undefined;
    }
    const create = { key: crypto.randomUUID(), request: built, text: line.text };
    patch(line.key, { create });
    return create;
  };

  const editOf = (line: Line, resumed: boolean): FrozenWrite | undefined => {
    if (line.stored === undefined) return undefined;
    const held = line.edit;
    if (held !== undefined && (resumed || held.text === line.text)) return held;
    if (held === undefined && line.text === line.savedText) return undefined;
    const built = editRequest(line.stored, line.text);
    if (built === undefined) return undefined;
    const edit = { key: crypto.randomUUID(), request: built, text: line.text };
    patch(line.key, { edit });
    return edit;
  };

  const save = (key: string, resumed = false): void => {
    if (ended) return;
    sync();
    const line = lineOf(key);
    if (line === undefined || line.text.trim() === "") return;
    if (onlyAKind(line.text) && line.stored === undefined) return;
    if (needsFailsWhen(line)) {
      if (line.tried !== true) patch(key, { tried: true });
      return;
    }
    if (flying.has(key)) {
      again.add(key);
      return;
    }
    const landing = unseen.get(key);
    if (landing !== undefined) {
      unseen.set(key, { ...landing, again: true });
      return;
    }
    window.clearTimeout(retries.get(key)?.timer);
    const creating = line.stored === undefined;
    const frozen = creating ? createOf(line) : editOf(line, resumed);
    if (frozen === undefined) return;
    flight(key, frozen.key);
    api.send(frozen.request, { key: frozen.key, login }).then(
      (answer) =>
        answered(key, frozen, creating, {
          made: creating ? storedFrom(line.kind, answer) : undefined,
        }),
      (error: unknown) => answered(key, frozen, creating, { error })
    );
  };

  const goOn = (key: string, askedAgain: boolean) => {
    const held = lineOf(key);
    if (held?.stored === undefined) return;
    const later = pages.size > 0 && held.kind === "post" && held.text !== held.savedText;
    if (askedAgain || later) save(key);
    const waiting = lines().filter(
      (each) =>
        (each.parent === key || each.after === key) &&
        each.stored === undefined &&
        !isLive(each.key)
    );
    for (const each of waiting) save(each.key);
  };

  const created = (key: string, frozen: FrozenWrite, made: StoredNode | undefined) => {
    retries.delete(key);
    patch(key, { failed: undefined, savedText: frozen.text, stored: made });
    if (made !== undefined) page()?.onCreated?.(key, made);
    page()?.readAgain();
  };

  const failed = (key: string, creating: boolean, error: unknown, askedAgain: boolean) => {
    const outright = refusedOutright(error);
    patch(key, {
      failed: refusalWords(error, TREE_WORDS.notes.unsaved),
      ...(outright ? { [creating ? "create" : "edit"]: undefined } : {}),
    });
    if (pages.size === 0) return;
    if (askedAgain) {
      save(key);
      return;
    }
    if (outright) return;
    const tries = (retries.get(key)?.tries ?? 0) + 1;
    const wait = RETRY_MS[Math.min(tries - 1, RETRY_MS.length - 1)] ?? 30_000;
    retries.set(key, { timer: window.setTimeout(() => save(key, true), wait), tries });
  };

  const answered = (key: string, frozen: FrozenWrite, creating: boolean, answer: Answer) => {
    if (flying.get(key) === frozen.key) flight(key, undefined);
    if (ended) return;
    sync();
    const askedAgain = again.delete(key);
    const line = lineOf(key);
    const held = creating ? (line?.stored === undefined ? line?.create : undefined) : line?.edit;
    if (held?.key !== frozen.key) return;
    if ("error" in answer && isNotTheirSignIn(answer.error)) {
      const client = page()?.client;
      if (client !== undefined) void askSignInAgain(client);
      return;
    }
    if (creating && landedBefore(answer)) {
      retries.delete(key);
      unseen.set(key, { again: askedAgain, readAt: page()?.readAt });
      patch(key, { failed: undefined });
      page()?.readAgain();
      return;
    }
    if ("error" in answer && !landedBefore(answer)) {
      failed(key, creating, answer.error, askedAgain);
      return;
    }
    if (creating) created(key, frozen, "made" in answer ? answer.made : undefined);
    else {
      retries.delete(key);
      patch(key, { edit: undefined, failed: undefined, savedText: frozen.text });
      page()?.readAgain();
    }
    goOn(key, askedAgain);
  };

  const remove = (key: string) => {
    window.clearTimeout(pauses.get(key));
    window.clearTimeout(retries.get(key)?.timer);
    commit((before) => withoutLine(before, key));
  };

  const treeRead = (readAt: number) => {
    const now = page();
    if (now === undefined || ended) return;
    for (const [key, landing] of unseen) {
      if (landing.readAt === undefined || landing.readAt === readAt) continue;
      unseen.delete(key);
      const line = lineOf(key);
      if (line?.create === undefined || line.stored !== undefined) continue;
      const made = landedRow(now.treeNow.current, line, login, lines());
      if (made !== undefined) {
        patch(key, { failed: undefined, savedText: line.create.text, stored: made });
        now.onCreated?.(key, made);
        goOn(key, landing.again);
        continue;
      }
      if (line.text.trim() !== line.create.text.trim()) {
        patch(key, { create: undefined });
        save(key);
        continue;
      }
      const waiting = lines().filter((each) => each.parent === key || each.after === key);
      remove(key);
      for (const each of waiting) {
        if (each.stored === undefined && !isLive(each.key)) save(each.key);
      }
    }
  };

  const attach = (held: { readonly current: LinesPage }) => {
    if (ended) return () => undefined;
    const first = pages.size === 0;
    pages.add(held);
    sync();
    if (first) {
      for (const [key, landing] of unseen) {
        unseen.set(key, { ...landing, readAt: held.current.readAt });
      }
      if (unseen.size > 0) held.current.readAgain();
      const waiting = lines().filter((line) => {
        const frozen = line.stored === undefined ? line.create : line.edit;
        return frozen !== undefined && !flying.has(line.key) && !unseen.has(line.key);
      });
      for (const line of waiting) save(line.key, true);
    }
    return () => {
      if (!pages.delete(held) || pages.size > 0) return;
      lastLive = held.current.live;
      lastTree = held.current.treeNow.current;
      stopTimers();
    };
  };

  const onStorage = (event: StorageEvent) => {
    if (event.key === null || event.key === entry) sync();
  };
  if (entry !== undefined) window.addEventListener("storage", onStorage);

  return {
    attach,
    drop: (keys) => {
      if (keys.length === 0) return;
      commit((before) => {
        const moved = new Map<string, string>();
        for (const line of before) {
          if (keys.includes(line.key) && line.stored !== undefined) {
            moved.set(line.key, storedRowId(line.stored));
          }
        }
        const kept = before.filter((line) => !keys.includes(line.key));
        return kept.map((line) => {
          const parent = line.parent === null ? null : (moved.get(line.parent) ?? line.parent);
          const after = line.after === null ? null : (moved.get(line.after) ?? line.after);
          return parent === line.parent && after === line.after ? line : { ...line, after, parent };
        });
      });
    },
    end: () => {
      if (ended) return;
      ended = true;
      stopTimers();
      again.clear();
      unseen.clear();
      pages.clear();
      if (entry !== undefined) window.removeEventListener("storage", onStorage);
      show({ lines: [], sending: new Set() });
    },
    ended: () => ended,
    leave: (key) => {
      window.clearTimeout(pauses.get(key));
      sync();
      const line = lineOf(key);
      if (line === undefined) return;
      const nothing = line.text.trim() === "" || onlyAKind(line.text);
      if (nothing && line.stored === undefined && line.create === undefined) {
        remove(key);
        return;
      }
      save(key);
    },
    login,
    move: (key, place) => {
      sync();
      const line = lineOf(key);
      if (line === undefined || line.stored !== undefined || line.create !== undefined) return;
      patch(key, place);
    },
    open: (line) => commit((before) => withOpened(before, line)),
    remove,
    setKind: (key, kind, text, place) => {
      sync();
      const line = lineOf(key);
      if (line === undefined || line.stored !== undefined) return;
      if (place !== undefined && line.create !== undefined) return;
      window.clearTimeout(pauses.get(key));
      if (place === undefined) patch(key, { kind, text });
      else commit((before) => placedFirst(before, key, place, { kind, text }));
    },
    setNegative: (key, negative) => patch(key, { negative }),
    snapshot: () => shown,
    subscribe: (listener) => {
      listeners.add(listener);
      return () => listeners.delete(listener);
    },
    treeRead,
    type: (key, text) => {
      patch(key, { text });
      window.clearTimeout(pauses.get(key));
      pauses.delete(key);
      if (lineOf(key)?.kind !== "post" || pages.size === 0) return;
      pauses.set(
        key,
        window.setTimeout(() => {
          pauses.delete(key);
          save(key);
        }, POST_PAUSE_MS)
      );
    },
  };
}

const stores = new Map<string, HeldStore>();
const running = new Set<HeldStore>();

export function treeLineStore(login: string | undefined, issueKey: string): TreeLineStore {
  if (login === undefined) {
    const store = createStore(undefined, issueKey);
    running.add(store);
    return store;
  }
  const name = keptLinesEntry(login, issueKey);
  const held = stores.get(name);
  if (held !== undefined && !held.ended()) return held;
  const store = createStore(login, issueKey);
  stores.set(name, store);
  running.add(store);
  return store;
}

export function treeLinesSignedOut(login: string): void {
  for (const [name, store] of stores) {
    if (store.login !== login) continue;
    store.end();
    running.delete(store);
    stores.delete(name);
  }
  keptLinesSignedOut(login);
}

export function forgetTreeLineStores(): void {
  stores.clear();
}

export function resetTreeLineStores(): void {
  for (const store of running) store.end();
  running.clear();
  stores.clear();
}
