/**
 * What the rows of the Markdown painter's Inbox paint read of a body, task by task: which text
 * holders carry an `elementtiming`, whether an attached element was tagged, retagged or untagged
 * where it stood, and whether a holder that demands an entry showed all its words at every task
 * end after it reached the page; and the timed Inbox opens those rows run against.
 */

import { spyOn } from "bun:test";
import { act } from "@testing-library/react";

import { elementPaint, elementTimingObserver, spyOnRum } from "../../__tests__/first-screen-timing";
import {
  beginNamedPress,
  drawInboxOpenResult,
  holdFirstScreenWithoutContent,
  identifyBrowserUser,
  observeBrowserTimings,
  startBrowserVisit,
} from "../../lib/browser-timings";
import {
  INBOX_OPEN_PAINTED_HOLDERS,
  INBOX_OPEN_TEXT_BOX_ATTRIBUTE,
} from "../../lib/inbox-open-end";
import type { HighlightReply, HighlightRequest } from "./code-highlighting.worker";
import {
  answerMermaidRequest,
  type MermaidReply,
  type MermaidRequest,
} from "./mermaid-render.worker";

/** What the fake add-on worker's answers wait for (`AddOnWorker`): a row that holds an add-on's
 *  answer sets its promise before the body asks. */
export const addOnAnswers = { colours: Promise.resolve(), drawings: Promise.resolve() };

/** The worker both drawing add-ons create, faked on the test's thread: a code block's colours,
 *  one colour over its whole text, once `addOnAnswers.colours` lets them come, and a diagram,
 *  drawn by the worker module itself, once `addOnAnswers.drawings` lets it. */
export class AddOnWorker {
  private readonly listeners: ((event: { data: HighlightReply | MermaidReply }) => void)[] = [];

  constructor() {
    queueMicrotask(() => this.send({ ready: true }));
  }

  addEventListener(
    type: string,
    listener: (event: { data: HighlightReply | MermaidReply }) => void
  ): void {
    if (type === "message") this.listeners.push(listener);
  }

  postMessage(request: HighlightRequest | MermaidRequest): void {
    if ("source" in request) {
      void addOnAnswers.drawings.then(() => this.send(answerMermaidRequest(request)));
      return;
    }
    const { id, text } = request;
    void addOnAnswers.colours.then(() =>
      this.send({
        id,
        tokens: [{ from: 0, style: "--code-light:inherit;--code-dark:inherit", to: text.length }],
      })
    );
  }

  terminate(): void {}

  private send(reply: HighlightReply | MermaidReply): void {
    for (const listener of this.listeners) listener({ data: reply });
  }
}

/** The elements that lay out as blocks of their own in a painted body: words inside one of these
 *  are its words, not the words of the element around it. */
const BLOCKS = new Set([
  "blockquote",
  "details",
  "div",
  "figcaption",
  "figure",
  "h1",
  "h2",
  "h3",
  "h4",
  "h5",
  "h6",
  "hr",
  "li",
  "ol",
  "p",
  "pre",
  "section",
  "summary",
  "table",
  "tbody",
  "td",
  "tfoot",
  "th",
  "thead",
  "tr",
  "ul",
]);

/** Whether `node`'s own inline content holds words: words in it or in an inline element of it,
 *  and not words in a block inside it, in a drawing (`svg`), or in an owner's text box, which
 *  lays out as a box of its own (`INBOX_OPEN_TEXT_BOX_ATTRIBUTE`). */
function holdsOwnWords(node: Node): boolean {
  for (const child of node.childNodes) {
    if (child.nodeType === Node.TEXT_NODE && (child.textContent ?? "").trim() !== "") return true;
    if (
      child instanceof Element &&
      !BLOCKS.has(child.localName) &&
      child.localName !== "svg" &&
      !child.hasAttribute(INBOX_OPEN_TEXT_BOX_ATTRIBUTE) &&
      holdsOwnWords(child)
    ) {
      return true;
    }
  }
  return false;
}

/** Whether the open demands an entry of `holder`: an image, or an element whose own inline
 *  content holds words, as a loose list item's words, which sit in its paragraph, are not. */
export function demandsWords(holder: Element): boolean {
  return holder.localName === "img" || holdsOwnWords(holder);
}

/** The elements of `root` the open demands an entry of that a reader is shown: each block, owner's
 *  text box and image that demands one (`demandsWords`), but none a closed disclosure hides. */
export function shownDemands(root: Element): Element[] {
  return [...root.querySelectorAll("*")].filter(
    (element) =>
      (BLOCKS.has(element.localName) ||
        element.localName === "img" ||
        element.hasAttribute(INBOX_OPEN_TEXT_BOX_ATTRIBUTE)) &&
      demandsWords(element) &&
      element.closest("details:not([open]) > :not(summary)") === null
  );
}

/** Every element of `root` the painter tags as it builds it (`INBOX_OPEN_PAINTED_HOLDERS`). */
export function paintedHolders(root: Element): Element[] {
  return [...root.querySelectorAll(INBOX_OPEN_PAINTED_HOLDERS)];
}

/** A short name of `element` for a failure message: its tag and the start of its words. */
export function described(element: Node): string {
  const words = (element.textContent ?? "").trim().slice(0, 40);
  return `${element.nodeName}${words === "" ? "" : ` "${words}"`}`;
}

export interface PaintWatch {
  /** Reads the page as it stands at the end of a task, before React renders what the task
   *  scheduled, which a browser does in a later task. */
  readonly taskEnded: () => void;
  /** Each attached element whose `elementtiming` changed where it stood. */
  readonly retagged: () => readonly string[];
  /** Each holder that demands an entry and showed different words at two task ends while it was
   *  on the page: one attached before all its words were. */
  readonly partial: () => readonly string[];
  readonly stop: () => void;
}

/** The mutations under a node, from now on (`recordMutations`). */
export interface MutationRecorder {
  /** Every record since the last `take`: those the observer has handed its callback, as it does
   *  at any microtask, and those it still holds. */
  readonly take: () => MutationRecord[];
  readonly stop: () => void;
}

/** Records the mutations `options` names under `root` (`MutationRecorder`). */
export function recordMutations(root: Node, options: MutationObserverInit): MutationRecorder {
  const delivered: MutationRecord[] = [];
  const observer = new MutationObserver((records) => delivered.push(...records));
  observer.observe(root, options);
  return {
    stop: () => observer.disconnect(),
    take: () => [...delivered.splice(0), ...observer.takeRecords()],
  };
}

/** Watches `root` from now on (`PaintWatch`). */
export function watchPaint(root: HTMLElement): PaintWatch {
  const observer = recordMutations(root, {
    attributeFilter: ["elementtiming"],
    attributeOldValue: true,
    attributes: true,
    childList: true,
    subtree: true,
  });
  const retagged: string[] = [];
  const words = new Map<Element, string[]>();
  const taskEnded = (): void => {
    for (const record of observer.take()) {
      if (record.type !== "attributes" || !root.contains(record.target)) continue;
      const now = (record.target as Element).getAttribute("elementtiming");
      retagged.push(`${described(record.target)}: ${record.oldValue} -> ${now}`);
    }
    for (const holder of root.querySelectorAll("[elementtiming]")) {
      if (!demandsWords(holder)) continue;
      const seen = words.get(holder) ?? [];
      seen.push(holder.textContent ?? "");
      words.set(holder, seen);
    }
  };
  return {
    partial: () =>
      [...words].flatMap(([holder, seen]) =>
        seen.every((text) => text === seen[seen.length - 1])
          ? []
          : [`${holder.nodeName}: ${seen.map((text) => text.length).join(" -> ")} characters`]
      ),
    retagged: () => retagged,
    stop: () => observer.stop(),
    taskEnded,
  };
}

/** The page's zero-delay tasks, held for a row to run one at a time (`pageTasks`). */
export interface PageTasks {
  /** Runs `task` as the browser runs a task, and reads the page at its end. */
  readonly run: (task: () => void) => void;
  /** Runs one held task, if any, and answers whether it ran one. */
  readonly step: () => boolean;
  /** Runs held tasks until `done` holds, at most `limit` of them. */
  readonly until: (done: () => boolean, limit?: number) => void;
  readonly pending: () => number;
  readonly restore: () => void;
}

/**
 * Holds the page's zero-delay tasks, as `stepPageTasks` does, and runs them one at a time, each
 * inside its own `act`, calling `ended` at the end of each task inside that act: before React
 * renders what the task scheduled, which a browser does in a later task. A paint the task made
 * React commit itself (`flushSync`) is on the page by then. Call `restore` in a `finally`.
 */
export function pageTasks(ended: () => void): PageTasks {
  const tasks = new Map<number, () => void>();
  let nextId = -1;
  const nativeSetTimeout = window.setTimeout.bind(window);
  const nativeClearTimeout = window.clearTimeout;
  const schedule = spyOn(window, "setTimeout").mockImplementation(((
    callback: TimerHandler,
    delay?: number,
    ...args: unknown[]
  ) => {
    if (delay !== 0 || typeof callback !== "function") {
      return nativeSetTimeout(callback, delay, ...args);
    }
    const id = nextId--;
    tasks.set(id, () => callback(...args));
    return id;
  }) as typeof window.setTimeout);
  const cancel = spyOn(window, "clearTimeout").mockImplementation((id) => {
    if (typeof id !== "number" || !tasks.delete(id)) {
      Reflect.apply(nativeClearTimeout, window, [id]);
    }
  });
  const run = (task: () => void): void => {
    act(() => {
      task();
      ended();
    });
  };
  const step = (): boolean => {
    const next = tasks.entries().next().value;
    if (next === undefined) return false;
    tasks.delete(next[0]);
    run(next[1]);
    return true;
  };
  return {
    run,
    step,
    until(done, limit = 400) {
      for (let count = 0; count < limit && !done(); count += 1) {
        if (!step()) break;
      }
      if (!done()) throw new Error("The page ran out of tasks before the paint was done.");
    },
    pending: () => tasks.size,
    restore: () => {
      cancel.mockRestore();
      schedule.mockRestore();
    },
  };
}

/** Where a timed open's result is: the thread `thread-1` in the page's main content. */
const TIMED_RESULT = '#main-content [data-inbox-thread="thread-1"]';

/**
 * Timed Inbox opens of the thread `thread-1` on a shown page whose main content is `main`, under
 * a stand-in for Chromium's Element Timing observer that delivers only the entries `paint` gives,
 * so an open waits for its paint until then or until `restore`. `open` presses and watches the
 * result as the Inbox does, with the selected result's identifier prefix. Call `restore` in a
 * `finally`.
 */
export function timedInboxOpens(main: HTMLElement) {
  const rum = spyOnRum("changed");
  const timing = elementTimingObserver();
  const release = holdFirstScreenWithoutContent("inbox");
  timing.observe(location.pathname, observeBrowserTimings);
  startBrowserVisit(location.pathname, "/", "inbox", undefined);
  const stops: (() => void)[] = [];
  const painted = new WeakSet<Element>();
  return {
    open(prefix: string): void {
      const press = beginNamedPress("dispatch.inbox.open", {
        isTrusted: true,
        target: main,
        timeStamp: performance.now(),
        type: "click",
      });
      if (press?.name !== "dispatch.inbox.open") throw new Error("The open was not timed.");
      const stop = drawInboxOpenResult(
        press,
        TIMED_RESULT,
        () => true,
        () => false,
        prefix
      );
      if (stop === undefined) throw new Error("The open's result is not watched.");
      stops.push(stop);
    },
    /** Has Chromium paint, at `renderTime`, every element of the main content that carries an
     *  `elementtiming`, was not painted here before and `paints` takes. */
    paint(renderTime: number, paints: (element: Element) => boolean = () => true): void {
      const fresh = [...main.querySelectorAll("[elementtiming]")].filter(
        (element) => !painted.has(element) && paints(element)
      );
      for (const element of fresh) painted.add(element);
      timing.emit(fresh.map((element) => elementPaint(element, renderTime)));
    },
    /** The context of each open mark sent so far. */
    marks(): unknown[] {
      return rum.mark.mock.calls
        .filter(([name]) => name === "dispatch.inbox.open")
        .map(([, context]) => context);
    },
    restore(): void {
      for (const stop of stops) stop();
      release();
      identifyBrowserUser(undefined);
      timing.restore();
      rum.mockRestore();
    },
  };
}
