import { writeFile } from "node:fs/promises";
import type { Browser, BrowserContext, Page, TestInfo } from "@playwright/test";
import {
  type ConversationObservation,
  FROZEN_THREAD_BASE,
  type ParityRecord,
  REPLY_PAIR_UPDATES,
  type ReplyCalibrationPair,
  type ReplyPairKey,
  type ReplyPairKind,
  type ReplyUpdate,
  type ReplyUpdatePair,
  replyPairDifferences,
  type Surface,
  summarizeCalibration,
  type Turn,
} from "./acceptance/inbox-thread-parity-compare";
import {
  baseUrl,
  createArtifactComment,
  createComment,
  createMessage,
  deleteComment,
  deleteMessage,
  editComment,
  editMessage,
  listAgentMessages,
  replyToMessageDelivery,
} from "./api";
import { apiPinCookie, pagePinCookie } from "./harness-processes";
import { type ParitySeed, type ParityThread, seedThreadParity } from "./inbox-thread-parity-seed";
import {
  type ControlledPaintPair,
  controlledPaintPair,
  holdConversationEvents,
  launchPaintBrowsers,
  measureNativePaint,
  normalizedJson,
  openParityThread,
  PAINT_BROWSER_FLAGS,
  PAINT_FRAME_INTERVAL_MS,
  type PaintStages,
  paintStages,
  type ReadStart,
  threadSelector,
  writeParity,
} from "./inbox-thread-parity-snapshot";
import { THREAD_SESSION } from "./inbox-threads";
import { expect } from "./test";
import { signIn } from "./users";

type Build = "a" | "b";
type EventHold = Awaited<ReturnType<typeof holdConversationEvents>>;

const READ_MARK_WRITES = [
  "**/api/v1/me/threads/*/read",
  "**/api/v1/me/inbox/read",
  "**/api/v1/me/documents/*/read",
  "**/api/v1/me/agents/*/state",
];
const EVENT_ACTIONS: Record<ReplyUpdate, string> = {
  add: "created",
  edit: "edited",
  delete: "deleted",
};

interface ReplyFixture {
  kind: ReplyPairKind;
  fixture: number;
  thread: ParityThread;
  aliases: Record<string, string>;
  pair: ControlledPaintPair;
  events: readonly [EventHold, EventHold];
}

interface ReplyChange {
  selector: string;
  row: string;
  root: string;
  update: ReplyUpdate;
  text: string;
  previous: string | null;
}

interface ReplyWitnessWindow extends Window {
  __paintWitness?: {
    read: () => {
      matches: boolean;
      contentAt: number | null;
      observation: ConversationObservation;
      rect: { x: number; y: number; width: number; height: number } | null;
      change: { shown: boolean; inView: boolean };
    };
    stop: () => void;
  };
  __threadParity?: { read: () => Surface };
}

interface ReplyDeliveryTrace {
  sockets: { at: number; id: string; type: string }[];
  timers: {
    id: number;
    at: number;
    delay: number;
    event: string | null;
    firedAt: number | null;
  }[];
  fetches: {
    at: number;
    path: string;
    event: string | null;
    timer: number | null;
    headersAt: number | null;
  }[];
}

async function traceReplyDelivery(page: Page): Promise<void> {
  await page.addInitScript(() => {
    const trace: ReplyDeliveryTrace = { sockets: [], timers: [], fetches: [] };
    Object.defineProperty(window, "__replyDeliveryTrace", { value: trace });
    let activeEvent: string | null = null;
    let activeTimer: number | null = null;
    const Socket = window.WebSocket;
    window.WebSocket = new Proxy(Socket, {
      construct(target, args, newTarget) {
        const socket = Reflect.construct(target, args, newTarget) as WebSocket;
        if (new URL(socket.url, location.href).pathname === "/ws/live")
          socket.addEventListener("message", (message) => {
            const frame = JSON.parse(String(message.data)) as {
              type: string;
              id?: string;
              event?: { type: string };
            };
            if (frame.type !== "event") return;
            activeEvent = `${frame.event?.type ?? ""}:${frame.id ?? ""}`;
            trace.sockets.push({
              at: Date.now(),
              id: frame.id ?? "",
              type: frame.event?.type ?? "",
            });
            queueMicrotask(() => {
              activeEvent = null;
            });
          });
        return socket;
      },
    });
    const schedule = window.setTimeout.bind(window);
    window.setTimeout = ((handler: TimerHandler, delay?: number, ...args: unknown[]) => {
      if (typeof handler !== "function" || (delay ?? 0) > 1_000)
        return schedule(handler, delay, ...args);
      const record: ReplyDeliveryTrace["timers"][number] = {
        id: 0,
        at: Date.now(),
        delay: delay ?? 0,
        event: activeEvent,
        firedAt: null,
      };
      record.id = schedule(
        (...values: unknown[]) => {
          record.firedAt = Date.now();
          activeTimer = record.id;
          try {
            return handler.apply(window, values);
          } finally {
            activeTimer = null;
          }
        },
        delay,
        ...args
      );
      trace.timers.push(record);
      return record.id;
    }) as typeof window.setTimeout;
    window.fetch = new Proxy(window.fetch, {
      apply(target, receiver, args: Parameters<typeof window.fetch>) {
        const [input, init] = args;
        const method = init?.method ?? (input instanceof Request ? input.method : "GET");
        const url = new URL(input instanceof Request ? input.url : String(input), location.href);
        if (method.toUpperCase() !== "GET" || !url.pathname.startsWith("/api/"))
          return Reflect.apply(target, receiver, args);
        const record: ReplyDeliveryTrace["fetches"][number] = {
          at: Date.now(),
          path: url.pathname,
          event: activeEvent,
          timer: activeTimer,
          headersAt: null,
        };
        trace.fetches.push(record);
        const answer = Reflect.apply(target, receiver, args) as Promise<Response>;
        void answer.then(
          () => {
            record.headersAt = Date.now();
          },
          () => undefined
        );
        return answer;
      },
    });
  });
}

/** The GET reads that refresh `thread` in either build: the base's owner-wide comment or message
 *  list, the candidate's focused read, an ask's read and the agent conversation list. */
function isThreadRead(thread: ParityThread): (url: URL) => boolean {
  const paths = new Set<string>();
  if (thread.storage === "ask") paths.add(`/api/v1/asks/${thread.id}`);
  else if (thread.kind === "agent")
    paths.add(`/api/v1/agents/${THREAD_SESSION.session_id}/messages`);
  else if (thread.storage === "message") {
    paths.add(`/api/v1/issues/${thread.issue}/messages`);
    paths.add(`/api/v1/issues/${thread.issue}/messages/${thread.id}`);
  } else {
    paths.add(`/api/v1/comments/${thread.id}`);
    if (thread.issue !== null) paths.add(`/api/v1/issues/${thread.issue}/comments`);
    if (thread.artifact !== null) paths.add(`/api/v1/artifacts/${thread.artifact}/comments`);
  }
  return (url) => paths.has(url.pathname);
}

/** Leaves every read mark the page writes unanswered, so the reader's marks stay as seeded on
 *  both pages through every pair and neither page draws a refused mark's notice. */
async function leaveReadMarksUnanswered(page: Page): Promise<void> {
  for (const pattern of READ_MARK_WRITES)
    await page.route(pattern, (route) => {
      if (route.request().method() === "GET") return route.fallback();
    });
}

async function writeChange(
  thread: ParityThread,
  update: ReplyUpdate,
  body: string,
  reply: string | null
): Promise<string> {
  const writer = { login: "bob" };
  if (update !== "add") {
    if (reply === null) throw new Error(`a reply ${update} has no reply to change`);
    if (thread.storage === "message") {
      if (update === "edit") await editMessage(reply, { body }, writer);
      else await deleteMessage(reply, writer);
    } else if (update === "edit") await editComment(reply, { body }, writer);
    else await deleteComment(reply, writer);
    return reply;
  }
  if (thread.kind === "agent") {
    await replyToMessageDelivery(
      thread.id,
      { attempt: 1, body },
      { id: THREAD_SESSION.session_id, kind: "session" },
      { followUp: true }
    );
    const read = (await listAgentMessages(THREAD_SESSION.session_id)).find(
      (entry) => entry.message.id === thread.id
    );
    const added = read?.replies?.find((entry) => entry.body === body);
    if (added === undefined) throw new Error("the agent's delivery callback stored no reply");
    return added.id;
  }
  if (thread.storage === "message") {
    if (thread.issue === null) throw new Error("an issue message has no issue owner");
    return (await createMessage(thread.issue, { body, in_reply_to: thread.id }, writer)).id;
  }
  const input =
    thread.storage === "ask" ? { ask_id: thread.id, body } : { body, reply_to: thread.id };
  if (thread.artifact !== null)
    return (await createArtifactComment(thread.artifact, input, writer)).id;
  if (thread.issue === null) throw new Error("a comment thread has no owner");
  return (await createComment(thread.issue, input, writer)).id;
}

async function settledTurns(page: Page, selector: string): Promise<Turn[]> {
  let last = "";
  let turns: Turn[] = [];
  let waiting = "the thread was not read";
  await expect
    .poll(
      async () => {
        const state = await page.evaluate((selector) => {
          const host = window as ReplyWitnessWindow;
          const pane = document.querySelector('[data-testid="inbox-pane"]');
          const body = pane?.querySelector(selector);
          let waiting: string | null = null;
          if (pane === null) waiting = "the Inbox pane is absent";
          else if (body === null || body === undefined || !body.checkVisibility())
            waiting = "the thread is not drawn";
          else if (
            pane.querySelector(
              '[aria-busy="true"], [data-inbox-pane-early], [data-markdown-pending]'
            ) !== null
          )
            waiting = "the pane is still loading";
          else if (host.__threadParity === undefined) waiting = "the thread is not watched";
          return {
            waiting,
            turns: waiting === null ? (host.__threadParity?.read().turns ?? []) : [],
            top: body?.getBoundingClientRect().top ?? null,
          };
        }, selector);
        const json = JSON.stringify(state);
        const agreed = state.waiting === null && json === last;
        last = json;
        waiting = state.waiting ?? "the thread changed between two reads";
        turns = state.turns;
        return agreed;
      },
      { timeout: 30_000, message: "the paired thread settles" }
    )
    .toBe(true)
    .catch((error: unknown) => {
      throw new Error(`the paired thread never settled: ${waiting}`, { cause: error });
    });
  return turns;
}

async function prepareReplyWitness(
  page: Page,
  change: ReplyChange,
  aliases: Record<string, string>
): Promise<{ scroller: number[]; focus: number[]; room: number }> {
  return page.evaluate(
    async ({ change, aliases }) => {
      const host = window as ReplyWitnessWindow;
      host.__paintWitness?.stop();
      const whoami: unknown = await (await fetch("/auth/whoami")).json();
      const reader =
        whoami !== null && typeof whoami === "object" && "login" in whoami
          ? String(whoami.login)
          : "";
      const words = (node: Element) => {
        const copy = node.cloneNode(true) as Element;
        for (const time of copy.querySelectorAll("time")) time.remove();
        return (copy.textContent ?? "").replace(/\s+/g, " ").trim();
      };
      const pane = () => document.querySelector('[data-testid="inbox-pane"]');
      const bodies = () => [...(pane()?.querySelectorAll(change.selector) ?? [])];
      const turns = () => {
        const owners = bodies();
        return [
          ...(pane()?.querySelectorAll("[data-inbox-thread-turn], [data-reply]") ?? []),
        ].filter((node) => owners.some((body) => body === node || body.contains(node)));
      };
      const holding = (text: string) => turns().find((node) => words(node).includes(text));
      const box = (node: Element) => {
        const rect = node.getBoundingClientRect();
        return { x: rect.x, y: rect.y, width: rect.width, height: rect.height };
      };
      const bound = () =>
        pane()?.querySelector("[data-inbox-pane-scroller]")?.getBoundingClientRect();
      const inView = (rect: { x: number; y: number; width: number; height: number }) => {
        const scroller = bound();
        return (
          document.visibilityState === "visible" &&
          scroller !== undefined &&
          rect.width > 0 &&
          rect.height > 0 &&
          rect.y >= Math.max(0, scroller.top) &&
          rect.y + rect.height <= Math.min(innerHeight, scroller.bottom) &&
          rect.x >= Math.max(0, scroller.left) &&
          rect.x + rect.width <= Math.min(innerWidth, scroller.right)
        );
      };
      const focus =
        change.update === "add"
          ? turns().at(-1)
          : holding(change.update === "edit" ? (change.previous ?? "") : change.text);
      if (focus === undefined) throw new Error(`the ${change.update}'s place is not drawn`);
      focus.scrollIntoView({
        block: change.update === "add" ? "start" : "center",
        behavior: "instant",
      });
      const focused = box(focus);
      const scroller = bound();
      if (scroller === undefined) throw new Error("the Inbox pane has no scroller");
      const removed = change.update === "delete" ? focused : null;
      if (removed !== null && !inView(removed))
        throw new Error("comparative proof unavailable: the reply to delete is not drawn in view");
      const minimum = turns().length - (change.update === "delete" ? 1 : 0);
      const marker = document.createElement("div");
      marker.setAttribute("aria-hidden", "true");
      marker.style.cssText =
        "position:fixed;left:0;top:0;width:6px;height:6px;background:#ff0000;z-index:2147483647;pointer-events:none";
      document.body.append(marker);
      const alias = (id: string) => aliases[id] ?? id;
      let contentAt: number | null = null;
      let state: ReturnType<NonNullable<ReplyWitnessWindow["__paintWitness"]>["read"]>;
      const update = () => {
        const nodes = turns();
        const drawn = bodies().length > 0;
        const selected =
          document.querySelector(`[data-inbox-row="${change.row}"][data-inbox-selected="true"]`) !==
          null;
        const pending = bodies().some((body) => body.querySelector("[data-markdown-pending]"));
        const fold = [...(pane()?.querySelectorAll("button") ?? [])].find((button) =>
          /^Show (\d+ earlier repl(y|ies)|fewer replies)$/.test(words(button))
        );
        const target = change.update === "delete" ? undefined : holding(change.text);
        const rect = removed ?? (target === undefined ? null : box(target));
        const shown =
          change.update === "delete"
            ? holding(change.text) === undefined
            : target !== undefined &&
              target.querySelector("[data-markdown-pending]") === null &&
              (change.previous === null || holding(change.previous) === undefined);
        const visible = rect !== null && inView(rect);
        const matches =
          drawn && selected && !pending && nodes.length >= minimum && shown && visible;
        if (matches && contentAt === null) contentAt = Date.now();
        state = {
          matches,
          contentAt,
          rect,
          change: { shown, inView: visible },
          observation: {
            at: Date.now(),
            drawn: {
              reader,
              root: drawn ? alias(change.root) : null,
              selected,
              unavailable: selected && !pending && nodes.length === 0,
              pending,
              expanded: fold === undefined || fold.getAttribute("aria-expanded") === "true",
              turns: nodes.map((node, index) => {
                const deleted = node.querySelector("[data-post-deleted]") !== null;
                return {
                  id: alias(node.getAttribute("data-inbox-thread-turn") ?? `ask-reply/${index}`),
                  body: deleted ? "" : words(node),
                  deleted,
                  edited: /(^|\W)edited(\W|$)/.test(words(node)),
                  withdrawn: node.querySelector('[data-testid="agent-reply-withdrawn"]') !== null,
                  unread: node.hasAttribute("data-inbox-thread-unread"),
                };
              }),
            },
          },
        };
        const color = matches ? "rgb(0, 255, 0)" : "rgb(255, 0, 0)";
        if (marker.style.backgroundColor !== color) marker.style.backgroundColor = color;
      };
      const observer = new MutationObserver(update);
      observer.observe(document, {
        attributes: true,
        childList: true,
        characterData: true,
        subtree: true,
      });
      update();
      host.__paintWitness = {
        read: () => state,
        stop: () => {
          observer.disconnect();
          marker.remove();
        },
      };
      return {
        scroller: [scroller.top, scroller.bottom],
        focus: [focused.y, focused.y + focused.height],
        room: scroller.bottom - (focused.y + focused.height),
      };
    },
    { change, aliases }
  );
}

async function measureReplyUpdate(
  info: TestInfo,
  opened: ReplyFixture,
  update: ReplyUpdate,
  reply: string | null,
  readStart: ReadStart
): Promise<{ id: string; replyPair: ReplyUpdatePair; evidence: ParityRecord["evidence"] }> {
  const { pair, events, thread, aliases } = opened;
  const stage = `${opened.kind}/${opened.fixture}/${update}`;
  const key = `reply-${opened.kind}-${opened.fixture}-${update}`;
  const selector = threadSelector(thread);
  const label = `Paired ${opened.kind} reply ${opened.fixture}`;
  const text = `${label} ${update === "add" ? "added" : "edited"}.`;
  const previous = update === "edit" ? `${label} added.` : null;
  const before = await Promise.all(
    pair.pages.map((page, side) =>
      pair.stages.run(`${stage}/${side}/before`, () => settledTurns(page, selector), 35_000)
    )
  );
  for (const hold of events) hold.hold();
  let released = false;
  try {
    const mutatedAt = Date.now();
    const id = await pair.stages.run(
      `${stage}/write`,
      () => writeChange(thread, update, text, reply),
      15_000
    );
    const answeredAt = Date.now();
    const type = `${thread.storage === "message" ? "message" : "comment"}.${EVENT_ACTIONS[update]}`;
    const matching = (hold: EventHold) =>
      hold.events().filter((event) => event.type === type && event.message === id);
    const named = (hold: EventHold) => matching(hold).map((event) => `${event.type}:reply`);
    await pair.stages.run(
      `${stage}/events-held`,
      () =>
        expect
          .poll(() => events.every((hold) => named(hold).length > 0), { timeout: 10_000 })
          .toBe(true),
      12_000
    );
    const delivered = events.map(named);
    const arrivals = events.map((hold) => matching(hold).map((event) => event.arrivedAt));
    const held = events.map((hold) => hold.events());
    const deliveredAt: number[] = [];
    const focus = await Promise.all(
      pair.pages.map((page, side) =>
        pair.stages.run(`${stage}/${side}/witness-install`, () =>
          prepareReplyWitness(
            page,
            { selector, row: thread.row, root: thread.id, update, text, previous },
            aliases
          )
        )
      )
    );
    const measured = await pair.stages.run(
      `${stage}/measure`,
      () =>
        measureNativePaint(
          pair,
          () => {
            released = true;
            for (const [side, hold] of events.entries()) {
              hold.release();
              deliveredAt[side] = Date.now();
            }
          },
          info,
          key,
          readStart
        ),
      30_000
    );
    for (const side of [0, 1] as const) measured.applications[side].deliveredAt = deliveredAt[side];
    await writeFile(
      info.outputPath(`${key}-native.json`),
      JSON.stringify(normalizedJson(measured, aliases), null, 2)
    );
    const after = await Promise.all(
      pair.pages.map((page, side) =>
        pair.stages.run(`${stage}/${side}/after`, () => settledTurns(page, selector), 35_000)
      )
    );
    aliases[id] = `${opened.kind}/paired-${opened.fixture}`;
    const delivery = {
      reads: normalizedJson(pair.readActivity(), aliases),
      trace:
        process.env.DISPATCH_E2E_THREAD_REPLY_TRACE === "1"
          ? normalizedJson(
              await Promise.all(
                pair.pages.map((page) =>
                  page.evaluate(() => Reflect.get(window, "__replyDeliveryTrace") as unknown)
                )
              ),
              aliases
            )
          : null,
    };
    await writeFile(info.outputPath(`${key}-delivery.json`), JSON.stringify(delivery, null, 2));
    const named_ = (turns: Turn[]) =>
      turns.map((turn) => ({
        ...turn,
        id: aliases[turn.id] ?? turn.id,
        text: turn.text.replaceAll(id, aliases[id]),
      }));
    return {
      id,
      replyPair: {
        thread: opened.kind,
        update,
        reader: "alice",
        reply: aliases[id],
        text,
        mutatedAt,
        answeredAt,
        releasedAt: measured.releasedAt,
        selected: measured.applications[0],
        control: measured.applications[1],
        selectedEvents: delivered[0],
        controlEvents: delivered[1],
        arrivals: { selected: arrivals[0], control: arrivals[1] },
        before: { selected: named_(before[0]), control: named_(before[1]) },
        after: { selected: named_(after[0]), control: named_(after[1]) },
        nativePaint: { selected: measured.evidence[0], control: measured.evidence[1] },
        readSetup: measured.readSetup,
      },
      evidence: {
        focus: normalizedJson(focus, aliases),
        held: normalizedJson(held, aliases),
        latest: normalizedJson(measured.states, aliases),
        ...delivery,
      },
    };
  } finally {
    if (!released) for (const hold of events) hold.release();
  }
}

async function withPaintBrowsers<T>(
  stages: PaintStages,
  run: (native: readonly [Browser, Browser]) => Promise<T>
): Promise<T> {
  const native = await launchPaintBrowsers(stages);
  try {
    return await run(native);
  } finally {
    await stages
      .run(
        "browsers/close",
        () => Promise.all(native.map((browser) => browser.close())),
        5_000,
        true
      )
      .catch(() => undefined);
    await stages.save();
  }
}

async function seedWithWriter(browser: Browser, stages: PaintStages): Promise<ParitySeed> {
  const writer = await stages.run("seed/writer-context", () =>
    browser.newContext({ baseURL: baseUrl })
  );
  try {
    await stages.run("seed/writer-cookies", () =>
      writer.addCookies([
        { name: pagePinCookie, url: baseUrl, value: "a" },
        { name: apiPinCookie, url: baseUrl, value: "a" },
      ])
    );
    return await stages.run("seed/threads", () => seedThreadParity(writer, baseUrl), 45_000);
  } finally {
    await stages.run("seed/writer-close", () => writer.close(), 5_000, true).catch(() => undefined);
  }
}

/** Opens `kind`'s thread as alice on a page of each build, pages opened together so neither
 *  side's first reads start later, and runs `run` on the pair, closing it afterwards. */
async function withReplyFixture<T>(
  native: readonly [Browser, Browser],
  stages: PaintStages,
  builds: readonly [Build, Build],
  seed: ParitySeed,
  kind: ReplyPairKind,
  fixture: number,
  run: (opened: ReplyFixture) => Promise<T>
): Promise<T> {
  const thread = seed.threads[kind];
  const name = `${kind}/${fixture}`;
  const contexts: BrowserContext[] = [];
  const cleanupErrors: string[] = [];
  let pair: ControlledPaintPair | null = null;
  let outcome: { value: T } | { error: unknown } = {
    error: new Error("the reply fixture did not run"),
  };
  try {
    for (const side of [0, 1] as const) {
      const context = await stages.run(`${name}/${side}/context`, () =>
        native[side].newContext({ baseURL: baseUrl })
      );
      contexts.push(context);
      context.setDefaultTimeout(10_000);
      context.setDefaultNavigationTimeout(15_000);
      await stages.run(`${name}/${side}/cookies`, () =>
        context.addCookies([
          { name: pagePinCookie, url: baseUrl, value: builds[side] },
          { name: apiPinCookie, url: baseUrl, value: builds[side] },
        ])
      );
      await stages.run(`${name}/${side}/sign-in`, () => signIn(context, "alice"));
    }
    pair = await controlledPaintPair([contexts[0], contexts[1]], stages, isThreadRead(thread));
    const pages = pair.pages;
    const events = [
      await stages.run(`${name}/0/event-hold`, () => holdConversationEvents(pages[0])),
      await stages.run(`${name}/1/event-hold`, () => holdConversationEvents(pages[1])),
    ] as const;
    for (const [side, page] of pages.entries())
      await stages.run(`${name}/${side}/read-marks`, () => leaveReadMarksUnanswered(page));
    if (process.env.DISPATCH_E2E_THREAD_REPLY_TRACE === "1")
      await Promise.all(pages.map((page) => traceReplyDelivery(page)));
    await Promise.all(
      pages.map((page, side) =>
        stages.run(
          `${name}/${side}/open`,
          async () => {
            await page.goto("/?assignee=everyone");
            await openParityThread(page, seed, thread);
          },
          30_000
        )
      )
    );
    outcome = {
      value: await run({ kind, fixture, thread, aliases: { ...seed.aliases }, pair, events }),
    };
  } catch (error) {
    outcome = { error };
  } finally {
    if (pair !== null) {
      const stopping = pair;
      try {
        await stages.run(`${name}/paint-stop`, () => stopping.stop(), 12_000, true);
      } catch (error) {
        cleanupErrors.push(String(error));
      }
    }
    const closed = await Promise.allSettled(
      contexts.map((context, side) =>
        stages.run(`${name}/${side}/close`, () => context.close(), 5_000, true)
      )
    );
    cleanupErrors.push(
      ...closed.flatMap((result) => (result.status === "rejected" ? [String(result.reason)] : []))
    );
  }
  if ("error" in outcome) throw outcome.error;
  if (cleanupErrors.length > 0) throw new Error(cleanupErrors.join("\n"));
  return outcome.value;
}

/** The candidate/base pairs of `kind`: each reply update, measured in order on one fixture and
 *  written to `parity.json` as `reply-pair/<kind>/<update>`, including any recorded before a
 *  failure. */
export async function recordReplyPairs(
  browser: Browser,
  info: TestInfo,
  kind: ReplyPairKind,
  updates: readonly ReplyUpdate[] = REPLY_PAIR_UPDATES[kind]
): Promise<ParityRecord[]> {
  const stages = paintStages(info, "native-paint-stages", 150_000);
  const records: ParityRecord[] = [];
  try {
    await withPaintBrowsers(stages, async (native) => {
      const seed = await seedWithWriter(browser, stages);
      await withReplyFixture(native, stages, ["a", "b"], seed, kind, 1, async (opened) => {
        let reply: string | null = null;
        for (const update of updates) {
          const measured = await measureReplyUpdate(info, opened, update, reply, "scheduled");
          reply = measured.id;
          records.push({
            key: `reply-pair/${kind}/${update}`,
            replyPair: measured.replyPair,
            evidence: measured.evidence,
          });
        }
      });
    });
  } finally {
    if (records.length > 0) await writeParity(info, records);
  }
  return records;
}

/** The identical-build calibration of `kind`'s reply pairs: `fixtureCount` independent fixtures
 *  on the frozen base against itself, quiescent at each release. Every declared pair is kept,
 *  an incomplete one with its error. */
export async function calibrateReplyPairs(
  browser: Browser,
  info: TestInfo,
  kind: ReplyPairKind,
  fixtureCount: number,
  updates: readonly ReplyUpdate[] = REPLY_PAIR_UPDATES[kind]
): Promise<void> {
  const stages = paintStages(info, "native-paint-stages", fixtureCount === 1 ? 120_000 : 480_000);
  const pairs: ReplyCalibrationPair[] = [];
  const runtimes: unknown[] = [];
  const path = info.outputPath("paint-calibration.json");
  const currentReport = () => ({
    mode:
      fixtureCount === 1 ? "one-fixture-instrument-probe" : "identical-build-instrument-diagnostic",
    base: FROZEN_THREAD_BASE,
    declaredFixtures: fixtureCount,
    declaredPairKinds: fixtureCount * updates.length,
    flags: [...PAINT_BROWSER_FLAGS],
    frameIntervalMs: PAINT_FRAME_INTERVAL_MS,
    runtimes,
    pairs,
    summary: summarizeCalibration(pairs),
  });
  const saveReport = () => writeFile(path, JSON.stringify(currentReport(), null, 2));
  const incomplete = (fixture: number, error: unknown) => {
    for (const update of updates) {
      const pairKind: ReplyPairKey = `${kind}/${update}`;
      const recorded = pairs.find((pair) => pair.fixture === fixture && pair.kind === pairKind);
      if (recorded === undefined)
        pairs.push({
          fixture,
          kind: pairKind,
          complete: false,
          update: null,
          instrumentFailures: [],
          error: String(error),
        });
      else if (recorded.error === null) recorded.error = String(error);
    }
  };
  try {
    await withPaintBrowsers(stages, async (native) => {
      const seed = await seedWithWriter(browser, stages);
      for (let fixture = 1; fixture <= fixtureCount; fixture += 1) {
        try {
          await withReplyFixture(
            native,
            stages,
            ["b", "b"],
            seed,
            kind,
            fixture,
            async (opened) => {
              runtimes.push({
                fixture,
                version: opened.pair.version,
                browserVersion: opened.pair.browserVersion,
              });
              let reply: string | null = null;
              for (const update of updates) {
                const pairKind: ReplyPairKey = `${kind}/${update}`;
                const measured = await measureReplyUpdate(info, opened, update, reply, "quiescent");
                reply = measured.id;
                pairs.push({
                  fixture,
                  kind: pairKind,
                  complete:
                    measured.replyPair.selected.paintedFrame !== null &&
                    measured.replyPair.control.paintedFrame !== null,
                  update: measured.replyPair,
                  instrumentFailures: replyPairDifferences(measured.replyPair, pairKind).filter(
                    (failure) => !failure.includes("slower than")
                  ),
                  error: null,
                });
                await saveReport();
              }
            }
          );
        } catch (error) {
          incomplete(fixture, error);
        }
        await saveReport();
      }
    });
  } catch (error) {
    for (let fixture = 1; fixture <= fixtureCount; fixture += 1) incomplete(fixture, error);
    throw error;
  } finally {
    await saveReport();
    await info.attach("paint-calibration", { path, contentType: "application/json" });
  }
  const report = currentReport();
  expect(pairs).toHaveLength(fixtureCount * updates.length);
  if (fixtureCount === 1)
    expect(report.summary.comparativeProofAvailable, JSON.stringify(report, null, 2)).toBe(true);
}
