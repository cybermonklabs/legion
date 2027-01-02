import { afterEach, beforeEach, expect, test } from "bun:test";
import type { AgentStreamDiffFile } from "@legion/contracts/agent-stream-tools";
import { act, cleanup, render, screen } from "@testing-library/react";

import { FakeHighlightWorker } from "../../__tests__/fake-highlight-worker";
import { resetCodeHighlighting } from "../refs/code-highlighting";
import { CodeDiff } from "./assistant-ui/code-diff";

const pageWorker = globalThis.Worker;

beforeEach(() => {
  FakeHighlightWorker.created = [];
  globalThis.Worker = FakeHighlightWorker as unknown as typeof Worker;
  resetCodeHighlighting();
});

afterEach(() => {
  cleanup();
  resetCodeHighlighting();
  globalThis.Worker = pageWorker;
});

function readyWorker(): FakeHighlightWorker {
  const [worker] = FakeHighlightWorker.created;
  if (worker === undefined) throw new Error("the diff asked for no colours");
  act(() => worker.reply({ ready: true }));
  return worker;
}

test.each([
  ["web/Row.tsx", "javascript"],
  ["web/Row.jsx", "javascript"],
  ["scripts/build.mjs", "javascript"],
  ["scripts/build.cjs", "javascript"],
  ["web/worker.mts", "typescript"],
  ["web/worker.cts", "typescript"],
  ["web/worker.ts", "typescript"],
  ["include/list.h", "c"],
  ["include/list.hh", "cpp"],
  ["include/list.hpp", "cpp"],
  ["src/list.cc", "cpp"],
  ["src/list.cxx", "cpp"],
  ["theories/Lists.v", "coq"],
  ["docs/README.MD", "markdown"],
])("a diff of %s is coloured as %s", (path, language) => {
  const file: AgentStreamDiffFile = {
    hunks: [{ lines: [{ kind: "added", text: "one two" }], newStart: 1, oldStart: 1 }],
    path,
  };
  render(<CodeDiff file={file} />);
  const worker = readyWorker();
  expect(worker.sent.map((request) => [request.language, request.text])).toEqual([
    [language, "one two"],
  ]);
  const [request] = worker.sent;
  if (request === undefined) throw new Error("no request");
  act(() =>
    worker.reply({
      id: request.id,
      tokens: [{ from: 0, to: 3, style: "--code-light:#123456;--code-dark:#abcdef" }],
    })
  );
  const line = screen.getByTestId("agent-diff-line");
  expect([...line.querySelectorAll(".proof-code-token")].map((token) => token.textContent)).toEqual(
    ["one"]
  );
});

test("a diff of a file with no known language asks for no colours", () => {
  for (const path of ["Makefile", ".gitignore", "data.unknown"]) {
    render(
      <CodeDiff
        file={{
          hunks: [{ lines: [{ kind: "added", text: "x" }], newStart: 1, oldStart: 1 }],
          path,
        }}
      />
    );
  }
  expect(FakeHighlightWorker.created).toEqual([]);
});

const EDITED: AgentStreamDiffFile = {
  hunks: [
    {
      lines: [
        { kind: "context", text: "const a = 1;" },
        { kind: "removed", text: "/* the old" },
        { kind: "removed", text: "   note, left open" },
        { kind: "added", text: "const b = 3;" },
        { kind: "context", text: "use(a, b);" },
      ],
      newStart: 10,
      oldStart: 10,
    },
  ],
  path: "src/values.ts",
};

function spoken(node: Node): string {
  if (node instanceof Element && node.getAttribute("aria-hidden") === "true") return "";
  if (node.nodeType === Node.TEXT_NODE) return node.textContent ?? "";
  return [...node.childNodes].map(spoken).join("");
}

test("a screen reader hears whether each changed line was added or removed, and the copied code holds no such word", () => {
  render(<CodeDiff file={EDITED} />);
  const lines = screen.getAllByTestId("agent-diff-line");
  expect(lines.map(spoken)).toEqual([
    "10const a = 1;",
    "removed: 11/* the old",
    "removed: 12   note, left open",
    "added: 11const b = 3;",
    "12use(a, b);",
  ]);
  for (const word of lines.flatMap((line) => [...line.querySelectorAll(".sr-only")])) {
    expect(word.closest(".select-none")).not.toBeNull();
  }
});

test("the lines of a hunk take their colours from the changed file's text, so a comment left open in removed lines colours none of them", () => {
  render(<CodeDiff file={EDITED} />);
  const worker = readyWorker();
  const now = "const a = 1;\nconst b = 3;\nuse(a, b);";
  expect(worker.sent.map((request) => request.text)).toEqual([now]);
  const [request] = worker.sent;
  if (request === undefined) throw new Error("no request");
  act(() =>
    worker.reply({
      id: request.id,
      tokens: ["const a", "const b", "use"].map((word) => ({
        from: now.indexOf(word),
        to: now.indexOf(word) + word.length,
        style: "--code-light:#123;--code-dark:#abc",
      })),
    })
  );
  expect(
    screen
      .getAllByTestId("agent-diff-line")
      .map((line) =>
        [...line.querySelectorAll(".proof-code-token")].map((token) => token.textContent)
      )
  ).toEqual([["const a"], [], [], ["const b"], ["use"]]);
});

test("a hunk that only removes lines asks for no colours", () => {
  render(
    <CodeDiff
      file={{
        hunks: [{ lines: [{ kind: "removed", text: "x" }], newStart: 1, oldStart: 1 }],
        path: "src/values.ts",
      }}
    />
  );
  expect(FakeHighlightWorker.created).toEqual([]);
});
