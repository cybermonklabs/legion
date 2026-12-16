/**
 * A timed Inbox open of the thread `thread-1`, whose result is drawn as Markdown bodies, under a
 * stand-in for Chromium's paint observer (`mockFirstScreen`): for rows that follow the open's tag
 * through what a body draws after it paints, and end the open at a paint they hand over.
 */

import { spyOn } from "bun:test";
import type { RenderResult } from "@testing-library/react";
import type { ReactNode } from "react";

import { MarkdownBody } from "../features/refs/MarkdownBody";
import { WHOLE_TEXT } from "../features/refs/task-comments";
import {
  beginNamedPress,
  drawInboxOpenResult,
  holdFirstScreenWithoutContent,
  identifyBrowserUser,
  observeBrowserTimings,
  startBrowserVisit,
} from "../lib/browser-timings";
import { InboxOpenPaintScope } from "../lib/inbox-open-paint";
import { displayTree } from "./display-trees";
import { elementPaint, mockFirstScreen } from "./first-screen-timing";
import { renderWithQueries as render } from "./query-provider";

/** Lays the page out as `place` says: each element it places is a box 200 px wide at the top and
 *  of the height it gives, and every other element has no box. A renewal's fresh element copies
 *  its target's attributes, so `place` finds it where it found the target. */
export function layOut(
  place: (element: Element) => readonly [number, number] | undefined
): () => void {
  const reads = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    const box = place(this);
    return box === undefined ? new DOMRect(0, 0, 0, 0) : new DOMRect(0, box[0], 200, box[1]);
  });
  return () => reads.mockRestore();
}

/** What a row gets of its timed page (`onTimedInboxPage`). */
export interface TimedInboxPage {
  readonly main: HTMLElement;
  /** Presses at 100 ms to open the thread, and its result's watch claims renewal from 110 ms. */
  readonly open: () => void;
  /** Has Chromium paint `elements` at `at`. */
  readonly paint: (elements: readonly Element[], at: number) => void;
  readonly screen: ReturnType<typeof mockFirstScreen>;
  /** Draws the thread, in the scope of the open's paint only where `scoped` says, as a change of
   *  selection does: with no new paint. */
  readonly show: (scoped: boolean) => void;
  /** What carries the open's tag. */
  readonly targets: () => HTMLElement[];
}

/** A page under a stand-in for Chromium's paint observer, on which the thread `thread-1` is one
 *  body for each of `bodies`, for `body` to open and paint (`TimedInboxPage`). */
export async function onTimedInboxPage(
  bodies: readonly string[],
  body: (page: TimedInboxPage) => Promise<void>
): Promise<void> {
  const main = document.createElement("main");
  main.id = "main-content";
  const screen = mockFirstScreen(main);
  const release = holdFirstScreenWithoutContent("inbox");
  // A new tree paints the body again, which draws what it draws after a paint again.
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
    release();
    identifyBrowserUser(undefined);
    screen.restore();
  }
}
