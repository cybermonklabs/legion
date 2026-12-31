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
import { type AssembledTree, assembleTree, type TreeRow } from "./assemble";
import { nodeChangedOf } from "./conversation-wire";
import { keptLinesEntry, onKeptLinesSignedOut } from "./kept-lines";
import {
  afterAddress,
  asSaved,
  createRequest,
  editLineRequest,
  type FrozenEdit,
  type FrozenWrite,
  goingOut,
  holdsNoWords,
  isLineKey,
  type Line,
  type LineKind,
  type LineWords,
  linesOfKept,
  needsFailsWhen,
  onlyAKind,
  onlyClashes,
  placedFirst,
  refusalWords,
  respondsToAddress,
  rowHolds,
  type StoredNode,
  sameWords,
  saysMore,
  stillClashed,
  storedAddress,
  storedFrom,
  storedRowId,
  underAddress,
  unsaved,
  withOpened,
  withoutLine,
  wordsOf,
  wordsPastBoth,
} from "./tree-lines";
import { TREE_WORDS } from "./tree-words";

export const POST_PAUSE_MS = 10_000;
export const NEW_POST_PAUSE_MS = 120_000;

export const RETRY_MS = [2_000, 5_000, 10_000, 30_000] as const;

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
  readonly datePicker: RefObject<string | null>;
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
  readonly restartPause: (key: string) => void;
  readonly setNegative: (key: string, negative: string) => void;
  readonly setKind: (key: string, kind: LineKind, text: string, place?: LiftPlace) => void;
  readonly move: (key: string, place: LinePlace) => void;
  readonly leave: (key: string) => void;
  readonly remove: (key: string) => void;
  readonly drop: (keys: readonly string[]) => void;
}

interface HeldStore extends TreeLineStore {
  readonly login: string;
  readonly ended: () => boolean;
  readonly end: () => void;
}

type Answer = { readonly made: StoredNode | undefined } | { readonly error: unknown };

interface ReadWait {
  readonly readAt: number;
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

function landedBefore(error: unknown): boolean {
  return isKeyCommitted(error) || error instanceof AnswerNotKeptError;
}

function savedAs(written: FrozenWrite): Partial<Line> {
  return { savedNegative: written.negative, savedText: written.text };
}

function savedIn(line: Line, row: TreeRow): Partial<Line> {
  const saved = { negative: row.node.attributes.negative_control ?? "", text: row.text };
  const before = asSaved(line);
  const { clashed } = line;
  const held = (field: keyof LineWords) => {
    const refused = clashed?.[field];
    if (refused === undefined) return {};
    const isSame = saved[field].trim() === (before[field] ?? "").trim();
    return { [field]: isSame ? refused : line[field] };
  };
  return {
    ...(clashed === undefined ? {} : { clashed: { ...held("negative"), ...held("text") } }),
    savedNegative: saved.negative,
    savedText: saved.text,
  };
}

function storedWith(
  line: Line,
  written: FrozenWrite,
  saved: Partial<Line> = savedAs(written)
): Partial<Line> {
  return {
    ...saved,
    edit: undefined,
    putBack: undefined,
    failed: onlyClashes({ ...line, ...saved }) ? TREE_WORDS.notes.textChanged : undefined,
  };
}

function isPosted(stored: StoredNode): boolean {
  return stored.kind === "comment" || stored.kind === "ask";
}

function savedElsewhere(line: Line): Line {
  const { stored } = line;
  return {
    ...line,
    clashed: undefined,
    edit: undefined,
    failed: undefined,
    savedNegative: line.negative,
    savedText: line.text,
    stored: stored && { id: stored.id, kind: stored.kind },
  };
}

function isOlder({ node }: TreeRow, revision: string | undefined): boolean {
  if (node.revision === undefined || revision === undefined) return false;
  return Number(node.revision) < Number(revision);
}

function isRefused(line: Line): boolean {
  return line.refused?.some((words) => sameWords(line, words)) === true;
}

function needsRevision({ stored }: Line): boolean {
  return stored !== undefined && !isPosted(stored) && stored.revision === undefined;
}

const NO_TREE = assembleTree([]);

function createStore(login: string, issueKey: string): HeldStore {
  const entry = keptLinesEntry(login, issueKey);
  const readKept = (fallback: string | null): string | null => {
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
  let lastReadAt = 0;
  const listeners = new Set<() => void>();
  const pages = new Set<{ readonly current: LinesPage }>();
  const flying = new Set<string>();
  const again = new Set<string>();
  const pauses = new Map<string, number>();
  const retries = new Map<string, { readonly timer: number; readonly tries: number }>();
  const waits = new Map<string, ReadWait>();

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
  const clashedNow = () => ({ clashedAt: page()?.readAt ?? lastReadAt });
  const isLive = (key: string) =>
    pages.size === 0 ? lastLive === key : [...pages].some((each) => each.current.live === key);

  const holdsDatePicker = (key: string) =>
    [...pages].some((each) => each.current.datePicker.current === key);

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
    waits.clear();
    show({ ...shown, lines: [] });
  };

  const sync = () => {
    if (ended) return;
    const raw = readKept(written);
    if (raw === written) return;
    const kept = linesOfKept(raw);
    const isOwn = ({ create, key, stored }: Line) =>
      flying.has(key) ||
      retries.has(key) ||
      (isLive(key) && (create !== undefined || stored !== undefined));
    const own = lines().filter(
      (line) => isOwn(line) && kept.every((each) => each.key !== line.key)
    );
    if (raw === null && own.length === 0) {
      emptied();
      return;
    }
    const isSavedByAnother = (line: Line) =>
      line.stored !== undefined && unsaved(line) && !flying.has(line.key) && !retries.has(line.key);
    const saved = own.filter(isSavedByAnother);
    written = raw;
    show({
      ...shown,
      lines: [...kept, ...own.map((line) => (saved.includes(line) ? savedElsewhere(line) : line))],
    });
    const unread = saved.filter(({ stored }) => stored !== undefined && !isPosted(stored));
    for (const { key } of unread) waits.set(key, { again: false, readAt: page()?.readAt ?? 0 });
    if (unread.length > 0) page()?.readAgain();
  };

  const keep = (next: readonly Line[]) => {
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

  const flight = (key: string, on: boolean) => {
    if (on) flying.add(key);
    else flying.delete(key);
    show({ ...shown, sending: new Set(flying) });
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
    if (
      above !== undefined &&
      above.stored === undefined &&
      above.failed !== TREE_WORDS.notes.savedElsewhere
    ) {
      return undefined;
    }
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
    const create = {
      key: crypto.randomUUID(),
      negative: line.negative,
      request: built,
      text: line.text,
    };
    patch(line.key, { create, refused: undefined });
    return create;
  };

  const editOf = (line: Line, resumed: boolean): FrozenEdit | undefined => {
    if (line.stored === undefined) return undefined;
    const held = line.edit;
    if (held !== undefined && (resumed || sameWords(line, held) || !isPosted(line.stored))) {
      return held;
    }
    if (held === undefined && (!unsaved(line) || onlyClashes(line))) return undefined;
    const words = goingOut(line);
    const read = treeOf().rows.get(storedRowId(line.stored))?.node.revision;
    const built = editLineRequest(
      issueKey,
      { revision: read, ...line.stored },
      { ...line, ...words }
    );
    if (built === undefined) {
      waits.set(line.key, { again: true, readAt: page()?.readAt ?? 0 });
      patch(line.key, { failed: TREE_WORDS.notes.unsaved });
      return undefined;
    }
    const over =
      held === undefined
        ? [{ negative: line.savedNegative, text: line.savedText ?? "" }]
        : [...held.over, { negative: held.negative, text: held.text }];
    const edit = {
      ...words,
      key: crypto.randomUUID(),
      over,
      request: built,
      ...(resumed ? {} : { readAt: page()?.readAt }),
    };
    patch(line.key, {
      clashed: stillClashed(line),
      edit,
      putBack: undefined,
      refused: undefined,
    });
    return edit;
  };

  const drop = (keys: readonly string[]) => {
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
  };

  const stillOver = (line: Line, edit: FrozenEdit): boolean => {
    const row = line.stored === undefined ? undefined : treeOf().rows.get(storedRowId(line.stored));
    if (row === undefined) return true;
    const held = lineOf(line.key)?.clashed;
    const holds = (words: LineWords) => rowHolds(row, words, held);
    if (edit.over.some(holds)) return true;
    const base = line.stored?.revision;
    if (base !== undefined && (row.node.revision === base || isOlder(row, base))) return true;
    if (holds(edit)) {
      patch(line.key, (now) => ({
        ...storedWith(now, edit, savedIn(now, row)),
        ...(now.stored === undefined
          ? {}
          : { stored: { id: now.stored.id, kind: now.stored.kind } }),
      }));
      goOn(line.key, false);
      return false;
    }
    const { revision } = row.node;
    patch(line.key, ({ stored }) => ({
      edit: undefined,
      clashed: wordsOf(line),
      failed: TREE_WORDS.notes.textChanged,
      ...(stored === undefined || revision === undefined
        ? {}
        : { stored: { ...stored, revision } }),
    }));
    return false;
  };

  const save = (key: string, resumed = false): void => {
    if (ended || holdsDatePicker(key)) return;
    sync();
    const line = lineOf(key);
    if (line === undefined || line.text.trim() === "") return;
    if (onlyAKind(line.text) && line.stored === undefined) return;
    if (needsFailsWhen(line)) {
      if (line.tried !== true) patch(key, { tried: true });
      return;
    }
    if (line.edit === undefined && onlyClashes(line)) return;
    if (!resumed && isRefused(line)) return;
    if (flying.has(key)) {
      again.add(key);
      return;
    }
    const wait = waits.get(key);
    if (wait !== undefined) {
      waits.set(key, { ...wait, again: true });
      return;
    }
    window.clearTimeout(retries.get(key)?.timer);
    const creating = line.stored === undefined;
    const edit = creating ? undefined : editOf(line, resumed);
    const readSince = resumed && edit?.readAt !== page()?.readAt;
    if (edit !== undefined && (readSince || needsRevision(line)) && !stillOver(line, edit)) return;
    const frozen = creating ? createOf(line) : edit;
    if (frozen === undefined) return;
    flight(key, true);
    api.send(frozen.request, { key: frozen.key, login }).then(
      (answer) =>
        answered(key, frozen, creating, {
          made: storedFrom(line.kind, answer),
        }),
      (error: unknown) => answered(key, frozen, creating, { error })
    );
  };

  const putBack = (key: string) => {
    const line = lineOf(key);
    if (line?.stored === undefined || line.text.trim() !== "") return;
    const text = line.savedText ?? "";
    const more = saysMore(line, { negative: line.savedNegative, text: "" });
    const { edit, refused } = line;
    patch(key, {
      text,
      ...(more
        ? { refused: refused?.map((words) => ({ ...words, text })) }
        : {
            clashed: undefined,
            edit: undefined,
            failed: undefined,
            negative: line.savedNegative,
            putBack: edit?.key ?? line.putBack,
            refused: undefined,
          }),
    });
  };

  const goOn = (key: string, askedAgain: boolean) => {
    if (!isLive(key)) putBack(key);
    const held = lineOf(key);
    if (held?.stored === undefined) return;
    const later = pages.size > 0 && unsaved(held) && (held.kind === "post" || !isLive(key));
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
    patch(key, { failed: undefined, stored: made, ...savedAs(frozen) });
    if (made !== undefined) page()?.onCreated?.(key, made);
    page()?.readAgain();
  };

  const failed = (
    key: string,
    frozen: FrozenWrite,
    creating: boolean,
    error: unknown,
    askedAgain: boolean
  ) => {
    const outright = refusedOutright(error);
    const changed = nodeChangedOf(error);
    const heldBack = (line: Line): Partial<Line> =>
      changed === undefined
        ? { refused: [wordsOf(frozen), ...(wordsPastBoth(line, frozen) ? [] : [wordsOf(line)])] }
        : { clashed: wordsOf(line), ...clashedNow() };
    patch(key, (line) => ({
      failed:
        changed === undefined
          ? refusalWords(error, TREE_WORDS.notes.unsaved)
          : TREE_WORDS.notes.textChanged,
      ...(outright ? { [creating ? "create" : "edit"]: undefined, ...heldBack(line) } : {}),
      ...(changed === undefined || line.stored === undefined
        ? {}
        : { stored: { ...line.stored, revision: changed.current_revision } }),
    }));
    if (pages.size === 0) return;
    if (askedAgain && changed === undefined) {
      save(key);
      return;
    }
    if (outright) return;
    const tries = (retries.get(key)?.tries ?? 0) + 1;
    const wait = RETRY_MS[Math.min(tries - 1, RETRY_MS.length - 1)] ?? 30_000;
    retries.set(key, { timer: window.setTimeout(() => save(key, true), wait), tries });
  };

  const answered = (key: string, frozen: FrozenWrite, creating: boolean, answer: Answer) => {
    flight(key, false);
    if (ended) return;
    sync();
    const askedAgain = again.delete(key);
    const line = lineOf(key);
    const held = creating ? (line?.stored === undefined ? line?.create : undefined) : line?.edit;
    const isPutBack = !creating && line?.putBack === frozen.key;
    if (held?.key !== frozen.key && !isPutBack) return;
    if ("error" in answer) {
      if (isNotTheirSignIn(answer.error)) {
        const client = page()?.client;
        if (client !== undefined) void askSignInAgain(client);
        return;
      }
      if (!landedBefore(answer.error)) {
        if (!isPutBack) failed(key, frozen, creating, answer.error, askedAgain);
        else if (askedAgain) save(key);
        return;
      }
      if (creating || (line?.stored !== undefined && !isPosted(line.stored))) {
        retries.delete(key);
        waits.set(key, { again: askedAgain, readAt: page()?.readAt ?? 0 });
        patch(key, (now) =>
          now.stored === undefined
            ? { failed: undefined }
            : {
                ...storedWith(now, frozen),
                ...(now.clashed === undefined ? {} : clashedNow()),
                stored: { id: now.stored.id, kind: now.stored.kind },
              }
        );
        page()?.readAgain();
        return;
      }
    }
    if (creating) created(key, frozen, "made" in answer ? answer.made : undefined);
    else {
      retries.delete(key);
      const revision = "made" in answer ? answer.made?.revision : undefined;
      patch(key, (now) => ({
        ...storedWith(now, frozen),
        ...(now.clashed === undefined ? {} : clashedNow()),
        ...(now.stored === undefined || revision === undefined
          ? {}
          : { stored: { ...now.stored, revision } }),
      }));
      page()?.readAgain();
    }
    goOn(key, askedAgain);
  };

  const remove = (key: string) => {
    window.clearTimeout(pauses.get(key));
    window.clearTimeout(retries.get(key)?.timer);
    commit((before) => withoutLine(before, key));
  };

  const restartPause = (key: string) => {
    window.clearTimeout(pauses.get(key));
    pauses.delete(key);
    const line = lineOf(key);
    if (line?.kind !== "post" || pages.size === 0 || holdsDatePicker(key)) return;
    pauses.set(
      key,
      window.setTimeout(
        () => {
          pauses.delete(key);
          if (lineOf(key)?.failed !== TREE_WORDS.notes.savedElsewhere) save(key);
        },
        line.stored === undefined ? NEW_POST_PAUSE_MS : POST_PAUSE_MS
      )
    );
  };

  const treeRead = (readAt: number) => {
    if (pages.size === 0 || ended) return;
    for (const line of lines()) {
      if (line.clashed === undefined || line.stored === undefined || line.edit !== undefined) {
        continue;
      }
      if (readAt <= (line.clashedAt ?? 0)) continue;
      const row = treeOf().rows.get(storedRowId(line.stored));
      if (row === undefined || isOlder(row, line.stored.revision)) continue;
      if (rowHolds(row, line)) {
        patch(line.key, {
          clashed: undefined,
          failed: undefined,
          savedNegative: line.negative,
          savedText: line.text,
          stored: { id: line.stored.id, kind: line.stored.kind },
        });
      } else if (needsRevision(line) && rowHolds(row, asSaved(line), line.clashed)) {
        patch(line.key, savedIn(line, row));
      }
    }
    for (const [key, wait] of waits) {
      if (wait.readAt === readAt) continue;
      waits.delete(key);
      const line = lineOf(key);
      if (line?.stored !== undefined) {
        if (!isLive(key)) putBack(key);
        if (line.edit !== undefined || wait.again || !isLive(key)) save(key, true);
        continue;
      }
      if (line?.create === undefined) continue;
      const more = saysMore(line, line.create);
      const below = lines().filter((each) => each.after === key);
      if (more || isLive(key) || lines().some((each) => each.parent === key)) {
        patch(key, {
          create: undefined,
          failed: TREE_WORDS.notes.savedElsewhere,
          refused: [wordsOf(line.create)],
        });
      } else remove(key);
      for (const each of below) {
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
      for (const [key, wait] of waits) waits.set(key, { ...wait, readAt: held.current.readAt });
      const waiting = lines().filter((line) => {
        if (flying.has(line.key) || waits.has(line.key)) return false;
        if (line.stored === undefined) return line.create !== undefined;
        const left =
          (line.failed === undefined || needsRevision(line)) &&
          !isRefused(line) &&
          unsaved(line) &&
          !isLive(line.key);
        return line.edit !== undefined || left;
      });
      for (const line of waiting) {
        if (line.stored === undefined) save(line.key, true);
        else waits.set(line.key, { again: false, readAt: held.current.readAt });
      }
      if (waits.size > 0) held.current.readAgain();
    }
    return () => {
      if (!pages.delete(held) || pages.size > 0) return;
      lastLive = held.current.live;
      lastTree = held.current.treeNow.current;
      lastReadAt = held.current.readAt;
      stopTimers();
    };
  };

  const onStorage = (event: StorageEvent) => {
    if (event.key === null || event.key === entry) sync();
  };
  window.addEventListener("storage", onStorage);

  return {
    attach,
    drop,
    end: () => {
      emptied();
      ended = true;
      pages.clear();
      window.removeEventListener("storage", onStorage);
    },
    ended: () => ended,
    leave: (key) => {
      window.clearTimeout(pauses.get(key));
      sync();
      putBack(key);
      const line = lineOf(key);
      if (line === undefined) return;
      if (holdsNoWords(line) && line.stored === undefined && line.create === undefined) {
        remove(key);
        return;
      }
      if (line.stored === undefined && line.failed !== TREE_WORDS.notes.savedElsewhere) {
        patch(key, { refused: undefined });
      }
      save(key);
    },
    login,
    move: (key, place) => {
      const line = lineOf(key);
      if (line === undefined || line.stored !== undefined || line.create !== undefined) return;
      patch(key, place);
    },
    open: (line) => commit((before) => withOpened(before, line)),
    remove,
    restartPause,
    setKind: (key, kind, text, place) => {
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
      restartPause(key);
    },
  };
}

const stores = new Map<string, HeldStore>();
const running = new Set<HeldStore>();

export function treeLineStore(login: string, issueKey: string): TreeLineStore {
  const name = keptLinesEntry(login, issueKey);
  const held = stores.get(name);
  if (held !== undefined && !held.ended()) return held;
  const store = createStore(login, issueKey);
  stores.set(name, store);
  running.add(store);
  return store;
}

onKeptLinesSignedOut((login) => {
  for (const [name, store] of stores) {
    if (store.login !== login) continue;
    store.end();
    running.delete(store);
    stores.delete(name);
  }
});

export function forgetTreeLineStores(): void {
  stores.clear();
}

export function resetTreeLineStores(): void {
  for (const store of running) store.end();
  running.clear();
  stores.clear();
}
