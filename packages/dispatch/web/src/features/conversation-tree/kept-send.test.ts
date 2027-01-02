import { expect, test } from "bun:test";
import { IDEMPOTENCY_KEY_TTL_MS } from "@legion/contracts/dispatch-api-constants";

import { keyMintedAt } from "../../lib/send-key";
import { assembleTree } from "./assemble";
import type { ConversationNode } from "./conversation-wire";
import { type KeptState, keptSend } from "./kept-send";
import { AGENT, IDS, KEY, nodeId, READER, treeNode } from "./tree-fixtures";
import {
  createRequest,
  editRequest,
  type FrozenEdit,
  type FrozenWrite,
  type Line,
} from "./tree-lines";

const NOW = Date.parse("2027-01-02T12:00:00Z");
const HOUR = 3_600_000;
const DAY = IDEMPOTENCY_KEY_TTL_MS;
const ROW = nodeId(0);
const STORED = { id: ROW, kind: "comment" } as const;

function keyOf(at: number): string {
  const time = at.toString(16).padStart(12, "0");
  return `${time.slice(0, 8)}-${time.slice(8)}-7000-8000-000000000000`;
}

const KEYS = {
  "a day old": keyOf(NOW - DAY),
  "five minutes before its day ends": keyOf(NOW - DAY + 5 * 60_000),
  "an hour old": keyOf(NOW - HOUR),
  "made by a clock that was ahead": keyOf(NOW + HOUR),
  "of no known age": "3f0e4c1a-5f0b-4b7e-9d53-0c8f6b0a1d2e",
} as const;

const parent = treeNode({ id: IDS.r1, kind: "requirement", text: "The log keeps its order." });

type Rows = readonly Partial<ConversationNode>[];

const treeOf = (rows: Rows) =>
  assembleTree([
    parent,
    ...rows.map((row, at) =>
      treeNode({ author: [READER], id: nodeId(at), kind: "comment", text: "Mine.", ...row }, parent)
    ),
  ]);

const LINE: Line = {
  after: null,
  key: "line:kept",
  kind: "post",
  parent: `requirement/${IDS.r1}`,
  text: "Mine.",
};

const stateOf = (line: Line | undefined, more: Partial<KeptState>): KeptState => ({
  isReadSince: true,
  line,
  login: READER.id,
  now: NOW,
  readAt: 1,
  replaced: [],
  tree: treeOf([]),
  ...more,
});

function said(asked: FrozenWrite, state: KeptState): string {
  const sending = keptSend(asked, state);
  if ("held" in sending) return sending.held;
  const { key, request } = sending.go;
  if (key === asked.key) return "goes";
  expect(keyMintedAt(key)).toBeDefined();
  return `goes anew over ${String(Reflect.get(Object(request.body), "words_revision"))}`;
}

const ROWS = {
  "no row": [],
  "somebody's words": [{ text: "Somebody's.", words_revision: "2" }],
  "the new words": [{ words_revision: "2" }],
  "the old words, counted 0": [{ text: "Old.", words_revision: "0" }],
  "the old words, counted 1": [{ text: "Old.", words_revision: "1" }],
  "the old words, counted 3": [{ text: "Old.", words_revision: "3" }],
  "the old words, not counted": [{ text: "Old." }],
} as const;

function editsSaid(edit: Omit<FrozenEdit, "over" | "text">, isReadSince: boolean) {
  const asked: FrozenEdit = { ...edit, over: [{ text: "Old." }], text: "Mine." };
  const line: Line = { ...LINE, edit: asked, savedText: "Old.", stored: STORED };
  return Object.fromEntries(
    Object.entries(ROWS).map(([row, rows]) => [
      row,
      said(asked, stateOf(line, { isReadSince, tree: treeOf(rows) })),
    ])
  );
}

const everywhere = (what: string, but: Readonly<Record<string, string>> = {}) => ({
  ...Object.fromEntries(Object.keys(ROWS).map((row) => [row, what])),
  ...but,
});

const unnamed = editRequest(STORED, "Mine.");
const named = editRequest({ ...STORED, revision: "1" }, "Mine.");
if (unnamed === undefined || named === undefined) throw new Error("an edit has a request");
const SAVED = { "the new words": "saved" };

test("an edit that names a revision goes out under its own key at any age, unless a read shows its words", () => {
  for (const key of Object.values(KEYS)) {
    expect(editsSaid({ key, request: named }, false)).toEqual(everywhere("goes"));
    expect(editsSaid({ key, request: named }, true)).toEqual(everywhere("goes", SAVED));
  }
});

test("an edit that names no revision waits for a read; under a key known to be young it goes over the old words alone, and under any other key once, anew, over old words that nobody wrote over", () => {
  for (const [age, key] of Object.entries(KEYS)) {
    expect(editsSaid({ key, request: unnamed }, false)).toEqual(everywhere("unread"));
    expect(editsSaid({ key, request: unnamed }, true)).toEqual(
      age === "an hour old"
        ? everywhere("changed", {
            ...SAVED,
            "the old words, counted 0": "goes",
            "the old words, counted 1": "goes",
            "the old words, counted 3": "goes",
            "the old words, not counted": "goes",
          })
        : everywhere("maybeSaved", {
            ...SAVED,
            "the old words, counted 0": "goes anew over 0",
            "the old words, counted 1": "goes anew over 1",
          })
    );
  }
});

test("an edit whose key Dispatch holds for another request never goes out again", () => {
  for (const request of [named, unnamed]) {
    for (const key of Object.values(KEYS)) {
      const edit = { key, request, reused: true as const };
      expect(editsSaid(edit, false)).toEqual(everywhere("unread"));
      expect(editsSaid(edit, true)).toEqual(everywhere("maybeSaved", SAVED));
    }
  }
});

const SAME_WORDS: Readonly<Record<string, Rows>> = {
  "a question of theirs": [{ kind: "ask", made_at: new Date(NOW - 2 * DAY).toISOString() }],
  "an agent's row": [{ author: [AGENT], made_at: new Date(NOW - 2 * DAY).toISOString() }],
  "a row of a day ago": [{ made_at: new Date(NOW - DAY).toISOString() }],
  "a row of an hour ago": [{ made_at: new Date(NOW - HOUR).toISOString() }],
  "a row of an hour ago and one of a day ago": [
    { made_at: new Date(NOW - HOUR).toISOString() },
    { made_at: new Date(NOW - DAY).toISOString() },
  ],
  "a row that turns a day old in five minutes": [
    { made_at: new Date(NOW - DAY + 5 * 60_000).toISOString() },
  ],
  "a row with no time": [{ made_at: undefined }],
  "no row": [],
};

function newLinesSaid(create: Pick<FrozenWrite, "key" | "reused" | "triedAt">, isReadSince = true) {
  const request = createRequest(
    KEY,
    LINE,
    `dispatch://requirement/${IDS.r1}`,
    undefined,
    undefined
  );
  if (request === undefined) throw new Error("a new line has a request");
  const asked: FrozenWrite = { ...create, request, text: "Mine." };
  const line = { ...LINE, create: asked };
  const each = Object.entries(SAME_WORDS).map(([row, rows]) => [
    row,
    said(asked, stateOf(line, { isReadSince, tree: treeOf(rows) })),
  ]);
  return Object.fromEntries(each);
}

const whatever = (what: string, but: Readonly<Record<string, string>> = {}) => ({
  ...Object.fromEntries(Object.keys(SAME_WORDS).map((row) => [row, what])),
  ...but,
});

test("a new line goes out only under its own key, known to be less than a day old, and no row with its words ends it", () => {
  const random = KEYS["of no known age"];
  expect(newLinesSaid({ key: KEYS["an hour old"] }, false)).toEqual(whatever("goes"));
  expect(newLinesSaid({ key: random, triedAt: NOW - HOUR }, false)).toEqual(whatever("goes"));
  for (const old of [
    { key: KEYS["a day old"] },
    { key: KEYS["five minutes before its day ends"] },
    { key: random, triedAt: NOW - DAY },
  ]) {
    expect(newLinesSaid(old, false)).toEqual(whatever("maybeSaved"));
  }
  for (const key of Object.values(KEYS)) {
    expect(newLinesSaid({ key, reused: true })).toEqual(whatever("maybeSaved"));
  }
});

test("a new line whose key tells no age waits for a read, which shows by the person's oldest row of its kind and words how old the first try can be", () => {
  for (const key of [KEYS["of no known age"], KEYS["made by a clock that was ahead"]]) {
    expect(newLinesSaid({ key }, false)).toEqual(whatever("unread"));
    expect(newLinesSaid({ key })).toEqual(
      whatever("goes", {
        "a row of a day ago": "maybeSaved",
        "a row of an hour ago and one of a day ago": "maybeSaved",
        "a row with no time": "maybeSaved",
        "a row that turns a day old in five minutes": "maybeSaved",
      })
    );
  }
});

test("nothing goes out for a line that is gone, or that holds another request by now", () => {
  const asked: FrozenEdit = {
    key: KEYS["an hour old"],
    over: [{ text: "Old." }],
    request: named,
    text: "Mine.",
  };
  const other = { ...asked, key: KEYS["a day old"] };
  const gone: readonly (Line | undefined)[] = [
    undefined,
    LINE,
    { ...LINE, create: other },
    { ...LINE, stored: STORED },
    { ...LINE, edit: other, stored: STORED },
  ];
  expect(gone.map((line) => said(asked, stateOf(line, {})))).toEqual(gone.map(() => "gone"));
});
