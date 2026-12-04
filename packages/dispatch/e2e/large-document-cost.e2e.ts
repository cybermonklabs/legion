/** A real document room must join two signed-in editors and deliver Bob's edits to Alice.
 *  The Go server also writes each quote anchor into the shared document as a comment mark. */
import { mkdir, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { setTimeout as delay } from "node:timers/promises";
import {
  type Browser,
  type CDPSession,
  expect,
  type Page,
  type Request,
  test,
  type ViewportSize,
} from "@playwright/test";
import { createComment, createIssue, createProject, listComments } from "./api";
import { connectedDot } from "./editor";
import { installReactCommitMeasurement } from "./large-document-react-commits";
import { sql } from "./psql";
import { resetDatabase, sqlLiteral } from "./seed";
import { asUser } from "./users";

const BLOCKS = 10_000;
const COMMENT_STRETCH = 100;
const COMMENT_BATCH = 4;
const TYPING_BLOCK = 4_999;
const REMOTE_BLOCK = 8_999;
const LOCAL_KEYS = "abcdefghijklmnopqrstuvwxyz";
const REMOTE_KEYS = "0123456789abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMN";
const TYPED_KEYS = 50;
const REMOTE_ARRIVAL_TIMEOUT_MS = 10_000;
const SCROLL_STEPS = 50;
const DEFAULT_CPU_THROTTLE_RATE = 4;
const PRESS_BUDGET_MS = 200;
const OPEN_TIMEOUT_MS = 45_000;
const SERVER_DONE_TIMEOUT_MS = 240_000;
const EDITOR = 'article[aria-label="Document"] [data-write-path="live"] [role="textbox"]';
const FLOOR_EDITOR = "div[contenteditable]";

let artifactToWaitOut: string | undefined;

type Phase = "typing" | "remote burst" | "scroll";
type MeasuredPhase = Phase | "floor";

type Press = {
  key: string;
  down: number;
  handled: number;
  animation: number;
  paint: number;
  duration: number;
  eventDuration: number;
  hasText: boolean;
  scroll: number;
};

type PhaseResult = {
  start: number;
  presses: Press[];
  longTasks: number[];
  arrivals: [string, number][];
  finalText: boolean;
};

declare global {
  interface Window {
    __largeDocumentCost: {
      start: (phase: MeasuredPhase) => void;
      arm: (key: string, text: string) => void;
      painted: () => Promise<void>;
      arrivalCount: () => number;
      textOf: (root: Element | DocumentFragment | null) => string;
      finish: () => Promise<PhaseResult>;
    };
  }
}

function paragraph(index: number): string {
  return `Ledger entry ${String(index + 1).padStart(5, "0")}.`;
}

async function seedDocument() {
  const started = performance.now();
  await createProject({ key: "COST", name: "Large document cost" });
  // A plain paragraph costs about five server document elements, below the 65,536 element cap.
  const issue = await createIssue({
    project: "COST",
    spec: `${Array.from({ length: BLOCKS }, (_, index) => paragraph(index)).join("\n\n")}\n`,
    title: "A ledger with 10,000 entries",
  });
  artifactToWaitOut = issue.primary_artifact_id;
  const quotes = Array.from({ length: BLOCKS / COMMENT_STRETCH }, (_, index) =>
    paragraph(index * COMMENT_STRETCH + COMMENT_STRETCH / 2)
  );
  const ids: string[] = [];
  for (let from = 0; from < quotes.length; from += COMMENT_BATCH) {
    const batch = await Promise.all(
      quotes
        .slice(from, from + COMMENT_BATCH)
        .map((quote) =>
          createComment(issue.key, { anchor: { artifact: "spec", quote }, body: `Review ${quote}` })
        )
    );
    ids.push(...batch.map(({ id }) => id));
  }
  const comments = new Map(
    (await listComments(issue.key, issue.primary_artifact_id)).map((row) => [row.id, row])
  );
  const blockIds = new Set<string>();
  const marks: { block: string; mark: string; text: string }[] = [];
  for (const [index, id] of ids.entries()) {
    const anchor = comments.get(id)?.anchor;
    if (!anchor?.block_id || !anchor.mark_id) throw new Error(`comment ${id} has no block or mark`);
    expect(anchor.quote, `comment ${id}'s quote`).toBe(quotes[index]);
    blockIds.add(anchor.block_id);
    marks.push({ block: anchor.block_id, mark: anchor.mark_id, text: anchor.quote });
  }
  expect(blockIds.size, "a different anchored block in every hundred-block stretch").toBe(
    quotes.length
  );
  expect(
    new Set(marks.map(({ mark }) => mark)).size,
    "a different comment mark in every stretch"
  ).toBe(quotes.length);
  console.log(
    `large document seed: ${BLOCKS} paragraphs, ${marks.length} anchors in ${((performance.now() - started) / 1000).toFixed(2)} s`
  );
  return { issue, marks };
}

async function openEditableSpec(page: Page, key: string) {
  await page.goto(`/issues/${key}/spec`);
  await expect(page.locator('article[aria-label="Document"]')).toHaveAttribute(
    "data-document-drawn",
    "true",
    { timeout: OPEN_TIMEOUT_MS }
  );
  await expect(connectedDot(page)).toHaveText("connected");
  await expect(page.locator(EDITOR)).toHaveAttribute("contenteditable", "true");
  const shape = await page.locator(EDITOR).evaluate((editor) => ({
    blocks: editor.childElementCount,
    last: editor.lastElementChild?.textContent,
  }));
  expect(shape).toEqual({ blocks: BLOCKS, last: paragraph(BLOCKS - 1) });
}

function installMeasurement(page: Page, selector = EDITOR) {
  return page.addInitScript(
    ({ selector, remoteBlock, remoteKeys }) => {
      let phase: MeasuredPhase | undefined;
      let editor: Element;
      let start = 0;
      let presses: Press[] = [];
      let textByBlock = new Map<Element, string>();
      let arrivals = new Map<string, number>();
      let remoteObserver: MutationObserver | undefined;
      let eventObserver: PerformanceObserver;
      let taskObserver: PerformanceObserver;
      let eventDurations = new Map<number, number>();
      let tasks: PerformanceEntry[] = [];
      let expected: { key: string; block: Element; text: string } | undefined;
      let frame: Promise<void> | undefined;

      const channel = new MessageChannel();
      const afterFrame: ((animation: number) => void)[] = [];
      channel.port1.onmessage = ({ data }) => afterFrame.shift()?.(data);
      function afterPaint(): Promise<number> {
        const { promise, resolve } = Promise.withResolvers<number>();
        requestAnimationFrame(() => {
          afterFrame.push(resolve);
          channel.port2.postMessage(performance.now());
        });
        return promise;
      }

      function textOf(root: Element | DocumentFragment | null): string {
        if (!root) return "";
        // A remote caret draws a name and invisible separators, neither of which is document text.
        if (!root.querySelector(".proof-collab-cursor")) return root.textContent ?? "";
        const copy = root.cloneNode(true) as Element | DocumentFragment;
        for (const cursor of copy.querySelectorAll(".proof-collab-cursor")) cursor.remove();
        return copy.textContent ?? "";
      }

      function caretBlock(): Element | null {
        const selection = getSelection();
        const node = selection?.focusNode;
        if (!selection?.isCollapsed || !node || !editor.contains(document.activeElement))
          return null;
        const element = node instanceof Element ? node : node.parentElement;
        const paragraph = element?.closest("p");
        return paragraph?.parentElement === editor ? paragraph : null;
      }

      function readEvents(entries: PerformanceEntry[]) {
        for (const entry of entries) {
          if (entry.name === "keydown") eventDurations.set(entry.startTime, entry.duration);
        }
      }

      document.addEventListener(
        "keydown",
        (event) => {
          if (
            !phase ||
            !event.isTrusted ||
            !(event.target instanceof Node) ||
            !editor.contains(event.target)
          )
            return;
          const scheduled = expected;
          expected = undefined;
          const down = event.timeStamp;
          const handled = performance.now();
          const before = caretBlock();
          const scroll = phase === "scroll" ? (document.scrollingElement?.scrollTop ?? 0) : 0;
          frame = afterPaint().then((animation) => {
            const paint = performance.now();
            const block = caretBlock();
            presses.push({
              key: event.key,
              down,
              handled,
              animation,
              paint,
              duration: paint - down,
              eventDuration: 0,
              hasText:
                !!scheduled &&
                event.key === scheduled.key &&
                before === scheduled.block &&
                block === scheduled.block &&
                textOf(block) === scheduled.text,
              scroll,
            });
          });
        },
        { capture: true }
      );

      window.__largeDocumentCost = {
        start(next) {
          const live = document.querySelector(selector);
          if (!live) throw new Error("the live editor is not drawn");
          editor = live;
          phase = next;
          presses = [];
          textByBlock = new Map();
          arrivals = new Map();
          eventDurations = new Map();
          tasks = [];
          start = performance.now();
          eventObserver = new PerformanceObserver((list) => readEvents(list.getEntries()));
          eventObserver.observe({
            type: "event",
            durationThreshold: 16,
          } as PerformanceObserverInit);
          taskObserver = new PerformanceObserver((list) => tasks.push(...list.getEntries()));
          taskObserver.observe({ type: "longtask" });
          if (next === "remote burst") {
            let block = editor.children.item(remoteBlock);
            const original = textOf(block);
            if (!original) throw new Error("the remote paragraph is missing");
            remoteObserver = new MutationObserver(() => {
              if (block?.parentElement !== editor) block = editor.children.item(remoteBlock);
              const text = textOf(block);
              if (!text?.startsWith(original)) return;
              const observed = performance.now();
              for (const character of text.slice(original.length)) {
                if (remoteKeys.includes(character) && !arrivals.has(character))
                  arrivals.set(character, observed);
              }
            });
            remoteObserver.observe(editor, { childList: true, characterData: true, subtree: true });
          }
        },
        arm(key, text) {
          const block = caretBlock();
          if (!block || textOf(block) !== text)
            throw new Error(`before ${key}: caret is not in ${text}`);
          const selection = getSelection();
          if (!selection?.focusNode) throw new Error("the caret has no focus node");
          const before = document.createRange();
          before.setStart(block, 0);
          before.setEnd(selection.focusNode, selection.focusOffset);
          const offset = textOf(before.cloneContents()).length;
          const typed = text.slice(0, offset) + key + text.slice(offset);
          expected = { key, block, text: typed };
          textByBlock.set(block, typed);
          frame = undefined;
        },
        painted() {
          if (!frame) throw new Error(`no trusted editor keydown for ${expected?.key}`);
          return frame;
        },
        arrivalCount: () => arrivals.size,
        textOf,
        async finish() {
          // Event Timing dispatch follows presentation; let the last press's entry reach its observer.
          await afterPaint();
          await afterPaint();
          readEvents(eventObserver.takeRecords());
          tasks.push(...taskObserver.takeRecords());
          eventObserver.disconnect();
          taskObserver.disconnect();
          remoteObserver?.disconnect();
          phase = undefined;
          for (const press of presses) {
            press.eventDuration = eventDurations.get(press.down) ?? 0;
            press.duration = Math.max(press.duration, press.eventDuration);
          }
          return {
            start,
            presses,
            longTasks: tasks.filter((task) => task.startTime >= start).map((task) => task.duration),
            arrivals: [...arrivals],
            finalText: [...textByBlock].every(
              ([block, text]) => block.parentElement === editor && textOf(block) === text
            ),
          };
        },
      };
    },
    { selector, remoteBlock: REMOTE_BLOCK, remoteKeys: REMOTE_KEYS }
  );
}

async function placeCaretAtEnd(page: Page, index: number, text?: string, selector = EDITOR) {
  await page.locator(selector).evaluate(
    (node, { index, text }) => {
      const editor = node as HTMLElement;
      const block = editor.children.item(index);
      if (!block || (text !== undefined && block.textContent !== text))
        throw new Error(`block ${index + 1} does not hold ${text}`);
      editor.focus({ preventScroll: true });
      block.scrollIntoView({ block: "center", behavior: "instant" });
      const range = document.createRange();
      range.selectNodeContents(block);
      range.collapse(false);
      const selection = getSelection();
      selection?.removeAllRanges();
      selection?.addRange(range);
      document.dispatchEvent(new Event("selectionchange"));
    },
    { index, text }
  );
}

async function press(page: Page, key: string, previous: string) {
  await page.evaluate(({ key, previous }) => window.__largeDocumentCost.arm(key, previous), {
    key,
    previous,
  });
  await page.keyboard.press(key);
  await waitForPaint(page, key);
}

async function waitForPaint(page: Page, key: string) {
  await page.evaluate(async (key) => {
    const { promise, reject } = Promise.withResolvers<never>();
    const timer = setTimeout(() => reject(new Error(`no painted frame for ${key}`)), 4_000);
    try {
      await Promise.race([window.__largeDocumentCost.painted(), promise]);
    } finally {
      clearTimeout(timer);
    }
  }, key);
}

function localKey(index: number): string {
  return LOCAL_KEYS.charAt(index % LOCAL_KEYS.length);
}

function measurementSettings(): { rate: number; viewport?: ViewportSize } {
  const rate = Number(process.env.LARGE_DOCUMENT_CPU_RATE ?? DEFAULT_CPU_THROTTLE_RATE);
  if (!Number.isFinite(rate) || rate < 1) {
    throw new Error("LARGE_DOCUMENT_CPU_RATE must be a finite slowdown of at least 1");
  }
  const size = process.env.LARGE_DOCUMENT_VIEWPORT;
  if (size === undefined) return { rate };
  const match = /^([1-9]\d*)x([1-9]\d*)$/.exec(size);
  if (match === null) throw new Error("LARGE_DOCUMENT_VIEWPORT must be WIDTHxHEIGHT in pixels");
  return { rate, viewport: { height: Number(match[2]), width: Number(match[1]) } };
}

function quantiles(sorted: number[]): { median: number; p75: number; slowest: number } {
  sorted.sort((a, b) => a - b);
  if (sorted.length === 0) return { median: Number.NaN, p75: Number.NaN, slowest: Number.NaN };
  const middle = Math.floor(sorted.length / 2);
  return {
    median: sorted.length % 2 === 0 ? (sorted[middle - 1] + sorted[middle]) / 2 : sorted[middle],
    p75: sorted[Math.ceil(sorted.length * 0.75) - 1],
    slowest: sorted[sorted.length - 1],
  };
}

/** The same input-to-paint sampler, without the app or ProseMirror in the page. */
async function measureFloor(
  browser: Browser,
  rate: number,
  viewport?: ViewportSize
): Promise<void> {
  const page = await browser.newPage(viewport === undefined ? {} : { viewport });
  try {
    await installMeasurement(page, FLOOR_EDITOR);
    const html =
      '<!doctype html><meta name="viewport" content="width=device-width"><style>p{margin:0 0 12px}</style><div contenteditable></div>';
    await page.goto(`data:text/html,${encodeURIComponent(html)}`);
    await page.locator(FLOOR_EDITOR).evaluate(
      (editor, paragraphs) => {
        const fragment = document.createDocumentFragment();
        for (const text of paragraphs) {
          const block = document.createElement("p");
          block.textContent = text;
          fragment.append(block);
        }
        editor.append(fragment);
      },
      Array.from({ length: BLOCKS }, (_, index) => paragraph(index))
    );
    await placeCaretAtEnd(page, TYPING_BLOCK, undefined, FLOOR_EDITOR);
    const { height, width } = await page.evaluate(() => ({
      height: window.innerHeight,
      width: window.innerWidth,
    }));
    const cpu = await page.context().newCDPSession(page);
    try {
      await cpu.send("Emulation.setCPUThrottlingRate", { rate });
      await page.evaluate(() => window.__largeDocumentCost.start("floor"));
      for (let index = 0; index < TYPED_KEYS; index++) {
        const key = localKey(index);
        await page.keyboard.press(key);
        await waitForPaint(page, key);
      }
      const { presses } = await page.evaluate(() => window.__largeDocumentCost.finish());
      const { median, p75, slowest } = quantiles(presses.map(({ duration }) => duration));
      const eventDurations = presses.flatMap(({ eventDuration }) =>
        eventDuration > 0 ? [eventDuration] : []
      );
      const events = quantiles(eventDurations);
      const eventTiming =
        eventDurations.length > 0
          ? `Event Timing p75 ${events.p75.toFixed(1)} ms, slowest ${events.slowest.toFixed(1)} ms`
          : "Event Timing p75 not observed, slowest not observed";
      console.log(
        `large document floor ${rate}x ${width}x${height}: ${presses.length} presses; p75 ${p75.toFixed(1)} ms; slowest ${slowest.toFixed(1)} ms; median ${median.toFixed(1)} ms; ${eventTiming}`
      );
    } finally {
      await cpu.send("Emulation.setCPUThrottlingRate", { rate: 1 });
      await cpu.detach();
    }
  } finally {
    await page.close();
  }
}

async function typeLocally(page: Page) {
  let text = paragraph(TYPING_BLOCK);
  await placeCaretAtEnd(page, TYPING_BLOCK, text);
  const keys = Array.from({ length: TYPED_KEYS }, (_, index) => localKey(index));
  for (const key of keys) {
    await press(page, key, text);
    text += key;
  }
  expect(
    await page
      .locator(EDITOR)
      .evaluate(
        (editor, index) => window.__largeDocumentCost.textOf(editor.children.item(index)),
        TYPING_BLOCK
      )
  ).toBe(text);
  return keys;
}

async function typeDuringBurst(page: Page, bob: Page, text: string) {
  await placeCaretAtEnd(page, TYPING_BLOCK, text);
  const first = localKey(0);
  const keys = [first];
  await press(page, first, text);
  text += first;
  const burst = async () => {
    for (const key of REMOTE_KEYS) {
      const started = performance.now();
      await bob.keyboard.press(key);
      await delay(Math.max(0, 50 - (performance.now() - started)));
    }
  };
  let remoteFailure: unknown;
  let allSentAt = Infinity;
  const editing = burst()
    .then(() => {
      allSentAt = performance.now();
    })
    .catch((error: unknown) => {
      remoteFailure = error;
    });
  let nextPress = performance.now() + 100;
  try {
    let arrivals = 0;
    while (keys.length < TYPED_KEYS || arrivals !== REMOTE_KEYS.length) {
      if (remoteFailure) throw remoteFailure;
      const rest = nextPress - performance.now();
      if (rest > 0) await delay(rest);
      // Read before pressing: even if the final remote edit arrived between presses, it is in the window.
      arrivals = await page.evaluate(() => window.__largeDocumentCost.arrivalCount());
      if (
        arrivals !== REMOTE_KEYS.length &&
        keys.length >= TYPED_KEYS &&
        performance.now() - allSentAt > REMOTE_ARRIVAL_TIMEOUT_MS
      ) {
        throw new Error(`received ${arrivals} of Bob's ${REMOTE_KEYS.length} edits`);
      }
      const key = localKey(keys.length);
      nextPress = performance.now() + 100;
      await press(page, key, text);
      keys.push(key);
      text += key;
    }
  } finally {
    await editing;
  }
  if (remoteFailure) throw remoteFailure;
  expect(
    await page
      .locator(EDITOR)
      .evaluate(
        (editor, index) => window.__largeDocumentCost.textOf(editor.children.item(index)),
        REMOTE_BLOCK
      )
  ).toBe(paragraph(REMOTE_BLOCK) + REMOTE_KEYS);
  return keys;
}

async function scrollAndType(page: Page) {
  const editor = page.locator(EDITOR);
  const start = await editor.evaluate((editor) => {
    const port = document.scrollingElement;
    if (!port) throw new Error("the document has no scroll port");
    port.scrollTo({ top: 0, behavior: "instant" });
    return { x: editor.getBoundingClientRect().left + 12, y: innerHeight / 2, top: port.scrollTop };
  });
  expect(start.top).toBe(0);
  const keys: string[] = [];
  let top = start.top;
  for (let step = 0; step < SCROLL_STEPS; step++) {
    const last = step === SCROLL_STEPS - 1;
    const delta = await page.evaluate(
      ({ step, steps }) => {
        const port = document.scrollingElement;
        if (!port) throw new Error("the document has no scroll port");
        const remaining = port.scrollHeight - port.clientHeight - port.scrollTop;
        // Reserve a little extra for the last wheel event; integer scroll positions round.
        return Math.ceil(remaining / (steps - step)) + (step === steps - 1 ? 1 : 0);
      },
      { step, steps: SCROLL_STEPS }
    );
    await page.mouse.move(start.x, start.y);
    await page.mouse.wheel(0, delta);
    const click = await editor.evaluate(
      async (editor, { last, top, x, y }) => {
        const port = document.scrollingElement;
        if (!port) throw new Error("the document has no scroll port");
        // Wheels run asynchronously. Wait for movement and two frames at the new offset.
        const end = performance.now() + 3_000;
        let still = 0;
        let previous = top;
        while (still < 2) {
          const { promise, resolve } = Promise.withResolvers<number>();
          requestAnimationFrame(resolve);
          await promise;
          if (performance.now() > end) throw new Error(`the wheel did not settle below ${top}`);
          const current = port.scrollTop;
          still = current > top && current === previous ? still + 1 : 0;
          previous = current;
        }
        const caret = getSelection();
        if (
          !caret?.isCollapsed ||
          !editor.contains(caret.focusNode) ||
          !editor.contains(document.activeElement)
        ) {
          throw new Error("the caret left the editor during the wheel step");
        }
        if (last) {
          const block = editor.lastElementChild;
          const rect = block?.getBoundingClientRect();
          if (
            !rect ||
            document.elementFromPoint(x, rect.y + rect.height / 2)?.closest("p") !== block
          ) {
            throw new Error("the last paragraph is not on screen before the last press");
          }
          return {
            x,
            y: rect.y + rect.height / 2,
            text: window.__largeDocumentCost.textOf(block),
            top: previous,
          };
        }
        for (let offset = 0; offset <= 80; offset += 4) {
          const block = document.elementFromPoint(x, y + offset)?.closest("p");
          if (block?.parentElement === editor) {
            return {
              x,
              y: y + offset,
              text: window.__largeDocumentCost.textOf(block),
              top: previous,
            };
          }
        }
        throw new Error(`no on-screen paragraph after scrolling to ${previous}`);
      },
      { last, top, x: start.x, y: start.y }
    );
    top = click.top;
    if (!click.text) throw new Error(`the paragraph clicked after wheel ${step + 1} was empty`);
    await page.mouse.click(click.x, click.y);
    const key = localKey(step);
    await press(page, key, click.text);
    keys.push(key);
  }
  return keys;
}

async function timePhase(
  page: Page,
  cpu: CDPSession,
  profileDir: string | undefined,
  phase: Phase,
  run: () => Promise<string[]>
) {
  let navigationStart: number | undefined;
  let profileStart: number | undefined;
  const requests = new Map<string, number>();
  const countRequest = (request: Request) => {
    const url = new URL(request.url());
    const key = `${request.method()} ${url.pathname}${url.search}`;
    requests.set(key, (requests.get(key) ?? 0) + 1);
  };
  if (profileDir) {
    const { metrics } = await cpu.send("Performance.getMetrics");
    navigationStart = metrics.find(({ name }) => name === "NavigationStart")?.value;
    await cpu.send("Profiler.start");
    page.on("request", countRequest);
  }
  let keys: string[];
  let result: PhaseResult;
  try {
    await page.evaluate((phase) => {
      window.__largeDocumentReact?.start();
      window.__largeDocumentCost.start(phase);
    }, phase);
    keys = await run();
    result = await page.evaluate(() => window.__largeDocumentCost.finish());
  } finally {
    if (profileDir) {
      page.off("request", countRequest);
      const counts = Object.fromEntries([...requests].sort(([a], [b]) => a.localeCompare(b)));
      console.log(`large document ${phase}: requests ${JSON.stringify(counts)}`);
      await writeFile(
        join(profileDir, `${phase.replace(" ", "-")}.requests.json`),
        JSON.stringify(counts, null, 2)
      );
      const { profile } = await cpu.send("Profiler.stop");
      profileStart = profile.startTime;
      await writeFile(
        join(profileDir, `${phase.replace(" ", "-")}.cpuprofile`),
        JSON.stringify(profile)
      );
    }
  }
  const { start, presses, longTasks, arrivals, finalText } = result;
  if (profileDir) {
    const react = await page.evaluate(() => window.__largeDocumentReact?.finish());
    if (react === undefined || react.rendererCount === 0) {
      console.log(`large document ${phase}: React commits unavailable`);
    } else {
      const editing = react.commits.filter((commit) => commit.editing);
      const perPress = presses.map(
        ({ down, paint }) => editing.filter(({ at }) => down <= at && at <= paint).length
      );
      console.log(
        `large document ${phase}: React commits ${react.commits.length}, focused ${editing.length}, max per press ${Math.max(0, ...perPress)}`
      );
      await writeFile(
        join(profileDir, `${phase.replace(" ", "-")}.react-commits.json`),
        JSON.stringify({ ...react, perPress }, null, 2)
      );
    }
  }
  const slowest = presses.reduce<Press | undefined>(
    (max, press) => (!max || press.duration > max.duration ? press : max),
    undefined
  );
  const slowestMs = slowest?.duration ?? 0;
  const longestTask = Math.max(0, ...longTasks);
  const totalTasks = longTasks.reduce((sum, duration) => sum + duration, 0);
  const { median, p75 } = quantiles(presses.map(({ duration }) => duration));
  console.log(
    `large document ${phase}: ${presses.length} presses; slowest ${slowestMs.toFixed(1)} ms; long tasks ${longTasks.length}, longest ${longestTask.toFixed(1)} ms, total ${totalTasks.toFixed(1)} ms; p75 ${p75.toFixed(1)} ms; median ${median.toFixed(1)} ms`
  );
  if (profileDir && slowest) {
    const at =
      navigationStart !== undefined && profileStart !== undefined
        ? `${(navigationStart * 1000 + slowest.down - profileStart / 1000).toFixed(1)} ms into the CPU profile`
        : `${(slowest.down - start).toFixed(1)} ms from phase start`;
    console.log(`large document ${phase}: slowest key ${slowest.key} at ${at}`);
    const offset =
      navigationStart !== undefined && profileStart !== undefined
        ? navigationStart * 1000 - profileStart / 1000
        : null;
    await writeFile(
      join(profileDir, `${phase.replace(" ", "-")}.presses.json`),
      JSON.stringify({ offset, presses })
    );
  }
  expect(
    presses.map(({ key }) => key),
    `${phase}: trusted frame samples match keys sent`
  ).toEqual(keys);
  expect(
    presses.filter(({ hasText }) => !hasText),
    `${phase}: the caret and typed text after every press`
  ).toEqual([]);
  expect(finalText, `${phase}: each edited paragraph still has its typed text`).toBe(true);
  if (phase === "remote burst") {
    expect(keys.length).toBeGreaterThanOrEqual(TYPED_KEYS);
    expect(
      arrivals.map(([key]) => key).join(""),
      "Bob's distinct characters arrived in order"
    ).toBe(REMOTE_KEYS);
    for (const [character, arrival] of arrivals) {
      expect(
        arrival,
        `${character} arrived after the first measured keydown`
      ).toBeGreaterThanOrEqual(presses[0]?.down ?? Infinity);
      expect(arrival, `${character} arrived before the final measured paint`).toBeLessThanOrEqual(
        presses.at(-1)?.paint ?? -Infinity
      );
    }
  }
  if (phase === "scroll") {
    expect(presses.length).toBeGreaterThanOrEqual(SCROLL_STEPS);
    let previous = 0;
    for (const { scroll } of presses) {
      expect(scroll, "the scroll position at the next press").toBeGreaterThan(previous);
      previous = scroll;
    }
  }
  // Keep measuring the other phases on an over-budget run, including the base and controls.
  expect
    .soft(
      slowestMs,
      `${phase}: slowest press (${slowestMs.toFixed(1)} ms) exceeded ${PRESS_BUDGET_MS} ms`
    )
    .toBeLessThanOrEqual(PRESS_BUDGET_MS);
  return keys.join("");
}

async function waitForIndexing(artifactId: string) {
  const id = sqlLiteral(artifactId);
  const started = performance.now();
  // Match build-typing.e2e.ts: the next row must not reset a stack whose large document is settling.
  await expect
    .poll(
      async () =>
        (
          await sql(`
    select (select count(*) from doc_settlements_pending where artifact_id = ${id})
      || '|' || coalesce((select max(number) from artifact_versions
                          where artifact_id = ${id} and markdown is not null)::text, '-')
      || '|' || coalesce((select version from document_block_versions
                          where artifact_id = ${id})::text, '-')
      || '|' || (select count(*) from refs_forms_owed where kind = 'artifact' and id = ${id}::uuid)
      || '|' || (select count(*) from pg_stat_activity
                 where datname = current_database() and pid <> pg_backend_pid()
                   and backend_type = 'client backend' and xact_start is not null)
  `)
        ).trim(),
      {
        intervals: [500, 1_000],
        message: "the server is not done with the large document",
        timeout: SERVER_DONE_TIMEOUT_MS,
      }
    )
    .toMatch(/^0\|(\d+)\|\1\|0\|0$/u);
  console.log(
    `large document indexing after close: ${((performance.now() - started) / 1000).toFixed(2)} s`
  );
}

// Playwright's DOM snapshots walk the entire editor; keep the trace's actions, not that work.
test.use({ trace: { mode: "retain-on-first-failure", screenshots: false, snapshots: false } });

// Even a failed attempt must leave the server quiet for the next row.
test.afterEach(async () => {
  if (artifactToWaitOut === undefined) return;
  const artifactId = artifactToWaitOut;
  artifactToWaitOut = undefined;
  await waitForIndexing(artifactId);
});

// SLOW(>=2s): measures Chromium's floor, writes 100 marks, then times three app phases at 4x.
test("a large marked document answers every press within 200 ms", async ({ browser }) => {
  test.setTimeout(450_000 + SERVER_DONE_TIMEOUT_MS);
  expect(test.info().config.workers, "the timing row needs the machine to itself").toBe(1);
  const { rate, viewport } = measurementSettings();
  await measureFloor(browser, 2, { height: 900, width: 1440 });
  await measureFloor(browser, 4, { height: 844, width: 390 });
  await measureFloor(browser, rate, viewport);
  const pageOptions = viewport === undefined ? {} : { viewport };
  await resetDatabase();
  const { issue, marks } = await seedDocument();
  const alice = await asUser(browser, "alice", pageOptions);
  try {
    const profileDir = process.env.LARGE_DOCUMENT_PROFILE;
    const page = await alice.newPage();
    await installMeasurement(page);
    if (profileDir) await installReactCommitMeasurement(page, EDITOR);
    await openEditableSpec(page, issue.key);
    const drawn = await page.locator(EDITOR).evaluate((editor) =>
      [...editor.querySelectorAll("span[data-id]")].map((span) => ({
        block: span.closest("p")?.getAttribute("data-block-id"),
        mark: span.getAttribute("data-id"),
        text: span.textContent,
      }))
    );
    expect(drawn.length, "drawn comment spans").toBeGreaterThanOrEqual(marks.length);
    expect(drawn, "all API-seeded comment marks in the editor").toEqual(
      expect.arrayContaining(marks)
    );
    if (profileDir) await mkdir(profileDir, { recursive: true });
    const bob = await asUser(browser, "bob", pageOptions);
    try {
      const peer = await bob.newPage();
      await openEditableSpec(peer, issue.key);
      await placeCaretAtEnd(peer, REMOTE_BLOCK, paragraph(REMOTE_BLOCK));
      await page.bringToFront();
      const cpu = await alice.newCDPSession(page);
      await cpu.send("Emulation.setCPUThrottlingRate", { rate });
      try {
        if (profileDir) {
          await cpu.send("Performance.enable");
          await cpu.send("Profiler.enable");
        }
        const typed = await timePhase(page, cpu, profileDir, "typing", () => typeLocally(page));
        await timePhase(page, cpu, profileDir, "remote burst", () =>
          typeDuringBurst(page, peer, paragraph(TYPING_BLOCK) + typed)
        );
        await timePhase(page, cpu, profileDir, "scroll", () => scrollAndType(page));
      } finally {
        await cpu.send("Emulation.setCPUThrottlingRate", { rate: 1 });
        await cpu.detach();
      }
    } finally {
      await bob.close();
    }
  } finally {
    await alice.close();
  }
});
