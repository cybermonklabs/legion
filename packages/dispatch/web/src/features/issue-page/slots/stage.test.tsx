import { expect, spyOn, test } from "bun:test";
import { nextFrame } from "@legion/design/testing/frames";
import { act, cleanup, render, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useEffect, useLayoutEffect, useRef, useState } from "react";
import { api } from "../../../api/client";
import { KEY } from "../../decision-card/decision-fixture";
import { issueDetails } from "../decisions-filter/decisions-fixtures";
import { presetPath } from "../issue-address";
import { framesByHand } from "../outline-fixtures";
import { CONTROL_LABELS } from "../page-words";
import { FailedReadLine } from "./failed-read-line";
import { SLOT_FILLED, VIEW_SLOTS, type ViewSlotProps, ViewStage } from "./stage";
import { drawAtBrowserEntry, drawnSlot, stubReads } from "./stage-fixtures";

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
  const reads: { mockRestore(): void }[] = [];
  const decisions = presetPath(KEY, "decisions");
  try {
    for (const read of [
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
    ] as const) {
      const spy = spyOn(api, read);
      reads.push(spy);
      spy.mockReturnValue(Promise.withResolvers<never>().promise);
    }
    const slot = spyOn(VIEW_SLOTS, "decisions");
    reads.push(slot);
    slot.mockImplementation(SayingView);
    // The view says first that it draws no node: the body is drawn in its place, and a later
    // word in that following that it does draw the node never undoes that first word.
    saying.drawn = false;
    const stage = drawAtBrowserEntry(`${decisions}?comment=reply-b`, issueDetails(), {
      filled: { ...SLOT_FILLED, decisions: true },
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
    try {
      cleanup();
    } finally {
      for (const read of reads) read.mockRestore();
    }
  }
});

test("an empty view stops its take before a late row follows the reader's act and a live loss", async () => {
  const draw = (rows: boolean) => (
    <ViewStage>
      <div role="tree" tabIndex={-1}>
        {rows && (
          <div data-node-row="" role="treeitem" tabIndex={0}>
            A late question
          </div>
        )}
      </div>
    </ViewStage>
  );
  const view = render(draw(false));
  const control = document.createElement("button");
  document.body.append(control);
  const scroll = spyOn(Element.prototype, "scrollIntoView").mockImplementation(() => {});
  try {
    act(() => view.getByRole("tree").focus());
    act(() => {
      control.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true }));
      control.focus();
    });
    expect(control).toHaveFocus();
    act(() => control.remove());
    expect(document.activeElement).toBe(document.body);
    await act(async () => view.rerender(draw(true)));
    expect(view.getByRole("treeitem")).toBeDefined();
    await act(nextFrame);
    expect(document.activeElement).toBe(document.body);
    expect(scroll).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    control.remove();
    scroll.mockRestore();
  }
});

test("a cached view keeps its own-act landing in its first layout with the following's shared watch already present", async () => {
  const reads = stubReads();
  const held: { focusedInLayout: Element | null } = { focusedInLayout: null };
  function CachedView({ acts }: ViewSlotProps): ReactNode {
    const row = useRef<HTMLDivElement>(null);
    useLayoutEffect(() => {
      if (acts?.current !== undefined && !acts.current.signal.aborted) row.current?.focus();
      held.focusedInLayout = document.activeElement;
    }, [acts]);
    return (
      <div aria-label={CONTROL_LABELS.tree} role="tree">
        <div data-node-row="" ref={row} role="treeitem" tabIndex={0}>
          A statement already read.
        </div>
      </div>
    );
  }
  try {
    const slot = spyOn(VIEW_SLOTS, "spec");
    reads.push(slot);
    slot.mockImplementation(CachedView);
    act(() => (document.activeElement as HTMLElement | null)?.blur());
    const view = drawAtBrowserEntry(presetPath(KEY, "spec"), issueDetails());
    const row = view.getByRole("treeitem");
    expect(
      held.focusedInLayout,
      "the cached view's own-act layout landing found no shared watch"
    ).toBe(row);
    expect(row).toHaveFocus();
    await act(nextFrame);
    expect(row).toHaveFocus();
  } finally {
    try {
      cleanup();
    } finally {
      for (const read of reads) read.mockRestore();
    }
  }
});

test.each(["reader stays", "reader act", "unrelated focus loss"] as const)(
  "a fresh tree-focus take after the original following expired respects a %s",
  async (after) => {
    const reads = stubReads();
    const frames = framesByHand();
    const held: { arrive?: () => void } = {};
    function LateRetryView(): ReactNode {
      const [failed, setFailed] = useState(false);
      held.arrive = () => setFailed(true);
      return (
        <>
          {failed && (
            <FailedReadLine
              message="Couldn't read the statements."
              onRetry={() => {}}
              retrying={false}
            />
          )}
          <div aria-label={CONTROL_LABELS.tree} role="tree" tabIndex={-1} />
        </>
      );
    }
    const slots: { mockRestore(): void }[] = [];
    const elsewhere = document.createElement("button");
    elsewhere.textContent = "Elsewhere";
    try {
      const slot = spyOn(VIEW_SLOTS, "spec");
      slots.push(slot);
      slot.mockImplementation(LateRetryView);
      act(() => (document.activeElement as HTMLElement | null)?.blur());
      const view = drawAtBrowserEntry(presetPath(KEY, "spec"), issueDetails());
      document.body.append(elsewhere);
      act(() => elsewhere.focus());
      expect(elsewhere).toHaveFocus();
      act(() => elsewhere.remove());
      expect(document.body).toHaveFocus();
      const tree = view.getByRole("tree");
      act(() => tree.focus());
      expect(tree).toHaveFocus();
      if (after === "reader act") {
        await userEvent.keyboard("{Shift}");
      } else if (after === "unrelated focus loss") {
        document.body.append(elsewhere);
        act(() => elsewhere.focus());
        expect(elsewhere).toHaveFocus();
        act(() => elsewhere.remove());
        expect(document.body).toHaveFocus();
      }
      const arrive = held.arrive;
      if (arrive === undefined) throw new Error("the view supplied no late-read fixture callback");
      act(arrive);
      const retry = view.getByRole("button", { name: CONTROL_LABELS.retry });
      for (let frame = 0; frame < 4; frame += 1) await frames.run();
      expect(
        document.activeElement,
        "the fresh tree-focus take ignored its own focus permission"
      ).toBe(after === "reader stays" ? retry : after === "reader act" ? tree : document.body);
    } finally {
      try {
        cleanup();
      } finally {
        for (const slot of slots) slot.mockRestore();
        elsewhere.remove();
        frames.restore();
        for (const read of reads) read.mockRestore();
      }
    }
  }
);
