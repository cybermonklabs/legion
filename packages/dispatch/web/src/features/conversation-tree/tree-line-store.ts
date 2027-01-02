import type { QueryClient } from "@tanstack/react-query";
import type { RefObject } from "react";

import { api } from "../../api/client";
import { askSignInAgain, readAfresh } from "../../api/query-client";
import { endedWithoutVerdict } from "../writes/keyed-write";
import { type AssembledTree, assembleTree, type TreeRow } from "./assemble";
import { conversationTreeKey, nodeChangedOf } from "./conversation-wire";
import {
  type AnsweredWords,
  answeredEntry,
  answeredIn,
  dropRowRecords,
  keepAnswered,
  keepMadeRow,
  keptLinesEntry,
  madeRowOf,
  onKeptLinesSignedOut,
} from "./kept-lines";
import { asPasted, isToBeSent, pasteTurns } from "./pasted-lines";
import { mayGoAgain, refusalWords } from "./refused-by-closing";
import { withAnswered } from "./tree-answered";
import { waitsForItsHalf } from "./tree-cut";
import { typedOver, withTextUntyped } from "./tree-line-guess";
import { movedLine, placedFirst, withOpened, withoutLine } from "./tree-line-order";
import {
  afterAddress,
  asSaved,
  asStoredRow,
  createRequest,
  editedRow,
  editLineRequest,
  type FrozenEdit,
  type FrozenWrite,
  goingOut,
  holdsNoWords,
  inPlace,
  isAtRest,
  isLineKey,
  isNameless,
  keptText,
  keptTextWithoutName,
  type Line,
  type LineKind,
  type LineWords,
  linesOfKept,
  namelessTab,
  needsFailsWhen,
  onlyAKind,
  onlyClashes,
  respondsToAddress,
  revisionOf,
  rowHolds,
  rowLine,
  type StoredNode,
  sameWords,
  saysMore,
  stillClashed,
  storedAddress,
  storedFrom,
  storedRowId,
  underAddress,
  unsaved,
  waitsForAbove,
  withoutRested,
  wordsOf,
  wordsPastBoth,
} from "./tree-lines";
import { isNotTheirSignIn, landedBefore, refusedOutright } from "./tree-refusals";
import { isSameMark, tabLife, WATCHER_SETTLE_MS } from "./tree-tab-life";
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
  readonly onEdited?: (line: Line, edit: FrozenEdit, answer: unknown) => void;
  readonly live: string | null;
  readonly datePicker: RefObject<string | null>;
  readonly optionsOf?: (key: string) => readonly string[] | undefined;
}

export interface LinesShown {
  readonly lines: readonly Line[];
  readonly sending: ReadonlySet<string>;
  readonly answered: ReadonlyMap<string, AnsweredWords>;
}

export interface TreeLineStore {
  readonly lineOf: (key: string) => Line | undefined;
  readonly snapshot: () => LinesShown;
  readonly subscribe: (listener: () => void) => () => void;
  readonly sync: () => void;
  readonly attach: (page: { readonly current: LinesPage }) => () => void;
  readonly treeRead: (readAt: number) => void;
  readonly open: (line: Line) => void;
  readonly paste: (lines: readonly Line[], over: string | undefined) => void;
  readonly takeOut: (keys: readonly string[]) => void;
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

type Answer =
  | { readonly made: StoredNode | undefined; readonly body: unknown }
  | { readonly error: unknown };

interface ReadWait {
  readonly readAt: number;
  readonly again: boolean;
  readonly madeAt?: string | undefined;
}

function savedAs(written: LineWords): Partial<Line> {
  return { guess: undefined, savedNegative: written.negative, savedText: written.text };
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
    guess: undefined,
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

function isOlder(row: TreeRow, revision: string | undefined): boolean {
  const read = revisionOf(row);
  if (read === undefined || revision === undefined) return false;
  return Number(read) < Number(revision);
}

function isRefused(line: Line): boolean {
  const out = goingOut(line);
  return line.refused?.some((words) => sameWords(line, words) || sameWords(out, words)) === true;
}

function needsRevision({ stored }: Line): boolean {
  return stored !== undefined && stored.revision === undefined;
}

function savesAtPause(line: Line): boolean {
  return line.kind === "post";
}

function pauseOf({ stored }: Line): number {
  return stored === undefined ? NEW_POST_PAUSE_MS : POST_PAUSE_MS;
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
  const record = answeredEntry(login, issueKey);
  const readRecord = (): string | null => {
    try {
      return window.localStorage.getItem(record);
    } catch {
      return recorded;
    }
  };
  let written = readKept(null);
  let recorded: string | null = null;
  recorded = readRecord();
  let shown: LinesShown = {
    answered: answeredIn(recorded),
    lines: linesOfKept(written),
    sending: new Set(),
  };
  let ended = false;
  let lastLive: string | null = null;
  let lastTree: AssembledTree | undefined;
  let lastReadAt = 0;
  const life = tabLife((by) => {
    if (ended) return;
    sync();
    for (const line of lines()) {
      if (line.typed?.by === by && isLeftElsewhere(line, undefined)) startPause(line.key, 0);
    }
  });
  const { awaitGone, heldBy, holdNameless, leftMark, tab, watchMs } = life;
  const turns = pasteTurns(life, {
    isShown: () => pages.size > 0,
    onTurn: (paste) => {
      if (ended) return;
      sync();
      for (const line of lines()) {
        if (line.pasted === paste && isToBeSent(line)) save(line.key, true);
      }
    },
  });
  const isWatched = (line: Line) => life.isWatched(line) && !turns.isOurs(line);
  const listeners = new Set<() => void>();
  const pages = new Set<{ readonly current: LinesPage }>();
  const flying = new Set<string>();
  const putAway = new Set<string>();
  const again = new Set<string>();
  const clashOnLeave = new Set<string>();
  const pauses = new Map<string, number>();
  const retries = new Map<
    string,
    { readonly timer: number; readonly tries: number; readonly freshAt?: number }
  >();
  const waits = new Map<string, ReadWait>();
  const storedAt = new Map<string, number>();
  const replaced = new Map<string, readonly LineWords[]>();
  const leaving = new Map<string, ReadonlySet<unknown>>();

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
  const takeRecord = () => {
    const raw = readRecord();
    if (raw === recorded) return;
    recorded = raw;
    show({ ...shown, answered: answeredIn(raw) });
  };
  const clashedNow = () => ({ clashedAt: page()?.readAt ?? lastReadAt });
  const isLive = (key: string) =>
    pages.size === 0 ? lastLive === key : [...pages].some((each) => each.current.live === key);
  const isOpenHere = (key: string) => pages.size > 0 && isLive(key);
  const liveIn = (key: string) => new Set([...pages].filter((each) => each.current.live === key));

  const holdsDatePicker = (key: string) =>
    [...pages].some((each) => each.current.datePicker.current === key);

  const restOf = (line: Line): number => (line.kind === "post" ? pauseOf(line) : NEW_POST_PAUSE_MS);

  const waitOf = (line: Line): number => {
    const { typed } = line;
    if (typed?.by !== tab || typed.left === true) return 0;
    const pause = restOf(line);
    return Math.max(0, Math.min(pause, typed.at + pause - Date.now()));
  };

  const isLeftElsewhere = (line: Line, own: Line | undefined) =>
    isWatched(line) &&
    heldBy(line) === undefined &&
    line.stored !== undefined &&
    unsaved(line) &&
    !isSameMark(own?.typed, line.typed);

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
    storedAt.clear();
    replaced.clear();
    leaving.clear();
    show({ ...shown, lines: [] });
  };

  const stopTimersOf = (key: string) => {
    window.clearTimeout(pauses.get(key));
    pauses.delete(key);
    window.clearTimeout(retries.get(key)?.timer);
    retries.delete(key);
  };

  const isNeeded = (key: string) =>
    isOpenHere(key) || lines().some(({ after, parent }) => parent === key || after === key);

  const nodeOf = ({ key, stored }: Line): StoredNode | undefined =>
    stored ?? madeRowOf(login, issueKey, key);

  const takenAsSaved = (line: Line, node: StoredNode, last: LineWords): Line => {
    const { edit, key } = line;
    if (line.stored !== undefined) {
      const own = edit === undefined ? [] : [...edit.over, wordsOf(edit)];
      replaced.set(key, [...(replaced.get(key) ?? []), asSaved(line), ...own]);
    }
    waits.set(key, { again: false, readAt: page()?.readAt ?? 0 });
    tookAsStored(key);
    return asStoredRow(line, node, last);
  };

  const putAwayHere = (
    line: Line,
    { last = line, made }: { readonly last?: LineWords; readonly made?: StoredNode } = {}
  ): { readonly isSaved: boolean; readonly line: Line } | undefined => {
    const { key } = line;
    stopTimersOf(key);
    putAway.delete(key);
    const node = isNeeded(key) ? (made ?? nodeOf(line)) : undefined;
    if (node !== undefined) return { isSaved: true, line: takenAsSaved(line, node, last) };
    if (!flying.has(key) && !isOpenHere(key)) return undefined;
    putAway.add(key);
    const unmarked = {
      clashed: undefined,
      failed: undefined,
      refused: undefined,
      tried: undefined,
    };
    return { isSaved: false, line: isOpenHere(key) ? { ...line, ...unmarked } : line };
  };

  const stopAsking = (key: string) => {
    again.delete(key);
    const wait = waits.get(key);
    if (wait?.again === true) waits.set(key, { ...wait, again: false });
  };

  const isUnreadSave = (line: Line, own: Line | undefined) =>
    own?.stored?.revision !== undefined &&
    line.stored !== undefined &&
    line.stored.revision === undefined &&
    !waits.has(line.key);

  const awaitHolder = (line: Line) => {
    const { key, stored, typed } = line;
    const holder = heldBy(line);
    if (typed === undefined || holder === undefined) return;
    const waitMs = isNameless(line) ? typed.at + NEW_POST_PAUSE_MS - Date.now() : 0;
    if (waitMs <= 0) awaitGone(holder);
    else if (stored !== undefined) startPause(key, waitMs);
  };

  const tookFromOthers = (kept: readonly Line[]) => {
    for (const line of kept) {
      const own = lineOf(line.key);
      if (own === line) continue;
      awaitHolder(line);
      if (isToBeSent(line)) turns.maySend(line);
      if (isLeftElsewhere(line, own)) startPause(line.key, 0);
      if (isUnreadSave(line, own)) {
        waits.set(line.key, { again: false, readAt: page()?.readAt ?? 0 });
        page()?.readAgain();
      }
      if (own !== undefined && sameWords(line, own)) continue;
      stopAsking(line.key);
    }
  };

  const sync = () => {
    if (ended) return;
    takeRecord();
    const raw = readKept(written);
    if (raw === written) return;
    const known = new Map(linesOfKept(written).map((line) => [line.key, line]));
    const isAsKnown = (line: Line) => JSON.stringify(known.get(line.key)) === JSON.stringify(line);
    const kept = linesOfKept(raw).map((line) => {
      const own = lineOf(line.key);
      if (isAsKnown(line) && own !== undefined) return own;
      const before = known.get(line.key);
      if (before === undefined || sameWords(line, before) || !unsaved(line)) return line;
      const at = Date.now();
      return isSameMark(line.typed, before.typed)
        ? { ...line, typed: { at, by: namelessTab(line.key, at) } }
        : line;
    });
    tookFromOthers(kept);
    const away = new Set(putAway);
    putAway.clear();
    const gone: string[] = [];
    const saved: string[] = [];
    const own = lines().flatMap((line) => {
      const { key } = line;
      if (kept.some((each) => each.key === key)) return [];
      if (isAtRest(line) || !(known.has(key) || away.has(key))) return [line];
      const now = putAwayHere(line, { last: known.get(key) });
      if (now === undefined) gone.push(key);
      else if (now.isSaved) saved.push(key);
      return [now?.line ?? line];
    });
    if (raw === null && own.length === gone.length) {
      emptied();
      return;
    }
    written = raw;
    show({ ...shown, lines: gone.reduce(withoutLine, inPlace(kept, own, lines())) });
    if (saved.length > 0) page()?.readAgain();
  };

  const keep = (next: readonly Line[]) => {
    const kept = withoutRested(next.filter(({ key }) => !putAway.has(key)));
    const raw = kept.length === 0 ? null : keptText(kept);
    if (raw === written) return;
    const withRoomMade = () => {
      dropRowRecords(login);
      return raw;
    };
    const withoutName = () => (raw === null ? null : keptTextWithoutName(kept, tab));
    for (const textToKeep of [() => raw, withRoomMade, withoutName]) {
      try {
        const text = textToKeep();
        if (text === null) window.localStorage.removeItem(entry);
        else window.localStorage.setItem(entry, text);
        written = text;
        const own = text === raw ? [] : kept.filter(({ typed }) => typed?.by === tab);
        holdNameless(new Set(own.map(({ key, typed }) => namelessTab(key, typed?.at ?? 0))));
        return;
      } catch {}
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

  const writeOn = (key: string, change: Partial<Line>) => {
    sync();
    putAway.delete(key);
    stopAsking(key);
    patch(key, ({ guess }) => ({
      ...change,
      pasted: undefined,
      undone: undefined,
      ...(guess === undefined ? {} : { guess: typedOver(guess, change) }),
      typed: { at: Date.now(), by: tab },
    }));
  };

  const proveGuess = ({ guess, key, stored }: Line) => {
    const row = stored === undefined ? undefined : treeOf().rows.get(storedRowId(stored));
    if (guess === undefined || row === undefined || !rowHolds(row, guess)) return;
    const revision = revisionOf(row);
    patch(key, (line) => ({
      ...(line.edit === undefined && sameWords(line, guess) ? { failed: undefined } : {}),
      guess: undefined,
      savedNegative: guess.negative,
      savedText: guess.text,
      ...(line.stored === undefined || revision === undefined
        ? {}
        : { stored: { ...line.stored, revision } }),
    }));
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

  const placeAsked = new Map<string, number>();

  const waitsForPlace = (key: string): boolean => {
    const held = page();
    if (held === undefined) return true;
    const asked = placeAsked.get(key);
    if (asked === undefined) {
      placeAsked.set(key, held.readAt);
      held.readAgain();
      return true;
    }
    return asked === held.readAt;
  };

  const createOf = (line: Line): FrozenWrite | undefined => {
    if (line.create !== undefined) return line.create;
    if (line.pasted !== undefined && (page()?.readAt ?? lastReadAt) === 0) return undefined;
    const place = placeOf(line);
    if (place === undefined) return undefined;
    if (waitsForAbove(line, lineOf)) return undefined;
    const tree = treeOf();
    const { row, under } = place;
    const after =
      under === undefined ? undefined : afterAddress(issueKey, line, under, tree, lines());
    const isUnread = under === undefined || (line.after !== null && after === undefined);
    if (line.pasted !== undefined && isUnread && waitsForPlace(line.key)) return undefined;
    placeAsked.delete(line.key);
    const built =
      under === undefined
        ? undefined
        : createRequest(
            issueKey,
            line,
            under,
            after,
            respondsToAddress(issueKey, line, row, tree),
            page()?.optionsOf?.(line.key)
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

  const readsAsked = new Set<string>();

  const unsavedTillRead = (key: string) => {
    waits.set(key, { again: true, readAt: page()?.readAt ?? 0 });
    patch(key, (line) => ({
      failed: TREE_WORDS.notes.unsaved,
      ...(line.typed?.by === tab && isLive(key)
        ? { typed: { at: Math.min(line.typed.at, Date.now() - restOf(line)), by: tab } }
        : {}),
    }));
    if (readsAsked.has(key)) return;
    readsAsked.add(key);
    page()?.readAgain();
  };

  const heldOver = (line: Line, row: TreeRow | undefined) => {
    if (row === undefined) {
      unsavedTillRead(line.key);
      return;
    }
    const saved = asSaved(line);
    const moved = {
      ...(rowHolds(row, saved, { text: "" }) ? {} : { negative: line.negative }),
      ...(rowHolds(row, saved, { negative: "" }) ? {} : { text: line.text }),
    };
    const revision = revisionOf(row);
    patch(line.key, ({ stored }) => ({
      ...(line.guess === undefined ? {} : savedAs(line.guess)),
      edit: undefined,
      clashed: Object.keys(moved).length === 0 ? wordsOf(line) : { ...line.clashed, ...moved },
      failed: TREE_WORDS.notes.textChanged,
      ...(stored !== undefined && isPosted(stored) ? { savedText: row.text } : {}),
      ...(stored === undefined || revision === undefined
        ? {}
        : { stored: { ...stored, revision } }),
    }));
  };

  const editOf = (line: Line, resumed: boolean): FrozenEdit | undefined => {
    if (line.stored === undefined) return undefined;
    const held = line.edit;
    if (held !== undefined) return held;
    if (!unsaved(line) || onlyClashes(line)) return undefined;
    const words = goingOut(line);
    const before = { negative: line.savedNegative, text: line.savedText ?? "" };
    const over = [...(line.guess === undefined ? [] : [wordsOf(line.guess)]), before];
    const row = treeOf().rows.get(storedRowId(line.stored));
    const known = line.stored.revision;
    const isOver =
      row !== undefined &&
      !isOlder(row, known) &&
      over.some((each) => rowHolds(row, each, stillClashed(line)));
    const revision = isOver ? (revisionOf(row) ?? known) : known;
    if (revision === undefined && (row === undefined || revisionOf(row) !== undefined)) {
      heldOver(line, row);
      return undefined;
    }
    const built = editLineRequest(issueKey, { ...line.stored, revision }, line);
    if (built === undefined) {
      unsavedTillRead(line.key);
      return undefined;
    }
    readsAsked.delete(line.key);
    const edit = {
      ...words,
      ...(line.clashed === undefined ? {} : { clashed: line.clashed }),
      key: crypto.randomUUID(),
      over,
      request: built,
      ...(resumed ? {} : { readAt: page()?.readAt }),
      ...(line.secondTry === true ? { secondTry: true as const } : {}),
    };
    patch(line.key, {
      clashed: stillClashed(line),
      edit,
      putBack: undefined,
      refused: undefined,
      refusedOver: undefined,
      secondTry: undefined,
    });
    return edit;
  };

  const tookAsStored = (key: string) => {
    storedAt.set(key, page()?.readAt ?? 0);
  };

  const unread = (line: Line): boolean => {
    const at = storedAt.get(line.key);
    if (at === undefined || at !== page()?.readAt || line.stored === undefined) return false;
    const { stored } = line;
    const row = treeOf().rows.get(storedRowId(stored));
    if (row === undefined) return false;
    const saved = line.savedText === undefined ? wordsOf(line) : asSaved(line);
    const revised =
      isPosted(stored) || (stored.revision !== undefined && revisionOf(row) === stored.revision);
    return !(revised && rowHolds(row, saved));
  };

  const dropNow = (keys: readonly string[]) => {
    if (keys.length === 0) return;
    for (const key of keys) {
      storedAt.delete(key);
      replaced.delete(key);
      leaving.delete(key);
    }
    commit((before) => {
      const moved = new Map<string, string>();
      for (const line of before) {
        if (keys.includes(line.key) && line.stored !== undefined && isAtRest(line)) {
          moved.set(line.key, storedRowId(line.stored));
        }
      }
      if (moved.size === 0) return before;
      const kept = before.filter((line) => !moved.has(line.key));
      return kept.map((line) => {
        const parent = line.parent === null ? null : (moved.get(line.parent) ?? line.parent);
        const after = line.after === null ? null : (moved.get(line.after) ?? line.after);
        return parent === line.parent && after === line.after ? line : { ...line, after, parent };
      });
    });
  };

  const drop = (keys: readonly string[]) => {
    const kept = keys.filter((key) => {
      const line = lineOf(key);
      return line !== undefined && unread(line);
    });
    for (const key of kept) leaving.set(key, liveIn(key));
    dropNow(keys.filter((key) => !kept.includes(key)));
  };

  const stillAtRest = (line: Line, liveThen: ReadonlySet<unknown>) =>
    [...liveIn(line.key)].every((each) => liveThen.has(each)) &&
    line.create === undefined &&
    isAtRest(line) &&
    !flying.has(line.key);

  const readStores = (line: Line, edit: FrozenEdit, row: TreeRow): boolean => {
    const held = lineOf(line.key)?.clashed;
    const holds = (words: LineWords) => rowHolds(row, words, held);
    if ([...edit.over, ...(replaced.get(line.key) ?? [])].some(holds)) return false;
    const base =
      line.stored === undefined || isPosted(line.stored) ? undefined : line.stored.revision;
    if (base !== undefined && (revisionOf(row) === base || isOlder(row, base))) return false;
    return holds(edit);
  };

  const storedByRead = (key: string, edit: FrozenEdit, row: TreeRow) => {
    edited(key, edit);
    tookAsStored(key);
    patch(key, (now) => ({
      ...storedWith(now, edit, savedIn(now, row)),
      ...(now.stored === undefined ? {} : { stored: { id: now.stored.id, kind: now.stored.kind } }),
    }));
    goOn(key, false);
  };

  const endIfStored = (key: string) => {
    const retry = retries.get(key);
    const line = lineOf(key);
    const edit = line?.edit;
    if (retry?.freshAt === undefined || line?.stored === undefined || edit === undefined) return;
    retries.set(key, { timer: retry.timer, tries: retry.tries });
    const row = treeOf().rows.get(storedRowId(line.stored));
    if (flying.has(key) || row === undefined || !readStores(line, edit, row)) return;
    window.clearTimeout(retry.timer);
    retries.delete(key);
    storedByRead(key, edit, row);
  };

  const readAfterLoss = (key: string, sent: string) => {
    const client = page()?.client;
    if (client === undefined) return;
    const treeKey = conversationTreeKey(issueKey);
    void readAfresh(client, treeKey).then((answered) => {
      const retry = retries.get(key);
      if (!answered || ended || retry === undefined || lineOf(key)?.edit?.key !== sent) return;
      const freshAt = client.getQueryState(treeKey)?.dataUpdatedAt ?? 0;
      retries.set(key, { ...retry, freshAt });
      if ((page()?.readAt ?? 0) >= freshAt) endIfStored(key);
    });
  };

  const storedByRow = (line: Line, edit: FrozenEdit): boolean => {
    const row = line.stored === undefined ? undefined : treeOf().rows.get(storedRowId(line.stored));
    if (row === undefined || !readStores(line, edit, row) || !unsaved(line)) return false;
    storedByRead(line.key, edit, row);
    return true;
  };

  const heldUnpinned = (line: Line, edit: FrozenEdit): boolean => {
    if (edit.request.method !== "PATCH" || "words_revision" in Object(edit.request.body)) {
      return false;
    }
    const row = line.stored === undefined ? undefined : treeOf().rows.get(storedRowId(line.stored));
    const isFree =
      row !== undefined &&
      (revisionOf(row) === undefined ||
        edit.over.some((words) => rowHolds(row, words, edit.clashed)));
    if (isFree) return false;
    heldOver(line, row);
    return true;
  };

  const saveAtRead = (key: string) => {
    waits.set(key, { again: true, readAt: page()?.readAt ?? 0 });
    page()?.readAgain();
  };

  const stopPause = (key: string) => {
    window.clearTimeout(pauses.get(key));
    pauses.delete(key);
  };

  const waitThen = (key: string, ms: number, then: () => void) => {
    stopPause(key);
    const atEnd = () => {
      pauses.delete(key);
      then();
    };
    pauses.set(key, window.setTimeout(atEnd, ms));
  };

  const save = (key: string, resumed = false, waited = false): void => {
    if (ended || holdsDatePicker(key)) return;
    sync();
    const line = lineOf(key);
    if (line === undefined || putAway.has(key) || waitsForItsHalf(line, lines())) return;
    const holder = heldBy(line);
    if (!turns.maySend(line)) return;
    const waitMs = waitOf(line);
    const frozen = line.stored === undefined ? line.create : line.edit;
    if ((holder !== undefined || waitMs > 0) && (frozen === undefined || !resumed)) {
      if (holder === undefined) startPause(key, waitMs);
      else awaitHolder(line);
      return;
    }
    if (line.text.trim() === "") {
      if (resumed) retries.delete(key);
      return;
    }
    if (onlyAKind(line.text) && line.stored === undefined && line.pasted === undefined) return;
    if (needsFailsWhen(line)) {
      if (line.tried !== true) patch(key, { tried: true });
      return;
    }
    if (line.edit === undefined && onlyClashes(line)) return;
    if ((!resumed || frozen === undefined) && isRefused(line)) {
      if (line.failed === undefined && unsaved(line)) {
        patch(key, { failed: TREE_WORDS.notes.textUnsaved(TREE_WORDS.notes.refused) });
      }
      return;
    }
    const held = line.edit;
    if (!resumed && retries.has(key) && held !== undefined && sameWords(line, held)) return;
    if (flying.has(key)) {
      again.add(key);
      return;
    }
    const wait = waits.get(key);
    if (wait !== undefined) {
      waits.set(key, { ...wait, again: true });
      page()?.readAgain();
      return;
    }
    if (!resumed && line.guess !== undefined) {
      saveAtRead(key);
      return;
    }
    const fresh = frozen === undefined;
    if ((fresh || !resumed) && !waited && isWatched(line)) {
      waitThen(key, watchMs, () => save(key, resumed, true));
      return;
    }
    window.clearTimeout(retries.get(key)?.timer);
    const creating = line.stored === undefined;
    const edit = creating ? undefined : editOf(line, resumed);
    const readSince = resumed && edit?.readAt !== page()?.readAt;
    if (edit !== undefined && (readSince || needsRevision(line)) && storedByRow(line, edit)) return;
    if (edit !== undefined && heldUnpinned(line, edit)) return;
    const write = creating ? createOf(line) : edit;
    if (write === undefined) return;
    if (fresh && isWatched(line)) {
      waitThen(key, WATCHER_SETTLE_MS, () => resend(key));
      return;
    }
    flight(key, true);
    api.send(write.request, { key: write.key, login }).then(
      (answer) =>
        answered(key, write, creating, {
          body: answer,
          made: storedFrom(line.kind, answer),
        }),
      (error: unknown) => answered(key, write, creating, { error })
    );
  };

  const resend = (key: string) => {
    if (ended) return;
    sync();
    const line = lineOf(key);
    const frozen = line?.stored === undefined ? line?.create : line.edit;
    if (frozen !== undefined || !isLive(key)) save(key, true);
  };

  const putBack = (key: string) => {
    const line = lineOf(key);
    if (line?.stored === undefined || line.text.trim() !== "") return;
    if (heldBy(line) !== undefined) return;
    const { negative, text } = asSaved(line);
    const more = saysMore(line, { negative, text: "" });
    const { edit, guess, refused } = line;
    const unanswered = edit !== undefined && !flying.has(key);
    patch(key, {
      text,
      ...(more
        ? {
            guess: guess && withTextUntyped(guess),
            refused: refused?.flatMap((words) => [words, { ...words, text }]),
          }
        : {
            clashed: undefined,
            guess: guess && wordsOf(guess),
            ...(unanswered
              ? {}
              : { edit: undefined, failed: undefined, putBack: edit?.key ?? line.putBack }),
            negative,
          }),
    });
  };

  const saveBelow = (key: string) => {
    const waiting = lines().filter(
      (each) =>
        (each.parent === key || each.after === key) &&
        each.stored === undefined &&
        (!isLive(each.key) || each.takenFrom === key)
    );
    for (const each of waiting) save(each.key);
    const from = lineOf(key)?.takenFrom;
    if (from !== undefined) save(from);
  };

  const sendPasted = () => {
    for (const line of lines()) {
      if (line.create !== undefined || !isToBeSent(line)) continue;
      if (placeOf(line) !== undefined && !waitsForAbove(line, lineOf)) save(line.key, true);
    }
  };

  const goOn = (key: string, askedAgain: boolean) => {
    if (!isLive(key)) putBack(key);
    const held = lineOf(key);
    if (held?.stored === undefined) return;
    const more = pages.size > 0 && unsaved(held);
    if ((askedAgain && !(isLive(key) && pauses.has(key))) || (more && !isLive(key))) save(key);
    else if (more && savesAtPause(held)) startPause(key, waitOf(held));
    saveBelow(key);
  };

  const created = (key: string, frozen: FrozenWrite, made: StoredNode | undefined) => {
    retries.delete(key);
    tookAsStored(key);
    if (made !== undefined) keepMadeRow(login, issueKey, key, made);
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
    if (creating && outright && lineOf(key)?.undone === true) {
      remove(key);
      sendPasted();
      return;
    }
    const changed = nodeChangedOf(error);
    const before = creating ? undefined : (frozen as FrozenEdit).clashed;
    const heldBack = (line: Line): Partial<Line> =>
      changed === undefined
        ? {
            refused: [wordsOf(frozen), ...(wordsPastBoth(line, frozen) ? [] : [wordsOf(line)])],
            ...(before === undefined ? {} : { clashed: { ...before, ...line.clashed } }),
          }
        : {
            ...(line.guess === undefined ? {} : savedAs(line.guess)),
            clashed: wordsOf(line),
            ...clashedNow(),
          };
    const why = creating
      ? refusalWords(error, TREE_WORDS.notes.unsaved)
      : TREE_WORDS.notes.textUnsaved(
          endedWithoutVerdict(error)
            ? TREE_WORDS.notes.noAnswer
            : refusalWords(error, TREE_WORDS.notes.refused)
        );
    if (outright && changed !== undefined && isLive(key)) clashOnLeave.add(key);
    patch(key, (line) => ({
      failed: changed === undefined ? why : TREE_WORDS.notes.textChanged,
      ...(outright ? { [creating ? "create" : "edit"]: undefined, ...heldBack(line) } : {}),
      ...(changed === undefined || line.stored === undefined
        ? {}
        : { stored: { ...line.stored, revision: changed.current_revision } }),
      ...(outright &&
      changed !== undefined &&
      !creating &&
      (frozen as FrozenEdit).secondTry !== true
        ? { refusedOver: (frozen as FrozenEdit).over }
        : {}),
    }));
    if (creating && outright) saveBelow(key);
    if (pages.size === 0) return;
    const newer = lineOf(key);
    const isNext =
      outright && !creating && newer?.typed?.left === true && wordsPastBoth(newer, frozen);
    if ((askedAgain || isNext) && changed === undefined) {
      save(key);
      return;
    }
    if (outright) {
      if (!creating) page()?.readAgain();
      return;
    }
    const tries = (retries.get(key)?.tries ?? 0) + 1;
    const wait = RETRY_MS[Math.min(tries - 1, RETRY_MS.length - 1)] ?? 30_000;
    const timer = window.setTimeout(() => resend(key), wait);
    retries.set(key, { timer, tries });
    if (!creating) readAfterLoss(key, frozen.key);
  };

  const edited = (key: string, edit: FrozenEdit | undefined, answer?: unknown) => {
    const line = lineOf(key);
    if (edit !== undefined && line !== undefined) page()?.onEdited?.(line, edit, answer);
  };

  const answeredAway = (line: Line, made: StoredNode | undefined, error: unknown) => {
    const { key } = line;
    const client = page()?.client;
    if (client !== undefined && isNotTheirSignIn(error)) void askSignInAgain(client);
    if (made !== undefined) keepMadeRow(login, issueKey, key, made);
    const now = putAwayHere(line, { made });
    if (now === undefined) remove(key);
    else if (now.isSaved) {
      commit((before) => before.map((each) => (each.key === key ? now.line : each)));
      if (made !== undefined) page()?.onCreated?.(key, made);
      saveBelow(key);
    } else if (refusedOutright(error) && !isNotTheirSignIn(error) && !landedBefore(error)) {
      patch(key, { create: undefined });
    }
    page()?.readAgain();
  };

  const answered = (key: string, frozen: FrozenWrite, creating: boolean, answer: Answer) => {
    flight(key, false);
    if (ended) return;
    sync();
    const askedAgain = again.delete(key);
    const line = lineOf(key);
    const made = creating && "made" in answer ? answer.made : undefined;
    if (putAway.has(key) && line !== undefined) {
      if ("error" in answer || !sameWords(line, frozen)) {
        answeredAway(line, made, "error" in answer ? answer.error : undefined);
        return;
      }
      putAway.delete(key);
    }
    const edit = creating ? undefined : line?.edit;
    const held = creating ? (line?.stored === undefined ? line?.create : undefined) : edit;
    const isPutBack = !creating && line?.putBack === frozen.key;
    if (held?.key !== frozen.key && !isPutBack) {
      if (made !== undefined && made.id === line?.stored?.id) page()?.onCreated?.(key, made);
      const isLeft = line?.stored !== undefined && unsaved(line) && !isLive(key);
      if (askedAgain && line?.edit === undefined) save(key);
      else if (askedAgain || isLeft) saveAtRead(key);
      return;
    }
    if ("error" in answer) {
      if (isNotTheirSignIn(answer.error)) {
        const client = page()?.client;
        if (client !== undefined) void askSignInAgain(client);
        return;
      }
      if (!landedBefore(answer.error)) {
        const unanswered = isPutBack && !refusedOutright(answer.error);
        if (unanswered) patch(key, { edit: frozen as FrozenEdit, putBack: undefined });
        if (!isPutBack || unanswered) failed(key, frozen, creating, answer.error, askedAgain);
        else if (askedAgain) save(key);
        return;
      }
      if (creating || line?.stored !== undefined) {
        retries.delete(key);
        if (!creating) tookAsStored(key);
        const named: unknown = Reflect.get(Object(frozen.request.body), "words_revision");
        const madeAt = line?.stored?.revision ?? (typeof named === "string" ? named : undefined);
        waits.set(key, { again: askedAgain, madeAt, readAt: page()?.readAt ?? 0 });
        patch(key, (now) =>
          now.stored === undefined
            ? { failed: undefined }
            : {
                ...storedWith(now, frozen),
                ...(now.clashed === undefined ? {} : clashedNow()),
                stored: { id: now.stored.id, kind: now.stored.kind },
              }
        );
        edited(key, edit);
        page()?.readAgain();
        return;
      }
    }
    if (creating) created(key, frozen, made);
    else {
      retries.delete(key);
      tookAsStored(key);
      replaced.set(key, [...(replaced.get(key) ?? []), ...(frozen as FrozenEdit).over]);
      const revision = "made" in answer ? answer.made?.revision : undefined;
      patch(key, (now) => ({
        ...storedWith(now, frozen),
        ...(now.clashed === undefined ? {} : clashedNow()),
        ...(now.stored === undefined || revision === undefined
          ? {}
          : { stored: { ...now.stored, revision } }),
      }));
      if (line?.stored !== undefined && revision !== undefined) {
        keepAnswered(login, issueKey, storedRowId(line.stored), { revision, ...wordsOf(frozen) });
        takeRecord();
      }
      edited(key, edit, "body" in answer ? answer.body : undefined);
      page()?.readAgain();
      const isAsBefore = line !== undefined && sameWords(line, asSaved(line));
      if (isPutBack && isAsBefore && line.stored !== undefined && isPosted(line.stored)) {
        waits.set(key, { again: askedAgain, readAt: page()?.readAt ?? 0 });
        return;
      }
    }
    goOn(key, askedAgain);
  };

  const forgetLine = (key: string) => {
    putAway.delete(key);
    clashOnLeave.delete(key);
    storedAt.delete(key);
    replaced.delete(key);
    leaving.delete(key);
    window.clearTimeout(pauses.get(key));
    window.clearTimeout(retries.get(key)?.timer);
  };

  const remove = (key: string) => {
    forgetLine(key);
    commit((before) => withoutLine(before, key));
  };

  const takeUpEarlier = () => {
    for (const line of lines()) {
      if (line.savedText !== undefined || line.stored === undefined) continue;
      const row = treeOf().rows.get(storedRowId(line.stored));
      if (row === undefined || editedRow(line) === undefined) continue;
      const negative = line.negative ?? row.node.attributes.negative_control;
      const isThere = rowHolds(row, { negative, text: line.text });
      const edit = isThere ? undefined : line.edit;
      if (edit === undefined) waits.delete(line.key);
      patch(line.key, {
        ...savedIn(line, row),
        edit: edit && { ...edit, negative },
        failed:
          isThere || edit !== undefined
            ? undefined
            : TREE_WORDS.notes.textUnsaved(TREE_WORDS.notes.noAnswer),
        negative,
      });
    }
  };

  const startPause = (key: string, ms: number) => {
    stopPause(key);
    if (pages.size === 0 || holdsDatePicker(key)) return;
    const atEnd = () => {
      pauses.delete(key);
      sync();
      const line = lineOf(key);
      if (line === undefined) return;
      const watched = isWatched(line);
      if (!watched && isLive(key) && !savesAtPause(line)) return;
      if (line.stored === undefined && onlyAKind(line.text)) return;
      if (!isLive(key)) putBack(key);
      if (line.typed?.by === tab && line.typed.left !== true) patch(key, { typed: leftMark() });
      if (line.failed !== TREE_WORDS.notes.savedElsewhere) save(key);
    };
    pauses.set(key, window.setTimeout(atEnd, ms));
  };

  const restartPause = (key: string) => {
    stopPause(key);
    const line = lineOf(key);
    if (line !== undefined && savesAtPause(line)) startPause(key, pauseOf(line));
  };

  const isFromBefore = (key: string, madeAt: string | undefined): boolean => {
    const stored = lineOf(key)?.stored;
    if (madeAt === undefined || stored === undefined) return false;
    const row = treeOf().rows.get(storedRowId(stored));
    return row !== undefined && (revisionOf(row) === madeAt || isOlder(row, madeAt));
  };

  const treeRead = (readAt: number) => {
    if (pages.size === 0 || ended) return;
    sync();
    takeUpEarlier();
    for (const [key, words] of replaced) {
      const stored = lineOf(key)?.stored;
      const row = stored === undefined ? undefined : treeOf().rows.get(storedRowId(stored));
      if (row !== undefined && !words.some((each) => rowHolds(row, each))) replaced.delete(key);
    }
    for (const [key, liveThen] of leaving) {
      const line = lineOf(key);
      if (line !== undefined && unread(line)) continue;
      leaving.delete(key);
      if (line !== undefined && stillAtRest(line, liveThen)) dropNow([key]);
    }
    for (const line of lines()) {
      if (line.clashed === undefined || line.stored === undefined || line.edit !== undefined) {
        continue;
      }
      if (readAt <= (line.clashedAt ?? 0)) continue;
      const row = treeOf().rows.get(storedRowId(line.stored));
      if (row === undefined || isOlder(row, line.stored.revision)) continue;
      const rose = line.refusedOver?.some((words) => rowHolds(row, words)) === true;
      if (line.refusedOver !== undefined) patch(line.key, { refusedOver: undefined });
      if (rowHolds(row, line)) {
        patch(line.key, {
          clashed: undefined,
          failed: undefined,
          guess: undefined,
          savedNegative: line.negative,
          savedText: line.text,
          stored: { id: line.stored.id, kind: line.stored.kind },
        });
      } else if (rose) {
        const revision = revisionOf(row);
        patch(line.key, {
          clashed: undefined,
          failed: undefined,
          secondTry: true,
          stored: { ...line.stored, ...(revision === undefined ? {} : { revision }) },
        });
        if (!isLive(line.key)) save(line.key);
      } else if (needsRevision(line) && rowHolds(row, asSaved(line), line.clashed)) {
        patch(line.key, savedIn(line, row));
      }
    }
    for (const [key, retry] of retries) {
      if (retry.freshAt !== undefined && readAt >= retry.freshAt) endIfStored(key);
    }
    for (const line of lines()) proveGuess(line);
    for (const [key, wait] of waits) {
      if (wait.readAt === readAt || isFromBefore(key, wait.madeAt)) continue;
      waits.delete(key);
      const line = lineOf(key);
      if (line?.stored !== undefined) {
        if (!isLive(key)) putBack(key);
        if (wait.again) save(key, true);
        else resend(key);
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
    if (readAt > 0) sendPasted();
  };

  const leaveAll = () => {
    if (ended) return;
    sync();
    for (const { key, typed } of lines()) {
      if (typed?.by === tab && typed.left !== true) patch(key, { typed: leftMark() });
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
        if (line.stored === undefined) return isToBeSent(line);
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
      for (const { key, stored, undone } of lines()) {
        if (undone === true && stored !== undefined) held.current.onCreated?.(key, stored);
      }
      for (const line of lines()) {
        const { key, stored } = line;
        if (stored === undefined || !isLive(key) || !savesAtPause(line) || !unsaved(line)) continue;
        startPause(key, pauseOf(line));
      }
    }
    return () => {
      if (!pages.delete(held) || pages.size > 0) return;
      leaveAll();
      lastLive = held.current.live;
      lastTree = held.current.treeNow.current;
      lastReadAt = held.current.readAt;
      stopTimers();
      turns.letGo();
      for (const key of [...putAway]) if (!flying.has(key)) remove(key);
    };
  };

  const onStorage = (event: StorageEvent) => {
    if (event.key === null || event.key === entry || event.key === record) sync();
  };
  window.addEventListener("storage", onStorage);
  window.addEventListener("pagehide", leaveAll);

  return {
    attach,
    drop,
    end: () => {
      emptied();
      ended = true;
      life.end();
      pages.clear();
      window.removeEventListener("storage", onStorage);
      window.removeEventListener("pagehide", leaveAll);
    },
    ended: () => ended,
    lineOf,
    leave: (key) => {
      stopPause(key);
      sync();
      if (putAway.has(key) && !flying.has(key)) {
        remove(key);
        return;
      }
      const clash = clashOnLeave.delete(key);
      patch(key, { typed: leftMark() });
      putBack(key);
      if (clash && lineOf(key)?.failed === TREE_WORDS.notes.textChanged) {
        patch(key, (now) => ({ clashed: wordsOf(now) }));
      }
      const line = lineOf(key);
      if (line === undefined) return;
      if (holdsNoWords(line) && line.stored === undefined && line.create === undefined) {
        remove(key);
        sendPasted();
        return;
      }
      if (mayGoAgain(line)) patch(key, { refused: undefined });
      save(key);
    },
    login,
    move: (key, place) => {
      const line = lineOf(key);
      if (line === undefined || line.create !== undefined) return;
      commit((before) => movedLine(before, key, place));
    },
    open: (line) =>
      commit((before) => {
        if (before.some((each) => each.key === line.key)) return before;
        const row = editedRow(line);
        const drawn =
          row === undefined ? undefined : withAnswered(treeOf(), shown.answered).rows.get(row);
        return withOpened(before, (drawn === undefined ? undefined : rowLine(drawn)) ?? line);
      }),
    paste: (pasted, over) => {
      const [first, ...rest] = asPasted(pasted, leftMark());
      if (first?.pasted === undefined) return;
      turns.take(first.pasted);
      if (over !== undefined) stopPause(over);
      commit((before) => [
        ...withOpened(over === undefined ? before : withoutLine(before, over), first),
        ...rest,
      ]);
      save(first.key);
    },
    remove: (key) => {
      remove(key);
      sendPasted();
    },
    restartPause,
    takeOut: (keys) => {
      sync();
      const asked = new Set(keys);
      const out = lines().filter(
        ({ key, pasted, stored }) => asked.has(key) && pasted !== undefined && stored === undefined
      );
      const gone = out.flatMap(({ create, key }) => (create === undefined ? [key] : []));
      for (const key of gone) forgetLine(key);
      const undone = new Set(out.flatMap(({ create, key }) => (create === undefined ? [] : [key])));
      if (out.length > 0) {
        commit((before) =>
          gone.reduce(
            withoutLine,
            before.map((line): Line => (undone.has(line.key) ? { ...line, undone: true } : line))
          )
        );
      }
      sendPasted();
    },
    setKind: (key, kind, text, place) => {
      const line = lineOf(key);
      if (line === undefined || line.stored !== undefined) return;
      if (place !== undefined && line.create !== undefined) return;
      window.clearTimeout(pauses.get(key));
      writeOn(key, { kind, text, ...place });
      if (place !== undefined) commit((before) => placedFirst(before, key, place, {}));
    },
    setNegative: (key, negative) => writeOn(key, { negative }),
    snapshot: () => shown,
    subscribe: (listener) => {
      listeners.add(listener);
      return () => listeners.delete(listener);
    },
    sync,
    treeRead,
    type: (key, text) => {
      writeOn(key, { text });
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
