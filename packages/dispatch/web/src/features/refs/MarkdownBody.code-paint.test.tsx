import { afterEach, beforeAll, beforeEach, expect, test } from "bun:test";
import { act, waitFor } from "@testing-library/react";

import { renderWithQueries as render } from "../../__tests__/query-provider";
import { layOut, onTimedInboxPage } from "../../__tests__/timed-inbox-open";
import {
  claimInboxOpenRenewal,
  InboxOpenPaintScope,
  renewInboxOpenBodies,
} from "../../lib/inbox-open-paint";
import { resetCodeHighlighting } from "./code-highlighting";
import type { HighlightReply, HighlightRequest } from "./code-highlighting.worker";
import { MarkdownBody } from "./MarkdownBody";
import { warmMarkdownRenderer } from "./markdown-engine";
import { WHOLE_TEXT } from "./task-comments";

/** What the worker's colours wait for: a row that renews a block before they come holds them. */
let coloursHeld: Promise<void> = Promise.resolve();

/** A highlighter worker that colours each block whole once `coloursHeld` lets it, at once unless a
 *  row holds them, so a block's coloured clone replaces it while the open that renewed it waits. */
class ColouringWorker {
  private listeners: ((event: { data: HighlightReply }) => void)[] = [];

  constructor() {
    queueMicrotask(() => this.send({ ready: true }));
  }

  addEventListener(type: string, listener: (event: { data: HighlightReply }) => void): void {
    if (type === "message") this.listeners.push(listener);
  }

  postMessage({ id, text }: HighlightRequest): void {
    void coloursHeld.then(() =>
      this.send({
        id,
        tokens: [{ from: 0, style: "--code-light:#123456;--code-dark:#abcdef", to: text.length }],
      })
    );
  }

  terminate(): void {}

  private send(reply: HighlightReply): void {
    for (const listener of this.listeners) listener({ data: reply });
  }
}

const CODE = "```js\nconst answer = 42;\n```";
const pageWorker = globalThis.Worker;
beforeAll(warmMarkdownRenderer);
beforeEach(() => {
  globalThis.Worker = ColouringWorker as unknown as typeof Worker;
  coloursHeld = Promise.resolve();
  resetCodeHighlighting();
});
afterEach(() => {
  resetCodeHighlighting();
  globalThis.Worker = pageWorker;
});

const body = (threadId: string | undefined) => (
  <InboxOpenPaintScope threadId={threadId}>
    <MarkdownBody taskComments={WHOLE_TEXT} markdown={CODE} />
  </InboxOpenPaintScope>
);

/** The coloured block, once it carries the open's tag: the target the open's paint is of. */
function colouredTarget(container: HTMLElement): Promise<HTMLElement> {
  return waitFor(() => {
    const coloured = container.querySelector<HTMLElement>(
      'pre[elementtiming^="inbox-open:thread-1:"]'
    );
    if (coloured?.querySelector(".proof-code-token") == null) {
      throw new Error("No coloured code block carries the open's tag yet.");
    }
    return coloured;
  });
}

test("a code block coloured while an open waits keeps the open's tag, and gives it back when the open ends", async () => {
  const release = claimInboxOpenRenewal();
  let released = false;
  const view = render(body("thread-1"));
  try {
    const coloured = await colouredTarget(view.container);
    expect(coloured.isConnected).toBe(true);
    release();
    released = true;
    expect(view.container.querySelector("[elementtiming]")).toBeNull();
  } finally {
    if (!released) release();
    view.unmount();
  }
});

test("a coloured code block leaving the selection drops its open's tag while another open waits", async () => {
  const release = claimInboxOpenRenewal();
  const next = claimInboxOpenRenewal();
  const view = render(body("thread-1"));
  try {
    const coloured = await colouredTarget(view.container);
    view.rerender(body(undefined));
    expect(coloured.isConnected).toBe(true);
    expect(view.container.querySelector("[elementtiming]")).toBeNull();
  } finally {
    release();
    next();
    view.unmount();
  }
});

test("an Inbox open whose code block a renewal moves before its colours come ends at the paint of the coloured block", async () => {
  const colours = Promise.withResolvers<void>();
  coloursHeld = colours.promise;
  const restore = layOut((element) =>
    element.closest(".dispatch-markdown") === null ? undefined : [0, 40]
  );
  try {
    await onTimedInboxPage([CODE], async ({ main, open, paint, screen, show, targets }) => {
      open();
      show(true);
      await act(async () => {});
      const [completed] = targets();
      // A readiness change renews the body, and moves the block's code, while its colours are out.
      await act(async () => renewInboxOpenBodies([...main.querySelectorAll(".dispatch-markdown")]));
      const [moved] = targets();
      expect([moved === completed, moved?.nodeName]).toEqual([false, "PRE"]);
      await act(async () => colours.resolve());
      const drawn = targets();
      expect(
        drawn.map((target) => [
          target.parentElement?.matches(".dispatch-markdown"),
          target.querySelector(".proof-code-token") !== null,
        ])
      ).toEqual([[true, true]]);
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
