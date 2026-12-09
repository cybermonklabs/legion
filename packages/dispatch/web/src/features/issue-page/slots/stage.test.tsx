import { expect, spyOn, test } from "bun:test";
import { act, render, waitFor } from "@testing-library/react";
import { type ReactNode, useEffect, useLayoutEffect, useState } from "react";
import { useLocation } from "react-router-dom";

import { nextFrame } from "../../../__tests__/frames";
import { api } from "../../../api/client";
import type { ArtifactBlock } from "../../../api/types";
import { KEY } from "../../decision-card/decision-fixture";
import { artifact, issueDetails } from "../decisions-filter/decisions-fixtures";
import { presetPath } from "../issue-address";
import { waitInAct } from "../outline-fixtures";
import { CONTROL_LABELS, PRESET_NAMES } from "../page-words";
import { FailedReadLine } from "./failed-read-line";
import { SLOT_FILLED, VIEW_SLOTS, type ViewSlotProps, ViewStage } from "./stage";
import { drawAtBrowserEntry, drawnSlot, REFUSED, stubReads } from "./stage-fixtures";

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

/** Holds presentation while a race happens, without changing the destination or its reads. */
function holdStageFrames() {
  let id = 0;
  const waiting = new Map<number, FrameRequestCallback>();
  const frame = spyOn(window, "requestAnimationFrame").mockImplementation((callback) => {
    waiting.set(++id, callback);
    return id;
  });
  const cancel = spyOn(window, "cancelAnimationFrame").mockImplementation((at) => {
    waiting.delete(at);
  });
  return {
    run() {
      const batch = [...waiting];
      waiting.clear();
      for (const [, callback] of batch) callback(performance.now());
    },
    restore() {
      frame.mockRestore();
      cancel.mockRestore();
    },
  };
}

/** A stage consumer whose mount and focus can be read apart from the filters' reads. */
function raceViews(mounted: string[]) {
  function Destination(): ReactNode {
    const { pathname } = useLocation();
    useEffect(() => {
      mounted.push(pathname);
    }, [pathname]);
    return (
      <div aria-label={CONTROL_LABELS.tree} role="tree">
        <div aria-level={1} data-node-row="" role="treeitem" tabIndex={0}>
          {pathname}
        </div>
      </div>
    );
  }
  return {
    conversation: Destination,
    dashboard: Destination,
    decisions: Destination,
    plan: Destination,
    spec: Destination,
    threads: Destination,
    verification: Destination,
  };
}

test("a superseded view never mounts, including a return to the view just left and history addresses", async () => {
  const reads = stubReads();
  const frames = holdStageFrames();
  const mounted: string[] = [];
  const spec = presetPath(KEY, "spec");
  const plan = presetPath(KEY, "plan");
  const decisions = presetPath(KEY, "decisions");
  const stage = drawAtBrowserEntry(spec, issueDetails(), { views: raceViews(mounted) });
  try {
    expect(mounted).toEqual([spec]);
    expect(stage.queryByRole("status", { name: PRESET_NAMES.spec })).toBeNull();
    stage.follow(plan);
    expect(stage.getByRole("status", { name: PRESET_NAMES.plan })).toHaveAttribute(
      "aria-busy",
      "true"
    );
    // Its frame has run, but its task has not: a newer address still wins.
    act(() => frames.run());
    stage.follow(spec);
    stage.follow(decisions);
    await waitInAct(0, frames.run);
    expect(mounted).toEqual([spec, decisions]);
    expect(stage.getByRole("treeitem")).toHaveTextContent(decisions);

    for (const path of [spec, decisions]) {
      stage.follow(path);
      expect(stage.queryByRole("treeitem")).toBeNull();
      await waitInAct(0, frames.run);
      expect(stage.getByRole("treeitem")).toHaveTextContent(path);
    }
    expect(mounted).toEqual([spec, decisions, spec, decisions]);
  } finally {
    stage.unmount();
    frames.restore();
    for (const read of reads) read.mockRestore();
  }
});

test("leaving the page during a switch cancels its destination even after its frame", async () => {
  const reads = stubReads();
  const frames = holdStageFrames();
  const mounted: string[] = [];
  const spec = presetPath(KEY, "spec");
  const stage = drawAtBrowserEntry(spec, issueDetails(), { views: raceViews(mounted) });
  try {
    stage.follow(presetPath(KEY, "plan"));
    act(() => frames.run());
    stage.unmount();
    await waitInAct(0);
    expect(mounted).toEqual([spec]);
  } finally {
    stage.unmount();
    frames.restore();
    for (const read of reads) read.mockRestore();
  }
});

test("a reader who moves focus or presses blank space before the destination mounts keeps that place", async () => {
  const reads = stubReads();
  const control = document.body.appendChild(document.createElement("button"));
  const frames = holdStageFrames();
  try {
    for (const to of [control, document.body]) {
      const mounted: string[] = [];
      const stage = drawAtBrowserEntry(presetPath(KEY, "spec"), issueDetails(), {
        views: raceViews(mounted),
      });
      try {
        stage.follow(presetPath(KEY, "plan"));
        act(() => {
          to.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true }));
          if (to === document.body) (document.activeElement as HTMLElement | null)?.blur();
          else to.focus();
        });
        expect(document.activeElement).toBe(to);
        await waitInAct(0, frames.run);
        expect(stage.getByRole("treeitem")).toHaveTextContent(presetPath(KEY, "plan"));
        expect(document.activeElement).toBe(to);
        expect(stage.getAllByRole("treeitem").filter((row) => row.tabIndex === 0)).toHaveLength(1);
      } finally {
        stage.unmount();
      }
    }
  } finally {
    control.remove();
    frames.restore();
    for (const read of reads) read.mockRestore();
  }
});

test("an addressed-row fallback does not undo a reader's act made before the view mounted", async () => {
  const reads = stubReads();
  const frames = holdStageFrames();
  saying.drawn = false;
  const stage = drawAtBrowserEntry(presetPath(KEY, "spec"), issueDetails(), {
    views: { ...raceViews([]), plan: SayingView },
  });
  try {
    stage.follow(`${presetPath(KEY, "plan")}#b-no-such-block`);
    act(() => {
      document.body.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true }));
      (document.activeElement as HTMLElement | null)?.blur();
    });
    await waitInAct(0, frames.run);
    const line = await waitFor(() => stage.getByRole("heading", { name: "No row for this block" }));
    expect(drawnSlot(stage)).toBe("the body");
    expect(line).not.toHaveFocus();
    expect(document.activeElement).toBe(document.body);
  } finally {
    stage.unmount();
    frames.restore();
    for (const read of reads) read.mockRestore();
  }
});

test.each([false, true])(
  "a refused Plan view's Retry hands focus to its addressed fallback after a pre-mount intervention (%s)",
  async (intervene) => {
    const reads = stubReads();
    const frames = holdStageFrames();
    const plan = artifact("artifact-plan", "plan-md");
    const issue = issueDetails();
    const answered = Promise.withResolvers<ArtifactBlock[]>();
    let retrying = false;
    spyOn(api, "getArtifactBlocks").mockImplementation(async (id) => {
      if (id !== plan.id) return [];
      if (!retrying) throw REFUSED;
      return answered.promise;
    });
    const stage = drawAtBrowserEntry(
      presetPath(KEY, "spec"),
      {
        ...issue,
        artifacts: [...(issue.artifacts ?? []), plan],
        plan_artifact_id: plan.id,
      },
      { views: { ...VIEW_SLOTS, spec: raceViews([]).spec } }
    );
    try {
      stage.follow(`${presetPath(KEY, "plan")}#b-no-such-block`);
      if (intervene) {
        act(() => {
          document.body.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true }));
          (document.activeElement as HTMLElement | null)?.blur();
        });
      }
      await waitInAct(0, frames.run);
      const retry = await stage.findByRole("button", { name: CONTROL_LABELS.retry });
      expect(stage.container.querySelector("[data-plan-body]")).toBeInTheDocument();
      if (intervene) expect(document.activeElement).toBe(document.body);
      act(() => retry.focus());
      expect(retry).toHaveFocus();
      retrying = true;
      await act(async () => retry.click());
      await act(async () => answered.resolve([]));
      const line = await waitFor(() =>
        stage.getByRole("heading", { name: "No row for this block" })
      );
      await waitFor(() => expect(line).toHaveFocus());
      expect(drawnSlot(stage)).toBe("the body");
      expect(stage.container.querySelector("[data-plan-body]")).toBeNull();
    } finally {
      stage.unmount();
      frames.restore();
      for (const read of reads) read.mockRestore();
    }
  }
);

// The outline drawn in a view's place - a view whose slot is not filled, at an address beside it -
// stays mounted when the next preset draws the outline too, as before the switch's loading line:
// no line is drawn, and the same outline takes the new address.
test("a switch from the outline drawn in a view's place to a preset that draws the outline too keeps that outline mounted, with no loading line", () => {
  const reads = stubReads();
  const block = "#b-no-such-block";
  const stage = drawAtBrowserEntry(`${presetPath(KEY, "plan")}${block}`, issueDetails(), {
    filled: { ...SLOT_FILLED, plan: false, verification: false },
  });
  try {
    const body = stage.container.querySelector("[data-issue-body]");
    expect(body, "the unfilled view's address drew no outline in its place").not.toBeNull();
    for (const [preset, address] of [
      ["conversation", presetPath(KEY, "conversation")],
      ["verification", `${presetPath(KEY, "verification")}${block}`],
    ] as const) {
      stage.follow(address);
      expect(
        stage.queryByRole("status", { name: PRESET_NAMES[preset] }),
        `the switch to ${preset} drew the loading line over an outline already drawn`
      ).toBeNull();
      expect(
        stage.container.querySelector("[data-issue-body]"),
        `the switch to ${preset} mounted the outline again`
      ).toBe(body);
    }
  } finally {
    stage.unmount();
    for (const read of reads) read.mockRestore();
  }
});
