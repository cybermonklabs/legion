/** @stack real
 *  A real document room must join two signed-in editors and deliver Bob's edits to Alice.
 *  The Go server also writes each quote anchor into the shared document as a comment mark. */
import { createHash } from "node:crypto";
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
import {
  createComment,
  createIssue,
  createIssueArtifact,
  createProject,
  documentBase,
  getIssue,
  listComments,
} from "./api";
import { connectedDot } from "./editor";
import { installReactCommitMeasurement } from "./large-document-react-commits";
import { buildLargeDocumentSeed, census, type LargeDocumentSeed } from "./large-document-seed";
import { sql } from "./psql";
import { resetDatabase, sqlLiteral } from "./seed";
import { median } from "./shard-split";
import { asUser } from "./users";

const COMMENT_BATCH = 4;
const LOCAL_KEYS = "abcdefghijklmnopqrstuvwxyz";
const REMOTE_KEYS = "0123456789abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMN";
const TYPED_KEYS = 50;
const REMOTE_ARRIVAL_TIMEOUT_MS = 10_000;
const SCROLL_STEPS = 50;
type Setting = { rate: number; viewport: ViewportSize };
/** Each run of a setting measures its floors first, at the setting's viewport and each floor's own
 *  CPU slowdown, then the app. A floor has no editor, Y.Doc or room, and its figures only print. */
const SETTINGS = [
  {
    rate: 2,
    viewport: { width: 1440, height: 900 },
    floors: [
      { phase: "bare element", rate: 2 },
      { phase: "static page", rate: 2 },
    ],
  },
  {
    rate: 4,
    viewport: { width: 390, height: 844 },
    floors: [
      { phase: "bare element", rate: 4 },
      { phase: "bare element", rate: 2 },
      { phase: "static page", rate: 4 },
    ],
  },
] satisfies (Setting & { floors: { phase: FloorPhase; rate: number }[] })[];
const PRESS_BUDGET_MS = 200;
// The capped document's first open, on the profiled run, drew in 70.3 s on a builds node with no
// gVisor (Job infra-7750-open-diag, 4 CPUs); a second reader's open of it drew in 13.1 s.
const OPEN_TIMEOUT_MS = 180_000;
const SERVER_DONE_TIMEOUT_MS = 240_000;
const EDITOR = 'article[aria-label="Document"] [data-write-path="live"] [role="textbox"]';
const FLOOR_ROOT = "#floor";

let artifactToWaitOut: string | undefined;

const APP_PHASES = ["typing", "remote burst", "scroll"] as const;
type FloorPhase = "bare element" | "static page";
type MeasuredPhase = (typeof APP_PHASES)[number] | FloorPhase;
type Target = { index: number; text: string };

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

function paragraphNear(seed: LargeDocumentSeed, middle: number): Target {
  for (let index = middle; index < seed.blocks.length; index++) {
    const block = seed.blocks[index];
    if (block.type === "paragraph" && !seed.quotes.includes(block.text)) {
      return { index, text: block.text };
    }
  }
  throw new Error(`no unmarked paragraph at or after block ${middle + 1}`);
}

async function seedDocument(seed: LargeDocumentSeed): Promise<SeededDocument> {
  const started = performance.now();
  const { limits, seed: size } = census;
  const { markdown, quotes } = seed;
  const bytes = Buffer.byteLength(markdown);
  expect(seed.blocks.length, "seed top-level blocks").toBe(size.topLevelBlocks);
  expect(seed.counts, "seed mix").toEqual(size.blocksByType);
  expect(bytes, "seed bytes").toBe(size.bytes);
  expect(createHash("sha256").update(markdown).digest("hex"), "seed markdown sha256").toBe(
    size.sha256
  );
  expect(bytes, "seed byte cap").toBeLessThanOrEqual(limits.maxDocumentBytes);
  expect(size.elementsWithMarks, "marked seed element cap").toBeLessThanOrEqual(
    limits.maxDocumentElements
  );
  if (bytes < limits.maxDocumentBytes) {
    expect(
      size.elementsWithMarks,
      "marked seed within 1% of the element cap"
    ).toBeGreaterThanOrEqual(limits.maxDocumentElements * 0.99);
  }
  const mix = Object.entries(size.blocksByType).map(([kind, count]) => `${kind} ${count}`);
  console.log(
    `large document size: ${size.topLevelBlocks} top-level blocks (${mix.join(", ")}), ${size.elements} elements (${size.elementsWithMarks} with marks) of ${limits.maxDocumentElements}, ${bytes} bytes of ${limits.maxDocumentBytes}`
  );
  await createProject({ key: "COST", name: "Large document cost" });
  const issue = await createIssue({
    project: "COST",
    spec: markdown,
    title: "A ledger at the document size limit",
  });
  artifactToWaitOut = issue.primary_artifact_id;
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
  const document = (await getIssue(issue.key)).artifacts?.find(
    ({ id }) => id === issue.primary_artifact_id
  );
  if (!document) throw new Error(`${issue.key} has no primary document`);
  console.log(
    `large document seed: ${marks.length} anchors in ${((performance.now() - started) / 1000).toFixed(2)} s`
  );
  return { key: issue.key, document, marks };
}

async function openEditableSpec(page: Page, key: string, seed: LargeDocumentSeed, who: string) {
  const started = performance.now();
  await page.goto(`/issues/${key}/spec`);
  await expect(page.locator('article[aria-label="Document"]')).toHaveAttribute(
    "data-document-drawn",
    "true",
    { timeout: OPEN_TIMEOUT_MS }
  );
  console.log(
    `large document open (${who}): drawn in ${((performance.now() - started) / 1000).toFixed(1)} s`
  );
  await expect(connectedDot(page)).toHaveText("connected");
  await expect(page.locator(EDITOR)).toHaveAttribute("contenteditable", "true");
  const shape = await page.locator(EDITOR).evaluate((editor) => ({
    blocks: editor.childElementCount,
    last: editor.lastElementChild?.textContent,
  }));
  expect(shape).toEqual({ blocks: seed.blocks.length, last: seed.blocks.at(-1)?.text });
}

function installMeasurement(page: Page, selector: string, remoteBlock: number) {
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
        let element = node instanceof Element ? node : node.parentElement;
        if (phase !== "bare element" && phase !== "static page") {
          const paragraph = element?.closest("p");
          return paragraph?.parentElement === editor ? paragraph : null;
        }
        while (element && element !== editor && element.parentElement !== editor) {
          element = element.parentElement;
        }
        return element?.parentElement === editor ? element : null;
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
    { selector, remoteBlock, remoteKeys: REMOTE_KEYS }
  );
}

async function placeCaretAtEnd(page: Page, { index, text }: Target, selector = EDITOR) {
  await page.locator(selector).evaluate(
    (node, { index, text }) => {
      const editor = node as HTMLElement;
      const block = editor.children.item(index);
      if (!block || block.textContent !== text)
        throw new Error(`block ${index + 1} does not hold ${text}`);
      // A static page's measured block is its own editing host; elsewhere the editor is.
      const host = editor.isContentEditable ? editor : (block as HTMLElement);
      host.focus({ preventScroll: true });
      block.scrollIntoView({ block: "center", behavior: "instant" });
      const range = document.createRange();
      range.selectNodeContents(block.querySelector("p") ?? block);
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

function quantiles(sorted: number[]): { median: number; p75: number } {
  sorted.sort((a, b) => a - b);
  if (sorted.length === 0) return { median: Number.NaN, p75: Number.NaN };
  return { median: median(sorted), p75: sorted[Math.ceil(sorted.length * 0.75) - 1] };
}

/** Draw the same top-level sequence without booting the app or ProseMirror: in one bare editable
 *  element, or as a static page in which only the measured block is editable. */
async function measureFloor(
  browser: Browser,
  { rate, viewport }: Setting,
  seed: LargeDocumentSeed,
  phase: FloorPhase,
  label: string,
  profileDir: string | undefined
) {
  const page = await browser.newPage({ viewport });
  try {
    await installMeasurement(page, FLOOR_ROOT, -1);
    const editable = phase === "bare element" ? " contenteditable" : "";
    const html = `<!doctype html><meta name="viewport" content="width=device-width"><style>p{margin:0 0 12px}</style><div id="floor"${editable}></div>`;
    await page.goto(`data:text/html,${encodeURIComponent(html)}`);
    const middle = Math.floor(seed.blocks.length / 2);
    await page.locator(FLOOR_ROOT).evaluate(
      (root, { blocks, editableBlock }) => {
        const tags = {
          paragraph: "p",
          heading: "h2",
          blockquote: "blockquote",
          ask: "section",
          requirement: "section",
        } as const;
        const fragment = document.createDocumentFragment();
        for (const [index, { type, text }] of blocks.entries()) {
          const block = document.createElement(tags[type]);
          if (type === "paragraph" || type === "heading") {
            block.textContent = text;
          } else {
            const p = document.createElement("p");
            p.textContent = text;
            block.append(p);
          }
          if (index === editableBlock) block.contentEditable = "true";
          fragment.append(block);
        }
        root.append(fragment);
      },
      { blocks: seed.blocks, editableBlock: phase === "static page" ? middle : -1 }
    );
    const target = { index: middle, text: seed.blocks[middle].text };
    const cpu = await page.context().newCDPSession(page);
    try {
      await cpu.send("Emulation.setCPUThrottlingRate", { rate });
      if (profileDir) {
        await cpu.send("Performance.enable");
        await cpu.send("Profiler.enable");
      }
      return await timePhase(page, cpu, profileDir, label, phase, () =>
        typeLocally(page, target, FLOOR_ROOT)
      );
    } finally {
      await cpu.send("Emulation.setCPUThrottlingRate", { rate: 1 });
      await cpu.detach();
    }
  } finally {
    await page.close();
  }
}

async function typeLocally(page: Page, target: Target, selector = EDITOR) {
  let { text } = target;
  await placeCaretAtEnd(page, target, selector);
  const keys = Array.from({ length: TYPED_KEYS }, (_, index) => localKey(index));
  for (const key of keys) {
    await press(page, key, text);
    text += key;
  }
  expect(
    await page
      .locator(selector)
      .evaluate(
        (editor, index) => window.__largeDocumentCost.textOf(editor.children.item(index)),
        target.index
      )
  ).toBe(text);
  return keys;
}

async function typeDuringBurst(page: Page, bob: Page, target: Target, remote: Target) {
  let { text } = target;
  await placeCaretAtEnd(page, target);
  const first = localKey(0);
  const keys = [first];
  await press(page, first, text);
  text += first;
  const burst = async () => {
    for (const key of REMOTE_KEYS) {
      const started = performance.now();
      await bob.keyboard.press(key);
      // Paces Bob's remote keys at one each 50 ms, the burst rate this phase measures.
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
      if (rest > 0) {
        // Holds the reader's presses to one each 100 ms, the typing rate this phase measures.
        await delay(rest);
      }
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
        remote.index
      )
  ).toBe(remote.text + REMOTE_KEYS);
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
    const delta = await editor.evaluate(
      (editor, { step, steps }) => {
        const port = document.scrollingElement;
        if (!port) throw new Error("the document has no scroll port");
        // The requirements list follows the editor. Stop with the last block at mid-viewport,
        // above the phone's fixed bottom sheet, not at the page's end or under the sheet.
        const block = editor.lastElementChild;
        if (!block) throw new Error("the editor has no last block");
        const rect = block.getBoundingClientRect();
        const end = Math.min(
          port.scrollTop + rect.top + rect.height / 2 - port.clientHeight / 2,
          port.scrollHeight - port.clientHeight
        );
        const remaining = end - port.scrollTop;
        // Reserve a little extra for the last wheel event; integer scroll positions round.
        return Math.ceil(remaining / (steps - step)) + (step === steps - 1 ? 1 : 0);
      },
      { step, steps: SCROLL_STEPS }
    );
    await page.mouse.move(start.x, start.y);
    await page.mouse.wheel(0, delta);
    // The page function waits until the wheel leaves two still frames, so it reads a settled scroll.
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
        let startY = y;
        if (last) {
          const block = editor.lastElementChild;
          const rect = block?.getBoundingClientRect();
          if (
            !block ||
            !rect ||
            !block.contains(document.elementFromPoint(x, rect.y + rect.height / 2))
          ) {
            throw new Error("the last block is not on screen before the last press");
          }
          startY = rect.y + rect.height / 2;
        }
        // A heading or a typed block can now be at the wheel's landing point. Look for the
        // nearest ordinary paragraph, skipping comment spans so a press cannot split a mark.
        // The click goes to the middle of the paragraph's part on screen, not to the probe
        // point: a probe can hit a paragraph within a few pixels of its edge, and a version the
        // server writes before the click can move the paragraph that far.
        for (let offset = 0; offset < innerHeight; offset += 4) {
          for (const at of [startY + offset, startY - offset]) {
            const block = document.elementFromPoint(x, at)?.closest("p");
            if (block?.parentElement === editor && !block.querySelector("span[data-id]")) {
              const rect = block.getBoundingClientRect();
              const middle = (Math.max(rect.top, 0) + Math.min(rect.bottom, innerHeight)) / 2;
              return {
                x,
                y: middle,
                text: window.__largeDocumentCost.textOf(block),
                top: previous,
              };
            }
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
  label: string,
  phase: MeasuredPhase,
  run: () => Promise<string[]>
) {
  const reading = `${label} ${phase}`;
  const profileName = phase.replaceAll(" ", "-");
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
      console.log(`large document ${reading}: requests ${JSON.stringify(counts)}`);
      await writeFile(
        join(profileDir, `${profileName}.requests.json`),
        JSON.stringify(counts, null, 2)
      );
      const { profile } = await cpu.send("Profiler.stop");
      profileStart = profile.startTime;
      await writeFile(join(profileDir, `${profileName}.cpuprofile`), JSON.stringify(profile));
    }
  }
  const { start, presses, longTasks, arrivals, finalText } = result;
  if (profileDir && phase !== "bare element" && phase !== "static page") {
    // The measured phase has ended above, so the commit recorder holds every commit it records.
    const react = await page.evaluate(() => window.__largeDocumentReact?.finish());
    if (react === undefined || react.rendererCount === 0) {
      console.log(`large document ${reading}: React commits unavailable`);
    } else {
      const editing = react.commits.filter((commit) => commit.editing);
      const perPress = presses.map(
        ({ down, paint }) => editing.filter(({ at }) => down <= at && at <= paint).length
      );
      console.log(
        `large document ${reading}: React commits ${react.commits.length}, focused ${editing.length}, max per press ${Math.max(0, ...perPress)}`
      );
      await writeFile(
        join(profileDir, `${profileName}.react-commits.json`),
        JSON.stringify({ ...react, perPress }, null, 2)
      );
    }
  }
  const slowest = presses.reduce<Press | undefined>(
    (max, press) => (!max || press.duration > max.duration ? press : max),
    undefined
  );
  const slowestMs = slowest?.duration ?? Number.NaN;
  // Core Web Vitals' interaction measure skips one slowest interaction in each 50, so from 50
  // presses it reads the second slowest. Printed beside the slowest; nothing asserts on it.
  const secondSlowestMs =
    presses
      .map(({ duration }) => duration)
      .sort((a, b) => b - a)
      .at(1) ?? Number.NaN;
  const longestTask = Math.max(0, ...longTasks);
  const totalTasks = longTasks.reduce((sum, duration) => sum + duration, 0);
  const { median, p75 } = quantiles(presses.map(({ duration }) => duration));
  console.log(
    `large document ${reading}: ${presses.length} presses; slowest ${slowestMs.toFixed(1)} ms; second slowest ${secondSlowestMs.toFixed(1)} ms; long tasks ${longTasks.length}, longest ${longestTask.toFixed(1)} ms, total ${totalTasks.toFixed(1)} ms; p75 ${p75.toFixed(1)} ms; median ${median.toFixed(1)} ms`
  );
  if (profileDir && slowest) {
    const at =
      navigationStart !== undefined && profileStart !== undefined
        ? `${(navigationStart * 1000 + slowest.down - profileStart / 1000).toFixed(1)} ms into the CPU profile`
        : `${(slowest.down - start).toFixed(1)} ms from phase start`;
    console.log(`large document ${reading}: slowest key ${slowest.key} at ${at}`);
    const offset =
      navigationStart !== undefined && profileStart !== undefined
        ? navigationStart * 1000 - profileStart / 1000
        : null;
    await writeFile(
      join(profileDir, `${profileName}.presses.json`),
      JSON.stringify({ offset, presses })
    );
  }
  expect(presses.length, `${reading}: measured presses`).toBeGreaterThan(0);
  expect(
    presses.map(({ key }) => key),
    `${reading}: trusted frame samples match keys sent`
  ).toEqual(keys);
  expect(
    presses.filter(({ hasText }) => !hasText),
    `${reading}: the caret and typed text after every press`
  ).toEqual([]);
  expect(finalText, `${reading}: each edited block still has its typed text`).toBe(true);
  if (phase === "remote burst") {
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
    let previous = 0;
    for (const { scroll } of presses) {
      expect(scroll, "the scroll position at the next press").toBeGreaterThan(previous);
      previous = scroll;
    }
  }
  return { typedText: keys.join(""), slowestMs, secondSlowestMs };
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

type SeededDocument = {
  key: string;
  document: { id: string; name: string };
  marks: { block: string; mark: string; text: string }[];
};

async function measureApp(
  browser: Browser,
  { rate, viewport }: Setting,
  seed: LargeDocumentSeed,
  { key, marks }: SeededDocument,
  label: string,
  profileDir: string | undefined
) {
  const local = paragraphNear(seed, Math.floor(seed.blocks.length / 2));
  const remote = paragraphNear(seed, Math.floor(seed.blocks.length * 0.9));
  const alice = await asUser(browser, "alice", { viewport });
  try {
    const page = await alice.newPage();
    await installMeasurement(page, EDITOR, remote.index);
    if (profileDir) await installReactCommitMeasurement(page, EDITOR);
    await openEditableSpec(
      page,
      key,
      seed,
      `${label}, measured reader${profileDir ? ", profiled" : ""}`
    );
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
    const bob = await asUser(browser, "bob", { viewport });
    try {
      const peer = await bob.newPage();
      await openEditableSpec(peer, key, seed, `${label}, peer`);
      await placeCaretAtEnd(peer, remote);
      await page.bringToFront();
      const cpu = await alice.newCDPSession(page);
      await cpu.send("Emulation.setCPUThrottlingRate", { rate });
      try {
        if (profileDir) {
          await cpu.send("Performance.enable");
          await cpu.send("Profiler.enable");
        }
        const typed = await timePhase(page, cpu, profileDir, label, "typing", () =>
          typeLocally(page, local)
        );
        const burst = await timePhase(page, cpu, profileDir, label, "remote burst", () =>
          typeDuringBurst(page, peer, { ...local, text: local.text + typed.typedText }, remote)
        );
        const scroll = await timePhase(page, cpu, profileDir, label, "scroll", () =>
          scrollAndType(page)
        );
        return { typing: typed, "remote burst": burst, scroll };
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
}

/** The runs a width needs before its bound is read: the fourth smallest of five runs' slowest
 *  presses stands for the 75th percentile (R3; d-large-doc). */
const BOUND_RUNS = 5;
const BOUND_RANK = 4;

/** The fourth smallest of `slowest`, or undefined for fewer than five runs. */
function boundReading(slowest: readonly number[]): number | undefined {
  if (slowest.length < BOUND_RUNS) return undefined;
  return [...slowest].sort((a, b) => a - b)[BOUND_RANK - 1];
}

/** One phase's presses over a setting's runs, labelled by the setting the phase ran at. */
type PhaseRuns = {
  label: string;
  phase: MeasuredPhase;
  slowest: number[];
  secondSlowest: number[];
};

/** Print the runs' slowest presses and their second slowest presses, each with its fourth smallest
 *  against 200 ms. The row does not fail on either: the parent INFRA-7712's pull request makes it
 *  fail at that bound (R3; d-large-doc). */
function printRuns({ label, phase, slowest, secondSlowest }: PhaseRuns) {
  for (const [which, presses] of [
    ["slowest", slowest],
    ["second slowest", secondSlowest],
  ] as const) {
    const fourth = boundReading(presses);
    console.log(
      `large document ${label} ${phase}: runs' ${which} presses ${presses.map((ms) => ms.toFixed(1)).join(", ")} ms; ${fourth === undefined ? `no fourth smallest: ${presses.length} of ${BOUND_RUNS} runs` : `fourth smallest ${fourth.toFixed(1)} ms, ${fourth <= PRESS_BUDGET_MS ? "within" : "above"} ${PRESS_BUDGET_MS} ms`}`
    );
  }
}

function settingLabel({ rate, viewport }: Setting) {
  return `${rate}x at ${viewport.width}x${viewport.height}`;
}

/** A setting's profile directory for the first run, named by its label; none for a later run. */
async function profileDirectory(root: string | undefined, run: number, setting: Setting) {
  if (!root || run !== 1) return undefined;
  const directory = join(root, settingLabel(setting).replaceAll(" ", "-"));
  await mkdir(directory, { recursive: true });
  return directory;
}

// SLOW(>=2s): seeds a capped document, then measures app and floor runs at two settings.
test("a large marked document measures its presses and prints the fourth smallest of five runs against 200 ms", async ({
  browser,
}) => {
  const runCount = process.env.LARGE_DOCUMENT_RUNS || "5";
  if (!/^[1-5]$/.test(runCount)) {
    throw new Error("LARGE_DOCUMENT_RUNS must be an integer from 1 to 5");
  }
  const runsPerSetting = Number(runCount);
  // Seed/reset: 70 s. A pair of runs: 476 s at 2x plus an estimated 825 s at 4x, plus 15 s for
  // the floors added after that sizing: in one pod run (gVisor, slower than CI's runner) the
  // static page took 3.3 s at 2x, the bare element at 2x and 390x844 5.9 s, the static page at
  // 4x 5.0 s. Add 15 per cent, leaving harness setup and teardown to the CI step's larger budget.
  test.setTimeout((70 + (1301 + 15) * runsPerSetting) * 1150);
  expect(test.info().config.workers, "the timing row needs the machine to itself").toBe(1);
  await resetDatabase();
  const seed = buildLargeDocumentSeed();
  const world = await seedDocument(seed);
  const profileRoot = process.env.LARGE_DOCUMENT_PROFILE;
  for (const setting of SETTINGS) {
    const label = settingLabel(setting);
    const app = APP_PHASES.map((phase) => ({
      label,
      phase,
      slowest: [] as number[],
      secondSlowest: [] as number[],
    }));
    const floors = setting.floors.map(({ phase, rate }) => {
      const at = { rate, viewport: setting.viewport };
      return {
        at,
        label: settingLabel(at),
        phase,
        slowest: [] as number[],
        secondSlowest: [] as number[],
      };
    });
    for (let run = 1; run <= runsPerSetting; run++) {
      const started = performance.now();
      if (run !== 1 || setting !== SETTINGS[0]) {
        // The last run's edits were real. Restore the same document, with its existing
        // quote marks, rather than starting the next sample with different words.
        const restored = await createIssueArtifact(world.key, {
          content: seed.markdown,
          name: world.document.name,
          precondition: await documentBase(world.document.id),
        });
        expect(restored.artifact.id, "restored the same document").toBe(world.document.id);
      }
      for (const floor of floors) {
        const measured = await measureFloor(
          browser,
          floor.at,
          seed,
          floor.phase,
          `${floor.label} run ${run}/${runsPerSetting}`,
          await profileDirectory(profileRoot, run, floor.at)
        );
        floor.slowest.push(measured.slowestMs);
        floor.secondSlowest.push(measured.secondSlowestMs);
      }
      const runLabel = `${label} run ${run}/${runsPerSetting}`;
      const measured = await measureApp(
        browser,
        setting,
        seed,
        world,
        runLabel,
        await profileDirectory(profileRoot, run, setting)
      );
      for (const reading of app) {
        reading.slowest.push(measured[reading.phase].slowestMs);
        reading.secondSlowest.push(measured[reading.phase].secondSlowestMs);
      }
      console.log(
        `large document ${runLabel}: ${((performance.now() - started) / 1000).toFixed(2)} s`
      );
    }
    for (const reading of [...app, ...floors]) printRuns(reading);
    // A width measured with fewer than five runs (`cost-runs` below 5) has no bound to read,
    // so the row reads red: only a five-run run can pass.
    expect
      .soft(
        runsPerSetting,
        `${label}: ${runsPerSetting} runs measured; the bound needs ${BOUND_RUNS}`
      )
      .toBe(BOUND_RUNS);
  }
});
