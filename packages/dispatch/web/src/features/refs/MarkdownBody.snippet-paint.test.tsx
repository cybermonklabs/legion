import { afterEach, beforeAll, expect, spyOn, test } from "bun:test";
import type { GitHubSnippetRead } from "@legion/contracts";
import { act, waitFor } from "@testing-library/react";

import { displayTree } from "../../__tests__/display-trees";
import { renderWithQueries as render } from "../../__tests__/query-provider";
import { api } from "../../api/client";
import { inboxOpenPrefix } from "../../lib/inbox-open-end";
import { InboxOpenPaintScope } from "../../lib/inbox-open-paint";
import { invalidateGitHubSnippets } from "./github-snippets";
import { MarkdownBody } from "./MarkdownBody";
import { warmMarkdownRenderer } from "./markdown-engine";
import { watchPaint } from "./painted-holders-fixture";
import { WHOLE_TEXT } from "./task-comments";

beforeAll(warmMarkdownRenderer);
// The page keeps each link's answer, so the next row's body would draw this one's at once.
afterEach(() => invalidateGitHubSnippets());

/** A body that is one GitHub line link alone in its paragraph, to two lines of a file the
 *  highlighter draws plain, so the row needs no worker. */
const LINKED = "[notes.txt](https://github.com/acme/widgets/blob/main/notes.txt#L1-L2)";

/** The route's answer for the lines `LINKED` names. */
function notes(): GitHubSnippetRead {
  return {
    metadata: { deadline: Date.now() + 86_400_000, repositoryId: "3130" },
    snippet: {
      commit: "c0ffee00c0ffee00c0ffee00c0ffee00c0ffee00",
      lines: ["one", "two"],
      path: "notes.txt",
    },
  };
}

const PREFIX = inboxOpenPrefix("0", "thread-1");

/** The figure of `container` once its snippet is drawn. */
function drawnFigure(container: HTMLElement): Promise<HTMLElement> {
  return waitFor(() => {
    const figure = container.querySelector<HTMLElement>("figure[data-github-snippet]");
    if (figure === null) throw new Error("The snippet is not drawn yet.");
    return figure;
  });
}

for (const { holder, markdown, name } of [
  { holder: "p", markdown: LINKED, name: "a link's paragraph" },
  { holder: "li", markdown: `- ${LINKED}`, name: "a link in a tight list item" },
] as const) {
  test(`a snippet drawn in place of ${name} after its body painted gives its header's groups and its lines the identifier of the element whose words they draw`, async () => {
    const answer = Promise.withResolvers<GitHubSnippetRead>();
    const route = spyOn(api, "getGitHubSnippet").mockReturnValue(answer.promise);
    const view = render(
      <InboxOpenPaintScope threadId="thread-1">
        <MarkdownBody markdown={markdown} taskComments={WHOLE_TEXT} />
      </InboxOpenPaintScope>
    );
    try {
      const body = view.container.querySelector<HTMLElement>(".dispatch-markdown") as HTMLElement;
      const identifier = body.querySelector(holder)?.getAttribute("elementtiming") ?? null;
      expect(identifier).toStartWith(PREFIX);
      const watch = watchPaint(body);
      await act(async () => answer.resolve(notes()));
      const figure = await drawnFigure(view.container);
      watch.taskEnded();
      const parts = [...figure.querySelectorAll("[data-snippet-part], pre")];
      expect(parts.map((part) => part.getAttribute("data-snippet-part") ?? part.nodeName)).toEqual([
        "file",
        "lines",
        "commit",
        "PRE",
      ]);
      expect(parts.map((part) => part.getAttribute("elementtiming"))).toEqual(
        parts.map(() => identifier)
      );
      expect(watch.retagged()).toEqual([]);
      watch.stop();
    } finally {
      view.unmount();
      route.mockRestore();
    }
  });
}

test("a snippet withdrawn puts back the paragraph it replaced, tagged as it was built", async () => {
  const route = spyOn(api, "getGitHubSnippet").mockResolvedValue(notes());
  const view = render(
    <InboxOpenPaintScope threadId="thread-1">
      <MarkdownBody markdown={LINKED} taskComments={WHOLE_TEXT} />
    </InboxOpenPaintScope>
  );
  try {
    const body = view.container.querySelector<HTMLElement>(".dispatch-markdown") as HTMLElement;
    const paragraph = body.querySelector("p");
    const identifier = paragraph?.getAttribute("elementtiming") ?? null;
    expect(identifier, "the paragraph's identifier as the painter built it").toStartWith(PREFIX);
    await drawnFigure(view.container);
    const watch = watchPaint(body);
    act(() => invalidateGitHubSnippets());
    watch.taskEnded();
    expect(body.querySelectorAll("figure[data-github-snippet]").length).toBe(0);
    expect(body.querySelector("p") === paragraph).toBe(true);
    expect(paragraph?.getAttribute("elementtiming") ?? null).toBe(identifier);
    expect(watch.retagged(), "writes of elementtiming to an element on the page").toEqual([]);
    watch.stop();
  } finally {
    view.unmount();
    route.mockRestore();
  }
});

test("a preserving repaint keeps a drawn snippet's figure while its answer stands, and a withdrawal still puts its paragraph back", async () => {
  const route = spyOn(api, "getGitHubSnippet").mockResolvedValue(notes());
  const markdown = `${LINKED}\n\nWords after it.`;
  const tree = displayTree(markdown);
  const draw = () => (
    <InboxOpenPaintScope threadId="thread-1">
      <MarkdownBody
        markdown={markdown}
        preservePaintedNodes
        taskComments={WHOLE_TEXT}
        tree={structuredClone(tree)}
      />
    </InboxOpenPaintScope>
  );
  const view = render(draw());
  try {
    const body = view.container.querySelector<HTMLElement>(".dispatch-markdown") as HTMLElement;
    const figure = await drawnFigure(view.container);
    view.rerender(draw());
    await act(async () => {});
    expect(body.querySelector("figure[data-github-snippet]") === figure).toBe(true);
    act(() => invalidateGitHubSnippets());
    expect(body.querySelectorAll("figure[data-github-snippet]").length).toBe(0);
    expect(body.querySelector("p")?.textContent).toBe("notes.txt");
  } finally {
    view.unmount();
    route.mockRestore();
  }
});
