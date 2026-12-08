import { expect, jest, test } from "bun:test";
import {
  ARM_ON_PRESS,
  actionWriteBegins,
  causedByReader,
  holdHandOff,
  pressOfWrite,
} from "@legion/design/components/focus-place";
import { useHeldThroughAnswer } from "@legion/design/components/held-press";
import { disarm } from "@legion/design/testing/armed-press";
import { realClock, tick } from "@legion/design/testing/fake-clock";
import {
  armedLineIn,
  clickPress,
  inMain,
  landing,
  scrollingNothing,
} from "@legion/design/testing/focus-line";
import { frameAndTasks, nextFrame } from "@legion/design/testing/frames";
import { onlineManager, QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, renderHook } from "@testing-library/react";
import { createElement, type ReactNode, useState } from "react";
import { NETWORK_ERROR_MESSAGE, REQUEST_DEADLINE_MS } from "../api/client";
import { useReadBound } from "../api/read-bound";
import { SEND_DEADLINE_MS } from "../features/writes/keyed-write";

// Dispatch's configured read and write deadlines, exercised with the shared armed-line fixture.
// Each row keeps its own query client and clock; the package's focus rows use their own preload.

// The armed hand-off. A component's own hand-off (`useFocusPlace`, `SelectionBar`) answers a loss
// as the reader's only while a press that armed it is still live (`armHandOff`, armed at a
// component's root by `armOnPress`), and leaves every other loss as the page did before it had any
// hand-off: the focus on the body, and nothing scrolled. Each case is one row of the state table
// of INFRA-3135's t31: the state the press left, the event, and where the focus goes.

/** The labels every line below starts with. */
const LINE = ["One", "Two", "Three"] as const;

/** The read a hold of these rows waits on, as `useReadBound` keys its holds. */
const HELD_READ = ["issues"] as const;

/** A query client of its own for each hook these rows render, so no hold of one row's read is
 *  another's (`useReadBound` keeps its holds with the client). */
function underClient(): (props: { children: ReactNode }) => ReactNode {
  const client = new QueryClient();
  return ({ children }) => createElement(QueryClientProvider, { client }, children);
}

// (dh) Armed, offline, and the press's write held by its hold: the write landed, and its control
// is held through the re-read after it (`useReadBound`), which a paused fetch never answers. The
// hold ends at the request deadline with the network's reason, and the commit that lets the
// control go takes it away: the focus goes to the control now at its place, in that same render.
test("an armed press held offline hands the focus on in the render its hold's end at the request deadline takes its control away", async () => {
  jest.useFakeTimers();
  const online = onlineManager.isOnline();
  const bound = renderHook(() => useReadBound(HELD_READ), { wrapper: underClient() });
  try {
    act(() => onlineManager.setOnline(false));
    const landed = await inMain([], async (main) => {
      const line = armedLineIn(main, { labels: LINE });
      try {
        clickPress(line.button("Two"));
        const press = pressOfWrite();
        line.redraw({ held: ["Two"], labels: LINE });
        // The hold is kept with the query client, whose change draws the hook again, inside `act`.
        let held = Promise.resolve();
        act(() => {
          held = bound.result.current[1](new Promise<never>(() => undefined), press);
        });
        await act(async () => {
          jest.advanceTimersByTime(REQUEST_DEADLINE_MS);
          await held;
        });
        line.redraw({ labels: ["One", "Three"] });
        return { landed: landing(), reason: bound.result.current[0] };
      } finally {
        line.remove();
      }
    });
    expect(landed).toEqual({ landed: "Three", reason: NETWORK_ERROR_MESSAGE });
  } finally {
    act(() => onlineManager.setOnline(online));
    bound.unmount();
    realClock();
  }
});

// (dl) Armed by a press that starts a write, whose control is held through the re-read after the
// write lands (`useReadBound`): a loss inside that read is still the press's, and the focus goes
// to the control now at its place; once the read settles, the hold ends, and a frame and a task
// pass with no loss, the press is disarmed, and a loss after that leaves the focus on the page.
test("an armed press held through its write's re-read causes a loss inside that read, and none a frame and a task after the hold ends", async () => {
  const landed: Record<string, string | null> = {};
  const bound = renderHook(() => useReadBound(HELD_READ), { wrapper: underClient() });
  try {
    for (const when of ["inside the read", "after the read's hold ended"] as const) {
      landed[when] = await inMain([], async (main) => {
        const line = armedLineIn(main, { labels: LINE });
        const reread = Promise.withResolvers<void>();
        try {
          clickPress(line.button("Two"));
          const press = pressOfWrite();
          line.redraw({ held: ["Two"], labels: LINE });
          await frameAndTasks();
          // The write lands, and its `onSuccess` holds the press it began under through the
          // list's read. The hold is kept with the query client, whose change draws the hook
          // again, inside `act`.
          let held = Promise.resolve();
          act(() => {
            held = bound.result.current[1](reread.promise, press);
          });
          for (const _ of [0, 1, 2]) await frameAndTasks();
          if (when === "after the read's hold ended") {
            reread.resolve();
            await act(() => held);
            line.redraw({ labels: LINE });
            await frameAndTasks();
          }
          line.redraw({ labels: ["One", "Three"] });
          reread.resolve();
          await act(() => held);
          return landing();
        } finally {
          line.remove();
        }
      });
    }
  } finally {
    bound.unmount();
  }
  expect(landed).toEqual({ "after the read's hold ended": "the page", "inside the read": "Three" });
});

// (dn) Armed, and a hold on what answers the press that never ends: the press stays armed until
// the write deadline and then the request deadline have passed from it, the longest a write that
// lands within its deadline and then its re-read can take, and no longer. A loss a second short
// of that bound is the press's, and the focus goes to the control now at its place; a refetch
// once the bound has passed, a frame and a task on, is no doing of the reader's.
test("an armed press whose hold never ends is disarmed at its bound, and a later refetch leaves the focus on the page", async () => {
  jest.useFakeTimers();
  const landed: Record<string, string | null> = {};
  try {
    const waits = {
      "a second short of the bound": SEND_DEADLINE_MS + REQUEST_DEADLINE_MS - 1_000,
      "once the bound has passed": SEND_DEADLINE_MS + REQUEST_DEADLINE_MS,
    };
    for (const [named, wait] of Object.entries(waits)) {
      landed[named] = await inMain([], async (main) => {
        const line = armedLineIn(main, { labels: LINE });
        try {
          clickPress(line.button("Two"));
          const answered = holdHandOff();
          jest.advanceTimersByTime(wait);
          // A press its bound ended ends a frame and a task on.
          await nextFrame();
          jest.advanceTimersByTime(0);
          line.redraw({ labels: ["One", "Three"] });
          answered();
          return landing();
        } finally {
          line.remove();
        }
      });
    }
  } finally {
    realClock();
  }
  expect(landed).toEqual({
    "a second short of the bound": "Three",
    "once the bound has passed": "the page",
  });
});

// An action of several writes, as the List's Start next, holds its press through its whole run
// (`holdHandOff`), and each write it begins counts the press's bound from there
// (`actionWriteBegins`). A write begun 50 s after the press keeps the press live past the bound
// counted from the press, until the bound counted from that write, and no longer. A write begun
// once the bound has passed counts nothing: the press ends a frame and a task after the bound,
// as one whose action begins no write does.
test("each write an armed press's action begins counts its bound from there, and one begun past the bound counts nothing", async () => {
  const bound = SEND_DEADLINE_MS + REQUEST_DEADLINE_MS;
  // How long after the press the write begins, and how long after that the update comes.
  const writes: Readonly<Record<string, readonly [number, number]>> = {
    "a write begun 50 s on, a second short of the bound from it": [50_000, bound - 1_000],
    "a write begun 50 s on, once the bound from it has passed": [50_000, bound],
    "a write begun once the bound from the press has passed": [bound, 0],
  };
  jest.useFakeTimers();
  const landed: Record<string, string | null> = {};
  try {
    for (const [named, [begun, after]] of Object.entries(writes)) {
      landed[named] = await inMain([], async (main) => {
        const line = armedLineIn(main, { labels: LINE });
        try {
          clickPress(line.button("Two"));
          const press = pressOfWrite();
          const answered = holdHandOff(press);
          jest.advanceTimersByTime(begun);
          actionWriteBegins(press);
          jest.advanceTimersByTime(after);
          // A press its bound ended ends a frame and a task on.
          await nextFrame();
          jest.advanceTimersByTime(0);
          line.redraw({ labels: ["One", "Three"] });
          answered();
          return landing();
        } finally {
          line.remove();
        }
      });
    }
  } finally {
    realClock();
  }
  expect(landed).toEqual({
    "a write begun 50 s on, a second short of the bound from it": "Three",
    "a write begun 50 s on, once the bound from it has passed": "the page",
    "a write begun once the bound from the press has passed": "the page",
  });
});

/** The writes `TwoWrites` makes, each answered when the case says: A's, the re-read A's landing
 *  holds through, and B's. */
interface TwoWritesAnswers {
  readonly readA: () => Promise<void>;
  readonly writeA: () => Promise<void>;
  readonly writeB: () => Promise<void>;
}

/** Two controls in one root that arms at a press (`ARM_ON_PRESS`), as the Inbox's reading column
 *  draws its card's: A, whose landing holds through the re-read after it (`useReadBound`), as the
 *  card's Unfollow does, and B, held through its answer (`useHeldThroughAnswer`), as the column
 *  head's Snooze is. Each is held while its write is out, and A reads the press its write began
 *  under at its own press (`pressOfWrite`), as a keyed write does in its `onMutate`. */
function TwoWrites({ writes }: { readonly writes: TwoWritesAnswers }): ReactNode {
  const [, holdThrough] = useReadBound(HELD_READ);
  const [pendingA, setPendingA] = useState(false);
  const [pendingB, setPendingB] = useState(false);
  const heldA = useHeldThroughAnswer(pendingA);
  const heldB = useHeldThroughAnswer(pendingB);
  const pressA = () => {
    const press = pressOfWrite();
    setPendingA(true);
    void writes
      .writeA()
      .then(() => holdThrough(writes.readA(), press))
      .then(() => setPendingA(false));
  };
  const pressB = () => {
    setPendingB(true);
    void writes.writeB().then(() => setPendingB(false));
  };
  return createElement(
    "div",
    ARM_ON_PRESS,
    createElement(
      "button",
      { "aria-disabled": heldA || undefined, onClick: pressA, type: "button" },
      "A"
    ),
    createElement(
      "button",
      { "aria-disabled": heldB || undefined, onClick: pressB, type: "button" },
      "B"
    )
  );
}

// Two writes in one root, each from a press of its own: the reader presses A, whose landing holds
// through the re-read after it (`useReadBound`), and then B while A's write is out, which ends A's
// press. A's write lands while B's is out, and its re-read does not settle. That hold is of the
// press A's write began under, which has ended, so it keeps nothing live: B's press ends a frame
// and a task after B's own write lands, as B's alone does, and a loss of B after that is no doing
// of the reader's. A hold that took the press armed as A's answer came, B's, would keep B's press
// live until the re-read's bound, 30 s on.
test("a later press is not kept live by an earlier write's re-read: it ends a frame and a task after its own write lands", async () => {
  const a = Promise.withResolvers<void>();
  const readA = Promise.withResolvers<void>();
  const b = Promise.withResolvers<void>();
  const view = render(
    createElement(TwoWrites, {
      writes: { readA: () => readA.promise, writeA: () => a.promise, writeB: () => b.promise },
    }),
    { wrapper: underClient() }
  );
  const seen: Record<string, boolean> = {};
  jest.useFakeTimers();
  try {
    const buttonB = view.getByRole("button", { name: "B" });
    act(() => view.getByRole("button", { name: "A" }).click());
    await tick(0);
    act(() => buttonB.click());
    await tick(0);
    seen["B pressed"] = causedByReader(buttonB);
    await act(async () => a.resolve());
    await tick(0);
    seen["A's write landed, B's out"] = causedByReader(buttonB);
    await act(async () => b.resolve());
    await tick(0);
    await tick(0);
    seen["a frame and a task after B's write landed"] = causedByReader(buttonB);
    await act(async () => readA.resolve());
    await tick(0);
  } finally {
    disarm();
    realClock();
    view.unmount();
  }
  expect(seen).toEqual({
    "a frame and a task after B's write landed": false,
    "A's write landed, B's out": true,
    "B pressed": true,
  });
});

// (dp) Nothing armed, offline past the request deadline: a control held through a re-read the
// network never answers (`useReadBound`), focused with no press. Its hold ends as its own rule
// says, at the request deadline with the network's reason, and lets the control go, which keeps
// the focus. The update that then takes it away is no press's doing: the focus stays on the
// page, and nothing scrolls.
test("with nothing armed, a hold that ends offline at the request deadline keeps its own rule, and the later loss leaves the focus on the page", async () => {
  jest.useFakeTimers();
  const online = onlineManager.isOnline();
  const bound = renderHook(() => useReadBound(HELD_READ), { wrapper: underClient() });
  try {
    act(() => onlineManager.setOnline(false));
    await scrollingNothing(async () => {
      await inMain([], async (main) => {
        const line = armedLineIn(main, { labels: LINE });
        try {
          const two = line.button("Two");
          two.focus();
          line.redraw({ held: ["Two"], labels: LINE });
          let held = Promise.resolve();
          act(() => {
            held = bound.result.current[1](new Promise<never>(() => undefined), pressOfWrite());
          });
          await act(async () => {
            jest.advanceTimersByTime(REQUEST_DEADLINE_MS);
            await held;
          });
          line.redraw({ labels: LINE });
          expect(bound.result.current[0]).toBe(NETWORK_ERROR_MESSAGE);
          expect(two).toHaveFocus();
          line.redraw({ labels: ["One", "Three"] });
          expect(document.activeElement).toBe(document.body);
        } finally {
          line.remove();
        }
      });
    });
  } finally {
    act(() => onlineManager.setOnline(online));
    bound.unmount();
    realClock();
  }
});
