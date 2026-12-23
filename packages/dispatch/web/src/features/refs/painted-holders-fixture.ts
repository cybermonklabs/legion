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

export const addOnAnswers = { colours: Promise.resolve(), drawings: Promise.resolve() };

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

export function demandsWords(holder: Element): boolean {
  return holder.localName === "img" || holdsOwnWords(holder);
}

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

export function paintedHolders(root: Element): Element[] {
  return [...root.querySelectorAll(INBOX_OPEN_PAINTED_HOLDERS)];
}

export function described(element: Node): string {
  const words = (element.textContent ?? "").trim().slice(0, 40);
  return `${element.nodeName}${words === "" ? "" : ` "${words}"`}`;
}

export interface PaintWatch {
  readonly taskEnded: () => void;
  readonly retagged: () => readonly string[];
  readonly partial: () => readonly string[];
  readonly stop: () => void;
}

export interface MutationRecorder {
  readonly take: () => MutationRecord[];
  readonly stop: () => void;
}

export function recordMutations(root: Node, options: MutationObserverInit): MutationRecorder {
  const delivered: MutationRecord[] = [];
  const observer = new MutationObserver((records) => delivered.push(...records));
  observer.observe(root, options);
  return {
    stop: () => observer.disconnect(),
    take: () => [...delivered.splice(0), ...observer.takeRecords()],
  };
}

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

export interface PageTasks {
  readonly run: (task: () => void) => void;
  readonly step: () => boolean;
  readonly until: (done: () => boolean, limit?: number) => void;
  readonly pending: () => number;
  readonly restore: () => void;
}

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

const TIMED_RESULT = '#main-content [data-inbox-thread="thread-1"]';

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
    paint(renderTime: number, paints: (element: Element) => boolean = () => true): void {
      const fresh = [...main.querySelectorAll("[elementtiming]")].filter(
        (element) => !painted.has(element) && paints(element)
      );
      for (const element of fresh) painted.add(element);
      timing.emit(fresh.map((element) => elementPaint(element, renderTime)));
    },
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
