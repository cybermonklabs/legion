import { afterEach, beforeEach, expect, test } from "bun:test";
import type { AgentStreamDiffFile } from "@legion/contracts/agent-stream-tools";
import { act, cleanup, render, screen } from "@testing-library/react";

import { FakeHighlightWorker } from "../../../__tests__/fake-highlight-worker";
import { resetCodeHighlighting } from "../../refs/code-highlighting";
import { CodeDiff } from "./code-diff";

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
  ["web/Row.tsx", "tsx"],
  ["web/Row.jsx", "jsx"],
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
