import { expect, spyOn, test } from "bun:test";
import { QueryClient } from "@tanstack/react-query";
import { act, cleanup, type RenderResult, render, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useEffect, useLayoutEffect, useRef, useState } from "react";
import { BrowserRouter, Link, MemoryRouter, useLocation } from "react-router-dom";

import { onFakeClock, onRealTurns, tick } from "../../../__tests__/fake-clock";
import {
  elementPaint,
  elementTimingObserver,
  observeWithListeners,
  spyOnRum,
} from "../../../__tests__/first-screen-timing";
import { nextFrame } from "../../../__tests__/frames";
import { api } from "../../../api/client";
import type { ArtifactBlock, IssueAskRow } from "../../../api/types";
import { FRAME_WAIT_MS } from "../../../components/after-components";
import {
  identifyBrowserUser,
  observeBrowserTimings,
  startBrowserVisit,
} from "../../../lib/browser-timings";
import { TIMING_MARK } from "../../../lib/timing-contract";
import asksOpenBody from "../../dashboard/fixtures/asks-open.json";
import type { WaitingItem } from "../../dashboard/useWaitingItems";
import { WaitingList } from "../../dashboard/WaitingList";
import { KEY } from "../../decision-card/decision-fixture";
import { NOTHING_PUBLISHED } from "../../refs/reference-names";
import { artifact, issueDetails } from "../decisions-filter/decisions-fixtures";
import { useFocusedNode, useSetFocusedNode } from "../focused-node";
import { useReleaseFocus } from "../IssueTree";
import { presetPath } from "../issue-address";
import { framesByHand, type HeldFrames, waitInAct } from "../outline-fixtures";
import { CONTROL_LABELS, PRESET_NAMES, type Preset } from "../page-words";
import { FailedReadLine } from "./failed-read-line";
import { SLOT_FILLED, VIEW_SLOTS, type ViewSlotProps, type ViewSlots, ViewStage } from "./stage";
import {
  AppProviders,
  drawAtBrowserEntry,
  drawnSlot,
  REFUSED,
  stubCanonicalReads,
  stubReads,
  stubViewRowReads,
  ViewRowAndStage,
} from "./stage-fixtures";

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

/** Holds every timer set through `window.setTimeout` from here on until `run` runs it or
 *  `restore` gives the window its timers back. `due` answers each held timer neither run nor
 *  cleared through `window.clearTimeout` since, by its id, with the delay it was set with. A
 *  timer the window set before is cleared by the window's own `clearTimeout`. */
function timersByHand(): {
  due: () => Map<number, number>;
  run: (timer: number) => void;
  restore: () => void;
} {
  const held = new Map<number, { delay: number; handler: TimerHandler }>();
  // Held timers count down from -1, so no id the window gave a timer set before names one here.
  let last = 0;
  const nativeClearTimeout = window.clearTimeout;
  const set = spyOn(window, "setTimeout").mockImplementation(((
    handler: TimerHandler,
    delay?: number
  ) => {
    last -= 1;
    held.set(last, { delay: delay ?? 0, handler });
    return last;
  }) as typeof window.setTimeout);
  const clear = spyOn(window, "clearTimeout").mockImplementation((id) => {
    if (typeof id !== "number" || !held.delete(id)) Reflect.apply(nativeClearTimeout, window, [id]);
  });
  return {
    due: () => new Map([...held].map(([timer, { delay }]) => [timer, delay] as const)),
    run: (timer) => {
      const handler = held.get(timer)?.handler;
      held.delete(timer);
      if (typeof handler === "function") handler();
    },
    restore: () => {
      clear.mockRestore();
      set.mockRestore();
    },
  };
}

/** A stage consumer whose mount and focus can be read apart from the filters' reads, and whose
 *  draws and effect cleanups are logged where a case asks for them. */
function raceViews(mounted: string[], drawn: string[] = [], cleaned: string[] = []): ViewSlots {
  function Destination(): ReactNode {
    const { pathname } = useLocation();
    drawn.push(pathname);
    useEffect(() => {
      mounted.push(pathname);
      return () => {
        cleaned.push(pathname);
      };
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
    documents: Destination,
    graph: Destination,
    plan: Destination,
    spec: Destination,
    threads: Destination,
    verification: Destination,
  };
}

test("a superseded view never mounts, including a return to the view just left and history addresses", async () => {
  const reads = stubReads();
  const frames = framesByHand();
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
    act(() => frames.runNow());
    stage.follow(spec);
    stage.follow(decisions);
    await waitInAct(0, frames.runNow);
    expect(mounted).toEqual([spec, decisions]);
    expect(stage.getByRole("treeitem")).toHaveTextContent(decisions);

    for (const path of [spec, decisions]) {
      stage.follow(path);
      expect(stage.queryByRole("treeitem")).toBeNull();
      await waitInAct(0, frames.runNow);
      expect(stage.getByRole("treeitem")).toHaveTextContent(path);
    }
    expect(mounted).toEqual([spec, decisions, spec, decisions]);
  } finally {
    stage.unmount();
    frames.restore();
    for (const read of reads) read.mockRestore();
  }
});

// A switch keeps the view it leaves in the page, hidden and drawn no more, until the mount's task
// takes it away with the box it was drawn in (`KeptSlot`): the click's commit draws the loading
// line and leaves that view's unmount - here its effect's cleanup - to the mount. A focus on the
// view goes to the page's body in the click's commit. A newer preset during the wait keeps the
// same view kept. The case holds the view's row across the switch. With the view unmounted in
// the click's commit, the row leaves the page and the cleanup runs at the first follow, and the
// case fails there.
test("a switch keeps the view it leaves in the page, hidden and drawn no more, until its destination mounts", async () => {
  const reads = stubReads();
  const frames = framesByHand();
  const drawn: string[] = [];
  const cleaned: string[] = [];
  const spec = presetPath(KEY, "spec");
  const decisions = presetPath(KEY, "decisions");
  const stage = drawAtBrowserEntry(spec, issueDetails(), {
    views: raceViews([], drawn, cleaned),
  });
  try {
    const row = stage.getByRole("treeitem");
    act(() => row.focus());
    expect(row).toHaveFocus();
    const drawnBefore = drawn.length;
    stage.follow(presetPath(KEY, "plan"));
    expect(stage.getByRole("status", { name: PRESET_NAMES.plan })).toHaveAttribute(
      "aria-busy",
      "true"
    );
    expect(row.isConnected, "the click's commit took the view it leaves off the page").toBe(true);
    expect(row.closest("[hidden]"), "the view it leaves stands under no `hidden`").not.toBeNull();
    expect(
      stage.queryByRole("treeitem"),
      "the view it leaves is still in the accessibility tree"
    ).toBeNull();
    expect(document.activeElement, "the focus stayed on the view it leaves").toBe(document.body);
    stage.follow(decisions);
    expect(row.isConnected, "a newer preset took the kept view off the page").toBe(true);
    expect(drawn.slice(drawnBefore), "the kept view drew again during the wait").toEqual([]);
    expect(cleaned, "the kept view's effect was cleaned up before the mount").toEqual([]);
    await waitInAct(0, frames.runNow);
    expect(row.isConnected, "the mount left the view it replaced in the page").toBe(false);
    expect(cleaned, "the mount did not clean up the view it replaced").toEqual([spec]);
    expect(stage.getByRole("treeitem")).toHaveTextContent(decisions);
  } finally {
    stage.unmount();
    frames.restore();
    for (const read of reads) read.mockRestore();
  }
});

/** The page's focused node as `FocusedNodeProbe` last read it, by its id. */
const focused: { id: string | undefined } = { id: undefined };

/** Reads the page's focused node into `focused` at each draw. Drawn after the stage, above
 *  `KeptSlot` and under the page's `FocusedNodeProvider`, it sees a blur that clears the node
 *  even while the view that set it is kept. */
function FocusedNodeProbe(): ReactNode {
  focused.id = useFocusedNode()?.id;
  return null;
}

/** Threads for the cases below: it draws no tree to take the focus or set another node. */
function Threads(): ReactNode {
  return <p>Threads mounted</p>;
}

/**
 * The script both cases below run at a view drawn with frames held (`atViewWithFramesHeld`) and
 * `FocusedNodeProbe` after the stage. `target`, which makes `id` the page's focused node as it
 * takes the focus, takes it and loses it to a blur while its view is active, which clears the
 * node. It takes the focus again, and a click of `control` switches to Threads, which keeps the
 * view hidden until Threads mounts a frame later. Native `focusout` listeners hear the switch's
 * blur as they heard the first, and `id` stays the focused node through the switch and after it.
 */
async function blurThenSwitchToThreads({
  control,
  frames,
  id,
  target,
  view,
}: {
  readonly control: HTMLElement;
  readonly frames: HeldFrames;
  readonly id: string;
  readonly target: HTMLElement;
  readonly view: RenderResult;
}): Promise<void> {
  let nativeBlurs = 0;
  const onFocusOut = (event: FocusEvent) => {
    if (event.target === target) nativeBlurs += 1;
  };
  document.addEventListener("focusout", onFocusOut);
  try {
    act(() => target.focus());
    expect(document.activeElement).toBe(target);
    expect(focused.id).toBe(id);
    expect(nativeBlurs).toBe(0);

    act(() => target.blur());
    expect(document.activeElement).toBe(document.body);
    expect(nativeBlurs).toBe(1);
    expect(focused.id, "a blur out of the active view kept its focused node").toBeUndefined();
    expect(view.queryByRole("status", { name: PRESET_NAMES.threads })).toBeNull();

    act(() => target.focus());
    expect(document.activeElement).toBe(target);
    expect(focused.id).toBe(id);
    act(() => control.click());
    expect(view.getByRole("status", { name: PRESET_NAMES.threads })).toHaveAttribute(
      "aria-busy",
      "true"
    );
    expect(target.isConnected).toBe(true);
    expect(target.closest("[hidden]")).not.toBeNull();
    expect(document.activeElement).toBe(document.body);
    expect(nativeBlurs).toBe(2);
    expect(focused.id, "keeping the view let go of its focused node").toBe(id);

    await waitInAct(0, frames.runNow);
    expect(view.queryByRole("status", { name: PRESET_NAMES.threads })).toBeNull();
    expect(view.queryByText("Threads mounted")).not.toBeNull();
    expect(target.isConnected).toBe(false);
    expect(document.activeElement).toBe(document.body);
    expect(nativeBlurs).toBe(2);
    expect(focused.id).toBe(id);
  } finally {
    document.removeEventListener("focusout", onFocusOut);
  }
}

// Keeping the old tree releases DOM focus, and native focusout listeners still hear the blur.
// `useReleaseFocus` ignores it while `isBlurringKeptSlot()` is true, so the tree lets go of its
// row once, at the active blur (`released`). With the tree letting go at every blur, the switch's
// blur clears the focused node, and the case fails there.
test.each(["toggle press", "route follow"] as const)(
  "switching to Threads by %s blurs DOM focus but keeps the focused node, while an active-tree blur clears it",
  async (opening) => {
    const threads = presetPath(KEY, "threads");
    const node = { id: "focused-comment", text: "Focused comment", type: "comment" } as const;
    let released = 0;
    function FocusedTree(): ReactNode {
      const setFocusedNode = useSetFocusedNode();
      const releaseFocus = useReleaseFocus({
        editing: false,
        onLeave: () => {
          released += 1;
        },
      });
      return (
        <div aria-label={CONTROL_LABELS.tree} onBlur={releaseFocus} role="tree">
          <div
            aria-level={1}
            data-node-id={node.id}
            data-node-row=""
            onFocus={() => setFocusedNode(node)}
            role="treeitem"
            tabIndex={0}
          >
            {node.text}
          </div>
        </div>
      );
    }
    await atViewWithFramesHeld(
      async ({ frames, view }) => {
        const control =
          opening === "toggle press"
            ? view.getByRole("button", { name: PRESET_NAMES.threads, pressed: false })
            : view.getByRole("link", { name: "Follow Threads" });
        await blurThenSwitchToThreads({
          control,
          frames,
          id: node.id,
          target: view.getByRole("treeitem"),
          view,
        });
        expect(released).toBe(1);
      },
      {
        children: (
          <>
            <FocusedNodeProbe />
            <Link to={threads}>Follow Threads</Link>
          </>
        ),
        preset: "conversation",
        views: { conversation: FocusedTree, threads: Threads },
      }
    );
  }
);

// Keeping Dashboard releases the DOM focus of its ask item's answer box, as keeping the outline
// releases its row's, and native focusout listeners still hear the blur. The ask item ignores it
// while `isBlurringKeptSlot()` is true (`WaitingList.tsx`'s `AskItem`), so the ask stays the
// page's focused node, whose facts Details draws, while a blur out of the item in the active view
// hands the page back to the issue. With the item letting go of the ask at every blur, the
// switch's blur clears the ask, and the case fails there.
test("switching from Dashboard to Threads blurs an ask item's DOM focus but keeps its ask as the focused node, while an active-view blur clears it", async () => {
  const ask = {
    ...(asksOpenBody[0] as unknown as IssueAskRow),
    issue_key: KEY,
  } satisfies IssueAskRow;
  const items: WaitingItem[] = [{ ask, at: ask.created_at, id: ask.id, kind: "question" }];
  function AskDashboard({ issue }: ViewSlotProps): ReactNode {
    return (
      <WaitingList
        drawn={5}
        issue={issue}
        items={items}
        names={{ excerptOf: () => "", published: NOTHING_PUBLISHED }}
        onMore={() => {}}
        page="new"
        viewer="alice"
      />
    );
  }
  await atViewWithFramesHeld(
    async ({ frames, view }) => {
      const answer = view
        .getByTestId(`dashboard-item-question-${ask.id}`)
        .querySelector<HTMLElement>("[data-ask-answer]");
      if (answer === null) throw new Error("the question's item draws no answer box");
      await blurThenSwitchToThreads({
        control: view.getByRole("button", { name: PRESET_NAMES.threads, pressed: false }),
        frames,
        id: ask.id,
        target: answer,
        view,
      });
    },
    {
      children: <FocusedNodeProbe />,
      preset: "dashboard",
      views: { dashboard: AskDashboard, threads: Threads },
    }
  );
});

// A switch mounts its destination a frame and a task after its loading line (`useViewMount`,
// through `afterComponents`), and leaving the page cancels what that mount still waits on: before
// the frame, the frame and the timer that bounds the wait for it (`FRAME_WAIT_MS`); once the
// frame has run, the task it queued. The case holds frames and timers by hand and reads what is
// still due once the page has gone, not what React does with a state set after the unmount, which
// it drops. With the cleanup gone - `useViewMount`'s effect calling `afterComponents` without
// returning what it answers - the frame and the bounding timer stay due before the frame, and the
// task after it, and the case fails.
test.each(["before its frame", "after its frame queued its task"] as const)(
  "leaving the page during a switch cancels the mount of its destination %s",
  async (phase) => {
    const reads = stubReads();
    const frames = framesByHand();
    const stage = drawAtBrowserEntry(presetPath(KEY, "spec"), issueDetails(), {
      views: raceViews([]),
    });
    const timers = timersByHand();
    try {
      const before = new Set(frames.asked());
      stage.follow(presetPath(KEY, "plan"));
      const switchFrames = frames.asked().filter((frame) => !before.has(frame));
      expect(switchFrames, "the switch asked for no frame to mount after").not.toEqual([]);
      const due = [...timers.due()].filter(([, delay]) => delay === FRAME_WAIT_MS);
      expect(due, "the switch set no timer to bound its wait for a frame").not.toEqual([]);
      if (phase === "after its frame queued its task") {
        const held = new Set(timers.due().keys());
        await frames.run(switchFrames);
        const task = [...timers.due()].filter(([timer]) => !held.has(timer));
        expect(task, "the switch's frame queued no task to mount in").not.toEqual([]);
        due.push(...task);
      }
      stage.unmount();
      expect(
        frames.asked().filter((frame) => switchFrames.includes(frame)),
        "the switch's frame is still asked for once the page has gone"
      ).toEqual([]);
      const still = timers.due();
      expect(
        due.filter(([timer]) => still.has(timer)),
        "a timer of the switch's mount is still due once the page has gone"
      ).toEqual([]);
    } finally {
      stage.unmount();
      timers.restore();
      frames.restore();
      for (const read of reads) read.mockRestore();
    }
  }
);

// The task that mounts a switch's destination commits it with its effects (`useViewMount`'s
// `flushSync`), so the destination's stage takes the focus and watches its tree before the next
// frame, in which the chord that opened the view looks for that tree (`reachPart`). The case runs
// that task inside `act` and reads the page before the `act` ends: the destination is drawn and
// its row holds the focus. A commit at normal priority would leave the commit and its effects to
// the end of the `act` - in a browser, to a later task of React's scheduler, which can come after
// that frame - and the read would find the loading line.
test("a switch's destination mounts with its stage's effects in the task that mounts it", async () => {
  const reads = stubReads();
  const frames = framesByHand();
  const plan = presetPath(KEY, "plan");
  const stage = drawAtBrowserEntry(presetPath(KEY, "spec"), issueDetails(), {
    views: raceViews([]),
  });
  const timers = timersByHand();
  try {
    const before = new Set(frames.asked());
    stage.follow(plan);
    const held = new Set(timers.due().keys());
    await frames.run(frames.asked().filter((frame) => !before.has(frame)));
    const queued = [...timers.due().keys()].filter((timer) => !held.has(timer));
    expect(queued, "the switch's frame queued no task to mount in").not.toEqual([]);
    act(() => (document.activeElement as HTMLElement | null)?.blur());
    let inTask: { drawn?: string | null; focused?: string | null } = {};
    act(() => {
      for (const timer of queued) timers.run(timer);
      inTask = {
        drawn: stage.queryByRole("treeitem")?.textContent,
        focused: document.activeElement?.closest('[role="treeitem"]')?.textContent,
      };
    });
    expect(
      inTask,
      "the task that mounts the destination left its commit, or its stage's take of the focus, " +
        "to a later task"
    ).toEqual({ drawn: plan, focused: plan });
  } finally {
    stage.unmount();
    timers.restore();
    frames.restore();
    for (const read of reads) read.mockRestore();
  }
});

/** Draws the page's view row and stage at `preset`'s address, Spec by default (`ViewRowAndStage`),
 *  at 1440 px, where the row draws its seven toggles, over reads that answer nothing, with the
 *  frames held by hand (`framesByHand`); `body` runs against them, and each is taken away after
 *  it. The page's root logs the address of each draw to `located`. Each view logs the address
 *  of its mount and each address it draws after it to `mounted` (`raceViews`), except one that
 *  `views` replaces. The page draws `children` after the stage, under the same providers. */
async function atViewWithFramesHeld(
  body: (page: {
    readonly client: QueryClient;
    readonly frames: HeldFrames;
    readonly located: string[];
    readonly mounted: string[];
    readonly view: RenderResult;
  }) => Promise<void>,
  {
    children,
    preset = "spec",
    views,
  }: {
    readonly children?: ReactNode;
    readonly preset?: Preset;
    readonly views?: Partial<ViewSlots>;
  } = {}
): Promise<void> {
  const restoreReads = stubViewRowReads(stubCanonicalReads());
  try {
    const frames = framesByHand();
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    try {
      const located: string[] = [];
      const mounted: string[] = [];
      const view = render(
        <MemoryRouter initialEntries={[presetPath(KEY, preset)]}>
          <AppProviders client={client}>
            <ViewRowAndStage
              canonical
              issue={issueDetails()}
              located={located}
              views={{ ...raceViews(mounted), ...views }}
            >
              {children}
            </ViewRowAndStage>
          </AppProviders>
        </MemoryRouter>
      );
      await waitFor(() => expect(client.isFetching()).toBe(0));
      await body({ client, frames, located, mounted, view });
    } finally {
      try {
        cleanup();
      } finally {
        try {
          client.clear();
        } finally {
          frames.restore();
        }
      }
    }
  } finally {
    restoreReads();
  }
}

// A press of a view control draws its acknowledgment - its control on, its view's loading line -
// from the press alone, in the press's own commit, and leaves the router's move, with every draw
// of what reads the address, to the task that mounts the view a frame and a task later, where the
// reader makes no act before it (`useTakeViewPress`). That task moves the address before it
// mounts the view, so the view mounts in the following the move opens: mounted first, it would
// mount in the following left, whose acts a mouse press's own pointerdown has already aborted, and
// its stage would take no focus (`ViewStage`). The case presses Plan's toggle at Spec's address
// with the frames held: the press's commit draws Plan's toggle on and Plan's loading line while
// the page's root, which reads the address, draws nothing; the mount's task moves the address to
// Plan's and mounts Plan at it. A click sends no pointerdown, so the case reads the address at
// each of Plan's mounts (`mounted`), not the focus. With the press going to the address in its
// own handler, the root draws Plan's address in the press's commit, and the case fails there; with
// the move made after the mount's commit, Plan first mounts at Spec's address, and the case fails
// at its mounts.
test("a press of a view control draws its control on and its loading line in its own commit, and moves to the view's address in the task that mounts the view", async () => {
  await atViewWithFramesHeld(async ({ client, frames, located, mounted, view }) => {
    expect(view.getByRole("treeitem")).toHaveTextContent(presetPath(KEY, "spec"));
    const toggle = view.getByRole("button", { name: PRESET_NAMES.plan, pressed: false });
    const drawnBefore = located.length;
    const mountedBefore = mounted.length;
    act(() => toggle.click());
    expect(toggle, "the press's commit left Plan's toggle off").toHaveAttribute(
      "aria-pressed",
      "true"
    );
    expect(
      view.getByRole("status", { name: PRESET_NAMES.plan }),
      "the press's commit drew no loading line"
    ).toHaveAttribute("aria-busy", "true");
    expect(located.slice(drawnBefore), "the press moved the address in its own task").toEqual([]);

    await waitInAct(0, frames.runNow);
    expect(located.at(-1), "the mount's task left the address at Spec's").toBe(
      presetPath(KEY, "plan")
    );
    expect(mounted.slice(mountedBefore), "Plan's view first mounted at Spec's address").toEqual([
      presetPath(KEY, "plan"),
    ]);
    expect(view.getByRole("treeitem")).toHaveTextContent(presetPath(KEY, "plan"));
    expect(view.queryByRole("status", { name: PRESET_NAMES.plan })).toBeNull();
    await waitFor(() =>
      expect(view.getByRole("button", { name: PRESET_NAMES.plan })).toHaveAttribute(
        "aria-pressed",
        "true"
      )
    );
    await waitFor(() => expect(client.isFetching()).toBe(0));
  });
});

// The reader's first act after a press of a view control makes the press's move as the act begins
// (`useFollowPress`), and the move hands the act to the watch of the following it opens, so the
// view mounted after it reads the act as one made before a delayed mount, as where the address
// itself changed: here a press on blank space while Plan's loading line stands moves the address
// to Plan's, Plan still mounts in its own task, and the focus stays on the page, where Plan's stage
// takes none of it.
test("a reader's act between a view control's press and its view's mount moves to the view's address and keeps the reader's place", async () => {
  await atViewWithFramesHeld(async ({ client, frames, located, view }) => {
    act(() => view.getByRole("button", { name: PRESET_NAMES.plan, pressed: false }).click());
    act(() => {
      document.body.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true }));
      (document.activeElement as HTMLElement | null)?.blur();
    });
    expect(located.at(-1), "the reader's act left the address at Spec's").toBe(
      presetPath(KEY, "plan")
    );
    expect(
      view.getByRole("status", { name: PRESET_NAMES.plan }),
      "the reader's act mounted Plan before its task"
    ).toHaveAttribute("aria-busy", "true");
    await waitInAct(0, frames.runNow);
    expect(view.getByRole("treeitem")).toHaveTextContent(presetPath(KEY, "plan"));
    expect(document.activeElement, "Plan's stage took the focus the reader left").toBe(
      document.body
    );
    await waitFor(() => expect(client.isFetching()).toBe(0));
    expect(document.activeElement, "Plan's stage took the focus the reader left").toBe(
      document.body
    );
  });
});

/** Starts the browser timings' visit of each address the router moves to, for the issue page's
 *  first screen, as the shell does (`app.tsx`'s `AppShell`). */
function IssueVisits(): ReactNode {
  const { pathname } = useLocation();
  useLayoutEffect(() => {
    startBrowserVisit(pathname, "/issues/:key/*", "issue", KEY);
  }, [pathname]);
  return null;
}

/** A stand-in view whose one row carries the issue page's Element Timing name, as a node's words
 *  do (`RowText.tsx`): the issue page's first-screen target (`FIRST_SCREEN_TARGETS.issue`). */
function TimedView(): ReactNode {
  return (
    <div aria-label={CONTROL_LABELS.tree} role="tree">
      <div
        aria-level={1}
        data-node-row=""
        role="treeitem"
        tabIndex={0}
        {...{ elementtiming: "issue-page-row" }}
      >
        The first statement.
      </div>
    </div>
  );
}

// The browser timings time a visit's first screen from the press that opened it, which they keep
// only where the press moves the address in its own task (`trackRoutePress`). A press of a view
// control the stage takes moves it a frame and a task later, and the stage hands the press back
// to them as it moves (`takeRoutePress`), so Plan's visit is timed from the press all the same.
// The case presses Plan's toggle with a trusted click at Spec's address, under the browser's own
// history and with the frames held, and delivers the Element Timing entry of Plan's row 120 ms
// after the press. With the press left to the timings' own check, which finds the address unmoved
// in the task after the press and drops it, Plan's visit times nothing, and the case fails at its
// mark.
test("a press of a view control the stage takes times its view's first screen from the press, though the address moves a frame and a task later", async () => {
  await onFakeClock(async () => {
    const pressedAt = 2_000;
    const originalURL = location.href;
    const originalState: unknown = history.state;
    const elementTiming = elementTimingObserver();
    const now = spyOn(performance, "now").mockReturnValue(pressedAt);
    let restoreReads: (() => void) | undefined;
    let restoreRum: (() => void) | undefined;
    let removeListeners: (() => void) | undefined;
    let restoreFrames: (() => void) | undefined;
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    try {
      restoreReads = stubViewRowReads(stubCanonicalReads());
      const rumSpies = spyOnRum("changed");
      restoreRum = () => rumSpies.mockRestore();
      elementTiming.install();
      history.replaceState(null, "", presetPath(KEY, "spec"));
      // No visit or press of another case's: the page starts here, as `main.tsx` starts it, with the
      // timings' window listeners, the press's among them, and no first visit on Spec.
      removeListeners = observeWithListeners(observeBrowserTimings);
      identifyBrowserUser(undefined);
      const frames = framesByHand();
      restoreFrames = frames.restore;
      const view = render(
        <BrowserRouter>
          <AppProviders client={client}>
            <IssueVisits />
            <main id="main-content">
              <ViewRowAndStage
                canonical
                issue={issueDetails()}
                located={[]}
                views={{ ...raceViews([]), plan: TimedView }}
              />
            </main>
          </AppProviders>
        </BrowserRouter>
      );
      await onRealTurns(
        () =>
          client.isFetching() === 0 &&
          view.queryByRole("button", { name: PRESET_NAMES.plan, pressed: false }) !== null,
        "the view row did not draw Plan from the canonical read"
      );
      const click = new MouseEvent("click", { bubbles: true, button: 0, cancelable: true });
      Object.defineProperty(click, "isTrusted", { value: true });
      Object.defineProperty(click, "timeStamp", { value: pressedAt });
      act(() => {
        view.getByRole("button", { name: PRESET_NAMES.plan, pressed: false }).dispatchEvent(click);
      });
      expect(location.pathname, "the press moved the address in its own task").toBe(
        presetPath(KEY, "spec")
      );
      // The timings' next-task check runs before the stage's frame and mount task.
      await tick(0);
      act(() => frames.runNow());
      await tick(0);
      expect(location.pathname, "the mount's task left the address at Spec's").toBe(
        presetPath(KEY, "plan")
      );
      // The entry arrives after its paint.
      now.mockReturnValue(pressedAt + 130);
      elementTiming.emit([elementPaint(view.getByRole("treeitem"), pressedAt + 120)]);
      const firstScreens = rumSpies.mark.mock.calls.filter(
        ([name]) => name === TIMING_MARK.firstScreen
      );
      expect(firstScreens, "Plan's visit was not timed from the press").toEqual([
        [TIMING_MARK.firstScreen, { duration_ms: 120, issue_key: KEY, render_source: "element" }],
      ]);
      await onRealTurns(() => client.isFetching() === 0, "Plan's canonical read did not settle");
    } finally {
      try {
        cleanup();
        client.clear();
      } finally {
        try {
          identifyBrowserUser(undefined);
        } finally {
          try {
            removeListeners?.();
          } finally {
            try {
              restoreFrames?.();
            } finally {
              try {
                restoreRum?.();
              } finally {
                try {
                  elementTiming.restore();
                } finally {
                  try {
                    history.replaceState(originalState, "", originalURL);
                  } finally {
                    try {
                      restoreReads?.();
                    } finally {
                      now.mockRestore();
                    }
                  }
                }
              }
            }
          }
        }
      }
    }
  });
});

test("a reader who moves focus or presses blank space before the destination mounts keeps that place", async () => {
  const reads = stubReads();
  const control = document.body.appendChild(document.createElement("button"));
  const frames = framesByHand();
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
        await waitInAct(0, frames.runNow);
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
  const frames = framesByHand();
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
    await waitInAct(0, frames.runNow);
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
    const frames = framesByHand();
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
      await waitInAct(0, frames.runNow);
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

test.each(["reader act", "unrelated focus loss"] as const)(
  "a refused Plan view's Retry does not hand focus to its addressed fallback after a later %s",
  async (after) => {
    const reads = stubReads();
    const frames = framesByHand();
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
    const elsewhere = document.createElement("button");
    elsewhere.textContent = "Elsewhere";
    try {
      stage.follow(`${presetPath(KEY, "plan")}#b-no-such-block`);
      await waitInAct(0, frames.runNow);
      const retry = await stage.findByRole("button", { name: CONTROL_LABELS.retry });
      act(() => retry.focus());
      expect(retry).toHaveFocus();
      retrying = true;
      await act(async () => retry.click());
      if (after === "reader act") {
        await userEvent.keyboard("{Shift}");
      } else {
        document.body.append(elsewhere);
        act(() => elsewhere.focus());
        expect(elsewhere).toHaveFocus();
        act(() => elsewhere.remove());
        expect(document.body).toHaveFocus();
      }
      await act(async () => answered.resolve([]));
      const line = await waitFor(() =>
        stage.getByRole("heading", { name: "No row for this block" })
      );
      for (let frame = 0; frame < 4; frame += 1) await frames.run();
      expect(drawnSlot(stage)).toBe("the body");
      expect(stage.container.querySelector("[data-plan-body]")).toBeNull();
      expect(line).not.toHaveFocus();
      expect(document.body).toHaveFocus();
    } finally {
      stage.unmount();
      elsewhere.remove();
      frames.restore();
      for (const read of reads) read.mockRestore();
    }
  }
);

// The outline drawn in a view's place - a view whose slot is not filled, at an address beside it -
// stays mounted when the next preset draws the outline too: the stage draws no loading line, and
// the same outline takes the new address.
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
  act(() => (document.activeElement as HTMLElement | null)?.blur());
  const view = drawAtBrowserEntry(presetPath(KEY, "spec"), issueDetails(), {
    views: { ...VIEW_SLOTS, spec: CachedView },
  });
  try {
    const row = view.getByRole("treeitem");
    expect(
      held.focusedInLayout,
      "the cached view's own-act layout landing found no shared watch"
    ).toBe(row);
    expect(row).toHaveFocus();
    await act(nextFrame);
    expect(row).toHaveFocus();
  } finally {
    view.unmount();
    for (const read of reads) read.mockRestore();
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
    act(() => (document.activeElement as HTMLElement | null)?.blur());
    const view = drawAtBrowserEntry(presetPath(KEY, "spec"), issueDetails(), {
      views: { ...VIEW_SLOTS, spec: LateRetryView },
    });
    const elsewhere = document.createElement("button");
    elsewhere.textContent = "Elsewhere";
    try {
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
      view.unmount();
      elsewhere.remove();
      frames.restore();
      for (const read of reads) read.mockRestore();
    }
  }
);
