/** @stack real its claim is what a reader sees and holds while moving through long Inbox
 *  threads at the page's own open mark in the built web app against the real server, whose RUM
 *  mark only a two-process stack serves */
/*
 * An answered ask, a comment thread and an Agent conversation, each with 335 replies,
 * beside the Inbox list at 1440 px, moved at the page's own `dispatch.inbox.open` mark by End
 * and PageDown in the pane and one wheel turn over it, each from a fresh open in a context of its
 * own. A staged thread draws its first replies and the rest in the frames after; each move is made
 * while some are still undrawn, which the row requires (`judgeMove`).
 *
 * The page's first script wraps the RUM SDK's `addAction`, as `inbox-open-press` does, and reads
 * the thread at the mark in that same task (`drawnThread`, `inbox-open-press-record.ts`). From the
 * mark it holds every animation-frame callback the page asks for, so no staged frame draws more
 * replies before the move; the driver writes a draft into that thread's own composer, as its input
 * event does, puts the focus on the pane, and makes the move. A listener of the row's own, which
 * runs before any of the page's, reads the thread and lets the held frames go as the input reaches
 * the page, and the row reads the thread and what the reader holds at every frame after it until
 * the pane has stood still for `STILL_FRAMES` frames. The page's thread read mark is answered 204
 * without reaching the server, so the reader's row stays as the seed left it for the next move.
 *
 * It runs only where `INBOX_ASK_MOVES` says how: `on` runs the page as built, and `no-view-flush`,
 * the negative control, drops the listeners a staged thread draws every reply from at a reader's
 * view input (`VIEW_FLUSH_LISTENERS`) before the page's own scripts run. The control must break
 * the completed thread's navigation or show deferred content in view; merely missing the staged
 * interval proves neither. Each move's record is `<move>.json` under the row's output directory.
 */

import { writeFileSync } from "node:fs";
import type { DatadogRum } from "@datadog/browser-rum-slim";
import type { Browser, Response as PlaywrightResponse } from "@playwright/test";

import { DWELL_MS } from "../web/src/features/shell/useDwell";
import { INBOX_OPEN_LATER_ATTRIBUTE } from "../web/src/lib/inbox-open-end";
import { setLiveSessions } from "./agents";
import {
  createComment,
  createIssue,
  createProject,
  getAsk,
  getComment,
  listAgentMessages,
  listMyReplies,
} from "./api";
import {
  type AskThreadSeen,
  BOUND_MS,
  DRAWN_THREAD_SCRIPT,
  deferredResponseBody,
  drainResponseBodies,
  judgeMove,
  LAYOUTS,
  MARK_PRESSED_SINCE_SCRIPT,
  type MoveRecord,
  READ_TARGET_SCRIPT,
  type ReadTarget,
  readTargetIsReadable,
  type ThreadRowSeen,
  type ThreadView,
  threadReadsOf,
  threadRowOf,
  VIEW_MOVES,
  type ViewFrame,
  type ViewMove,
  type ViewState,
} from "./inbox-open-press-record";
import {
  agentRowId,
  asSession,
  replyRowId,
  seedAgentThread,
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
/** How long the page must have sent no read before the press. */
const QUIET_MS = 1_500;
/** How many frames the pane must stand still for, and the most frames a move is followed for. */
const STILL_FRAMES = 20;
const MOST_FRAMES = 600;
const DRAFT = "A reply the reader keeps while the thread moves.";

/** What the page's first script keeps of a move (`instrument`). */
interface MovesState {
  target: string | null;
  composer: string;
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
  readTarget: ReadTarget | null;
  dropped: string[];
  lastRequest: number;
  readState: () => ViewState;
  whenHeld: () => Promise<void>;
}
declare global {
  interface Window {
    __moves: MovesState;
    __drawnThread: (result: Element, every: boolean) => ThreadView | null;
    __readTarget: (result: Element, id: string) => ReadTarget | null;
    DD_RUM?: DatadogRum;
  }
}

/** The page's own record of a move, from its first script on. */
function instrument({
  control,
  composer,
  mostFrames,
  newest,
  stillFrames,
}: {
  composer: string;
  control: boolean;
  mostFrames: number;
  newest: string;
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
    composer,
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
      draft: target()?.querySelector<HTMLTextAreaElement>(state.composer)?.value ?? null,
      focusKept: state.focus !== null && document.activeElement === state.focus,
      item: new URL(location.href).searchParams.get("item"),
      selection: String(getSelection() ?? ""),
    }),
    settled: false,
    settledView: null,
    readTarget: null,
    target: null,
    whenHeld: () => {
      const { promise, resolve } = Promise.withResolvers<void>();
      let same = 0;
      let last = -1;
      let frames = 0;
      const tick = () => {
        frames += 1;
        const drawn = thread(false)?.drawn ?? -1;
        same = drawn === last ? same + 1 : 1;
        last = drawn;
        if (same >= stillFrames || frames >= mostFrames) resolve();
        else nativeFrame(tick);
      };
      nativeFrame(tick);
      return promise;
    },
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
  // started at or after the press (`markPressedSince`).
  let api: DatadogRum | undefined;
  Object.defineProperty(window, "DD_RUM", {
    configurable: true,
    get: () => api,
    set: (value: DatadogRum) => {
      const addAction = value.addAction.bind(value);
      value.addAction = (name, context) => {
        const fields = (context ?? {}) as Record<string, unknown>;
        if (
          name === "dispatch.inbox.open" &&
          state.mark === null &&
          state.press !== null &&
          window.__markPressedSince(performance.now(), fields, state.press)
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
      const result = target();
      state.readTarget = result === null ? null : window.__readTarget(result, newest);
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
  // Staging registers capture listeners for a press, a touch and a wheel on the scroller in this
  // order, the touch and wheel blocking, then one for keys on the window, then a scroll listener
  // on the scroller. The opening hold takes passive capture listeners for a press, a wheel, a
  // touch and a key, in another order, so a run is held back until its order and options show
  // whose it is, and given back when it is not staging's.
  const stagingRun = ["pointerdown", "touchstart", "wheel"];
  let pending: { target: EventTarget; args: Parameters<EventTarget["addEventListener"]> }[] = [];
  let awaiting: "run" | "keydown" | "scroll" = "run";
  const giveBack = () => {
    for (const { target, args } of pending) addListener.apply(target, args);
    pending = [];
  };
  EventTarget.prototype.addEventListener = function (
    this: EventTarget,
    type: string,
    listener: EventListenerOrEventListenerObject | null,
    options?: boolean | AddEventListenerOptions
  ) {
    const expected = awaiting;
    awaiting = "run";
    const scroller =
      this === window ||
      (this instanceof Element && this.matches("[data-inbox-pane-scroller], [data-margin-sheet]"));
    const given: AddEventListenerOptions =
      typeof options === "object" && options !== null ? options : {};
    const taking = given.capture === true && given.passive === true;
    const staging = given.capture === true && given.passive === (type === "pointerdown");
    if (
      scroller &&
      staging &&
      type === stagingRun[pending.length] &&
      (pending.length === 0 || pending[0].target === this)
    ) {
      if (pending.length === 0) queueMicrotask(giveBack);
      pending.push({ args: [type, listener, options], target: this });
      if (pending.length < stagingRun.length) return;
      for (const { args } of pending) state.dropped.push(args[0]);
      pending = [];
      awaiting = "keydown";
      return;
    }
    giveBack();
    if (expected === "keydown" && this === window && taking && type === "keydown") {
      state.dropped.push(type);
      awaiting = "scroll";
      return;
    }
    if (
      expected === "scroll" &&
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

type MoveKind = NonNullable<MoveRecord["kind"]>;

interface LongThread {
  readonly kind: MoveKind;
  readonly thread: string;
  readonly row: string;
  readonly drawn: string;
  readonly composer: string;
  readonly decoy: string;
  readonly decoyDrawn: string;
  readonly replies: readonly string[];
}

async function seedLongThread(kind: MoveKind): Promise<LongThread> {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: PROJECT, name: "Inbox view moves" });
  const issue = await createIssue({
    assignee: "alice",
    force: true,
    project: PROJECT,
    title: `A long ${kind} thread`,
  });
  let thread: string;
  let address: string;
  let body: unknown;
  let count: number;
  if (kind === "answered-ask") {
    thread = await seedAskThread(issue.key, "Which way does the long thread go?", replyBody(1));
    await tenAtATime(334, (index) =>
      createComment(issue.key, { ask_id: thread, body: replyBody(index + 2) }, asSession())
    );
    address = `/api/v1/asks/${thread}`;
    body = await getAsk(thread);
    count = 335;
  } else if (kind === "issue-comment") {
    thread = await seedCommentThread(issue.key, replyBody(0), replyBody(1));
    await tenAtATime(334, (index) =>
      createComment(issue.key, { body: replyBody(index + 2), reply_to: thread }, asSession())
    );
    address = `/api/v1/comments/${thread}`;
    body = await getComment(thread);
    count = 336;
  } else {
    thread = await seedAgentThread({
      body: replyBody(0),
      // A short final reply fits whole above the tall Agent composer, so End proves a live dwell mark.
      replies: Array.from({ length: 335 }, (_, index) =>
        index === 334
          ? "Reply 335 of the long thread: short enough to dwell above the Agent composer."
          : replyBody(index + 1)
      ),
    });
    address = `/api/v1/agents/${encodeURIComponent(THREAD_SESSION.session_id)}/messages`;
    body = await listAgentMessages(THREAD_SESSION.session_id);
    count = 336;
  }
  const read = threadReadsOf(`http://seed.test${address}`, body).find(
    ({ id }) => id === thread
  )?.read;
  if (read === undefined) throw new Error(`the seed read holds no ${kind} thread ${thread}`);
  const replies = [
    ...(read.root === undefined ? [] : [read.root.id]),
    ...read.replies.map(({ id }) => id),
  ];
  if (replies.length !== count)
    throw new Error(`${kind} holds ${replies.length} turns, expected ${count}`);
  const decoyIssue = await createIssue({ project: PROJECT, title: "A small decoy" });
  const decoy = await seedCommentThread(
    decoyIssue.key,
    "A small thread the Inbox opens at.",
    "The decoy's reply."
  );
  await expect
    .poll(
      async () => {
        const listed =
          (await listMyReplies({ kind: ["reply", "agent"], state: "inbox" })).rows ?? [];
        return [thread, decoy].every((id) => listed.some((row) => row.thread_id === id));
      },
      { message: "alice's Inbox lists the long thread and the decoy", timeout: 60_000 }
    )
    .toBe(true);
  return {
    composer:
      kind === "answered-ask"
        ? "[data-ask-thread] textarea"
        : kind === "agent"
          ? "[data-inbox-agent-composer] textarea"
          : "textarea",
    decoy: replyRowId(decoy),
    decoyDrawn: `#inbox-pane [data-inbox-thread="${decoy}"]`,
    drawn: `#inbox-pane [data-inbox-thread="${thread}"]`,
    kind,
    replies,
    row: kind === "agent" ? agentRowId(thread) : replyRowId(thread),
    thread,
  };
}

async function moveAtMark(browser: Browser, seed: LongThread, move: ViewMove): Promise<MoveRecord> {
  const newest = seed.replies.at(-1);
  if (newest === undefined) throw new Error("the seed has no newest turn");
  const context = await browser.newContext({ viewport: LAYOUTS.desktop });
  await signIn(context, "alice");
  await context.addInitScript({ content: DRAWN_THREAD_SCRIPT });
  await context.addInitScript({ content: READ_TARGET_SCRIPT });
  await context.addInitScript({ content: MARK_PRESSED_SINCE_SCRIPT });
  await context.addInitScript(instrument, {
    control,
    composer: seed.composer,
    mostFrames: MOST_FRAMES,
    newest,
    stillFrames: STILL_FRAMES,
  });
  const page = await context.newPage();
  const reads: (() => Promise<void>)[] = [];
  const threads: { at: number; read: AskThreadSeen }[] = [];
  const rows: { at: number; row: ThreadRowSeen }[] = [];
  const bodyErrors: { url: string; error: string }[] = [];
  const failed = (url: URL) => (error: unknown) => {
    bodyErrors.push({
      error: error instanceof Error ? error.message : String(error),
      url: url.href,
    });
  };
  page.on("response", (response: PlaywrightResponse) => {
    if (response.request().method() !== "GET" || !response.ok()) return;
    const url = new URL(response.url());
    const path = url.pathname;
    const at = Date.now();
    if (
      path !== "/api/v1/me/replies" &&
      /^\/api\/v1\/(?:asks\/|comments\/|agents\/[^/]+\/messages$|issues\/[^/]+\/messages\/)/.test(
        path
      )
    ) {
      reads.push(
        deferredResponseBody(
          response,
          (body: unknown) => {
            const timing = response.request().timing();
            const read = threadReadsOf(url.href, body).find(({ id }) => id === seed.thread)?.read;
            if (read !== undefined)
              threads.push({ at: timing.startTime + timing.responseEnd, read });
          },
          failed(url)
        )
      );
    } else if (path === "/api/v1/me/replies") {
      reads.push(
        deferredResponseBody(
          response,
          (body: unknown) => {
            const row = threadRowOf(body, seed.thread);
            if (row !== null) rows.push({ at, row });
          },
          failed(url)
        )
      );
    }
  });
  // The marks the page writes from the press on: the decoy it opened at is marked before.
  const readMarks: MoveRecord["readMarks"][number][] = [];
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
  await page.route("**/api/v1/me/agents/*/state", async (route) => {
    const request = route.request();
    if (request.method() !== "PUT") return route.fallback();
    if (Date.now() >= clickedAt) {
      const body = request.postDataJSON() as { read_replies?: unknown };
      readMarks.push({
        replyIds: Array.isArray(body.read_replies) ? body.read_replies : [],
        session: decodeURIComponent(new URL(request.url()).pathname.split("/").at(-2) ?? ""),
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
      // One staged batch React was already rendering at the mark still lands; the move follows it.
      await page.evaluate(() => window.__moves.whenHeld());
      // The draft is written as the box's own input event writes it, with no key: a key reaches
      // the staging's listener, and typing scrolls the box into view, either of which would draw
      // the rest of the thread before the move.
      await page.evaluate(
        ({ drawn, draft, composer }: { drawn: string; draft: string; composer: string }) => {
          const boxes = document
            .querySelector(drawn)
            ?.querySelectorAll<HTMLTextAreaElement>(composer);
          const box = boxes?.[0];
          if (box === undefined || boxes?.length !== 1)
            throw new Error("the thread has no unique composer");
          Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")?.set?.call(
            box,
            draft
          );
          box.dispatchEvent(new Event("input", { bubbles: true }));
        },
        { composer: seed.composer, draft: DRAFT, drawn: seed.drawn }
      );
      // The held frames keep this layout until the input, so one read aims it.
      const aim = await page.evaluate(
        ({ drawn, standIn }: { drawn: string; standIn: string }) => {
          const state = window.__moves;
          const result = document.querySelector(drawn);
          const scroller = result?.closest<HTMLElement>("[data-inbox-pane-scroller]") ?? null;
          if (scroller === null) throw new Error("the selected thread has no pane scroller");
          scroller.focus({ preventScroll: true });
          if (document.activeElement !== scroller) throw new Error("the pane did not take focus");
          state.focus = scroller;
          state.before = state.readState();
          state.armedInput = true;
          const box = scroller.getBoundingClientRect();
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
    await drainResponseBodies(reads);
    const threadRow = rows.filter((read) => read.at < clickedAt).at(-1)?.row ?? null;
    // The move ended above, so this one read returns its finished, final record.
    const seen = await page.evaluate(() => {
      const {
        atInput,
        atMark,
        before,
        dropped,
        frames,
        input,
        mark,
        readTarget,
        settled,
        settledView,
      } = window.__moves;
      return {
        atInput,
        atMark,
        before,
        dropped,
        frames,
        input,
        mark,
        readTarget,
        settled,
        settledView,
        timeOrigin: performance.timeOrigin,
      };
    });
    const owesMark =
      seed.kind === "answered-ask" ||
      (seen.readTarget !== null && readTargetIsReadable(seen.readTarget));
    const readStarted = performance.now();
    const minimum = seed.kind === "answered-ask" ? 0 : DWELL_MS + 50;
    const deadline = readStarted + DWELL_MS + 5_000;
    while (
      marked &&
      threadRow?.unread === true &&
      (performance.now() - readStarted < minimum ||
        (owesMark && readMarks.length === 0 && performance.now() < deadline))
    ) {
      // An absence must be observed through the same full second as the page's dwell.
      await pause(100);
    }
    await drainResponseBodies(reads);
    return {
      ...seen,
      ask: seed.thread,
      askRead:
        threads
          .filter(
            (read) =>
              read.at <=
              (seen.mark === null ? Number.POSITIVE_INFINITY : seen.timeOrigin + seen.mark.at)
          )
          .at(-1)?.read ?? null,
      control,
      bodyErrors,
      kind: seed.kind,
      session: seed.kind === "agent" ? THREAD_SESSION.session_id : undefined,
      move,
      readMarks,
      readObservedMs: performance.now() - readStarted,
      seedReplies: seed.replies,
      threadRow,
    };
  } finally {
    await context.close();
  }
}

for (const kind of ["answered-ask", "issue-comment", "agent"] as const) {
  // SLOW(>=2s): each row seeds its long thread, then opens three fresh contexts and follows every movement frame through the newest turn's read dwell.
  test(`a long ${kind} moved by End, PageDown and a wheel at its open mark draws only its read's replies in place and keeps the reader's focus, row, draft and read mark`, async ({
    browser,
  }, testInfo) => {
    test.skip(setting === undefined, "only a command that sets INBOX_ASK_MOVES runs this");
    test.setTimeout(300_000);
    const seed = await seedLongThread(kind);
    const problems: Partial<Record<ViewMove, string[]>> = {};
    for (const move of VIEW_MOVES) {
      const record = await moveAtMark(browser, seed, move);
      const path = testInfo.outputPath(`${move}.json`);
      writeFileSync(path, JSON.stringify(record, null, 1));
      await testInfo.attach(move, { contentType: "application/json", path });
      problems[move] = judgeMove(record);
      expect(
        problems[move],
        `${kind} ${move} must reach input before deferred work finishes, including in the control`
      ).not.toContain("nothing left to draw at the input");
      if (!control && kind !== "answered-ask" && move === "End") {
        expect(
          record.readTarget != null && readTargetIsReadable(record.readTarget),
          `${kind} End must exercise a live >=75% readable newest turn`
        ).toBe(true);
      }
    }
    if (control) {
      // The control passes only where dropping the view flush breaks End, which shows the row
      // can see what that flush keeps.
      expect(
        problems.End?.some(
          (problem) =>
            problem === "End left the pane short of its end" ||
            problem.includes("stand-in in view") ||
            problem.includes("undrawn replies in view")
        ),
        `${kind} control must break End navigation or expose deferred content (${JSON.stringify(problems.End)})`
      ).toBe(true);
      return;
    }
    expect(problems, "each move's problems (judgeMove)").toEqual({
      End: [],
      PageDown: [],
      wheel: [],
    });
  });
}
