import { afterEach, beforeEach, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import type { AgentStreamDiffFile } from "@legion/contracts";
import { act, cleanup, render, screen } from "@testing-library/react";

import { resetCodeHighlighting } from "../../refs/code-highlighting";
import type {
  HighlightReply,
  HighlightRequest,
  HighlightToken,
} from "../../refs/code-highlighting.worker";
import { CodeDiff } from "./code-diff";

const STYLESHEET = readFileSync(new URL("../../../styles.css", import.meta.url), "utf8");

/** A highlighter worker whose ready handshake and answers the row gives itself. */
class FakeWorker {
  static created: FakeWorker[] = [];
  sent: HighlightRequest[] = [];
  private listeners: Record<string, ((event: unknown) => void)[]> = { error: [], message: [] };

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
    for (const listener of this.listeners.message ?? []) listener({ data: reply });
  }

  terminate(): void {}
}

const pageWorker = globalThis.Worker;
beforeEach(() => {
  FakeWorker.created = [];
  globalThis.Worker = FakeWorker as unknown as typeof Worker;
  resetCodeHighlighting();
});
afterEach(() => {
  cleanup();
  resetCodeHighlighting();
  globalThis.Worker = pageWorker;
});

const FILE: AgentStreamDiffFile = {
  hunks: [
    {
      lines: [
        { kind: "context", text: "const a = 1;" },
        { kind: "removed", text: "const total = sum(a);" },
        { kind: "added", text: "const total = add(a);" },
      ],
      newStart: 4,
      oldStart: 4,
    },
  ],
  path: "src/total.ts",
};

/** A token of `from` to `to` in the colours `#111111` and `#eeeeee`, its `style` written with a
 *  space after each colon, as a style sheet may write it. */
function coloured(from: number, to: number): HighlightToken {
  return {
    dark: "#eeeeee",
    from,
    light: "#111111",
    style: "--code-light: #111111; --code-dark: #eeeeee",
    to,
  };
}

/** Every request the diff sent the highlighter, each answered with `tokens` of it: the page's
 *  worker is sent its next request once it has answered the one before. */
function highlighted(tokens: (request: HighlightRequest) => HighlightToken[]): HighlightRequest[] {
  const [worker] = FakeWorker.created;
  if (worker === undefined) throw new Error("the diff asked no highlighter");
  act(() => worker.reply({ ready: true }));
  for (let index = 0; index < worker.sent.length; index += 1) {
    const request = worker.sent[index];
    if (request === undefined) continue;
    act(() => worker.reply({ id: request.id, tokens: tokens(request) }));
  }
  return worker.sent;
}

test("an edit's diff draws each line in the colours the app's highlighter gives its file's language", () => {
  render(<CodeDiff file={FILE} />);
  // `const` at the start of each side's two lines.
  const sent = highlighted(() => [0, 13].map((from) => coloured(from, from + 5)));
  expect(sent.map((request) => [request.language, request.text])).toEqual([
    ["typescript", "const a = 1;\nconst total = sum(a);"],
    ["typescript", "const a = 1;\nconst total = add(a);"],
  ]);
  const runs = [
    ...screen.getByTestId("agent-diff").querySelectorAll<HTMLElement>(".proof-code-token"),
  ];
  expect(runs.map((run) => run.textContent)).toEqual(["const", "const", "const"]);
  expect(runs[0]?.style.getPropertyValue("--code-light")).toBe("#111111");
  expect(runs[0]?.style.getPropertyValue("--code-dark")).toBe("#eeeeee");
  const [first] = runs;
  if (first === undefined) throw new Error("the diff drew no coloured token");
  const testWindow = window as unknown as {
    happyDOM: { settings: { device: { prefersColorScheme: string } } };
  };
  const { device } = testWindow.happyDOM.settings;
  const scheme = device.prefersColorScheme;
  const stylesheet = document.createElement("style");
  stylesheet.textContent = STYLESHEET;
  try {
    // The app's stylesheet draws a highlighted token in its colour for the reader's scheme.
    for (const [reader, colour] of [
      ["light", "#111111"],
      ["dark", "#eeeeee"],
    ] as const) {
      device.prefersColorScheme = reader;
      // happy-dom keeps an element's computed style until the document changes, which a change
      // of scheme is not, so the sheet goes in after it.
      document.head.append(stylesheet);
      expect(getComputedStyle(first).color).toBe(colour);
      stylesheet.remove();
    }
  } finally {
    device.prefersColorScheme = scheme;
    stylesheet.remove();
  }
});

test("a removed line and the added line paired with it mark the words each holds that the other does not", () => {
  render(<CodeDiff file={FILE} />);
  const lines = [...screen.getByTestId("agent-diff").querySelectorAll<HTMLElement>("[data-kind]")];
  const changed = (kind: string) =>
    lines
      .filter((line) => line.dataset.kind === kind)
      .flatMap((line) =>
        [...line.querySelectorAll("[data-changed]")].map((run) => run.textContent)
      );
  expect(changed("context")).toEqual([]);
  expect(changed("removed")).toEqual(["sum"]);
  expect(changed("added")).toEqual(["add"]);
});

test.each([
  ["web/App.tsx", "typescript"],
  ["web/App.jsx", "javascript"],
  ["bin/run.mjs", "javascript"],
  ["bin/run.cjs", "javascript"],
  ["include/list.h", "c"],
  ["include/list.hpp", "cpp"],
  ["src/list.cc", "cpp"],
  ["theories/Lists.v", "coq"],
] as const)("a diff of %s asks the highlighter for %s", (path, language) => {
  render(<CodeDiff file={{ ...FILE, path }} />);
  expect(highlighted(() => []).map((request) => request.language)).toEqual([language, language]);
});

test("a comment a removed line opens colours no added line after it", () => {
  render(
    <CodeDiff
      file={{
        hunks: [
          {
            lines: [
              { kind: "context", text: "let a = 1;" },
              { kind: "removed", text: "let b = 2; /* old" },
              { kind: "added", text: "let b = 3;" },
            ],
            newStart: 1,
            oldStart: 1,
          },
        ],
        path: "src/b.ts",
      }}
    />
  );
  // A highlighter colours a block comment left open to the end of the text it reads.
  highlighted((request) => {
    const open = request.text.indexOf("/*");
    return open === -1 ? [] : [coloured(open, request.text.length)];
  });
  const runs = (kind: string) =>
    [
      ...screen
        .getByTestId("agent-diff")
        .querySelectorAll(`[data-kind="${kind}"] .proof-code-token`),
    ].map((run) => run.textContent);
  expect(runs("removed")).toEqual(["/* old"]);
  expect(runs("added")).toEqual([]);
});

test("a comment a hunk opens and leaves open colours no line of the next hunk", () => {
  render(
    <CodeDiff
      file={{
        hunks: [
          {
            lines: [
              { kind: "context", text: "let a = 1; /* open" },
              { kind: "added", text: "let b = 2;" },
            ],
            newStart: 1,
            oldStart: 1,
          },
          {
            lines: [
              { kind: "context", text: "let y = 8;" },
              { kind: "added", text: "let z = 9;" },
            ],
            newStart: 41,
            oldStart: 40,
          },
        ],
        path: "src/b.ts",
      }}
    />
  );
  // A highlighter colours a block comment left open to the end of the text it reads.
  highlighted((request) => {
    const open = request.text.indexOf("/*");
    return open === -1 ? [] : [coloured(open, request.text.length)];
  });
  const [first, second] = [
    ...screen.getByTestId("agent-diff").querySelectorAll('[data-kind="context"]'),
  ].map((line) => [...line.querySelectorAll(".proof-code-token")].map((run) => run.textContent));
  expect(first).toEqual(["/* open"]);
  expect(second).toEqual([]);
});
