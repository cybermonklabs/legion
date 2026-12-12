import { expect, test } from "bun:test";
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

test("each opening stage waits for a frame and then its own task", async () => {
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
      for (const expected of [
        [true, false, false],
        [true, true, false],
        [true, true, true],
      ]) {
        const before = stages.length;
        await tick(0);
        expect(stages).toHaveLength(before);
        await frames.run();
        expect(stages).toHaveLength(before);
        await tick(0);
        expect(stages.at(-1)).toEqual(expected);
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
