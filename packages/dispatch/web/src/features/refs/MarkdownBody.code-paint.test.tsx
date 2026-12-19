import { afterEach, beforeAll, beforeEach, expect, test } from "bun:test";
import { act, waitFor } from "@testing-library/react";

import { renderWithQueries as render } from "../../__tests__/query-provider";
import { inboxOpenPrefix } from "../../lib/inbox-open-end";
import { InboxOpenPaintScope } from "../../lib/inbox-open-paint";
import { resetCodeHighlighting } from "./code-highlighting";
import { MarkdownBody } from "./MarkdownBody";
import { warmMarkdownRenderer } from "./markdown-engine";
import { AddOnWorker, addOnAnswers, watchPaint } from "./painted-holders-fixture";
import { WHOLE_TEXT } from "./task-comments";

const CODE = "```js\nconst answer = 42;\n```";
const pageWorker = globalThis.Worker;
beforeAll(warmMarkdownRenderer);
beforeEach(() => {
  globalThis.Worker = AddOnWorker as unknown as typeof Worker;
  addOnAnswers.colours = Promise.resolve();
  resetCodeHighlighting();
});
afterEach(() => {
  resetCodeHighlighting();
  globalThis.Worker = pageWorker;
});

/** The code block of `container` once its colours have come. */
function colouredBlock(container: HTMLElement): Promise<HTMLElement> {
  return waitFor(() => {
    const coloured = container.querySelector<HTMLElement>("pre");
    if (coloured?.querySelector(".proof-code-token") == null) {
      throw new Error("The code block is not coloured yet.");
    }
    return coloured;
  });
}

test("a code block coloured after its body painted keeps its tagged pre, so its first paint stands: only its code is replaced, and nothing is tagged again", async () => {
  const colours = Promise.withResolvers<void>();
  addOnAnswers.colours = colours.promise;
  const view = render(
    <InboxOpenPaintScope threadId="thread-1">
      <MarkdownBody markdown={CODE} taskComments={WHOLE_TEXT} />
    </InboxOpenPaintScope>
  );
  try {
    const body = view.container.querySelector<HTMLElement>(".dispatch-markdown") as HTMLElement;
    const plain = body.querySelector("pre");
    const identifier = plain?.getAttribute("elementtiming");
    const plainCode = plain?.querySelector("code");
    expect(identifier).toStartWith(inboxOpenPrefix("0", "thread-1"));
    const watch = watchPaint(body);
    await act(async () => colours.resolve());
    const coloured = await colouredBlock(view.container);
    watch.taskEnded();
    expect(coloured === plain, "the coloured block is the pre that painted").toBe(true);
    expect(coloured.getAttribute("elementtiming")).toBe(identifier as string);
    expect(coloured.querySelector("code") === plainCode, "the code the pre held").toBe(false);
    expect(watch.retagged()).toEqual([]);
    watch.stop();
  } finally {
    view.unmount();
  }
});

test("a code block whose colours the page holds is coloured in the paint that builds its body", async () => {
  const warm = render(<MarkdownBody markdown={CODE} taskComments={WHOLE_TEXT} />);
  await colouredBlock(warm.container);
  warm.unmount();
  const view = render(
    <InboxOpenPaintScope threadId="thread-1">
      <MarkdownBody markdown={CODE} taskComments={WHOLE_TEXT} />
    </InboxOpenPaintScope>
  );
  try {
    const coloured = view.container.querySelector("pre");
    expect(coloured?.querySelector(".proof-code-token")).not.toBeNull();
    expect(coloured?.getAttribute("elementtiming")).toStartWith(inboxOpenPrefix("0", "thread-1"));
  } finally {
    view.unmount();
  }
});

test("a code block outside an Inbox scope is coloured as it always was, untagged", async () => {
  const view = render(<MarkdownBody markdown={CODE} taskComments={WHOLE_TEXT} />);
  try {
    const coloured = await colouredBlock(view.container);
    expect(coloured.hasAttribute("elementtiming")).toBe(false);
  } finally {
    view.unmount();
  }
});
