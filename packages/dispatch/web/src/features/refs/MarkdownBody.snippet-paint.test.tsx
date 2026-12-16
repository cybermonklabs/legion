import { afterEach, beforeAll, expect, spyOn, test } from "bun:test";
import type { GitHubSnippetRead } from "@legion/contracts";
import { act } from "@testing-library/react";

import { displayTree } from "../../__tests__/display-trees";
import { elementPaint, mockFirstScreen } from "../../__tests__/first-screen-timing";
import { renderWithQueries as render } from "../../__tests__/query-provider";
import { api } from "../../api/client";
import {
  beginNamedPress,
  drawInboxOpenResult,
  holdFirstScreenWithoutContent,
  identifyBrowserUser,
  observeBrowserTimings,
  startBrowserVisit,
} from "../../lib/browser-timings";
import { InboxOpenPaintScope } from "../../lib/inbox-open-paint";
import { invalidateGitHubSnippets } from "./github-snippets";
import { MarkdownBody } from "./MarkdownBody";
import { warmMarkdownRenderer } from "./markdown-engine";
import { WHOLE_TEXT } from "./task-comments";

beforeAll(warmMarkdownRenderer);
// The page keeps each link's answer, so the next row's body would draw this one's at once.
afterEach(() => invalidateGitHubSnippets());

/** A body that is one GitHub line link alone in its paragraph, to two lines of a file the
 *  highlighter draws plain, so the row needs no worker. */
const LINKED = "[notes.txt](https://github.com/acme/widgets/blob/main/notes.txt#L1-L2)";

/** A timed Inbox open of a result whose one body is `LINKED`, under a stand-in for Chromium's
 *  paint observer, whose snippet the route answers once the open has tagged the link's paragraph
 *  and before anything has painted. `body` gets what carries the open's tag once the figure is
 *  drawn (`drawn`), and `paint`, which has Chromium paint those elements in view at 140 ms. */
async function withSnippetDrawn(
  body: (page: {
    readonly drawn: readonly HTMLElement[];
    readonly main: HTMLElement;
    readonly paint: () => void;
    readonly screen: ReturnType<typeof mockFirstScreen>;
  }) => void | Promise<void>
): Promise<void> {
  const main = document.createElement("main");
  main.id = "main-content";
  const screen = mockFirstScreen(main);
  const release = holdFirstScreenWithoutContent("inbox");
  const answer = Promise.withResolvers<GitHubSnippetRead>();
  const route = spyOn(api, "getGitHubSnippet").mockReturnValue(answer.promise);
  let unmount: (() => void) | undefined;
  try {
    screen.observe("/", observeBrowserTimings);
    startBrowserVisit("/", "/", "inbox", undefined);
    screen.now.mockReturnValue(100);
    const press = beginNamedPress("dispatch.inbox.open", {
      isTrusted: true,
      target: main,
      timeStamp: 100,
      type: "click",
    });
    if (press?.name !== "dispatch.inbox.open") throw new Error("The open was not timed");
    screen.now.mockReturnValue(110);
    // The result's watch claims renewal from here, so the body's completed text takes a tag.
    drawInboxOpenResult(
      press,
      '#inbox-pane [data-inbox-thread="thread-1"]',
      () => true,
      false,
      "thread-1"
    );
    ({ unmount } = render(
      <section id="inbox-pane">
        <div data-inbox-thread="thread-1">
          <InboxOpenPaintScope threadId="thread-1">
            <MarkdownBody markdown={LINKED} taskComments={WHOLE_TEXT} tree={displayTree(LINKED)} />
          </InboxOpenPaintScope>
        </div>
      </section>,
      { container: main }
    ));
    await act(async () => {});
    const targets = () => [
      ...main.querySelectorAll<HTMLElement>('[elementtiming^="inbox-open:thread-1:"]'),
    ];
    expect(targets().map((target) => target.textContent)).toEqual(["notes.txt"]);
    expect(route).toHaveBeenCalledTimes(1);

    screen.now.mockReturnValue(130);
    await act(async () =>
      answer.resolve({
        metadata: { deadline: Date.now() + 86_400_000, repositoryId: "3130" },
        snippet: {
          commit: "c0ffee00c0ffee00c0ffee00c0ffee00c0ffee00",
          lines: ["one", "two"],
          path: "notes.txt",
        },
      })
    );
    const drawn = targets();
    await body({
      drawn,
      main,
      paint: () => {
        for (const target of drawn) {
          target.getBoundingClientRect = () => new DOMRect(0, 0, 200, 40);
          const shown = target.closest<HTMLElement>("[data-inbox-open-body]");
          if (shown !== null) shown.getBoundingClientRect = () => new DOMRect(0, 0, 200, 80);
        }
        screen.now.mockReturnValue(150);
        screen.emit(drawn.map((target) => elementPaint(target, 140)));
      },
      screen,
    });
  } finally {
    unmount?.();
    route.mockRestore();
    release();
    identifyBrowserUser(undefined);
    screen.restore();
  }
}

test("an Inbox open waiting on a link's paragraph ends at the paint of the snippet that replaced it before it painted", async () => {
  await withSnippetDrawn(({ drawn, paint, screen }) => {
    // What the reader sees now is the snippet's figure, and the open's target is its lines.
    expect(
      drawn.map((target) => [
        target.closest("figure[data-github-snippet]") !== null,
        target.nodeName,
      ])
    ).toEqual([[true, "PRE"]]);
    paint();
    expect(screen.mark).toHaveBeenCalledWith(
      "dispatch.inbox.open",
      expect.objectContaining({ duration_ms: 40, render_source: "element" })
    );
  });
});

test("an Inbox open's end takes its tag off the snippet's lines, and the paragraph a later withdrawal puts back times nothing", async () => {
  await withSnippetDrawn(({ drawn, main, paint }) => {
    // The open ends at this paint, and its watch lets go of the last claim on renewal.
    paint();
    expect(drawn.map((target) => target.getAttribute("elementtiming"))).toEqual([null]);
    act(() => invalidateGitHubSnippets());
    expect(main.querySelector("figure[data-github-snippet]")?.outerHTML).toBeUndefined();
    expect(main.querySelector("p")?.textContent).toBe("notes.txt");
    expect([...main.querySelectorAll("[elementtiming]")].map((tagged) => tagged.outerHTML)).toEqual(
      []
    );
  });
});
