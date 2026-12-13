import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { Window } from "happy-dom";
import ts from "typescript";
import * as pressRecords from "../inbox-open-press-record";
import {
  type AskReplySeen,
  askThreadOf,
  baseLayout,
  DRAWN_THREAD_SCRIPT,
  drawnIsReply,
  judgeMove,
  type MoveRecord,
  type ThreadRowSeen,
  type ThreadView,
  threadReadsOf,
  threadRowOf,
  VIEW_FLUSH_LISTENERS,
  VIEW_MOVES,
  type ViewFrame,
  type ViewMove,
  type ViewState,
} from "../inbox-open-press-record";

// The judgement `inbox-ask-view-moves.multiprocess.e2e.ts` makes of each move over a long
// answered ask at its open mark, over made-up records: a move that keeps every rule passes, and
// each way a move can break one, or leave the move unproved, is named.

/** The ask's 335 replies, oldest first, as its read answers them. */
const replies: readonly AskReplySeen[] = Array.from({ length: 335 }, (_, index) => ({
  created_at: `2026-01-02T00:0${Math.floor(index / 60)}:${String(index % 60).padStart(2, "0")}.25Z`,
  id: `ask-reply-${index + 1}`,
  words: `Reply ${index + 1} of the long thread: it stays where the reader left it.`,
}));
/** The reader's row of the ask before they read any of its replies. */
const row: ThreadRowSeen = {
  read_through: "2026-01-01T23:59:59Z",
  reply_at: "2026-01-02T00:05:34.25Z",
  unread: true,
};
const held: ViewState = {
  draft: "A reply the reader keeps.",
  focusKept: true,
  item: "reply:ask-1",
  selection: "",
};

/** The thread with its first `drawn` replies drawn, those at `seen` in view, each drawn one read
 *  where `every` is set and only those in view otherwise. */
function view(
  drawn: number,
  seen: readonly number[],
  every: boolean,
  changes: Partial<ThreadView> = {}
): ThreadView {
  return {
    drawn,
    folds: [],
    pendingInView: 0,
    rawInView: 0,
    replies: replies.slice(0, drawn).flatMap((reply, index) =>
      every || seen.includes(index)
        ? [
            {
              id: reply.id,
              inView: seen.includes(index),
              index,
              text: `${reply.words}Planner · 2 minutes ago`,
            },
          ]
        : []
    ),
    scrollEnd: 90_000,
    scrollTop: 0,
    standIns: drawn < replies.length ? 1 : 0,
    standInsInView: 0,
    tailInView: drawn === replies.length && seen.includes(replies.length - 1),
    ...changes,
  };
}

/** Where each move leaves the pane: the replies in view and its offset. */
const LANDED: Readonly<Record<ViewMove, { seen: readonly number[]; top: number }>> = {
  End: { seen: [332, 333, 334], top: 90_000 },
  PageDown: { seen: [2, 3, 4], top: 800 },
  wheel: { seen: [40, 41], top: 30_000 },
};

/** A frame after the input with every reply drawn, standing where `move` lands. */
function landed(move: ViewMove, at: number): ViewFrame {
  const { seen, top } = LANDED[move];
  return { at, state: held, thread: view(335, seen, false, { scrollTop: top }) };
}

/** A move that keeps every rule: 40 replies drawn at the mark and at the input, every reply drawn
 *  from the first frame after it, the pane where the move lands, and the row's one read mark. */
function moveRecord(move: ViewMove, changes: Partial<MoveRecord> = {}): MoveRecord {
  const { seen, top } = LANDED[move];
  return {
    ask: "ask-1",
    askRead: { replies },
    atInput: view(40, [0, 1, 2], true),
    atMark: view(40, [0, 1, 2], true),
    before: held,
    control: false,
    dropped: [],
    frames: [landed(move, 1_200), landed(move, 1_216), landed(move, 1_232)],
    input:
      move === "wheel"
        ? { at: 1_190, key: null, type: "wheel" }
        : { at: 1_190, key: move, type: "keydown" },
    mark: {
      at: 1_150,
      context: { duration_ms: 140, press_to_mark_ms: 142, render_source: "element" },
    },
    move,
    readMarks: [{ readThrough: row.reply_at, thread: "ask-1" }],
    seedReplies: replies.map(({ id }) => id),
    settled: true,
    settledView: view(335, seen, true, { scrollTop: top }),
    threadRow: row,
    ...changes,
  };
}

/** A frame of the negative control after End: `drawn` replies drawn and the pane at the stand-in. */
function gap(at: number, drawn: number): ViewFrame {
  return {
    at,
    state: held,
    thread: view(drawn, [], false, { scrollTop: 90_000, standInsInView: 1, tailInView: true }),
  };
}

for (const move of VIEW_MOVES) {
  test(`${move} at the mark that draws the rest at once, lands where it goes and keeps the reader's state passes`, () => {
    expect(judgeMove(moveRecord(move))).toEqual([]);
  });
}

test("the negative control's End, which shows the stand-in until the staged frames catch up, fails by its frames alone", () => {
  const control = moveRecord("End", {
    control: true,
    dropped: [...VIEW_FLUSH_LISTENERS],
    frames: [gap(1_200, 80), gap(1_216, 120), landed("End", 1_232)],
  });

  expect(judgeMove(control)).toEqual([
    "frame 1 and 1 more: undrawn replies in view: 255",
    "frame 1 and 1 more: stand-in in view",
  ]);
});

test("a control that found no listener of the staging to drop says so", () => {
  expect(judgeMove(moveRecord("End", { control: true }))).toEqual([
    "control dropped no listener of the staging for pointerdown, touchstart, wheel, keydown, scroll",
  ]);
  expect(judgeMove(moveRecord("End", { dropped: ["keydown"] }))).toEqual([
    "listeners dropped outside the control: keydown",
  ]);
});

test("a frame that draws another reply's words at a reply's place in view fails", () => {
  const frame = landed("wheel", 1_216);
  const thread = frame.thread as ThreadView;
  const wrong: ViewFrame = {
    ...frame,
    thread: {
      ...thread,
      replies: [
        {
          id: "ask-reply-101",
          inView: true,
          index: 100,
          text: `${replies[101]?.words}Planner · 2 minutes ago`,
        },
      ],
    },
  };
  const record = moveRecord("wheel", {
    frames: [landed("wheel", 1_200), wrong, landed("wheel", 1_232)],
  });

  expect(judgeMove(record)).toEqual([
    "frame 2: wrong reply drawn: 1 not the read's at their place, the first at 101 in view, where the read holds ask-reply-101",
  ]);
});

test("a frame with a body in view still waiting on its Markdown fails", () => {
  const frame = landed("PageDown", 1_200);
  const record = moveRecord("PageDown", {
    frames: [
      { ...frame, thread: { ...(frame.thread as ThreadView), pendingInView: 1 } },
      landed("PageDown", 1_216),
    ],
  });

  expect(judgeMove(record)).toEqual(["frame 1: pending body in view: 1"]);
});

test("a stand-in in view at the mark fails, however the move went", () => {
  const record = moveRecord("End", { atMark: view(40, [0, 1, 2], true, { standInsInView: 1 }) });

  expect(judgeMove(record)).toEqual(["at the mark: stand-in in view"]);
});

for (const [what, state, problem] of [
  ["the focus leaving the pane", { focusKept: false }, "frame 2: focus moved"],
  ["another row selected", { item: "reply:other" }, "frame 2: selected row changed: reply:other"],
  ["text selected", { selection: "Reply 3" }, "frame 2: text selection changed"],
  ["the draft emptied", { draft: "" }, "frame 2: draft changed"],
] as const) {
  test(`a frame with ${what} fails`, () => {
    const frame = landed("End", 1_216);
    const record = moveRecord("End", {
      frames: [landed("End", 1_200), { ...frame, state: { ...held, ...state } }],
    });

    expect(judgeMove(record)).toEqual([problem]);
  });
}

test("a read mark other than the base's one mark of the row's newest reply fails", () => {
  const base = JSON.stringify([{ readThrough: row.reply_at, thread: "ask-1" }]);

  expect(judgeMove(moveRecord("End", { readMarks: [] }))).toEqual([
    `read marks differ from the base: [] where the base writes ${base}`,
  ]);
  const early = [{ readThrough: "2026-01-02T00:00:39.25Z", thread: "ask-1" }];
  expect(judgeMove(moveRecord("End", { readMarks: early }))).toEqual([
    `read marks differ from the base: ${JSON.stringify(early)} where the base writes ${base}`,
  ]);
});

test("a move made once every reply was drawn exercised no staging and fails", () => {
  expect(judgeMove(moveRecord("End", { atInput: view(335, [0, 1, 2], true) }))).toEqual([
    "nothing left to draw at the input",
  ]);
});

test("a move whose view never stood still fails", () => {
  expect(judgeMove(moveRecord("PageDown", { settled: false }))).toEqual([
    "not still after 3 frames",
  ]);
});

test("each move that did not go where it was made to go fails", () => {
  expect(
    judgeMove(moveRecord("End", { settledView: view(335, [300], true, { scrollTop: 80_000 }) }))
  ).toEqual(["End left the pane short of its end"]);
  expect(
    judgeMove(moveRecord("wheel", { settledView: view(335, [38, 39], true, { scrollTop: 900 }) }))
  ).toEqual(["the wheel brought no reply undrawn at the input into view"]);
  expect(judgeMove(moveRecord("PageDown", { settledView: view(335, [0, 1, 2], true) }))).toEqual([
    "PageDown scrolled nothing",
  ]);
});

test("a move with no completed mark fails", () => {
  expect(judgeMove(moveRecord("End", { mark: null }))).toEqual(["no completed open mark"]);
  expect(
    judgeMove(
      moveRecord("End", {
        mark: { at: 16_000, context: { over_bound_ms: 15_000, press_to_mark_ms: 15_001 } },
      })
    )
  ).toEqual(["no completed open mark"]);
});

test("a move missing what its thread is held to is no pass", () => {
  expect(judgeMove(moveRecord("End", { askRead: null }))).toEqual(["no thread read"]);
  expect(judgeMove(moveRecord("End", { threadRow: null }))).toEqual(["no Inbox row"]);
  expect(
    judgeMove(moveRecord("End", { seedReplies: replies.slice(1).map(({ id }) => id) }))
  ).toEqual(["thread read differs from the seed: 335 replies read where the seed holds 334"]);
  expect(judgeMove(moveRecord("End", { before: { ...held, draft: "" } }))).toEqual([
    "no draft in the reply box before the input",
    "frame 1 and 2 more: draft changed",
  ]);
  expect(judgeMove(moveRecord("End", { input: null, atInput: null, frames: [] }))).toEqual([
    "the input never reached the page",
    "no thread view at the input",
    "no frame after the input",
  ]);
});

test("a drawn reply is the read's when its text starts with the read's words, whatever marks and punctuation stand between them", () => {
  const reply = {
    created_at: "2026-01-02T00:00:00Z",
    id: "r",
    words: "Reply 7: the  ledger, *kept*.",
  };

  expect(drawnIsReply("Reply 7 — the ledger kept.Planner", reply)).toBe(true);
  expect(drawnIsReply("Reply 70: the ledger kept.", reply)).toBe(false);
  expect(drawnIsReply("", reply)).toBe(false);
  expect(drawnIsReply("anything", { ...reply, words: " -- " })).toBe(false);
});

test("the base folds the oldest read replies but the newest two, to the microsecond of the row's read mark", () => {
  const five = ["01.5", "02.25", "03", "04.123456", "05"].map((second, index) => ({
    created_at: `2026-01-02T00:00:${second}Z`,
    id: `r${index + 1}`,
    words: `Reply ${index + 1}`,
  }));
  const ids = (shown: readonly AskReplySeen[]) => shown.map(({ id }) => id);
  const marked = baseLayout(five, {
    read_through: "2026-01-02T00:00:02.250000Z",
    reply_at: null,
    unread: true,
  });
  const read = baseLayout(five, {
    read_through: "2026-01-02T00:00:05Z",
    reply_at: null,
    unread: false,
  });
  const unread = baseLayout(five, {
    read_through: "2026-01-01T00:00:00Z",
    reply_at: null,
    unread: true,
  });

  expect([marked.folded, ids(marked.shown)]).toEqual([2, ["r3", "r4", "r5"]]);
  expect([read.folded, ids(read.shown)]).toEqual([3, ["r4", "r5"]]);
  expect([unread.folded, ids(unread.shown)]).toEqual([0, ["r1", "r2", "r3", "r4", "r5"]]);
});

test("an ask's read gives each reply's display-tree words, and the reader's rows give the thread's row", () => {
  const body = {
    replies: [
      {
        body: "**Hello** world",
        body_tree: {
          content: [
            {
              content: [
                { marks: [{ type: "strong" }], text: "Hello", type: "text" },
                { text: " world", type: "text" },
              ],
              type: "paragraph",
            },
          ],
          type: "doc",
        },
        created_at: "2026-01-02T00:00:01Z",
        id: "c1",
      },
      { body: "Plain body", body_tree: null, created_at: "2026-01-02T00:00:02Z", id: "c2" },
    ],
  };

  expect(askThreadOf(body)).toEqual({
    replies: [
      { created_at: "2026-01-02T00:00:01Z", id: "c1", words: "Hello  world" },
      { created_at: "2026-01-02T00:00:02Z", id: "c2", words: "Plain body" },
    ],
  });
  expect(askThreadOf({ ask: {} })).toBeNull();
  const rows = {
    rows: [
      {
        read_through: "2026-01-02T00:00:00Z",
        reply: { created_at: "2026-01-02T00:00:02Z" },
        thread_id: "c1",
        unread: true,
      },
    ],
  };
  expect(threadRowOf(rows, "c1")).toEqual({
    read_through: "2026-01-02T00:00:00Z",
    reply_at: "2026-01-02T00:00:02Z",
    unread: true,
  });
  expect(threadRowOf(rows, "other")).toBeNull();
});

test("comment, issue-message and Agent reads keep their root and only their own replies", () => {
  const root = { body: "Root words", created_at: "2026-01-02T00:00:00Z", id: "root" };
  const reply = { body: "Reply words", created_at: "2026-01-02T00:00:01Z", id: "reply" };
  const want = [
    {
      id: "root",
      read: {
        replies: [{ created_at: reply.created_at, id: "reply", words: "Reply words" }],
        root: { created_at: root.created_at, id: "root", words: "Root words" },
      },
    },
  ];
  expect(
    threadReadsOf("http://dispatch.test/api/v1/comments/root", { comment: root, replies: [reply] })
  ).toEqual(want);
  expect(
    threadReadsOf("http://dispatch.test/api/v1/issues/CORE-1/messages/root", {
      message: root,
      replies: [reply],
    })
  ).toEqual(want);
  expect(
    threadReadsOf("http://dispatch.test/api/v1/agents/planner/messages?root=root", [
      { message: root, replies: [reply] },
    ])
  ).toEqual(want);
  expect(
    threadReadsOf("http://dispatch.test/api/v1/issues/CORE-1/comments", [
      { comment: root, replies: [reply] },
    ])
  ).toEqual([]);
  expect(
    threadReadsOf("http://dispatch.test/api/v1/agents/planner/messages?root=absent", [
      { message: root, replies: [reply] },
    ])
  ).toEqual([]);
});

test("an Agent fold uses the row's unread reply IDs rather than a session timestamp", () => {
  const seen = threadRowOf(
    {
      rows: [
        {
          kind: "agent",
          read_through: null,
          reply: { created_at: row.reply_at },
          thread_id: "agent-root",
          unread: true,
          unread_reply_ids: ["ask-reply-3", "ask-reply-5"],
        },
      ],
    },
    "agent-root"
  );
  expect(seen).toEqual({
    ...row,
    read_through: null,
    unread_reply_ids: ["ask-reply-3", "ask-reply-5"],
  });
  if (seen === null) throw new Error("the fixture has no Agent row");
  expect(baseLayout(replies.slice(0, 5), seen)).toEqual({ folded: 2, shown: replies.slice(2, 5) });
});

for (const kind of ["issue-comment", "agent"] as const) {
  for (const move of VIEW_MOVES) {
    test(`${kind} ${move} uses the same mark, fold, movement and state judgement as the ask`, () => {
      const root = { created_at: "2026-01-01T00:00:00Z", id: "root", words: "Root words" };
      const record = moveRecord(move, {
        ask: "root",
        askRead: { replies, root },
        kind,
        readMarks:
          move !== "End"
            ? []
            : kind === "agent"
              ? [{ replyIds: ["ask-reply-1", "ask-reply-2"], session: "planner" }]
              : [{ readThrough: row.reply_at, thread: "root" }],
        readTarget: {
          id: "ask-reply-335",
          top: move === "End" ? 0 : 1_000,
          bottom: move === "End" ? 600 : 1_600,
          height: 600,
          clipTop: 0,
          clipBottom: 800,
          viewportHeight: 800,
        },
        readObservedMs: 1_100,
        seedReplies: ["root", ...replies.map(({ id }) => id)],
        session: kind === "agent" ? "planner" : undefined,
        threadRow:
          kind === "agent"
            ? { ...row, read_through: null, unread_reply_ids: ["ask-reply-1", "ask-reply-2"] }
            : row,
      });
      const withRoot = (view: ThreadView | null) =>
        view === null
          ? null
          : {
              ...view,
              drawn: view.drawn + 1,
              replies: [
                { id: "root", inView: false, index: 0, text: "Root words" },
                ...view.replies.map((reply) => ({ ...reply, index: reply.index + 1 })),
              ],
            };
      const complete = {
        ...record,
        atInput: withRoot(record.atInput),
        atMark: withRoot(record.atMark),
        frames: record.frames.map((frame) => ({ ...frame, thread: withRoot(frame.thread) })),
        settledView: withRoot(record.settledView),
      };
      expect(judgeMove(complete)).toEqual([]);
      const first = complete.frames[0];
      if (first === undefined || complete.atInput === null)
        throw new Error("the fixture has no input frame");
      const broken = {
        ...complete,
        control: true,
        dropped: [...VIEW_FLUSH_LISTENERS],
        frames: [
          {
            ...first,
            thread: {
              ...complete.atInput,
              standInsInView: 1,
              tailInView: true,
            },
          },
        ],
      };
      expect(judgeMove(broken)).toContain("frame 1: stand-in in view");
    });
  }
}

test("the serialized page reader sees comment and Agent roots, body words, normal folds and gaps", async () => {
  const page = new Window();
  try {
    page.document.body.innerHTML = `
      <main data-inbox-pane-scroller>
        <section data-inbox-thread="root">
          <article data-inbox-thread-turn="root"><p>Alice · yesterday</p><div>Root words</div></article>
          <button aria-controls="older" aria-expanded="false">Show 2 earlier replies</button>
          <div id="older" hidden>
            <article data-inbox-thread-turn="folded"><p>Planner</p><div>Folded words</div></article>
          </div>
          <article data-inbox-thread-turn="reply"><p>Planner · New</p><div>Reply words</div></article>
          <div data-inbox-open-later></div>
        </section>
      </main>`;
    const place = page.document.querySelector("[data-inbox-open-later]");
    if (place === null) throw new Error("the fixture has no stand-in");
    for (const element of page.document.querySelectorAll("*")) {
      Object.defineProperty(element, "getBoundingClientRect", {
        configurable: true,
        value: () => ({
          bottom:
            element === place
              ? 4_000
              : element.matches('[data-inbox-thread-turn="reply"]')
                ? 2_500
                : 768,
          height: 768,
          left: 0,
          right: 600,
          top: element === place ? 2_500 : 0,
          width: 600,
        }),
      });
    }
    new Function("window", "document", DRAWN_THREAD_SCRIPT)(page, page.document);
    const installed: unknown = Reflect.get(page, "__drawnThread");
    if (typeof installed !== "function") throw new Error("DRAWN_THREAD_SCRIPT installed no reader");
    const read = (result: unknown, every: boolean): ThreadView =>
      Reflect.apply(installed, page, [result, every]);
    const result = page.document.querySelector("[data-inbox-thread]");
    if (result === null) throw new Error("the fixture has no thread");
    const view = read(result, true);
    expect(view).toMatchObject({
      drawn: 2,
      folds: [{ count: 2, open: false }],
      pendingInView: 0,
      rawInView: 0,
      replies: [
        { id: "root", inView: true, index: 0, text: "Root words" },
        { id: "reply", inView: true, index: 1, text: "Reply words" },
      ],
      standIns: 1,
      standInsInView: 0,
      tailInView: false,
    });
    result
      .querySelector('[data-inbox-thread-turn="reply"] > div')
      ?.setAttribute("data-markdown-pending", "");
    result
      .querySelector('[data-inbox-thread-turn="root"] > div')
      ?.setAttribute("data-markdown-fallback", "");
    Object.defineProperty(place, "getBoundingClientRect", {
      value: () => ({
        bottom: 1_000,
        height: 500,
        left: 0,
        right: 600,
        top: 500,
        width: 600,
      }),
    });
    expect(read(result, true)).toMatchObject({
      pendingInView: 1,
      rawInView: 1,
      standInsInView: 1,
      tailInView: true,
    });
  } finally {
    await page.happyDOM.abort();
  }
});

test("response bodies stay unread until the post-mark callback is drained", async () => {
  expect(typeof pressRecords.deferredResponseBody).toBe("function");
  const response = new Response('{"id":"selected-thread"}');
  let retained: unknown;
  const read = pressRecords.deferredResponseBody(
    response,
    (body) => {
      retained = body;
    },
    () => {
      throw new Error("a valid body was reported unavailable");
    }
  );
  expect(response.bodyUsed).toBe(false);
  expect(retained).toBeUndefined();
  await read();
  expect(response.bodyUsed).toBe(true);
  expect(retained).toEqual({ id: "selected-thread" });
});

test("a deferred body that cannot be decoded is recorded and fails the movement proof", async () => {
  let failure: unknown;
  await pressRecords.deferredResponseBody(
    new Response("{"),
    () => undefined,
    (error) => {
      failure = error;
    }
  )();
  expect(failure).toBeInstanceOf(Error);
  expect(
    judgeMove(
      moveRecord("End", {
        bodyErrors: [{ error: "invalid JSON", url: "http://dispatch.test/api/v1/asks/ask-1" }],
      })
    )
  ).toContain("body proof unavailable: http://dispatch.test/api/v1/asks/ask-1: invalid JSON");
});

function bodyReadsInResponseListeners(source: string): { listeners: number; reads: string[] } {
  const file = ts.createSourceFile("collector.ts", source, ts.ScriptTarget.Latest, true);
  const found: string[] = [];
  let listeners = 0;
  const visit = (node: ts.Node, listening: boolean) => {
    const event = ts.isCallExpression(node) ? node.arguments[0] : undefined;
    const listener =
      ts.isCallExpression(node) &&
      ts.isPropertyAccessExpression(node.expression) &&
      node.expression.name.text === "on" &&
      event !== undefined &&
      ts.isStringLiteral(event) &&
      event.text === "response";
    if (listener) listeners += 1;
    if (
      listening &&
      ts.isCallExpression(node) &&
      ts.isPropertyAccessExpression(node.expression) &&
      ["body", "json", "text"].includes(node.expression.name.text)
    ) {
      const { line } = file.getLineAndCharacterOfPosition(node.getStart());
      found.push(`${line + 1}:${node.expression.getText(file)}`);
    }
    ts.forEachChild(node, (child) => visit(child, listening || listener));
  };
  visit(file, false);
  return { listeners, reads: found };
}

test("no response listener starts a CDP body read while its press or move is armed", () => {
  for (const file of [
    "inbox-open-press.multiprocess.e2e.ts",
    "inbox-ask-view-moves.multiprocess.e2e.ts",
  ]) {
    const source = readFileSync(fileURLToPath(new URL(`../${file}`, import.meta.url)), "utf8");
    const candidate =
      process.env.INBOX_BODY_READ_CONTROL === "eager"
        ? `page.on("response", response => response.json());\n${source}`
        : source;
    const scanned = bodyReadsInResponseListeners(candidate);
    expect(scanned.listeners, file).toBeGreaterThan(0);
    expect(scanned.reads, file).toEqual([]);
  }
  expect(
    bodyReadsInResponseListeners(
      'page.on("response", (response) => { pending.push(response.json().then(record)); });'
    )
  ).toEqual({ listeners: 1, reads: ["1:response.json"] });
});

test("an intersecting Agent tail below the normal dwell threshold owes no read mark", () => {
  const record = moveRecord("End", {
    kind: "agent",
    session: "planner",
    readMarks: [],
    readTarget: {
      id: "ask-reply-335",
      top: -300,
      bottom: 400,
      height: 700,
      clipTop: 0,
      clipBottom: 700,
      viewportHeight: 700,
    },
    readObservedMs: 1_100,
    threadRow: { ...row, read_through: null, unread_reply_ids: replies.map(({ id }) => id) },
  });
  expect(judgeMove(record)).toEqual([]);
});

test("draining post-mark bodies finishes callbacks added by the drained reads", async () => {
  expect(typeof pressRecords.drainResponseBodies).toBe("function");
  const first = new Response('{"id":"first"}');
  const later = new Response('{"id":"later"}');
  const retained: unknown[] = [];
  const reads: (() => Promise<void>)[] = [
    pressRecords.deferredResponseBody(
      first,
      (body) => {
        retained.push(body);
        reads.push(
          pressRecords.deferredResponseBody(
            later,
            (next) => {
              retained.push(next);
            },
            () => {
              throw new Error("a valid later body was reported unavailable");
            }
          )
        );
      },
      () => {
        throw new Error("a valid first body was reported unavailable");
      }
    ),
  ];
  expect(first.bodyUsed).toBe(false);
  expect(later.bodyUsed).toBe(false);
  await pressRecords.drainResponseBodies(reads);
  expect(retained).toEqual([{ id: "first" }, { id: "later" }]);
  expect(reads).toEqual([]);
});

test("the read-target collector retains the watch box and its pane clip, not just intersection", async () => {
  const page = new Window();
  try {
    Object.defineProperty(page, "innerHeight", { value: 900 });
    page.document.body.innerHTML = `
      <main id="pane" style="overflow-y: auto">
        <section style="overflow-y: visible">
          <div id="watch" style="overflow-y: visible"><article data-inbox-thread-turn="newest">Words</article></div>
        </section>
      </main>`;
    const pane = page.document.getElementById("pane");
    const watch = page.document.getElementById("watch");
    const result = page.document.querySelector("section");
    if (pane === null || watch === null || result === null)
      throw new Error("missing geometry fixture");
    Object.defineProperty(pane, "clientHeight", { value: 720 });
    Object.defineProperty(pane, "getBoundingClientRect", {
      value: () => ({ top: 0, bottom: 720, height: 720 }),
    });
    Object.defineProperty(watch, "getBoundingClientRect", {
      value: () => ({ top: -300, bottom: 400, height: 700 }),
    });
    new Function("window", "document", pressRecords.READ_TARGET_SCRIPT)(page, page.document);
    const read: unknown = Reflect.get(page, "__readTarget");
    if (typeof read !== "function") throw new Error("no installed read-target collector");
    const target = Reflect.apply(read, page, [result, "newest"]);
    expect(target).toEqual({
      id: "newest",
      top: -300,
      bottom: 400,
      height: 700,
      clipTop: 0,
      clipBottom: 720,
      viewportHeight: 720,
    });
    expect(pressRecords.readTargetIsReadable(target)).toBe(false);
    expect(pressRecords.readTargetIsReadable({ ...target, top: -175, bottom: 525 })).toBe(true);
  } finally {
    await page.happyDOM.abort();
  }
});

test("a readable Agent tail still needs its mark and missing dwell evidence cannot pass", () => {
  const ids = replies.map(({ id }) => id);
  const record = moveRecord("End", {
    kind: "agent",
    session: "planner",
    readMarks: [{ replyIds: ids, session: "planner" }],
    readTarget: {
      id: "ask-reply-335",
      top: -175,
      bottom: 525,
      height: 700,
      clipTop: 0,
      clipBottom: 700,
      viewportHeight: 700,
    },
    readObservedMs: 1_100,
    threadRow: { ...row, read_through: null, unread_reply_ids: ids },
  });
  expect(judgeMove(record)).toEqual([]);
  expect(
    judgeMove({ ...record, readMarks: [] }).some((problem) =>
      problem.startsWith("read marks differ from the base")
    )
  ).toBe(true);
  expect(judgeMove({ ...record, readTarget: null })).toContain(
    "no geometry of the newest turn's read target"
  );
  expect(judgeMove({ ...record, readObservedMs: 999 })).toContain(
    "read marks not observed for the normal one-second dwell"
  );
});

test("tall-target container dwell matches useDwell for pane-clipped replies and overflow: clip", async () => {
  expect(
    pressRecords.readTargetIsReadable({
      id: "tall",
      top: 0,
      bottom: 1_461,
      height: 1_461,
      clipTop: 0,
      clipBottom: 519,
      viewportHeight: 519,
    })
  ).toBe(true);
  expect(
    pressRecords.readTargetIsReadable({
      id: "tall",
      top: -1_261,
      bottom: 200,
      height: 1_461,
      clipTop: 0,
      clipBottom: 519,
      viewportHeight: 519,
    })
  ).toBe(false);
  const page = new Window();
  try {
    Object.defineProperty(page, "innerHeight", { value: 720 });
    page.document.body.innerHTML = `
      <main id="pane" style="overflow-y: auto">
        <div id="clipper" style="overflow-y: clip">
          <section style="overflow-y: visible">
            <div id="watch" style="overflow-y: visible"><article data-inbox-thread-turn="newest">Words</article></div>
          </section>
        </div>
      </main>`;
    const pane = page.document.getElementById("pane");
    const clipper = page.document.getElementById("clipper");
    const watch = page.document.getElementById("watch");
    const result = page.document.querySelector("section");
    if (pane === null || clipper === null || watch === null || result === null)
      throw new Error("missing clip fixture");
    Object.defineProperty(pane, "clientHeight", { value: 519 });
    Object.defineProperty(pane, "getBoundingClientRect", {
      value: () => ({ top: 0, bottom: 519, height: 519 }),
    });
    Object.defineProperty(clipper, "clientHeight", { value: 300 });
    Object.defineProperty(clipper, "getBoundingClientRect", {
      value: () => ({ top: 0, bottom: 300, height: 300 }),
    });
    Object.defineProperty(watch, "getBoundingClientRect", {
      value: () => ({ top: 0, bottom: 1_461, height: 1_461 }),
    });
    new Function("window", "document", pressRecords.READ_TARGET_SCRIPT)(page, page.document);
    const read: unknown = Reflect.get(page, "__readTarget");
    if (typeof read !== "function") throw new Error("no installed read-target collector");
    const target = Reflect.apply(read, page, [result, "newest"]);
    expect(target).toEqual({
      id: "newest",
      top: 0,
      bottom: 1_461,
      height: 1_461,
      clipTop: 0,
      clipBottom: 300,
      viewportHeight: 519,
    });
    expect(pressRecords.readTargetIsReadable(target)).toBe(false);
  } finally {
    await page.happyDOM.abort();
  }
});

test("Agent read-mark comparison checks exact duplicate-free reply ID sets regardless of order", () => {
  const ids = replies.map(({ id }) => id);
  const base = moveRecord("End", {
    kind: "agent",
    session: "planner",
    readMarks: [{ replyIds: [...ids].reverse(), session: "planner" }],
    readTarget: {
      id: "ask-reply-335",
      top: 0,
      bottom: 200,
      height: 200,
      clipTop: 0,
      clipBottom: 700,
      viewportHeight: 700,
    },
    readObservedMs: 1_100,
    threadRow: { ...row, read_through: null, unread_reply_ids: ids },
  });
  expect(judgeMove(base)).toEqual([]);
  expect(
    judgeMove({
      ...base,
      readMarks: [{ replyIds: [...ids.slice(0, -1), ids[0] ?? ""], session: "planner" }],
    }).some((problem) => problem.startsWith("read marks differ from the base"))
  ).toBe(true);
});

test("the negative control's End fails when dropping view-flush leaves the pane short of its real end", () => {
  const control = moveRecord("End", {
    control: true,
    dropped: [...VIEW_FLUSH_LISTENERS],
    settledView: view(335, [120, 121], true, { scrollTop: 45_000, scrollEnd: 90_000 }),
  });
  expect(judgeMove(control)).toEqual(["End left the pane short of its end"]);
});
