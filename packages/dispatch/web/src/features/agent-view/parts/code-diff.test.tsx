import { afterEach, beforeEach, expect, test } from "bun:test";
import type { AgentStreamDiffFile } from "@legion/contracts";
import { act, cleanup, render, screen } from "@testing-library/react";

import { resetCodeHighlighting } from "../../refs/code-highlighting";
import type { HighlightReply, HighlightRequest } from "../../refs/code-highlighting.worker";
import { CodeDiff } from "./code-diff";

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

test("an edit's diff draws each line in the colours the app's highlighter gives its file's language", () => {
  render(<CodeDiff file={FILE} />);
  const [worker] = FakeWorker.created;
  if (worker === undefined) throw new Error("the diff asked no highlighter");
  act(() => worker.reply({ ready: true }));
  const [request] = worker.sent;
  expect(request?.language).toBe("typescript");
  expect(request?.text).toBe("const a = 1;\nconst total = sum(a);\nconst total = add(a);");
  const keyword = "--code-light:#111111;--code-dark:#eeeeee";
  // `const` at the start of each of the three lines.
  act(() =>
    worker.reply({
      id: request?.id ?? 0,
      tokens: [0, 13, 35].map((from) => ({ from, style: keyword, to: from + 5 })),
    })
  );
  const coloured = [
    ...screen.getByTestId("agent-diff").querySelectorAll<HTMLElement>(".proof-code-token"),
  ];
  expect(coloured.map((run) => run.textContent)).toEqual(["const", "const", "const"]);
  expect(coloured[0]?.style.getPropertyValue("--code-light")).toBe("#111111");
  expect(coloured[0]?.style.getPropertyValue("--code-dark")).toBe("#eeeeee");
  // The stylesheet's rule for a highlighted token of inline code draws those colours.
  expect(coloured[0]?.classList.contains("proof-code-token")).toBe(true);
  expect(coloured[0]?.closest("code")?.getAttribute("data-language")).toBe("typescript");
  expect(coloured[0]?.closest(".dispatch-markdown")).not.toBeNull();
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
