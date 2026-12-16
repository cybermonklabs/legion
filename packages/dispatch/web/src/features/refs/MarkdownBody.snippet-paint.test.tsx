import { afterEach, beforeAll, expect, spyOn, test } from "bun:test";
import type { GitHubSnippetRead } from "@legion/contracts";
import { act, type RenderResult } from "@testing-library/react";
import type { ReactNode } from "react";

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
import { InboxOpenPaintScope, renewInboxOpenBodies } from "../../lib/inbox-open-paint";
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

/** Lays the page out as `place` says: each element it places is a box 200 px wide at the top and
 *  of the height it gives, and every other element has no box. A renewal's fresh element copies
 *  its target's attributes, so `place` finds it where it found the target. */
function layOut(place: (element: Element) => readonly [number, number] | undefined): () => void {
  const reads = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    const box = place(this);
    return box === undefined ? new DOMRect(0, 0, 0, 0) : new DOMRect(0, box[0], 200, box[1]);
  });
  return () => reads.mockRestore();
}

/** A page under a stand-in for Chromium's paint observer, whose route answers a snippet's read
 *  with `answer`. `show` draws the thread `thread-1` on it, one body for each of `bodies`, in the
 *  scope of an Inbox open's paint only where `scoped` says, as a change of selection does: with no
 *  new paint. `open` presses at 100 ms to open that thread, and its result's watch claims renewal
 *  from 110 ms. `targets` are what carries that open's tag, and `paint` has Chromium paint
 *  `elements` at `at`. */
async function onTimedPage(
  answer: Promise<GitHubSnippetRead>,
  bodies: readonly string[],
  body: (page: {
    readonly main: HTMLElement;
    readonly open: () => void;
    readonly paint: (elements: readonly Element[], at: number) => void;
    readonly reads: () => number;
    readonly screen: ReturnType<typeof mockFirstScreen>;
    readonly show: (scoped: boolean) => void;
    readonly targets: () => HTMLElement[];
  }) => Promise<void>
): Promise<void> {
  const main = document.createElement("main");
  main.id = "main-content";
  const screen = mockFirstScreen(main);
  const release = holdFirstScreenWithoutContent("inbox");
  const route = spyOn(api, "getGitHubSnippet").mockReturnValue(answer);
  // A new tree paints the body again, which draws its snippet again.
  const trees = bodies.map((markdown) => [markdown, displayTree(markdown)] as const);
  const thread = (scoped: boolean): ReactNode => (
    <section id="inbox-pane">
      <div data-inbox-thread="thread-1">
        <InboxOpenPaintScope threadId={scoped ? "thread-1" : undefined}>
          {trees.map(([markdown, tree]) => (
            <MarkdownBody
              key={markdown}
              markdown={markdown}
              taskComments={WHOLE_TEXT}
              tree={tree}
            />
          ))}
        </InboxOpenPaintScope>
      </div>
    </section>
  );
  let view: RenderResult | undefined;
  try {
    screen.observe("/", observeBrowserTimings);
    startBrowserVisit("/", "/", "inbox", undefined);
    await body({
      main,
      open: () => {
        screen.now.mockReturnValue(100);
        const press = beginNamedPress("dispatch.inbox.open", {
          isTrusted: true,
          target: main,
          timeStamp: 100,
          type: "click",
        });
        if (press?.name !== "dispatch.inbox.open") throw new Error("The open was not timed");
        screen.now.mockReturnValue(110);
        drawInboxOpenResult(
          press,
          '#inbox-pane [data-inbox-thread="thread-1"]',
          () => true,
          false,
          "thread-1"
        );
      },
      paint: (elements, at) => {
        screen.now.mockReturnValue(at + 10);
        screen.emit(elements.map((element) => elementPaint(element, at)));
      },
      reads: () => route.mock.calls.length,
      screen,
      show: (scoped) => {
        if (view === undefined) view = render(thread(scoped), { container: main });
        else view.rerender(thread(scoped));
      },
      targets: () => [
        ...main.querySelectorAll<HTMLElement>('[elementtiming^="inbox-open:thread-1:"]'),
      ],
    });
  } finally {
    view?.unmount();
    route.mockRestore();
    release();
    identifyBrowserUser(undefined);
    screen.restore();
  }
}

/** A timed Inbox open of a result whose one body is `LINKED`, whose snippet the route answers
 *  once the open has tagged the link's paragraph and before anything has painted. `body` gets
 *  what carries the open's tag once the figure is drawn (`drawn`), and `paint`, which has
 *  Chromium paint those elements in view at 140 ms. */
async function withSnippetDrawn(
  body: (page: {
    readonly drawn: readonly HTMLElement[];
    readonly main: HTMLElement;
    readonly paint: () => void;
    readonly screen: ReturnType<typeof mockFirstScreen>;
  }) => void | Promise<void>
): Promise<void> {
  const answer = Promise.withResolvers<GitHubSnippetRead>();
  await onTimedPage(
    answer.promise,
    [LINKED],
    async ({ main, open, paint, reads, screen, show, targets }) => {
      // The result's watch claims renewal from here, so the body's completed text takes a tag.
      open();
      show(true);
      await act(async () => {});
      expect(targets().map((target) => target.textContent)).toEqual(["notes.txt"]);
      expect(reads()).toBe(1);

      screen.now.mockReturnValue(130);
      await act(async () => answer.resolve(notes()));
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
          paint(drawn, 140);
        },
        screen,
      });
    }
  );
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

for (const { at, markdown, name, place } of [
  {
    at: "li > figure[data-github-snippet]",
    markdown: `- ${LINKED}`,
    name: "a tight list item whose snippet is drawn, the item's words now the snippet's header",
    place: (element: Element): readonly [number, number] | undefined =>
      element.closest(".dispatch-markdown") === null ? undefined : [0, 40],
  },
  {
    at: ".dispatch-markdown > figure[data-github-snippet]",
    markdown: LINKED,
    name: "a paragraph replaced by its snippet whose lines are below the fold and its header above it",
    place: (element: Element): readonly [number, number] | undefined =>
      element.closest(".dispatch-markdown") === null
        ? undefined
        : element.closest("pre") === null
          ? [window.innerHeight - 40, 30]
          : [window.innerHeight + 20, 40],
  },
]) {
  test(`an Inbox open renewing ${name} times the header's first group, the box Chromium credits its words to`, async () => {
    const restore = layOut(place);
    try {
      await onTimedPage(
        Promise.resolve(notes()),
        [markdown],
        async ({ main, open, paint, screen, show, targets }) => {
          show(false);
          await act(async () => {});
          expect(main.querySelector(at)).not.toBeNull();
          open();
          // The body joins the open's scope with its snippet drawn, and renews no other way.
          show(true);
          await act(async () => {});
          // Each group of the header is a flex item, so no box between the item, or the figure,
          // and those words is credited with them.
          const drawn = targets();
          expect(drawn.map((target) => target.dataset.snippetPart ?? target.nodeName)).toEqual([
            "file",
          ]);
          paint(drawn, 140);
          expect(screen.mark).toHaveBeenCalledWith(
            "dispatch.inbox.open",
            expect.objectContaining({ duration_ms: 40, render_source: "element" })
          );
        }
      );
    } finally {
      restore();
    }
  });
}

for (const { markdown, name } of [
  { markdown: LINKED, name: "link's paragraph" },
  { markdown: `- ${LINKED}`, name: "link's tight list item" },
]) {
  test(`an Inbox open whose ${name} painted, gave way to its snippet and came back, waits for the paint of the words put back`, async () => {
    const restore = layOut((element) =>
      element.closest(".dispatch-markdown") === null ? undefined : [0, 40]
    );
    const answer = Promise.withResolvers<GitHubSnippetRead>();
    try {
      await onTimedPage(
        answer.promise,
        [markdown, "Second body."],
        async ({ open, paint, screen, show, targets }) => {
          const opened = () =>
            screen.mark.mock.calls.filter(([name]) => name === "dispatch.inbox.open");
          open();
          show(true);
          await act(async () => {});
          const [linked, second] = targets();
          if (linked === undefined || second === undefined) {
            throw new Error("A body has no target");
          }
          expect([linked.textContent, second.textContent]).toEqual(["notes.txt", "Second body."]);
          // The other body has not painted, so the open waits on.
          paint([linked], 120);
          expect(opened()).toEqual([]);
          screen.now.mockReturnValue(130);
          await act(async () => answer.resolve(notes()));
          expect(targets().map((target) => target.nodeName)).toEqual(["PRE", "P"]);
          // The link's repository is withdrawn, which puts its paragraph, or the link, back.
          screen.now.mockReturnValue(150);
          await act(async () => invalidateGitHubSnippets());
          const [back, last] = targets();
          if (back === undefined || last === undefined) throw new Error("A body has no target");
          expect([back.textContent, last.textContent]).toEqual(["notes.txt", "Second body."]);
          // The words' paint from before the snippet is not the paint of the words put back.
          paint([last], 190);
          expect(opened()).toEqual([]);
          paint([back], 200);
          expect(screen.mark).toHaveBeenCalledWith(
            "dispatch.inbox.open",
            expect.objectContaining({ duration_ms: 100, render_source: "element" })
          );
        }
      );
    } finally {
      restore();
    }
  });
}

test("an Inbox open whose link's paragraph painted, then came back out of view in place of its snippet, waits for a paint of it once it is in view again", async () => {
  let paragraphTop = 0;
  // The body stays shown throughout: only the link's paragraph moves out of view and back.
  const restore = layOut((element) =>
    element.closest(".dispatch-markdown") === null
      ? undefined
      : element.closest("p")?.textContent === "notes.txt"
        ? [paragraphTop, 40]
        : [0, 40]
  );
  const answer = Promise.withResolvers<GitHubSnippetRead>();
  try {
    await onTimedPage(
      answer.promise,
      [LINKED, "Second body."],
      async ({ open, paint, screen, show, targets }) => {
        const opened = () =>
          screen.mark.mock.calls.filter(([name]) => name === "dispatch.inbox.open");
        open();
        show(true);
        await act(async () => {});
        const [linked, second] = targets();
        if (linked === undefined || second === undefined) throw new Error("A body has no target");
        paint([linked], 120);
        screen.now.mockReturnValue(130);
        await act(async () => answer.resolve(notes()));
        paragraphTop = window.innerHeight + 100;
        screen.now.mockReturnValue(150);
        await act(async () => invalidateGitHubSnippets());
        paragraphTop = 0;
        // The paragraph's paint at 120 was before the snippet, so it does not end the open.
        paint([second], 190);
        expect(opened()).toEqual([]);
        await act(async () => {});
        const [back] = targets();
        if (back === undefined) throw new Error("The body has no target");
        expect(back.textContent).toBe("notes.txt");
        paint([back], 200);
        expect(screen.mark).toHaveBeenCalledWith(
          "dispatch.inbox.open",
          expect.objectContaining({ duration_ms: 100, render_source: "element" })
        );
      }
    );
  } finally {
    restore();
  }
});

test("an Inbox open waiting on a snippet's header group, whose snippet is withdrawn, waits for the paragraph put back", async () => {
  // The header is above the fold, and the lines below it.
  const restore = layOut((element) =>
    element.closest(".dispatch-markdown") === null
      ? undefined
      : element.closest("pre") === null
        ? [window.innerHeight - 40, 30]
        : [window.innerHeight + 20, 40]
  );
  try {
    await onTimedPage(
      Promise.resolve(notes()),
      [LINKED],
      async ({ open, paint, screen, show, targets }) => {
        show(false);
        await act(async () => {});
        open();
        show(true);
        await act(async () => {});
        expect(targets().map((target) => target.dataset.snippetPart)).toEqual(["file"]);
        await act(async () => invalidateGitHubSnippets());
        const drawn = targets();
        expect(drawn.map((target) => [target.nodeName, target.textContent])).toEqual([
          ["P", "notes.txt"],
        ]);
        paint(drawn, 140);
        expect(screen.mark).toHaveBeenCalledWith(
          "dispatch.inbox.open",
          expect.objectContaining({ duration_ms: 40, render_source: "element" })
        );
      }
    );
  } finally {
    restore();
  }
});

test("a body that left an Inbox open's scope takes no tag when its snippet is withdrawn while the open waits", async () => {
  const restore = layOut((element) =>
    element.closest(".dispatch-markdown") === null ? undefined : [0, 40]
  );
  const answer = Promise.withResolvers<GitHubSnippetRead>();
  try {
    await onTimedPage(answer.promise, [LINKED], async ({ main, open, show, targets }) => {
      open();
      show(true);
      await act(async () => {});
      await act(async () => answer.resolve(notes()));
      expect(targets().map((target) => target.nodeName)).toEqual(["PRE"]);
      // The reader selects another result; the open has not painted, so it still waits.
      show(false);
      await act(async () => invalidateGitHubSnippets());
      expect(main.querySelector("p")?.textContent).toBe("notes.txt");
      expect(
        [...main.querySelectorAll("[elementtiming]")].map((tagged) => tagged.outerHTML)
      ).toEqual([]);
    });
  } finally {
    restore();
  }
});

for (const { markdown, name } of [
  { markdown: LINKED, name: "a link's paragraph" },
  { markdown: `- ${LINKED}`, name: "a tight list item of a link" },
]) {
  test(`an Inbox open that renews ${name} while its snippet is read draws the snippet in the fresh element, ends at its paint, and a withdrawal puts back what it replaced`, async () => {
    const restore = layOut((element) =>
      element.closest(".dispatch-markdown") === null ? undefined : [0, 40]
    );
    const answer = Promise.withResolvers<GitHubSnippetRead>();
    try {
      await onTimedPage(
        answer.promise,
        [markdown],
        async ({ main, open, paint, screen, show, targets }) => {
          open();
          show(true);
          await act(async () => {});
          const [completed] = targets();
          // A readiness change renews the body, and moves its words, while the read is out.
          await act(async () =>
            renewInboxOpenBodies([...main.querySelectorAll(".dispatch-markdown")])
          );
          const [moved] = targets();
          if (moved === undefined) throw new Error("The body has no target");
          expect([moved === completed, moved.textContent]).toEqual([false, "notes.txt"]);
          // The figure is to stand where the fresh paragraph stands, or inside the fresh item.
          const place = moved.nodeName === "LI" ? moved : moved.parentElement;
          screen.now.mockReturnValue(130);
          await act(async () => answer.resolve(notes()));
          const drawn = targets();
          expect(
            drawn.map((target) => [
              target.closest("figure[data-github-snippet]")?.parentElement === place,
              target.nodeName,
            ])
          ).toEqual([[true, "PRE"]]);
          paint(drawn, 140);
          expect(screen.mark).toHaveBeenCalledWith(
            "dispatch.inbox.open",
            expect.objectContaining({ duration_ms: 40, render_source: "element" })
          );
          act(() => invalidateGitHubSnippets());
          expect(main.querySelector("figure[data-github-snippet]")).toBeNull();
          expect(main.querySelector(moved.nodeName)).toBe(moved);
          expect(moved.textContent).toBe("notes.txt");
        }
      );
    } finally {
      restore();
    }
  });
}
