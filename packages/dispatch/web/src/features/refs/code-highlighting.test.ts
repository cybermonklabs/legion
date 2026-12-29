import { afterEach, beforeEach, expect, test } from "bun:test";
import type { CodeToken } from "@legion/proof-editor";
import { quietConsoleError } from "../../__tests__/act-warnings";
import { jump, onFakeClock } from "../../__tests__/fake-clock";
import {
  drawCodeHighlights,
  requestCodeHighlighting,
  resetCodeHighlighting,
} from "./code-highlighting";
import type { HighlightReply, HighlightRequest } from "./code-highlighting.worker";
import { drawnSources } from "./drawn-sources";

class FakeWorker {
  static created: FakeWorker[] = [];
  sent: HighlightRequest[] = [];
  terminated = false;
  private listeners: Record<string, ((event: unknown) => void)[]> = { message: [], error: [] };

  constructor() {
    FakeWorker.created.push(this);
  }

  addEventListener(type: string, listener: (event: unknown) => void): void {
    this.listeners[type]?.push(listener);
  }

  postMessage(request: HighlightRequest): void {
    this.sent.push(request);
  }

  reply(reply: HighlightReply): void {
    if (this.terminated) return;
    for (const listener of this.listeners.message) listener({ data: reply });
  }

  fail(): void {
    for (const listener of this.listeners.error) listener(new Event("error"));
  }

  terminate(): void {
    this.terminated = true;
  }
}

const pageWorker = globalThis.Worker;
beforeEach(() => {
  FakeWorker.created = [];
  globalThis.Worker = FakeWorker as unknown as typeof Worker;
  resetCodeHighlighting();
});
afterEach(() => {
  resetCodeHighlighting();
  globalThis.Worker = pageWorker;
});

function body(...texts: string[]): HTMLElement {
  const root = document.createElement("div");
  for (const text of texts) {
    const pre = document.createElement("pre");
    pre.dataset.language = "js";
    const code = pre.appendChild(document.createElement("code"));
    code.textContent = text;
    root.append(pre);
  }
  return root;
}

function preview(...texts: string[]): HTMLElement {
  const root = document.createElement("div");
  for (const text of texts) {
    const code = root.appendChild(document.createElement("code"));
    code.dataset.language = "js";
    code.textContent = text;
  }
  return root;
}

const tokensFor = (text: string): CodeToken[] => [
  { from: 0, to: text.length, style: "--code-light:#123456;--code-dark:#abcdef" },
];
const colours = (root: HTMLElement) =>
  Array.from(root.querySelectorAll(".proof-code-token"), (span) => span.textContent);

function succeed(worker: FakeWorker, index: number): void {
  const request = worker.sent[index];
  if (request === undefined) throw new Error(`the worker received no request ${index}`);
  worker.reply({ id: request.id, tokens: tokensFor(request.text) });
}

test("failed reader blocks can retry while a success draws before a slow block finishes", () => {
  quietConsoleError();
  const root = body("failed", "good", "slow");
  let cancel = drawCodeHighlights(root);
  try {
    const worker = FakeWorker.created[0];
    expect(worker.sent).toEqual([]);
    expect(colours(root)).toEqual([]);
    worker.reply({ ready: true });
    worker.reply({ id: worker.sent[0].id, error: "grammar unavailable" });
    succeed(worker, 1);
    expect(colours(root)).toEqual(["good"]);
    expect(worker.sent.map((request) => request.text)).toEqual(["failed", "good", "slow"]);
    const good = root.children[1];

    cancel();
    cancel = drawCodeHighlights(root);
    succeed(worker, 2);
    succeed(worker, 3);
    expect(colours(root)).toEqual(["failed", "good", "slow"]);
    expect(root.children[1]).toBe(good);
  } finally {
    cancel();
  }
});

test.each([
  ["a kept", false],
  ["an abandoned", true],
] as const)(
  "an overdue highlight restores the grammar history of %s body",
  async (_body, abandoned) => {
    await onFakeClock(async () => {
      const warm = body("warmed");
      warm.querySelector("pre")?.setAttribute("data-language", "python");
      const stopWarm = drawCodeHighlights(warm);
      const root = body("stalled", "next");
      const cancel = drawCodeHighlights(root);
      try {
        const first = FakeWorker.created[0];
        first.reply({ ready: true });
        if (abandoned) stopWarm();
        succeed(first, 0);
        expect(colours(warm)).toEqual(abandoned ? [] : ["warmed"]);
        await jump(5900);
        expect(first.terminated).toBe(false);
        await jump(200);
        expect(first.terminated).toBe(true);
        expect(root.firstElementChild).toHaveTextContent("stalled");
        const replacement = FakeWorker.created[1];
        replacement.reply({ ready: true });
        expect(replacement.sent.map(({ text }) => text)).toEqual(["next"]);
        expect(replacement.sent[0]).toMatchObject({ priorLanguages: ["python"] });
        succeed(replacement, 0);
        expect(colours(root)).toEqual(["next"]);
      } finally {
        stopWarm();
        cancel();
      }
    });
  }
);

test("abandoned streaming bodies release every queued block and keep only the latest snapshot", async () => {
  const held = body("held");
  const stopHeld = drawCodeHighlights(held);
  const worker = FakeWorker.created[0];
  worker.reply({ ready: true });
  let root = body("old-a", "old-b");
  let cancel = drawCodeHighlights(root);
  try {
    for (let frame = 0; frame < 40; frame++) {
      cancel();
      root = body(`frame-${frame}-a`, `frame-${frame}-b`);
      cancel = drawCodeHighlights(root);
      await Promise.resolve();
    }
    expect(worker.sent.map((request) => request.text)).toEqual(["held"]);
    expect(worker.terminated).toBe(false);
    succeed(worker, 0);
    expect(worker.sent.map((request) => request.text)).toEqual(["held", "frame-39-a"]);
    succeed(worker, 1);
    succeed(worker, 2);
    expect(worker.sent.map((request) => request.text)).toEqual([
      "held",
      "frame-39-a",
      "frame-39-b",
    ]);
    expect(colours(root)).toEqual(["frame-39-a", "frame-39-b"]);
  } finally {
    cancel();
    stopHeld();
  }
});

test("matching aliases share jobs and successes, preserving authored search marks and text", () => {
  const root = body("const x = 1");
  const source = root.firstElementChild as HTMLElement;
  const code = source.firstElementChild as HTMLElement;
  code.innerHTML = 'const <mark data-search-highlight="">x =</mark> 1';
  const stop = drawCodeHighlights(root);
  let editorTokens: readonly CodeToken[] | undefined;
  const cancelEditor = requestCodeHighlighting("const x = 1", "JavaScript", (tokens) => {
    editorTokens = tokens;
  });
  try {
    const worker = FakeWorker.created[0];
    worker.reply({ ready: true });
    expect(worker.sent).toHaveLength(1);
    succeed(worker, 0);
    expect(editorTokens).toEqual(tokensFor("const x = 1"));
    expect(root.textContent).toBe("const x = 1");
    expect(root.querySelector("mark")?.textContent).toBe("x =");
    expect(root.querySelector("mark .proof-code-token")?.textContent).toBe("x =");
    expect(drawnSources.get(source.firstChild as Node)).toBe(code);
    const cached = body("const x = 1");
    const cancelCached = drawCodeHighlights(cached);
    expect(colours(cached)).toEqual(["const x = 1"]);
    expect(worker.sent).toHaveLength(1);
    expect(FakeWorker.created).toHaveLength(1);
    cancelCached();
  } finally {
    stop();
    cancelEditor();
  }
});

test("a worker crash leaves code readable and a later paint creates a replacement", () => {
  quietConsoleError();
  const root = body("retry");
  const stop = drawCodeHighlights(root);
  const first = FakeWorker.created[0];
  first.reply({ ready: true });
  first.fail();
  expect(root.textContent).toBe("retry");
  expect(colours(root)).toEqual([]);
  expect(first.terminated).toBe(true);
  stop();
  const cancelRetry = drawCodeHighlights(root);
  try {
    const replacement = FakeWorker.created[1];
    expect(replacement).toBeDefined();
    replacement.reply({ ready: true });
    succeed(replacement, 0);
    expect(colours(root)).toEqual(["retry"]);
  } finally {
    cancelRetry();
  }
});

test("unknown languages never create a worker and valid plain output is cached", () => {
  const root = body("plain");
  (root.firstElementChild as HTMLElement).dataset.language = "unknown";
  const cancelUnknown = drawCodeHighlights(root);
  expect(FakeWorker.created).toEqual([]);
  expect(root.textContent).toBe("plain");
  cancelUnknown();

  const cancel = requestCodeHighlighting("plain", "js", () => {});
  const worker = FakeWorker.created[0];
  worker.reply({ ready: true });
  worker.reply({ id: worker.sent[0].id, tokens: [] });
  let answer: readonly CodeToken[] | undefined;
  const cancelCached = requestCodeHighlighting("plain", "js", (tokens) => {
    answer = tokens;
  });
  expect(answer).toEqual([]);
  expect(worker.sent).toHaveLength(1);
  cancel();
  cancelCached();
});

test("outside an Inbox scope, a coloured code block keeps its caller's elementtiming on its block alone", () => {
  const root = body("const x = 1");
  root.firstElementChild?.setAttribute("elementtiming", "agent-live-content");
  const cancel = drawCodeHighlights(root);
  try {
    const worker = FakeWorker.created[0];
    worker.reply({ ready: true });
    succeed(worker, 0);
    expect(root.innerHTML).toBe(
      `<pre data-language="js" elementtiming="agent-live-content"><code>` +
        `<span class="proof-code-token" style="--code-light: #123456; --code-dark: #abcdef;">const x = 1</span>` +
        `</code></pre>`
    );
  } finally {
    cancel();
  }
});

test("a focused code block stays the element the reader is on once its colours arrive", () => {
  const root = body("focused");
  const source = root.firstElementChild as HTMLElement;
  source.tabIndex = 0;
  document.body.append(root);
  const cancel = drawCodeHighlights(root);
  try {
    source.focus();
    expect(document.activeElement).toBe(source);
    const worker = FakeWorker.created[0];
    worker.reply({ ready: true });
    succeed(worker, 0);
    expect(root.firstElementChild).toBe(source);
    expect(document.activeElement).toBe(source);
    expect(colours(source)).toEqual(["focused"]);
  } finally {
    cancel();
    root.remove();
  }
});

test("a focused compact-preview code keeps the focus once its colours arrive", () => {
  const root = preview("focused");
  const source = root.firstElementChild as HTMLElement;
  source.tabIndex = 0;
  document.body.append(root);
  const cancel = drawCodeHighlights(root);
  try {
    source.focus();
    expect(document.activeElement).toBe(source);
    const worker = FakeWorker.created[0];
    worker.reply({ ready: true });
    succeed(worker, 0);
    const focused = document.activeElement as HTMLElement;
    expect(focused).not.toBe(source);
    expect(focused.tagName).toBe("CODE");
    expect(root.contains(focused)).toBe(true);
    expect(colours(focused)).toEqual(["focused"]);
  } finally {
    cancel();
    root.remove();
  }
});

test("colouring a code block leaves the focus on a control outside it", () => {
  const root = body("beside");
  const source = root.firstElementChild as HTMLElement;
  source.tabIndex = 0;
  const button = root.appendChild(document.createElement("button"));
  document.body.append(root);
  const cancel = drawCodeHighlights(root);
  try {
    button.focus();
    expect(document.activeElement).toBe(button);
    const worker = FakeWorker.created[0];
    worker.reply({ ready: true });
    succeed(worker, 0);
    expect(root.firstElementChild).toBe(source);
    expect(colours(root)).toEqual(["beside"]);
    expect(document.activeElement).toBe(button);
  } finally {
    cancel();
    root.remove();
  }
});

test("a selection from a paragraph into a code block keeps both its ends as the colours arrive", () => {
  const root = body("const x = 1");
  const source = root.firstElementChild as HTMLElement;
  const paragraph = root.insertBefore(document.createElement("p"), source);
  paragraph.textContent = "Read this";
  const said = paragraph.firstChild as Text;
  const code = source.firstElementChild?.firstChild as Text;
  document.body.append(root);
  const selection = document.getSelection() as Selection;
  const cancel = drawCodeHighlights(root);
  try {
    selection.setBaseAndExtent(said, 5, code, 5);
    const selected = selection.toString();
    expect(selected).toBe("thisconst");
    const worker = FakeWorker.created[0];
    worker.reply({ ready: true });
    succeed(worker, 0);
    expect(root.lastElementChild).toBe(source);
    expect(colours(root)).toEqual(["const x = 1"]);
    expect(selection.anchorNode).toBe(said);
    expect(selection.anchorOffset).toBe(5);
    expect(source.contains(selection.focusNode)).toBe(true);
    expect(selection.toString()).toBe(selected);
  } finally {
    selection.removeAllRanges();
    cancel();
    root.remove();
  }
});

test("a scrolled code block stays the box the reader scrolls, with its sideways scroll, once its colours arrive", () => {
  const root = body("const wide = 1");
  const source = root.firstElementChild as HTMLElement;
  document.body.append(root);
  const cancel = drawCodeHighlights(root);
  try {
    source.scrollLeft = 40;
    expect(source.scrollLeft).toBe(40);
    const worker = FakeWorker.created[0];
    worker.reply({ ready: true });
    succeed(worker, 0);
    expect(root.firstElementChild).toBe(source);
    expect(colours(source)).toEqual(["const wide = 1"]);
    expect(source.scrollLeft).toBe(40);
  } finally {
    cancel();
    root.remove();
  }
});
