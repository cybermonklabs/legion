import { expect, jest, spyOn } from "bun:test";
import { act, render } from "@testing-library/react";
import { type ReactNode, useEffect, useLayoutEffect, useRef } from "react";
import * as ReactDOM from "react-dom";

import { elementPaint, mockFirstScreen } from "../__tests__/first-screen-timing";
import { test } from "../__tests__/unmounting-test";
import { BrowserDraws, type InboxPaintHold } from "./browser-timing-draws";
import type * as BrowserTimings from "./browser-timings";
import { INBOX_OPEN_TEXT_BOX_ATTRIBUTE, inboxOpenPrefix } from "./inbox-open-end";
import {
  InboxOpenGenerationContext,
  InboxOpenPaintScope,
  useInboxOpenElementTiming,
} from "./inbox-open-paint";
import { INBOX_OPEN_BODY_ATTRIBUTE, INBOX_OPEN_NAMING_ATTRIBUTE } from "./timing-contract";

/** The modules that time an Inbox open, paths under `web/src/`. */
const TIMING_MODULES = [
  "lib/inbox-open-paint.tsx",
  "lib/browser-timing-draws.ts",
  "lib/browser-timings.ts",
  "lib/inbox-open-end.ts",
  "features/inbox/inbox-open-timing.ts",
];
const SOURCE_ROOT = new URL("../", import.meta.url);

/** What a timing module may export of `inbox-open-paint.tsx` to the product: identifiers and the
 *  contexts that carry them, never a reader of an open's wait, its claims or its marks. */
const PAINT_EXPORTS = new Set([
  "InboxOpenGenerationContext",
  "InboxOpenPaintScope",
  "useInboxOpenElementTiming",
  "useInboxOpenGeneration",
]);

/** `source` without its comments, which may name a call the code does not make. */
function code(source: string): string {
  return source.replace(/\/\*[\s\S]*?\*\//g, "").replace(/^\s*\/\/.*$/gm, "");
}

/** Each way code can create, move, replace, restyle, tag or untag an element, scroll, or commit
 *  React at once. */
const DOM_WRITES: Readonly<Record<string, RegExp>> = {
  "a node-changing call": new RegExp(
    `\\.(?:${[
      "after",
      "append",
      "appendChild",
      "before",
      "blur",
      "cloneNode",
      "focus",
      "importNode",
      "insertAdjacentElement",
      "insertAdjacentHTML",
      "insertAdjacentText",
      "insertBefore",
      "moveBefore",
      "normalize",
      "prepend",
      "removeAttribute",
      "removeAttributeNS",
      "removeChild",
      "removeProperty",
      "replaceChild",
      "replaceChildren",
      "replaceWith",
      "scrollBy",
      "scrollIntoView",
      "scrollTo",
      "setAttribute",
      "setAttributeNS",
      "setAttributeNode",
      "setProperty",
      "toggleAttribute",
    ].join("|")})\\s*\\(`
  ),
  "a removal": /\.remove\(\s*\)/,
  "a new node": /\bcreate(?:Element|ElementNS|TextNode|DocumentFragment|Comment)\s*\(/,
  "a written property": new RegExp(
    `\\.(?:${[
      "className",
      "cssText",
      "innerHTML",
      "innerText",
      "nodeValue",
      "outerHTML",
      "outerText",
      "scrollLeft",
      "scrollTop",
      "style",
      "textContent",
    ].join("|")})\\s*(?:=(?!=)|\\+=)`
  ),
  "a style write": /\.style\.[\w-]+\s*=(?!=)|\.style\[/,
  "a class change": /\.classList\.(?:add|remove|replace|toggle)\s*\(/,
  "a data attribute write": /\.dataset\.[\w-]+\s*=(?!=)|\.dataset\[[^\]]+\]\s*=(?!=)/,
  "a commit forced now": /\bflushSync\b/,
};

test("the timing modules create, move, replace, restyle, tag and untag no element, and force no commit", async () => {
  const found: string[] = [];
  for (const path of TIMING_MODULES) {
    const source = code(await Bun.file(new URL(path, SOURCE_ROOT)).text());
    for (const [write, pattern] of Object.entries(DOM_WRITES)) {
      const match = source.match(pattern);
      if (match !== null) found.push(`${path}: ${write} (${match[0]})`);
    }
  }
  expect(found).toEqual([]);
});

test("inbox-open-paint.tsx exports only identifiers and the contexts that carry them", async () => {
  const source = code(await Bun.file(new URL("lib/inbox-open-paint.tsx", SOURCE_ROOT)).text());
  const exported = [
    ...source.matchAll(/^export\s+(?:const|function|class|let|type|interface)\s+(\w+)/gm),
  ]
    .map(([, name]) => name)
    .filter((name) => name !== undefined && !PAINT_EXPORTS.has(name));
  expect(exported).toEqual([]);
  expect(source).not.toMatch(/^export\s*\{|^export\s+default/m);
});

// A product module that read an open's wait, claims or marks could draw differently while an open
// is timed.
test("no product module imports anything but identifiers and contexts from inbox-open-paint.tsx", async () => {
  const found: string[] = [];
  const glob = new Bun.Glob("**/*.{ts,tsx}");
  for await (const path of glob.scan({ cwd: Bun.fileURLToPath(SOURCE_ROOT) })) {
    if (/(?:^|\/)__tests__\/|\.test\.tsx?$|\.fixture\.tsx?$/.test(path)) continue;
    const source = code(await Bun.file(new URL(path, SOURCE_ROOT)).text());
    for (const [statement, names = ""] of source.matchAll(
      /import\s+(?:type\s+)?(?:\{([^}]*)\}|[^;]*?)\s*from\s*["'][^"']*\/inbox-open-paint["']/g
    )) {
      if (!statement.includes("{")) {
        found.push(`${path}: ${statement}`);
        continue;
      }
      for (const name of names.split(",")) {
        const imported = name
          .trim()
          .replace(/^type\s+/, "")
          .split(/\s+as\s+/)[0];
        if (imported !== undefined && imported !== "" && !PAINT_EXPORTS.has(imported)) {
          found.push(`${path}: ${imported}`);
        }
      }
    }
  }
  expect(found).toEqual([]);
});

test("the end rule's module imports nothing from the app", async () => {
  const source = code(await Bun.file(new URL("lib/inbox-open-end.ts", SOURCE_ROOT)).text());
  expect(source).not.toMatch(/^\s*import\b|\brequire\(|\bimport\(/m);
});

/** A frame of one of the timing modules, wherever it sits in a stack. */
const TIMING_FRAME =
  /\/(?:lib\/(?:inbox-open-paint|browser-timing-draws|browser-timings|inbox-open-end)|features\/inbox\/inbox-open-timing)\.tsx?(?:\?[^:\s)]*)?:\d+/;

/** Every page write happy-dom routes a change through: the node-changing calls, the attribute
 *  calls (a style write sets the `style` attribute), and the properties that replace a node's
 *  content or class. */
const WRITE_MEMBERS = [
  "after",
  "append",
  "appendChild",
  "before",
  "className",
  "cloneNode",
  "createElement",
  "createElementNS",
  "createTextNode",
  "data",
  "innerHTML",
  "innerText",
  "insertAdjacentElement",
  "insertAdjacentHTML",
  "insertAdjacentText",
  "insertBefore",
  "moveBefore",
  "nodeValue",
  "outerHTML",
  "prepend",
  "remove",
  "removeAttribute",
  "removeAttributeNS",
  "removeChild",
  "replaceChild",
  "replaceChildren",
  "replaceWith",
  "scrollBy",
  "scrollIntoView",
  "scrollLeft",
  "scrollTo",
  "scrollTop",
  "setAttribute",
  "setAttributeNS",
  "setAttributeNode",
  "textContent",
  "toggleAttribute",
];

/** Records each page write, and each forced React commit, made while a timing module runs: its
 *  frame is on the stack, whether its watcher's callback, its start at the press or its mark called
 *  the write itself or called something that made it. */
function spyOnTimingWrites(): { readonly writes: string[]; readonly restore: () => void } {
  const writes: string[] = [];
  const limit = Error.stackTraceLimit;
  Error.stackTraceLimit = Number.POSITIVE_INFINITY;
  const record = (member: string) => {
    const { stack = "" } = new Error();
    if (TIMING_FRAME.test(stack)) writes.push(`${member}\n${stack}`);
  };
  const restores: (() => void)[] = [];
  const patched = new Set<object>();
  const samples: object[] = [
    document,
    document.createElement("div"),
    document.createElement("img"),
    document.createTextNode(""),
  ];
  for (const sample of samples) {
    for (
      let owner = Object.getPrototypeOf(sample);
      owner !== null && owner !== Object.prototype;
      owner = Object.getPrototypeOf(owner)
    ) {
      if (patched.has(owner)) continue;
      patched.add(owner);
      for (const member of WRITE_MEMBERS) {
        const descriptor = Object.getOwnPropertyDescriptor(owner, member);
        if (descriptor === undefined) continue;
        const { set, value } = descriptor;
        if (typeof value === "function") {
          Object.defineProperty(owner, member, {
            ...descriptor,
            value(this: unknown, ...args: unknown[]) {
              record(member);
              return value.apply(this, args);
            },
          });
        } else if (set !== undefined) {
          Object.defineProperty(owner, member, {
            ...descriptor,
            set(this: unknown, next: unknown) {
              record(member);
              set.call(this, next);
            },
          });
        } else {
          continue;
        }
        restores.push(() => Object.defineProperty(owner, member, descriptor));
      }
    }
  }
  const flush = ReactDOM.flushSync;
  const flushing = spyOn(ReactDOM, "flushSync").mockImplementation(<R,>(work: () => R): R => {
    record("flushSync");
    return flush(work);
  });
  return {
    restore() {
      flushing.mockRestore();
      for (const restore of restores.reverse()) restore();
      Error.stackTraceLimit = limit;
    },
    writes,
  };
}

const RESULT = '#inbox-pane [data-inbox-thread="thread-1"]';

/** A body the test's painter builds in slices, a paragraph each task, each tagged as it is built,
 *  pending until its last slice; drawing other words, or a new identifier, builds it again. */
function SlicedBody({ words }: { words: readonly string[] }): ReactNode {
  const identifier = useInboxOpenElementTiming();
  const body = useRef<HTMLDivElement>(null);
  useLayoutEffect(() => {
    const root = body.current;
    if (root === null) return;
    root.replaceChildren();
    root.setAttribute("data-markdown-pending", "true");
    let built = 0;
    let task: ReturnType<typeof setTimeout> | undefined;
    const slice = () => {
      const paragraph = document.createElement("p");
      if (identifier !== undefined) paragraph.setAttribute("elementtiming", identifier);
      paragraph.textContent = words[built] ?? "";
      root.append(paragraph);
      built++;
      if (built < words.length) task = setTimeout(slice, 0);
      else root.removeAttribute("data-markdown-pending");
    };
    slice();
    return () => clearTimeout(task);
  }, [identifier, words]);
  return <div ref={body} {...{ [INBOX_OPEN_BODY_ATTRIBUTE]: "" }} />;
}

/** A code block whose stub add-on, once React has committed, colours it: it writes an attribute
 *  and children into its own element. */
function ColouredCode({ source }: { source: string }): ReactNode {
  const identifier = useInboxOpenElementTiming();
  const block = useRef<HTMLPreElement>(null);
  useEffect(() => {
    const pre = block.current;
    if (pre === null) return;
    const coloured = document.createElement("span");
    coloured.textContent = source;
    pre.replaceChildren(coloured);
    pre.setAttribute("data-coloured", "");
  }, [source]);
  return (
    <div {...{ [INBOX_OPEN_BODY_ATTRIBUTE]: "" }}>
      <pre {...{ elementtiming: identifier }} key={`${identifier}\0${source}`} ref={block}>
        {source}
      </pre>
    </div>
  );
}

/** A sideways scroller that the page names while its content overflows and gives its own label
 *  back when it stops (`named`), as the scroller watcher does. */
function NamedScroller({ named }: { named: boolean }): ReactNode {
  const scroller = useRef<HTMLDivElement>(null);
  useLayoutEffect(() => {
    const box = scroller.current;
    if (box === null) return;
    if (named) {
      box.setAttribute("aria-label", "Wide table");
      box.setAttribute("role", "region");
      box.setAttribute("tabindex", "0");
    } else {
      box.removeAttribute("aria-label");
      box.removeAttribute("role");
      box.removeAttribute("tabindex");
    }
  }, [named]);
  return (
    <div ref={scroller}>
      <p>A wide table</p>
    </div>
  );
}

/** A session's byline: its shown name in an inner text box of its link, built again for each name
 *  and state it shows, and marked as naming while the registry has not settled. */
function Byline({ name, settled }: { name: string; settled: boolean }): ReactNode {
  const identifier = useInboxOpenElementTiming();
  return (
    <span {...{ [INBOX_OPEN_NAMING_ATTRIBUTE]: settled ? undefined : "" }}>
      <a href="#session">
        <span
          key={`${identifier}\0${name}\0${settled}`}
          style={{ display: "inline-block" }}
          {...{ [INBOX_OPEN_TEXT_BOX_ATTRIBUTE]: "", elementtiming: identifier }}
        >
          {name}
        </span>
      </a>
    </span>
  );
}

/** Shows the identifier its owner draws under (`useInboxOpenElementTiming`). */
function IdentifierProbe(): ReactNode {
  return <span data-identifier={useInboxOpenElementTiming() ?? ""} />;
}

interface PageParts {
  readonly generation: string;
  readonly scoped?: boolean;
  readonly words?: readonly string[];
  readonly code?: string;
  readonly named?: boolean;
  readonly byline?: { readonly name: string; readonly settled: boolean };
}

function page({
  byline,
  code: source,
  generation,
  named,
  scoped = true,
  words,
}: PageParts): ReactNode {
  return (
    <InboxOpenGenerationContext value={generation}>
      <section id="inbox-pane">
        <div data-inbox-thread="thread-1">
          <InboxOpenPaintScope threadId={scoped ? "thread-1" : undefined}>
            <IdentifierProbe />
            {byline === undefined ? null : <Byline {...byline} />}
            {words === undefined ? null : <SlicedBody words={words} />}
            {source === undefined ? null : <ColouredCode source={source} />}
            {named === undefined ? null : <NamedScroller named={named} />}
          </InboxOpenPaintScope>
        </div>
      </section>
    </InboxOpenGenerationContext>
  );
}

interface TimedPage {
  readonly main: HTMLElement;
  readonly screen: ReturnType<typeof mockFirstScreen>;
  /** The holds each press started, which record its entries, insertions and reader's scrolls. */
  readonly holds: readonly InboxPaintHold[];
  /** Draws the result as `parts` say, as a commit of the Inbox does. */
  readonly draw: (parts: PageParts) => Promise<void>;
  /** Moves the clock to `at` and runs the timers due by then. */
  readonly to: (at: number) => Promise<void>;
  /** Runs the page's next animation frame at `at`. */
  readonly frame: (at: number) => Promise<void>;
  /** Has Chromium paint, at `at`, every tagged element not painted since it was put in. */
  readonly paint: (at: number) => Promise<void>;
  /** Presses at `at` to open the thread under `generation` and watches its result; `leave` ends
   *  the open's selection. */
  readonly open: (generation: string, at: number) => Promise<{ readonly leave: () => void }>;
  /** The identifier the probe shows. */
  readonly identifier: () => string | null | undefined;
}

let pageCase = 0;

/**
 * A timed Inbox page under a stand-in for Chromium's paint observer, with every element in the
 * main content laid out in view; answers the page writes the timing modules made while `body`
 * ran. Each step of `body` ends once the page's mutation records have reached their observers, the
 * press's hold's and the watch's among them, so their callbacks run while the writes are watched.
 * Where the timing modules made any write, that is the answer even if `body` then failed, since a
 * write can break what `body` reads next.
 */
async function timingWritesOn(body: (page: TimedPage) => Promise<void>): Promise<string[]> {
  // Each case needs its own page-lifetime observer and visit.
  const timings: typeof BrowserTimings = await import(
    `./browser-timings.ts?class-guard-${pageCase++}`
  );
  const main = document.createElement("main");
  main.id = "main-content";
  const screen = mockFirstScreen(main);
  const layout = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    return main.contains(this) ? new DOMRect(0, 0, 200, 20) : new DOMRect(0, 0, 0, 0);
  });
  const holds: InboxPaintHold[] = [];
  const hold = BrowserDraws.prototype.holdInboxPaints;
  const holding = spyOn(BrowserDraws.prototype, "holdInboxPaints").mockImplementation(function (
    this: BrowserDraws,
    root: ParentNode & Node
  ) {
    const held = hold.call(this, root);
    holds.push(held);
    return held;
  });
  const release = timings.holdFirstScreenWithoutContent("inbox");
  const spy = spyOnTimingWrites();
  let view: { rerender: (ui: ReactNode) => void; unmount: () => void } | undefined;
  let clock = 0;
  const painted = new WeakSet<Element>();
  const advance = (at: number) => {
    screen.now.mockReturnValue(at);
    jest.advanceTimersByTime(at - clock);
    clock = at;
  };
  const delivered = async () => {
    const { promise, resolve } = Promise.withResolvers<void>();
    queueMicrotask(resolve);
    await promise;
    await Promise.resolve();
  };
  let failure: unknown;
  try {
    screen.observe("/", timings.observeBrowserTimings);
    timings.startBrowserVisit("/", "/", "inbox", undefined);
    await body({
      draw: async (parts) => {
        act(() => {
          if (view === undefined) view = render(page(parts), { container: main });
          else view.rerender(page(parts));
        });
        await delivered();
      },
      frame: async (at) => {
        advance(at);
        await delivered();
        screen.runFrame(at);
        await delivered();
      },
      holds,
      identifier: () => main.querySelector("[data-identifier]")?.getAttribute("data-identifier"),
      main,
      open: async (generation, at) => {
        advance(at);
        await delivered();
        const press = timings.beginNamedPress("dispatch.inbox.open", {
          isTrusted: true,
          target: main,
          timeStamp: at,
          type: "click",
        });
        if (press?.name !== "dispatch.inbox.open") throw new Error("The open was not timed");
        let current = true;
        timings.armInboxOpenBound(
          press,
          () => current,
          () => undefined
        );
        const stop = timings.drawInboxOpenResult(
          press,
          RESULT,
          () => current,
          false,
          inboxOpenPrefix(generation, "thread-1")
        );
        return {
          leave: () => {
            current = false;
            stop?.();
          },
        };
      },
      paint: async (at) => {
        advance(at + 5);
        await delivered();
        const fresh = [...main.querySelectorAll("[elementtiming]")].filter(
          (element) => !painted.has(element)
        );
        for (const element of fresh) painted.add(element);
        screen.emit(fresh.map((element) => elementPaint(element, at)));
        await delivered();
      },
      screen,
      to: async (at) => {
        advance(at);
        await delivered();
      },
    });
  } catch (error) {
    failure = error;
  } finally {
    spy.restore();
    act(() => view?.unmount());
    release();
    timings.identifyBrowserUser(undefined);
    holding.mockRestore();
    layout.mockRestore();
    screen.restore();
  }
  if (spy.writes.length === 0 && failure !== undefined) throw failure;
  return spy.writes;
}

/** The open's one mark, which must be its result's own paint. */
function expectElementMark(screen: ReturnType<typeof mockFirstScreen>): void {
  expect(screen.mark).toHaveBeenCalledTimes(1);
  expect(screen.mark.mock.calls[0]?.[1]).toMatchObject({ render_source: "element" });
}

const SLICES = ["The first slice", "The second slice", "The third slice"];

test("the timing modules write nothing while a body is drawn again as it attaches in slices", async () => {
  const writes = await timingWritesOn(async ({ draw, frame, main, open, paint, screen }) => {
    await open("1", 100);
    await draw({ generation: "1", words: SLICES });
    // Its first slice is on the page and the rest are still to come.
    expect(main.querySelectorAll("p")).toHaveLength(1);
    await draw({ generation: "1", words: ["Redrawn first", "Redrawn second", "Redrawn third"] });
    await frame(116);
    expect(screen.mark).not.toHaveBeenCalled();
    await paint(120);
    await frame(132);
    expect(
      [...main.querySelectorAll("[data-inbox-open-body] p")].map((p) => p.textContent)
    ).toEqual(["Redrawn first", "Redrawn second", "Redrawn third"]);
    expectElementMark(screen);
  });
  expect(writes).toEqual([]);
});

test("the timing modules write nothing while a body is drawn again after its open's mark", async () => {
  const writes = await timingWritesOn(async ({ draw, frame, open, paint, screen, to }) => {
    await draw({ generation: "1", words: SLICES });
    await open("1", 100);
    await to(110);
    await paint(120);
    await frame(130);
    await frame(146);
    expectElementMark(screen);
    await draw({ generation: "1", words: ["A live edit"] });
    await paint(200);
    await frame(216);
    await to(16_000);
    expectElementMark(screen);
  });
  expect(writes).toEqual([]);
});

test("the timing modules write nothing while an add-on draws into its own element", async () => {
  const writes = await timingWritesOn(async ({ draw, frame, open, paint, screen, to }) => {
    await open("1", 100);
    await draw({ code: "const a = 1;", generation: "1", words: ["Above the code"] });
    await paint(110);
    await frame(116);
    await draw({ code: "const a = 2;", generation: "1", words: ["Above the code"] });
    await to(130);
    await paint(140);
    await frame(150);
    await frame(166);
    expectElementMark(screen);
  });
  expect(writes).toEqual([]);
});

test("the timing modules write nothing while the page names a scroller and gives its label back", async () => {
  const writes = await timingWritesOn(async ({ draw, frame, open, paint, screen }) => {
    await open("1", 100);
    await draw({ generation: "1", named: true, words: ["Before the table"] });
    await paint(110);
    await frame(116);
    await draw({ generation: "1", named: false, words: ["Before the table"] });
    await frame(132);
    await frame(148);
    expectElementMark(screen);
  });
  expect(writes).toEqual([]);
});

test("the timing modules write nothing while the reader scrolls, presses, touches and types in the result during its open", async () => {
  const writes = await timingWritesOn(async ({ draw, frame, holds, main, open, paint, screen }) => {
    await open("1", 100);
    await draw({ generation: "1", named: true, words: ["Before the table"] });
    const scroller = main.querySelector<HTMLElement>("[role=region]");
    if (scroller === null) throw new Error("The scroller was not named.");
    // A scroller whose content overflows it, pressed on its scrollbar.
    for (const [name, value] of [
      ["scrollHeight", 400],
      ["clientHeight", 100],
      ["clientWidth", 180],
    ] as const) {
      Object.defineProperty(scroller, name, { configurable: true, value });
    }
    scroller.dispatchEvent(new MouseEvent("pointerdown", { bubbles: true, clientX: 195 }));
    scroller.dispatchEvent(new Event("scroll"));
    scroller.dispatchEvent(new MouseEvent("pointerup", { bubbles: true }));
    scroller.dispatchEvent(new Event("wheel", { bubbles: true }));
    scroller.dispatchEvent(new Event("touchmove", { bubbles: true }));
    scroller.dispatchEvent(new KeyboardEvent("keydown", { bubbles: true, key: "PageDown" }));
    scroller.dispatchEvent(new Event("scroll"));
    await paint(110);
    await frame(116);
    await frame(132);
    expectElementMark(screen);
    expect(holds[0]?.readerScrolls.get(scroller)).toBe(100);
  });
  expect(writes).toEqual([]);
});

test("the timing modules write nothing while the reader selects the result again during its open", async () => {
  const writes = await timingWritesOn(async ({ draw, frame, open, paint, screen, to }) => {
    await draw({ generation: "1", words: SLICES });
    const first = await open("1", 100);
    await frame(116);
    await to(120);
    first.leave();
    await draw({ generation: "3", words: SLICES });
    await open("3", 130);
    await to(160);
    await paint(170);
    await frame(180);
    await frame(196);
    expectElementMark(screen);
  });
  expect(writes).toEqual([]);
});

test("the timing modules write nothing while a byline settles", async () => {
  const writes = await timingWritesOn(async ({ draw, frame, open, paint, screen, to }) => {
    await open("1", 100);
    await draw({
      byline: { name: "session-1", settled: false },
      generation: "1",
      words: ["A reply"],
    });
    await paint(110);
    await frame(116);
    await frame(132);
    await to(200);
    expect(screen.mark).not.toHaveBeenCalled();
    await draw({ byline: { name: "Ada", settled: true }, generation: "1", words: ["A reply"] });
    await paint(210);
    await frame(220);
    expectElementMark(screen);
  });
  expect(writes).toEqual([]);
});

// The end rule reads the press's record of what was put into the page, so that record must be
// made while the open waits, from its press.
test("the press's hold records each element put into the result from the press, and none put in before it", async () => {
  const writes = await timingWritesOn(async ({ draw, holds, main, open, to }) => {
    await draw({ generation: "1", words: ["Drawn before the press"] });
    const before = main.querySelector("p");
    await open("1", 100);
    await to(120);
    await draw({ generation: "1", words: ["Drawn again after it"] });
    const after = main.querySelector("p");
    expect(holds).toHaveLength(1);
    expect(before === null || after === null || before === after).toBe(false);
    expect(holds[0]?.insertions.get(after as Node)).toBe(120);
    expect(holds[0]?.insertions.has(before as Node)).toBe(false);
  });
  expect(writes).toEqual([]);
});

test("an owner keeps its identifier when its result leaves the selection and when its open marks", async () => {
  const writes = await timingWritesOn(async ({ draw, frame, identifier, open, paint, screen }) => {
    await draw({ generation: "1", words: ["A reply"] });
    const drawn = identifier();
    expect(drawn).toStartWith(inboxOpenPrefix("1", "thread-1"));
    await open("1", 100);
    await paint(110);
    await frame(116);
    await frame(132);
    expectElementMark(screen);
    expect(identifier()).toBe(drawn);
    await draw({ generation: "2", scoped: false, words: ["A reply"] });
    expect(identifier()).toBe(drawn);
  });
  expect(writes).toEqual([]);
});

test("an owner selected again under a new generation takes a new identifier", async () => {
  const writes = await timingWritesOn(async ({ draw, identifier }) => {
    await draw({ generation: "1", words: ["A reply"] });
    const first = identifier();
    await draw({ generation: "2", scoped: false, words: ["A reply"] });
    await draw({ generation: "3", words: ["A reply"] });
    expect(identifier()).toStartWith(inboxOpenPrefix("3", "thread-1"));
    expect(identifier()).not.toBe(first);
  });
  expect(writes).toEqual([]);
});
