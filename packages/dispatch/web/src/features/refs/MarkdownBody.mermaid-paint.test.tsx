import { afterEach, beforeAll, beforeEach, expect, test } from "bun:test";
import { act } from "@testing-library/react";

import { layOut, onTimedInboxPage } from "../../__tests__/timed-inbox-open";
import { renewInboxOpenBodies } from "../../lib/inbox-open-paint";
import { warmMarkdownRenderer } from "./markdown-engine";
import { resetMermaidDiagrams } from "./mermaid-diagrams";
import {
  answerMermaidRequest,
  type MermaidReply,
  type MermaidRequest,
} from "./mermaid-render.worker";

/** What the worker's drawings wait for: a row that renews a body before they come holds them. */
let drawingsHeld: Promise<void> = Promise.resolve();

/** A diagram worker that answers each source with the worker module's own drawing, on the test's
 *  thread, once `drawingsHeld` lets it. */
class DrawingWorker {
  private listeners: ((event: { data: MermaidReply }) => void)[] = [];

  constructor() {
    queueMicrotask(() => this.send({ ready: true }));
  }

  addEventListener(type: string, listener: (event: { data: MermaidReply }) => void): void {
    if (type === "message") this.listeners.push(listener);
  }

  postMessage(request: MermaidRequest): void {
    void drawingsHeld.then(() => this.send(answerMermaidRequest(request)));
  }

  terminate(): void {}

  private send(reply: MermaidReply): void {
    for (const listener of this.listeners) listener({ data: reply });
  }
}

/** A body whose first words are a diagram's source, which happy-dom can draw without a layout. */
const DIAGRAM = "```mermaid\nsequenceDiagram\n  Alice->>Bob: Hi\n```\n\nAfter the diagram.";
const pageWorker = globalThis.Worker;
beforeAll(warmMarkdownRenderer);
beforeEach(() => {
  globalThis.Worker = DrawingWorker as unknown as typeof Worker;
  drawingsHeld = Promise.resolve();
  resetMermaidDiagrams();
});
afterEach(() => {
  resetMermaidDiagrams();
  globalThis.Worker = pageWorker;
});

test("an Inbox open whose diagram source a renewal moves before it is drawn draws the diagram in its place, and ends at the paint of the words no diagram hides", async () => {
  const drawings = Promise.withResolvers<void>();
  drawingsHeld = drawings.promise;
  const restore = layOut((element) =>
    element.closest(".dispatch-markdown") === null ? undefined : [0, 40]
  );
  try {
    await onTimedInboxPage([DIAGRAM], async ({ main, open, paint, screen, show, targets }) => {
      open();
      show(true);
      await act(async () => {});
      const [completed] = targets();
      // A readiness change renews the body, and moves the source's code, while it is drawn.
      await act(async () => renewInboxOpenBodies([...main.querySelectorAll(".dispatch-markdown")]));
      const [moved] = targets();
      if (moved === undefined) throw new Error("The body has no target");
      expect([moved === completed, moved.nodeName]).toEqual([false, "PRE"]);
      const place = moved.parentElement;
      await act(async () => drawings.resolve());
      const figure = main.querySelector("figure.dispatch-mermaid");
      expect([figure?.parentElement === place, figure?.contains(moved)]).toEqual([true, true]);
      // No renewal times a diagram, so the words after it carry the open's tag.
      const drawn = targets();
      expect(drawn.map((target) => [target.nodeName, target.textContent])).toEqual([
        ["P", "After the diagram."],
      ]);
      paint(drawn, 140);
      expect(screen.mark).toHaveBeenCalledWith(
        "dispatch.inbox.open",
        expect.objectContaining({ duration_ms: 40, render_source: "element" })
      );
    });
  } finally {
    restore();
  }
});
