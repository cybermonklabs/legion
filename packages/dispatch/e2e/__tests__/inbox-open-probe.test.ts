import { expect, test } from "bun:test";
import { type Element as PageElement, Window } from "happy-dom";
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
  INBOX_OPEN_TEXT_BOX_ATTRIBUTE,
  inboxOpenDemanded,
} from "../../web/src/lib/inbox-open-end";
import {
  INSERTION_PROBE_SCRIPT,
  type InsertionProbeRecord,
  insertionProbeEnd,
} from "../inbox-open-press-record";

// The insertion probe's page script, run from its source text in happy-dom's `Window` as the
// recorder injects it into Chromium: it tags, as each element is put into the selected result,
// the untagged elements the shared holder list names, observes element paints and nothing else,
// and records the insertions, the demanded elements in view at the page's mark, and that mark's
// moment.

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

/** A page with the probe installed, a fake `PerformanceObserver` whose observers the test hands
 *  entries, and every option each observer asked for. */
function probedPage(html: string) {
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
  new Function("window", "document", INSERTION_PROBE_SCRIPT)(page, page.document);
  const installed: unknown = Reflect.get(page, "__insertionProbe");
  if (installed === undefined) throw new Error("INSERTION_PROBE_SCRIPT installed no probe");
  const probe = installed as InstalledProbe;
  const get = (selector: string): PageElement => {
    const found = page.document.querySelector(selector);
    if (found === null) throw new Error(`the page holds no ${selector}`);
    return found;
  };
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
    /** Lets the page's mutation observers, which happy-dom calls from its microtask queue, run. */
    settle: () => page.happyDOM.waitUntilComplete(),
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
    `<section data-inbox-thread="thread-1"><p id="before">Drawn before the press</p></section>`
  );
  try {
    probe.arm(RESULT, PREFIX);
    get(RESULT).insertAdjacentHTML(
      "beforeend",
      `<div><p id="fresh">Fresh words</p><p id="owned" elementtiming="inbox-open:4:thread-1:«r1»">The application's words</p><div id="plain">Unnamed words</div></div>`
    );
    page.document.body.insertAdjacentHTML("beforeend", `<p id="outside">Outside the result</p>`);
    await settle();

    expect(get("#fresh").getAttribute("elementtiming")).toBe(`${PREFIX}1`);
    expect(get("#owned").getAttribute("elementtiming")).toBe("inbox-open:4:thread-1:«r1»");
    expect(get("#plain").hasAttribute("elementtiming")).toBe(false);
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
    `<section data-inbox-thread="thread-1"></section>`
  );
  const made: string[] = [];
  for (const name of ["mark", "measure"] as const) {
    Object.defineProperty(page.performance, name, {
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
  try {
    probe.arm(RESULT, PREFIX);
    get(RESULT).insertAdjacentHTML("beforeend", "<p>Words</p>");
    await settle();
    probe.decide(page.performance.now());
    probe.stop(null);

    expect(asked).toEqual([{ type: "element" }]);
    expect(made).toEqual([]);
  } finally {
    await page.happyDOM.abort();
  }
});

test("the probe records each insertion, the demanded elements in view at the mark and the mark's moment, and its record ends the open at the latest in-view paint", async () => {
  const { get, page, paint, probe, settle } = probedPage(
    `<section data-inbox-thread="thread-1"></section>`
  );
  try {
    probe.arm(RESULT, PREFIX);
    get(RESULT).insertAdjacentHTML(
      "beforeend",
      `<p id="first">First words</p><p id="owned" elementtiming="inbox-open:4:thread-1:«r2»">The application's words</p><p id="empty"></p><p id="below">Below the fold</p>`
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
    expect(insertionProbeEnd(record)).toEqual({ end: inserted + 45 });
  } finally {
    await page.happyDOM.abort();
  }
});

/**
 * Each part of a result, drawn as the frozen base, `main`, draws it, and the words it shows. A
 * React owner's part is drawn on `main` with no box of its own: an option's text in its row's
 * flex item, a failed picture's words in the Markdown block that holds its link, the deletion
 * line in its turn's body box, a byline's name in its host's box, Send and Approve in their
 * buttons.
 */
const MAIN_MARKUP: Readonly<Record<string, { readonly html: string; readonly words: string }>> = {
  approval: {
    html: `<button class="min-h-11 rounded-lg" data-approval-request-approve="" type="button">Approve</button>`,
    words: "Approve",
  },
  byline: {
    html: `<div data-inbox-thread-turn="reply-1"><p class="mb-1 flex flex-wrap"><span><span class="min-w-0" data-agent-name="planner" data-agent-state="running"><span class="mr-1 inline-block h-2 w-2" role="img"></span><a href="/agents/planner">Planner</a></span> · <time>2 minutes ago</time></span></p></div>`,
    words: "Planner",
  },
  composer: {
    html: `<form><fieldset class="flex flex-col"><textarea aria-label="Reply"></textarea><p class="text-xs">Paste or drop a picture to show it inline.</p><button class="rounded" type="submit">Send</button></fieldset></form>`,
    words: "Send",
  },
  deletion: {
    html: `<div data-inbox-thread-turn="reply-2"><div class="text-primary"><span class="italic" data-post-deleted="">Deleted · <time>yesterday</time></span></div></div>`,
    words: "Deleted",
  },
  markdown: {
    html: `<div class="dispatch-markdown"><p>The body's words</p></div>`,
    words: "The body's words",
  },
  option: {
    html: `<fieldset><label class="flex min-h-11 items-start gap-3"><input class="mt-0.5 size-4 shrink-0" name="ask-1" type="radio"><span class="min-w-0"><span class="font-medium">Ship it</span></span></label></fieldset><ul><li class="flex min-h-11" data-selected="true"><span aria-label="Selected" role="img">✓</span><span class="min-w-0"><span class="font-medium">Hold it</span></span></li></ul>`,
    words: "Ship it",
  },
  picture: {
    html: `<div class="dispatch-markdown"><p><a data-dispatch-picture="dispatch://CORE-1/artifact/shot-png" data-picture-caption="shot.png" href="/issues/CORE-1/artifacts/shot-png"><span>shot.png</span></a></p></div>`,
    words: "shot.png",
  },
};

/** Each React owner's part as the candidate draws it with the application's `elementtiming`
 *  removed, as the eligibility control does: the owner's inner text box, untagged. */
const CANDIDATE_MARKUP: Readonly<Record<string, string>> = {
  approval: `<button data-approval-request-approve="" type="button"><span class="block" data-inbox-open-text="">Approve</span></button>`,
  byline: `<span data-agent-name="planner"><a href="/agents/planner"><span class="inline-block" data-inbox-open-text="">Planner</span></a></span>`,
  composer: `<fieldset><button type="submit"><span class="block" data-inbox-open-text="">Send</span></button></fieldset>`,
  deletion: `<div data-inbox-open-body=""><div class="italic" data-post-deleted="" data-inbox-open-text="">Deleted · <time>yesterday</time></div></div>`,
  option: `<label class="flex"><input name="ask-1" type="radio"><span class="min-w-0" data-inbox-open-text=""><span class="font-medium">Ship it</span></span></label>`,
  picture: `<p><a data-dispatch-picture="dispatch://CORE-1/artifact/shot-png"><span class="inline-block" data-inbox-open-text=""><span>shot.png</span></span></a></p>`,
};

/** What the probe tags of `html` put into the result, and its record. */
async function taggedIn(html: string) {
  const { get, page, probe, settle } = probedPage(
    `<section data-inbox-thread="thread-1"></section>`
  );
  try {
    probe.arm(RESULT, PREFIX);
    get(RESULT).insertAdjacentHTML("beforeend", html);
    await settle();
    const tagged = [...page.document.querySelectorAll(`[elementtiming^="${PREFIX}"]`)];
    return {
      record: probe.stop(null),
      textBoxes: [...page.document.querySelectorAll("[data-inbox-open-text]")].map((box) =>
        box.getAttribute("elementtiming")
      ),
      words: tagged.map((element) => element.textContent ?? ""),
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
    const found = await taggedIn(html);
    expect(found.record?.tagged[part] ?? 0, part).toBeGreaterThan(0);
    expect(
      found.words.some((text) => text.includes(words)),
      part
    ).toBe(true);
  }
});

test("each React owner's entry tags the candidate's untagged text box, and never one the application tagged", async () => {
  expect(Object.keys(CANDIDATE_MARKUP).sort()).toEqual(
    INBOX_OPEN_HOLDER_KINDS.map(({ part }) => part)
      .filter((part) => part !== "markdown")
      .sort()
  );
  for (const [part, html] of Object.entries(CANDIDATE_MARKUP)) {
    const untagged = await taggedIn(html);
    expect(untagged.record?.tagged[part] ?? 0, part).toBeGreaterThan(0);
    expect(untagged.textBoxes, part).toEqual([expect.stringMatching(/^inbox-open-probe:/)]);

    const owned = await taggedIn(
      html.replace(
        'data-inbox-open-text=""',
        'data-inbox-open-text="" elementtiming="inbox-open:4:thread-1:«r9»"'
      )
    );
    expect(owned.textBoxes, part).toEqual(["inbox-open:4:thread-1:«r9»"]);
  }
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

/** The page after `html` is put into the result with the probe armed, with its record. */
async function probedHost(html: string, read: (get: (selector: string) => PageElement) => void) {
  const { get, page, probe, settle } = probedPage(
    `<section data-inbox-thread="thread-1"></section>`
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
    const record = await probedHost(html, (get) => {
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
    await probedHost(html, (get) => {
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
