/** @stack real two editors move blocks and type into them at once through the live document room and PostgreSQL */
import type { DocumentJSON } from "@legion/proof-editor/document-json";

import { createIssue, createProject, getArtifactText } from "./api";
import { type ClientClockRange, carriesClocks, type DocumentFrame } from "./document-frames";
import {
  connectedDot,
  type DocumentTransport,
  documentEditor,
  documentTransport,
  editorMemory,
  installEditorHandles,
  lastFrameIndex,
  placeCaret,
  selectEditorQuote,
} from "./editor";
import {
  expectMarkedMove,
  hasDocumentEdit,
  isMoveRecord,
  releaseEdits,
} from "./move-keeps-typing-wire";
import { settledValue } from "./settled";
import { expect, type Page, test } from "./test";
import { asUser, signIn } from "./users";
import { readStored } from "./witness/shadow";
import { holdDocumentLock, receivedWhileHeld } from "./witness/store-gate";

interface Row {
  readonly depth: number;
  readonly type: string;
  readonly id: string;
  readonly text: string;
  readonly checked?: boolean;
}

type Shape = readonly [depth: number, type: string, text: string, checked?: boolean];

interface Crossing {
  readonly name: string;
  readonly seed: string;
  readonly shape: readonly Shape[];
  readonly typed: readonly (readonly [row: number, words: string])[];
  readonly arrange: (before: readonly Row[], made: string) => Row[];
  readonly move: (mover: Page, before: readonly Row[]) => Promise<void>;
  readonly prepare?: (mover: Page) => Promise<void>;
  readonly wraps?: boolean;
  readonly shows?: (
    page: Page,
    view: { readonly moved: boolean; readonly mover: boolean }
  ) => Promise<void>;
}

function rowsOf(node: DocumentJSON, depth = 0): Row[] {
  return (node.content ?? []).flatMap((child) => {
    if (child.type === "text") return [];
    const attrs: Readonly<Record<string, unknown>> = child.attrs ?? {};
    const { blockId, checked } = attrs;
    const row: Row = {
      depth,
      id: typeof blockId === "string" ? blockId : "",
      text: (child.content ?? [])
        .map((part) => (part.type === "text" ? (part.text ?? "") : ""))
        .join(""),
      type: child.type,
      ...(typeof checked === "boolean" ? { checked } : {}),
    };
    return [row, ...rowsOf(child, depth + 1)];
  });
}

function shapeOf({ checked, depth, text, type }: Row): Shape {
  return checked === undefined ? [depth, type, text] : [depth, type, text, checked];
}

async function pageRows(page: Page): Promise<Row[]> {
  return rowsOf(
    await documentEditor(page).evaluate((dom) => {
      const handle = window.__dispatchEditorHandles?.get(dom);
      if (handle === undefined) throw new Error("the page's document editor has no handle");
      return handle.view.state.doc.toJSON() as DocumentJSON;
    })
  );
}

async function storedRows(id: string): Promise<Row[]> {
  const { above, doc, pending, rows, tree } = await readStored(id);
  try {
    expect(rows.length, "PostgreSQL holds the document's Yjs updates").toBeGreaterThan(0);
    expect(above, "the durable read covers every stored update").toBe(0);
    expect(pending, "PostgreSQL's updates integrate without a gap").toBe(false);
    return rowsOf(tree);
  } finally {
    doc.destroy();
  }
}

async function namedRows(
  read: () => Promise<Row[]>,
  shape: readonly Shape[],
  message: string
): Promise<Row[]> {
  let rows: Row[] = [];
  await expect
    .poll(
      async () => {
        rows = await read();
        return { named: rows.every((row) => row.id !== ""), shape: rows.map(shapeOf) };
      },
      { message }
    )
    .toEqual({ named: true, shape });
  return rows;
}

function withWords(rows: readonly Row[], words: ReadonlyMap<string, string>): Row[] {
  return rows.map((row) => ({ ...row, text: row.text + (words.get(row.id) ?? "") }));
}

function inOrder(...order: number[]): Crossing["arrange"] {
  return (before) => order.map((at) => before[at]);
}

async function ready(page: Page): Promise<void> {
  await expect(connectedDot(page)).toHaveText("connected");
  await expect(documentEditor(page)).toBeEditable();
}

async function pressMove(mover: Page): Promise<void> {
  const mac = await mover.evaluate(() => navigator.userAgent.includes("Mac"));
  await mover.keyboard.press(mac ? "Meta+Shift+ArrowUp" : "Alt+Shift+ArrowUp");
}

async function moveUpFrom(mover: Page, quote: string): Promise<void> {
  await placeCaret(mover, "after", quote);
  await pressMove(mover);
}

async function dragBefore(mover: Page, source: Row, target: string): Promise<void> {
  const editor = documentEditor(mover);
  const from = editor.locator(`:scope > p[data-block-id="${source.id}"]`);
  await from.click();
  await from.hover();
  const controls = mover.locator(".proof-outline-controls:visible");
  await expect(controls).toHaveAttribute("data-outline-block-id", source.id);
  const handle = controls.locator('button[draggable="true"]');
  const start = await settledValue("the drag handle's geometry", () => handle.boundingBox());
  const end = await settledValue("the target paragraph's geometry", () =>
    editor.locator(":scope > p", { hasText: target }).boundingBox()
  );
  if (start === null || end === null) throw new Error("the drag has no visible endpoints");
  await mover.mouse.move(start.x + start.width / 2, start.y + start.height / 2);
  await mover.mouse.down();
  await mover.mouse.move(start.x + start.width / 2 + 10, start.y + start.height / 2, { steps: 3 });
  await mover.mouse.move(end.x + end.width / 2, end.y + 2, { steps: 12 });
  const line = mover.locator(".proof-outline-drop-line");
  await expect(line).toBeVisible();
  await mover.mouse.up();
  await expect(line).toBeHidden();
}

async function dragTaskAboveList(mover: Page, paragraph: Row): Promise<void> {
  const editor = documentEditor(mover);
  const text = editor.locator(`li > p[data-block-id="${paragraph.id}"]`);
  for (let clicks = 0; clicks < 2; clicks++) await text.click({ modifiers: ["ControlOrMeta"] });
  await expect(editor.locator("li.ProseMirror-selectednode > p")).toHaveAttribute(
    "data-block-id",
    paragraph.id
  );
  const from = await mover.evaluate(() => {
    const box = window.getSelection()?.getRangeAt(0).getBoundingClientRect();
    return box && { x: box.x + box.width / 2, y: box.y + box.height / 2 };
  });
  if (!from) throw new Error("the page has no selected row to drag");
  const to = await editor.getByText("Intro words", { exact: true }).evaluate((element) => {
    const range = document.createRange();
    range.selectNodeContents(element);
    const box = range.getBoundingClientRect();
    return { x: box.right - 1, y: box.bottom - 1 };
  });
  await mover.mouse.move(from.x, from.y);
  await mover.mouse.down();
  await mover.mouse.move(from.x + 5, from.y + 5, { steps: 3 });
  await mover.mouse.move(to.x, to.y, { steps: 10 });
  await mover.mouse.up();
}

const TASKS = [
  { checked: false, typed: " at dawn", words: "Water the ferns" },
  { checked: true, typed: " by noon", words: "Prune the roses" },
] as const;

function showsTaskOrder(moved: 0 | 1): Crossing["shows"] {
  return async (page, view) => {
    const order = view.moved ? [TASKS[moved], TASKS[1 - moved]] : TASKS;
    await expect
      .poll(
        () =>
          documentEditor(page)
            .locator('input[data-task-checkbox="true"]')
            .evaluateAll((boxes) =>
              boxes.map((box) => [
                (box as HTMLInputElement).checked,
                box.getAttribute("aria-label"),
              ])
            ),
        { message: "each to-do checkbox keeps its row's state and label, in row order" }
      )
      .toEqual(
        order.map(({ checked }) => [
          checked,
          checked ? "Mark task as incomplete" : "Mark task as complete",
        ])
      );
  };
}

const TASK_REORDER: Crossing = {
  arrange: inOrder(0, 1, 4, 5, 2, 3, 6),
  move: (mover, before) => dragTaskAboveList(mover, before[5]),
  name: "a checked to-do dragged ahead of the first row in its list",
  seed: "Intro words\n\n- [ ] Water the ferns\n- [x] Prune the roses\n\nLast words\n",
  shape: [
    [0, "paragraph", "Intro words"],
    [0, "bullet_list", ""],
    [1, "list_item", "", false],
    [2, "paragraph", "Water the ferns"],
    [1, "list_item", "", true],
    [2, "paragraph", "Prune the roses"],
    [0, "paragraph", "Last words"],
  ],
  shows: showsTaskOrder(1),
  typed: [
    [3, TASKS[0].typed],
    [5, TASKS[1].typed],
  ],
};

function taskDrag(moved: 0 | 1): Crossing {
  const stayed = 1 - moved;
  return {
    arrange: (before, made) => {
      const tasks = [before.slice(3, 5), before.slice(5, 7)];
      return [
        before[0],
        { depth: 0, id: made, text: "", type: "bullet_list" },
        ...tasks[moved],
        before[1],
        before[2],
        ...tasks[stayed],
        before[7],
      ];
    },
    move: (mover, before) => dragTaskAboveList(mover, before[moved === 0 ? 4 : 6]),
    name: `to-do row ${moved + 1} dragged out of its list`,
    seed: "Intro words\n\nGarden chores\n\n- [ ] Water the ferns\n- [x] Prune the roses\n\nLast words\n",
    shape: [
      [0, "paragraph", "Intro words"],
      [0, "paragraph", "Garden chores"],
      [0, "bullet_list", ""],
      [1, "list_item", "", false],
      [2, "paragraph", "Water the ferns"],
      [1, "list_item", "", true],
      [2, "paragraph", "Prune the roses"],
      [0, "paragraph", "Last words"],
    ],
    shows: showsTaskOrder(moved),
    typed: [
      [4, TASKS[0].typed],
      [6, TASKS[1].typed],
    ],
    wraps: true,
  };
}

const PARAGRAPH_BY_KEY: Crossing = {
  arrange: inOrder(1, 0),
  move: (mover) => moveUpFrom(mover, "Bark peels"),
  name: "a paragraph moved by key",
  seed: "Sap runs\n\nBark peels\n",
  shape: [
    [0, "paragraph", "Sap runs"],
    [0, "paragraph", "Bark peels"],
  ],
  typed: [
    [1, " slowly"],
    [0, " fast"],
  ],
};

const LIST_ROW: Crossing = {
  arrange: inOrder(0, 3, 4, 1, 2, 5),
  move: (mover) => moveUpFrom(mover, "Bark peels"),
  name: "a list row moved by key",
  seed: "- Sap runs\n- Bark peels\n\nTail words\n",
  shape: [
    [0, "bullet_list", ""],
    [1, "list_item", ""],
    [2, "paragraph", "Sap runs"],
    [1, "list_item", ""],
    [2, "paragraph", "Bark peels"],
    [0, "paragraph", "Tail words"],
  ],
  typed: [
    [4, " slowly"],
    [2, " fast"],
  ],
};

const HEADING_SECTION: Crossing = {
  arrange: inOrder(2, 3, 0, 1),
  move: (mover) => moveUpFrom(mover, "Cedars"),
  name: "a heading section moved by key",
  seed: "# Maples\n\nSap runs\n\n# Cedars\n\nBark peels\n",
  shape: [
    [0, "heading", "Maples"],
    [0, "paragraph", "Sap runs"],
    [0, "heading", "Cedars"],
    [0, "paragraph", "Bark peels"],
  ],
  typed: [
    [2, " grove"],
    [3, " slowly"],
  ],
};

const FOLDED_HEADING: Crossing = {
  ...HEADING_SECTION,
  arrange: inOrder(2, 3, 4, 0, 1),
  name: "a folded heading section moved by key",
  prepare: async (mover) => {
    await placeCaret(mover, "after", "Cedars");
    await mover.keyboard.press("ControlOrMeta+Alt+f");
    await expect(documentEditor(mover).locator("[hidden='until-found']")).toHaveCount(2);
  },
  seed: "# Maples\n\nSap runs\n\n# Cedars\n\nBark peels\n\nRings count\n",
  shape: [...HEADING_SECTION.shape, [0, "paragraph", "Rings count"]],
  shows: async (page, view) => {
    const editor = documentEditor(page);
    if (!view.mover) {
      await expect(editor.locator("[hidden='until-found']"), "a fold stays local").toHaveCount(0);
      return;
    }
    for (const words of ["Bark peels", "Rings count"]) {
      await expect(editor.locator(":scope > p", { hasText: words })).toHaveAttribute(
        "hidden",
        "until-found"
      );
    }
  },
  typed: [
    [3, " slowly"],
    [4, " twice"],
  ],
};

const ONLINE: readonly Crossing[] = [
  {
    arrange: inOrder(1, 0),
    move: (mover, before) => dragBefore(mover, before[1], "Sap runs"),
    name: "a paragraph dragged by its handle",
    seed: "Sap runs\n\nBark peels\n",
    shape: PARAGRAPH_BY_KEY.shape,
    typed: PARAGRAPH_BY_KEY.typed,
  },
  LIST_ROW,
  HEADING_SECTION,
  {
    arrange: inOrder(2, 3, 4, 5, 6, 0, 1),
    move: (mover) => moveUpFrom(mover, "Cedars"),
    name: "a section holding a typed block moved by key",
    seed: "# Maples\n\nSap runs\n\n# Cedars\n\n:::requirement{#cedar-rule}\nRoots hold\n\nBark peels\n:::\n\nTail words\n",
    shape: [
      [0, "heading", "Maples"],
      [0, "paragraph", "Sap runs"],
      [0, "heading", "Cedars"],
      [0, "requirement", ""],
      [1, "paragraph", "Roots hold"],
      [1, "paragraph", "Bark peels"],
      [0, "paragraph", "Tail words"],
    ],
    typed: [
      [5, " slowly"],
      [4, " deep"],
    ],
  },
  FOLDED_HEADING,
  {
    arrange: inOrder(1, 0, 2),
    move: async (mover) => {
      await placeCaret(mover, "before", "Bark peels");
      await mover.keyboard.press("ArrowLeft");
      await pressMove(mover);
    },
    name: "an empty paragraph moved by key",
    prepare: async (mover) => {
      await placeCaret(mover, "after", "Sap runs");
      await mover.keyboard.press("Enter");
    },
    seed: "Sap runs\n\nBark peels\n",
    shape: [
      [0, "paragraph", "Sap runs"],
      [0, "paragraph", ""],
      [0, "paragraph", "Bark peels"],
    ],
    typed: [
      [1, "Moss"],
      [0, " fast"],
    ],
  },
  {
    arrange: inOrder(1, 2, 0),
    move: async (mover) => {
      await selectEditorQuote(mover, "Bark peelsRings count");
      await pressMove(mover);
    },
    name: "two selected paragraphs moved by key",
    seed: "Sap runs\n\nBark peels\n\nRings count\n",
    shape: [
      [0, "paragraph", "Sap runs"],
      [0, "paragraph", "Bark peels"],
      [0, "paragraph", "Rings count"],
    ],
    typed: [
      [1, " slowly"],
      [2, " twice"],
      [0, " fast"],
    ],
  },
  taskDrag(0),
  taskDrag(1),
  TASK_REORDER,
];

const OFFLINE: readonly Crossing[] = [
  PARAGRAPH_BY_KEY,
  LIST_ROW,
  HEADING_SECTION,
  FOLDED_HEADING,
  taskDrag(0),
  taskDrag(1),
];

interface Opened {
  readonly id: string;
  readonly before: readonly Row[];
  readonly words: ReadonlyMap<string, string>;
  readonly moverWire: DocumentTransport;
  readonly typistWire: DocumentTransport;
}

async function open(mover: Page, typist: Page, crossing: Crossing): Promise<Opened> {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: crossing.seed,
    title: "Moved while typed",
  });
  const id = issue.primary_artifact_id;
  await signIn(mover.context(), "alice");
  await installEditorHandles(mover);
  await installEditorHandles(typist);
  const moverWire = await documentTransport(mover);
  const typistWire = await documentTransport(typist);
  const url = `/issues/${issue.key}/spec`;
  await Promise.all([mover.goto(url), typist.goto(url)]);
  await Promise.all([ready(mover), ready(typist)]);
  await crossing.prepare?.(mover);
  const before = await namedRows(
    () => storedRows(id),
    crossing.shape,
    "PostgreSQL holds the seeded blocks, each with a block ID"
  );
  expect(new Set(before.map((row) => row.id)).size, "each seeded block has its own ID").toBe(
    before.length
  );
  for (const [page, who] of [
    [mover, "the mover"],
    [typist, "the typist"],
  ] as const) {
    await expect
      .poll(() => pageRows(page), { message: `${who}'s editor holds the stored blocks` })
      .toEqual(before);
  }
  const words = new Map(
    crossing.typed.map(([at, typed]): [string, string] => [before[at].id, typed])
  );
  return { before, id, moverWire, typistWire, words };
}

async function typeWords(
  typist: Page,
  { before, words }: Opened,
  crossing: Crossing
): Promise<Row[]> {
  for (const [at, typed] of crossing.typed) {
    const { text } = before[at];
    if (text === "") {
      await placeCaret(typist, "before", before[at + 1].text);
      await typist.keyboard.press("ArrowLeft");
    } else {
      await placeCaret(typist, "after", text);
    }
    await typist.keyboard.type(typed);
  }
  const typedAlone = withWords(before, words);
  await expect
    .poll(() => pageRows(typist), { message: "the typist's editor shows its words" })
    .toEqual(typedAlone);
  return typedAlone;
}

async function moveLocally(mover: Page, { before }: Opened, crossing: Crossing): Promise<Row[]> {
  await crossing.move(mover, before);
  const local = await namedRows(
    () => pageRows(mover),
    crossing.arrange(before, "").map(shapeOf),
    "the mover's editor shows its move, each block with an ID"
  );
  const known = new Set(before.map((row) => row.id));
  const made = local.map((row) => row.id).filter((id) => !known.has(id));
  expect(
    made,
    crossing.wraps === true
      ? "the drag makes one new list and no other block"
      : "the move makes no block"
  ).toHaveLength(crossing.wraps === true ? 1 : 0);
  const moved = crossing.arrange(before, made[0] ?? "");
  expect(local, "the mover's editor keeps every original block ID in the moved order").toEqual(
    moved
  );
  await crossing.shows?.(mover, { moved: true, mover: true });
  return moved;
}

async function changedRange<T>(
  page: Page,
  change: () => Promise<T>
): Promise<{ range: ClientClockRange; result: T }> {
  const start = await editorMemory(page);
  const result = await change();
  const end = await editorMemory(page);
  const client = start.clientID;
  const range = { client, from: start.state.get(client) ?? 0, to: end.state.get(client) ?? 0 };
  expect(range.to, "the change adds the page's own Yjs items").toBeGreaterThan(range.from);
  return { range, result };
}

function coversClocks(frames: readonly DocumentFrame[], range: ClientClockRange): boolean {
  const clocks = frames
    .flatMap((frame) => frame.clocks)
    .filter((clock) => clock.client === range.client)
    .sort((left, right) => left.from - right.from);
  let through = range.from;
  for (const clock of clocks) {
    if (clock.from > through) break;
    through = Math.max(through, clock.to);
  }
  return through >= range.to;
}

interface ReceiptProgress {
  readonly statuses: readonly (number | undefined)[];
  readonly covered: boolean;
}

function answersCarrying(
  wire: DocumentTransport,
  range: ClientClockRange,
  after: number
): ReceiptProgress {
  const frames = wire
    .clientFrames()
    .filter(
      (frame) =>
        frame.index > after &&
        (frame.sync === "update" || frame.sync === "step2") &&
        carriesClocks(frame, range)
    );
  return {
    statuses: frames.map((frame) => wire.receipt(frame)?.status),
    covered: coversClocks(frames, range),
  };
}

async function releaseAtReply(
  id: string,
  who: string,
  release: () => Promise<unknown>,
  answers: () => ReceiptProgress,
  alone: readonly Row[],
  merged: readonly Row[]
): Promise<void> {
  const gate = await holdDocumentLock(id, Date.now() + 30_000);
  try {
    await release();
    const held = await receivedWhileHeld(
      id,
      1,
      { message: `${who} waits for the document's append lock`, timeout: 20_000 },
      answers
    );
    expect(
      {
        answered: held.statuses.filter((status) => status !== undefined),
        sent: held.statuses.length > 0,
      },
      `Dispatch answers none of ${who} before it stores it`
    ).toEqual({ answered: [], sent: true });
    expect(
      await storedRows(id),
      `PostgreSQL holds the first edit alone while ${who} waits`
    ).toEqual(alone);
    await gate.commit();
  } finally {
    await gate.close();
  }
  await expect
    .poll(
      () => {
        const { statuses, covered } = answers();
        return { covered, unanswered: statuses.filter((status) => status !== 1).length };
      },
      { message: `Dispatch answers every frame of ${who} positively` }
    )
    .toEqual({ covered: true, unanswered: 0 });
  expect(
    await storedRows(id),
    `PostgreSQL holds both edits, each word once, when Dispatch answers ${who}`
  ).toEqual(merged);
}

async function expectSettled(
  mover: Page,
  typist: Page,
  { id, typistWire }: Opened,
  crossing: Crossing,
  merged: readonly Row[]
): Promise<void> {
  for (const [page, who] of [
    [mover, "the mover"],
    [typist, "the typist"],
  ] as const) {
    await expect
      .poll(() => pageRows(page), { message: `${who}'s editor shows both edits, each word once` })
      .toEqual(merged);
    await crossing.shows?.(page, { moved: true, mover: page === mover });
  }
  expect(typistWire.clientFrames().filter(isMoveRecord), "typing sends no move record").toEqual([]);
  const words = crossing.typed.map(([, typed]) => typed.trim());
  await expect
    .poll(
      async () => {
        const { markdown } = await getArtifactText(id);
        return words.map((word) => [word, markdown.split(word).length - 1]);
      },
      { message: "Dispatch's Markdown holds each typed word once" }
    )
    .toEqual(words.map((word) => [word, 1]));
}

async function crossOnline(
  mover: Page,
  typist: Page,
  crossing: Crossing,
  moveFirst: boolean
): Promise<void> {
  const opened = await open(mover, typist, crossing);
  const { before, id, moverWire, typistWire, words } = opened;
  const moverFrom = lastFrameIndex(moverWire);
  const edit = (frame: DocumentFrame) =>
    frame.document === id && (frame.sync === "update" || frame.sync === "step2");
  for (const wire of [moverWire, typistWire]) {
    wire.holdClientFrames((frame) => edit(frame) || isMoveRecord(frame));
    wire.holdServerFrames(edit);
  }
  const { range: typingRange, result: typedAlone } = await changedRange(typist, () =>
    typeWords(typist, opened, crossing)
  );
  const moved = await moveLocally(mover, opened, crossing);
  await expect
    .poll(() => pageRows(typist), { message: "the typist has received no move" })
    .toEqual(typedAlone);
  await crossing.shows?.(typist, { moved: false, mover: false });
  for (const [wire, who] of [
    [moverWire, "the move"],
    [typistWire, "the typing"],
  ] as const) {
    await expect
      .poll(() => wire.heldClientFrames().some(hasDocumentEdit), {
        message: `${who} waits in its browser`,
      })
      .toBe(true);
  }
  await expect
    .poll(() => coversClocks(typistWire.heldClientFrames(), typingRange), {
      message: "the browser holds every item the typist added",
    })
    .toBe(true);
  const held = moverWire.heldClientFrames();
  const heldRecord = held.findIndex(isMoveRecord);
  expect(heldRecord, "the mover holds its move record").toBeGreaterThanOrEqual(0);
  expect(
    held.findIndex(hasDocumentEdit),
    "the mover's move record waits ahead of its document edit"
  ).toBeGreaterThan(heldRecord);
  expect(await storedRows(id), "PostgreSQL holds neither held edit").toEqual(before);

  const merged = withWords(moved, words);
  const sides = [
    { alone: moved, who: "the mover's move", wire: moverWire },
    { alone: typedAlone, who: "the typist's words", wire: typistWire },
  ];
  const [first, second] = moveFirst ? [sides[0], sides[1]] : [sides[1], sides[0]];
  const firstEdits = await releaseEdits(first.wire, first.who);
  await expect
    .poll(() => firstEdits.map((frame) => first.wire.receipt(frame)?.status), {
      message: `Dispatch answers ${first.who} before the other page sends`,
    })
    .toEqual(firstEdits.map(() => 1));
  expect(
    await storedRows(id),
    `PostgreSQL holds ${first.who} alone when Dispatch answers it`
  ).toEqual(first.alone);
  let secondEdits: readonly DocumentFrame[] = [];
  await releaseAtReply(
    id,
    second.who,
    async () => {
      secondEdits = await releaseEdits(second.wire, second.who);
    },
    () => ({
      statuses: secondEdits.map((frame) => second.wire.receipt(frame)?.status),
      covered: secondEdits.length > 0,
    }),
    first.alone,
    merged
  );
  await Promise.all([moverWire.releaseServerFrames(), typistWire.releaseServerFrames()]);
  await expectSettled(mover, typist, opened, crossing, merged);
  await expectMarkedMove(moverWire, id, "the mover's move", moverFrom);
}

async function typeOffline(mover: Page, typist: Page, crossing: Crossing): Promise<void> {
  const opened = await open(mover, typist, crossing);
  const { id, moverWire, typistWire, words } = opened;
  const severed = lastFrameIndex(typistWire);
  typistWire.hold();
  await typistWire.sever();
  await expect(connectedDot(typist)).toHaveCount(0);
  const { range, result: typedAlone } = await changedRange(typist, () =>
    typeWords(typist, opened, crossing)
  );
  const moverFrom = lastFrameIndex(moverWire);
  const moved = await moveLocally(mover, opened, crossing);
  await expectMarkedMove(moverWire, id, "the online mover's move", moverFrom);
  expect(await storedRows(id), "PostgreSQL holds the move alone when Dispatch answers it").toEqual(
    moved
  );
  await expect
    .poll(() => pageRows(typist), { message: "the offline typist has received no move" })
    .toEqual(typedAlone);
  await crossing.shows?.(typist, { moved: false, mover: false });
  const merged = withWords(moved, words);
  await releaseAtReply(
    id,
    "the typist's offline words",
    () => typistWire.release(),
    () => answersCarrying(typistWire, range, severed),
    moved,
    merged
  );
  await expectSettled(mover, typist, opened, crossing, merged);
}

async function moveOffline(mover: Page, typist: Page, crossing: Crossing): Promise<void> {
  const opened = await open(mover, typist, crossing);
  const { id, moverWire, words } = opened;
  const severed = lastFrameIndex(moverWire);
  moverWire.hold();
  await moverWire.sever();
  await expect(connectedDot(mover)).toHaveCount(0);
  const typedAlone = await typeWords(typist, opened, crossing);
  await expect
    .poll(() => storedRows(id), { message: "PostgreSQL holds the online words alone" })
    .toEqual(typedAlone);
  const { range, result: moved } = await changedRange(mover, () =>
    moveLocally(mover, opened, crossing)
  );
  await crossing.shows?.(typist, { moved: false, mover: false });
  const merged = withWords(moved, words);
  await releaseAtReply(
    id,
    "the mover's offline move",
    () => moverWire.release(),
    () => answersCarrying(moverWire, range, severed),
    typedAlone,
    merged
  );
  await expectSettled(mover, typist, opened, crossing, merged);
  await expectMarkedMove(moverWire, id, "the offline move sent on the reconnect", severed);
}

test.use({ signedIn: false });

test.beforeAll(() => {
  expect(process.env.PLAYWRIGHT_BASE_URL, "Use the per-run Dispatch stack").toBeFalsy();
});

for (const crossing of ONLINE) {
  for (const moveFirst of [true, false]) {
    // SLOW(>=2s): two editors hold crossed edits, then Dispatch stores each one behind a held PostgreSQL lock.
    test(`${crossing.name} keeps the other writer's words once and every block ID when the ${moveFirst ? "move" : "typing"} reaches Dispatch first`, async ({
      browser,
      page: mover,
    }) => {
      test.setTimeout(120_000);
      const bob = await asUser(browser, "bob");
      try {
        await crossOnline(mover, await bob.newPage(), crossing, moveFirst);
      } finally {
        await bob.close();
      }
    });
  }
}

for (const crossing of OFFLINE) {
  // SLOW(>=2s): the typist edits offline, reconnects, and Dispatch stores its words behind a held PostgreSQL lock.
  test(`${crossing.name} keeps words typed offline once and every block ID`, async ({
    browser,
    page: mover,
  }) => {
    test.setTimeout(120_000);
    const bob = await asUser(browser, "bob");
    try {
      await typeOffline(mover, await bob.newPage(), crossing);
    } finally {
      await bob.close();
    }
  });

  // SLOW(>=2s): the mover moves offline, reconnects, and Dispatch stores its marked move behind a held PostgreSQL lock.
  test(`${crossing.name} offline keeps the online writer's words once and every block ID`, async ({
    browser,
    page: mover,
  }) => {
    test.setTimeout(120_000);
    const bob = await asUser(browser, "bob");
    try {
      await moveOffline(mover, await bob.newPage(), crossing);
    } finally {
      await bob.close();
    }
  });
}
