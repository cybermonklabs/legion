import { expect, test } from "bun:test";
import {
  type AskReplySeen,
  askThreadOf,
  baseLayout,
  drawnIsReply,
  judgeMove,
  type MoveRecord,
  type ThreadRowSeen,
  type ThreadView,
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
  expect(judgeMove(moveRecord("End", { askRead: null }))).toEqual(["no ask read"]);
  expect(judgeMove(moveRecord("End", { threadRow: null }))).toEqual(["no Inbox row"]);
  expect(
    judgeMove(moveRecord("End", { seedReplies: replies.slice(1).map(({ id }) => id) }))
  ).toEqual(["ask read differs from the seed: 335 replies read where the seed holds 334"]);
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
