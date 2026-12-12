import { expect, jest, test } from "bun:test";
import { act, render } from "@testing-library/react";

import { onFakeClock, tick } from "../../__tests__/fake-clock";
import {
  DetailsHold,
  type MarginDrawerControls,
  type MarginDrawerPage,
  MarginSlotProvider,
  useDetailsDrawn,
  useMarginDrawerControls,
  useMarginDrawerOpen,
  useMarginDrawerPage,
} from "./margin-slot";
import { framesByHand } from "./outline-fixtures";

const PAGE: MarginDrawerPage = {
  chrome: {},
  leaveFocusOnNextOpen: () => undefined,
  routeItem: () => undefined,
  takesLeaveFocus: () => false,
  words: { close: "Close", details: "Details" },
};

test("drawer readers render only when their selected open state or page changes", () => {
  const hold = new DetailsHold();
  const draws = { controls: 0, open: 0, page: 0 };
  let controls: MarginDrawerControls | undefined;
  let open: boolean | undefined;
  let page: MarginDrawerPage | undefined;
  function Controls(): null {
    draws.controls += 1;
    controls = useMarginDrawerControls();
    return null;
  }
  function Open(): null {
    draws.open += 1;
    open = useMarginDrawerOpen();
    return null;
  }
  function Page(): null {
    draws.page += 1;
    page = useMarginDrawerPage();
    return null;
  }
  const view = render(
    <MarginSlotProvider held={{ hold, issue: "CORE-1" }}>
      <Controls />
      <Open />
      <Page />
    </MarginSlotProvider>
  );
  try {
    const initial = { ...draws };
    const commands = controls;
    act(() => hold.setPage(PAGE));
    expect(page).toBe(PAGE);
    expect(draws).toEqual({ ...initial, page: initial.page + 1 });
    const beforeOpen = { ...draws };
    act(() => hold.setOpen("CORE-1", true));
    expect(open).toBe(true);
    expect(controls).toBe(commands);
    expect(draws).toEqual({ ...beforeOpen, open: beforeOpen.open + 1 });
    const beforeClose = { ...draws };
    act(() => hold.setOpen("CORE-1", false));
    expect(open).toBe(false);
    expect(draws).toEqual({ ...beforeClose, open: beforeClose.open + 1 });
  } finally {
    view.unmount();
  }
});

test("a cached opening paints rows, history and parts separately after ack", async () => {
  await onFakeClock(async () => {
    const hold = new DetailsHold();
    const frames = framesByHand();
    const stages: boolean[][] = [];
    let openDraws = 0;
    function Stages(): null {
      const rows = useDetailsDrawn("rows");
      const history = useDetailsDrawn("history");
      const parts = useDetailsDrawn("parts");
      stages.push([rows, history, parts]);
      return null;
    }
    function Open(): null {
      useMarginDrawerOpen();
      openDraws += 1;
      return null;
    }
    const view = render(
      <MarginSlotProvider held={{ hold, issue: "CORE-1" }}>
        <Stages />
        <Open />
      </MarginSlotProvider>
    );
    try {
      act(() => hold.setOpen("CORE-1", true, "reader", true));
      const pressDraws = openDraws;
      expect(stages).toEqual([[false, false, false]]);
      // Rows wait for the ack frame and a task, history for a task of its own after the rows
      // commit, and parts for the history's frame and a task.
      for (const [expected, framed] of [
        [[true, false, false], true],
        [[true, true, false], false],
        [[true, true, true], true],
      ] as const) {
        const before = stages.length;
        if (framed) {
          await tick(0);
          expect(stages).toHaveLength(before);
          await frames.run();
          expect(stages).toHaveLength(before);
        } else {
          expect(frames.asked(), "history waited for the rows' frame").toEqual([]);
        }
        await tick(0);
        expect(stages.at(-1)).toEqual([...expected]);
        expect(stages).toHaveLength(before + 1);
        expect(openDraws).toBe(pressDraws);
      }
    } finally {
      act(() => hold.setOpen("CORE-1", false));
      view.unmount();
      frames.restore();
    }
  });
});

test.each(["all settle", "first answer bound", "no answer bound"] as const)(
  "opening reads hold their sections until %s without another notification task",
  async (how) => {
    await onFakeClock(async () => {
      const hold = new DetailsHold();
      const frames = framesByHand();
      const first = Promise.withResolvers<void>();
      const last = Promise.withResolvers<void>();
      let starts = 0;
      const stop = hold.subscribeReads(() => {
        const opening = hold.held().opening;
        if (opening?.readsReady !== true || opening.drawn !== 0 || starts > 0) return;
        starts += 1;
        for (const section of ["rows", "history"] as const) {
          hold.holdRead(opening, section, first.promise);
          hold.holdRead(opening, section, last.promise);
        }
      });
      try {
        hold.setOpen("CORE-1", true, "reader", true);
        expect(starts).toBe(0);
        await tick(0);
        expect(starts).toBe(1);
        expect(hold.held().opening?.drawn).toBe(0);
        await frames.run();
        expect(hold.held().opening?.drawn).toBe(0);
        await tick(0);
        if (how === "no answer bound") {
          await tick(117, 1);
          expect(hold.held().opening?.drawn).toBe(0);
          // One step alone: tick's last round of 0 ms would run the history's own task too.
          await act(async () => jest.advanceTimersByTime(1));
        } else {
          await act(async () => first.resolve());
          expect(hold.held().opening?.drawn).toBe(0);
          if (how === "all settle") {
            await act(async () => last.reject(new Error("read failed")));
          } else {
            await tick(78, 1);
            expect(hold.held().opening?.drawn).toBe(0);
            await act(async () => jest.advanceTimersByTime(1));
          }
        }
        expect(hold.held().opening?.drawn).toBe(1);
        await act(async () => {
          first.resolve();
          last.resolve();
        });
        expect(hold.held().opening?.drawn).toBe(1);
        expect(frames.asked(), "history waited for the rows' frame").toEqual([]);
        await tick(0);
        expect(hold.held().opening?.drawn).toBe(2);
        await frames.run();
        expect(hold.held().opening?.drawn).toBe(2);
        await tick(0);
        expect(hold.held().opening?.drawn).toBe(3);
      } finally {
        hold.setOpen("CORE-1", false);
        stop();
        frames.restore();
      }
    });
  }
);

test.each(["close", "navigation", "takeover"] as const)(
  "a %s cancels opening read bounds and ignores late answers",
  async (how) => {
    await onFakeClock(async () => {
      const hold = new DetailsHold();
      const frames = framesByHand();
      const first = Promise.withResolvers<void>();
      const last = Promise.withResolvers<void>();
      const stop = hold.subscribeReads(() => {
        const opening = hold.held().opening;
        if (opening?.readsReady !== true || opening.drawn !== 0) return;
        hold.holdRead(opening, "rows", first.promise);
        hold.holdRead(opening, "history", last.promise);
      });
      try {
        hold.setOpen("CORE-1", true, "reader", true);
        await frames.run();
        await tick(0);
        await act(async () => first.resolve());
        if (how === "close") hold.setOpen("CORE-1", false);
        else if (how === "navigation") hold.follow("CORE-2");
        else hold.setOpen("CORE-1", true);
        const held = hold.held();
        await act(async () => last.resolve());
        await tick(200, 1);
        expect(hold.held()).toBe(held);
        expect(frames.asked()).toEqual([]);
      } finally {
        hold.setOpen("CORE-1", false);
        stop();
        frames.restore();
      }
    });
  }
);

test.each(["rows", "history"] as const)(
  "%s can answer first without waiting for or drawing the other section",
  async (firstSection) => {
    await onFakeClock(async () => {
      const hold = new DetailsHold();
      const frames = framesByHand();
      const first = Promise.withResolvers<void>();
      const last = Promise.withResolvers<void>();
      const lastSection = firstSection === "rows" ? "history" : "rows";
      let starts = 0;
      const stop = hold.subscribeReads(() => {
        const opening = hold.held().opening;
        if (!opening?.readsReady || starts > 0) return;
        starts += 1;
        hold.holdRead(opening, firstSection, first.promise);
        hold.holdRead(opening, lastSection, last.promise);
      });
      try {
        hold.setOpen("CORE-1", true, "reader", true);
        await tick(0);
        await act(async () => first.resolve());
        expect(starts).toBe(1);
        expect(hold.held().opening?.drawn, "an answer drew before ack painted").toBe(0);
        await frames.run();
        expect(hold.held().opening?.drawn, "an answer drew inside the ack frame").toBe(0);
        await tick(0);
        expect(hold.held().opening?.[firstSection]).toBe(true);
        expect(hold.held().opening?.[lastSection]).toBe(false);
        expect(hold.held().opening?.drawn).toBe(1);
        await act(async () => last.resolve());
        expect(hold.held().opening?.drawn, "both sections committed in one task").toBe(1);
        expect(frames.asked(), "the second section waited for the first one's frame").toEqual([]);
        await tick(0);
        expect(hold.held().opening?.rows).toBe(true);
        expect(hold.held().opening?.history).toBe(true);
        expect(hold.held().opening?.drawn).toBe(2);
        await frames.run();
        expect(hold.held().opening?.drawn).toBe(2);
        await tick(0);
        expect(hold.held().opening?.drawn).toBe(3);
      } finally {
        hold.setOpen("CORE-1", false);
        stop();
        frames.restore();
      }
    });
  }
);

test.each(["resolves", "rejects"] as const)(
  "a required read holds its section past both bounds until it %s, then commits at once",
  async (how) => {
    await onFakeClock(async () => {
      const hold = new DetailsHold();
      const frames = framesByHand();
      const required = Promise.withResolvers<void>();
      const other = Promise.withResolvers<void>();
      let starts = 0;
      const stop = hold.subscribeReads(() => {
        const opening = hold.held().opening;
        if (opening?.readsReady !== true || opening.drawn !== 0 || starts > 0) return;
        starts += 1;
        hold.holdRead(opening, "history", other.promise);
        hold.holdRead(opening, "history", required.promise, true);
      });
      try {
        hold.setOpen("CORE-1", true, "reader", true);
        await tick(0);
        await frames.run();
        await tick(0);
        expect(starts).toBe(1);
        expect(hold.held().opening?.rows, "rows held nothing, yet waited").toBe(true);
        // The other read's answer starts the 80 ms bound; the 120 ms one runs from the reads.
        await act(async () => other.resolve());
        await tick(200, 1);
        expect(
          hold.held().opening?.history,
          "a bound committed history while its required read was out"
        ).toBe(false);
        expect(hold.held().opening?.drawn).toBe(1);
        if (how === "resolves") await act(async () => required.resolve());
        else await act(async () => required.reject(new Error("read failed")));
        expect(hold.held().opening?.history, "history waited past its required read").toBe(true);
        expect(hold.held().opening?.drawn).toBe(2);
        await frames.run();
        await tick(0);
        expect(hold.held().opening?.drawn).toBe(3);
      } finally {
        hold.setOpen("CORE-1", false);
        stop();
        frames.restore();
      }
    });
  }
);

test("a required read that answers first leaves the rest of its section 40 ms", async () => {
  await onFakeClock(async () => {
    const hold = new DetailsHold();
    const frames = framesByHand();
    const required = Promise.withResolvers<void>();
    const other = Promise.withResolvers<void>();
    let starts = 0;
    const stop = hold.subscribeReads(() => {
      const opening = hold.held().opening;
      if (opening?.readsReady !== true || opening.drawn !== 0 || starts > 0) return;
      starts += 1;
      hold.holdRead(opening, "history", required.promise, true);
      hold.holdRead(opening, "history", other.promise);
    });
    try {
      hold.setOpen("CORE-1", true, "reader", true);
      await tick(0);
      await frames.run();
      await tick(0);
      expect(hold.held().opening?.drawn).toBe(1);
      await act(async () => required.resolve());
      await tick(38, 1);
      expect(hold.held().opening?.history, "history went before its 40 ms").toBe(false);
      await act(async () => jest.advanceTimersByTime(1));
      expect(hold.held().opening?.history, "history waited past its 40 ms").toBe(true);
      expect(hold.held().opening?.drawn).toBe(2);
    } finally {
      hold.setOpen("CORE-1", false);
      stop();
      frames.restore();
    }
  });
});

test("the press queues read starters before React listeners and notifies no render subscriber", async () => {
  await onFakeClock(async () => {
    const hold = new DetailsHold();
    const frames = framesByHand();
    const order: string[] = [];
    const stopReads = hold.subscribeReads(() => {
      if (hold.held().opening?.readsReady) order.push("reads");
    });
    const stop = hold.subscribe(() => {
      order.push("render");
      window.setTimeout(() => queueMicrotask(() => order.push("effects")), 0);
    });
    try {
      hold.setOpen("CORE-1", true, "reader", true);
      expect(order).toEqual(["render"]);
      await tick(0);
      expect(order).toEqual(["render", "reads", "effects"]);
      expect(hold.held().opening?.drawn).toBe(0);
    } finally {
      hold.setOpen("CORE-1", false);
      stop();
      stopReads();
      frames.restore();
    }
  });
});
