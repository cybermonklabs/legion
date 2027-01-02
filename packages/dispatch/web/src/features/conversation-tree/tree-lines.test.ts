import { expect, test } from "bun:test";

import { answerRowId, assembleTree } from "./assemble";
import { rowIdOf } from "./row-id";
import { answered, IDS, KEY, READER, treeNode } from "./tree-fixtures";
import {
  afterAddress,
  createRequest,
  drawnItems,
  isLineKey,
  keptText,
  kindsReachable,
  kindsTyped,
  kindsUnder,
  type Line,
  linesOfKept,
  placedFirst,
  placeOfKind,
  readKindTag,
  respondsToAddress,
  siblingPlaces,
  storedFrom,
  underAddress,
  withOpened,
} from "./tree-lines";

const POST = rowIdOf("comment", IDS.post);
const Q1 = rowIdOf("ask", IDS.q1);
const R1 = rowIdOf("requirement", IDS.r1);

function smallTree() {
  const post = treeNode({
    author: [READER],
    id: IDS.post,
    kind: "comment",
    text: "A log in order.",
  });
  const ask = answered(treeNode({ id: IDS.q1, kind: "ask", text: "Which order?" }, post), {
    selected: ["Write order"],
  });
  const requirement = treeNode(
    {
      id: IDS.r1,
      kind: "requirement",
      made_at: "2026-12-20T11:05:00Z",
      state: "proposed",
      text: "Reads keep the order.",
    },
    ask
  );
  const open = treeNode({ id: IDS.q2, kind: "ask", text: "How many writers?" }, post);
  return assembleTree([post, ask, requirement, open]);
}

function line(partial: Partial<Line> & Pick<Line, "key">): Line {
  return { after: null, kind: "post", parent: null, text: "", ...partial };
}

test("each kind goes to its own create route, under the node it was written under", () => {
  const under = `dispatch://${KEY}/comment/${IDS.post}`;
  expect(createRequest(KEY, line({ key: "line:a", text: " A post. " }), under)).toEqual({
    body: { body: "A post.", under },
    method: "POST",
    path: `/api/v2/issues/${KEY}/comments`,
  });
  expect(
    createRequest(KEY, line({ key: "line:b", kind: "question", text: "Why?" }), under)
  ).toMatchObject({ body: { question: "Why?", under }, path: `/api/v2/issues/${KEY}/asks` });
  expect(
    createRequest(KEY, line({ key: "line:c", kind: "requirement", text: "A rule." }), under)
  ).toMatchObject({
    body: { ops: [{ kind: "requirement", op: "create", text: "A rule.", under }] },
    path: `/api/v2/issues/${KEY}/node-operations`,
  });
  const requirement = `dispatch://requirement/${IDS.r1}`;
  expect(
    createRequest(KEY, line({ key: "line:d", kind: "check", text: "A check." }), requirement)
  ).toMatchObject({
    body: { ops: [{ kind: "check", serves: [requirement], under: requirement }] },
  });
  expect(createRequest(KEY, line({ key: "line:e", kind: "check", text: "A check." }), under)).toBe(
    undefined
  );
  expect(
    createRequest(
      KEY,
      line({
        key: "line:f",
        kind: "check",
        negative: " It passes on a broken build. ",
        text: "A check.",
      }),
      requirement
    )
  ).toMatchObject({
    body: {
      ops: [{ fields: { negative_control: "It passes on a broken build." }, kind: "check" }],
    },
  });
});

test("a create names the node right above its place, or its parent for the first place, and stays there after a reload", () => {
  const tree = smallTree();
  const under = `dispatch://${KEY}/comment/${IDS.post}`;
  const question = `dispatch://${KEY}/ask/${IDS.q1}`;
  const first = line({ key: "line:first", parent: POST });
  expect(afterAddress(KEY, first, under, tree, [first])).toBe(under);
  const afterRow = line({ after: Q1, key: "line:after-row", parent: POST });
  expect(afterAddress(KEY, afterRow, under, tree, [afterRow])).toBe(question);
  const afterAnswer = line({ after: answerRowId(Q1), key: "line:after-answer", parent: Q1 });
  expect(afterAddress(KEY, afterAnswer, question, tree, [afterAnswer])).toBe(question);
  const saved = line({
    after: Q1,
    key: "line:saved",
    parent: POST,
    stored: { id: "c-new", kind: "comment" },
  });
  const unsaved = line({ after: "line:saved", key: "line:unsaved", parent: POST });
  const third = line({ after: "line:unsaved", key: "line:third", parent: POST });
  const all = [saved, unsaved, third];
  expect(afterAddress(KEY, third, under, tree, all)).toBe(`dispatch://${KEY}/comment/c-new`);
  const waiting = line({ after: Q1, key: "line:saved", parent: POST });
  expect(afterAddress(KEY, third, under, tree, [waiting, unsaved, third])).toBe(question);
  expect(afterAddress(KEY, third, under, tree, [third])).toBe(undefined);
  expect(afterAddress(KEY, afterRow, under, assembleTree([]), [afterRow])).toBe(undefined);
  const placed = createRequest(KEY, line({ key: "line:p", text: "A post." }), under, question);
  expect(placed?.body).toEqual({ after: question, body: "A post.", under });
  const rule = createRequest(
    KEY,
    line({ key: "line:r", kind: "requirement", text: "A rule." }),
    question,
    `dispatch://requirement/${IDS.r1}`
  );
  expect(rule?.body).toEqual({
    ops: [
      {
        after: `dispatch://requirement/${IDS.r1}`,
        kind: "requirement",
        op: "create",
        text: "A rule.",
        under: question,
      },
    ],
  });
});

test("the under address of a row names its node: the issue at the top, an item by its issue, a node by itself", () => {
  const tree = smallTree();
  expect(underAddress(KEY, null, tree)).toBe(`dispatch://${KEY}`);
  expect(underAddress(KEY, POST, tree)).toBe(`dispatch://${KEY}/comment/${IDS.post}`);
  expect(underAddress(KEY, answerRowId(Q1), tree)).toBe(`dispatch://${KEY}/ask/${IDS.q1}`);
  expect(underAddress(KEY, R1, tree)).toBe(`dispatch://requirement/${IDS.r1}`);
  expect(underAddress(KEY, "comment/not-in-the-tree", tree)).toBe(undefined);
});

test("a kind is offered only where its parent allows it", () => {
  const tree = smallTree();
  expect(kindsUnder(undefined)).toEqual(["post", "question"]);
  expect(kindsUnder(tree.rows.get(POST))).toEqual(["post", "question", "requirement"]);
  expect(kindsUnder(tree.rows.get(Q1))).toEqual(["post", "question", "requirement"]);
  expect(kindsUnder(tree.rows.get(rowIdOf("ask", IDS.q2)))).toEqual([]);
  expect(kindsUnder(tree.rows.get(R1))).toEqual(["post", "question", "check"]);
});

test("a kind tag sets the kind and leaves the words, and a kind the parent refuses is left as text", () => {
  const here = ["post", "question", "requirement"] as const;
  expect(readKindTag("#requirement Reads keep the order.", here)).toEqual({
    kind: "requirement",
    rest: "Reads keep the order.",
  });
  expect(readKindTag("#check Two writes.", here)).toBe(undefined);
  expect(readKindTag("A #requirement inside.", here)).toBe(undefined);
  expect(kindsTyped("#re", here)).toEqual(["requirement"]);
  expect(kindsTyped("#", here)).toEqual(["question", "requirement"]);
  expect(kindsTyped("#c", here)).toEqual([]);
});

test("a kind tag typed after the words sets the kind and leaves the words, as it does at the start", () => {
  const here = ["post", "question", "requirement"] as const;
  expect(readKindTag("Reads keep the order. #requirement", here)).toEqual({
    kind: "requirement",
    rest: "Reads keep the order. ",
  });
  expect(readKindTag("Reads keep the order. #requirement ", here)).toEqual({
    kind: "requirement",
    rest: "Reads keep the order. ",
  });
  expect(readKindTag("Reads keep the order. #check", here)).toBe(undefined);
  expect(kindsTyped("Reads keep the order. #re", here)).toEqual(["requirement"]);
  expect(kindsTyped("Reads keep the order.#re", here)).toEqual([]);
});

function treeWithCheck() {
  const post = treeNode({ author: [READER], id: IDS.post, kind: "comment", text: "A log." });
  const ask = answered(treeNode({ id: IDS.q1, kind: "ask", text: "Which order?" }, post), {
    selected: ["Write order"],
  });
  const requirement = treeNode(
    { id: IDS.r1, kind: "requirement", state: "proposed", text: "Reads keep the order." },
    ask
  );
  const check = treeNode(
    { id: IDS.c1, kind: "check", state: "proposed", text: "Two reads in order." },
    requirement
  );
  return assembleTree([post, ask, requirement, check]);
}

test("a kind the line's parent does not take, but a row above it does, moves the line out to stand right after the row it stood under", () => {
  const tree = treeWithCheck();
  const C1 = rowIdOf("check", IDS.c1);
  const under = line({ key: "line:under-check", parent: C1 });
  const lines = [under];
  const items = new Map(drawnItems(tree, lines, new Set()).map((item) => [item.id, item]));
  const parentOf = (id: string) => items.get(id)?.parent;
  const kindsAt = (parent: string | null) =>
    isLineKey(parent ?? "") ? [] : kindsUnder(parent === null ? undefined : tree.rows.get(parent));
  expect(placeOfKind(under.key, "question", parentOf, kindsAt)).toBe("here");
  expect(placeOfKind(under.key, "check", parentOf, kindsAt), "a check after the check").toEqual({
    after: C1,
    parent: R1,
  });
  expect(
    placeOfKind(under.key, "requirement", parentOf, kindsAt),
    "a requirement after the requirement, under the same answered question"
  ).toEqual({ after: R1, parent: Q1 });
  expect(kindsReachable(under.key, parentOf, kindsAt)).toEqual([
    "post",
    "question",
    "requirement",
    "check",
  ]);
  expect(readKindTag("#check Reads", kindsReachable(under.key, parentOf, kindsAt))).toEqual({
    kind: "check",
    rest: "Reads",
  });
  expect(kindsTyped("#c", kindsReachable(under.key, parentOf, kindsAt))).toEqual(["check"]);

  const atTop = line({ key: "line:top" });
  const topItems = new Map(drawnItems(tree, [atTop], new Set()).map((item) => [item.id, item]));
  const topParent = (id: string) => topItems.get(id)?.parent;
  expect(placeOfKind(atTop.key, "check", topParent, kindsAt), "no row above takes a check").toBe(
    undefined
  );
  expect(kindsReachable(atTop.key, topParent, kindsAt)).toEqual(["post", "question"]);
  const zoomed = (id: string) => (id === C1 ? null : parentOf(id));
  expect(
    placeOfKind(under.key, "check", zoomed, kindsAt),
    "a line never leaves the rows the tree draws"
  ).toBe(undefined);

  const lifted = placedFirst(
    [line({ after: C1, key: "line:standing", parent: R1 }), under],
    under.key,
    { after: C1, parent: R1 },
    { kind: "check", text: "Reads" }
  );
  expect(lifted.map((each) => each.key)).toEqual(["line:under-check", "line:standing"]);
  expect(lifted[0]).toMatchObject({ after: C1, kind: "check", parent: R1, text: "Reads" });
  expect(
    drawnItems(tree, lifted, new Set()).map((item) => [item.id, item.depth]),
    "the line stands right after the check, at its depth, before the line that stood there"
  ).toEqual([
    [POST, 0],
    [Q1, 1],
    [R1, 2],
    [C1, 3],
    ["line:under-check", 3],
    ["line:standing", 3],
    [answerRowId(Q1), 2],
  ]);
});

test("a row's line is drawn where it was opened: first under its parent, after a sibling, or as its stored row", () => {
  const tree = smallTree();
  const first = line({ key: "line:first", parent: POST });
  const next = line({ after: "line:first", key: "line:next", parent: POST });
  const afterRow = line({ after: Q1, key: "line:after-q1", parent: POST });
  const top = line({ key: "line:top" });
  expect(drawnItems(tree, [first, next, afterRow, top], new Set()).map((item) => item.id)).toEqual([
    "line:top",
    POST,
    "line:first",
    "line:next",
    Q1,
    answerRowId(Q1),
    R1,
    "line:after-q1",
    rowIdOf("ask", IDS.q2),
  ]);
  const editing = line({ key: "line:edit", stored: { id: IDS.post, kind: "comment" } });
  const drawn = drawnItems(tree, [editing], new Set());
  expect(drawn.map((item) => item.id)).not.toContain(POST);
  expect(drawn[0]).toEqual({ depth: 0, id: "line:edit", parent: null });
  expect(drawn[1]).toMatchObject({ id: Q1, parent: "line:edit" });
});

test("a line opened under an answer is drawn first under it and stored under the question at its first place", () => {
  const tree = smallTree();
  const ANSWER = answerRowId(Q1);
  const opened = line({ key: "line:under-answer", parent: ANSWER });
  const order = drawnItems(tree, [opened], new Set()).map((item) => item.id);
  expect(order.slice(order.indexOf(ANSWER), order.indexOf(ANSWER) + 3)).toEqual([
    ANSWER,
    "line:under-answer",
    R1,
  ]);
  const question = `dispatch://${KEY}/ask/${IDS.q1}`;
  const under = underAddress(KEY, ANSWER, tree);
  expect(under).toBe(question);
  expect(afterAddress(KEY, opened, question, tree, [opened])).toBe(question);
});

test("a stored create is read from the write's answer", () => {
  expect(storedFrom("post", { id: "c-1" })).toEqual({ id: "c-1", kind: "comment" });
  expect(storedFrom("question", { id: "a-1" })).toEqual({ id: "a-1", kind: "ask" });
  expect(storedFrom("check", { nodes: [{ address: `dispatch://check/${IDS.c1}` }] })).toEqual({
    id: IDS.c1,
    kind: "check",
  });
  expect(storedFrom("requirement", { nodes: [] })).toBe(undefined);
});

test("a line that went out to an earlier address is read with its new request and the one that went out, and is kept as it went out", () => {
  const body = { body: "A post." };
  const request = { body, method: "POST", path: `/api/v1/issues/${KEY}/comments` } as const;
  const create = { key: "press-1", request, text: "A post." };
  const raw = JSON.stringify([line({ create, key: "line:a", text: "A post." })]);
  const lines = linesOfKept(raw);
  expect(lines.map((each) => each.create)).toEqual([
    {
      ...create,
      request: {
        ...request,
        path: `/api/v2/issues/${KEY}/comments`,
        sentAs: { key: "press-1", request },
      },
    },
  ]);
  expect(JSON.parse(keptText(lines))).toEqual(JSON.parse(raw));
});

test("a reply opened beside a post goes before a reply already opened there, as the store keeps them, and is drawn after the post's branch", () => {
  const tree = smallTree();
  const earlier = line({ after: POST, key: "line:earlier", respondsTo: POST });
  const later = line({ after: POST, key: "line:later", respondsTo: POST });
  const both = withOpened([earlier], later);
  expect(both.map((each) => each.key)).toEqual(["line:later", "line:earlier"]);
  expect(drawnItems(tree, both, new Set()).map((item) => item.id)).toEqual([
    POST,
    Q1,
    answerRowId(Q1),
    R1,
    rowIdOf("ask", IDS.q2),
    "line:later",
    "line:earlier",
  ]);
  const first = line({ key: "line:first", parent: POST });
  expect(withOpened([earlier], first).map((each) => each.key)).toEqual([
    "line:earlier",
    "line:first",
  ]);
});

test("a reply names the post it responds to only while it stands beside that post", () => {
  const tree = smallTree();
  const reply = line({ after: POST, key: "line:reply", respondsTo: POST });
  expect(respondsToAddress(KEY, reply, null, tree)).toBe(`dispatch://${KEY}/comment/${IDS.post}`);
  expect(respondsToAddress(KEY, reply, POST, tree), "under the post after Tab").toBeUndefined();
  expect(
    respondsToAddress(KEY, line({ key: "line:q", parent: POST, respondsTo: Q1 }), POST, tree),
    "a question is answered, not responded to beside it"
  ).toBeUndefined();
  expect(respondsToAddress(KEY, line({ key: "line:plain" }), null, tree)).toBeUndefined();
  const request = createRequest(
    KEY,
    { ...reply, text: "Beside it." },
    `dispatch://${KEY}`,
    undefined,
    `dispatch://${KEY}/comment/${IDS.post}`
  );
  expect(request?.body).toEqual({
    body: "Beside it.",
    responds_to: `dispatch://${KEY}/comment/${IDS.post}`,
    under: `dispatch://${KEY}`,
  });
});

test("each drawn row's place among its siblings is counted in one pass, for forty thousand siblings under one parent", () => {
  const items = [
    { depth: 0, id: "root", parent: null },
    ...Array.from({ length: 40_000 }, (_, index) => ({
      depth: 1,
      id: `row-${index}`,
      parent: "root",
    })),
    { depth: 0, id: "second", parent: null },
  ];
  const started = performance.now();
  const places = siblingPlaces(items);
  const took = performance.now() - started;
  expect(places.position.get("root")).toBe(1);
  expect(places.position.get("second")).toBe(2);
  expect(places.position.get("row-0")).toBe(1);
  expect(places.position.get("row-39999")).toBe(40_000);
  expect(places.siblings.get("root")).toHaveLength(40_000);
  expect(places.siblings.get(null)).toEqual(["root", "second"]);
  expect(took, `counted in ${took.toFixed(1)} ms`).toBeLessThan(1000);
});
