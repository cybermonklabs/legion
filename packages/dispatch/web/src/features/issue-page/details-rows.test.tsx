import { expect, test } from "bun:test";
import { act, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { framesByHand } from "../../__tests__/held-frames";
import { DETAILS_ROW_ATTRIBUTE } from "./details-rows";
import { Opener } from "./details-rows-fixture";
import { DETAILS_ATTRIBUTE, type MarginDrawer, MarginSlotProvider } from "./margin-slot";

test("the opener passes over a control of its row that refuses a press with aria-disabled", async () => {
  const pressed: string[] = [];
  const drawer: MarginDrawer = {
    closedByReader: () => false,
    open: false,
    setOpen: () => {},
    setPage: () => {},
  };
  const view = render(
    <MarginSlotProvider drawer={drawer}>
      <aside {...{ [DETAILS_ATTRIBUTE]: "" }}>
        <div {...{ [DETAILS_ROW_ATTRIBUTE]: "labels" }}>
          <button aria-disabled="true" onClick={() => pressed.push("refused")} type="button">
            Saving labels
          </button>
          <button onClick={() => pressed.push("usable")} type="button">
            Retry
          </button>
        </div>
      </aside>
      <Opener row="labels" />
      <Opener press row="labels" />
    </MarginSlotProvider>
  );
  try {
    const usable = view.getByRole("button", { name: "Retry" });
    view.getByRole("button", { name: "Open at labels" }).click();
    await waitFor(() =>
      expect(document.activeElement, "the opener focused a control that refuses a press").toBe(
        usable
      )
    );
    view.getByRole("button", { name: "Press at labels" }).click();
    await waitFor(() =>
      expect(pressed, "the opener pressed a control that refuses a press").toEqual(["usable"])
    );
  } finally {
    view.unmount();
  }
});

test("a reader who moves to another field before the opener's frames keeps the focus and the words typed there", async () => {
  const user = userEvent.setup();
  const drawer: MarginDrawer = {
    closedByReader: () => false,
    open: false,
    setOpen: () => {},
    setPage: () => {},
  };
  const view = render(
    <MarginSlotProvider drawer={drawer}>
      <aside {...{ [DETAILS_ATTRIBUTE]: "" }}>
        <div {...{ [DETAILS_ROW_ATTRIBUTE]: "route" }}>
          <input aria-label="Messages go to" />
        </div>
      </aside>
      <input aria-label="Elsewhere" />
      <Opener row="route" />
    </MarginSlotProvider>
  );
  const frames = framesByHand();
  try {
    await user.click(screen.getByRole("button", { name: "Open at route" }));
    const elsewhere = screen.getByRole<HTMLInputElement>("textbox", { name: "Elsewhere" });
    await user.click(elsewhere);
    await user.keyboard("ab");
    await frames.run();
    await frames.run();
    expect(document.activeElement, "the opener's frames took the focus from the other field").toBe(
      elsewhere
    );
    expect(elsewhere.value).toBe("ab");
  } finally {
    frames.restore();
    view.unmount();
  }
});

test.each(["reader act", "unrelated focus loss"] as const)(
  "the two-frame Details opener yields after a %s",
  async (after) => {
    const frames = framesByHand();
    const view = render(
      <div>
        <Opener row="collaborators" />
        <button type="button">Elsewhere</button>
        <div {...{ [DETAILS_ROW_ATTRIBUTE]: "collaborators" }}>
          <button type="button">Collaborators</button>
        </div>
      </div>
    );
    try {
      const source = view.getByRole("button", { name: "Open at collaborators" });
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
        elsewhere.remove();
        expect(document.body).toHaveFocus();
      }
      await frames.run();
      expect(document.activeElement, "the expired Details opener took the focus").toBe(
        after === "reader act" ? source : document.body
      );
    } finally {
      view.unmount();
      frames.restore();
    }
  }
);

test("the two-frame Details opener keeps its own-act landing while the reader stays", async () => {
  const frames = framesByHand();
  const view = render(
    <>
      <Opener row="collaborators" />
      <div {...{ [DETAILS_ROW_ATTRIBUTE]: "collaborators" }}>
        <button type="button">Collaborators</button>
      </div>
    </>
  );
  try {
    const source = view.getByRole("button", { name: "Open at collaborators" });
    act(() => {
      source.focus();
      source.click();
    });
    await frames.run();
    await frames.run();
    expect(view.getByRole("button", { name: "Collaborators" })).toHaveFocus();
  } finally {
    view.unmount();
    frames.restore();
  }
});
