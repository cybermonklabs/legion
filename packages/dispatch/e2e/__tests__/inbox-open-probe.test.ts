import { expect, test } from "bun:test";
import {
  type Element as PageElement,
  type Node as PageNode,
  PropertySymbol,
  Window,
} from "happy-dom";
import {
  AGENT_SPAN_CLASS,
  BYLINE_LINK_GROUP,
  BYLINE_TAIL_ATTRIBUTE,
  CUT_LINE_HOST,
  CUT_LINE_INK_MUTED,
  CUT_LINE_INK_MUTED_STRONG,
  CUT_LINE_WORDS,
  INLINE_LINK_CLASS,
  LINK_CLASS,
  LINK_WORDS_CLASS,
  MARK_CLASS,
  NAME_BOX_CLASS,
  WRAPPING_NAME_CLASS,
} from "../../web/src/features/refs/byline-classes";
import {
  INBOX_OPEN_HOLDER_KINDS,
  INBOX_OPEN_MISSING,
  INBOX_OPEN_TEXT_BOX_ATTRIBUTE,
  inboxOpenDemanded,
} from "../../web/src/lib/inbox-open-end";
import {
  type BuildSide,
  type InsertionProbeRecord,
  insertionProbeEnd,
  insertionProbeScript,
  pressResultSelector,
} from "../inbox-open-press-record";

// The insertion probe's page script, run from its source text in happy-dom's `Window` as the
// recorder injects it into Chromium: it tags, as each element is put into the selected result,
// the untagged elements the shared holder list names, observes element paints and nothing else,
// and records the insertions, the demanded elements in view at the page's mark, and that mark's
// moment, and on the candidate the same view at its arming and in each frame after a change.

const RESULT = '[data-inbox-thread="thread-1"]';
const PREFIX = "inbox-open-probe:desktop/issue-comment/first-1:";

interface InstalledProbe {
  arm(target: string, prefix: string): void;
  decide(moment: number): void;
  stop(moment: number | null): InsertionProbeRecord | null;
}

/** A Chromium element entry as the probe reads it. */
interface FakeEntry {
  readonly element: PageElement | null;
  readonly identifier: string;
  readonly renderTime: number;
  readonly loadTime: number;
  readonly intersectionRect: { readonly width: number; readonly height: number };
}

/** A page of the build `side` with the probe installed, a fake `PerformanceObserver` whose
 *  observers the test hands entries, and every option each observer asked for. */
function probedPage(html: string, side: BuildSide) {
  const page = new Window();
  page.document.body.innerHTML = html;
  const observers: {
    callback: (list: { getEntries(): FakeEntry[] }) => void;
    held: FakeEntry[];
  }[] = [];
  const asked: unknown[] = [];
  class FakeObserver {
    readonly #own: { callback: (list: { getEntries(): FakeEntry[] }) => void; held: FakeEntry[] };
    constructor(callback: (list: { getEntries(): FakeEntry[] }) => void) {
      this.#own = { callback, held: [] };
      observers.push(this.#own);
    }
    observe(options: unknown) {
      asked.push(options);
    }
    disconnect() {}
    takeRecords() {
      return this.#own.held.splice(0);
    }
  }
  Object.defineProperty(page, "PerformanceObserver", { configurable: true, value: FakeObserver });
  new Function("window", "document", insertionProbeScript(side))(page, page.document);
  const installed: unknown = Reflect.get(page, "__insertionProbe");
  if (installed === undefined) throw new Error("insertionProbeScript installed no probe");
  const probe = installed as InstalledProbe;
  const get = (selector: string): PageElement => {
    const found = page.document.querySelector(selector);
    if (found === null) throw new Error(`the page holds no ${selector}`);
    return found;
  };
  // Taken before a row counts the probe's own frame requests by replacing the page's.
  const frame = page.requestAnimationFrame.bind(page);
  return {
    asked,
    get,
    page,
    /** Hands the live observer a paint of `element` at `renderTime`, in view unless `shown` is
     *  false, under the identifier it carries. */
    paint(element: PageElement, renderTime: number, shown = true) {
      const observer = observers.at(-1);
      if (observer === undefined) throw new Error("the probe observes no paints");
      observer.callback({
        getEntries: () => [
          {
            element,
            identifier: element.getAttribute("elementtiming") ?? "",
            intersectionRect: shown ? { height: 20, width: 600 } : { height: 0, width: 0 },
            loadTime: 0,
            renderTime,
          },
        ],
      });
    },
    probe,
    /** Lets the page's mutation observers, which happy-dom calls from its microtask queue, and the
     *  probe's next frame run: two frames, since happy-dom's `waitUntilComplete` waits for every
     *  frame callback, and the move watch asks for one in each frame while it observes. */
    settle: () =>
      new Promise<void>((resolve) => {
        frame(() => frame(() => resolve()));
      }),
  };
}

/** Places `element` at `top` in the 1024 × 768 window, 20 px tall. */
function placeAt(element: PageElement, top: number): void {
  Object.defineProperty(element, "getBoundingClientRect", {
    configurable: true,
    value: () => ({ bottom: top + 20, height: 20, left: 0, right: 600, top, width: 600 }),
  });
}

test("the probe tags at insertion, inside the result, only the untagged elements the shared list names", async () => {
  const { get, page, probe, settle } = probedPage(
    `<section data-inbox-thread="thread-1"><div class="dispatch-markdown"><p id="before">Drawn before the press</p></div></section>`,
    "base"
  );
  try {
    probe.arm(RESULT, PREFIX);
    get(RESULT).insertAdjacentHTML(
      "beforeend",
      `<div class="dispatch-markdown"><p id="fresh">Fresh words</p><p id="owned" elementtiming="inbox-open:4:thread-1:«r1»">The application's words</p><div id="plain">Unnamed words</div></div><p id="loose">Words outside any body</p>`
    );
    page.document.body.insertAdjacentHTML("beforeend", `<p id="outside">Outside the result</p>`);
    await settle();

    expect(get("#fresh").getAttribute("elementtiming")).toBe(`${PREFIX}1`);
    expect(get("#owned").getAttribute("elementtiming")).toBe("inbox-open:4:thread-1:«r1»");
    expect(get("#plain").hasAttribute("elementtiming")).toBe(false);
    expect(get("#loose").hasAttribute("elementtiming")).toBe(false);
    expect(get("#before").hasAttribute("elementtiming")).toBe(false);
    expect(get("#outside").hasAttribute("elementtiming")).toBe(false);

    // Put in again, a tagged element keeps the tag it carries.
    const fresh = get("#fresh");
    fresh.remove();
    get(RESULT).append(fresh);
    await settle();
    expect(fresh.getAttribute("elementtiming")).toBe(`${PREFIX}1`);
    expect(probe.stop(null)?.tagged).toEqual({ markdown: 1 });
  } finally {
    await page.happyDOM.abort();
  }
});

test("the probe observes element paints alone and makes no profile, trace or user-timing mark", async () => {
  const { asked, get, page, probe, settle } = probedPage(
    `<section data-inbox-thread="thread-1"></section>`,
    "base"
  );
  const made: string[] = [];
  // happy-dom's window hands out the process's own `performance`, so the stubs come off in the
  // `finally` and leave behind exactly what was there.
  const timing = page.performance;
  const kept = (["mark", "measure"] as const).map(
    (name) => [name, Object.getOwnPropertyDescriptor(timing, name)] as const
  );
  try {
    for (const [name] of kept) {
      Object.defineProperty(timing, name, {
        configurable: true,
        value: () => made.push(`performance.${name}`),
      });
    }
    for (const name of ["profile", "profileEnd", "time", "timeStamp"] as const) {
      Object.defineProperty(page.console, name, {
        configurable: true,
        value: () => made.push(`console.${name}`),
      });
    }
    probe.arm(RESULT, PREFIX);
    get(RESULT).insertAdjacentHTML(
      "beforeend",
      `<div class="dispatch-markdown"><p>Words</p></div>`
    );
    await settle();
    probe.decide(page.performance.now());
    probe.stop(null);

    expect(asked).toEqual([{ type: "element" }]);
    expect(made).toEqual([]);
  } finally {
    for (const [name, descriptor] of kept) {
      if (descriptor === undefined) Reflect.deleteProperty(timing, name);
      else Object.defineProperty(timing, name, descriptor);
    }
    await page.happyDOM.abort();
  }
});

test("the probe records each insertion, the demanded elements in view at the mark and the mark's moment, and its record ends the open at the latest in-view paint", async () => {
  const { get, page, paint, probe, settle } = probedPage(
    `<section data-inbox-thread="thread-1"></section>`,
    "base"
  );
  try {
    probe.arm(RESULT, PREFIX);
    get(RESULT).insertAdjacentHTML(
      "beforeend",
      `<div class="dispatch-markdown"><p id="first">First words</p><p id="owned" elementtiming="inbox-open:4:thread-1:«r2»">The application's words</p><p id="empty"></p><p id="below">Below the fold</p></div>`
    );
    await settle();
    placeAt(get("#first"), 0);
    placeAt(get("#owned"), 40);
    placeAt(get("#empty"), 80);
    placeAt(get("#below"), 2_000);
    const inserted = page.performance.now();
    paint(get("#first"), inserted + 30);
    paint(get("#owned"), inserted + 45);
    paint(get("#below"), inserted + 50, false);
    const moment = inserted + 60;
    probe.decide(moment);
    probe.decide(moment + 500);
    const record = probe.stop(moment);
    if (record === null) throw new Error("the probe kept no record");

    expect(record.prefix).toBe(PREFIX);
    expect(record.tagged).toEqual({ markdown: 3 });
    expect(record.decision?.moment).toBe(moment);
    expect(record.decision?.inView.map(({ identifier, name }) => [identifier, name])).toEqual([
      [`${PREFIX}1`, "p: First words"],
      ["inbox-open:4:thread-1:«r2»", "p: The application's words"],
    ]);
    const first = record.decision?.inView[0]?.element;
    const owned = record.decision?.inView[1]?.element;
    expect(record.entries.map(({ element, renderTime }) => [element, renderTime])).toEqual([
      [first, inserted + 30],
      [owned, inserted + 45],
      [expect.any(Number), inserted + 50],
    ]);
    expect(record.entries[2]?.intersectionRect).toEqual({ height: 0, width: 0 });
    // Only the elements the decision or an entry names keep their insertions.
    expect(new Set(record.insertions.map(({ element }) => element))).toEqual(
      new Set(record.entries.map(({ element }) => element))
    );
    for (const { at } of record.insertions) expect(at).toBeLessThanOrEqual(inserted);
    expect(insertionProbeEnd(record)).toEqual({ credited: [], end: inserted + 45 });
  } finally {
    await page.happyDOM.abort();
  }
});

/**
 * A record as the eligibility control's decision press made it: the option spans put in at the
 * open's draw and again by the document's placement after completion, each painted after each
 * insertion; the page's mark arriving after the application's native wait. Input at 1000; the
 * frame after the draw began at 1_075, and the placement's frame changed nothing in view.
 */
const placedAgain: InsertionProbeRecord = {
  decision: {
    inView: [
      { element: 1, identifier: `${PREFIX}1`, name: "span: The list" },
      { element: 2, identifier: `${PREFIX}2`, name: "span: The thread" },
    ],
    moment: 2_080,
  },
  entries: [1, 2].flatMap((element) => [
    {
      element,
      identifier: `${PREFIX}${element}`,
      intersectionRect: { height: 20, width: 80 },
      renderTime: 1_083,
    },
    {
      element,
      identifier: `${PREFIX}${element}`,
      intersectionRect: { height: 20, width: 80 },
      renderTime: 1_395,
    },
  ]),
  frames: [
    { inView: [], moment: 990 },
    {
      inView: [
        { element: 1, identifier: `${PREFIX}1`, name: "span: The list" },
        { element: 2, identifier: `${PREFIX}2`, name: "span: The thread" },
      ],
      moment: 1_075,
    },
  ],
  insertions: [1, 2].flatMap((element) => [
    { at: 1_072, element },
    { at: 1_382, element },
  ]),
  prefix: PREFIX,
  tagged: { option: 2 },
};

test("an estimate the candidate's application marked after its native wait is read at its completion, the press's start plus its duration, so a later placement of the same elements moves no end", () => {
  const estimate = {
    at: 2_080,
    context: {
      duration_ms: 78.4,
      element_timing: "supported",
      press_to_mark_ms: 1_080,
      render_source: "frame_bound",
    },
  };
  expect(insertionProbeEnd(placedAgain, estimate)).toEqual({ credited: [], end: 1_083 });
});

test("a mark of `main`, which writes no element_timing and sends its estimate at completion, and a native mark, are read where they arrived", () => {
  const base = {
    at: 2_080,
    context: { duration_ms: 78.4, press_to_mark_ms: 1_080, render_source: "frame_bound" },
  };
  expect(insertionProbeEnd(placedAgain, base)).toEqual({ credited: [], end: 1_395 });
  const native = {
    at: 2_080,
    context: {
      duration_ms: 83,
      element_timing: "supported",
      press_to_mark_ms: 1_080,
      render_source: "element",
    },
  };
  expect(insertionProbeEnd(placedAgain, native)).toEqual({ credited: [], end: 1_395 });
});

test("an entry painted after the element was put in again past the decision belongs to that later draw, never to the end", () => {
  const decision = placedAgain.decision;
  if (decision === null) throw new Error("the record put in again holds no decision");
  const record = { ...placedAgain, decision: { ...decision, moment: 1_200 } };
  expect(insertionProbeEnd(record, null)).toEqual({ credited: [], end: 1_083 });
});

/** A candidate page's estimate of an open pressed at `pressed` that completed at `completed`, sent
 *  at `arrived`, once the application's native wait had passed. */
const estimateAt = (pressed: number, completed: number, arrived: number) => ({
  at: arrived,
  context: {
    duration_ms: completed - pressed,
    element_timing: "supported",
    press_to_mark_ms: arrived - pressed,
    render_source: "frame_bound",
  },
});

test("on the candidate an element in view at the decision moment that leaves the view before the mark arrives is still judged, so its paint out of view makes the open a missing observation", async () => {
  const { get, page, paint, probe, settle } = probedPage(
    `<section data-inbox-thread="thread-1"></section>`,
    "candidate"
  );
  try {
    probe.arm(RESULT, PREFIX);
    const pressed = page.performance.now();
    get(RESULT).insertAdjacentHTML(
      "beforeend",
      `<div class="dispatch-markdown" data-inbox-open-body=""><p id="kept">Kept in view</p><p id="passing">In view at completion alone</p></div>`
    );
    placeAt(get("#kept"), 0);
    placeAt(get("#passing"), 2_000);
    await settle();
    const drawn = page.performance.now();
    paint(get("#kept"), drawn);
    paint(get("#passing"), drawn, false);
    // A scroll brings it into view with no insertion, so Chromium makes no later entry for it.
    placeAt(get("#passing"), 40);
    get(RESULT).dispatchEvent(new page.Event("scroll"));
    await settle();
    const completed = page.performance.now();
    placeAt(get("#passing"), 2_000);
    get(RESULT).dispatchEvent(new page.Event("scroll"));
    await settle();
    const arrived = page.performance.now();
    probe.decide(arrived);
    const record = probe.stop(arrived);
    if (record === null) throw new Error("the probe kept no record");

    expect(record.decision?.inView.map(({ name }) => name)).toEqual(["p: Kept in view"]);
    expect(insertionProbeEnd(record, estimateAt(pressed, completed, arrived))).toEqual({
      missing: [
        { name: "p: In view at completion alone", reason: INBOX_OPEN_MISSING.paintedOutOfView },
      ],
    });
  } finally {
    await page.happyDOM.abort();
  }
});

test("on the candidate an element that comes into view only after the decision moment is not judged", async () => {
  const { get, page, paint, probe, settle } = probedPage(
    `<section data-inbox-thread="thread-1"></section>`,
    "candidate"
  );
  try {
    probe.arm(RESULT, PREFIX);
    const pressed = page.performance.now();
    get(RESULT).insertAdjacentHTML(
      "beforeend",
      `<div class="dispatch-markdown" data-inbox-open-body=""><p id="shown">Shown at completion</p><p id="below">Below the fold at completion</p></div>`
    );
    placeAt(get("#shown"), 0);
    placeAt(get("#below"), 2_000);
    await settle();
    const drawn = page.performance.now();
    paint(get("#shown"), drawn);
    paint(get("#below"), drawn, false);
    const completed = page.performance.now();
    placeAt(get("#below"), 40);
    get(RESULT).dispatchEvent(new page.Event("scroll"));
    await settle();
    const arrived = page.performance.now();
    probe.decide(arrived);
    const record = probe.stop(arrived);
    if (record === null) throw new Error("the probe kept no record");

    expect(record.decision?.inView.map(({ name }) => name)).toEqual([
      "p: Shown at completion",
      "p: Below the fold at completion",
    ]);
    expect(insertionProbeEnd(record, estimateAt(pressed, completed, arrived))).toEqual({
      credited: [],
      end: drawn,
    });
  } finally {
    await page.happyDOM.abort();
  }
});

test("on the base, whose mark is sent at its decision moment, the probe asks for no frame and keeps no frame's view", async () => {
  const { get, page, probe, settle } = probedPage(
    `<section data-inbox-thread="thread-1"></section>`,
    "base"
  );
  let asked = 0;
  const request = page.requestAnimationFrame.bind(page);
  Object.defineProperty(page, "requestAnimationFrame", {
    configurable: true,
    value: (callback: (at: number) => void) => {
      asked += 1;
      return request(callback);
    },
  });
  try {
    probe.arm(RESULT, PREFIX);
    get(RESULT).insertAdjacentHTML(
      "beforeend",
      `<div class="dispatch-markdown"><p id="words">Words</p></div>`
    );
    get(RESULT).dispatchEvent(new page.Event("scroll"));
    await settle();
    const moment = page.performance.now();
    probe.decide(moment);
    const record = probe.stop(moment);

    expect(record?.tagged).toEqual({ markdown: 1 });
    expect(asked).toBe(0);
    expect(record).not.toHaveProperty("frames");
  } finally {
    await page.happyDOM.abort();
  }
});

/** `main`'s parts of an approval request's state, each with `id` on the element that holds its
 *  words: a requested document's line once read (`ApprovalRequestReview.tsx`), the document's
 *  chip (`ApprovalChip.tsx`), the earlier approval's line (`EarlierApproval.tsx`), and a phone's
 *  pill naming what waits (`RequestAwaits`), a flex item of its line, which Chromium makes a
 *  block and `display: block` stands for. */
const MAIN_REQUEST_DOCUMENT = (id: string) =>
  `<li data-request-document="doc-1" id="${id}"><span class="font-medium">spec.md</span> <span>v4</span><span> · Approved</span></li>`;
const MAIN_CHIP = (id: string) =>
  `<div class="inline-flex flex-wrap items-center gap-2"><button aria-haspopup="dialog" class="inline-flex min-w-0 items-center rounded-full border px-2" id="${id}" type="button">Approved v4</button></div>`;
const MAIN_EARLIER = (id: string) =>
  `<div class="mt-1 text-xs"><p id="${id}">Approved at version 3 on <time datetime="2026-10-01T00:00:00Z">2026-10-01</time> by alice</p><button aria-expanded="false" class="flex min-h-11 items-center gap-1" type="button">Show diff<span></span></button></div>`;
const MAIN_AWAITS = (id: string) =>
  `<span class="inline-flex min-w-0 items-center rounded-full border px-2" data-request-awaits="" id="${id}" style="display: block" title="Spec v4 awaits you">Spec v4<span class="sr-only"> awaits you</span></span>`;

/** `main`'s body that is one reference, then its card (`Unfurl.tsx`): the card's link holds its
 *  title and its preview, each a block of its own, and `holder` names the one whose words a row
 *  reads. */
const MAIN_CARD = (holder: "title" | "preview") =>
  `<div class="dispatch-markdown max-w-none"><p><a href="/issues/CORE-1?message=message-1">CORE-1 message</a></p></div><a class="block rounded-lg border px-3 py-2 text-sm" href="/issues/CORE-1?message=message-1"><span class="block font-medium"${holder === "title" ? ' id="holder"' : ""}>Ship the release<span class="font-normal"> · edited</span></span><span class="line-clamp-2 dispatch-markdown max-w-none mt-1" data-markdown-preview=""${holder === "preview" ? ' id="holder"' : ""}>Behind a <strong>flag</strong> first.</span></a>`;

/**
 * Each part of a result, drawn as the frozen base, `main`, draws it, and the words it shows. A
 * React owner's part is drawn on `main` with no box of its own: an option's text in its row's
 * flex item, a resolved ask's reason in its record line's flex item, a failed picture's words in
 * the Markdown block that holds its link, the deletion line in its turn's body box, a byline's
 * name in its host's box, Send, Approve and a chip's label in their buttons, a requested
 * document's state in its line and an earlier approval's words in its paragraph. `#holder` is the
 * element that holds the words.
 */
const MAIN_MARKUP: Readonly<Record<string, { readonly html: string; readonly words: string }>> = {
  approval: {
    html: `<button class="min-h-11 rounded-lg" data-approval-request-approve="" id="holder" type="button">Approve</button>`,
    words: "Approve",
  },
  awaits: {
    html: `<div class="mb-3 flex flex-wrap">${MAIN_AWAITS("holder")}</div>`,
    words: "Spec v4",
  },
  byline: {
    html: `<div data-inbox-thread-turn="reply-1"><p class="mb-1 flex flex-wrap"><span id="holder"><span class="min-w-0" data-agent-name="planner" data-agent-state="running"><span class="mr-1 inline-block h-2 w-2" role="img"></span><a href="/agents/planner">Planner</a></span> · <time>2 minutes ago</time></span></p></div>`,
    words: "Planner",
  },
  "card-title": {
    html: MAIN_CARD("title"),
    words: "Ship the release",
  },
  chip: {
    html: MAIN_CHIP("holder"),
    words: "Approved v4",
  },
  "citation-title": {
    html: `<section aria-label="Referenced by" class="space-y-2 mt-2"><ul class="space-y-2"><li><div class="text-xs font-medium"><a href="/issues/OPS-1">OPS-1</a></div><ul class="space-y-2"><li><div class="flex flex-wrap items-center gap-x-1 text-xs"><time>2 months ago</time></div><p class="mt-1 whitespace-pre-wrap text-sm" id="holder">Roll out the release train</p></li></ul></li></ul></section>`,
    words: "Roll out the release train",
  },
  composer: {
    html: `<form><fieldset class="flex flex-col"><textarea aria-label="Reply"></textarea><p class="text-xs">Paste or drop a picture to show it inline.</p><button class="rounded" id="holder" type="submit">Send</button></fieldset></form>`,
    words: "Send",
  },
  deletion: {
    html: `<div data-inbox-thread-turn="reply-2"><div class="text-primary" id="holder"><span class="italic" data-post-deleted="">Deleted · <time>yesterday</time></span></div></div>`,
    words: "Deleted",
  },
  earlier: {
    html: MAIN_EARLIER("holder"),
    words: "Approved at version 3",
  },
  ended: {
    html: `<div class="contents"><div data-inbox-thread="thread-2"><p>The message</p></div></div><p class="mt-2 text-xs" data-testid="agent-session-ended" id="holder">Not in the live session list — it may have ended.</p>`,
    words: "Not in the live session list",
  },
  label: {
    html: `<article data-ask-card="ask-1"><div class="flex flex-wrap" data-ask-card-row="" data-ask-header="" data-ask-state="open"><div data-ask-card-end=""><span class="flex shrink-0 items-center gap-x-1"><span class="inline-block shrink-0 rounded-full px-1 text-xs leading-5 font-medium" data-ask-state-label="" id="holder">Open</span></span></div></div></article>`,
    words: "Open",
  },
  malformed: {
    html: `<section data-dispatch-ask-block="b1" data-proof-block-type="ask"><div class="not-prose" contenteditable="false" data-dispatch-ask-header=""><header class="@container mb-3 flex flex-wrap" data-ask-header="" data-ask-urgency="med"><span class="rounded-full">Malformed</span><strong>Decision</strong></header><p class="mb-2 text-sm font-medium" id="holder">The question is empty</p></div></section>`,
    words: "The question is empty",
  },
  markdown: {
    html: `<div class="dispatch-markdown"><p id="holder">The body's words</p></div>`,
    words: "The body's words",
  },
  option: {
    html: `<fieldset><label class="flex min-h-11 items-start gap-3"><input class="mt-0.5 size-4 shrink-0" name="ask-1" type="radio"><span class="min-w-0" id="holder"><span class="font-medium">Ship it</span></span></label></fieldset><ul><li class="flex min-h-11" data-selected="true"><span aria-label="Selected" role="img">✓</span><span class="min-w-0"><span class="font-medium">Hold it</span></span></li></ul>`,
    words: "Ship it",
  },
  picture: {
    html: `<div class="dispatch-markdown"><p id="holder"><a data-dispatch-picture="dispatch://CORE-1/artifact/shot-png" data-picture-caption="shot.png" href="/issues/CORE-1/artifacts/shot-png"><span>shot.png</span></a></p></div>`,
    words: "shot.png",
  },
  preview: {
    html: MAIN_CARD("preview"),
    words: "Behind a flag first.",
  },
  record: {
    html: `<article data-ask-record="ask-1"><div data-ask-body=""><div class="mt-2 flex items-start gap-x-1.5 text-xs" data-ask-record-row=""><span class="min-w-0"><span class="inline-block rounded-full px-2.5 py-1 text-xs font-medium" data-ask-state-label="" id="holder">Answered</span>alice · Asked <time>2 hours ago</time> · Answered by <span class="font-semibold" data-ask-answer-result="ask-1" elementtiming="issue-answer-result">alice chose Ship</span> <time>1 hour ago</time></span><span class="contents" data-copy-ref=""><button aria-label="Copy reference" type="button">⧉</button></span></div></div></article>`,
    words: "Answered",
  },
  request: {
    html: `<ul class="flex flex-wrap">${MAIN_REQUEST_DOCUMENT("holder")}</ul>`,
    words: "Approved",
  },
  reason: {
    html: `<article data-ask-record="ask-1"><div data-ask-body=""><div class="mt-2 flex items-start gap-x-1.5 text-xs" data-ask-record-row=""><span class="min-w-0" id="holder"><span class="inline-block rounded-full" data-ask-state-label="">Resolved</span>Asked <time>2 hours ago</time> · Resolved by alice - <span class="dispatch-markdown prose prose-sm break-words">No longer needed.</span></span><button aria-label="Copy reference" type="button">⧉</button></div></div></article>`,
    words: "No longer needed.",
  },
};

/** Each React owner's part as the candidate draws it with the application's `elementtiming`
 *  removed, as the eligibility control does: the owner's inner text box, untagged. */
const CANDIDATE_MARKUP: Readonly<Record<string, string>> = {
  approval: `<button data-approval-request-approve="" type="button"><span class="block" data-inbox-open-text="">Approve</span></button>`,
  awaits: `<div class="mb-3 flex flex-wrap" data-inbox-request-state="ask-1"><span class="inline-flex rounded-full" data-inbox-open-text="" data-request-awaits="" title="Spec v4 awaits you">Spec v4</span></div>`,
  byline: `<span data-agent-name="planner"><a href="/agents/planner"><span class="inline-block" data-inbox-open-text="">Planner</span></a></span>`,
  "card-title": `<a class="block rounded-lg border px-3 py-2 text-sm" href="/issues/CORE-1?message=message-1"><span class="block font-medium" data-inbox-open-text="">Ship the release<span class="font-normal"> · edited</span></span></a>`,
  chip: `<div class="inline-flex flex-wrap"><button aria-haspopup="dialog" class="inline-flex rounded-full" type="button"><span class="block" data-approval-chip-label="" data-inbox-open-text="">Approved v4</span></button></div>`,
  "citation-title": `<section aria-label="Referenced by" class="space-y-2 mt-2"><ul class="space-y-2"><li><div class="flex flex-wrap items-center gap-x-1 text-xs"><time>2 months ago</time></div><div class="mt-1 whitespace-pre-wrap text-sm" data-inbox-open-text="">Roll out the release train</div></li></ul></section>`,
  composer: `<fieldset><button type="submit"><span class="block" data-inbox-open-text="">Send</span></button></fieldset>`,
  deletion: `<div data-inbox-open-body=""><div class="italic" data-post-deleted="" data-inbox-open-text="">Deleted · <time>yesterday</time></div></div>`,
  earlier: `<div class="mt-1 text-xs"><p><span class="relative" data-earlier-approval="" data-inbox-open-text="">Approved at version 3 on <time>2026-10-01</time> by </span>alice</p><button aria-expanded="false" type="button">Show diff</button></div>`,
  ended: `<div class="mt-2 text-xs" data-inbox-open-text="" data-testid="agent-session-ended">Not in the live session list — it may have ended.</div>`,
  label: `<div class="flex flex-wrap" data-ask-card-row="" data-ask-header=""><span class="inline-block shrink-0 rounded-full" data-ask-state-label="" data-inbox-open-body="" data-inbox-open-text="">Open</span></div>`,
  malformed: `<div data-dispatch-ask-header=""><div class="mb-2 text-sm font-medium" data-ask-malformed-reason="" data-inbox-open-body="" data-inbox-open-text="">The question is empty</div></div>`,
  option: `<label class="flex"><input name="ask-1" type="radio"><span class="min-w-0" data-inbox-open-text=""><span class="font-medium">Ship it</span></span></label>`,
  picture: `<p><a data-dispatch-picture="dispatch://CORE-1/artifact/shot-png"><span class="inline-block" data-inbox-open-text=""><span>shot.png</span></span></a></p>`,
  preview: `<a class="block rounded-lg border px-3 py-2 text-sm" href="/issues/CORE-1?message=message-1"><span class="line-clamp-2 dispatch-markdown max-w-none mt-1" data-inbox-open-text="" data-markdown-preview="">Behind a <strong>flag</strong> first.</span></a>`,
  record: `<div data-ask-record-row=""><span class="min-w-0"><span class="inline-block rounded-full" data-ask-state-label="" data-inbox-open-text="">Answered</span>alice · Asked <time>2 hours ago</time></span></div>`,
  request: `<ul class="flex flex-wrap"><li data-request-document="doc-1"><span class="font-medium">spec.md</span> <span>v4</span><span class="relative" data-inbox-open-text=""> · Approved</span></li></ul>`,
  reason: `<div data-ask-record-row=""><span class="min-w-0">Resolved by alice - <span class="relative" data-ask-resolution-reason="" data-inbox-open-text=""><span class="dispatch-markdown prose prose-sm break-words">No longer needed.</span></span></span></div>`,
};

/** What the probe tags of `html` put into the result of a page of the build `side`: each tagged
 *  element no other tagged element holds, by its id and words, and the probe's record. */
async function taggedIn(html: string, side: BuildSide) {
  const { get, page, probe, settle } = probedPage(
    `<section data-inbox-thread="thread-1"></section>`,
    side
  );
  try {
    probe.arm(RESULT, PREFIX);
    get(RESULT).insertAdjacentHTML("beforeend", html);
    await settle();
    const tagged = [...page.document.querySelectorAll(`[elementtiming^="${PREFIX}"]`)];
    return {
      outermost: tagged
        .filter((element) => !tagged.some((other) => other !== element && other.contains(element)))
        .map((element) => ({ id: element.id, words: element.textContent ?? "" })),
      record: probe.stop(null),
      textBoxes: [...page.document.querySelectorAll("[data-inbox-open-text]")].map((box) =>
        box.getAttribute("elementtiming")
      ),
    };
  } finally {
    await page.happyDOM.abort();
  }
}

test("each entry of the shared list tags the element that holds its part's words in the base's markup", async () => {
  expect(Object.keys(MAIN_MARKUP).sort()).toEqual(
    INBOX_OPEN_HOLDER_KINDS.map(({ part }) => part).sort()
  );
  for (const [part, { html, words }] of Object.entries(MAIN_MARKUP)) {
    const found = await taggedIn(html, "base");
    expect(found.record?.tagged[part] ?? 0, part).toBeGreaterThan(0);
    expect(
      found.outermost.filter((element) => element.words.includes(words)).map(({ id }) => id),
      part
    ).toEqual(["holder"]);
  }
});

test("each React owner's entry tags the candidate's untagged text box, and never one the application tagged", async () => {
  expect(Object.keys(CANDIDATE_MARKUP).sort()).toEqual(
    INBOX_OPEN_HOLDER_KINDS.map(({ part }) => part)
      .filter((part) => part !== "markdown")
      .sort()
  );
  for (const [part, html] of Object.entries(CANDIDATE_MARKUP)) {
    const untagged = await taggedIn(html, "candidate");
    expect(untagged.record?.tagged[part] ?? 0, part).toBeGreaterThan(0);
    expect(untagged.textBoxes, part).toEqual([expect.stringMatching(/^inbox-open-probe:/)]);

    const owned = await taggedIn(
      html.replace(
        'data-inbox-open-text=""',
        'data-inbox-open-text="" elementtiming="inbox-open:4:thread-1:«r9»"'
      ),
      "candidate"
    );
    expect(owned.textBoxes, part).toEqual(["inbox-open:4:thread-1:«r9»"]);
  }
});

// A citing comment's excerpt is a Markdown body, whose loose list draws each item's words in a
// paragraph inside the item's `li`, as a citing title stands in its row's `li`.
test("on the base's markup a loose list's paragraphs in a citing excerpt's body are Markdown holders, and no citation title", async () => {
  const found = await taggedIn(
    `<section aria-label="Referenced by" class="space-y-2 mt-2"><ul class="space-y-2"><li><div class="text-xs font-medium"><a href="/issues/OPS-1">OPS-1</a></div><ul class="space-y-2"><li><div class="flex flex-wrap items-center gap-x-1 text-xs"><time>2 months ago</time></div><div class="mt-1 text-sm"><div class="dispatch-markdown max-w-none"><ul><li><p>Roll out the release train</p></li><li><p>Then the canary</p></li></ul></div></div></li></ul></li></ul></section>`,
    "base"
  );
  expect(found.record?.tagged["citation-title"] ?? 0).toBe(0);
  expect(found.record?.tagged.markdown).toBe(4);
});

/** Whether the shared rule demands an entry of `element`: happy-dom's element stands in for the
 *  DOM's. */
const demanded = (element: PageElement) => inboxOpenDemanded(element as unknown as Element);

/** A session's byline in each host the base draws one in, as `main` draws it: the name inline in
 *  its link, inside a host span (`#host`) that its flex row lays out as a block of its own, beside
 *  the host's own words. Chromium makes a flex item a block, which `display: block` stands for. */
const MAIN_BYLINE_HOSTS: Readonly<Record<string, string>> = {
  "a turn head": `<div data-inbox-thread-turn="reply-1"><p class="mb-1 flex flex-wrap"><span id="host" style="display: block"><span class="min-w-0" data-agent-name="planner" data-agent-state="running"><span class="mr-1 inline-block h-2 w-2" role="img"></span><a href="/agents/planner">Planner</a></span> · <time>5m</time></span></p></div>`,
  "AskHeader's Asked by": `<span class="flex min-w-0 items-baseline gap-x-2" data-dispatch-ask-asked=""><span class="truncate min-w-0" id="host" style="display: block" title="Planner">Asked by <span class="min-w-0" data-agent-name="planner" data-agent-state="running"><span class="mr-1 inline-block h-2 w-2" role="img"></span><a href="/agents/planner">Planner</a></span></span><span class="shrink-0">5m</span></span>`,
  "a reply quote": `<span class="flex min-w-0 max-w-full items-center gap-1"><span class="min-w-0 truncate" id="host" style="display: block">Replying to <span class="min-w-0" data-agent-name="planner" data-agent-state="running"><span class="mr-1 inline-block h-2 w-2" role="img"></span><a href="/agents/planner">Planner</a></span> </span><span class="min-w-0 flex-1">The quoted words</span></span>`,
};

/** A byline as `SessionName` draws it inside an Inbox result with the application's
 *  `elementtiming` removed, as the eligibility control draws it: its state mark and its inline link
 *  around the owner's name box, `name`. */
const controlByline = (link: string, name: string) =>
  `<span class="${AGENT_SPAN_CLASS}" data-agent-name="planner" data-agent-state="running"><span class="${MARK_CLASS}" role="img"></span><a class="${link}" href="/agents/planner">${name}</a></span>`;

/** Where the host wraps its line (`BylineCutsLine` false, as in a turn head): the name box is
 *  inline (`WRAPPING_NAME_CLASS`) and holds the words, in a link with `main`'s classes. */
const WRAPPING_BYLINE = controlByline(
  `${LINK_CLASS} ${INLINE_LINK_CLASS}`,
  `<span class="${WRAPPING_NAME_CLASS}" ${INBOX_OPEN_TEXT_BOX_ATTRIBUTE}="">Planner</span>`
);

/** Where the host cuts its line (`BylineCutsLine` true): the name box cuts its own words
 *  (`NAME_BOX_CLASS`), which carry the link's colour in a span of their own, in a link that names
 *  its hover group (`BYLINE_LINK_GROUP`). */
const CUT_BYLINE = controlByline(
  `${LINK_CLASS} ${INLINE_LINK_CLASS} ${BYLINE_LINK_GROUP}`,
  `<span class="${NAME_BOX_CLASS}" ${INBOX_OPEN_TEXT_BOX_ATTRIBUTE}=""><span class="${LINK_WORDS_CLASS} underline">Planner</span></span>`
);

/** The same hosts as the candidate draws them, as the eligibility control does: the turn head
 *  (`ThreadBody`) as `main` draws it around a wrapping byline, and AskHeader's "Asked by" (in its
 *  `TruncatedText`) and the reply quote (`ReplyQuote`, inside its flex quote) each cutting its own
 *  line (`CUT_LINE_HOST`), with the words before the name kept whole (`CUT_LINE_WORDS`) and the
 *  reply quote's words after it in its tail (`BYLINE_TAIL_ATTRIBUTE`). */
const CONTROL_BYLINE_HOSTS: Readonly<Record<string, string>> = {
  "a turn head": `<div data-inbox-thread-turn="reply-1"><p class="mb-1 flex flex-wrap items-center gap-x-2 text-xs"><span id="host">${WRAPPING_BYLINE} · <time>5m</time></span></p></div>`,
  "AskHeader's Asked by": `<span class="flex min-w-0 items-baseline gap-x-2" data-dispatch-ask-asked=""><span class="truncate min-w-0 ${CUT_LINE_HOST} ${CUT_LINE_INK_MUTED_STRONG}" id="host" title="Planner"><span class="${CUT_LINE_WORDS}">Asked by </span>${CUT_BYLINE}</span><span class="shrink-0">5m</span></span>`,
  "a reply quote": `<span class="flex min-w-0 max-w-full items-center border-l-2 pl-2 text-xs gap-1"><span class="min-w-0 truncate ${CUT_LINE_HOST} ${CUT_LINE_INK_MUTED}" id="host"><span class="${CUT_LINE_WORDS}">Replying to </span>${CUT_BYLINE}<span ${BYLINE_TAIL_ATTRIBUTE}=""></span> </span><span class="min-w-0 flex-1">— The quoted words</span></span>`,
};

/** The page of the build `side` after `html` is put into the result with the probe armed, with
 *  its record. */
async function probedHost(
  html: string,
  side: BuildSide,
  read: (get: (selector: string) => PageElement) => void
) {
  const { get, page, probe, settle } = probedPage(
    `<section data-inbox-thread="thread-1"></section>`,
    side
  );
  try {
    probe.arm(RESULT, PREFIX);
    get(RESULT).insertAdjacentHTML("beforeend", html);
    await settle();
    read(get);
    return probe.stop(null);
  } finally {
    await page.happyDOM.abort();
  }
}

test("on the base's markup the probe tags each byline's host, the nearest block box of the name, whose inline link is never demanded", async () => {
  for (const [host, html] of Object.entries(MAIN_BYLINE_HOSTS)) {
    const record = await probedHost(html, "base", (get) => {
      const box = get("#host");
      expect(box.getAttribute("elementtiming") ?? "", host).toStartWith(PREFIX);
      expect(demanded(box), host).toBe(true);
      expect(demanded(get("[data-agent-name] > a")), host).toBe(false);
    });
    expect(record?.tagged.byline ?? 0, host).toBeGreaterThan(0);
  }
});

test("on the eligibility control's markup the probe leaves each byline's host untagged and tags the owner's name box alone", async () => {
  // Each host's tagged elements, host first, as `host` or `name box` or the tag of what else was
  // tagged, so a failure names every host at once.
  const tagged: Record<string, string[]> = {};
  for (const [host, html] of Object.entries(CONTROL_BYLINE_HOSTS)) {
    await probedHost(html, "candidate", (get) => {
      const box = get("#host");
      tagged[host] = [box, ...box.querySelectorAll("*")]
        .filter((element) => element.getAttribute("elementtiming")?.startsWith(PREFIX) === true)
        .map((element) =>
          element === box
            ? "host"
            : element.hasAttribute(INBOX_OPEN_TEXT_BOX_ATTRIBUTE)
              ? "name box"
              : element.localName
        );
    });
  }
  expect(tagged).toEqual(
    Object.fromEntries(Object.keys(CONTROL_BYLINE_HOSTS).map((host) => [host, ["name box"]]))
  );
});

/** The result of a press of the decision `ask-1`, as the lab reads it. */
const DECISION_RESULT = pressResultSelector("ask-1", "ask");

/** A decision block as the base draws it in a document (its shell, `renderAskBlockShell`): the
 *  question is the editor's content, beside the header and footer slots the card portals into
 *  once the editor has drawn the block. */
const baseShell = (block: string, question: string) =>
  `<section class="proof-typed-block-ask" data-block-id="${block}" data-dispatch-ask-block="${block}" data-proof-block-type="ask"><div class="not-prose" contenteditable="false" data-dispatch-ask-header=""></div><div data-proof-block-content=""><p id="${block}-question">${question}</p></div><div class="not-prose" contenteditable="false" data-dispatch-ask-footer=""></div></section>`;

/** The base's card of `ask` (`AskCard`, `[data-ask-card]`) with one option, whose words its row's
 *  flex item holds (`display: block` stands for Chromium's flex item). */
const baseCard = (ask: string, option: string) =>
  `<article class="relative mt-3" data-ask-card="${ask}"><fieldset><label class="flex"><input name="${ask}" type="radio"><span class="min-w-0" style="display: block"><span class="font-medium">${option}</span></span></label></fieldset></article>`;

/** A decision press's probe record, the identifiers of its in-view set, and each element's tag
 *  by its `id`. */
interface DecisionSeen {
  readonly identifiers: string[];
  readonly record: InsertionProbeRecord | null;
  readonly tagOf: (selector: string) => string | null;
}

/** The demanded elements in view at a mark of the decision `ask-1`'s press on a page of the build
 *  `side`, read by `target`, by their tags, once `draw` has drawn the page with the probe armed,
 *  letting the page's observers run between its steps by `settle` and reading the page's clock by
 *  `now`, and every element of it is in the window. */
async function decisionInView(
  side: BuildSide,
  draw: (
    get: (selector: string) => PageElement,
    settle: () => Promise<void>,
    now: () => number
  ) => unknown,
  html = `<section id="inbox-pane"><div data-inbox-pane-scroller=""></div></section>`,
  target = DECISION_RESULT
): Promise<DecisionSeen> {
  const { get, page, probe, settle } = probedPage(html, side);
  try {
    probe.arm(target, PREFIX);
    await draw(get, settle, () => page.performance.now());
    await settle();
    for (const [index, element] of [...page.document.querySelectorAll("*")].entries()) {
      placeAt(element, index * 2);
    }
    const moment = page.performance.now();
    probe.decide(moment);
    const record = probe.stop(moment);
    const tags = new Map(
      [...page.document.querySelectorAll("[id]")].map((element) => [
        `#${element.id}`,
        element.getAttribute("elementtiming"),
      ])
    );
    return {
      identifiers: record?.decision?.inView.map(({ identifier }) => identifier) ?? [],
      record,
      tagOf: (selector) => tags.get(selector) ?? null,
    };
  } finally {
    await page.happyDOM.abort();
  }
}

test("on the base's markup the probe times a decision's question, the editor's content beside its card, and no other decision's", async () => {
  const seen = await decisionInView("base", (get) => {
    const pane = get("[data-inbox-pane-scroller]");
    pane.insertAdjacentHTML(
      "beforeend",
      baseShell("b1", "Which reading ships first?") + baseShell("b2", "Which reading ships second?")
    );
    // The card comes once the editor has drawn its block, into the block's footer slot.
    get('[data-dispatch-ask-block="b1"] > [data-dispatch-ask-footer]').insertAdjacentHTML(
      "beforeend",
      baseCard("ask-1", "The list")
    );
    get('[data-dispatch-ask-block="b2"] > [data-dispatch-ask-footer]').insertAdjacentHTML(
      "beforeend",
      baseCard("ask-2", "The thread")
    );
  });

  expect(seen.tagOf("#b1-question") ?? "").toStartWith(PREFIX);
  expect(seen.identifiers).toContain(seen.tagOf("#b1-question") ?? "");
  // Another decision's question in view is no part of this press's result.
  expect(seen.tagOf("#b2-question")).toBeNull();
  expect(seen.identifiers).toHaveLength(2);
});

test("on the eligibility control's markup the probe times the question the application times, in its early form, and not the editor's copy in the document", async () => {
  const seen = await decisionInView("candidate", (get) => {
    get("[data-inbox-pane-scroller]").insertAdjacentHTML(
      "beforeend",
      `<div data-inbox-pane-body="" data-inbox-pane-early=""><section aria-label="Decision" data-inbox-decision="ask-1"><div><header><strong>Decision</strong></header><div class="mt-2" data-ask-question="" data-inbox-open-body=""><div class="dispatch-markdown" data-inbox-open-body=""><p id="early-question">Which reading ships first?</p></div></div></div><div><article data-ask-card="ask-1"><fieldset><label class="flex" data-inbox-open-body=""><input name="ask-1" type="radio"><span class="min-w-0" data-inbox-open-text="" id="option" style="display: block"><span class="font-medium">The list</span></span></label></fieldset></article></div></section></div><div data-inbox-pane-body="">${baseShell("b1", "Which reading ships first?")}</div>`
    );
  });

  expect(seen.tagOf("#b1-question")).toBeNull();
  expect(seen.identifiers).toEqual([
    seen.tagOf("#early-question") ?? "",
    seen.tagOf("#option") ?? "",
  ]);
});

test("on the base's markup a decision's card that comes after its block was drawn brings the block's question into the press, with the question's own insertion", async () => {
  const seen = await decisionInView("base", async (get, settle) => {
    get("[data-inbox-pane-scroller]").insertAdjacentHTML(
      "beforeend",
      baseShell("b1", "Which reading ships first?") + baseShell("b2", "Which reading ships second?")
    );
    // `main`'s card portals in only after the editor has drawn and registered its block, in an
    // observer callback of its own.
    await settle();
    const footer = get('[data-dispatch-ask-block="b1"] > [data-dispatch-ask-footer]');
    footer.insertAdjacentHTML("beforeend", baseCard("ask-1", "The list"));
    // happy-dom keeps an element's `:has()` match after an element comes below one of its
    // children, where Chromium matches it again; clearing each ancestor's cache stands for that.
    for (let node: PageNode | null = footer; node !== null; node = node.parentNode) {
      node[PropertySymbol.clearCache]();
    }
    await settle();
    get('[data-dispatch-ask-block="b2"] > [data-dispatch-ask-footer]').insertAdjacentHTML(
      "beforeend",
      baseCard("ask-2", "The thread")
    );
  });

  const question = seen.tagOf("#b1-question") ?? "";
  expect(question).toStartWith(PREFIX);
  expect(seen.identifiers).toContain(question);
  const element = seen.record?.decision?.inView.find(
    ({ identifier }) => identifier === question
  )?.element;
  expect(seen.record?.insertions.some((insertion) => insertion.element === element)).toBe(true);
  expect(seen.tagOf("#b2-question")).toBeNull();
  expect(seen.identifiers).toHaveLength(2);
});

test("a decision block that already held its card when the press was armed is not read again, so a repeated press's kept question stays untagged", async () => {
  for (const target of [DECISION_RESULT, pressResultSelector("ask-1", "ask", "b1")]) {
    const seen = await decisionInView(
      "base",
      (get) => {
        get('[data-ask-card="ask-1"] fieldset').insertAdjacentHTML(
          "beforeend",
          `<label class="flex"><input name="ask-1" type="radio"><span class="min-w-0" id="added" style="display: block"><span class="font-medium">Other</span></span></label>`
        );
      },
      `<section id="inbox-pane"><div data-inbox-pane-scroller="">${baseShell(
        "b1",
        "Which reading ships first?"
      ).replace(
        '<div class="not-prose" contenteditable="false" data-dispatch-ask-footer=""></div>',
        `<div class="not-prose" contenteditable="false" data-dispatch-ask-footer="">${baseCard("ask-1", "The list")}</div>`
      )}</div></section>`,
      target
    );

    expect(seen.tagOf("#b1-question"), target).toBeNull();
    expect(seen.tagOf("#added") ?? "", target).toStartWith(PREFIX);
  }
});

/** The pane's head with an approval's two lists and its Approve, as `approve` draws it. */
const approvalHead = (approve: string) =>
  `<header><ul data-inbox-approval-lines=""><li data-inbox-approval-line="" id="line"><span class="text-xs">Review</span><span data-inbox-approval-state="approved">Approved</span></li></ul><ul><li data-request-document="doc-1" id="document"><span class="font-medium">spec.md</span> <span>v2</span></li></ul>${approve}</header>`;

/** Each build's Approve: `main`'s holds its words itself (`ApprovalRequestReview.tsx`); the
 *  candidate's holds them in a text box the application tagged. */
const APPROVE: Readonly<Record<BuildSide, string>> = {
  base: `<button data-approval-request-approve="" id="approve" style="display: inline-block" type="button">Approve</button>`,
  candidate: `<button data-approval-request-approve="" id="approve" style="display: inline-block" type="button"><span class="block" data-inbox-open-text="" elementtiming="inbox-open:4:ask-1:approve" id="approve-words">Approve</span></button>`,
};

/** An approval's question as each build draws its body: the candidate's is a timed body. */
const approvalQuestion = (side: BuildSide) =>
  `<div data-inbox-approval-question="ask-1"><div class="dispatch-markdown"${side === "candidate" ? ' data-inbox-open-body=""' : ""}><p id="question">Approve spec.md?</p></div></div>`;

const BUILDS: readonly BuildSide[] = ["base", "candidate"];

test("in the pane's head the probe tags Approve alone, on the base's markup and on the candidate's, and leaves the head's list items untagged", async () => {
  for (const build of BUILDS) {
    const seen = await decisionInView(build, async (get, settle) => {
      // The head is drawn before the question it serves.
      get("#inbox-pane").insertAdjacentHTML("afterbegin", approvalHead(APPROVE[build]));
      await settle();
      get("[data-inbox-pane-scroller]").insertAdjacentHTML("beforeend", approvalQuestion(build));
    });

    expect(seen.tagOf("#line"), build).toBeNull();
    expect(seen.tagOf("#document"), build).toBeNull();
    const question = seen.tagOf("#question") ?? "";
    expect(question, build).toStartWith(PREFIX);
    if (build === "base") {
      const approveTag = seen.tagOf("#approve") ?? "";
      expect(approveTag, build).toStartWith(PREFIX);
      expect(seen.identifiers, build).toEqual([approveTag, question]);
    } else {
      expect(seen.tagOf("#approve-words"), build).toBe("inbox-open:4:ask-1:approve");
      expect(seen.identifiers, build).toEqual(["inbox-open:4:ask-1:approve", question]);
    }
    // Nothing else in the head carries the probe's tag.
    expect(
      seen.record?.decision?.inView.filter(({ name }) =>
        /^(li|span: (Review|Approved|spec))/.test(name)
      ),
      build
    ).toEqual([]);
  }
});

/** The request's state in the pane's head as each build draws it: a document's line once read,
 *  the lead document's chip and the earlier approval's line. `main` holds their words in those
 *  elements; the candidate in a text box of each, which the application tagged. */
const HEAD_STATE: Readonly<Record<BuildSide, string>> = {
  base: `<ul class="flex flex-wrap">${MAIN_REQUEST_DOCUMENT("document")}</ul>${MAIN_CHIP("chip")}${MAIN_EARLIER("earlier")}`,
  candidate: `<ul class="flex flex-wrap"><li data-request-document="doc-1" id="document"><span class="font-medium">spec.md</span> <span>v4</span><span class="relative" data-inbox-open-text="" elementtiming="inbox-open:4:ask-1:state" id="document-words"> · Approved</span></li></ul><div class="inline-flex flex-wrap"><button aria-haspopup="dialog" class="inline-flex rounded-full" id="chip" type="button"><span class="block" data-approval-chip-label="" data-inbox-open-text="" elementtiming="inbox-open:4:ask-1:chip" id="chip-words">Approved v4</span></button></div><div class="mt-1 text-xs"><p id="earlier"><span class="relative" data-earlier-approval="" data-inbox-open-text="" elementtiming="inbox-open:4:ask-1:earlier" id="earlier-words">Approved at version 3 on <time>2026-10-01</time> by </span>alice</p><button aria-expanded="false" type="button">Show diff</button></div>`,
};

test("in the pane's head the probe tags a read document's line, the lead document's chip and the earlier approval's line beside Approve on the base's markup, and keeps the candidate's own tags", async () => {
  for (const build of BUILDS) {
    const seen = await decisionInView(build, async (get, settle) => {
      get("#inbox-pane").insertAdjacentHTML(
        "afterbegin",
        `<header><ul data-inbox-approval-lines=""><li data-inbox-approval-line="" id="line"><span class="text-xs">Review</span><span data-inbox-approval-state="approved">Approved</span></li></ul>${HEAD_STATE[build]}${APPROVE[build]}</header>`
      );
      await settle();
      get("[data-inbox-pane-scroller]").insertAdjacentHTML("beforeend", approvalQuestion(build));
    });

    expect(seen.tagOf("#line"), build).toBeNull();
    const question = seen.tagOf("#question") ?? "";
    expect(question, build).toStartWith(PREFIX);
    if (build === "base") {
      const tags = ["#document", "#chip", "#earlier", "#approve"].map((id) => seen.tagOf(id) ?? "");
      for (const tag of tags) expect(tag, build).toStartWith(PREFIX);
      expect([...seen.identifiers].sort(), build).toEqual([...tags, question].sort());
    } else {
      for (const id of ["#document", "#chip", "#earlier", "#approve"]) {
        expect(seen.tagOf(id), `${build} ${id}`).toBeNull();
      }
      const own = ["state", "chip", "earlier", "approve"].map(
        (part) => `inbox-open:4:ask-1:${part}`
      );
      expect(
        ["#document-words", "#chip-words", "#earlier-words", "#approve-words"].map(seen.tagOf)
      ).toEqual(own);
      expect([...seen.identifiers].sort(), build).toEqual([...own, question].sort());
    }
  }
});

test("on a phone the probe tags the request's state line under the replies, by main's chip or pill, and keeps the candidate's own tag", async () => {
  const lines: readonly { side: BuildSide; line: string; holder: string; tag?: string }[] = [
    { holder: "#chip", line: MAIN_CHIP("chip"), side: "base" },
    { holder: "#awaits", line: MAIN_AWAITS("awaits"), side: "base" },
    {
      holder: "#awaits",
      line: `<span class="inline-flex rounded-full" data-inbox-open-text="" data-request-awaits="" elementtiming="inbox-open:4:ask-1:awaits" id="awaits" title="Spec v4 awaits you">Spec v4</span>`,
      side: "candidate",
      tag: "inbox-open:4:ask-1:awaits",
    },
  ];
  for (const { holder, line, side, tag } of lines) {
    const state = side === "candidate" ? ' data-inbox-request-state="ask-1"' : "";
    // A phone's pane has no head: the question, then under the replies the box whose first block
    // is the request's state line, above the document.
    const seen = await decisionInView(
      side,
      (get) => {
        get("[data-inbox-pane-content]").insertAdjacentHTML("afterbegin", approvalQuestion(side));
        get("[data-approval-held] > div").insertAdjacentHTML(
          "afterbegin",
          `<div class="mb-3 flex flex-wrap empty:hidden"${state}>${line}</div>`
        );
      },
      `<section id="inbox-pane"><div data-inbox-pane-scroller=""><div data-inbox-pane-content=""><div class="min-w-0" data-approval-held=""><div><div><p id="document-text">The spec.</p></div></div></div></div></div></section>`
    );

    const question = seen.tagOf("#question") ?? "";
    expect(question, holder).toStartWith(PREFIX);
    expect(seen.tagOf("#document-text"), holder).toBeNull();
    const own = seen.tagOf(holder) ?? "";
    if (tag === undefined) expect(own, holder).toStartWith(PREFIX);
    else expect(own, holder).toBe(tag);
    expect([...seen.identifiers].sort(), holder).toEqual([own, question].sort());
  }
});

test("on the base's markup a decision's block named by its own id holds its question in the press from the block's insertion, before the card comes", async () => {
  const beforeCard = { at: 0, tag: null as string | null };
  const seen = await decisionInView(
    "base",
    async (get, settle, now) => {
      get("[data-inbox-pane-scroller]").insertAdjacentHTML(
        "beforeend",
        baseShell("b1", "Which reading ships first?") +
          baseShell("b2", "Which reading ships second?")
      );
      // `main`'s node view stamps the block's id before the block is put in; its card portals in
      // only after the editor has registered the block, in an observer callback of its own.
      await settle();
      beforeCard.tag = get("#b1-question").getAttribute("elementtiming");
      beforeCard.at = now();
      get('[data-dispatch-ask-block="b1"] > [data-dispatch-ask-footer]').insertAdjacentHTML(
        "beforeend",
        baseCard("ask-1", "The list")
      );
      await settle();
      get('[data-dispatch-ask-block="b2"] > [data-dispatch-ask-footer]').insertAdjacentHTML(
        "beforeend",
        baseCard("ask-2", "The thread")
      );
    },
    undefined,
    pressResultSelector("ask-1", "ask", "b1")
  );

  // Tagged at its own insertion, so Chromium's first paint of it carries the tag.
  expect(beforeCard.tag ?? "").toStartWith(PREFIX);
  expect(seen.tagOf("#b1-question")).toBe(beforeCard.tag);
  expect(seen.identifiers).toContain(beforeCard.tag ?? "");
  const element = seen.record?.decision?.inView.find(
    ({ identifier }) => identifier === beforeCard.tag
  )?.element;
  const inserted = (seen.record?.insertions ?? [])
    .filter((insertion) => insertion.element === element)
    .map(({ at }) => at);
  expect(inserted.length).toBeGreaterThan(0);
  expect(inserted.every((at) => at < beforeCard.at)).toBe(true);
  expect(seen.tagOf("#b2-question")).toBeNull();
  expect(seen.identifiers).toHaveLength(2);
});

test("in the pane's head a request document that comes after the question has settled stays untagged, and Approve keeps its tag", async () => {
  for (const build of BUILDS) {
    const seen = await decisionInView(build, async (get, settle) => {
      get("#inbox-pane").insertAdjacentHTML(
        "afterbegin",
        `<header><ul data-request-documents="" id="documents"></ul>${APPROVE[build]}</header>`
      );
      get("[data-inbox-pane-scroller]").insertAdjacentHTML("beforeend", approvalQuestion(build));
      await settle();
      // `ApprovalRequestReview`'s request documents can come after the question, once the head
      // is a piece of the result.
      get("#documents").insertAdjacentHTML(
        "beforeend",
        `<li data-request-document="doc-1" id="late-document"><span class="font-medium" id="late-name">spec.md</span> <span>v2</span></li>`
      );
    });

    expect(seen.tagOf("#late-document"), build).toBeNull();
    expect(seen.tagOf("#late-name"), build).toBeNull();
    expect(seen.tagOf("#question") ?? "", build).toStartWith(PREFIX);
    if (build === "base") expect(seen.tagOf("#approve") ?? "", build).toStartWith(PREFIX);
    else expect(seen.tagOf("#approve-words"), build).toBe("inbox-open:4:ask-1:approve");
  }
});

/**
 * Parts of a result beside an element the application times, as each build draws them: the
 * candidate with the application's `elementtiming` removed, as the eligibility control draws it,
 * and `main`. In each, `timed` is every element the probe may tag there (the application's text
 * box or painted holder, or `main`'s counterpart) and `untimed` the elements beside it that no
 * build times.
 */
const BESIDE: Readonly<
  Record<
    string,
    Readonly<
      Record<BuildSide, { html: string; timed: readonly string[]; untimed: readonly string[] }>
    >
  >
> = {
  "the turn-head line": {
    base: {
      html: `<div data-inbox-thread-turn="root-1"><p class="mb-1 flex flex-wrap text-xs" id="head">alice on CORE-1 · <time>2 months ago</time></p><div class="dispatch-markdown max-w-none"><p id="words">It is too small.</p></div></div>`,
      timed: ["#words"],
      untimed: ["#head"],
    },
    candidate: {
      html: `<div data-inbox-thread-turn="root-1"><p class="mb-1 flex flex-wrap text-xs" id="head">alice on CORE-1 · <time>2 months ago</time></p><div class="dispatch-markdown max-w-none" data-inbox-open-body=""><p id="words">It is too small.</p></div></div>`,
      timed: ["#words"],
      untimed: ["#head"],
    },
  },
  "the composer hint": {
    base: {
      html: `<form><fieldset class="flex flex-col"><textarea aria-label="Reply"></textarea><p class="text-xs" id="hint">Type a message first.</p><button class="rounded" id="send" type="submit">Send</button></fieldset></form>`,
      timed: ["#send"],
      untimed: ["#hint"],
    },
    candidate: {
      html: `<form><fieldset class="flex flex-col"><textarea aria-label="Reply"></textarea><p class="text-xs" id="hint">Type a message first.</p><button class="rounded" id="send" type="submit"><span class="block" data-inbox-open-text="" id="send-words">Send</span></button></fieldset></form>`,
      timed: ["#send-words"],
      untimed: ["#hint"],
    },
  },
  // `main`'s Send holds its words itself, so there the button is the counterpart.
  "the Send button": {
    base: {
      html: `<form><fieldset><textarea aria-label="Reply"></textarea><button id="send" type="submit">Send</button></fieldset></form>`,
      timed: ["#send"],
      untimed: [],
    },
    candidate: {
      html: `<form><fieldset><textarea aria-label="Reply"></textarea><button id="send" type="submit"><span class="block" data-inbox-open-text="" id="send-words">Send</span></button></fieldset></form>`,
      timed: ["#send-words"],
      untimed: ["#send"],
    },
  },
  "an option li": {
    base: {
      html: `<ul><li class="flex min-h-11" data-selected="true" id="row"><span aria-label="Selected" role="img">✓</span><span class="min-w-0" id="words"><span class="font-medium">Ship</span></span></li></ul>`,
      timed: ["#words"],
      untimed: ["#row"],
    },
    candidate: {
      html: `<ul><li class="flex min-h-11" data-selected="true" id="row"><span aria-label="Selected" role="img">✓</span><span class="min-w-0" data-inbox-open-text="" id="words"><span class="font-medium">Ship</span></span></li></ul>`,
      timed: ["#words"],
      untimed: ["#row"],
    },
  },
  // AskHeader's asker, a control around the name, with the session's live link beside it.
  "the byline arrow link": {
    base: {
      html: `<span class="flex min-w-0" id="host"><span class="min-w-0" data-agent-name="planner" data-agent-state="running" id="byline"><span class="mr-1 inline-block h-2 w-2" role="img"></span><button type="button"><span class="min-w-4 line-clamp-1" data-ask-asker-name="" id="asker">Planner</span></button><a aria-label="Open live conversation with Planner" class="ml-1 px-1" href="/agents/planner" id="arrow"><span aria-hidden="true">↗</span></a></span></span>`,
      timed: ["#host", "#byline", "#asker"],
      untimed: ["#arrow"],
    },
    candidate: {
      html: `<span class="flex min-w-0" id="host"><span class="min-w-0" data-agent-name="planner" data-agent-state="running" id="byline"><span class="mr-1 inline-block h-2 w-2" role="img"></span><button type="button"><span class="min-w-4 line-clamp-1" data-ask-asker-name="" data-inbox-open-text="" id="asker">Planner</span></button><a aria-label="Open live conversation with Planner" class="ml-1 px-1" href="/agents/planner" id="arrow"><span aria-hidden="true">↗</span></a></span></span>`,
      timed: ["#asker"],
      untimed: ["#arrow", "#host", "#byline"],
    },
  },
  // `main` draws the deleted line inline in its turn's body box, which is there the counterpart.
  "the deleted line's outer div": {
    base: {
      html: `<div data-inbox-thread-turn="reply-2"><div class="text-primary" id="outer"><span class="italic" data-post-deleted="">Deleted by alice · <time>2 months ago</time></span></div></div>`,
      timed: ["#outer"],
      untimed: [],
    },
    candidate: {
      html: `<div data-inbox-thread-turn="reply-2"><div data-inbox-open-body="" id="outer"><div class="italic" data-inbox-open-text="" data-post-deleted="" id="words">Deleted by alice · <time>2 months ago</time></div></div></div>`,
      timed: ["#words"],
      untimed: ["#outer"],
    },
  },
  // A reference card's deleted line stands in its title's place, a block of its own in the
  // card's link on `main`, so there the line itself is the counterpart, and never the link.
  "a reference card's deleted line": {
    base: {
      html: `<a class="block rounded-lg border px-3 py-2 text-sm" href="/issues/CORE-1?comment=comment-0" id="card"><span class="italic text-ink-muted block font-medium" data-post-deleted="" id="line">Deleted by alice · <time>2 months ago</time></span></a>`,
      timed: ["#line"],
      untimed: ["#card"],
    },
    candidate: {
      html: `<a class="block rounded-lg border px-3 py-2 text-sm" href="/issues/CORE-1?comment=comment-0" id="card"><div data-inbox-open-body="" id="outer"><div class="italic text-ink-muted block font-medium" data-inbox-open-text="" data-post-deleted="" id="words">Deleted by alice · <time>2 months ago</time></div></div></a>`,
      timed: ["#words"],
      untimed: ["#card", "#outer"],
    },
  },
  // A deleted citing post's line stands in its row of Referenced by, after the row's time, a
  // block of its own in the row on `main`, so there the line itself is the counterpart.
  "a citing post's deleted line in Referenced by": {
    base: {
      html: `<section aria-label="Referenced by" class="space-y-2 mt-2"><ul class="space-y-2"><li><div class="text-xs font-medium"><span>OPS-1</span></div><ul class="space-y-2"><li id="row"><div class="flex flex-wrap items-center gap-x-1 text-xs" id="when"><time>2 months ago</time></div><span class="italic text-ink-muted mt-1 block text-sm" data-post-deleted="" id="line">Deleted by bob · <time>2 months ago</time></span></li></ul></li></ul></section>`,
      timed: ["#line"],
      untimed: ["#row", "#when"],
    },
    candidate: {
      html: `<section aria-label="Referenced by" class="space-y-2 mt-2"><ul class="space-y-2"><li><div class="text-xs font-medium"><span>OPS-1</span></div><ul class="space-y-2"><li id="row"><div class="flex flex-wrap items-center gap-x-1 text-xs" id="when"><time>2 months ago</time></div><div data-inbox-open-body="" id="outer"><div class="italic text-ink-muted mt-1 block text-sm" data-inbox-open-text="" data-post-deleted="" id="words">Deleted by bob · <time>2 months ago</time></div></div></li></ul></li></ul></section>`,
      timed: ["#words"],
      untimed: ["#row", "#when", "#outer"],
    },
  },
};

test("on each build's markup the probe tags only the elements that build times, never the line, hint, button, row, link or box beside them", async () => {
  const failures: string[] = [];
  for (const [part, builds] of Object.entries(BESIDE)) {
    for (const side of BUILDS) {
      const { html, timed, untimed } = builds[side];
      const { get, page, probe, settle } = probedPage(
        `<section data-inbox-thread="thread-1"></section>`,
        side
      );
      try {
        probe.arm(RESULT, PREFIX);
        get(RESULT).insertAdjacentHTML("beforeend", html);
        await settle();
        const tagged = [...page.document.querySelectorAll(`[elementtiming^="${PREFIX}"]`)].map(
          (element) => (element.id === "" ? element.localName : `#${element.id}`)
        );
        if (tagged.join(" ") !== timed.join(" ")) {
          failures.push(
            `${part}, ${side}: tagged ${tagged.join(" ") || "nothing"}, not ${timed.join(" ")}`
          );
        }
        for (const selector of untimed) {
          if (get(selector).hasAttribute("elementtiming")) {
            failures.push(`${part}, ${side}: ${selector} is tagged`);
          }
        }
      } finally {
        await page.happyDOM.abort();
      }
    }
  }
  expect(failures).toEqual([]);
});
