/** @stack real presses on an issue page while a second client edits the comment, ask and message its document links to */
import { mkdirSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { setTimeout as sleep } from "node:timers/promises";

import type { CDPSession, Page } from "@playwright/test";

import { EDITOR_SELECTOR } from "../web/src/features/doc/editor-attributes";
import { editAsk, editComment, editMessage } from "./api";
import {
  normalizerOf,
  openDocument,
  readDocLinks,
  readMarginCards,
  readPointers,
} from "./doc-links-page";
import { seedDocLinks } from "./doc-links-seed";
import {
  type Arrival,
  type CardFrame,
  type InputEntry,
  type LongTask,
  PRESS_BOUND_MS,
  pressAnswers,
  type SentPress,
  type TimingEntry,
} from "./press-during-edits-answers";
import { referenceAgent } from "./reference-surfaces";
import { expect, test } from "./test";
import { asUser } from "./users";

const BUSY_MS = Number(process.env.PDE_BUSY_MS ?? "0");
const KEY_MS = 100;
const CLICK_MS = 500;
const CLICK_OFFSET_MS = 20;
const REFOCUS_AFTER_MS = 40;
const TAIL_MS = 8_000;
const NEW_TEXT_WITHIN_MS = 5_000;
const ALPHABET = "abcdefghijklmnopqrstuvwxyz";
const VIEWPORT = { height: 800, width: 1280 };
const MARGIN = 'aside[data-margin-sheet][aria-label="Review margin"]';
const EDITS = {
  ask: "Which way does block q2 go after its edit?",
  comment: "Linked comment 2 now keeps edited words.",
  message: "Linked message 2 now keeps edited words.",
} as const;
const NEEDLES = {
  ask: "Which way does block q2 go",
  comment: "Linked comment 2 now keeps",
  message: "Linked message 2 now keeps",
} as const;

interface Box {
  readonly height: number;
  readonly width: number;
  readonly x: number;
  readonly y: number;
}

interface Drawn {
  readonly at: number;
  frame: number | null;
  readonly where: string;
}

interface PdeRecord {
  readonly arrivals: Arrival[];
  readonly cardFrames: CardFrame[];
  readonly drawn: Record<string, Drawn[]>;
  readonly events: TimingEntry[];
  readonly inputs: InputEntry[];
  readonly longtasks: LongTask[];
}

declare global {
  interface Window {
    __pde?: PdeRecord;
  }
}

function busyInit(ms: number): void {
  const busy = () => {
    const end = performance.now() + ms;
    while (performance.now() < end) {}
  };
  const proto = WebSocket.prototype;
  const add = proto.addEventListener;
  proto.addEventListener = function (
    this: WebSocket,
    type: string,
    listener: unknown,
    options?: unknown
  ) {
    if (type === "message" && typeof listener === "function") {
      const wrapped = function (this: unknown, ...args: unknown[]) {
        busy();
        return listener.apply(this, args);
      };
      return add.call(this, type, wrapped as EventListener, options as AddEventListenerOptions);
    }
    return add.call(this, type, listener as EventListener, options as AddEventListenerOptions);
  } as typeof proto.addEventListener;
  const descriptor = Object.getOwnPropertyDescriptor(proto, "onmessage");
  if (descriptor?.set && descriptor.get) {
    Object.defineProperty(proto, "onmessage", {
      configurable: true,
      get: descriptor.get,
      set(this: WebSocket, handler: ((event: MessageEvent) => unknown) | null) {
        descriptor.set?.call(
          this,
          handler === null
            ? null
            : function (this: WebSocket, event: MessageEvent) {
                busy();
                return handler.call(this, event);
              }
        );
      },
    });
  }
}

function installRecorders({
  editorSelector,
  margin,
  needles,
}: {
  editorSelector: string;
  margin: string;
  needles: readonly string[];
}): { editorFocused: boolean; original: string } {
  const editor = document.querySelector(editorSelector);
  if (editor === null) throw new Error("no document editor");
  const describe = (node: EventTarget | Node | null): string => {
    if (!(node instanceof Element)) return node === null ? "null" : String((node as Node).nodeName);
    const card = node.closest("[data-margin-item]");
    const parts = [node.tagName.toLowerCase()];
    const role = node.getAttribute("role");
    if (role) parts.push(`role=${role}`);
    if (card) parts.push(`card=${card.getAttribute("data-margin-item")}`);
    if (editor.contains(node)) parts.push("in-editor");
    return parts.join(" ");
  };
  const firstParagraph = () => editor.querySelector("p");
  const original = (firstParagraph()?.textContent ?? "").replace(/\u00a0/g, " ");
  const drawn: Record<string, Drawn[]> = Object.fromEntries(needles.map((needle) => [needle, []]));
  const record: PdeRecord = {
    arrivals: [],
    cardFrames: [],
    drawn,
    events: [],
    inputs: [],
    longtasks: [],
  };
  window.__pde = record;
  new PerformanceObserver((list) => {
    for (const entry of list.getEntries() as PerformanceEventTiming[]) {
      record.events.push({
        dur: entry.duration,
        iid: entry.interactionId,
        name: entry.name,
        start: entry.startTime,
        target: describe(entry.target),
      });
    }
  }).observe({ durationThreshold: 16, type: "event" } as PerformanceObserverInit);
  new PerformanceObserver((list) => {
    for (const entry of list.getEntries()) {
      record.longtasks.push({ dur: entry.duration, start: entry.startTime });
    }
  }).observe({ type: "longtask" });
  for (const type of ["keydown", "keyup", "pointerdown", "click"]) {
    window.addEventListener(
      type,
      (event) => {
        const active = document.activeElement;
        record.arrivals.push({
          at: performance.now(),
          editorFocused: active !== null && editor.contains(active),
          key: (event as KeyboardEvent).key,
          target: describe(event.target),
          trusted: event.isTrusted,
          ts: event.timeStamp,
          type,
        });
      },
      { capture: true, passive: true }
    );
  }
  for (const type of ["beforeinput", "input"]) {
    window.addEventListener(type, (event) => {
      const input = event as InputEvent;
      const entry = {
        at: performance.now(),
        data: input.data,
        frame: null as number | null,
        inEditor: event.target instanceof Node && editor.contains(event.target),
        inputType: input.inputType,
        type,
      };
      record.inputs.push(entry);
      requestAnimationFrame((frame) => {
        entry.frame = frame;
      });
    });
  }
  const aside = document.querySelector(margin);
  if (aside !== null) {
    let pending = false;
    const changed = new Map<string, Set<string>>();
    new MutationObserver((records) => {
      for (const mutation of records) {
        const node =
          mutation.target instanceof Element ? mutation.target : mutation.target.parentElement;
        const card = node?.closest("[data-margin-item]")?.getAttribute("data-margin-item");
        if (!card) continue;
        const what =
          mutation.type === "attributes"
            ? `attr:${mutation.attributeName}=${(mutation.target as Element).getAttribute(mutation.attributeName ?? "") ?? ""}`
            : mutation.type === "childList"
              ? "children"
              : "text";
        const set = changed.get(card) ?? new Set<string>();
        set.add(what);
        changed.set(card, set);
      }
      if (pending || changed.size === 0) return;
      pending = true;
      requestAnimationFrame(() => {
        pending = false;
        const cards = [...changed.entries()].map(([card, set]) => ({ card, what: [...set] }));
        changed.clear();
        record.cardFrames.push({ at: performance.now(), cards });
      });
    }).observe(aside, {
      attributeFilter: ["aria-current", "aria-expanded", "hidden"],
      attributes: true,
      characterData: true,
      childList: true,
      subtree: true,
    });
  }
  const whereOf = (node: Node | null): string => {
    const element = node instanceof Element ? node : (node?.parentElement ?? null);
    if (element === null) return "detached";
    const card = element.closest("[data-margin-item]");
    if (card) return `margin ${card.getAttribute("data-margin-item")}`;
    if (editor.contains(element)) return "editor";
    return element.tagName.toLowerCase();
  };
  new MutationObserver((records) => {
    const at = performance.now();
    for (const mutation of records) {
      const texts: [string, Node | null][] =
        mutation.type === "characterData"
          ? [[(mutation.target as CharacterData).data, mutation.target]]
          : mutation.type === "attributes"
            ? [
                [
                  (mutation.target as Element).getAttribute(mutation.attributeName ?? "") ?? "",
                  mutation.target,
                ],
              ]
            : Array.from(mutation.addedNodes).flatMap((node): [string, Node | null][] => [
                [node.textContent ?? "", node],
                ...(node instanceof Element
                  ? Array.from(node.querySelectorAll("[title], [aria-label]")).flatMap(
                      (element): [string, Node | null][] => [
                        [element.getAttribute("title") ?? "", element],
                        [element.getAttribute("aria-label") ?? "", element],
                      ]
                    )
                  : []),
              ]);
      for (const [text, node] of texts) {
        for (const needle of needles) {
          const list = drawn[needle];
          if (list === undefined || list.length >= 5 || !text.includes(needle)) continue;
          const entry: Drawn = { at, frame: null, where: whereOf(node) };
          list.push(entry);
          requestAnimationFrame((frame) => {
            entry.frame = frame;
          });
        }
      }
    }
  }).observe(document.body, {
    attributeFilter: ["title", "aria-label"],
    attributes: true,
    characterData: true,
    childList: true,
    subtree: true,
  });
  const active = document.activeElement;
  return { editorFocused: active !== null && editor.contains(active), original };
}

async function clickableCards(page: Page): Promise<{ box: Box; id: string }[]> {
  return page.evaluate(
    ({ margin, viewport }) => {
      const aside = document.querySelector(margin);
      if (aside === null) return [];
      return Array.from(aside.querySelectorAll('[data-margin-section="needs-you"]')).flatMap(
        (card) => {
          const question = card.querySelector("[data-ask-question]");
          const box = question?.getBoundingClientRect();
          if (box === undefined || box.width === 0 || box.height === 0) return [];
          const onScreen =
            box.y >= 0 &&
            box.y + box.height <= viewport.height &&
            box.x >= 0 &&
            box.x + box.width <= viewport.width;
          if (!onScreen) return [];
          return [
            {
              box: { height: box.height, width: box.width, x: box.x, y: box.y },
              id: card.getAttribute("data-margin-item") ?? "",
            },
          ];
        }
      );
    },
    { margin: MARGIN, viewport: VIEWPORT }
  );
}

async function placeCaret(page: Page): Promise<{ x: number; y: number }> {
  const paragraph = page.locator(EDITOR_SELECTOR).locator("p").first();
  await paragraph.scrollIntoViewIfNeeded();
  const box = await paragraph.boundingBox();
  if (box === null) throw new Error("the first paragraph has no box");
  const end = await paragraph.evaluate((element) => {
    const range = document.createRange();
    range.selectNodeContents(element);
    const last = Array.from(range.getClientRects()).at(-1);
    return last === undefined ? null : { right: last.right, y: last.y + last.height / 2 };
  });
  const x = end === null ? box.x + box.width - 4 : Math.min(end.right + 6, box.x + box.width - 2);
  const y = end === null ? box.y + box.height / 2 : end.y;
  await page.mouse.click(x, y);
  await page.keyboard.press("End");
  return { x, y };
}

async function settle(page: Page, inFlight: () => number): Promise<void> {
  let quietSince = Date.now();
  let last = "";
  const deadline = Date.now() + 120_000;
  while (Date.now() < deadline) {
    await sleep(500);
    const length = await page.evaluate(
      (selector) => document.querySelector(selector)?.textContent?.length ?? 0,
      EDITOR_SELECTOR
    );
    const now = `${length}:${inFlight()}`;
    if (now !== last || inFlight() > 0) {
      last = now;
      quietSince = Date.now();
    } else if (Date.now() - quietSince >= 3_000) {
      return;
    }
  }
  throw new Error("the page did not settle within 120 s");
}

function sendKey(cdp: CDPSession, key: string, errors: string[]): number {
  const wall = Date.now();
  const code = `Key${key.toUpperCase()}`;
  const common = { code, key, windowsVirtualKeyCode: key.toUpperCase().charCodeAt(0) };
  cdp
    .send("Input.dispatchKeyEvent", {
      ...common,
      text: key,
      timestamp: wall / 1000,
      type: "keyDown",
      unmodifiedText: key,
    })
    .catch((error) => errors.push(String(error)));
  cdp
    .send("Input.dispatchKeyEvent", { ...common, timestamp: wall / 1000 + 0.008, type: "keyUp" })
    .catch((error) => errors.push(String(error)));
  return wall;
}

function sendClick(cdp: CDPSession, x: number, y: number, errors: string[]): number {
  const wall = Date.now();
  const base = { button: "left" as const, clickCount: 1, x, y };
  cdp
    .send("Input.dispatchMouseEvent", { ...base, timestamp: wall / 1000, type: "mousePressed" })
    .catch((error) => errors.push(String(error)));
  cdp
    .send("Input.dispatchMouseEvent", {
      ...base,
      timestamp: wall / 1000 + 0.008,
      type: "mouseReleased",
    })
    .catch((error) => errors.push(String(error)));
  return wall;
}

async function scheduled(at: number, end: () => number): Promise<boolean> {
  if (at > end()) return false;
  const wait = at - Date.now();
  if (wait > 0) await sleep(wait);
  return at <= end();
}

// SLOW(>=2s): seeds the linked-records world, then presses for 8 s after the last of three edits.
test("every press on the issue page answers within 200 ms while a second client edits the records its document links to", async ({
  browser,
}, testInfo) => {
  test.setTimeout(10 * 60_000);
  const out = process.env.PDE_OUT ?? testInfo.outputPath("press-during-edits");
  const label = process.env.PDE_LABEL ?? `run-${testInfo.repeatEachIndex}`;
  mkdirSync(out, { recursive: true });
  const world = await seedDocLinks();
  const context = await asUser(browser, "alice", { viewport: VIEWPORT });
  if (BUSY_MS > 0) await context.addInitScript(busyInit, BUSY_MS);
  const page = await context.newPage();
  let inFlight = 0;
  page.on("request", () => {
    inFlight += 1;
  });
  const done = () => {
    inFlight = Math.max(0, inFlight - 1);
  };
  page.on("requestfinished", done);
  page.on("requestfailed", done);
  try {
    await openDocument(page, world.first.issue, world.first.links.length);
    await settle(page, () => inFlight);
    const caret = await placeCaret(page);
    const recorders = await page.evaluate(installRecorders, {
      editorSelector: EDITOR_SELECTOR,
      margin: MARGIN,
      needles: Object.values(NEEDLES),
    });
    expect(recorders.editorFocused, "the caret is not in the document's editor").toBe(true);
    const cards = await clickableCards(page);
    expect(cards.length, "no ask card of the margin is on screen to click").toBeGreaterThan(0);
    const cdp = await context.newCDPSession(page);
    const errors: string[] = [];
    await cdp.send("Profiler.enable");
    await cdp.send("Profiler.setSamplingInterval", { interval: 250 });
    await cdp.send("Profiler.start");
    const profileStartedAt = Date.now();
    const comment = world.comments[1];
    const message = world.messages[1];
    const ask = world.first.blockAsks.q2;
    if (comment === undefined || message === undefined || ask === undefined) {
      throw new Error("the seed holds no second comment, second message or block q2 ask");
    }
    const sent: SentPress[] = [];
    let windowEnd = Number.POSITIVE_INFINITY;
    const end = () => windowEnd;
    const start = Date.now();
    const keys = (async () => {
      for (let n = 0; ; n += 1) {
        const at = start + n * KEY_MS;
        if (!(await scheduled(at, end))) return;
        const key = ALPHABET[n % ALPHABET.length] ?? "a";
        sent.push({ key, kind: "key", n, scheduled: at, sent: sendKey(cdp, key, errors) });
      }
    })();
    const clicks = (async () => {
      for (let n = 0; ; n += 1) {
        const at = start + CLICK_OFFSET_MS + n * CLICK_MS;
        if (!(await scheduled(at, end))) return;
        const card = cards[n % cards.length];
        if (card === undefined) return;
        const x = card.box.x + Math.min(12, card.box.width / 2);
        const y = card.box.y + Math.min(8, card.box.height / 2);
        sent.push({
          card: card.id,
          kind: "click",
          n,
          scheduled: at,
          sent: sendClick(cdp, x, y, errors),
        });
        const back = at + REFOCUS_AFTER_MS;
        const wait = back - Date.now();
        if (wait > 0) await sleep(wait);
        sent.push({
          kind: "refocus",
          n,
          scheduled: back,
          sent: sendClick(cdp, caret.x, caret.y, errors),
        });
      }
    })();
    const timed = async (name: keyof typeof EDITS, write: () => Promise<unknown>) => {
      const sentAt = Date.now();
      await write();
      return { answered: Date.now(), name, sent: sentAt };
    };
    const edits = await Promise.all([
      timed("comment", () => editComment(comment, { body: EDITS.comment }, referenceAgent)),
      timed("message", () => editMessage(message, { body: EDITS.message }, referenceAgent)),
      timed("ask", () => editAsk(ask, { question: EDITS.ask }, { login: "bob" })),
    ]);
    windowEnd = Math.max(...edits.map((edit) => edit.answered)) + TAIL_MS;
    await Promise.all([keys, clicks]);
    const normalize = normalizerOf(world.tokens);
    const drawnPage = normalize({
      links: await readDocLinks(page),
      margin: await readMarginCards(page),
      pointers: await readPointers(page),
    });
    const keysSent = sent.filter((press) => press.kind === "key").length;
    const pointersSent = sent.length - keysSent;
    let lastEvents = -1;
    let stableSince = Date.now();
    const drainDeadline = Date.now() + 60_000;
    while (Date.now() < drainDeadline) {
      await sleep(500);
      const seen = await page.evaluate(() => {
        const record = window.__pde;
        if (record === undefined) throw new Error("the page lost its press record");
        const trusted = record.arrivals.filter((arrival) => arrival.trusted);
        return {
          events: record.events.length,
          keys: trusted.filter((arrival) => arrival.type === "keydown").length,
          pointers: trusted.filter((arrival) => arrival.type === "pointerdown").length,
        };
      });
      if (seen.events !== lastEvents) {
        lastEvents = seen.events;
        stableSince = Date.now();
      } else if (
        Date.now() - stableSince >= 2_000 &&
        seen.keys >= keysSent &&
        seen.pointers >= pointersSent
      ) {
        break;
      }
    }
    const { profile } = await cdp.send("Profiler.stop");
    writeFileSync(join(out, `${label}.cpuprofile`), JSON.stringify(profile));
    const pageRecord = await page.evaluate(() => {
      const record = window.__pde;
      if (record === undefined) throw new Error("the page lost its press record");
      return { ...record, origin: performance.timeOrigin };
    });
    const pressWindow = { end: windowEnd, start };
    const { rows, tasks } = pressAnswers({ page: pageRecord, sent, window: pressWindow });
    const firstDraws = Object.fromEntries(
      edits.map((edit) => {
        const first = pageRecord.drawn[NEEDLES[edit.name]]?.[0];
        const drawnAt = first === undefined ? null : (first.frame ?? first.at) + pageRecord.origin;
        return [edit.name, drawnAt === null ? null : Math.round(drawnAt - edit.answered)];
      })
    );
    writeFileSync(
      join(out, `${label}.json`),
      JSON.stringify(
        {
          busyMs: BUSY_MS,
          profileStartedAt,
          cdpErrors: errors,
          drawnPage,
          edits,
          firstDraws,
          rows,
          sent,
          tasks,
          window: pressWindow,
        },
        null,
        1
      )
    );
    const late = rows.filter((row) => row.answerMs > PRESS_BOUND_MS);
    const unseen = rows.filter((row) => !row.arrived);
    const undone = rows.filter((row) => row.work === false);
    console.log(
      `PDE ${label} presses=${rows.length} over200=${late.length} longest=${Math.max(...rows.map((row) => row.answerMs))} unseen=${unseen.length} undone=${undone.length} longestTask=${tasks.longestTaskMs} sumTasksOver50=${tasks.sumTasksOver50Ms} firstDraws=${JSON.stringify(firstDraws)}`
    );
    expect.soft(errors, "the driver failed to send a press").toEqual([]);
    expect
      .soft(
        unseen.map((row) => `${row.kind} ${row.n}`),
        "presses the page did not see"
      )
      .toEqual([]);
    expect
      .soft(
        undone.map((row) => `${row.kind} ${row.n}`),
        "presses whose work did not happen"
      )
      .toEqual([]);
    expect
      .soft(
        late.map(
          (row) => `${row.kind} ${row.n} at ${row.sendMs} ms: ${Math.round(row.answerMs)} ms`
        ),
        `presses that answered after ${PRESS_BOUND_MS} ms`
      )
      .toEqual([]);
    for (const [name, at] of Object.entries(firstDraws)) {
      expect
        .soft(
          at,
          `the ${name}'s new text first drew more than ${NEW_TEXT_WITHIN_MS} ms after its edit`
        )
        .not.toBeNull();
      expect.soft(at ?? Number.POSITIVE_INFINITY).toBeLessThanOrEqual(NEW_TEXT_WITHIN_MS);
    }
  } finally {
    await context.close();
  }
});
