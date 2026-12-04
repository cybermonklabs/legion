import { expect, test } from "bun:test";
import { act, render, waitFor } from "@testing-library/react";
import { type ReactNode, useState } from "react";

import { PropertySection } from "./details-leaves";
import { DETAILS_ROW_ATTRIBUTE } from "./details-rows";
import { Opener } from "./details-rows-fixture";
import { DETAILS_ATTRIBUTE, type MarginDrawer, MarginSlotProvider } from "./margin-slot";
import { MARGIN_SECTION_NAMES, type MarginSection } from "./page-structure";
import type { MarginSections } from "./useMarginSections";

/** A closed Details drawer holding a closed Development section with its Labels row, wired to
 *  `PropertySection`'s own request listener, so pressing the opener opens both the drawer and
 *  the section and brings focus to the Labels row's control. */
function ClosedDetailsWithLabels(): ReactNode {
  const [drawerOpen, setDrawerOpen] = useState(false);
  const [drawerBox, setDrawerBox] = useState<HTMLElement | null>(null);
  const [closed, setClosed] = useState<readonly MarginSection[]>(["development"]);
  const drawer: MarginDrawer = { open: drawerOpen, setOpen: setDrawerOpen, setPage: () => {} };
  const sections: MarginSections = {
    isOpen: (section) => !closed.includes(section),
    toggle: (section) =>
      setClosed((current) =>
        current.includes(section)
          ? current.filter((name) => name !== section)
          : [...current, section]
      ),
  };
  return (
    <MarginSlotProvider drawer={drawer}>
      <aside {...{ [DETAILS_ATTRIBUTE]: "" }} hidden={!drawerOpen} ref={setDrawerBox}>
        <PropertySection drawerBox={drawerBox} name="development" sections={sections}>
          <div {...{ [DETAILS_ROW_ATTRIBUTE]: "labels" }}>
            <button type="button">Add a label</button>
          </div>
        </PropertySection>
      </aside>
      <Opener row="labels" />
    </MarginSlotProvider>
  );
}

// A row inside a closed section of Details is hidden, and takes no focus, until its section
// opens, so the opener asks Details for the row - an event on the drawer's aside, with the row as
// its detail - before it looks for the row two frames on.
test("the opener asks Details for its row before it looks for the row", async () => {
  const view = render(<ClosedDetailsWithLabels />);
  try {
    const aside = view.container.querySelector(`aside[${DETAILS_ATTRIBUTE}]`);
    if (aside === null) throw new Error("the case drew no Details aside");
    const heading = view.getByRole("button", {
      hidden: true,
      name: MARGIN_SECTION_NAMES.development,
    });
    expect(aside).toHaveAttribute("hidden");
    expect(heading).toHaveAttribute("aria-expanded", "false");

    act(() => {
      view.getByRole("button", { name: "Open at labels" }).click();
    });
    expect(aside, "the opener did not open Details").not.toHaveAttribute("hidden");
    // Sent at the press itself, before the two frames in which the opener looks for the row.
    expect(heading, "the opener did not open Development for its Labels row").toHaveAttribute(
      "aria-expanded",
      "true"
    );
    const addLabel = view.getByRole("button", { name: "Add a label" });
    expect(addLabel, "the Labels row is still hidden").toBeVisible();
    await waitFor(() => expect(addLabel).toHaveFocus());
  } finally {
    view.unmount();
  }
});

// The page's controls refuse a press with `aria-disabled` while their write is out, rather than
// turn disabled, so such a control still takes the focus and a click. The opener passes over it
// as it does a disabled one, and focuses or presses the row's first control that takes a press.
test("the opener passes over a control of its row that refuses a press with aria-disabled", async () => {
  const pressed: string[] = [];
  const drawer: MarginDrawer = { open: false, setOpen: () => {}, setPage: () => {} };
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
