import { afterEach, beforeAll, beforeEach, expect, test } from "bun:test";
import { act, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";

import { displayTree } from "../../__tests__/display-trees";
import { renderWithQueries as render } from "../../__tests__/query-provider";
import { inboxOpenPrefix } from "../../lib/inbox-open-end";
import { InboxOpenGenerationContext, InboxOpenPaintScope } from "../../lib/inbox-open-paint";
import { MarkdownBody } from "./MarkdownBody";
import { warmMarkdownRenderer } from "./markdown-engine";
import { resetMermaidDiagrams } from "./mermaid-diagrams";
import { AddOnWorker, addOnAnswers, described, shownDemands } from "./painted-holders-fixture";
import { WHOLE_TEXT } from "./task-comments";

const pageWorker = globalThis.Worker;
beforeAll(warmMarkdownRenderer);
beforeEach(() => {
  globalThis.Worker = AddOnWorker as unknown as typeof Worker;
  addOnAnswers.drawings = Promise.resolve();
  resetMermaidDiagrams();
});
afterEach(() => {
  resetMermaidDiagrams();
  globalThis.Worker = pageWorker;
});

/** A body that is one diagram and nothing else, which happy-dom can draw without a layout. */
const DIAGRAM = "```mermaid\nsequenceDiagram\n  Alice->>Bob: Hi\n```";
/** A body that is one diagram the renderer refuses, which shows its source open. */
const REFUSED = "```mermaid\nthis is not a diagram\n```";

function Selected({ children, generation }: { children: ReactNode; generation: string }) {
  return (
    <InboxOpenGenerationContext value={generation}>
      <InboxOpenPaintScope threadId="thread-1">{children}</InboxOpenPaintScope>
    </InboxOpenGenerationContext>
  );
}

/** What a reader is shown of `body` that the open demands an entry of, each with its tag. */
function shownTags(body: Element): [string, string | null][] {
  return shownDemands(body).map((element) => [
    described(element),
    element.getAttribute("elementtiming"),
  ]);
}

test("a body holding only a Mermaid diagram has its source tagged until the diagram draws, and then the summary that replaces it carries its tag", async () => {
  const drawings = Promise.withResolvers<void>();
  addOnAnswers.drawings = drawings.promise;
  const tree = displayTree(DIAGRAM);
  const view = render(
    <Selected generation="1">
      <MarkdownBody markdown={DIAGRAM} taskComments={WHOLE_TEXT} tree={tree} />
    </Selected>
  );
  try {
    const body = view.container.querySelector(".dispatch-markdown") as HTMLElement;
    const source = body.querySelector("pre");
    const identifier = source?.getAttribute("elementtiming");
    expect(identifier).toStartWith(inboxOpenPrefix("1", "thread-1"));
    expect(shownTags(body)).toEqual([[described(source as Element), identifier as string]]);
    await act(async () => drawings.resolve());
    const figure = await waitFor(() => {
      const drawn = body.querySelector("figure.dispatch-mermaid");
      if (drawn === null) throw new Error("The diagram is not drawn yet.");
      return drawn;
    });
    expect(figure.querySelector("details")?.open).toBe(false);
    // What the reader sees of the body is the diagram and its disclosure's summary.
    expect(shownTags(body)).toEqual([['SUMMARY "Mermaid source"', identifier as string]]);
    expect(figure.querySelector("details > pre") === source).toBe(true);
    expect(source?.getAttribute("elementtiming")).toBe(identifier as string);
  } finally {
    view.unmount();
  }
});

test("a body whose diagram's source is shown open carries its tag on every holder it shows", async () => {
  const tree = displayTree(REFUSED);
  const view = render(
    <Selected generation="1">
      <MarkdownBody markdown={REFUSED} taskComments={WHOLE_TEXT} tree={tree} />
    </Selected>
  );
  try {
    const body = view.container.querySelector(".dispatch-markdown") as HTMLElement;
    const identifier = body.querySelector("pre")?.getAttribute("elementtiming");
    expect(identifier).toStartWith(inboxOpenPrefix("1", "thread-1"));
    const figure = await waitFor(() => {
      const drawn = body.querySelector("figure.dispatch-mermaid");
      if (drawn === null) throw new Error("The refusal is not drawn yet.");
      return drawn;
    });
    expect(figure.querySelector("details")?.open).toBe(true);
    const shown = shownTags(body);
    expect(shown.map(([holder]) => holder.split(" ")[0])).toEqual(["P", "SUMMARY", "PRE"]);
    expect(shown.filter(([, tag]) => tag !== identifier)).toEqual([]);
  } finally {
    view.unmount();
  }
});

test("a result selected again shows a diagram its reader opened open again, every holder it shows tagged anew", async () => {
  const tree = displayTree(DIAGRAM);
  const draw = (generation: string) => (
    <Selected generation={generation}>
      <MarkdownBody markdown={DIAGRAM} taskComments={WHOLE_TEXT} tree={tree} />
    </Selected>
  );
  const view = render(draw("1"));
  try {
    const body = view.container.querySelector(".dispatch-markdown") as HTMLElement;
    const summary = await waitFor(() => {
      const drawn = body.querySelector("summary");
      if (drawn === null) throw new Error("The diagram is not drawn yet.");
      return drawn;
    });
    await userEvent.setup().click(summary);
    view.rerender(draw("2"));
    const prefix = inboxOpenPrefix("2", "thread-1");
    await waitFor(() =>
      expect(body.querySelector("summary")?.getAttribute("elementtiming")).toStartWith(prefix)
    );
    await waitFor(() => expect(body).not.toHaveAttribute("data-markdown-pending"));
    expect(body.querySelector("details")?.open).toBe(true);
    const shown = shownTags(body);
    expect(shown.map(([holder]) => holder.split(" ")[0])).toEqual(["SUMMARY", "PRE"]);
    expect(shown.filter(([, tag]) => !tag?.startsWith(prefix))).toEqual([]);
  } finally {
    view.unmount();
  }
});
