/** @stack real
 *  A real document room must join two signed-in editors and deliver Bob's edits to Alice.
 *  The Go server also writes each quote anchor into the shared document as a comment mark. */
import { createHash } from "node:crypto";
import { mkdir, readFile, rm, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { setTimeout as delay } from "node:timers/promises";
import { gzipSync } from "node:zlib";
import {
  type Browser,
  type CDPSession,
  expect,
  type Page,
  type Request,
  test,
  type ViewportSize,
} from "@playwright/test";
import type {
  PlacementInterval,
  PlacementPart,
  PlacementParts,
  PlacementToken,
} from "../web/src/features/doc/placement-time";
import {
  createComment,
  createIssue,
  createIssueArtifact,
  createProject,
  documentBase,
  getArtifactText,
  getIssue,
  listComments,
} from "./api";
import { connectedDot } from "./editor";
import {
  emptyParts,
  type PlacementReading,
  type PlacementSummary,
  summarizePlacementWork,
} from "./large-document-placement";
import { installReactCommitMeasurement } from "./large-document-react-commits";
import { buildLargeDocumentSeed, census, type LargeDocumentSeed } from "./large-document-seed";
import { measureStartToEdit, START_TO_EDIT_TIMEOUT_MS } from "./large-document-start-to-edit";
import { sql } from "./psql";
import { resetDatabase } from "./reset";
import { sqlLiteral } from "./seed";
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
// gVisor (4 CPUs); a second reader's open of it drew in 13.1 s.
const OPEN_TIMEOUT_MS = 180_000;
/** The time each run of the markdown-file mode has from its start; every open of that mode, and
 *  its start-to-edit page, waits up to what is left of it. */
const FILE_RUN_TIMEOUT_MS = 600_000;
/** The markdown file `LARGE_DOCUMENT_MARKDOWN` names, seeded in place of the census seed (e2e/
 *  README.md, "Large-document cost"). Its text names private repositories and the row's output
 *  reaches logs, so with it no line, message or diff of the row carries document text. */
const MARKDOWN_FILE = process.env.LARGE_DOCUMENT_MARKDOWN || undefined;
/** Where each app phase's Chromium performance trace goes (`LARGE_DOCUMENT_PLACEMENT_TRACE`). A
 *  traced run also times the tracing, so its figures are slower than an untraced run's. */
const PLACEMENT_TRACE = process.env.LARGE_DOCUMENT_PLACEMENT_TRACE || undefined;
/** `LARGE_DOCUMENT_PLACEMENT=absent` names a build with no placement collector, as at the `main`
 *  a head's cost is compared against: the row then prints the presses and no placement figure.
 *  Unset, a page with no collector fails the row, and so does a collector on an `absent` build. */
const PLACEMENT_ABSENT = placementAbsent();

function placementAbsent(): boolean {
  const value = process.env.LARGE_DOCUMENT_PLACEMENT;
  if (value === undefined || value === "") return false;
  if (value === "absent") return true;
  throw new Error(
    `LARGE_DOCUMENT_PLACEMENT must be unset or "absent", not ${JSON.stringify(value)}`
  );
}
const PLACEMENT_TRACE_CATEGORIES = [
  "devtools.timeline",
  "disabled-by-default-devtools.timeline",
  "disabled-by-default-devtools.timeline.frame",
  "disabled-by-default-v8.cpu_profiler",
  "blink.user_timing",
  "v8.execute",
];
/** The user-timing mark a traced phase sets as it starts, which places its intervals, read on
 *  `performance.now()`'s clock, on the trace's clock. */
const PLACEMENT_TRACE_MARK = "large-document-placement-phase";
/** The collector's parts, in the order the row prints them: the keys of `emptyParts`, whose
 *  return type holds every part, so a part added later is printed too. */
const PLACEMENT_PARTS = Object.keys(emptyParts()) as readonly PlacementPart[];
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
  end: number;
  /** Null on a page with no placement collector. */
  placementIntervals: PlacementInterval[] | null;
  unfinishedPlacements: PlacementToken[];
  placementSinceLoad: PlacementParts | null;
  presses: Press[];
  longTasks: number[];
  arrivals: [string, number][];
  finalText: boolean;
};

declare global {
  interface Window {
    __largeDocumentCost: {
      start: (phase: MeasuredPhase) => void;
      watchRemote: (remoteBlock: number) => void;
      arm: (key: string, text: string, named: string) => void;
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

/** A markdown file's paragraphs to type in, which no seed names, picked by where they stand in the
 *  drawn editor's text rather than by block count, since one paragraph can hold nearly all of it:
 *  the local target is the top-level `p` that holds the character at half the editor's text, and
 *  the remote one the `p` that holds the character at 90 per cent. Where that block is no `p` with
 *  text, or the remote one is the local one, the nearest other `p` with text after it stands in,
 *  else the nearest before it. The texts are read as the measurement reads them (`textOf`), with
 *  no collaborator's caret in them; they stay in memory, and the line printed and an error name
 *  numbers only. */
async function drawnParagraphs(page: Page): Promise<{ local: Target; remote: Target }> {
  const { blocks, local, remote } = await page.locator(EDITOR).evaluate((editor) => {
    const children = [...editor.children];
    const texts = children.map((block) => window.__largeDocumentCost.textOf(block));
    const total = texts.reduce((sum, text) => sum + text.length, 0);
    function blockHolding(at: number) {
      let end = 0;
      for (const [index, text] of texts.entries()) {
        end += text.length;
        if (at < end) return index;
      }
      return Math.max(0, texts.length - 1);
    }
    function paragraphNearest(from: number, other: number) {
      const indexes = [...texts.keys()];
      const order = [...indexes.slice(from), ...indexes.slice(0, from).reverse()];
      const found = order.find(
        (index) => index !== other && children[index].tagName === "P" && texts[index].length > 0
      );
      return found ?? -1;
    }
    const localIndex = paragraphNearest(blockHolding(Math.floor(total / 2)), -1);
    if (localIndex < 0) {
      throw new Error(`no paragraph with text among ${children.length} top-level blocks`);
    }
    const remoteIndex = paragraphNearest(blockHolding(Math.floor(total * 0.9)), localIndex);
    if (remoteIndex < 0) {
      throw new Error(`no second paragraph with text among ${children.length} top-level blocks`);
    }
    return {
      blocks: children.length,
      local: { index: localIndex, text: texts[localIndex] },
      remote: { index: remoteIndex, text: texts[remoteIndex] },
    };
  });
  console.log(
    `large document targets: local block ${local.index + 1} of ${blocks} (${local.text.length} characters), remote block ${remote.index + 1} of ${blocks} (${remote.text.length} characters)`
  );
  return { local, remote };
}

function sha256(text: string): string {
  return createHash("sha256").update(text).digest("hex");
}

/** A document text as the row's output may carry it: the text itself for the census seed, and for
 *  a markdown file only its length and sha256, since that file's text must reach no output. A
 *  check of a block's text compares these, so its diff carries no more than they do. */
function printable(text: string): string {
  if (MARKDOWN_FILE === undefined) return text;
  return `${text.length} characters, sha256 ${sha256(text)}`;
}

/** Runs an API call that carries or answers the document's text. With a markdown file, a failed
 *  call's error keeps only the request and the status its message starts with (e2e/api.ts): the
 *  server's answer after them may quote the file. */
async function withoutAnswer<T>(call: () => Promise<T>): Promise<T> {
  if (MARKDOWN_FILE === undefined) return call();
  try {
    return await call();
  } catch (error) {
    const request =
      error instanceof Error ? /^\S+ \S+ failed: \d+/.exec(error.message)?.[0] : undefined;
    throw new Error(
      `${request ?? "an API call failed"}; its answer is left out, as it may quote the markdown file`
    );
  }
}

/** Checks the census seed against `e2e/large-document-census.json`, and prints its size. */
function checkSeed(seed: LargeDocumentSeed) {
  const { limits, seed: size } = census;
  const { markdown } = seed;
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
}

/** Anchors a review comment on each of the seed's quotes, and answers the comment mark the server
 *  wrote into the document for each: a block and a mark of its own in every stretch. */
async function anchorQuotes(
  key: string,
  artifactId: string,
  quotes: string[]
): Promise<SeededDocument["marks"]> {
  const ids: string[] = [];
  for (let from = 0; from < quotes.length; from += COMMENT_BATCH) {
    const batch = await Promise.all(
      quotes
        .slice(from, from + COMMENT_BATCH)
        .map((quote) =>
          createComment(key, { anchor: { artifact: "spec", quote }, body: `Review ${quote}` })
        )
    );
    ids.push(...batch.map(({ id }) => id));
  }
  const comments = new Map((await listComments(key, artifactId)).map((row) => [row.id, row]));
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
  return marks;
}

/** Seeds the issue whose spec the row measures: the census seed, checked first, with a comment
 *  anchored on each of its quotes; or, for a markdown file, the file's text with none. */
async function seedDocument(
  seed: LargeDocumentSeed | undefined,
  markdown: string
): Promise<SeededDocument> {
  const started = performance.now();
  if (seed) checkSeed(seed);
  else console.log(`large document markdown file: ${Buffer.byteLength(markdown)} bytes`);
  await createProject({ key: "COST", name: "Large document cost" });
  const issue = await withoutAnswer(() =>
    createIssue({ project: "COST", spec: markdown, title: "A ledger at the document size limit" })
  );
  artifactToWaitOut = issue.primary_artifact_id;
  const marks = seed ? await anchorQuotes(issue.key, issue.primary_artifact_id, seed.quotes) : [];
  const document = (await getIssue(issue.key)).artifacts?.find(
    ({ id }) => id === issue.primary_artifact_id
  );
  if (!document) throw new Error(`${issue.key} has no primary document`);
  if (seed) {
    console.log(
      `large document seed: ${marks.length} anchors in ${((performance.now() - started) / 1000).toFixed(2)} s`
    );
  }
  return { key: issue.key, document, marks };
}

/** How long the next wait may take: the time left before `deadline`, a `performance.now()`
 *  reading, rounded up so that the wait ends no sooner than the deadline, and 1 ms at least, since
 *  a Playwright timeout of 0 waits for ever. */
function timeLeft(deadline: number): () => number {
  return () => Math.max(1, Math.ceil(deadline - performance.now()));
}

/** A reader's open of the spec: the document drawn, the room connected, the editor editable, and
 *  its shape: the seed's block count and last block, or, for a markdown file, one block at least.
 *  Each wait takes the timeout `waits` answers as it begins. */
async function openEditableSpec(
  page: Page,
  key: string,
  seed: LargeDocumentSeed | undefined,
  who: string,
  waits: RunWaits
) {
  const started = performance.now();
  await page.goto(`/issues/${key}/spec`, { timeout: waits.openStep() });
  await expect(page.locator('article[aria-label="Document"]')).toHaveAttribute(
    "data-document-drawn",
    "true",
    { timeout: waits.openDrawn() }
  );
  console.log(
    `large document open (${who}): drawn in ${((performance.now() - started) / 1000).toFixed(1)} s`
  );
  await expect(connectedDot(page)).toHaveText("connected", { timeout: waits.openStep() });
  await expect(page.locator(EDITOR)).toHaveAttribute("contenteditable", "true", {
    timeout: waits.openStep(),
  });
  if (seed) {
    const shape = await page.locator(EDITOR).evaluate((editor) => ({
      blocks: editor.childElementCount,
      last: editor.lastElementChild?.textContent,
    }));
    expect(shape).toEqual({ blocks: seed.blocks.length, last: seed.blocks.at(-1)?.text });
  } else {
    const drawnBlocks = await page.locator(EDITOR).evaluate((editor) => editor.childElementCount);
    expect(drawnBlocks, "the drawn editor's top-level blocks").toBeGreaterThan(0);
  }
}

function installMeasurement(page: Page, selector: string) {
  return page.addInitScript(
    ({ selector, remoteKeys }) => {
      window.__dispatchPlacementTimingEnabled = true;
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
          const placements = window.__dispatchPlacementTiming;
          if (placements !== undefined) {
            placements.intervals = [];
            placements.unfinished.clear();
            placements.enabled = true;
          }
          eventObserver = new PerformanceObserver((list) => readEvents(list.getEntries()));
          eventObserver.observe({
            type: "event",
            durationThreshold: 16,
          } as PerformanceObserverInit);
          taskObserver = new PerformanceObserver((list) => tasks.push(...list.getEntries()));
          taskObserver.observe({ type: "longtask" });
        },
        watchRemote(remoteBlock) {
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
        },
        arm(key, text, named) {
          const block = caretBlock();
          if (!block || textOf(block) !== text)
            throw new Error(`before ${key}: caret is not in ${named}`);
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
          const placements = window.__dispatchPlacementTiming;
          if (placements !== undefined) {
            // The last press's window ends once a frame and an idle period pass with no new
            // placement work.
            let count = -1;
            while (count !== placements.intervals.length) {
              count = placements.intervals.length;
              await afterPaint();
              const { promise, resolve } = Promise.withResolvers<void>();
              requestIdleCallback(() => resolve());
              await promise;
            }
            placements.enabled = false;
          }
          const end = performance.now();
          for (const press of presses) {
            press.eventDuration = eventDurations.get(press.down) ?? 0;
            press.duration = Math.max(press.duration, press.eventDuration);
          }
          return {
            start,
            end,
            placementIntervals: placements === undefined ? null : placements.intervals,
            unfinishedPlacements: [...(placements?.unfinished ?? [])],
            placementSinceLoad: placements === undefined ? null : { ...placements.sinceLoad },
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
    { selector, remoteKeys: REMOTE_KEYS }
  );
}

/** Puts the caret at the end of `target`'s block and answers the block's text there, as the
 *  measurement reads it. The census mode holds the block to the target's text. A markdown file's
 *  block is read without a collaborator's drawn caret, and where its text is no longer the text the
 *  caller expected, a line gives the change in numbers and the phase types on the text found. */
async function placeCaretAtEnd(page: Page, { index, text }: Target, selector = EDITOR) {
  // The page reads the text in the task that places the caret, and the phase types on that very
  // reading; the branches below only print how it differs from the text the caller expected.
  const current = await page.locator(selector).evaluate(
    (node, { index, text, named, markdownFile }) => {
      const editor = node as HTMLElement;
      const block = editor.children.item(index);
      // A markdown file's block is read as `textOf` of `installMeasurement` reads it, which a
      // peer's page has not got: a collaborator's caret drawn in the block is none of its text.
      let held = block?.textContent ?? "";
      if (markdownFile && block?.querySelector(".proof-collab-cursor")) {
        const copy = block.cloneNode(true) as Element;
        for (const cursor of copy.querySelectorAll(".proof-collab-cursor")) cursor.remove();
        held = copy.textContent ?? "";
      }
      if (!block || (!markdownFile && held !== text))
        throw new Error(`block ${index + 1} does not hold ${named}`);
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
      return held;
    },
    { index, text, named: printable(text), markdownFile: MARKDOWN_FILE !== undefined }
  );
  if (current !== text) {
    // How many characters the two texts share at the start, and how many at the end.
    const shorter = Math.min(text.length, current.length);
    let first = 0;
    while (first < shorter && text[first] === current[first]) first += 1;
    let fromEnd = 0;
    while (
      fromEnd < shorter - first &&
      text[text.length - 1 - fromEnd] === current[current.length - 1 - fromEnd]
    )
      fromEnd += 1;
    console.log(
      `large document target block ${index + 1} changed before typing: ${text.length} -> ${current.length} characters, first difference at character ${first}, last difference at character ${fromEnd} from the end`
    );
  }
  return current;
}

async function press(page: Page, key: string, previous: string) {
  await page.evaluate(
    ({ key, previous, named }) => window.__largeDocumentCost.arm(key, previous, named),
    { key, previous, named: printable(previous) }
  );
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
    await installMeasurement(page, FLOOR_ROOT);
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
      return await timePhase(
        page,
        cpu,
        profileDir,
        label,
        phase,
        async () => (await typeLocally(page, target, FLOOR_ROOT)).keys
      );
    } finally {
      await cpu.send("Emulation.setCPUThrottlingRate", { rate: 1 });
      await cpu.detach();
    }
  } finally {
    await page.close();
  }
}

/** Types `TYPED_KEYS` keys at the end of `target`'s block, on the text `placeCaretAtEnd` found
 *  there, and answers the keys and the block's text they leave. */
async function typeLocally(page: Page, target: Target, selector = EDITOR) {
  let text = await placeCaretAtEnd(page, target, selector);
  const keys = Array.from({ length: TYPED_KEYS }, (_, index) => localKey(index));
  for (const key of keys) {
    await press(page, key, text);
    text += key;
  }
  expect(
    printable(
      await page
        .locator(selector)
        .evaluate(
          (editor, index) => window.__largeDocumentCost.textOf(editor.children.item(index)),
          target.index
        )
    )
  ).toBe(printable(text));
  return { keys, text };
}

async function typeDuringBurst(page: Page, bob: Page, target: Target, remote: Target) {
  await page.evaluate((index) => window.__largeDocumentCost.watchRemote(index), remote.index);
  let text = await placeCaretAtEnd(page, target);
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
    printable(
      await page
        .locator(EDITOR)
        .evaluate(
          (editor, index) => window.__largeDocumentCost.textOf(editor.children.item(index)),
          remote.index
        )
    )
  ).toBe(printable(remote.text + REMOTE_KEYS));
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
      async (editor, { last, top, x, y, middleColumn }) => {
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
        // Every other click goes to the paragraph's horizontal middle, not the probe's column:
        // ProseMirror reads a press within 10 px and 500 ms of the one before as a double click,
        // and the next as a triple click, which selects the whole paragraph. Over paragraphs of
        // one height, or one paragraph taller than the screen, clicks in one column can each land
        // a few pixels from the last.
        for (let offset = 0; offset < innerHeight; offset += 4) {
          for (const at of [startY + offset, startY - offset]) {
            const block = document.elementFromPoint(x, at)?.closest("p");
            if (block?.parentElement === editor && !block.querySelector("span[data-id]")) {
              const rect = block.getBoundingClientRect();
              const middle = (Math.max(rect.top, 0) + Math.min(rect.bottom, innerHeight)) / 2;
              return {
                x: middleColumn ? rect.left + rect.width / 2 : x,
                y: middle,
                text: window.__largeDocumentCost.textOf(block),
                top: previous,
              };
            }
          }
        }
        throw new Error(`no on-screen paragraph after scrolling to ${previous}`);
      },
      { last, top, x: start.x, y: start.y, middleColumn: step % 2 === 1 }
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
  const app = phase !== "bare element" && phase !== "static page";
  const traced = PLACEMENT_TRACE !== undefined && app;
  const browser = page.context().browser();
  if (traced) {
    if (!browser) throw new Error("a placement trace needs the page's browser");
    await browser.startTracing(page, { categories: PLACEMENT_TRACE_CATEGORIES });
  }
  let traceMark: number | undefined;
  let trace: Buffer | undefined;
  let keys: string[];
  let result: PhaseResult;
  try {
    traceMark = await page.evaluate(
      ({ phase, mark }) => {
        window.__largeDocumentReact?.start();
        window.__largeDocumentCost.start(phase);
        return mark === undefined ? undefined : performance.mark(mark).startTime;
      },
      { phase, mark: traced ? PLACEMENT_TRACE_MARK : undefined }
    );
    keys = await run();
    // This read ends the phase; waiting would count work after its last press.
    result = await page.evaluate(() => window.__largeDocumentCost.finish());
  } finally {
    if (traced) trace = await browser?.stopTracing();
    if (profileDir) {
      page.off("request", countRequest);
      const counts = Object.fromEntries([...requests].sort(([a], [b]) => a.localeCompare(b)));
      // A request's address can carry a markdown file's text, a picture's or a link's, so with
      // one the line counts the requests and only the file below holds their addresses.
      console.log(
        MARKDOWN_FILE === undefined
          ? `large document ${reading}: requests ${JSON.stringify(counts)}`
          : `large document ${reading}: ${Object.values(counts).reduce((sum, count) => sum + count, 0)} requests, by address in ${profileName}.requests.json`
      );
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
  if (app && (result.placementIntervals === null) !== PLACEMENT_ABSENT) {
    throw new Error(
      PLACEMENT_ABSENT
        ? `${reading}: LARGE_DOCUMENT_PLACEMENT=absent, but the page has a placement collector`
        : `${reading}: the page has no placement collector`
    );
  }
  const placement =
    !app || result.placementIntervals === null
      ? undefined
      : summarizePlacementWork(
          result.placementIntervals,
          presses.map(({ down }) => down),
          result.start,
          result.end,
          result.unfinishedPlacements
        );
  const tracePath =
    placement === undefined
      ? undefined
      : await reportPlacement({
          reading,
          result,
          placement,
          profileDir,
          profileName,
          trace,
          traceMark,
        });
  if (profileDir && app) {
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
  return { slowestMs, secondSlowestMs, placement, trace: tracePath };
}

/** Prints a phase's placement figures, attaches their evidence to the row's result and writes it
 *  beside a profiled run's files, and saves a traced phase's trace with the place of its worst
 *  presses. Answers the trace's path, or undefined for a phase with no trace. */
async function reportPlacement({
  reading,
  result,
  placement,
  profileDir,
  profileName,
  trace,
  traceMark,
}: {
  reading: string;
  result: PhaseResult;
  placement: PlacementSummary;
  profileDir: string | undefined;
  profileName: string;
  trace: Buffer | undefined;
  traceMark: number | undefined;
}): Promise<string | undefined> {
  const { presses } = result;
  const coverage =
    placement.unfinished.length === 0
      ? ""
      : `incomplete/unknown (${placement.unfinished.length} unfinished); completed work only; `;
  console.log(
    `large document ${reading} placement (elapsed upper bound): ${coverage}largest per press ${largestPerPress(placement.presses, "total").toFixed(1)} ms; total ${placement.total.toFixed(1)} ms; outside windows ${placement.outside.total.toFixed(1)} ms`
  );
  for (const part of PLACEMENT_PARTS) {
    console.log(
      `large document ${reading} placement ${partLabel(part)}: ${coverage}largest per press ${largestPerPress(placement.presses, part).toFixed(1)} ms; count ${placement.counts[part]}; total ${placement.parts[part].toFixed(1)} ms; outside windows ${placement.outside.parts[part].toFixed(1)} ms`
    );
  }
  const sinceLoad = result.placementSinceLoad;
  console.log(
    `large document ${reading} placement callbacks since the page loaded: ${PLACEMENT_PARTS.map((part) => `${part} ${sinceLoad?.[part] ?? 0}`).join(", ")}`
  );
  const evidence = JSON.stringify({
    attribution: "interval start in [keydown, next keydown); last window ends at idle",
    partTimes:
      "exclusive; overlaps belong to the innermost open interval: the last started or, at an equal start, the one that ends first; cards is an elapsed upper bound from render start to the list's last layout effect",
    start: result.start,
    end: result.end,
    intervals: result.placementIntervals,
    unfinished: result.unfinishedPlacements,
    sinceLoad: result.placementSinceLoad,
    presses,
    placement,
  });
  await test.info().attach(`${reading} placement`, {
    body: evidence,
    contentType: "application/json",
  });
  if (profileDir) {
    await writeFile(join(profileDir, `${profileName}.placement.json`), evidence);
  }
  if (trace === undefined || PLACEMENT_TRACE === undefined) return undefined;
  await mkdir(PLACEMENT_TRACE, { recursive: true });
  const base = join(PLACEMENT_TRACE, reading.replaceAll(/[^A-Za-z0-9.]+/g, "-"));
  const tracePath = `${base}.trace.json.gz`;
  await writeFile(tracePath, gzipSync(trace));
  const worst = (figure: (press: PlacementReading) => number) => {
    const index = placement.presses.reduce(
      (best, press, at) => (figure(press) > figure(placement.presses[best]) ? at : best),
      0
    );
    return {
      index,
      key: presses[index]?.key,
      from: presses[index]?.down,
      until: presses[index + 1]?.down ?? result.end,
      ms: placement.presses[index] === undefined ? 0 : figure(placement.presses[index]),
    };
  };
  await writeFile(
    `${base}.presses.json`,
    JSON.stringify({
      mark: { name: PLACEMENT_TRACE_MARK, startTime: traceMark },
      trace: tracePath,
      complete: placement.unfinished.length === 0,
      unfinished: placement.unfinished,
      worstCompleted: {
        total: worst(({ total }) => total),
        ...Object.fromEntries(
          PLACEMENT_PARTS.map((part) => [part, worst(({ parts }) => parts[part])])
        ),
      },
    })
  );
  return tracePath;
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

/** One app run. The start-to-edit figure comes first, on a page of its own at the setting's CPU
 *  slowdown (`measureStartToEdit`); the measured reader and the peer then open at no slowdown, and
 *  the phases run at the setting's slowdown. `policy` names the targets, and each wait of the run
 *  takes its timeout from `waits`. */
async function measureApp(
  browser: Browser,
  { rate, viewport }: Setting,
  policy: RunPolicy,
  world: SeededDocument,
  label: string,
  profileDir: string | undefined,
  waits: RunWaits
) {
  const { seed } = policy;
  const { key, marks } = world;
  const alice = await asUser(browser, "alice", { viewport });
  try {
    const startToEdit = await measureStartToEdit(alice, rate, label, {
      key,
      selector: EDITOR,
      storedText: async () =>
        sha256((await withoutAnswer(() => getArtifactText(world.document.id))).markdown),
      wait: waits.startToEdit,
    });
    console.log(`large document start-to-edit (${label}): ${startToEdit.toFixed(1)} ms`);
    const page = await alice.newPage();
    await installMeasurement(page, EDITOR);
    if (profileDir) await installReactCommitMeasurement(page, EDITOR);
    await openEditableSpec(
      page,
      key,
      seed,
      `${label}, measured reader${profileDir ? ", profiled" : ""}`,
      waits
    );
    const { local, remote } = await policy.targets(page);
    if (seed) {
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
    }
    const bob = await asUser(browser, "bob", { viewport });
    try {
      const peer = await bob.newPage();
      await openEditableSpec(peer, key, seed, `${label}, peer`, waits);
      const remoteText = await placeCaretAtEnd(peer, remote);
      await page.bringToFront();
      const cpu = await alice.newCDPSession(page);
      await cpu.send("Emulation.setCPUThrottlingRate", { rate });
      try {
        if (profileDir) {
          await cpu.send("Performance.enable");
          await cpu.send("Profiler.enable");
        }
        // The burst types on the text the typing phase left, read again where its caret goes.
        let localText = local.text;
        const typed = await timePhase(page, cpu, profileDir, label, "typing", async () => {
          const typing = await typeLocally(page, local);
          localText = typing.text;
          return typing.keys;
        });
        const burst = await timePhase(page, cpu, profileDir, label, "remote burst", () =>
          typeDuringBurst(
            page,
            peer,
            { ...local, text: localText },
            { ...remote, text: remoteText }
          )
        );
        const scroll = await timePhase(page, cpu, profileDir, label, "scroll", () =>
          scrollAndType(page)
        );
        return { startToEdit, typing: typed, "remote burst": burst, scroll };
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
 *  against 200 ms. The row does not fail on either: failing at that bound belongs to the change
 *  that cuts the presses to it. */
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

function partLabel(part: PlacementPart): string {
  return part === "cards" ? "cards (elapsed upper bound, exclusive)" : `${part} (exclusive)`;
}

/** A phase's largest per-press placement time, of every part (`total`) or of one, or 0 with no
 *  press. */
function largestPerPress(
  presses: readonly PlacementReading[],
  part: "total" | PlacementPart
): number {
  return Math.max(
    0,
    ...presses.map((press) => (part === "total" ? press.total : press.parts[part]))
  );
}

/** Print a phase's runs' largest per-press placement times with their fourth smallest, then each
 *  part's, with each run's count of that part. They judge nothing: they record where press time
 *  goes. Answers the runs whose figure is a fourth smallest. */
function printPlacementRuns(label: string, phase: MeasuredPhase, runs: PlacementSummary[]) {
  const readings = new Set<number>();
  const incomplete = runs.some(({ unfinished }) => unfinished.length > 0);
  for (const part of ["total", ...PLACEMENT_PARTS] as const) {
    const figures = runs.map(({ presses }) => largestPerPress(presses, part));
    const fourth = incomplete ? undefined : boundReading(figures);
    if (fourth !== undefined) readings.add(figures.indexOf(fourth));
    const counts =
      part === "total" ? "" : `; counts ${runs.map(({ counts }) => counts[part]).join(", ")}`;
    console.log(
      `large document ${label} ${phase} placement ${part === "total" ? "total" : partLabel(part)}: runs' largest per-press times ${figures.map((ms, index) => (runs[index].unfinished.length === 0 ? ms.toFixed(1) : "incomplete/unknown")).join(", ")} ms${counts}; ${incomplete ? "fourth smallest incomplete/unknown" : fourth === undefined ? `no fourth smallest: ${figures.length} of ${BOUND_RUNS} runs` : `fourth smallest ${fourth.toFixed(1)} ms`}`
    );
  }
  return readings;
}

/** Print a setting's start-to-edit figures with their fourth smallest, in `printRuns`'s form. The
 *  figure judges nothing, so no bound stands beside it. */
function printStartToEdit(label: string, figures: readonly number[]) {
  const fourth = boundReading(figures);
  console.log(
    `large document start-to-edit (${label}): runs' figures ${figures.map((ms) => ms.toFixed(1)).join(", ")} ms; ${fourth === undefined ? `no fourth smallest: ${figures.length} of ${BOUND_RUNS} runs` : `fourth smallest ${fourth.toFixed(1)} ms`}`
  );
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

/** How long each wait of one run may take, as its mode decides (`RunPolicy`): each function
 *  answers a Playwright timeout as its wait begins. */
type RunWaits = {
  /** An open's navigation, and each of its checks once the document is drawn; undefined keeps
   *  Playwright's default. */
  openStep: () => number | undefined;
  /** An open's wait for the drawn document. */
  openDrawn: () => number;
  /** Each step of a start-to-edit wait that begins at `from`, a `performance.now()` reading. */
  startToEdit: (from: number) => () => number;
};

/** What a run of the row's mode waits for, where it types and when it stops, decided once where
 *  the row chooses its mode (`chooseMode`). */
type RunPolicy = {
  /** The census seed, which the seed's checks and the floors read; none for a markdown file. */
  seed: LargeDocumentSeed | undefined;
  /** The seconds the row's timeout allows each run beyond the census runs' measured maxima. */
  runAllowanceSeconds: number;
  /** The paragraphs a run types in, read once the measured reader's editor is drawn on `page`. */
  targets: (page: Page) => Promise<{ local: Target; remote: Target }>;
  /** One run, `label` naming it and `started`, a `performance.now()` reading, its start, measured
   *  with its waits: the run's answer, or undefined where it was not done within the mode's limit
   *  on a run. */
  run: <T>(request: {
    browser: Browser;
    label: string;
    started: number;
    measureRun: (waits: RunWaits) => Promise<T>;
  }) => Promise<T | undefined>;
};

/** The census seed's policy: an open's navigation and its checks after the drawn document keep
 *  Playwright's default timeouts, its drawn document has `OPEN_TIMEOUT_MS`, each wait of the
 *  start-to-edit page has `START_TO_EDIT_TIMEOUT_MS` from its own start, and a run has no limit of
 *  its own. The seed names the targets. */
function censusPolicy(seed: LargeDocumentSeed): RunPolicy {
  const waits: RunWaits = {
    openStep: () => undefined,
    openDrawn: () => OPEN_TIMEOUT_MS,
    startToEdit: (from) => timeLeft(from + START_TO_EDIT_TIMEOUT_MS),
  };
  return {
    seed,
    runAllowanceSeconds: 0,
    targets: async () => ({
      local: paragraphNear(seed, Math.floor(seed.blocks.length / 2)),
      remote: paragraphNear(seed, Math.floor(seed.blocks.length * 0.9)),
    }),
    run: ({ measureRun }) => measureRun(waits),
  };
}

/** A markdown file's run, held to its deadline: the run's answer, or undefined where the run had
 *  not finished by then, once the browser's contexts, the run's own, are closed so that no page
 *  work goes on. A run that failed before its deadline fails the row as a census run does. */
async function withinRun<T>(
  browser: Browser,
  deadline: number,
  run: () => Promise<T>
): Promise<T | undefined> {
  const finished = new AbortController();
  const ran = run().then(
    (value) => ({ value }),
    (error: unknown) => ({ error })
  );
  // The deadline is this mode's own limit on a run, not a guess at when some state arrives.
  const late = delay(Math.max(0, deadline - performance.now()), undefined, {
    signal: finished.signal,
  }).catch(() => undefined);
  const outcome = await Promise.race([ran, late]);
  finished.abort();
  if (outcome && "value" in outcome) return outcome.value;
  if (outcome && performance.now() < deadline) throw outcome.error;
  await Promise.all(browser.contexts().map((context) => context.close()));
  await ran;
  return undefined;
}

/** A markdown file's policy: each run has `FILE_RUN_TIMEOUT_MS` from its start, which the row's
 *  timeout allows in full, and every wait of its opens and of its start-to-edit page waits up to
 *  what is left of it. A run not done by then prints `above 600 s` and answers nothing
 *  (`withinRun`). The drawn editor names the targets (`drawnParagraphs`). */
const markdownFilePolicy: RunPolicy = {
  seed: undefined,
  runAllowanceSeconds: FILE_RUN_TIMEOUT_MS / 1000,
  targets: drawnParagraphs,
  run: async ({ browser, label, started, measureRun }) => {
    const deadline = started + FILE_RUN_TIMEOUT_MS;
    const left = timeLeft(deadline);
    const measured = await withinRun(browser, deadline, () =>
      measureRun({ openStep: left, openDrawn: left, startToEdit: () => left })
    );
    if (measured === undefined) {
      console.log(`large document ${label}: above ${FILE_RUN_TIMEOUT_MS / 1000} s`);
    }
    return measured;
  },
};

/** The row's mode, chosen once: with `LARGE_DOCUMENT_MARKDOWN`, the markdown file's text and its
 *  policy, else the census seed's markdown and the census policy. */
async function chooseMode(): Promise<{ markdown: string; policy: RunPolicy }> {
  if (MARKDOWN_FILE !== undefined) {
    return { markdown: await readFile(MARKDOWN_FILE, "utf8"), policy: markdownFilePolicy };
  }
  const seed = buildLargeDocumentSeed();
  return { markdown: seed.markdown, policy: censusPolicy(seed) };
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
  const { markdown, policy } = await chooseMode();
  // CI run 48206458551 measured maxima of 121.78 s at 2x and 378.83 s at 4x, including
  // the floors and each run's whole start-to-edit page. Allow 70 s for the 54.83 s seed
  // and reset/indexing. A markdown file's run may take its whole 600 s on top, at each run
  // of each setting. Add 15 per cent, leaving harness setup and teardown to the CI step's
  // larger budget (.github/ci-notes/dispatch-browser.md#the-large-document-cost-job-and-its-budget).
  const fileSeconds = policy.runAllowanceSeconds * SETTINGS.length * runsPerSetting;
  test.setTimeout(Math.ceil((70 + (121.78 + 378.83) * runsPerSetting + fileSeconds) * 1150));
  expect(test.info().config.workers, "the timing row needs the machine to itself").toBe(1);
  await resetDatabase();
  const { seed } = policy;
  const world = await seedDocument(seed, markdown);
  const profileRoot = process.env.LARGE_DOCUMENT_PROFILE;
  if (!seed) console.log("large document floors: not measured with a markdown file");
  for (const setting of SETTINGS) {
    const label = settingLabel(setting);
    const app = APP_PHASES.map((phase) => ({
      label,
      phase,
      slowest: [] as number[],
      secondSlowest: [] as number[],
      placement: [] as PlacementSummary[],
      traces: [] as (string | undefined)[],
    }));
    // A markdown file's runs measure no floors: a floor draws the seed's blocks.
    const floors = seed
      ? setting.floors.map(({ phase, rate }) => {
          const at = { rate, viewport: setting.viewport };
          return {
            at,
            label: settingLabel(at),
            phase,
            seed,
            slowest: [] as number[],
            secondSlowest: [] as number[],
          };
        })
      : [];
    const startToEdit: number[] = [];
    for (let run = 1; run <= runsPerSetting; run++) {
      const started = performance.now();
      const runLabel = `${label} run ${run}/${runsPerSetting}`;
      const measureRun = async (waits: RunWaits) => {
        if (run !== 1 || setting !== SETTINGS[0]) {
          // The last run's edits were real. Restore the same document, with its existing
          // quote marks, rather than starting the next sample with different words.
          const restored = await withoutAnswer(async () =>
            createIssueArtifact(world.key, {
              content: markdown,
              name: world.document.name,
              precondition: await documentBase(world.document.id),
            })
          );
          expect(restored.artifact.id, "restored the same document").toBe(world.document.id);
        }
        for (const floor of floors) {
          const measured = await measureFloor(
            browser,
            floor.at,
            floor.seed,
            floor.phase,
            `${floor.label} run ${run}/${runsPerSetting}`,
            await profileDirectory(profileRoot, run, floor.at)
          );
          floor.slowest.push(measured.slowestMs);
          floor.secondSlowest.push(measured.secondSlowestMs);
        }
        return measureApp(
          browser,
          setting,
          policy,
          world,
          runLabel,
          await profileDirectory(profileRoot, run, setting),
          waits
        );
      };
      const measured = await policy.run({ browser, label: runLabel, started, measureRun });
      // A run past its mode's limit ends the row, with no later run or setting and no failure of
      // its own.
      if (!measured) return;
      startToEdit.push(measured.startToEdit);
      for (const reading of app) {
        reading.slowest.push(measured[reading.phase].slowestMs);
        reading.secondSlowest.push(measured[reading.phase].secondSlowestMs);
        const placement = measured[reading.phase].placement;
        if (placement !== undefined) reading.placement.push(placement);
        reading.traces.push(measured[reading.phase].trace);
      }
      console.log(
        `large document ${runLabel}: ${((performance.now() - started) / 1000).toFixed(2)} s`
      );
    }
    for (const reading of [...app, ...floors]) printRuns(reading);
    for (const reading of app) {
      const kept = PLACEMENT_ABSENT
        ? new Set<number>()
        : printPlacementRuns(label, reading.phase, reading.placement);
      // A traced setting keeps the trace of each run whose figure is a fourth smallest, and with
      // fewer than five runs every trace.
      for (const [run, trace] of reading.traces.entries()) {
        if (trace === undefined) continue;
        if (kept.size === 0 || kept.has(run)) {
          console.log(
            `large document ${label} ${reading.phase} placement trace of run ${run + 1}: ${trace}`
          );
        } else {
          await rm(trace);
        }
      }
    }
    printStartToEdit(label, startToEdit);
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
