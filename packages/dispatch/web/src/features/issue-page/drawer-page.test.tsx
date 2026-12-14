import { expect, jest, spyOn, test } from "bun:test";
import { act, render, screen } from "@testing-library/react";
import { Profiler, type ReactNode } from "react";

import { onFakeClock, onRealTurns, tick } from "../../__tests__/fake-clock";
import type { IssueDetails } from "../../api/types";
import { useOpenDetailsAt } from "./details-rows";
import { useDrawerPage } from "./drawer-page";
import {
  DETAILS_STAGES,
  DetailsHold,
  MarginSlotProvider,
  useDetailsHold,
  useMarginDrawer,
} from "./margin-slot";
import { framesByHand } from "./outline-fixtures";

/** The issue the page is open on, as far as the root's hand-off to Details reads it. */
const issue = {
  artifacts: [],
  key: "CORE-1",
  primary_artifact_id: null,
} as unknown as IssueDetails;

/** The new page's root as far as Details goes (`IssueOutlinePage.tsx`): it hands the shell's
 *  drawer the page's words and its address rule (`useDrawerPage`). */
function PageRoot(): null {
  useDrawerPage(issue);
  return null;
}

/** A slot of the page that draws nothing of whether Details is open: a control that opens Details
 *  at a row, as the header's slots draw theirs (`useOpenDetailsAt`). */
function RowOpenerSlot(): ReactNode {
  const openDetailsAt = useOpenDetailsAt();
  return (
    <button onClick={() => openDetailsAt("labels")} type="button">
      Labels
    </button>
  );
}

/** The Details control as the header's first row draws it (`IssueIdentityRow.tsx`): it reads
 *  whether Details is open and whether the root has handed Details the page, and its press opens
 *  and shuts Details as the reader's own. */
function DetailsControl(): ReactNode {
  const details = useMarginDrawer();
  return (
    <button
      aria-expanded={details?.open}
      data-page={details?.page === undefined ? "none" : "set"}
      onClick={() => details?.setOpen(!details.open, "reader", true)}
      type="button"
    >
      Details
    </button>
  );
}

/** Details as the shell holds it on the new page's frame (`app.tsx`'s `useDetailsHold`). */
function Shell({ children }: { children: ReactNode }): ReactNode {
  const hold = useDetailsHold();
  return (
    <MarginSlotProvider drawsSlot held={{ hold, issue: issue.key }}>
      {children}
    </MarginSlotProvider>
  );
}

/** Watches before the press, then waits for its read task under either timer clock. */
function watchReadStart(hold: DetailsHold) {
  let started = false;
  const stop = hold.subscribeReads(() => {
    started ||= hold.held().opening?.readsReady === true;
  });
  return {
    stop,
    wait: () =>
      onRealTurns(() => started, "the press's read task", {
        each: () => jest.advanceTimersByTime(0),
      }),
  };
}

// The page's root draws every slot of the page (`IssueOutlinePage.tsx`), and reads the shell's
// drawer only to hand it the page (`useDrawerPage`). So an open or a close of Details draws the
// root no further time: drawn again by each, it drew every slot again inside the press, before
// the frame that shows Details open.
test("the page's root is drawn no further time as the Details control opens and shuts Details", () => {
  const commits: string[] = [];
  const view = render(
    <Shell>
      <Profiler id="page-root" onRender={(_id, phase) => commits.push(phase)}>
        <PageRoot />
      </Profiler>
      <DetailsControl />
    </Shell>
  );
  try {
    const control = screen.getByRole("button", { name: "Details" });
    expect(control.getAttribute("data-page"), "the root handed Details no page").toBe("set");
    const drawn = commits.length;
    act(() => control.click());
    expect(control.getAttribute("aria-expanded"), "the press opened no Details").toBe("true");
    act(() => control.click());
    expect(control.getAttribute("aria-expanded"), "the press left Details open").toBe("false");
    expect(commits.slice(drawn), "an open or a close of Details drew the page's root").toEqual([]);
  } finally {
    view.unmount();
  }
});

/** What a case counts of `ShellFrame`: each render of the frame itself, and each commit of the
 *  page's root and of its slot. */
interface FrameDraws {
  frame: number;
  readonly root: string[];
  readonly slot: string[];
}

/** The shell's frame as `app.tsx`'s `AppShell` draws it: it holds Details (`useDetailsHold`), and
 *  makes in its own render what it draws under it, as the shell makes the routes': the new page's
 *  root, a slot of the page that draws nothing of Details, and the Details control. A render of
 *  the frame draws each of them again. */
function ShellFrame({ draws }: { draws: FrameDraws }): ReactNode {
  draws.frame += 1;
  const hold = useDetailsHold();
  return (
    <MarginSlotProvider drawsSlot held={{ hold, issue: issue.key }}>
      <Profiler id="page-root" onRender={(_id, phase) => draws.root.push(phase)}>
        <PageRoot />
      </Profiler>
      <Profiler id="slot" onRender={(_id, phase) => draws.slot.push(phase)}>
        <RowOpenerSlot />
      </Profiler>
      <DetailsControl />
    </MarginSlotProvider>
  );
}

// The shell holds whether Details is open outside its own state (`DetailsHold`), so an open or a
// close of Details draws the drawer's readers again and not the shell: a render of the shell
// draws the routes under it again, the new page's root and every slot of the page among them,
// inside the press, before the frame that shows Details open.
test("an open or a close of Details draws neither the shell's frame, nor the page's root, nor a slot that draws none of Details", () => {
  const draws: FrameDraws = { frame: 0, root: [], slot: [] };
  const view = render(<ShellFrame draws={draws} />);
  try {
    const control = screen.getByRole("button", { name: "Details" });
    expect(control.getAttribute("data-page"), "the root handed Details no page").toBe("set");
    const frames = draws.frame;
    const rooted = draws.root.length;
    const slotted = draws.slot.length;
    act(() => control.click());
    expect(control.getAttribute("aria-expanded"), "the press opened no Details").toBe("true");
    act(() => control.click());
    expect(control.getAttribute("aria-expanded"), "the press left Details open").toBe("false");
    expect(draws.frame - frames, "an open or a close of Details drew the shell's frame").toBe(0);
    expect(draws.root.slice(rooted), "an open or a close of Details drew the page's root").toEqual(
      []
    );
    expect(
      draws.slot.slice(slotted),
      "an open or a close of Details drew a slot that draws none of it"
    ).toEqual([]);
  } finally {
    view.unmount();
  }
});

test("a cached press commits rows and parts in post-paint tasks, and history inside the frame after the rows' frame", async () => {
  await onFakeClock(async () => {
    const hold = new DetailsHold();
    const frames = framesByHand();
    const setTimer = spyOn(window, "setTimeout");
    const drawn: (number | undefined)[] = [];
    const reads = watchReadStart(hold);
    const stop = hold.subscribe(() => {
      const next = hold.held().opening?.drawn;
      if (drawn.at(-1) !== next) drawn.push(next);
    });
    try {
      hold.setOpen(issue.key, true, "reader", true);
      expect(drawn).toEqual([0]);
      // The read task is a zero-delay task queued in the press, so it runs before the
      // acknowledgment's frame; whichever clock holds it, it has run before that frame is run.
      await reads.wait();
      expect(drawn, "the read task committed a stage before the acknowledgment's frame").toEqual([
        0,
      ]);
      for (let stage = 1; stage <= DETAILS_STAGES.length; stage += 1) {
        const before = [...drawn];
        // Each stage waits for the frame of the one before it: rows for the acknowledgment's,
        // history for the rows', and the parts for the history's.
        expect(frames.asked(), `stage ${stage} asked for other frames`).toHaveLength(1);
        await tick(0);
        expect(drawn, `stage ${stage} committed before its frame`).toEqual(before);
        await frames.run();
        expect(drawn, `stage ${stage} committed inside its frame`).toEqual(before);
        const beforeTask = setTimer.mock.calls.length;
        await tick(0);
        if (stage === 2) {
          // The second section commits inside the next frame's own callbacks, so that frame
          // paints it.
          expect(drawn, "history committed in a task, before a frame").toEqual(before);
          expect(frames.asked(), "history asked for no frame to commit in").toHaveLength(1);
          await frames.run();
        }
        expect(drawn, `stage ${stage} did not commit`).toEqual([...before, stage]);
        // Rows queue the history's frame wait, history its own frame's and then the parts', each
        // with one fallback timer in case no frame comes.
        expect(
          setTimer.mock.calls.length - beforeTask,
          `stage ${stage} queued other than its next stage's waits`
        ).toBe(stage === 1 ? 1 : stage === 2 ? 2 : 0);
      }
      expect(frames.asked(), "the completed opening asked for another frame").toEqual([]);
    } finally {
      hold.setOpen(issue.key, false);
      reads.stop();
      stop();
      setTimer.mockRestore();
      frames.restore();
    }
  });
});

test.each(["close", "navigation", "takeover"] as const)(
  "a %s between Details stages cancels the pending section task",
  async (how) => {
    await onFakeClock(async () => {
      const hold = new DetailsHold();
      const frames = framesByHand();
      const setTimer = spyOn(window, "setTimeout");
      const clearTimer = spyOn(window, "clearTimeout");
      const reads = watchReadStart(hold);
      try {
        hold.setOpen(issue.key, true, "reader", true);
        await reads.wait();
        await frames.run();
        const beforeHistory = setTimer.mock.results.length;
        await tick(0);
        expect(hold.held().opening?.drawn).toBe(1);
        expect(setTimer.mock.results.length - beforeHistory).toBe(1);
        const historyTask = setTimer.mock.results[beforeHistory]?.value;
        expect(historyTask).toBeDefined();
        clearTimer.mockClear();
        if (how === "close") hold.setOpen(issue.key, false);
        else if (how === "navigation") hold.follow("CORE-2");
        else hold.setOpen(issue.key, true);
        const held = hold.held();
        expect(
          clearTimer.mock.calls.some(([id]) => id === historyTask),
          "the ended opening did not cancel its history task"
        ).toBe(true);
        if (how === "takeover") {
          expect(held.opening?.drawn).toBe(DETAILS_STAGES.length);
          expect(held.opening?.press).toBe(false);
        } else {
          expect(held.opening).toBeUndefined();
        }
        await tick(0);
        expect(hold.held(), "a cancelled stage replaced the newer opening").toBe(held);
      } finally {
        hold.setOpen(issue.key, false);
        reads.stop();
        clearTimer.mockRestore();
        setTimer.mockRestore();
        frames.restore();
      }
    });
  }
);
