import { afterEach, expect, jest, spyOn, test } from "bun:test";
import {
  IDEMPOTENCY_KEY_HEADER,
  IDEMPOTENCY_KEY_TTL_MS,
} from "@legion/contracts/dispatch-api-constants";
import { IDEMPOTENCY_KEY_REUSED } from "@legion/contracts/dispatch-api-limits";
import { type Query, QueryObserver, type QueryObserverResult } from "@tanstack/react-query";

import { ApiError } from "../../api/client";
import { DispatchQueryClient } from "../../api/query-client";
import { newSendKey } from "../../lib/send-key";
import { type AssembledTree, assembleTree } from "./assemble";
import { conversationTreeKey } from "./conversation-tree-key";
import { keptLinesEntry, rowLineKey } from "./kept-lines";
import { refusedByClosing } from "./refused-by-closing";
import { IDS, KEY, nodeId, READER, treeNode } from "./tree-fixtures";
import {
  forgetTreeLineStores,
  type LinesPage,
  resetTreeLineStores,
  treeLineStore,
} from "./tree-line-store";
import {
  createRequest,
  editLineRequest,
  kindSentIn,
  kindStoredAs,
  type Line,
  type LineKind,
  noteOf,
  type StoredNode,
  storedRowId,
  unsaved,
} from "./tree-lines";
import { TREE_WORDS } from "./tree-words";

const HOUR = 3_600_000;
const DAY = IDEMPOTENCY_KEY_TTL_MS;
const STORED = {
  check: "check",
  post: "comment",
  question: "ask",
  requirement: "requirement",
} as const satisfies Record<LineKind, StoredNode["kind"]>;
const KINDS = Object.keys(STORED) as LineKind[];
const ROW = nodeId(0);
const OLD = "Old.";
const MINE = "Mine.";
const BESIDE = "Beside.";

const STEPS = [
  "another page sends it",
  "answer",
  "answer",
  "answer",
  "change its kind",
  "close the issue",
  "cut",
  "day",
  "end the first address",
  "fail the read",
  "have edits name a revision",
  "hear",
  "hide",
  "hour",
  "leave the line",
  "leave the outline and come back",
  "load again",
  "load again from the cache",
  "lose",
  "lose",
  "open a second tab",
  "open the issue",
  "press",
  "put back",
  "read",
  "read",
  "read late",
  "refuse it before the key",
  "refuse the read",
  "remove",
  "remove in another tab",
  "somebody writes",
  "somebody writes the same",
  "take it back",
  "wait",
  "wait",
  "write on",
] as const;

type Step = (typeof STEPS)[number];

interface Start {
  readonly arrived: boolean;
  readonly beside: "after" | "none" | "twin" | "under";
  readonly age: number;
  readonly by: "an earlier page" | "an earlier page with dated keys" | "this page";
  readonly kind: LineKind;
  readonly what: "edit" | "new";
}

interface Row {
  hidden: boolean;
  readonly kind: LineKind;
  readonly made: number;
  readonly order?: number;
  revision: number;
  text: string;
  writer: "person" | "somebody";
  wroteAt?: number;
}

interface SentBody {
  readonly body?: string;
  readonly ops?: readonly {
    readonly node?: string;
    readonly op: string;
    readonly revision?: string;
    readonly text?: string;
  }[];
  readonly question?: string;
  readonly words_revision?: string;
}

interface Asked {
  readonly body: string;
  readonly key: string;
  readonly method: string;
  readonly path: string;
}

type Held<T> = ReturnType<typeof Promise.withResolvers<T>>;

interface Pending extends Asked {
  readonly answer: Held<Response>;
  arrived?: Response;
}

afterEach(() => {
  resetTreeLineStores();
  window.localStorage.clear();
});

const isNode = (kind: LineKind) => kind === "check" || kind === "requirement";

const wordsOf = ({ body, ops = [], question }: SentBody) =>
  body ?? question ?? ops.find(({ text }) => text !== undefined)?.text ?? "";

function dice(seed: number): (sides: number) => number {
  let state = seed;
  return (sides) => {
    state = (Math.imul(state, 1_103_515_245) + 12_345) >>> 0;
    return (state >>> 8) % sides;
  };
}

async function turns(count = 12): Promise<void> {
  for (let turn = 0; turn < count; turn += 1) await Promise.resolve();
}

const NAMES_THE_KEY = { [IDEMPOTENCY_KEY_HEADER]: "named" };

const refusal = (status: number, code: string, more: object = {}, headers = NAMES_THE_KEY) =>
  Response.json({ code, error: code, ...more }, { headers, status });

const BEFORE_THE_KEY = "FORBIDDEN";
const refusedBeforeTheKey = (status = 403, code = BEFORE_THE_KEY) =>
  refusal(status, code, {}, {} as never);

function serverOf(faults: string[]) {
  const rows = new Map<string, Row>();
  const keys = new Map<
    string,
    {
      readonly answer: Response;
      readonly asked: Asked;
      readonly at: number;
      readonly id?: string;
    }
  >();
  const may = new Map<string, number>();
  const held = new Set<string>();
  const written: string[] = [];
  const state = { closed: false, ended: false, namesRevisions: false, reused: false };

  const effect = (sentAs: LineKind, text: string, row: Row | undefined) => {
    const what = `${sentAs}: ${text}`;
    const left = may.get(what) ?? 0;
    if (left === 0) faults.push(`"${what}" was stored once more than the person asked for`);
    may.set(what, left - 1);
    if (row?.writer === "person" && (row.order ?? -1) > written.lastIndexOf(text)) {
      faults.push(`"${text}" went over newer words of the person`);
    }
  };

  const handle = (asked: Asked): Response => {
    if (state.ended && asked.path.startsWith("/api/v1/")) return refusal(410, "API_V1_ENDED");
    const first = keys.get(asked.key);
    if (first !== undefined && Date.now() - first.at < DAY) {
      const { body, method, path } = first.asked;
      if (body === asked.body && method === asked.method && path === asked.path) {
        return first.answer.clone();
      }
      state.reused = true;
      return refusal(422, IDEMPOTENCY_KEY_REUSED);
    }
    const refuse = (...why: Parameters<typeof refusal>) => {
      const answer = refusal(...why);
      const isReleased = asked.path.endsWith("/node-operations");
      if (!isReleased) keys.set(asked.key, { answer: answer.clone(), asked, at: Date.now() });
      return answer;
    };
    if (state.closed) return refuse(409, "ISSUE_CLOSED");
    const sent: SentBody = JSON.parse(asked.body);
    const { ops = [] } = sent;
    const text = wordsOf(sent);
    const isCreate = asked.method === "POST" && (ops[0]?.op ?? "create") === "create";
    const id = isCreate
      ? nodeId(rows.size + 1)
      : ((ops[0]?.node ?? asked.path).split("/").at(-1) ?? "");
    const row = rows.get(id);
    const sentAs = row?.kind ?? kindSentIn({ ...asked, body: sent } as never);
    if (!isCreate) {
      if (row === undefined) return refusal(404, "NOT_FOUND");
      const now = String(row.revision);
      const over = [...ops.map(({ revision }) => revision), sent.words_revision];
      const isStrict =
        state.namesRevisions && !isNode(sentAs) && !asked.path.startsWith("/api/v1/");
      if (isStrict && sent.words_revision === undefined) {
        return refuse(428, "PRECONDITION_REQUIRED");
      }
      if (over.some((each) => each !== undefined && each !== now)) {
        if (isStrict) {
          return refuse(409, "PRECONDITION_FAILED", { current: { words_revision: now } });
        }
        const current = isNode(sentAs) ? "current_revision" : "current_words_revision";
        return refuse(409, "NODE_CHANGED", { [current]: now });
      }
    }
    if (row?.text !== text) effect(sentAs, text, row);
    held.add(text);
    rows.set(id, {
      hidden: false,
      kind: sentAs,
      made: row?.made ?? Date.now(),
      order: written.lastIndexOf(text),
      revision: (row?.revision ?? 0) + 1,
      text,
      writer: "person",
    });
    const revision = String(rows.get(id)?.revision);
    const answer = isNode(sentAs)
      ? { nodes: [{ address: `dispatch://${STORED[sentAs]}/${id}`, revision }] }
      : { id, ...(isCreate ? {} : { words_revision: revision }) };
    const stored = Response.json(answer);
    keys.set(asked.key, { answer: stored.clone(), asked, at: Date.now(), id });
    return stored;
  };

  const tree = () => {
    const parent = treeNode({ id: IDS.r1, kind: "requirement", text: "The log keeps its order." });
    return [
      parent,
      ...[...rows].flatMap(([id, row]) =>
        row.hidden
          ? []
          : [
              treeNode(
                {
                  attributes: row.kind === "check" ? { negative_control: "N0" } : {},
                  author: [READER],
                  id,
                  kind: STORED[row.kind],
                  made_at: new Date(row.made).toISOString(),
                  text: row.text,
                  [isNode(row.kind) ? "revision" : "words_revision"]: String(row.revision),
                },
                parent
              ),
            ]
      ),
    ];
  };
  return { handle, held, keys, may, rows, state, tree, written };
}

type Server = ReturnType<typeof serverOf>;
type Nodes = ReturnType<Server["tree"]>;

function keptLine({ by, kind, what }: Start): Line {
  const isEarlier = by !== "this page";
  const key = by === "an earlier page" ? crypto.randomUUID() : newSendKey();
  const asEarlier = <R extends { readonly path: string }>(request: R): R =>
    isEarlier && kind === "post"
      ? { ...request, path: request.path.replace("/api/v2/", "/api/v1/") }
      : request;
  const typed = isEarlier ? {} : { typed: { at: Date.now(), by: "a tab", left: true as const } };
  const negative = kind === "check" ? { negative: "N0" } : {};
  const line: Line = {
    after: null,
    key: "line:kept",
    kind,
    parent: `requirement/${IDS.r1}`,
    text: MINE,
    ...negative,
    ...typed,
  };
  if (what === "new") {
    const under = `dispatch://requirement/${IDS.r1}`;
    const request = createRequest(KEY, line, under, undefined, undefined);
    if (request === undefined) throw new Error("a new line has a request");
    return { ...line, create: { ...negative, key, request: asEarlier(request), text: MINE } };
  }
  const named = { revision: "1" };
  const isNamed = !isEarlier || isNode(kind);
  const stored: StoredNode = { id: ROW, kind: STORED[kind], ...(isNamed ? named : {}) };
  const edited: Line = {
    ...line,
    key: rowLineKey(storedRowId(stored)),
    savedText: OLD,
    stored,
    ...(kind === "check" ? { savedNegative: "N0" } : {}),
  };
  const request = editLineRequest(KEY, stored, edited);
  if (request === undefined) throw new Error("an edit has a request");
  const over = [{ ...negative, text: OLD }];
  return { ...edited, edit: { ...negative, key, over, request: asEarlier(request), text: MINE } };
}

const askedBy = ({ create, edit }: Line): Asked => {
  const { key, request } = create ?? edit ?? {};
  if (key === undefined || request === undefined) throw new Error("the line was not tried");
  return { body: JSON.stringify(request.body), key, method: request.method, path: request.path };
};

function openPage(server: Server, cached?: { readonly at: number; readonly nodes: Nodes }) {
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const queryKey = conversationTreeKey(KEY);
  if (cached !== undefined) client.setQueryData(queryKey, cached.nodes, { updatedAt: cached.at });
  let seenAt = cached?.at ?? 0;
  const reads: (Held<Nodes> & { readonly at: number; readonly nodes: Nodes })[] = [];
  const page: { current: LinesPage } = {
    current: {
      client,
      datePicker: { current: null },
      live: null,
      readAgain: () => void client.invalidateQueries({ queryKey }),
      readAt: cached?.at ?? 0,
      treeNow: { current: assembleTree(cached?.nodes ?? []) },
    },
  };
  const heard: ((event: StorageEvent) => void)[] = [];
  const listen = spyOn(window, "addEventListener").mockImplementation(((
    type: string,
    listener: (event: StorageEvent) => void
  ) => {
    if (type === "storage") heard.push(listener);
  }) as never);
  const lines = treeLineStore(READER.id, KEY);
  listen.mockRestore();
  forgetTreeLineStores();
  const drawn = (tree: AssembledTree) => {
    lines.drop(
      lines
        .snapshot()
        .lines.filter(({ key, stored }) => {
          const isShown = stored !== undefined && tree.rows.has(storedRowId(stored));
          return isShown && key !== page.current.live;
        })
        .map(({ key }) => key)
    );
  };
  const observer = new QueryObserver<Nodes>(client, {
    queryFn: () => {
      const read = { ...Promise.withResolvers<Nodes>(), at: Date.now(), nodes: server.tree() };
      reads.push(read);
      return read.promise;
    },
    queryKey,
  });
  const look = ({ data, dataUpdatedAt }: QueryObserverResult<Nodes>) => {
    if (data === undefined || dataUpdatedAt === page.current.readAt) return;
    const current = assembleTree(data);
    page.current = { ...page.current, readAt: dataUpdatedAt, treeNow: { current } };
    lines.treeRead(dataUpdatedAt);
    drawn(current);
  };
  const draw = () => {
    const ends = [observer.subscribe(look), lines.attach(page)];
    lines.treeRead(page.current.readAt);
    return () => {
      for (const end of ends) end();
    };
  };
  let close = draw();
  const show = (live: string | null) => {
    page.current = { ...page.current, live };
  };
  return {
    close: () => close(),
    comeBack: () => {
      close();
      close = draw();
    },
    hear: () => heard[0]?.(new StorageEvent("storage", { key: keptLinesEntry(READER.id, KEY) })),
    lines,
    query: (): Query | undefined => client.getQueryCache().find({ queryKey }),
    read: async (how: "fail" | "late" | "now" | "refuse") => {
      if (reads.length === 0) void client.refetchQueries({ queryKey });
      await turns();
      const read = reads.shift();
      if (how === "fail") read?.reject(new TypeError("Failed to fetch"));
      else if (how === "refuse")
        read?.reject(new ApiError(403, { code: "FORBIDDEN", error: "No." }));
      else if (read !== undefined) {
        seenAt = how === "late" ? read.at : Date.now();
        read.resolve(how === "late" ? read.nodes : server.tree());
      }
    },
    seenAt: () => seenAt,
    show,
    snapshot: () => page.current,
  };
}

async function walk(start: Start, steps: readonly Step[]) {
  resetTreeLineStores();
  window.localStorage.clear();
  const { age, arrived, beside, by, kind, what } = start;
  const begunAt = Date.now();
  const faults: string[] = [];
  const said: string[] = [];
  const server = serverOf(faults);
  const pending: Pending[] = [];
  const isEdit = what === "edit";
  let isRemoved = false;
  let mine = MINE;
  let troubled = false;

  const allow = (text: string, sentAs: LineKind = kind) =>
    server.may.set(`${sentAs}: ${text}`, (server.may.get(`${sentAs}: ${text}`) ?? 0) + 1);
  allow(MINE);
  allow(BESIDE, "post");
  server.written.push(MINE);
  if (isEdit) {
    server.rows.set(ROW, {
      hidden: false,
      kind,
      made: begunAt - 2 * DAY,
      revision: 1,
      text: OLD,
      writer: "person",
    });
    server.held.add(OLD);
  }

  const kept = keptLine(start);
  const { key } = kept;
  const before = { at: begunAt, nodes: server.tree() };
  if (arrived) server.handle(askedBy(kept));
  const isTwin = beside === "twin";
  const second: Line = isTwin
    ? { ...keptLine(start), key: "line:beside" }
    : {
        after: beside === "after" ? key : null,
        key: "line:beside",
        kind: "post",
        parent: beside === "under" ? key : `requirement/${IDS.r1}`,
        text: BESIDE,
      };
  if (isTwin) allow(MINE);
  window.localStorage.setItem(
    keptLinesEntry(READER.id, KEY),
    JSON.stringify(beside === "none" ? [kept] : [kept, second])
  );
  jest.setSystemTime(begunAt + age);

  const pages: ReturnType<typeof openPage>[] = [];
  const requests: string[] = [];
  const fetched = spyOn(globalThis, "fetch").mockImplementation(((
    path: string,
    { body, headers, method = "GET", signal }: RequestInit = {}
  ) => {
    const sentKey = new Headers(headers).get(IDEMPOTENCY_KEY_HEADER) ?? "";
    const asked = { body: String(body), key: sentKey, method, path };
    const sent: SentBody = JSON.parse(asked.body);
    const text = wordsOf(sent);
    if (isRemoved && text !== BESIDE && !isTwin)
      faults.push("a line went out after the person removed it");
    const names = sent.words_revision !== undefined || sent.ops !== undefined;
    const row = server.rows.get(ROW);
    const isTheirs = row?.writer === "somebody" && ![OLD, text].includes(row.text);
    const seenAt = Math.max(...pages.map((page) => page.seenAt()));
    const readAt = Math.max(...pages.map((page) => page.snapshot().readAt));
    const isSeen = seenAt > (row?.wroteAt ?? 0) || Date.now() - readAt > 2 * 60_000;
    if (isEdit && text !== BESIDE && !names && isTheirs && isSeen) {
      faults.push("an edit that names no revision went out over words that somebody wrote");
    }
    if (text !== BESIDE) {
      const isFirst = sentKey === askedBy(kept).key;
      requests.push(`${path.slice(5, 7)}, ${isFirst ? "first" : "new"} key: ${text}`);
    }
    const answer = Promise.withResolvers<Response>();
    signal?.addEventListener("abort", () => answer.reject(signal.reason), { once: true });
    pending.push({ ...asked, answer });
    return answer.promise;
  }) as never);

  const open = (cached?: { readonly at: number; readonly nodes: Nodes }) => {
    pages.push(openPage(server, cached));
  };
  const here = () => {
    const page = pages.at(-1);
    if (page === undefined) throw new Error("a page is open");
    return page;
  };
  const lineOf = (of = key) =>
    here()
      .lines.snapshot()
      .lines.find((line) => line.key === of);
  const isHolding = () => {
    const line = lineOf();
    return line !== undefined && line.stored === undefined && line.unsure !== true;
  };
  let isDraft = false;
  const closeAll = () => {
    allArrive();
    isDraft ||= !isHolding() && lineOf(second.key)?.create === undefined;
    for (const page of pages.splice(0)) page.close();
    pending.length = 0;
  };
  const rowId = () => (isEdit ? ROW : (server.keys.get(askedBy(kept).key)?.id ?? ""));
  const mayChange = isEdit || by !== "an earlier page";
  const somebody = (text: string) => {
    const row = mayChange ? server.rows.get(rowId()) : undefined;
    if (row === undefined || row.text === text) return;
    troubled = true;
    server.held.add(text);
    Object.assign(row, {
      revision: row.revision + 1,
      text,
      writer: "somebody",
      wroteAt: Date.now(),
    });
  };
  const allArrive = () => {
    for (const asked of pending) asked.arrived ??= server.handle(asked);
  };
  const pass = (ms: number) => {
    allArrive();
    jest.setSystemTime(Date.now() + ms);
  };
  const answerOf = (asked: Pending) => asked.arrived ?? server.handle(asked);
  const lineShown = () => (isRemoved || here().snapshot().readAt === 0 ? undefined : lineOf());
  const writeAnew = (text: string, change: (line: Line) => void) => {
    const line = lineShown();
    if (line === undefined) return;
    troubled = true;
    allow(text, line.stored === undefined ? line.kind : kindStoredAs(line.stored));
    here().show(key);
    change(line);
    here().show(null);
    here().lines.leave(key);
  };
  const end = (how: (asked: Pending) => Response | Error) => {
    const asked = pending.shift();
    if (asked === undefined) return;
    const outcome = how(asked);
    if (outcome instanceof Error) asked.answer.reject(outcome);
    else asked.answer.resolve(outcome);
  };
  const isBeforeTheKey = ({ failed }: Line) => failed === BEFORE_THE_KEY;
  const sendWaiting = () => {
    const { lines, snapshot } = here();
    if (server.state.closed || snapshot().readAt === 0) return;
    for (const line of lines.snapshot().lines) {
      const isLeft = isDraft && line.key === second.key;
      if (refusedByClosing(line) || isBeforeTheKey(line) || isLeft) lines.leave(line.key);
    }
  };
  const lost = new TypeError("Failed to fetch");

  const act: Record<Step, () => unknown> = {
    "another page sends it": () => {
      if (isRemoved || Date.now() - begunAt >= DAY) return;
      const found = faults.length;
      server.handle(askedBy(kept));
      faults.length = found;
    },
    answer: () => end(answerOf),
    "change its kind": () => {
      const line = lineShown();
      if (line === undefined || line.stored !== undefined || isNode(line.kind)) return;
      const next = line.kind === "post" ? "question" : "post";
      allow(line.text, next);
      writeAnew(line.text, () => here().lines.setKind(key, next, line.text));
    },
    "close the issue": () => {
      allArrive();
      server.state.closed = true;
      troubled = true;
    },
    cut: () => end(() => lost),
    "refuse it before the key": () => {
      troubled = true;
      end((asked) => {
        if (asked.arrived !== undefined) return asked.arrived;
        const isNameless = asked.method === "PATCH" && !asked.body.includes("words_revision");
        return server.state.namesRevisions && isNameless
          ? refusedBeforeTheKey(428, "PRECONDITION_REQUIRED")
          : refusedBeforeTheKey();
      });
    },
    "leave the line": () => {
      if (here().snapshot().readAt > 0) here().lines.leave(key);
    },
    day: () => pass(DAY),
    "end the first address": () => {
      server.state.ended = true;
    },
    "fail the read": () => Promise.all(pages.map((page) => page.read("fail"))),
    "have edits name a revision": () => {
      allArrive();
      server.state.namesRevisions = true;
    },
    hear: () => {
      for (const page of pages) page.hear();
    },
    hide: () => {
      const row = mayChange ? server.rows.get(rowId()) : undefined;
      if (row === undefined) return;
      troubled = true;
      row.hidden = !row.hidden;
    },
    hour: () => pass(HOUR),
    "leave the outline and come back": () => {
      for (const page of pages) page.comeBack();
    },
    "load again": () => {
      closeAll();
      open();
    },
    "load again from the cache": () => {
      const { readAt } = here().snapshot();
      const nodes = (here().query()?.state.data ?? before.nodes) as Nodes;
      closeAll();
      open({ at: readAt === 0 ? before.at : readAt, nodes });
    },
    lose: () =>
      end((asked) => {
        const answer = answerOf(asked);
        return answer.status === 410 ? answer : lost;
      }),
    "open a second tab": () => {
      if (pages.length < 2) open();
    },
    "open the issue": () => {
      allArrive();
      server.state.closed = false;
      sendWaiting();
    },
    press: () => {
      const line = lineOf();
      if (line?.unsure !== true || line.stored === undefined) return;
      troubled = true;
      allow(line.text, kindStoredAs(line.stored));
      here().lines.saveAnyway(key);
    },
    "put back": () => somebody(OLD),
    read: () => Promise.all(pages.map((page) => page.read("now"))),
    "read late": () => Promise.all(pages.map((page) => page.read("late"))),
    "refuse the read": () => Promise.all(pages.map((page) => page.read("refuse"))),
    remove: () => {
      if (lineOf() === undefined || (isEdit && lineOf()?.stored !== undefined)) return;
      isRemoved = true;
      here().lines.remove(key);
    },
    "remove in another tab": () => {
      if (beside !== "none" || lineOf() === undefined || lineOf()?.stored !== undefined) return;
      isRemoved = true;
      window.localStorage.removeItem(keptLinesEntry(READER.id, KEY));
    },
    "somebody writes": () => somebody("Somebody's."),
    "somebody writes the same": () => somebody(MINE),
    "take it back": () => {
      if (!isEdit || lineShown()?.stored === undefined) return;
      mine = OLD;
      writeAnew(OLD, () => here().lines.type(key, OLD));
      server.written.push(OLD);
    },
    wait: () => undefined,
    "write on": () => {
      if (lineShown() === undefined) return;
      mine = `Mine, ${server.written.length + 1}.`;
      writeAnew(mine, () => here().lines.type(key, mine));
      server.written.push(mine);
    },
  };
  const run = async (step: Step) => {
    if (faults.length > 0) return;
    said.push(step);
    await act[step]();
    for (let ms = step === "wait" ? 31_000 : 2; ms > 0; ms -= 1_000) {
      jest.advanceTimersByTime(Math.min(ms, 1_000));
      await turns(40);
    }
  };

  try {
    open(before);
    await turns();
    for (const step of steps) await run(step);
    said.push("then everything is answered and read");
    await act["open the issue"]();
    for (const row of server.rows.values()) row.hidden = false;
    for (let round = 0; round < 5; round += 1) {
      for (const step of ["hear", "read", "wait"] as const) await run(step);
      sendWaiting();
      for (let left = 20; left > 0 && pending.length > 0; left -= 1) await run("answer");
      await run("read");
    }
    const line = lineOf();
    const row = server.rows.get(ROW);
    const isStored = server.held.has(mine);
    if (pending.length > 0) faults.push("the line never came to rest");
    if (line === undefined && !isRemoved && !isStored) faults.push("the person's words are gone");
    if (line !== undefined && unsaved(line) && noteOf(line) === undefined) {
      faults.push("words stand unsaved and the line does not say so");
    }
    const { changeMaybeSaved, textChanged } = TREE_WORDS.notes;
    const note = line === undefined ? undefined : noteOf(line);
    const isHeldBack = note === changeMaybeSaved || note === textChanged;
    if (isEdit && row?.text === line?.text && isHeldBack) {
      faults.push("the row holds the words, and the line says that they are not saved");
    }
    const youngTillNow = Date.now() - begunAt < DAY - HOUR;
    const isSmooth = !troubled && !server.state.reused && !isRemoved;
    if (isSmooth && youngTillNow && (line !== undefined || !isStored)) {
      faults.push("nothing stood in the way of the words, and they are not simply stored");
    }
    const stands = [...server.rows.values()].map(({ text }) => text);
    if (beside === "after" || beside === "under") {
      const which = `the line ${beside} the kept one`;
      const isStoredToo = stands.includes(BESIDE);
      const besides = lineOf(second.key);
      const isHeld = !isRemoved && line !== undefined && line.stored === undefined;
      const waits = isHolding() || (beside === "under" && isHeld);
      if (beside === "under" && isStoredToo && isHeld) faults.push(`${which} is stored before it`);
      if (!isStoredToo && besides === undefined) faults.push(`${which} is gone`);
      if (!isStoredToo && !waits && besides !== undefined && noteOf(besides) === undefined) {
        faults.push(`${which} is not stored and does not say so`);
      }
      if (!isStoredToo && isSmooth && youngTillNow) faults.push(`${which} is not simply stored`);
    }
    if (isTwin && !isRemoved) {
      const unstored = here()
        .lines.snapshot()
        .lines.filter(({ stored }) => stored === undefined);
      if (stands.length + unstored.length < 2) faults.push("one of two lines is gone");
    }
    return { fault: faults[0], note, requests, said: said.join("\n"), stands };
  } finally {
    closeAll();
    fetched.mockRestore();
  }
}

const { changeMaybeSaved, firstChangeMaybeSaved, firstMaybeSaved, maybeSaved, textChanged } =
  TREE_WORDS.notes;

const NEW_POST = { age: HOUR, arrived: false, beside: "none", kind: "post", what: "new" } as const;
const EDIT = { ...NEW_POST, what: "edit" } as const;

const firstTries = (kind: LineKind) =>
  (kind === "post" ? ["v1", "v2"] : ["v2"]).map((at) => `${at}, first key: Mine.`);

const CASES: readonly {
  readonly note?: string;
  readonly requests: readonly string[];
  readonly stands: readonly string[];
  readonly start: Start;
  readonly steps: readonly Step[];
  readonly what: string;
}[] = [
  {
    requests: ["v1, first key: Mine.", "v2, first key: Mine."],
    stands: [MINE],
    start: { ...NEW_POST, by: "an earlier page" },
    steps: ["end the first address", "read"],
    what: "a new comment whose first address has ended goes on to the new one under its key",
  },
  {
    note: maybeSaved,
    requests: ["v1, first key: Mine."],
    stands: [],
    start: { ...NEW_POST, by: "an earlier page" },
    steps: ["end the first address", "read", "read", "day", "answer"],
    what: "a new comment whose day passes while its first address answers does not go on",
  },
  {
    requests: ["v1, first key: Mine."],
    stands: [],
    start: { ...NEW_POST, by: "an earlier page" },
    steps: ["end the first address", "read", "read", "remove", "answer"],
    what: "a new comment that the person removes while its first address answers does not go on",
  },
  {
    requests: ["v1, first key: Mine.", "v2, first key: Mine."],
    stands: [MINE],
    start: { ...EDIT, by: "an earlier page with dated keys" },
    steps: ["end the first address", "read"],
    what: "an edit with no revision whose first address has ended goes on to the new one under its key",
  },
  {
    note: textChanged,
    requests: ["v1, first key: Mine."],
    stands: ["Somebody's."],
    start: { ...EDIT, by: "an earlier page with dated keys" },
    steps: ["end the first address", "read", "read", "somebody writes", "read", "answer"],
    what: "an edit with no revision does not go on over words that the page has read meanwhile",
  },
  {
    note: textChanged,
    requests: ["v1, first key: Mine."],
    stands: ["Somebody's."],
    start: { ...EDIT, by: "an earlier page with dated keys" },
    steps: ["end the first address", "read", "read", "somebody writes", "hour", "answer"],
    what: "an edit with no revision does not go on from a read of an hour ago",
  },
  {
    requests: ["v2, new key: Mine."],
    stands: [MINE],
    start: { ...EDIT, by: "an earlier page" },
    steps: ["read"],
    what: "an edit with no revision whose key tells no age goes out once anew over words that nobody changed",
  },
  {
    note: firstChangeMaybeSaved,
    requests: [],
    stands: [OLD],
    start: { ...EDIT, arrived: true, by: "an earlier page" },
    steps: ["write on", "put back"],
    what: "an edit that may have been saved, and over which the person wrote on, says that only the first change may be",
  },
  {
    requests: ["v2, new key: Mine."],
    stands: [MINE, MINE],
    start: { ...NEW_POST, age: DAY + HOUR, arrived: true, by: "this page" },
    steps: ["read", "change its kind", "answer"],
    what: "a comment that may be saved already, and that the person makes a question, is saved as a new row",
  },
  {
    requests: ["v2, new key: Mine."],
    stands: [MINE],
    start: { ...EDIT, arrived: true, by: "an earlier page" },
    steps: ["put back", "read", "read", "press"],
    what: "an edit that may have been saved goes out at a press of Save it",
  },
  {
    note: maybeSaved,
    requests: [],
    stands: [MINE],
    start: { ...NEW_POST, age: DAY + HOUR, arrived: true, by: "an earlier page" },
    steps: ["refuse the read", "refuse the read", "wait"],
    what: "a read that Dispatch refuses is no read for a new comment that waits for one",
  },
  {
    requests: ["v1, first key: Mine."],
    stands: [],
    start: { ...NEW_POST, by: "an earlier page with dated keys" },
    steps: ["end the first address", "remove in another tab", "answer"],
    what: "a new comment that another tab removes while its first address answers does not go on, before this tab hears of it",
  },
  {
    requests: ["v2, first key: Mine.", "v2, first key: Mine."],
    stands: [MINE, BESIDE],
    start: { ...NEW_POST, beside: "after", by: "this page", kind: "question" },
    steps: ["load again", "answer", "wait"],
    what: "a line whose neighbour is stored before the outline is first read waits for that read",
  },
  {
    requests: ["v1, first key: Mine.", "v2, new key: Mine."],
    stands: [MINE],
    start: { ...NEW_POST, by: "an earlier page" },
    steps: ["close the issue", "read", "read", "day", "answer"],
    what: "a new comment whose young key a closed issue refused, and whose refusal comes a day later, is saved once the issue is open",
  },
  {
    requests: ["v2, first key: Mine.", "v2, first key: Mine.", "v2, first key: Mine."],
    stands: [MINE],
    start: { ...NEW_POST, by: "an earlier page", kind: "check" },
    steps: [
      "hear",
      "leave the line",
      "read",
      "open a second tab",
      "read",
      "cut",
      "close the issue",
      "read late",
      "open the issue",
      "wait",
      "answer",
      "answer",
    ],
    what: "a new check that a closed issue refused to one tab, and that another tab's try then stored, is saved and not sent again",
  },
  {
    requests: [],
    stands: [MINE, BESIDE],
    start: { ...NEW_POST, arrived: true, beside: "after", by: "an earlier page" },
    steps: ["remove"],
    what: "the removal of a line sends the line that waited for it",
  },
  ...(["an earlier page", "this page"] as const).flatMap((by) =>
    KINDS.map((kind) => ({
      note: by === "this page" || isNode(kind) ? textChanged : changeMaybeSaved,
      requests: by === "this page" || isNode(kind) ? ["v2, first key: Mine."] : [],
      stands: [OLD],
      start: { ...EDIT, arrived: true, by, kind },
      steps: ["put back", "day", "read"] as const,
      what: `an edit of a ${kind} that ${by} kept for a day, and whose old words somebody put back, is not stored a second time`,
    }))
  ),
  ...KINDS.map((kind) => ({
    note: textChanged,
    requests: ["v2, first key: Mine.", "v2, new key: Mine."],
    stands: [OLD],
    start: { ...EDIT, arrived: true, by: "this page", kind } as const,
    steps: [
      "put back",
      "day",
      "close the issue",
      "read",
      "read",
      "answer",
      "open the issue",
    ] as const,
    what: `an edit of a ${kind} refused by a closed issue while its first try is in doubt goes out again as it was, under a key that holds no refusal, and is not stored a second time`,
  })),
  ...KINDS.map((kind) => ({
    requests: ["v2, first key: Mine.", "v2, first key: Mine."],
    stands: [MINE],
    start: { ...NEW_POST, arrived: true, by: "this page", kind } as const,
    steps: ["refuse it before the key", "leave the line", "answer"] as const,
    what: `a new ${kind} that is stored already, and then refused before Dispatch looks its key up, goes out again under that key`,
  })),
  ...(["post", "question"] as const).flatMap((kind) => [
    {
      requests: [...firstTries(kind), "v2, new key: Mine."],
      stands: [MINE],
      start: { ...EDIT, by: "an earlier page with dated keys", kind } as const,
      steps: [
        "have edits name a revision",
        "end the first address",
        "read",
        "read",
        "answer",
        "answer",
        "read",
      ] as const,
      what: `an edit of a ${kind} that Dispatch refuses because it names no revision goes out once more over words that nobody changed, and names theirs`,
    },
    {
      note: changeMaybeSaved,
      requests: firstTries(kind),
      stands: ["Somebody's."],
      start: { ...EDIT, by: "an earlier page with dated keys", kind } as const,
      steps: [
        "have edits name a revision",
        "end the first address",
        "read",
        "read",
        "somebody writes",
        "answer",
        "answer",
        "read",
      ] as const,
      what: `an edit of a ${kind} that Dispatch refuses because it names no revision does not go out over words that somebody changed`,
    },
    {
      requests: ["v2, first key: Mine.", "v2, new key: Mine."],
      stands: [MINE],
      start: { ...EDIT, by: "this page", kind } as const,
      steps: [
        "have edits name a revision",
        "somebody writes",
        "put back",
        "read",
        "read",
        "answer",
        "read",
      ] as const,
      what: `an edit of a ${kind} refused in the later form because its words changed goes out once more over the old words`,
    },
  ]),
  {
    note: changeMaybeSaved,
    requests: ["v2, first key: Mine."],
    stands: [OLD],
    start: {
      ...EDIT,
      arrived: true,
      by: "an earlier page with dated keys",
      kind: "question",
    },
    steps: [
      "put back",
      "have edits name a revision",
      "read",
      "read",
      "refuse it before the key",
      "read",
    ],
    what: "an edit that was stored and put back, and that Dispatch then refuses because it names no revision, before it looks the key up, may have been saved",
  },
  ...(["post", "question"] as const).map((kind) => ({
    note: firstMaybeSaved,
    requests: [],
    stands: [MINE],
    start: { ...NEW_POST, age: DAY + HOUR, arrived: true, by: "an earlier page", kind } as const,
    steps: ["change its kind", "read", "read"] as const,
    what: `a new ${kind} whose kind is changed while its first try is in doubt is not sent again by itself`,
  })),
];

for (const { note, requests, stands, start, steps, what } of CASES) {
  test(what, async () => {
    jest.useFakeTimers();
    try {
      const walked = await walk(start, steps);
      const { said: _, ...told } = walked;
      expect<unknown>(told).toEqual({ fault: undefined, note, requests, stands });
    } finally {
      jest.useRealTimers();
    }
  });
}

const WALKS = Number(process.env.KEPT_WALKS ?? 100);
const FIRST_SEED = Number(process.env.KEPT_WALK_SEED ?? 1);
const AGES = [HOUR, DAY - 5 * 60_000, DAY + HOUR] as const;
const BESIDES = ["none", "under", "after", "twin"] as const;
const FIRST: readonly (readonly Step[])[] = [
  [],
  ["put back"],
  ["put back", "day", "close the issue", "read", "read", "answer", "load again"],
  ["put back", "day", "read", "read", "answer", "read", "load again"],
];

let forms = 0;
for (const kind of KINDS) {
  for (const what of ["new", "edit"] as const) {
    for (const by of ["an earlier page", "an earlier page with dated keys", "this page"] as const) {
      const form = forms++;
      test(`whatever happens after ${by} kept ${what === "new" ? "a new" : "an edit of a"} ${kind} without an answer, its words are stored once or stay, and go over nobody's`, async () => {
        jest.useFakeTimers();
        try {
          const shortest = new Map<string, string>();
          for (let seed = FIRST_SEED; seed < FIRST_SEED + WALKS; seed += 1) {
            const roll = dice((seed + form * 100_000) * 7_919);
            const start: Start = {
              age: AGES[roll(AGES.length)] as number,
              arrived: roll(2) === 0,
              beside: what === "new" ? (BESIDES[roll(BESIDES.length)] ?? "none") : "none",
              by,
              kind,
              what,
            };
            const length = 3 + roll(12);
            const steps = [
              ...(FIRST[roll(FIRST.length)] ?? []),
              ...Array.from({ length }, () => STEPS[roll(STEPS.length)] as Step),
            ];
            const { fault, said } = await walk(start, steps);
            if (fault === undefined) continue;
            const how = `${JSON.stringify(start)}\n${said}`;
            const held = shortest.get(fault);
            if (held === undefined || how.length < held.length) shortest.set(fault, how);
          }
          expect([...shortest].map((each) => each.join("\n")).join("\n\n")).toBe("");
        } finally {
          jest.useRealTimers();
        }
      });
    }
  }
}
