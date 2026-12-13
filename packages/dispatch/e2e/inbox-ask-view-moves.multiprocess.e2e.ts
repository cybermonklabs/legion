/** @stack real its claim is what a reader sees and holds while moving through an answered ask's
 *  335-reply thread at the page's own open mark, frame by frame, in the built web app against the
 *  real server, whose RUM mark only a two-process stack serves */
/*
 * An answered ask whose thread is as long as production's longest (335 replies), opened beside
 * the Inbox list at 1440 px, and moved at the page's own `dispatch.inbox.open` mark by each of End
 * and PageDown in the pane and one wheel turn over it, each from a fresh open in a context of its
 * own. A staged thread draws its first replies and the rest in the frames after; each move is made
 * while some are still undrawn, which the row requires (`judgeMove`).
 *
 * The page's first script wraps the RUM SDK's `addAction`, as `inbox-open-press` does, and reads
 * the thread at the mark in that same task (`drawnThread`, `inbox-open-press-record.ts`). From the
 * mark it holds every animation-frame callback the page asks for, so no staged frame draws more
 * replies before the move; the driver then writes a draft into the ask's reply box, as its input
 * event does, puts the focus on the pane, and makes the move. A listener of the row's own, which
 * runs before any of the page's, reads the thread and lets the held frames go as the input reaches
 * the page, and the row reads the thread and what the reader holds at every frame after it until
 * the pane has stood still for `STILL_FRAMES` frames. The page's thread read mark is answered 204
 * without reaching the server, so the reader's row stays as the seed left it for the next move.
 *
 * It runs only where `INBOX_ASK_MOVES` says how: `on` runs the page as built, and `no-view-flush`,
 * the negative control, drops the listeners a staged thread draws every reply from at a reader's
 * view input (`VIEW_FLUSH_LISTENERS`) before the page's own scripts run, and must fail the row: End
 * then shows the stand-in, or the place of undrawn replies, in a frame. Each move's record is
 * `<move>.json` under the row's output directory.
 */

import { writeFileSync } from "node:fs";
import type { DatadogRum } from "@datadog/browser-rum-slim";
import type { Browser, Response as PlaywrightResponse } from "@playwright/test";

import { DWELL_MS } from "../web/src/features/shell/useDwell";
import { INBOX_OPEN_LATER_ATTRIBUTE } from "../web/src/lib/timing-contract";
import { setLiveSessions } from "./agents";
import { createComment, createIssue, createProject, getAsk, listMyReplies } from "./api";
import {
  type AskThreadSeen,
  askThreadOf,
  BOUND_MS,
  DRAWN_THREAD_SCRIPT,
  judgeMove,
  LAYOUTS,
  type MoveRecord,
  type ThreadRowSeen,
  type ThreadView,
  threadRowOf,
  VIEW_MOVES,
  type ViewFrame,
  type ViewMove,
  type ViewState,
} from "./inbox-open-press-record";
import {
  asSession,
  replyRowId,
  seedAskThread,
  seedCommentThread,
  THREAD_SESSION,
} from "./inbox-threads";
import { pause } from "./issue-layout-seed-support";
import { tenAtATime } from "./scale-seed";
import { expect, test } from "./test";
import { signIn } from "./users";

const setting = process.env.INBOX_ASK_MOVES || undefined;
if (setting !== undefined && setting !== "on" && setting !== "no-view-flush") {
  throw new Error(`INBOX_ASK_MOVES ${setting} is not on or no-view-flush`);
}
const control = setting === "no-view-flush";

const PROJECT = "MOVES";
/** Production's longest answered ask's thread. */
const REPLIES = 335;
/** How long the page must have sent no read before the press. */
const QUIET_MS = 1_500;
/** How many frames the pane must stand still for, and the most frames a move is followed for. */
const STILL_FRAMES = 20;
const MOST_FRAMES = 600;
const DRAFT = "A reply the reader keeps while the thread moves.";

/** What the page's first script keeps of a move (`instrument`). */
interface MovesState {
  target: string | null;
  armed: boolean;
  press: number | null;
  mark: { at: number; context: Record<string, unknown> } | null;
  atMark: ThreadView | null;
  holding: boolean;
  focus: Element | null;
  before: ViewState | null;
  armedInput: boolean;
  input: { at: number; type: string; key: string | null } | null;
  atInput: ThreadView | null;
  frames: ViewFrame[];
  done: boolean;
  settled: boolean;
  settledView: ThreadView | null;
  dropped: string[];
  lastRequest: number;
  readState: () => ViewState;
}
declare global {
  interface Window {
    __moves: MovesState;
    __drawnThread: (result: Element, every: boolean) => ThreadView | null;
    DD_RUM?: DatadogRum;
  }
}

/** The page's own record of a move, from its first script on. */
function instrument({
  control,
  mostFrames,
  stillFrames,
}: {
  control: boolean;
  mostFrames: number;
  stillFrames: number;
}): void {
  const addListener = EventTarget.prototype.addEventListener;
  const nativeFrame = window.requestAnimationFrame.bind(window);
  const nativeCancel = window.cancelAnimationFrame.bind(window);
  const target = () => (state.target === null ? null : document.querySelector(state.target));
  const thread = (every: boolean) => {
    const result = target();
    return result === null ? null : window.__drawnThread(result, every);
  };
  const state: MovesState = {
    armed: false,
    armedInput: false,
    atInput: null,
    atMark: null,
    before: null,
    done: false,
    dropped: [],
    focus: null,
    frames: [],
    holding: false,
    input: null,
    lastRequest: performance.now(),
    mark: null,
    press: null,
    readState: () => ({
      draft:
        target()?.querySelector<HTMLTextAreaElement>("[data-ask-thread] textarea")?.value ?? null,
      focusKept: state.focus !== null && document.activeElement === state.focus,
      item: new URL(location.href).searchParams.get("item"),
      selection: String(getSelection() ?? ""),
    }),
    settled: false,
    settledView: null,
    target: null,
  };
  window.__moves = state;

  // Every frame callback the page asks for runs through here, so the mark can hold those not yet
  // run until the reader's input: no staged frame draws more replies between the mark and the move.
  const waiting = new Map<number, number>();
  const held = new Map<number, FrameRequestCallback>();
  let next = 0;
  const schedule = (id: number, callback: FrameRequestCallback) => {
    waiting.set(
      id,
      nativeFrame((time) => {
        waiting.delete(id);
        if (state.holding) held.set(id, callback);
        else callback(time);
      })
    );
  };
  window.requestAnimationFrame = (callback) => {
    next += 1;
    schedule(next, callback);
    return next;
  };
  window.cancelAnimationFrame = (id) => {
    const native = waiting.get(id);
    if (native !== undefined) nativeCancel(native);
    waiting.delete(id);
    held.delete(id);
  };

  new PerformanceObserver((list) => {
    if (list.getEntries().some((entry) => entry.name.includes("/api/"))) {
      state.lastRequest = performance.now();
    }
  }).observe({ buffered: true, type: "resource" });

  // The RUM SDK sets `window.DD_RUM` once it loads; its `addAction` is the call every mark of the
  // page makes (`rumMark`, `lib/rum.ts`). The press's own mark is the first for an open that
  // started at or after the press.
  let api: DatadogRum | undefined;
  Object.defineProperty(window, "DD_RUM", {
    configurable: true,
    get: () => api,
    set: (value: DatadogRum) => {
      const addAction = value.addAction.bind(value);
      value.addAction = (name, context) => {
        const fields = (context ?? {}) as Record<string, unknown>;
        const pressToMark = fields.press_to_mark_ms;
        if (
          name === "dispatch.inbox.open" &&
          state.mark === null &&
          state.press !== null &&
          typeof pressToMark === "number" &&
          performance.now() - pressToMark >= state.press - 2
        ) {
          state.mark = { at: performance.now(), context: JSON.parse(JSON.stringify(fields)) };
          state.atMark = thread(true);
          state.holding = typeof fields.duration_ms === "number";
        }
        addAction(name, context);
      };
      api = value;
    },
  });

  addListener.call(
    window,
    "pointerdown",
    (event) => {
      if (event.isTrusted && state.armed && state.press === null) state.press = event.timeStamp;
    },
    { capture: true }
  );
  const sample = () => {
    state.frames.push({ at: performance.now(), state: state.readState(), thread: thread(false) });
    const latest = state.frames.slice(-stillFrames);
    const still =
      latest.length === stillFrames &&
      latest.every(
        (frame) =>
          frame.thread?.scrollTop === latest[0]?.thread?.scrollTop &&
          frame.thread?.drawn === latest[0]?.thread?.drawn
      );
    if (still || state.frames.length >= mostFrames) {
      state.settled = still;
      state.settledView = thread(true);
      state.done = true;
      return;
    }
    nativeFrame(sample);
  };
  const moved = (event: Event) => {
    if (!event.isTrusted || !state.armedInput || state.input !== null) return;
    const key = event instanceof KeyboardEvent ? event.key : null;
    if (event.type === "keydown" && key !== "End" && key !== "PageDown") return;
    state.input = { at: event.timeStamp, key, type: event.type };
    state.atInput = thread(true);
    state.holding = false;
    for (const [id, callback] of held) schedule(id, callback);
    held.clear();
    nativeFrame(sample);
  };
  addListener.call(window, "keydown", moved, { capture: true });
  addListener.call(window, "wheel", moved, { capture: true, passive: true });

  if (!control) return;
  // The negative control: the staging's view-input listeners, by how `useStagedReplies` adds them
  // (`AskThread.tsx`): a press, a touch and a wheel on the thread's scroller and a key on the
  // window, each cancellable and on the capture phase, which no other listener of the page is, and
  // the scroll listener it adds on that scroller next.
  let afterKey = false;
  EventTarget.prototype.addEventListener = function (
    this: EventTarget,
    type: string,
    listener: EventListenerOrEventListenerObject | null,
    options?: boolean | AddEventListenerOptions
  ) {
    const follows = afterKey;
    afterKey = false;
    const scroller =
      this === window ||
      (this instanceof Element && this.matches("[data-inbox-pane-scroller], [data-margin-sheet]"));
    const given: AddEventListenerOptions =
      typeof options === "object" && options !== null ? options : {};
    const taking = given.capture === true && given.passive === false;
    if (scroller && taking && ["pointerdown", "touchstart", "wheel"].includes(type)) {
      state.dropped.push(type);
      return;
    }
    if (this === window && taking && type === "keydown") {
      state.dropped.push(type);
      afterKey = true;
      return;
    }
    if (
      follows &&
      scroller &&
      type === "scroll" &&
      given.passive === true &&
      given.capture !== true
    ) {
      state.dropped.push(type);
      return;
    }
    addListener.call(this, type, listener, options);
  };
}

/** A reply of the long thread: a first line that names it, two paragraphs of words and a list. */
function replyBody(number: number): string {
  const words = ["ledger", "mirror", "window", "replay", "lease", "clock", "batch", "shard"];
  const paragraph = (part: number) =>
    Array.from({ length: 150 }, (_, at) => words[(number * 7 + part * 13 + at * 5) % words.length])
      .join(" ")
      .concat(".");
  return [
    `Reply ${number} of the long thread: it stays where the reader left it.`,
    paragraph(1),
    paragraph(2),
    `- Note ${number} of the thread.\n- One more line under it.`,
  ].join("\n\n");
}

interface LongAsk {
  readonly ask: string;
  readonly row: string;
  readonly drawn: string;
  readonly decoy: string;
  readonly decoyDrawn: string;
  /** The ask's reply IDs as the API read them once seeded, oldest first. */
  readonly replies: readonly string[];
}

/** Alice's answered ask with the session's 335 replies under it, and a small decoy thread on
 *  another issue that the Inbox opens at, so the press opens the ask rather than finding it open. */
async function seedLongAsk(): Promise<LongAsk> {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: PROJECT, name: "Inbox view moves" });
  const issue = await createIssue({
    assignee: "alice",
    force: true,
    project: PROJECT,
    title: "An answered ask as long as production's longest",
  });
  const ask = await seedAskThread(issue.key, "Which way does the long thread go?", replyBody(1));
  await tenAtATime(REPLIES - 1, (index) =>
    createComment(issue.key, { ask_id: ask, body: replyBody(index + 2) }, asSession())
  );
  const decoyIssue = await createIssue({ project: PROJECT, title: "A small decoy" });
  const decoy = await seedCommentThread(
    decoyIssue.key,
    "A small thread the Inbox opens at.",
    "The decoy's reply."
  );
  const replies = ((await getAsk(ask)).replies ?? []).map(({ id }) => id);
  if (replies.length !== REPLIES) {
    throw new Error(`the ask holds ${replies.length} replies where the seed wrote ${REPLIES}`);
  }
  await expect
    .poll(
      async () => {
        const listed = (await listMyReplies({ kind: ["reply"], state: "inbox" })).rows ?? [];
        return [ask, decoy].every((id) => listed.some((row) => row.thread_id === id));
      },
      { message: "alice's Inbox lists the ask and the decoy", timeout: 60_000 }
    )
    .toBe(true);
  return {
    ask,
    decoy: replyRowId(decoy),
    decoyDrawn: `#inbox-pane [data-inbox-thread="${decoy}"]`,
    drawn: `#inbox-pane [data-inbox-thread="${ask}"]`,
    replies,
    row: replyRowId(ask),
  };
}

/** Opens the long ask in a fresh context and makes `move` at its mark: its record. */
async function moveAtMark(browser: Browser, seed: LongAsk, move: ViewMove): Promise<MoveRecord> {
  const context = await browser.newContext({ viewport: LAYOUTS.desktop });
  await signIn(context, "alice");
  await context.addInitScript({ content: DRAWN_THREAD_SCRIPT });
  await context.addInitScript(instrument, {
    control,
    mostFrames: MOST_FRAMES,
    stillFrames: STILL_FRAMES,
  });
  const page = await context.newPage();
  const reads: Promise<void>[] = [];
  const asks: AskThreadSeen[] = [];
  const rows: { at: number; row: ThreadRowSeen }[] = [];
  page.on("response", (response: PlaywrightResponse) => {
    if (response.request().method() !== "GET" || !response.ok()) return;
    const path = new URL(response.url()).pathname;
    const at = Date.now();
    if (path === `/api/v1/asks/${seed.ask}`) {
      reads.push(
        response.json().then(
          (body: unknown) => {
            const thread = askThreadOf(body);
            if (thread !== null) asks.push(thread);
          },
          () => undefined
        )
      );
    } else if (path === "/api/v1/me/replies") {
      reads.push(
        response.json().then(
          (body: unknown) => {
            const row = threadRowOf(body, seed.ask);
            if (row !== null) rows.push({ at, row });
          },
          () => undefined
        )
      );
    }
  });
  // The marks the page writes from the press on: the decoy it opened at is marked before.
  const readMarks: { readThrough: string | null; thread: string }[] = [];
  let clickedAt = Number.POSITIVE_INFINITY;
  await page.route("**/api/v1/me/threads/*/read", async (route) => {
    const request = route.request();
    if (request.method() !== "PUT") return route.fallback();
    const readThrough = (request.postDataJSON() as { read_through?: unknown } | null)?.read_through;
    if (Date.now() >= clickedAt) {
      readMarks.push({
        readThrough: typeof readThrough === "string" ? readThrough : null,
        thread: new URL(request.url()).pathname.split("/").at(-2) ?? "",
      });
    }
    await route.fulfill({ status: 204 });
  });
  try {
    await page.goto(`/?assignee=everyone&item=${encodeURIComponent(seed.decoy)}`);
    await page.locator(seed.decoyDrawn).waitFor({ timeout: 60_000 });
    const row = page.locator(`[data-inbox-row="${seed.row}"]`);
    await row.waitFor({ timeout: 60_000 });
    await page.waitForFunction(
      (quietMs: number) => performance.now() - window.__moves.lastRequest > quietMs,
      QUIET_MS,
      { polling: 250, timeout: 60_000 }
    );
    await page.evaluate((drawn: string) => {
      window.__moves.target = drawn;
      window.__moves.armed = true;
    }, seed.drawn);
    clickedAt = Date.now();
    await row.locator("time").first().click();
    const marked = await page
      .waitForFunction(() => window.__moves.mark !== null, undefined, {
        polling: 50,
        timeout: BOUND_MS + 3_000,
      })
      .then(
        () => true,
        () => false
      );
    if (marked) {
      // The draft is written as the box's own input event writes it, with no key: a key reaches
      // the staging's listener, and typing scrolls the box into view, either of which would draw
      // the rest of the thread before the move.
      await page.evaluate(
        ({ drawn, draft }: { drawn: string; draft: string }) => {
          const box = document
            .querySelector(drawn)
            ?.querySelector<HTMLTextAreaElement>("[data-ask-thread] textarea");
          if (box === null || box === undefined) return;
          Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")?.set?.call(
            box,
            draft
          );
          box.dispatchEvent(new Event("input", { bubbles: true }));
        },
        { draft: DRAFT, drawn: seed.drawn }
      );
      // The held frames keep this layout until the input, so one read aims it.
      const aim = await page.evaluate(
        ({ drawn, standIn }: { drawn: string; standIn: string }) => {
          const state = window.__moves;
          const result = document.querySelector(drawn);
          const scroller = result?.closest<HTMLElement>("[data-inbox-pane-scroller]") ?? null;
          scroller?.focus({ preventScroll: true });
          state.focus = document.activeElement;
          state.before = state.readState();
          state.armedInput = true;
          const box = scroller?.getBoundingClientRect();
          if (box === undefined) return null;
          // One wheel turn that brings the first undrawn reply's place to the middle of the pane.
          const place = result?.querySelector(standIn)?.getBoundingClientRect();
          return {
            delta: (place?.top ?? box.bottom) - box.top + box.height / 2,
            x: box.left + box.width / 2,
            y: box.top + box.height / 2,
          };
        },
        { drawn: seed.drawn, standIn: `[${INBOX_OPEN_LATER_ATTRIBUTE}]` }
      );
      if (move !== "wheel") {
        await page.keyboard.press(move);
      } else if (aim !== null) {
        await page.mouse.move(aim.x, aim.y);
        await page.mouse.wheel(0, aim.delta);
      }
      // A move whose input never reached the page leaves `input` null, which its judgement names.
      await page
        .waitForFunction(() => window.__moves.done, undefined, { polling: 100, timeout: 30_000 })
        .catch(() => undefined);
    }
    await Promise.all(reads);
    const threadRow = rows.filter((read) => read.at < clickedAt).at(-1)?.row ?? null;
    // The base marks an unread row read once its thread has filled the pane for the dwell.
    const deadline = Date.now() + DWELL_MS + 5_000;
    while (marked && threadRow?.unread === true && readMarks.length === 0) {
      if (Date.now() > deadline) break;
      await pause(100);
    }
    const seen = await page.evaluate(() => {
      const { atInput, atMark, before, dropped, frames, input, mark, settled, settledView } =
        window.__moves;
      return { atInput, atMark, before, dropped, frames, input, mark, settled, settledView };
    });
    await Promise.all(reads);
    return {
      ...seen,
      ask: seed.ask,
      askRead: asks.at(-1) ?? null,
      control,
      move,
      readMarks,
      seedReplies: seed.replies,
      threadRow,
    };
  } finally {
    await context.close();
  }
}

// SLOW(>=2s): it writes a 335-reply thread through the API, then opens it three times, following each move frame by frame until the pane stands still and waiting out the read mark's one-second dwell.
test("a long answered ask moved by End, PageDown and a wheel at its open mark draws only its read's replies in place and keeps the reader's focus, row, draft and read mark", async ({
  browser,
}, testInfo) => {
  test.skip(setting === undefined, "only a command that sets INBOX_ASK_MOVES runs this");
  test.setTimeout(300_000);
  const seed = await seedLongAsk();
  const problems: Partial<Record<ViewMove, string[]>> = {};
  for (const move of VIEW_MOVES) {
    const record = await moveAtMark(browser, seed, move);
    const path = testInfo.outputPath(`${move}.json`);
    writeFileSync(path, JSON.stringify(record, null, 1));
    await testInfo.attach(move, { contentType: "application/json", path });
    problems[move] = judgeMove(record);
  }
  expect(problems, `each move's problems (judgeMove), control ${control}`).toEqual({
    End: [],
    PageDown: [],
    wheel: [],
  });
});
