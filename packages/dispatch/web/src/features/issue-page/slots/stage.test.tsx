import { expect, type Mock, spyOn, test } from "bun:test";
import { act, render, waitFor } from "@testing-library/react";
import { type ReactNode, useEffect, useLayoutEffect, useRef, useState } from "react";
import type { NavigateFunction } from "react-router-dom";

import { nextFrame } from "../../../__tests__/frames";
import { api } from "../../../api/client";
import { KEY } from "../../decision-card/decision-fixture";
import { issueDetails } from "../decisions-filter/decisions-fixtures";
import { presetPath } from "../issue-address";
import { useRowOnScreen } from "../NodeRow";
import { CONTROL_LABELS } from "../page-words";
import { useOpeningFocus } from "../tree-focus";
import { FailedReadLine } from "./failed-read-line";
import { SLOT_FILLED, VIEW_SLOTS, type ViewSlotProps, ViewStage } from "./stage";
import { drawAtBrowserEntry, drawnSlot, drawStage } from "./stage-fixtures";

/**
 * Where the focus lands when the page opens at a view's address, which the tester found landing
 * on the page's body: on the tab-stop row of the view's `role="tree"`, never on the body.
 *
 * A view's own slot is filled by that view's own code, so the view here is a stand-in that
 * draws a tree of two rows the way the outline does: one row with `tabindex="0"`, and drawn a
 * moment after it mounts, as a view draws its tree once its reads have answered.
 */
function StandInView(): ReactNode {
  const [read, setRead] = useState(false);
  useEffect(() => {
    const answered = window.setTimeout(() => setRead(true), 20);
    return () => window.clearTimeout(answered);
  }, []);
  if (!read) return null;
  return (
    <div aria-label={CONTROL_LABELS.tree} role="tree">
      <div aria-level={1} data-node-row="" role="treeitem" tabIndex={-1}>
        The first statement.
      </div>
      <div aria-level={1} data-node-row="" role="treeitem" tabIndex={0}>
        The second statement.
      </div>
    </div>
  );
}

test("a view's address puts the focus on its tree's tab-stop row", async () => {
  (document.activeElement as HTMLElement | null)?.blur();
  const view = render(
    <ViewStage>
      <StandInView />
    </ViewStage>
  );
  try {
    const row = await waitFor(() => {
      const found = view.container.querySelector<HTMLElement>('[role="treeitem"][tabindex="0"]');
      if (found === null) throw new Error("the view drew no tab-stop row");
      return found;
    });
    await waitFor(() => expect(document.activeElement).toBe(row));
  } finally {
    view.unmount();
  }
});

test("a view leaves the focus where a control already holds it", async () => {
  const control = document.createElement("button");
  document.body.append(control);
  await act(async () => control.focus());
  const view = render(
    <ViewStage>
      <StandInView />
    </ViewStage>
  );
  try {
    await waitFor(() =>
      expect(view.container.querySelector('[role="treeitem"][tabindex="0"]')).not.toBeNull()
    );
    expect(document.activeElement).toBe(control);
  } finally {
    view.unmount();
    control.remove();
  }
});

/** A view whose read is refused from its first load: a moment after it mounts it draws the
 *  refused read's line (`FailedReadLine`), with its Retry, and no tree. */
function RefusedView(): ReactNode {
  const [refused, setRefused] = useState(false);
  useEffect(() => {
    const answered = window.setTimeout(() => setRefused(true), 20);
    return () => window.clearTimeout(answered);
  }, []);
  if (!refused) return null;
  return (
    <FailedReadLine message="Couldn't read the view." onRetry={() => undefined} retrying={false} />
  );
}

test("a view whose read is refused puts the focus on its Retry", async () => {
  (document.activeElement as HTMLElement | null)?.blur();
  const view = render(
    <ViewStage>
      <RefusedView />
    </ViewStage>
  );
  try {
    const retry = await view.findByRole("button", { name: "Retry" });
    await waitFor(() =>
      expect(document.activeElement, "the refused view left the focus on the page's body").toBe(
        retry
      )
    );
  } finally {
    view.unmount();
  }
});

/** A row of a stand-in view's tree, which places itself on screen as a view's rows do
 *  (`useRowOnScreen`), but not while it holds the view's opening focus (`useOpeningFocus`), and
 *  which the browser lays out far below the window's foot. */
function PlacedRow({ children, tabStop }: { children: ReactNode; tabStop: boolean }): ReactNode {
  const row = useRef<HTMLDivElement | null>(null);
  const [focused, setFocused] = useState(false);
  const opening = useOpeningFocus(row);
  const press = useRowOnScreen(row, focused, undefined, !opening);
  return (
    <div
      aria-level={1}
      data-node-row=""
      onBlur={() => setFocused(false)}
      onFocus={() => setFocused(true)}
      onPointerDown={press}
      ref={(element) => {
        row.current = element;
        if (element !== null) element.getBoundingClientRect = () => new DOMRect(0, 2000, 320, 24);
      }}
      role="treeitem"
      tabIndex={tabStop ? 0 : -1}
    >
      {children}
    </div>
  );
}

/** `StandInView`, with rows that place themselves (`PlacedRow`). */
function PlacingView(): ReactNode {
  const [read, setRead] = useState(false);
  useEffect(() => {
    const answered = window.setTimeout(() => setRead(true), 20);
    return () => window.clearTimeout(answered);
  }, []);
  if (!read) return null;
  return (
    <div aria-label={CONTROL_LABELS.tree} role="tree">
      <PlacedRow tabStop>The first statement.</PlacedRow>
      <PlacedRow tabStop={false}>The second statement.</PlacedRow>
    </div>
  );
}

// A view opens at the top of the page: the row the stage gives the view's opening focus to does
// not place itself on screen, as the outline's first row the page opens on does not, so a first
// row below the window's foot leaves the page where it stood; on `main` it scrolled a cold load of
// the Spec view at 390 px 232 px down. A row the reader moves to after their first act places
// itself as before.
test("a view's opening row does not place itself on screen, and a row the reader moves to does", async () => {
  (document.activeElement as HTMLElement | null)?.blur();
  const scrollBy = spyOn(window, "scrollBy").mockImplementation(() => {});
  const view = render(
    <ViewStage>
      <PlacingView />
    </ViewStage>
  );
  try {
    const rows = await waitFor(() => {
      const drawn = [...view.container.querySelectorAll<HTMLElement>('[role="treeitem"]')];
      if (drawn.length !== 2) throw new Error("the view drew no two rows");
      return drawn;
    });
    await waitFor(() => expect(document.activeElement).toBe(rows[0]));
    // The frame in which the stage gives the focus again where nothing holds it.
    await act(nextFrame);
    expect(scrollBy, "the view's opening row placed itself on screen").not.toHaveBeenCalled();
    act(() => {
      window.dispatchEvent(new KeyboardEvent("keydown", { key: "j" }));
      rows[1]?.focus();
    });
    expect(document.activeElement).toBe(rows[1]);
    expect(
      scrollBy,
      "the row the reader moved to did not place itself on screen"
    ).toHaveBeenCalled();
  } finally {
    view.unmount();
    scrollBy.mockRestore();
  }
});

test("a failed read line that leaves the page gives the focus to the next Retry with no scroll", async () => {
  const drawn = (firstFailed: boolean) => (
    <ViewStage>
      {firstFailed ? (
        <FailedReadLine
          message="Couldn't read the statements."
          onRetry={() => {}}
          retrying={false}
        />
      ) : null}
      <FailedReadLine message="Couldn't read the results." onRetry={() => {}} retrying={false} />
    </ViewStage>
  );
  const view = render(drawn(true));
  const [first, next] = view.getAllByRole("button", { name: CONTROL_LABELS.retry });
  // The remaining Retry is above the viewport, where bringing it on screen would scroll.
  const box = spyOn(next, "getBoundingClientRect").mockReturnValue(new DOMRect(0, -100, 80, 24));
  const focus = spyOn(next, "focus");
  const scrollBy = spyOn(window, "scrollBy").mockImplementation(() => {});
  const scrollTo = spyOn(window, "scrollTo").mockImplementation(() => {});
  const scrollIntoView = spyOn(Element.prototype, "scrollIntoView").mockImplementation(() => {});
  try {
    act(() => first.focus({ preventScroll: true }));
    expect(document.activeElement).toBe(first);
    await act(async () => view.rerender(drawn(false)));
    expect(view.getByRole("button", { name: CONTROL_LABELS.retry })).toBe(next);
    await act(nextFrame);

    expect(document.activeElement).toBe(next);
    expect(scrollBy).not.toHaveBeenCalled();
    expect(scrollIntoView).not.toHaveBeenCalled();
    expect(scrollTo).not.toHaveBeenCalled();
    expect(focus).toHaveBeenCalledWith({ preventScroll: true });
  } finally {
    view.unmount();
    box.mockRestore();
    focus.mockRestore();
    scrollBy.mockRestore();
    scrollIntoView.mockRestore();
    scrollTo.mockRestore();
  }
});

/** What the stand-in view says of the address's node on each render (`drawn`), and the call the
 *  stage last handed it (`tell`), which the case calls itself as a later word of the view. */
const saying: { drawn: boolean; tell?: (drawn: boolean) => void } = { drawn: false };

/** A stand-in for a view whose reads have settled: it says `saying.drawn` to the stage from an
 *  effect on every render, as `ViewSlotProps.onAddressDrawn` lets a view, and draws its mark. */
function SayingView({ onAddressDrawn }: ViewSlotProps): ReactNode {
  saying.tell = onAddressDrawn;
  useLayoutEffect(() => onAddressDrawn(saying.drawn));
  return <div data-stand-in-view="" />;
}

// The stage takes the first thing a view says for each following of an address beside it
// (`ViewSlotProps.onAddressDrawn`), so a view may say it on every render. The body's reads never
// answer here: the case reads which slot the stage draws, not what the body draws.
test("the stage takes the first thing a view says for each following of an address beside it, and an address not beside the view keeps the view whatever the view says", () => {
  const reads = (
    [
      "getArtifactBlocks",
      "getIssueCoverage",
      "getIssueDecisions",
      "getIssueReferences",
      "getIssueResults",
      "getReferenceTargets",
      "listComments",
      "listIssueAsks",
      "listIssueMessages",
      "whoAmI",
    ] as const
  ).map((read) => spyOn(api, read).mockReturnValue(Promise.withResolvers<never>().promise));
  const decisions = presetPath(KEY, "decisions");
  try {
    // The view says first that it draws no node: the body is drawn in its place, and a later
    // word in that following that it does draw the node never undoes that first word.
    saying.drawn = false;
    const stage = drawAtBrowserEntry(`${decisions}?comment=reply-b`, issueDetails(), {
      filled: { ...SLOT_FILLED, decisions: true },
      views: { ...VIEW_SLOTS, decisions: SayingView },
    });
    expect(drawnSlot(stage), "the view said it draws no node").toBe("the body");
    act(() => saying.tell?.(true));
    expect(drawnSlot(stage), "a later word that the view draws the node undid its first").toBe(
      "the body"
    );
    // A new following asks the view again: it says first that it draws the node, and the view
    // stays when its call says later in that following that it does not.
    saying.drawn = true;
    stage.follow(`${decisions}?comment=head-b`);
    expect(drawnSlot(stage), "a new following did not ask the view again").toBe("the view");
    act(() => saying.tell?.(false));
    expect(drawnSlot(stage), "a later word in the same following drew the body").toBe("the view");
    // An address not beside the view keeps the view whatever the view says, here that it draws no
    // node.
    saying.drawn = false;
    stage.follow(decisions);
    expect(drawnSlot(stage), "an address not beside the view drew the body in its place").toBe(
      "the view"
    );
    stage.unmount();
  } finally {
    for (const read of reads) read.mockRestore();
  }
});

/** Every read the stage's views and the outline make, answered never, so a case reads which
 *  slot the stage draws and where the page stands, not what the slots draw. */
function readsNeverAnswer(): { mockRestore(): void }[] {
  return (
    [
      "getArtifactBlocks",
      "getIssueCoverage",
      "getIssueDecisions",
      "getIssueReferences",
      "getIssueResults",
      "getReferenceTargets",
      "listComments",
      "listIssueAsks",
      "listIssueMessages",
      "whoAmI",
    ] as const
  ).map((read) => spyOn(api, read).mockReturnValue(Promise.withResolvers<never>().promise));
}

/** The page's `window.scrollTo`, watched, and `scrolledTo`, which scrolls the page to a place
 *  as the reader scrolls it and forgets that scroll. happy-dom keeps the place a scroll sets. */
function watchScrolls(): {
  readonly scrollTo: Mock<typeof window.scrollTo>;
  scrolledTo(top: number): void;
} {
  const scrollTo = spyOn(window, "scrollTo");
  return {
    scrollTo,
    scrolledTo: (top) => {
      act(() => window.scrollTo({ top }));
      scrollTo.mockClear();
    },
  };
}

/** The scroll that puts the page at its top as a view opens (`useOpensAtTop`). */
const AT_TOP = { behavior: "instant", top: 0 } as const;

// A view opens at the top of the page (part N's R1: "a press that turns a view on scrolls the page
// 0 px"): the window keeps its place as the stage swaps one view for another, so the stage puts
// the page at 0 px, with no smooth scroll, as it draws the view turned on. An address that names a
// node lands on that node and does not move the page, nor does a change of the address that keeps
// the view on, here words typed. Each address is pushed, as a press pushes it.
test("a view turned on after another puts the scrolled page at its top, and an address that names a node or keeps the view leaves it", () => {
  const reads = readsNeverAnswer();
  const { scrollTo, scrolledTo } = watchScrolls();
  const held: { navigate?: NavigateFunction } = {};
  const decisions = presetPath(KEY, "decisions");
  try {
    const stage = drawStage("", { held, preset: "decisions" });
    expect(drawnSlot(stage), "the Decisions view is not drawn").toBe("the view");

    scrolledTo(900);
    act(() => held.navigate?.(presetPath(KEY, "plan")));
    expect(drawnSlot(stage), "the Plan view is not drawn").toBe("the view");
    expect(
      scrollTo,
      "the Plan view turned on after Decisions left the page where it stood"
    ).toHaveBeenCalledWith(AT_TOP);
    expect(window.scrollY, "the Plan view opened below the page's top").toBe(0);

    // Decisions again, at an address that names a block, on which it lands.
    scrolledTo(900);
    act(() => held.navigate?.(`${decisions}#b-decision-1`));
    expect(drawnSlot(stage), "the Decisions view is not drawn at a block's address").toBe(
      "the view"
    );
    expect(scrollTo, "an address that names a node put the page at its top").not.toHaveBeenCalled();
    expect(window.scrollY, "an address that names a node moved the page").toBe(900);

    // Words typed keep the Decisions view on.
    act(() => held.navigate?.(`${decisions}?q=words`));
    expect(drawnSlot(stage), "the Decisions view is not drawn with words").toBe("the view");
    expect(scrollTo, "words typed put the page at its top").not.toHaveBeenCalled();
    expect(window.scrollY, "words typed moved the page").toBe(900);
    stage.unmount();
  } finally {
    scrollTo.mockRestore();
    window.scrollTo({ top: 0 });
    for (const read of reads) read.mockRestore();
  }
});

// Documents' list is drawn in the views' place too, with no view's stage around it, and opens at
// the top of the page as a view does (part N's R1). Two arrivals keep the place the page has: Back
// to an entry the app made, where the browser keeps the page's place, and the way back of an
// opened document to the list, which puts the focus back on the document's row (R4, the
// location's `chip`, `useReturnFocus`). The view under the list is the Decisions view, whose reads
// never answer.
test("Documents' list turned on after a view puts the scrolled page at its top, and Back and a document's way back leave it", () => {
  const reads = readsNeverAnswer();
  const { scrollTo, scrolledTo } = watchScrolls();
  const held: { navigate?: NavigateFunction } = {};
  const decisions = presetPath(KEY, "decisions");
  const documents = presetPath(KEY, "documents");
  const list = "[data-documents-list]";
  try {
    const stage = drawStage("", { held, preset: "decisions" });
    scrolledTo(900);
    act(() => held.navigate?.(documents, { state: { outline: decisions } }));
    expect(stage.container.querySelector(list), "Documents' list is not drawn").not.toBeNull();
    expect(
      scrollTo,
      "Documents' list turned on after Decisions left the page where it stood"
    ).toHaveBeenCalledWith(AT_TOP);
    expect(window.scrollY, "Documents' list opened below the page's top").toBe(0);

    scrolledTo(900);
    act(() => held.navigate?.(-1));
    expect(drawnSlot(stage), "Back did not draw the Decisions view").toBe("the view");
    expect(scrollTo, "Back to the Decisions view put the page at its top").not.toHaveBeenCalled();
    expect(window.scrollY, "Back to the Decisions view moved the page").toBe(900);

    act(() =>
      held.navigate?.(documents, {
        state: { chip: { href: `/issues/${KEY}/artifacts/spec` }, outline: decisions },
      })
    );
    expect(
      stage.container.querySelector(list),
      "the way back of a document drew no Documents' list"
    ).not.toBeNull();
    expect(
      scrollTo,
      "the way back of a document to Documents' list put the page at its top"
    ).not.toHaveBeenCalled();
    expect(window.scrollY, "the way back of a document to Documents' list moved the page").toBe(
      900
    );
    stage.unmount();
  } finally {
    scrollTo.mockRestore();
    window.scrollTo({ top: 0 });
    for (const read of reads) read.mockRestore();
  }
});
