import { afterEach, beforeAll, expect, spyOn, test } from "bun:test";
import { QueryClient } from "@tanstack/react-query";
import { act, render, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";
import { MemoryRouter, type NavigateFunction, useLocation, useNavigate } from "react-router-dom";

import { nextFrame } from "../../__tests__/frames";
import { DESKTOP_WIDTH } from "../margin/margin-fixture";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { parseIssuePath } from "../refs/page-routes";
import { IssueContentsPane, standingPane } from "./contents-frame";
import { issueDetails } from "./decisions-filter/decisions-fixtures";
import { presetPath } from "./issue-address";
import * as oneLine from "./one-line";
import { ProvidersSlot } from "./slots/providers";
import { AppProviders, stubReads } from "./slots/stage-fixtures";
import { ViewRowSlot } from "./slots/view-row";

/**
 * The Contents pane drawn at the address the router holds (`contents-frame.tsx`'s
 * `IssueContentsPane`), where a view that draws no pane hides the pane that stood under the view
 * before it (design part 3.2): the pane stays in the document, hidden and inert, and what it holds
 * reads the address it last stood at, so the address the page moves to draws none of it again.
 */

const ISSUE = issueDetails();

/** The window as happy-dom draws it, whose width every media query of the page is answered from. */
const testWindow = window as unknown as {
  happyDOM: { setViewport(size: { width: number }): void };
  innerWidth: number;
};

/** The view row and the Contents pane at the address the router holds, under the page's own
 *  providers, as the page's root lays them out (`IssueOutlinePage.tsx`): the route read from the
 *  address at every render. `held.navigate` moves the router, as a press of a view's control does. */
function PaneAtAddress({ held }: { readonly held: { navigate?: NavigateFunction } }): ReactNode {
  const { pathname, search } = useLocation();
  held.navigate = useNavigate();
  const route = parseIssuePath(pathname, search);
  if (route === undefined) throw new Error(`${pathname} names no route`);
  return (
    <ProvidersSlot issue={ISSUE} route={route}>
      <ViewRowSlot issue={ISSUE} route={route} />
      {/* The root the reader's place is watched under (`useWatchReaderPlace`). */}
      <div data-issue-page="">
        <IssueContentsPane issue={ISSUE} route={route} />
      </div>
    </ProvidersSlot>
  );
}

let restore: () => void = () => {};

afterEach(() => restore());

beforeAll(async () => {
  await warmMarkdownRenderer();
});

/** The classes that hide the pane, out of the column's flow, by their Tailwind names: happy-dom
 *  loads no style sheet, so a computed style reads none of them. */
const HIDING_CLASSES = ["absolute", "invisible", "[content-visibility:hidden]"];

// Under Decisions the pane holds Decisions' index; under Threads the pane does not stand, and a
// pane drawn for Threads' address would hold no index at all (`slots/contents.tsx`'s
// `ViewIndex`). So the index section that stood under Decisions, still the same element under
// Threads, is a pane that drew nothing again for the address the page moved to: the hidden pane
// stays mounted, and its sections read the address the pane last stood at. Nor does the move
// draw the hidden pane's lists again at all (`HeldWhileHidden`, `PaneShown`): each drawing of a
// list reads its box (`useOneLineBox`), and the move reads none of a list in the pane, where it
// reads the heading line's under the view row.
test("a move to Threads hides the pane that stood under Decisions, in the document, inert and out of the column's flow, and draws none of it again, for Threads' address or any other", async () => {
  const reads = stubReads();
  const drawings = spyOn(oneLine, "useOneLineBox");
  const widthBefore = testWindow.innerWidth;
  testWindow.happyDOM.setViewport({ width: DESKTOP_WIDTH });
  restore = () => {
    testWindow.happyDOM.setViewport({ width: widthBefore });
    for (const read of reads) read.mockRestore();
    drawings.mockRestore();
  };
  const held: { navigate?: NavigateFunction } = {};
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <MemoryRouter initialEntries={[presetPath(ISSUE.key, "decisions")]}>
      <AppProviders client={client}>
        <PaneAtAddress held={held} />
      </AppProviders>
    </MemoryRouter>
  );
  try {
    const pane = await waitFor(() => {
      const box = document.querySelector<HTMLElement>('[data-testid="issue-contents"]');
      expect(
        box?.querySelector('[data-contents-section="index"]'),
        "the pane drew no index under Decisions"
      ).not.toBeNull();
      return box as HTMLElement;
    });
    const index = pane.querySelector('[data-contents-section="index"]');
    expect(standingPane(), "the pane that stands under Decisions is no standing pane").toBe(pane);
    expect(pane.inert, "the pane that stands under Decisions is inert").toBe(false);
    expect(
      HIDING_CLASSES.filter((name) => pane.classList.contains(name)),
      "the pane that stands under Decisions carries a class that hides it"
    ).toEqual([]);

    const paneDrawings = () =>
      drawings.mock.calls.filter(([list]) => list.current !== null && pane.contains(list.current))
        .length;
    const drawnBefore = paneDrawings();
    expect(drawnBefore, "no list of the pane read its box under Decisions").toBeGreaterThan(0);
    await act(async () => {
      held.navigate?.(presetPath(ISSUE.key, "threads"));
    });
    await act(() => nextFrame());
    expect(paneDrawings(), "the move to Threads drew the lists of the pane it hid again").toBe(
      drawnBefore
    );
    expect(
      document.querySelector('[data-testid="issue-contents"]'),
      "the move to Threads took the pane out of the document"
    ).toBe(pane);
    expect(pane.inert, "the pane hidden under Threads is not inert").toBe(true);
    expect(
      HIDING_CLASSES.filter((name) => !pane.classList.contains(name)),
      "the pane under Threads lacks a class that takes it out of the column's flow and hides it"
    ).toEqual([]);
    expect(
      pane.classList.contains("sticky"),
      "the pane hidden under Threads still sticks in the column's flow"
    ).toBe(false);
    expect(
      standingPane(),
      "a reader of the standing pane found the pane hidden under Threads"
    ).toBe(null);
    expect(
      pane.querySelector('[data-contents-section="index"]'),
      "the hidden pane drew its sections again for Threads' address, which holds no index"
    ).toBe(index);

    await act(async () => {
      held.navigate?.(presetPath(ISSUE.key, "decisions"));
    });
    await act(() => nextFrame());
    expect(standingPane(), "the move back to Decisions did not show the pane again").toBe(pane);
    expect(
      pane.querySelector('[data-contents-section="index"]'),
      "the pane shown again under Decisions drew its index anew"
    ).toBe(index);
  } finally {
    view.unmount();
  }
});
