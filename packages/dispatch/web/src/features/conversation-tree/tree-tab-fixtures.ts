import { spyOn } from "bun:test";
import { QueryClient } from "@tanstack/react-query";

import { browserLocks, onBrowserLocks } from "../../__tests__/browser-locks";
import { onFakeClock, tick } from "../../__tests__/fake-clock";
import { ApiError, api, type WriteRequest } from "../../api/client";
import { SendStoppedError } from "../writes/keyed-write";
import { assembleTree } from "./assemble";
import { keptLinesEntry } from "./kept-lines";
import { withAnswered } from "./tree-answered";
import { IDS, KEY, nodeId, treeNode } from "./tree-fixtures";
import {
  forgetTreeLineStores,
  type LinesPage,
  NEW_POST_PAUSE_MS,
  type TreeLineStore,
  treeLineStore,
} from "./tree-line-store";
import { type Line, type LineKind, rowLine, type StoredNode, storedRowId } from "./tree-lines";
import { WATCHER_MARGIN_MS, WATCHER_SETTLE_MS, WATCHER_SPREAD_MS } from "./tree-tab-life";

export const STORED = {
  check: "check",
  post: "comment",
  question: "ask",
  requirement: "requirement",
  criterion: "criterion",
} as const satisfies Record<LineKind, StoredNode["kind"]>;

export const KINDS = (Object.keys(STORED) as LineKind[]).filter((kind) => kind !== "criterion");

export const OLD = "Old words.";
export const SAVED = nodeId(99);
export const MADE = nodeId(0);
export const NEW = "line:new";

interface Op {
  readonly node?: string;
  readonly under?: string;
  readonly fields?: { readonly negative_control?: string };
  readonly kind?: "requirement" | "check";
  readonly op: "create" | "set" | "text";
  readonly revision?: string;
  readonly text?: string;
}

export interface SentBody {
  readonly under?: string;
  readonly body?: string;
  readonly ops?: readonly Op[];
  readonly question?: string;
  readonly words_revision?: string;
}

interface Row {
  readonly kind: StoredNode["kind"];
  negative: string;
  revision: number;
  text: string;
  readonly was: string[];
}

export interface Sent {
  readonly by: string | undefined;
  readonly key: string;
  readonly request: WriteRequest;
  readonly words: string;
}

export interface Landed {
  readonly key: string;
  readonly negative: string;
  readonly row: string;
  readonly text: string;
}

type Network = "cut" | "hold" | "lose" | "up";
type KeyedOutcome = { readonly answer: unknown } | { readonly error: Error };

interface Held {
  readonly arrive: () => void;
  readonly land: () => void;
  readonly landUnheard: () => void;
  readonly lose: () => void;
}

let acting: string | undefined;
let tabs = 0;

function actAs<Made>(name: string | undefined, run: () => Made): Made {
  const before = acting;
  acting = name;
  try {
    return run();
  } finally {
    acting = before;
  }
}

const hidden = new Set<string>();
const HIDDEN_LATE_MS = 1_000;

export function locksByTab(): LockManager {
  return browserLocks(() => {
    const name = acting;
    return (run) => actAs(name, run);
  }).locks;
}

export function hide({ name }: { readonly name: string }): void {
  hidden.add(name);
}

export function timersByTab(): () => void {
  const own = window.setTimeout;
  const byTab = (run: () => void, ms = 0) => {
    const name = acting;
    const late = name !== undefined && hidden.has(name) ? HIDDEN_LATE_MS : 0;
    return own(() => actAs(name, run), ms + late);
  };
  window.setTimeout = Object.assign(byTab, own) as unknown as typeof window.setTimeout;
  return () => {
    window.setTimeout = own;
    hidden.clear();
  };
}

const views = new Map<string, Map<string, string | null>>();
let truth: Storage | undefined;

export function seeStorage(name?: string): void {
  if (truth === undefined) return;
  for (const [each, view] of views) {
    if (name !== undefined && each !== name) continue;
    for (const entry of view.keys()) view.set(entry, truth.getItem(entry));
  }
}

export async function onLaggingStorage<Made>(body: () => Promise<Made>): Promise<Made> {
  const own = window.localStorage;
  const viewOf = () => {
    if (acting === undefined) return undefined;
    const view = views.get(acting) ?? new Map<string, string | null>();
    views.set(acting, view);
    return view;
  };
  const lagging = {
    clear: () => own.clear(),
    getItem: (entry: string) => {
      const view = viewOf();
      if (view === undefined) return own.getItem(entry);
      if (!view.has(entry)) view.set(entry, own.getItem(entry));
      return view.get(entry) ?? null;
    },
    key: (index: number) => own.key(index),
    get length() {
      return own.length;
    },
    removeItem: (entry: string) => {
      own.removeItem(entry);
      viewOf()?.set(entry, null);
    },
    setItem: (entry: string, value: string) => {
      own.setItem(entry, value);
      viewOf()?.set(entry, value);
    },
  };
  truth = own;
  Object.defineProperty(window, "localStorage", { configurable: true, value: lagging });
  try {
    return await body();
  } finally {
    Object.defineProperty(window, "localStorage", { configurable: true, value: own });
    truth = undefined;
    views.clear();
  }
}

export async function withFullStorage(
  body: (fill: (spare?: number) => void) => Promise<void>
): Promise<void> {
  let room = Number.POSITIVE_INFINITY;
  const own = window.localStorage;
  const used = () =>
    Array.from(
      { length: own.length },
      (_, at) => own.getItem(own.key(at) ?? "")?.length ?? 0
    ).reduce((sum, length) => sum + length, 0);
  const full = {
    clear: () => own.clear(),
    getItem: (name: string) => own.getItem(name),
    key: (index: number) => own.key(index),
    get length() {
      return own.length;
    },
    removeItem: (name: string) => own.removeItem(name),
    setItem: (name: string, value: string) => {
      const held = own.getItem(name)?.length ?? 0;
      if (used() - held + value.length > room) {
        throw new DOMException("It is full.", "QuotaExceededError");
      }
      own.setItem(name, value);
    },
  };
  Object.defineProperty(window, "localStorage", { configurable: true, value: full });
  try {
    await body((spare = 0) => {
      room = used() + spare;
    });
  } finally {
    Object.defineProperty(window, "localStorage", { configurable: true, value: own });
  }
}

function oneRequestPerKey() {
  const held = new Map<string, { readonly asked: string; readonly outcome: KeyedOutcome }>();
  return (
    { key, request }: { readonly key: string; readonly request: WriteRequest },
    write: () => KeyedOutcome
  ): KeyedOutcome => {
    const asked = JSON.stringify(request);
    const before = held.get(key) ?? { asked, outcome: write() };
    held.set(key, before);
    if (before.asked === asked) return before.outcome;
    return { error: new ApiError(422, { code: "KEY_REUSED", error: "The key has another." }) };
  };
}

function answeredIn(tab: string | undefined, answer: Promise<unknown>): Promise<unknown> {
  return new Proxy(answer, {
    get: (target, field) => {
      if (field !== "then") return Reflect.get(target, field);
      return (onAnswer?: (answer: unknown) => unknown, onError?: (error: unknown) => unknown) =>
        target.then(
          onAnswer && ((each) => actAs(tab, () => onAnswer(each))),
          onError && ((error: unknown) => actAs(tab, () => onError(error)))
        );
    },
  });
}

export const wordsOf = ({ body, ops = [], question }: SentBody): string =>
  body ?? question ?? ops.find((op) => op.text !== undefined)?.text ?? "";

const parent = treeNode({ id: IDS.r1, kind: "requirement", text: "The log keeps its order." });

export function issueServer() {
  const rows = new Map<string, Row>();
  const sent: Sent[] = [];
  const landed: Landed[] = [];
  const held: Held[] = [];
  const state: {
    network: Network;
    refuse?: ApiError;
    watch?: (sent: Sent) => void;
    words: boolean;
  } = { network: "up", words: true };
  const once = oneRequestPerKey();

  const write = ({ body, method, path }: WriteRequest, key: string): KeyedOutcome => {
    if (state.refuse !== undefined) return { error: state.refuse };
    const ask = body as SentBody;
    const { ops = [] } = ask;
    const kind = ops[0]?.kind ?? (path.endsWith("/asks") ? "ask" : "comment");
    const isCreate = method === "POST" && (ops.length === 0 || ops[0]?.op === "create");
    const named = (ops[0]?.node ?? path).split("/");
    const id = isCreate ? nodeId(rows.size) : (named.find((each) => rows.has(each)) ?? "");
    const row = rows.get(id) ?? { kind, negative: "", revision: 0, text: "", was: [] };
    const address = `dispatch://${row.kind}/${id}`;
    const isNode = row.kind === "requirement" || row.kind === "check";
    const wordsAt = state.words && !isNode && ask.words_revision !== undefined;
    const sentAt = [
      ...ops.map(({ revision }) => revision),
      ...(wordsAt ? [ask.words_revision] : []),
    ];
    if (!isCreate && sentAt.some((at) => at !== String(row.revision))) {
      const now = String(row.revision);
      const current = isNode
        ? { current_revision: now }
        : { current_words_revision: now, node: address };
      const changed = { code: "NODE_CHANGED", error: "It changed.", ...current };
      return { error: new ApiError(409, changed as never) };
    }
    const text = wordsOf(ask) === "" ? row.text : wordsOf(ask);
    const negative =
      ops.find(({ fields }) => fields !== undefined)?.fields?.negative_control ?? row.negative;
    if (isCreate || row.text !== text || row.negative !== negative) {
      row.was.push(text);
      Object.assign(row, { negative, revision: row.revision + 1, text });
    }
    rows.set(id, row);
    landed.push({ key, negative, row: id, text });
    const words = state.words && !isCreate ? { words_revision: String(row.revision) } : {};
    return {
      answer: isNode ? { nodes: [{ address, revision: String(row.revision) }] } : { id, ...words },
    };
  };
  const send = spyOn(api, "send").mockImplementation(((
    request: WriteRequest,
    { key }: { readonly key: string }
  ) => {
    const by = acting;
    const each = { by, key, request, words: wordsOf(request.body as SentBody) };
    sent.push(each);
    state.watch?.(each);
    const { promise, reject, resolve } = Promise.withResolvers<unknown>();
    const lose = () => reject(new SendStoppedError());
    const land = () => {
      const outcome = once({ key, request }, () => write(request, key));
      if ("error" in outcome) reject(outcome.error);
      else resolve(outcome.answer);
    };
    const arrive = () => {
      once({ key, request }, () => write(request, key));
    };
    const landUnheard = () => {
      arrive();
      lose();
    };
    if (state.network === "hold") held.push({ arrive, land, landUnheard, lose });
    else if (state.network === "cut") lose();
    else if (state.network === "up") land();
    else landUnheard();
    return answeredIn(by, promise);
  }) as never);
  const tree = () =>
    assembleTree([
      parent,
      ...[...rows].map(([id, { kind, negative, revision, text }]) =>
        treeNode(
          {
            attributes: kind === "check" ? { negative_control: negative } : {},
            id,
            kind,
            text,
            ...(kind === "requirement" || kind === "check"
              ? { revision: String(revision) }
              : state.words
                ? { words_revision: String(revision) }
                : {}),
          },
          parent
        )
      ),
    ]);
  return { held, landed, restore: () => send.mockRestore(), rows, sent, state, tree };
}

export type Server = ReturnType<typeof issueServer>;

function storeHeard(name: string) {
  const listen = spyOn(window, "addEventListener");
  const made = actAs(name, () => treeLineStore("alice", KEY));
  const heard = listen.mock.calls.flatMap(([type, listener]) =>
    type === "storage" ? [listener as (event: StorageEvent) => void] : []
  );
  listen.mockRestore();
  forgetTreeLineStores();
  if (heard.length !== 1) throw new Error("the store must listen to the storage once");
  const event = () => new StorageEvent("storage", { key: keptLinesEntry("alice", KEY) });
  const store = new Proxy<TreeLineStore>(made, {
    get: (target, field) => {
      const value: unknown = Reflect.get(target, field);
      if (typeof value !== "function") return value;
      return (...args: unknown[]) => actAs(name, () => value.apply(target, args));
    },
  });
  const hear = () => {
    seeStorage(name);
    actAs(name, () => heard[0]?.(event()));
  };
  return { hear, store };
}

export function openTab(server: Server) {
  tabs += 1;
  const name = `tab ${tabs}`;
  const { hear, store } = storeHeard(name);
  const created: string[] = [];
  const asked = { reads: 0 };
  const page: { current: LinesPage } = {
    current: {
      client: new QueryClient(),
      datePicker: { current: null },
      live: null,
      onCreated: (_, { id }) => created.push(id),
      readAgain: () => {
        asked.reads += 1;
      },
      readAt: 1,
      treeNow: { current: server.tree() },
    },
  };
  const show = (live: string | null) => {
    page.current = { ...page.current, live };
  };
  const line = (key: string) => store.snapshot().lines.find((each) => each.key === key);
  const drawn = (): Line | undefined => {
    const first = [...server.rows][0];
    if (first === undefined) return undefined;
    const [id, { kind }] = first;
    const tree = withAnswered(page.current.treeNow.current, store.snapshot().answered);
    const row = tree.rows.get(storedRowId({ id, kind }));
    return row === undefined ? undefined : rowLine(row);
  };
  const savedLine = (): Line => {
    const made = drawn();
    if (made === undefined) throw new Error("the tree holds no saved row");
    return made;
  };
  const leave = (key: string) => {
    show(null);
    store.leave(key);
  };
  const type = (key: string, text: string) => {
    show(key);
    store.type(key, text);
  };
  const detach = store.attach(page);
  return {
    asked,
    close: () => actAs(name, detach),
    created,
    drawn,
    hear,
    leave,
    line,
    name,
    page,
    read: (tree = server.tree()) => {
      const readAt = page.current.readAt + 1;
      page.current = { ...page.current, readAt, treeNow: { current: tree } };
      store.treeRead(readAt);
    },
    savedLine,
    show,
    store,
    type,
    write: (key: string, text: string) => {
      type(key, text);
      leave(key);
    },
  };
}

export type Tab = ReturnType<typeof openTab>;

export const crash = (tab: Tab): void => (tab.store as unknown as { end: () => void }).end();

export const heard = () =>
  window.dispatchEvent(new StorageEvent("storage", { key: keptLinesEntry("alice", KEY) }));

export function beginOf(kind: LineKind): Partial<Line> {
  return {
    after: null,
    kind,
    parent: `requirement/${IDS.r1}`,
    text: "",
    ...(kind === "check" ? { negative: "N0" } : {}),
  };
}

export const beginNew = (tab: Tab, kind: LineKind): string => {
  tab.store.open({ ...(beginOf(kind) as Line), key: NEW });
  return NEW;
};

export const openSaved = (tab: Tab): string => {
  const line = tab.savedLine();
  tab.store.open(line);
  return line.key;
};

export const storedText = ({ rows }: Server) => [...rows.values()].map(({ text }) => text);

export function readAll(tabs: readonly Tab[]): void {
  for (const each of tabs) {
    each.hear();
    each.read();
    const { live } = each.page.current;
    const rested = each.store
      .snapshot()
      .lines.filter(({ key, stored }) => stored !== undefined && key !== live)
      .map(({ key }) => key);
    each.store.drop(rested);
  }
}

export function shownIn(tabs: readonly Tab[], key: string) {
  return tabs.map((each) => {
    const line = each.line(key);
    return { failed: line?.failed, text: line?.text ?? each.drawn()?.text };
  });
}

const RETRIES_MS = 60_000;
const WATCHING_MS = WATCHER_MARGIN_MS + WATCHER_SPREAD_MS + WATCHER_SETTLE_MS;

export async function settleAll(server: Server, tabs: readonly Tab[]): Promise<void> {
  server.state.network = "up";
  await tick(5);
  readAll(tabs);
  await tick(NEW_POST_PAUSE_MS + WATCHING_MS + RETRIES_MS);
  readAll(tabs);
  await tick(RETRIES_MS);
  readAll(tabs);
}

export const saveRow = ({ rows }: Server, kind: LineKind) =>
  rows.set(SAVED, {
    kind: STORED[kind],
    negative: kind === "check" ? "N0" : "",
    revision: 1,
    text: OLD,
    was: [OLD],
  });

export async function onIssue(
  body: (server: Server, tab: () => Tab) => Promise<void>,
  kind?: LineKind
): Promise<void> {
  await onFakeClock(() =>
    onBrowserLocks(async () => {
      const server = issueServer();
      const timers = timersByTab();
      if (kind !== undefined) saveRow(server, kind);
      const opened: Tab[] = [];
      try {
        await body(server, () => {
          const tab = openTab(server);
          opened.push(tab);
          return tab;
        });
      } finally {
        for (const { close } of opened) close();
        timers();
        server.restore();
      }
    }, locksByTab())
  );
}
