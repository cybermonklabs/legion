import { afterEach, expect, jest, spyOn, test } from "bun:test";
import {
  IDEMPOTENCY_KEY_COMMITTED,
  IDEMPOTENCY_KEY_TTL_MS,
} from "@legion/contracts/dispatch-api-constants";
import { IDEMPOTENCY_KEY_REUSED } from "@legion/contracts/dispatch-api-limits";
import { QueryClient, QueryObserver } from "@tanstack/react-query";

import { ApiError, api, type WriteRequest } from "../../api/client";
import { SendStoppedError } from "../writes/keyed-write";
import { assembleTree } from "./assemble";
import { conversationTreeKey } from "./conversation-tree-key";
import { keptLinesEntry } from "./kept-lines";
import { IDS, KEY, nodeId, READER, treeNode } from "./tree-fixtures";
import {
  forgetTreeLineStores,
  type LinesPage,
  RETRY_MS,
  resetTreeLineStores,
  treeLineStore,
} from "./tree-line-store";
import {
  type Line,
  type LineKind,
  noteOf,
  rowLine,
  type StoredNode,
  storedRowId,
} from "./tree-lines";
import { WATCHER_MARGIN_MS, WATCHER_SETTLE_MS, WATCHER_SPREAD_MS } from "./tree-tab-life";
import { TREE_WORDS } from "./tree-words";

const STORED = {
  check: "check",
  post: "comment",
  question: "ask",
  requirement: "requirement",
} as const satisfies Record<LineKind, StoredNode["kind"]>;
const KINDS = Object.keys(STORED) as LineKind[];
const FIRST_ROW = nodeId(0);

const isNodeKind = (kind: LineKind) => kind === "check" || kind === "requirement";

type Outcome = "answer" | "committed" | "cut" | "key taken" | "lose" | "stored elsewhere";

interface Op {
  readonly node?: string;
  readonly op: string;
  readonly revision?: string;
  readonly text?: string;
}

interface SentBody {
  readonly body?: string;
  readonly ops?: readonly Op[];
  readonly question?: string;
  readonly words_revision?: string;
}

interface Flight {
  readonly key: string;
  readonly request: WriteRequest;
  readonly settle: {
    readonly reject: (error: Error) => void;
    readonly resolve: (answer: unknown) => void;
  };
}

interface Effect {
  readonly key: string;
  readonly revision: number;
  readonly target: string;
  readonly words: string;
}

interface Sent {
  readonly body: string;
  readonly key: string;
  readonly target: string;
}

afterEach(() => {
  resetTreeLineStores();
  window.localStorage.clear();
});

const keyReused = () =>
  new ApiError(422, { code: IDEMPOTENCY_KEY_REUSED, error: "the key is another request's" });

async function turns(): Promise<void> {
  for (let turn = 0; turn < 12; turn += 1) await Promise.resolve();
}

async function pass(ms: number): Promise<void> {
  for (let left = ms; left > 0; left -= 500) {
    jest.advanceTimersByTime(Math.min(500, left));
    await turns();
  }
}

function heardBy<Made>(make: () => Made): { readonly hear: () => void; readonly made: Made } {
  const heard: ((event: StorageEvent) => void)[] = [];
  const listen = spyOn(window, "addEventListener").mockImplementation(((
    type: string,
    listener: (event: StorageEvent) => void
  ) => {
    if (type === "storage") heard.push(listener);
  }) as never);
  const made = make();
  listen.mockRestore();
  const event = () => new StorageEvent("storage", { key: keptLinesEntry("alice", KEY) });
  return { hear: () => heard[0]?.(event()), made };
}

function wordsOf({ body, ops = [], question }: SentBody): string {
  return body ?? question ?? ops.find((op) => op.text !== undefined)?.text ?? "";
}

function dispatchOf(kind: LineKind) {
  const isNode = isNodeKind(kind);
  const parent = treeNode({ id: IDS.r1, kind: "requirement", text: "The log keeps its order." });
  const rows = new Map([[FIRST_ROW, { at: Date.now(), revision: 1, text: "Stored" }]]);
  const kept = new Map<
    string,
    { readonly answer: unknown; readonly at: number; readonly body: string }
  >();
  const effects: Effect[] = [];
  const sent: Sent[] = [];
  const flights: Flight[] = [];

  const targetOf = (request: WriteRequest): string => {
    const { ops = [] } = request.body as SentBody;
    if (request.method.toUpperCase() === "POST" && (ops[0]?.op ?? "create") === "create") {
      return "new";
    }
    const node = ops[0]?.node?.split("/").pop();
    return node ?? /\/([^/]+)$/u.exec(request.path)?.[1] ?? "";
  };

  const send = spyOn(api, "send").mockImplementation(((
    request: WriteRequest,
    { key }: { readonly key: string }
  ) => {
    const settle = Promise.withResolvers<unknown>();
    sent.push({ body: JSON.stringify(request.body), key, target: targetOf(request) });
    flights.push({ key, request, settle });
    return settle.promise;
  }) as never);

  const apply = ({ key, request }: Flight): unknown => {
    const body = JSON.stringify(request.body);
    const held = kept.get(key);
    if (held !== undefined && Date.now() - held.at < IDEMPOTENCY_KEY_TTL_MS) {
      if (held.body !== body) throw keyReused();
      return held.answer;
    }
    const target = targetOf(request);
    const id = target === "new" ? nodeId(rows.size) : target;
    const row = rows.get(id);
    const { ops = [], words_revision } = request.body as SentBody;
    const madeOver = [
      ...ops.map(({ revision }) => revision),
      ...(words_revision === undefined ? [] : [words_revision]),
    ];
    if (target !== "new" && madeOver.some((each) => each !== String(row?.revision))) {
      throw new ApiError(409, {
        code: "NODE_CHANGED",
        [isNode ? "current_revision" : "current_words_revision"]: String(row?.revision),
        error: "It changed.",
      } as never);
    }
    const words = wordsOf(request.body as SentBody);
    const revision = (row?.revision ?? 0) + 1;
    rows.set(id, { at: row?.at ?? Date.now(), revision, text: words });
    effects.push({ key, revision, target: id, words });
    const address = `dispatch://${STORED[kind]}/${id}`;
    const answer = isNode
      ? { nodes: [{ address, revision: String(revision) }] }
      : { id, ...(target === "new" ? {} : { words_revision: String(revision) }) };
    kept.set(key, { answer, at: Date.now(), body });
    return answer;
  };

  const settle = async (outcome: Outcome) => {
    const flight = flights.shift();
    if (flight === undefined) throw new Error("no request waits for an answer");
    if (outcome === "cut") flight.settle.reject(new SendStoppedError());
    else if (outcome === "key taken") flight.settle.reject(keyReused());
    else {
      try {
        const answer = apply(flight);
        if (outcome === "lose") flight.settle.reject(new SendStoppedError());
        else if (outcome === "stored elsewhere") flight.settle.reject(keyReused());
        else if (outcome === "committed") {
          flight.settle.reject(
            new ApiError(409, {
              code: IDEMPOTENCY_KEY_COMMITTED,
              error: "the first request was saved",
            } as never)
          );
        } else flight.settle.resolve(answer);
      } catch (error) {
        flight.settle.reject(error as Error);
      }
    }
    await turns();
  };

  const tree = () =>
    assembleTree([
      parent,
      ...[...rows].map(([id, { at, revision, text }]) =>
        treeNode(
          {
            author: [READER],
            made_at: new Date(at).toISOString(),
            attributes: kind === "check" ? { negative_control: "N0" } : {},
            id,
            kind: STORED[kind],
            text,
            [isNode ? "revision" : "words_revision"]: String(revision),
          },
          parent
        )
      ),
    ]);

  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const treeKey = conversationTreeKey(KEY);
  const watched = new QueryObserver(client, {
    queryFn: () => Promise.resolve(rows.size),
    queryKey: treeKey,
  }).subscribe(() => undefined);

  const savedRow = storedRowId({ id: FIRST_ROW, kind: STORED[kind] });
  const begun: Line = {
    after: null,
    key: "line:begun",
    kind,
    parent: `requirement/${IDS.r1}`,
    text: "",
    ...(kind === "check" ? { negative: "N0" } : {}),
  };

  const openTab = () => {
    const page: { current: LinesPage } = {
      current: {
        client,
        datePicker: { current: null },
        live: null,
        readAgain: () => undefined,
        readAt: 1,
        treeNow: { current: tree() },
      },
    };
    const { hear, made: lines } = heardBy(() => treeLineStore("alice", KEY));
    forgetTreeLineStores();
    const close = lines.attach(page);
    const show = (live: string | null) => {
      page.current = { ...page.current, live };
    };
    const lineOf = (key: string) => lines.snapshot().lines.find((line) => line.key === key);
    return {
      close,
      hear,
      leave: () => lines.leave(begun.key),
      lines,
      notes: () =>
        lines
          .snapshot()
          .lines.flatMap((line) => (noteOf(line) === undefined ? [] : [[line.text, noteOf(line)]])),
      read: async () => {
        await client.refetchQueries({ queryKey: treeKey });
        await pass(1);
        const answeredAt = client.getQueryState(treeKey)?.dataUpdatedAt ?? 0;
        const readAt = Math.max(page.current.readAt + 1, answeredAt);
        page.current = { ...page.current, readAt, treeNow: { current: tree() } };
        lines.treeRead(readAt);
        const isDrawn = ({ key, stored }: Line) =>
          stored !== undefined && key !== page.current.live && rows.has(stored.id);
        lines.drop(
          lines
            .snapshot()
            .lines.filter(isDrawn)
            .map((line) => line.key)
        );
        await turns();
      },
      write: (isNew: boolean, words: string) => {
        const drawn = page.current.treeNow.current.rows.get(savedRow);
        const line = isNew ? begun : drawn === undefined ? undefined : rowLine(drawn);
        if (line === undefined) throw new Error("the tree draws no row to write over");
        if (lineOf(line.key) === undefined) lines.open(line);
        show(line.key);
        lines.type(line.key, words);
        show(null);
        lines.leave(line.key);
      },
    };
  };

  const settleAll = async (tabs: readonly { readonly read: () => Promise<void> }[]) => {
    for (let round = 0; round < 4; round += 1) {
      while (flights.length > 0) await settle("answer");
      await pass(31_000);
      while (flights.length > 0) await settle("answer");
      for (const tab of tabs) await tab.read();
    }
  };

  const end = () => {
    watched();
    send.mockRestore();
  };

  const changeBySomeone = (text: string) => {
    const row = rows.get(FIRST_ROW);
    if (row !== undefined) rows.set(FIRST_ROW, { ...row, revision: row.revision + 1, text });
  };

  return { changeBySomeone, effects, end, flights, openTab, sent, settle, settleAll };
}

function writtenOnce(effects: readonly Effect[], sent: readonly Sent[]): readonly string[] {
  const faults: string[] = [];
  const keysOf = new Map<string, Set<string>>();
  for (const { body, key, target } of sent) {
    const each = `${target} ${body}`;
    keysOf.set(each, new Set([...(keysOf.get(each) ?? []), key]));
  }
  for (const [each, keys] of keysOf) {
    if (keys.size > 1) faults.push(`${each} went out under ${keys.size} keys`);
  }
  const stored = effects.map(({ target, words }) => `${target === "new" ? "" : target} ${words}`);
  for (const each of new Set(stored)) {
    const times = stored.filter((one) => one === each).length;
    if (times > 1) faults.push(`${each} was stored ${times} times`);
  }
  return faults;
}

const SHAPES = KINDS.flatMap((kind) =>
  [true, false].map((isNew) => ({ isNew, kind, shape: `${isNew ? "new" : "saved"} ${kind}` }))
);

for (const { isNew, kind, shape } of SHAPES) {
  test(`a ${shape} whose answer is lost goes out again at the retry with its first key and words, and Dispatch stores it once`, async () => {
    jest.useFakeTimers();
    const dispatch = dispatchOf(kind);
    try {
      const tab = dispatch.openTab();
      tab.write(isNew, "Written once.");
      expect(dispatch.flights).toHaveLength(1);
      await dispatch.settle("lose");
      await pass((RETRY_MS[0] ?? 0) + 500);
      expect(dispatch.flights).toHaveLength(1);
      await dispatch.settle("answer");
      await dispatch.settleAll([tab]);
      expect(dispatch.sent.length).toBeGreaterThanOrEqual(2);
      expect(writtenOnce(dispatch.effects, dispatch.sent)).toEqual([]);
      expect(dispatch.effects.map(({ words }) => words)).toEqual(["Written once."]);
    } finally {
      dispatch.end();
      jest.useRealTimers();
    }
  });

  test(`a ${shape} that got no answer goes out again with its first key and words, and Dispatch stores it once`, async () => {
    jest.useFakeTimers();
    const dispatch = dispatchOf(kind);
    try {
      const tab = dispatch.openTab();
      tab.write(isNew, "Written once.");
      await dispatch.settle("cut");
      await pass((RETRY_MS[0] ?? 0) + 500);
      expect(dispatch.flights).toHaveLength(1);
      await dispatch.settle("lose");
      await pass((RETRY_MS[1] ?? 0) + 500);
      await dispatch.settleAll([tab]);
      expect(dispatch.sent.length).toBeGreaterThanOrEqual(3);
      expect(writtenOnce(dispatch.effects, dispatch.sent)).toEqual([]);
      expect(dispatch.effects.map(({ words }) => words)).toEqual(["Written once."]);
    } finally {
      dispatch.end();
      jest.useRealTimers();
    }
  });

  test(`a ${shape} whose key Dispatch holds as stored without its answer is taken from the next read and not sent under a new key`, async () => {
    jest.useFakeTimers();
    const dispatch = dispatchOf(kind);
    try {
      const tab = dispatch.openTab();
      tab.write(isNew, "Written once.");
      await dispatch.settle("committed");
      await tab.read();
      await dispatch.settleAll([tab]);
      expect(writtenOnce(dispatch.effects, dispatch.sent)).toEqual([]);
      expect(dispatch.effects.map(({ words }) => words)).toEqual(["Written once."]);
    } finally {
      dispatch.end();
      jest.useRealTimers();
    }
  });

  test(`a ${shape} whose answer is lost and whose page is loaded again goes out with its first key and words, or not at all`, async () => {
    jest.useFakeTimers();
    const dispatch = dispatchOf(kind);
    try {
      const first = dispatch.openTab();
      first.write(isNew, "Written once.");
      await dispatch.settle("lose");
      first.close();
      const again = dispatch.openTab();
      await again.read();
      await dispatch.settleAll([again]);
      expect(writtenOnce(dispatch.effects, dispatch.sent)).toEqual([]);
      expect(dispatch.effects.map(({ words }) => words)).toEqual(["Written once."]);
    } finally {
      dispatch.end();
      jest.useRealTimers();
    }
  });

  test(`a ${shape} changed again and left with Enter while its first answer is lost stores each of its words once`, async () => {
    jest.useFakeTimers();
    const dispatch = dispatchOf(kind);
    try {
      const tab = dispatch.openTab();
      tab.write(isNew, "Written once.");
      await dispatch.settle("lose");
      tab.write(isNew, "Written twice.");
      await dispatch.settleAll([tab]);
      expect(writtenOnce(dispatch.effects, dispatch.sent)).toEqual([]);
      expect(dispatch.effects.at(-1)?.words).toBe("Written twice.");
    } finally {
      dispatch.end();
      jest.useRealTimers();
    }
  });
}

for (const kind of KINDS) {
  test(`a saved ${kind} whose answer is lost is not sent again once a fresh read shows its words stored`, async () => {
    jest.useFakeTimers();
    const dispatch = dispatchOf(kind);
    try {
      const tab = dispatch.openTab();
      tab.write(false, "Written once.");
      await dispatch.settle("lose");
      await tab.read();
      await pass(31_000);
      expect(dispatch.flights).toHaveLength(0);
      expect(dispatch.sent).toHaveLength(1);
      expect(dispatch.effects.map(({ words }) => words)).toEqual(["Written once."]);
    } finally {
      dispatch.end();
      jest.useRealTimers();
    }
  });
}

for (const kind of KINDS) {
  test(`a saved ${kind} whose change an earlier address stored under its key is taken from the next read, with no note and no second request`, async () => {
    jest.useFakeTimers();
    const dispatch = dispatchOf(kind);
    try {
      const tab = dispatch.openTab();
      tab.write(false, "Written once.");
      await dispatch.settle("stored elsewhere");
      expect(tab.notes()).toEqual([]);
      await pass(31_000);
      await dispatch.settleAll([tab]);
      expect(dispatch.sent).toHaveLength(1);
      expect(dispatch.effects.map(({ words }) => words)).toEqual(["Written once."]);
      expect(tab.notes()).toEqual([]);
    } finally {
      dispatch.end();
      jest.useRealTimers();
    }
  });

  test(`a saved ${kind} whose key is taken while the tree still has the words from before is not sent again: it keeps its words and says that they may be saved`, async () => {
    jest.useFakeTimers();
    const dispatch = dispatchOf(kind);
    try {
      const tab = dispatch.openTab();
      tab.write(false, "Written once.");
      await dispatch.settle("key taken");
      await pass(31_000);
      expect(dispatch.flights).toHaveLength(0);
      await dispatch.settleAll([tab]);
      expect(dispatch.sent).toHaveLength(1);
      expect(dispatch.effects).toEqual([]);
      expect(tab.notes()).toEqual([["Written once.", TREE_WORDS.notes.changeMaybeSaved]]);
    } finally {
      dispatch.end();
      jest.useRealTimers();
    }
  });

  const keptBy = (earlier: boolean, change: (line: Line) => Line = (line) => line) => {
    const entry = keptLinesEntry("alice", KEY);
    const [line] = JSON.parse(window.localStorage.getItem(entry) ?? "[]") as [Line];
    const { create, edit, typed, ...words } = line;
    const tried = create ?? edit;
    if (tried === undefined) throw new Error("the line was not tried");
    const key = earlier ? crypto.randomUUID() : tried.key;
    const { words_revision: _, ...unnamed } = tried.request.body as SentBody;
    const frozen = earlier
      ? { ...tried, key, request: { ...tried.request, body: unnamed } }
      : tried;
    const kept = {
      ...words,
      [create === undefined ? "edit" : "create"]: frozen,
      ...(earlier ? {} : { typed }),
      ...(earlier && !isNodeKind(kind) && line.stored !== undefined
        ? { stored: { id: line.stored.id, kind: line.stored.kind } }
        : {}),
    };
    window.localStorage.setItem(entry, JSON.stringify([change(kept)]));
    return key;
  };

  for (const [whose, earlier] of [
    ["a page of today", false],
    ["an earlier page", true],
  ] as const) {
    for (const [what, outcome, others, effects] of [
      ["that arrived is taken from the read and not sent again", "lose", undefined, 1],
      ["that never arrived goes out once more", "cut", undefined, 1],
      [
        "that arrived is not written over the words that someone stored after it",
        "lose",
        "Someone's.",
        1,
      ],
      [
        "that never arrived is not written over the words that someone stored meanwhile",
        "cut",
        "Someone's.",
        0,
      ],
    ] as const) {
      test(`a saved ${kind} whose change ${whose} kept for a day ${what}`, async () => {
        jest.useFakeTimers();
        const dispatch = dispatchOf(kind);
        try {
          const tab = dispatch.openTab();
          tab.write(false, "Written once.");
          await dispatch.settle(outcome);
          tab.close();
          keptBy(earlier);
          if (others !== undefined) dispatch.changeBySomeone(others);
          jest.setSystemTime(Date.now() + IDEMPOTENCY_KEY_TTL_MS);
          const again = dispatch.openTab();
          await dispatch.settleAll([again]);
          expect(dispatch.effects.map(({ words }) => words)).toEqual(
            Array.from({ length: effects }, () => "Written once.")
          );
          if (outcome === "lose" && others === undefined) expect(dispatch.sent).toHaveLength(1);
          const { changeMaybeSaved, textChanged } = TREE_WORDS.notes;
          const note = earlier && !isNodeKind(kind) ? changeMaybeSaved : textChanged;
          expect(again.notes()).toEqual(others === undefined ? [] : [["Written once.", note]]);
        } finally {
          dispatch.end();
          jest.useRealTimers();
        }
      });
    }
  }

  test(`a new ${kind} that a page of today kept for a day after its answer was lost is not sent again: it keeps its words and says that they may be saved`, async () => {
    jest.useFakeTimers();
    const dispatch = dispatchOf(kind);
    try {
      const tab = dispatch.openTab();
      tab.write(true, "Written once.");
      await dispatch.settle("lose");
      tab.close();
      jest.setSystemTime(Date.now() + IDEMPOTENCY_KEY_TTL_MS);
      const again = dispatch.openTab();
      await dispatch.settleAll([again]);
      expect(dispatch.sent).toHaveLength(1);
      expect(again.notes()).toEqual([["Written once.", TREE_WORDS.notes.maybeSaved]]);
    } finally {
      dispatch.end();
      jest.useRealTimers();
    }
  });

  for (const [when, leftAgain] of [
    ["", false],
    [" and left again an hour ago", true],
  ] as const) {
    test(`a new ${kind} that an earlier page kept for a day after its answer was lost${when} is not sent again: its key tells no age, and the row with its words does`, async () => {
      jest.useFakeTimers();
      const dispatch = dispatchOf(kind);
      try {
        const tab = dispatch.openTab();
        tab.write(true, "Written once.");
        await dispatch.settle("lose");
        tab.close();
        jest.setSystemTime(Date.now() + IDEMPOTENCY_KEY_TTL_MS);
        const typed = leftAgain
          ? { at: Date.now() - 3_600_000, by: "tab:earlier", left: true as const }
          : undefined;
        keptBy(true, (line) => ({ ...line, typed }));
        const again = dispatch.openTab();
        await dispatch.settleAll([again]);
        expect(dispatch.sent).toHaveLength(1);
        expect(dispatch.effects.map(({ words }) => words)).toEqual(["Written once."]);
        expect(again.notes()).toEqual([["Written once.", TREE_WORDS.notes.maybeSaved]]);
      } finally {
        dispatch.end();
        jest.useRealTimers();
      }
    });
  }

  test(`a new ${kind} that an earlier page kept an hour after its answer was lost goes out under its key and is stored once, without a doubt`, async () => {
    jest.useFakeTimers();
    const dispatch = dispatchOf(kind);
    try {
      const tab = dispatch.openTab();
      tab.write(true, "Written once.");
      tab.close();
      const key = keptBy(true);
      const [flight] = dispatch.flights;
      if (flight !== undefined) dispatch.flights[0] = { ...flight, key };
      await dispatch.settle("lose");
      jest.setSystemTime(Date.now() + 3_600_000);
      const again = dispatch.openTab();
      await dispatch.settleAll([again]);
      expect(dispatch.sent.slice(1).map((each) => each.key)).toEqual([key]);
      expect(dispatch.effects.map(({ words }) => words)).toEqual(["Written once."]);
      expect(again.notes()).toEqual([]);
    } finally {
      dispatch.end();
      jest.useRealTimers();
    }
  });

  test(`a new ${kind} that an earlier page kept is not sent again where the oldest of two rows with its words is a day old`, async () => {
    jest.useFakeTimers();
    const dispatch = dispatchOf(kind);
    try {
      const tab = dispatch.openTab();
      tab.write(true, "Written once.");
      await dispatch.settle("lose");
      tab.close();
      keptBy(true);
      const sameWords = window.localStorage.getItem(keptLinesEntry("alice", KEY));
      window.localStorage.clear();
      jest.setSystemTime(Date.now() + IDEMPOTENCY_KEY_TTL_MS);
      const other = dispatch.openTab();
      other.write(true, "Written once.");
      await dispatch.settleAll([other]);
      other.close();
      expect(dispatch.effects).toHaveLength(2);
      window.localStorage.setItem(keptLinesEntry("alice", KEY), sameWords ?? "");
      const again = dispatch.openTab();
      await dispatch.settleAll([again]);
      expect(dispatch.effects).toHaveLength(2);
      expect(again.notes()).toEqual([["Written once.", TREE_WORDS.notes.maybeSaved]]);
    } finally {
      dispatch.end();
      jest.useRealTimers();
    }
  });

  test(`a new ${kind} that an earlier page kept and that never arrived goes out once, after the page has read that no row has its words`, async () => {
    jest.useFakeTimers();
    const dispatch = dispatchOf(kind);
    try {
      const tab = dispatch.openTab();
      tab.write(true, "Written once.");
      await dispatch.settle("cut");
      tab.close();
      const key = keptBy(true);
      const again = dispatch.openTab();
      await turns();
      expect(dispatch.flights).toHaveLength(0);
      await dispatch.settleAll([again]);
      expect(dispatch.sent.slice(1).map((each) => each.key)).toEqual([key]);
      expect(dispatch.effects.map(({ words }) => words)).toEqual(["Written once."]);
      expect(again.notes()).toEqual([]);
    } finally {
      dispatch.end();
      jest.useRealTimers();
    }
  });

  test(`a new ${kind} that an earlier address stored under its key keeps its words and says that they may be saved, and no tab sends them again`, async () => {
    jest.useFakeTimers();
    const dispatch = dispatchOf(kind);
    try {
      const tab = dispatch.openTab();
      tab.write(true, "Written once.");
      await dispatch.settle("stored elsewhere");
      await dispatch.settleAll([tab]);
      tab.leave();
      tab.close();
      const again = dispatch.openTab();
      await dispatch.settleAll([again]);
      expect(dispatch.sent).toHaveLength(1);
      expect(dispatch.effects.map(({ words }) => words)).toEqual(["Written once."]);
      for (const each of [tab, again]) {
        expect(each.notes()).toEqual([["Written once.", TREE_WORDS.notes.maybeSaved]]);
      }
      const inStore = window.localStorage.getItem(keptLinesEntry("alice", KEY)) ?? "[]";
      expect(
        (JSON.parse(inStore) as Line[]).map(({ failed }) => failed),
        "the words by which a tab of an earlier build knows that the line is not to go again"
      ).toEqual([
        "Your first words are saved as another row; what stands here and under it is not.",
      ]);
    } finally {
      dispatch.end();
      jest.useRealTimers();
    }
  });

  test(`a saved ${kind} changed in a second tab while the first tab's change waits for its answer goes out from either tab under one key per change, and Dispatch stores each change once`, async () => {
    jest.useFakeTimers();
    const dispatch = dispatchOf(kind);
    try {
      const a = dispatch.openTab();
      const b = dispatch.openTab();
      a.write(false, "Written in A.");
      b.hear();
      b.write(false, "Written in B.");
      expect(dispatch.flights).toHaveLength(2);
      await dispatch.settle("answer");
      await dispatch.settle("cut");
      a.hear();
      await a.read();
      await pass(WATCHER_MARGIN_MS + WATCHER_SPREAD_MS + WATCHER_SETTLE_MS);
      const sentAgain = dispatch.sent.length;
      await dispatch.settleAll([a, b]);
      expect(sentAgain).toBeGreaterThanOrEqual(3);
      expect(writtenOnce(dispatch.effects, dispatch.sent)).toEqual([]);
      expect(dispatch.effects.map(({ words }) => words)).toEqual([
        "Written in A.",
        "Written in B.",
      ]);
    } finally {
      dispatch.end();
      jest.useRealTimers();
    }
  });
}
