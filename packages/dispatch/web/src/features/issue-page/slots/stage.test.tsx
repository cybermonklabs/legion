import { expect, type Mock, spyOn, test } from "bun:test";
import { act, render, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useEffect, useLayoutEffect, useRef, useState } from "react";
import type { NavigateFunction } from "react-router-dom";

import { nextFrame } from "../../../__tests__/frames";
import { api } from "../../../api/client";
import { KEY } from "../../decision-card/decision-fixture";
import { issueDetails } from "../decisions-filter/decisions-fixtures";
import { presetPath } from "../issue-address";
import { useViewRowOnScreen } from "../NodeRow";
import { CONTROL_LABELS } from "../page-words";
import { focusAsOpening, QUIET_FOCUS_ATTRIBUTE } from "../tree-focus";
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

// Design row A23, the opening focus of a view: at a load, before any key is pressed, the focus the
// stage gives a view's tab-stop row is one the reader did not ask for, and a browser draws a ring
// on it as on one the keyboard moves - a 2 px black ring around Verification's header at every
// load. So it draws none (`styles.css` for the mark `QUIET_FOCUS_ATTRIBUTE`; the browser suite's
// A23 reads the ring itself) until the reader's first key, or until the focus leaves the row, and
// a focus the chord that opens a view gives, after the reader's keys, is not quiet.
test("a view's opening focus draws no ring until the reader's first key, the focus leaving it, or a focus the chord gives", async () => {
  const draw = async () => {
    (document.activeElement as HTMLElement | null)?.blur();
    const view = render(
      <ViewStage>
        <StandInView />
      </ViewStage>
    );
    const row = await waitFor(() => {
      const found = view.container.querySelector<HTMLElement>('[role="treeitem"][tabindex="0"]');
      if (found === null) throw new Error("the view drew no tab-stop row");
      return found;
    });
    await waitFor(() => expect(document.activeElement).toBe(row));
    return { row, view };
  };
  const quiet = (row: HTMLElement) => row.hasAttribute(QUIET_FOCUS_ATTRIBUTE);

  const opened = await draw();
  try {
    expect(quiet(opened.row), "the view's opening focus draws a ring").toBe(true);
    act(() => {
      window.dispatchEvent(new KeyboardEvent("keydown", { key: "j" }));
    });
    expect(quiet(opened.row), "the reader's key left the opening focus without a ring").toBe(false);
  } finally {
    opened.view.unmount();
  }

  const left = await draw();
  try {
    expect(quiet(left.row)).toBe(true);
    act(() => left.row.blur());
    expect(quiet(left.row), "the focus left the row and the row stays without a ring").toBe(false);
  } finally {
    left.view.unmount();
  }

  const chorded = await draw();
  try {
    expect(quiet(chorded.row)).toBe(true);
    act(() => focusAsOpening(chorded.row));
    expect(quiet(chorded.row), "the chord's focus draws no ring").toBe(false);
  } finally {
    chorded.view.unmount();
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
 *  (`useViewRowOnScreen`), but not while it holds the view's opening focus, and which the browser
 *  lays out far below the window's foot. */
function PlacedRow({ children, tabStop }: { children: ReactNode; tabStop: boolean }): ReactNode {
  const row = useRef<HTMLDivElement | null>(null);
  const [focused, setFocused] = useState(false);
  const press = useViewRowOnScreen(row, focused);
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
// itself as before, and so does the opening row once the reader comes back to it: its opening
// focus ended with that act, though nothing was drawn again as it did (`useOpeningFocus`).
test("a view's opening row does not place itself on screen, and a row the reader moves to or comes back to does", async () => {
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
    scrollBy.mockClear();
    act(() => rows[0]?.focus());
    expect(document.activeElement).toBe(rows[0]);
    expect(
      scrollBy,
      "the opening row the reader came back to did not place itself on screen"
    ).toHaveBeenCalled();
  } finally {
    view.unmount();
    scrollBy.mockRestore();
  }
});

/** A view's two failed reads' lines: the statements', which runs again (`running`) once a press of
 *  its Retry asks it again or the page asks it again with no press, and leaves once its read
 *  answers (`answered`); and the results', whose read stays refused. */
function FailedLines({ first }: { first: "answered" | "failed" | "running" }): ReactNode {
  const [asked, setAsked] = useState(false);
  return (
    <ViewStage>
      {first === "answered" ? null : (
        <FailedReadLine
          message="Couldn't read the statements."
          onRetry={() => setAsked(true)}
          retrying={asked || first === "running"}
        />
      )}
      <FailedReadLine message="Couldn't read the results." onRetry={() => {}} retrying={false} />
    </ViewStage>
  );
}

/** Draws `FailedLines` with the focus on the first line's Retry and the second's Retry above the
 *  viewport, where bringing it on screen would scroll, and watches the page's scrolls and the
 *  second Retry's focus. */
function drawFailedLines() {
  const view = render(<FailedLines first="failed" />);
  const [first, next] = view.getAllByRole("button", { name: CONTROL_LABELS.retry });
  if (first === undefined || next === undefined) throw new Error("the view drew no two Retries");
  const box = spyOn(next, "getBoundingClientRect").mockReturnValue(new DOMRect(0, -100, 80, 24));
  const focus = spyOn(next, "focus");
  const scrollBy = spyOn(window, "scrollBy").mockImplementation(() => {});
  const scrollTo = spyOn(window, "scrollTo").mockImplementation(() => {});
  const scrollIntoView = spyOn(Element.prototype, "scrollIntoView").mockImplementation(() => {});
  act(() => first.focus({ preventScroll: true }));
  expect(document.activeElement).toBe(first);
  return {
    first,
    focus,
    next,
    scrolled: () => [scrollBy, scrollIntoView, scrollTo].some((spy) => spy.mock.calls.length > 0),
    unmount: () => {
      view.unmount();
      box.mockRestore();
      focus.mockRestore();
      scrollBy.mockRestore();
      scrollIntoView.mockRestore();
      scrollTo.mockRestore();
    },
    view,
  };
}

// Decisions 207 and 214, as decision 645 narrows them: the line that leaves after the reader's
// own Retry - its read asked again by their press, and answered - hands the focus to the next
// failed read's Retry, with no scroll.
test("a failed read line that leaves after the reader's Retry gives the focus to the next Retry with no scroll", async () => {
  const lines = drawFailedLines();
  try {
    await userEvent.click(lines.first);
    expect(lines.first.getAttribute("aria-busy"), "the pressed Retry's read is not out").toBe(
      "true"
    );
    await act(async () => lines.view.rerender(<FailedLines first="answered" />));
    expect(lines.view.getByRole("button", { name: CONTROL_LABELS.retry })).toBe(lines.next);
    await act(nextFrame);

    expect(document.activeElement).toBe(lines.next);
    expect(lines.scrolled(), "the hand-on scrolled the page").toBe(false);
    expect(lines.focus).toHaveBeenCalledWith({ preventScroll: true });
  } finally {
    lines.unmount();
  }
});

// Decision 645: a line a read nobody asked for takes away - the page asked it again on its own, as
// an event's refresh or the window's focus does, and it answered - leaves the focus on the page's
// body, and nothing scrolls.
test("a failed read line that a read nobody asked for takes away leaves the focus on the page's body with no scroll", async () => {
  const lines = drawFailedLines();
  try {
    await act(async () => lines.view.rerender(<FailedLines first="running" />));
    expect(document.activeElement, "the read running again moved the focus").toBe(lines.first);
    await act(async () => lines.view.rerender(<FailedLines first="answered" />));
    await act(nextFrame);

    expect(document.activeElement, "the line's leave handed the focus on").toBe(document.body);
    expect(lines.scrolled(), "the line's leave scrolled the page").toBe(false);
    expect(lines.focus).not.toHaveBeenCalled();
  } finally {
    lines.unmount();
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

/** The scroll that puts the page at its top as a view opens (`useOpensAtTop`), which goes
 *  through readers-place.ts's putThePageAtItsStart: the page's start, both axes named, so Blink
 *  lays nothing out for it, and instant, as nothing in the app asks for a smooth scroll. */
const AT_TOP = { left: 0, top: 0 } as const;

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
    // No read answers, so each view draws nothing yet (`useFirstFrame`): the case reads which
    // slot the stage draws, never the outline, and where the page stands.
    expect(drawnSlot(stage), "the Decisions view gave way to the outline").not.toBe("the body");

    scrolledTo(900);
    act(() => held.navigate?.(presetPath(KEY, "plan")));
    expect(drawnSlot(stage), "the Plan view gave way to the outline").not.toBe("the body");
    expect(
      scrollTo,
      "the Plan view turned on after Decisions left the page where it stood"
    ).toHaveBeenCalledWith(AT_TOP);
    expect(window.scrollY, "the Plan view opened below the page's top").toBe(0);

    // Decisions again, at an address that names a block, on which it lands.
    scrolledTo(900);
    act(() => held.navigate?.(`${decisions}#b-decision-1`));
    expect(
      drawnSlot(stage),
      "the Decisions view gave way to the outline at a block's address"
    ).not.toBe("the body");
    expect(scrollTo, "an address that names a node put the page at its top").not.toHaveBeenCalled();
    expect(window.scrollY, "an address that names a node moved the page").toBe(900);

    // Words typed keep the Decisions view on.
    act(() => held.navigate?.(`${decisions}?q=words`));
    expect(drawnSlot(stage), "the Decisions view gave way to the outline with words").not.toBe(
      "the body"
    );
    expect(scrollTo, "words typed put the page at its top").not.toHaveBeenCalled();
    expect(window.scrollY, "words typed moved the page").toBe(900);
    stage.unmount();
  } finally {
    scrollTo.mockRestore();
    window.scrollTo({ top: 0 });
    for (const read of reads) read.mockRestore();
  }
});
