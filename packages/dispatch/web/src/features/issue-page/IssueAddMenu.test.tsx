import { expect, spyOn, test } from "bun:test";
import { act, render } from "@testing-library/react";
import { type ReactNode, useRef } from "react";

import { onFakeClock, tick } from "../../__tests__/fake-clock";
import { issue } from "../margin/margin-fixture";
import { addPriorityControlName } from "../priorities/IssuePriorityLine";
import { IssueAddMenu } from "./IssueAddMenu";
import {
  DETAILS_STAGES,
  DetailsHold,
  MarginSlotProvider,
  useDetailsDrawn,
  useDetailsWhole,
  useMarginDrawerOpen,
} from "./margin-slot";
import { framesByHand } from "./outline-fixtures";
import { PROPERTY_LABELS } from "./page-structure";
import { CONTROL_LABELS } from "./page-words";

// Only Advances has a reachable control; Parent and Route already have values.
const DETAILS = { ...issue, parent: "CORE-2", route: "role:controller" };

function Panel(): ReactNode {
  const panel = useRef<HTMLDivElement>(null);
  const open = useMarginDrawerOpen();
  const rows = useDetailsDrawn("rows");
  const whole = useDetailsWhole();
  return (
    <div data-details-staging={open && !whole ? (rows ? "rows" : "") : undefined} ref={panel}>
      <button aria-label={addPriorityControlName(issue.key)} type="button">
        Add a priority
      </button>
      <IssueAddMenu
        drawerBox={null}
        isClosed={false}
        issue={DETAILS}
        onOpenField={() => undefined}
        panel={panel}
      />
    </div>
  );
}

test("Add holds mutation rescans until the final stage paints, then catches up", async () => {
  await onFakeClock(async () => {
    const hold = new DetailsHold();
    const frames = framesByHand();
    const view = render(
      <MarginSlotProvider held={{ hold, issue: issue.key }}>
        <Panel />
      </MarginSlotProvider>
    );
    const visibility = spyOn(Element.prototype, "checkVisibility");
    try {
      expect(view.queryByRole("button", { name: CONTROL_LABELS.add })).not.toBeNull();
      const control = view.getByRole("button", { name: addPriorityControlName(issue.key) });
      act(() => hold.setOpen(issue.key, true, "reader", true));
      await act(async () => {
        control.className = "changed";
      });
      expect(visibility).not.toHaveBeenCalled();
      await act(async () => control.setAttribute("aria-disabled", "true"));
      expect(view.queryByRole("button", { name: CONTROL_LABELS.add })).not.toBeNull();
      for (const stage of DETAILS_STAGES) {
        await frames.run();
        await tick(0);
        if (stage === "history") await frames.run();
      }
      expect(view.queryByRole("button", { name: CONTROL_LABELS.add })).not.toBeNull();
      expect(visibility).not.toHaveBeenCalled();
      await frames.run();
      await tick(0);
      expect(view.queryByRole("button", { name: CONTROL_LABELS.add })).toBeNull();
      await act(async () => control.removeAttribute("aria-disabled"));
      expect(view.queryByRole("button", { name: CONTROL_LABELS.add })).not.toBeNull();
      expect(visibility).toHaveBeenCalled();
    } finally {
      view.unmount();
      hold.setOpen(issue.key, false);
      visibility.mockRestore();
      frames.restore();
    }
  });
});

test("opening Add refreshes its entries immediately during staging without reading visibility", async () => {
  await onFakeClock(async () => {
    const hold = new DetailsHold();
    const frames = framesByHand();
    const view = render(
      <MarginSlotProvider held={{ hold, issue: issue.key }}>
        <Panel />
      </MarginSlotProvider>
    );
    const visibility = spyOn(Element.prototype, "checkVisibility");
    try {
      const add = view.getByRole("button", { name: CONTROL_LABELS.add });
      const control = view.getByRole("button", { name: addPriorityControlName(issue.key) });
      act(() => hold.setOpen(issue.key, true, "reader", true));
      await act(async () => control.setAttribute("aria-disabled", "true"));
      expect(view.queryByRole("button", { name: CONTROL_LABELS.add })).toBe(add);
      act(() => add.click());
      expect(view.queryByRole("button", { name: CONTROL_LABELS.add })).toBeNull();
      expect(view.queryByRole("menu")).toBeNull();
      expect(visibility).not.toHaveBeenCalled();
    } finally {
      view.unmount();
      hold.setOpen(issue.key, false);
      visibility.mockRestore();
      frames.restore();
    }
  });
});

test("closing during staging cancels its catch-up and resumes control rescans while shut", async () => {
  await onFakeClock(async () => {
    const hold = new DetailsHold();
    const frames = framesByHand();
    const view = render(
      <MarginSlotProvider held={{ hold, issue: issue.key }}>
        <Panel />
      </MarginSlotProvider>
    );
    try {
      const control = view.getByRole("button", { name: addPriorityControlName(issue.key) });
      act(() => hold.setOpen(issue.key, true, "reader", true));
      await act(async () => control.setAttribute("aria-disabled", "true"));
      act(() => hold.setOpen(issue.key, false));
      expect(view.queryByRole("button", { name: CONTROL_LABELS.add })).toBeNull();
      await act(async () => control.removeAttribute("aria-disabled"));
      expect(view.queryByRole("button", { name: CONTROL_LABELS.add })).not.toBeNull();
      expect(frames.asked()).toEqual([]);
    } finally {
      view.unmount();
      hold.setOpen(issue.key, false);
      frames.restore();
    }
  });
});

test("an Add entry completes staging before reaching its control and preserves menu focus", async () => {
  await onFakeClock(async () => {
    const hold = new DetailsHold();
    const frames = framesByHand();
    const view = render(
      <MarginSlotProvider held={{ hold, issue: issue.key }}>
        <Panel />
      </MarginSlotProvider>
    );
    const control = view.getByRole("button", { name: addPriorityControlName(issue.key) });
    const press = spyOn(control, "click");
    const visibility = spyOn(Element.prototype, "checkVisibility");
    try {
      act(() => hold.setOpen(issue.key, true, "reader", true));
      act(() => view.getByRole("button", { name: CONTROL_LABELS.add }).click());
      const entry = view.getByRole("menuitem", { name: PROPERTY_LABELS.advances });
      expect(entry).toHaveFocus();
      expect(visibility).not.toHaveBeenCalled();
      act(() => entry.click());
      expect(hold.held().opening?.drawn).toBe(DETAILS_STAGES.length);
      expect(control.parentElement?.hasAttribute("data-details-staging")).toBe(false);
      expect(press).not.toHaveBeenCalled();
      await frames.run();
      expect(press).not.toHaveBeenCalled();
      await frames.run();
      expect(press).toHaveBeenCalledTimes(1);
    } finally {
      view.unmount();
      hold.setOpen(issue.key, false);
      press.mockRestore();
      visibility.mockRestore();
      frames.restore();
    }
  });
});
