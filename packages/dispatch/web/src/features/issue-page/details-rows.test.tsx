import { expect, test } from "bun:test";
import { act, render } from "@testing-library/react";

import { ISSUE_SIDEBAR_ATTRIBUTE, SidebarRow } from "../issue/IssueSidebar";
import { framesByHand } from "./outline-fixtures";
import { openSidebarRow } from "./sidebar-reach";

test.each(["reader act", "unrelated focus loss"] as const)(
  "the two-frame sidebar opener yields after a %s",
  async (after) => {
    const frames = framesByHand();
    const pressed: string[] = [];
    const tree = (elsewhere = true) => (
      <>
        <button onClick={() => openSidebarRow("Parent")} type="button">
          Open at parent
        </button>
        {elsewhere ? <button type="button">Elsewhere</button> : null}
        <aside {...{ [ISSUE_SIDEBAR_ATTRIBUTE]: "" }}>
          <SidebarRow label="Parent">
            <button onClick={() => pressed.push("parent")} type="button">
              Edit parent
            </button>
          </SidebarRow>
        </aside>
      </>
    );
    const view = render(tree());
    try {
      const source = view.getByRole("button", { name: "Open at parent" });
      act(() => {
        source.focus();
        source.click();
      });
      expect(frames.asked()).toHaveLength(1);
      await frames.run();
      expect(frames.asked()).toHaveLength(1);
      if (after === "reader act") {
        act(() => window.dispatchEvent(new WheelEvent("wheel")));
      } else {
        const elsewhere = view.getByRole("button", { name: "Elsewhere" });
        act(() => elsewhere.focus());
        expect(elsewhere).toHaveFocus();
        view.rerender(tree(false));
        expect(document.body).toHaveFocus();
      }
      await frames.run();
      expect(pressed).toEqual([]);
      expect(document.activeElement, "the expired sidebar opener took the focus").toBe(
        after === "reader act" ? source : document.body
      );
    } finally {
      view.unmount();
      frames.restore();
    }
  }
);

test("the two-frame sidebar opener keeps its own-act landing and passes over links and refused controls", async () => {
  const frames = framesByHand();
  const pressed: string[] = [];
  const view = render(
    <>
      <button onClick={() => openSidebarRow("Parent")} type="button">
        Open at parent
      </button>
      <aside {...{ [ISSUE_SIDEBAR_ATTRIBUTE]: "" }}>
        <SidebarRow label="Parent">
          <a href="/issues/CORE-2">Parent</a>
          <button aria-disabled="true" onClick={() => pressed.push("refused")} type="button">
            Saving parent
          </button>
          <button
            onClick={(event) => {
              pressed.push("parent");
              event.currentTarget.focus();
            }}
            type="button"
          >
            Edit parent
          </button>
        </SidebarRow>
      </aside>
    </>
  );
  try {
    const source = view.getByRole("button", { name: "Open at parent" });
    act(() => {
      source.focus();
      source.click();
    });
    await frames.run();
    await frames.run();
    expect(pressed).toEqual(["parent"]);
    expect(view.getByRole("button", { name: "Edit parent" })).toHaveFocus();
  } finally {
    view.unmount();
    frames.restore();
  }
});
