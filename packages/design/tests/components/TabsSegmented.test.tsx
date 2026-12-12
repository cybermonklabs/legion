import { expect, mock, test } from "bun:test";
import { Tab, TabList, TabPanel, Tabs } from "@legion/design/components/FoundationTabs";
import { Segmented, SegmentedItem } from "@legion/design/components/Segmented";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

const navigation = [
  { key: "ArrowRight", expected: "Three" },
  { key: "ArrowLeft", expected: "One" },
  { key: "Home", expected: "One" },
  { key: "End", expected: "Three" },
];

test.each(navigation)(
  "Tabs $key focuses and activates $expected and its panel",
  async ({ key, expected }) => {
    const user = userEvent.setup();
    const view = render(
      <Tabs defaultValue="two">
        <TabList aria-label="Views">
          <Tab value="one">One</Tab>
          <Tab value="two">Two</Tab>
          <Tab value="three">Three</Tab>
        </TabList>
        <TabPanel value="one">First panel</TabPanel>
        <TabPanel value="two">Second panel</TabPanel>
        <TabPanel value="three">Third panel</TabPanel>
      </Tabs>
    );
    try {
      expect(screen.getByRole("tablist", { name: "Views" })).toBeInTheDocument();
      await user.tab();
      expect(screen.getByRole("tab", { name: "Two" })).toHaveFocus();
      await user.keyboard(`{${key}}`);
      const selected = screen.getByRole("tab", { name: expected });
      expect(selected).toHaveFocus();
      expect(selected).toHaveAttribute("aria-selected", "true");
      expect(
        screen.getAllByRole("tab").filter((tab) => tab.getAttribute("aria-selected") === "true")
      ).toHaveLength(1);
      const panel = screen.getByRole("tabpanel", { name: expected });
      expect(panel).toHaveTextContent(expected === "One" ? "First panel" : "Third panel");
      expect(selected).toHaveAttribute("aria-controls", panel.id);
      expect(panel).toHaveAttribute("aria-labelledby", selected.id);
    } finally {
      view.unmount();
    }
  }
);

/** The element whose id a tab's `aria-controls` names in the live document, or null. */
function controlledPanel(tab: HTMLElement): HTMLElement | null {
  const id = tab.getAttribute("aria-controls");
  return id === null ? null : document.getElementById(id);
}

/** Tab One's panel, shown, under the caller's id or, without one, the id Base UI generates. */
function SelectedPanel({ panelId }: { panelId?: string }) {
  return (
    <Tabs defaultValue="one">
      <TabList aria-label="Views">
        <Tab value="one">One</Tab>
        <Tab value="two">Two</Tab>
      </TabList>
      <TabPanel id={panelId} value="one">
        First panel
      </TabPanel>
    </Tabs>
  );
}

/** Two tabs with ids of their own, `selected` chosen, and one panel under `panelValue` or none. */
function MovablePanel({ selected, panelValue }: { selected: string; panelValue?: string }) {
  return (
    <Tabs value={selected}>
      <TabList aria-label="Views">
        <Tab id="views-one-tab" value="one">
          One
        </Tab>
        <Tab id="views-two-tab" value="two">
          Two
        </Tab>
      </TabList>
      {panelValue === undefined ? null : (
        <TabPanel id="views-panel" value={panelValue}>
          Panel
        </TabPanel>
      )}
    </Tabs>
  );
}

test("Tabs links explicit Tab and Panel ids both ways through arrow selection", async () => {
  const user = userEvent.setup();
  const view = render(
    <Tabs defaultValue="one">
      <TabList aria-label="Views">
        <Tab id="views-one-tab" value="one">
          One
        </Tab>
        <Tab id="views-two-tab" value="two">
          Two
        </Tab>
      </TabList>
      <TabPanel id="views-one-panel" value="one">
        First panel
      </TabPanel>
      <TabPanel id="views-two-panel" value="two">
        Second panel
      </TabPanel>
    </Tabs>
  );
  try {
    const one = screen.getByRole("tab", { name: "One" });
    const first = screen.getByRole("tabpanel", { name: "One" });
    expect(one).toHaveAttribute("id", "views-one-tab");
    expect(first).toHaveAttribute("id", "views-one-panel");
    expect(one.getAttribute("aria-controls")).toBe("views-one-panel");
    expect(first).toHaveAttribute("aria-labelledby", "views-one-tab");
    await user.tab();
    expect(one).toHaveFocus();
    await user.keyboard("{ArrowRight}");
    const two = screen.getByRole("tab", { name: "Two" });
    expect(two).toHaveFocus();
    expect(two).toHaveAttribute("aria-selected", "true");
    const second = screen.getByRole("tabpanel", { name: "Two" });
    expect(second).toHaveTextContent("Second panel");
    expect(second).toHaveAttribute("id", "views-two-panel");
    expect(two.getAttribute("aria-controls")).toBe("views-two-panel");
    expect(second).toHaveAttribute("aria-labelledby", "views-two-tab");
  } finally {
    view.unmount();
  }
});

test("Tabs follows the selected panel's id from A to B and back to a generated id", () => {
  const view = render(<SelectedPanel panelId="views-panel-a" />);
  try {
    const tab = screen.getByRole("tab", { name: "One" });
    const panel = screen.getByRole("tabpanel", { name: "One" });
    expect(panel).toHaveAttribute("id", "views-panel-a");
    expect(controlledPanel(tab)).toBe(panel);

    // Each change reaches the panel already mounted and registered, never a new one.
    view.rerender(<SelectedPanel panelId="views-panel-b" />);
    expect(screen.getByRole("tabpanel", { name: "One" })).toBe(panel);
    expect(panel).toHaveAttribute("id", "views-panel-b");
    expect(controlledPanel(tab)).toBe(panel);

    view.rerender(<SelectedPanel />);
    expect(screen.getByRole("tabpanel", { name: "One" })).toBe(panel);
    expect(panel.id).not.toBe("");
    expect(panel.id).not.toBe("views-panel-b");
    expect(controlledPanel(tab)).toBe(panel);
  } finally {
    view.unmount();
  }
});

test("Tabs drops a tab's panel link when its panel unmounts", () => {
  const view = render(<MovablePanel selected="one" panelValue="one" />);
  try {
    const one = screen.getByRole("tab", { name: "One" });
    expect(one.getAttribute("aria-controls")).toBe("views-panel");
    // No other panel takes value one, so only the registration's cleanup can drop the link.
    view.rerender(<MovablePanel selected="one" />);
    expect(document.getElementById("views-panel")).toBeNull();
    expect(one).not.toHaveAttribute("aria-controls");
  } finally {
    view.unmount();
  }
});

test("Tabs drops a tab's panel link when its panel moves to another value", () => {
  const view = render(<MovablePanel selected="one" panelValue="one" />);
  try {
    const one = screen.getByRole("tab", { name: "One" });
    const two = screen.getByRole("tab", { name: "Two" });
    const panel = screen.getByRole("tabpanel", { name: "One" });
    expect(one.getAttribute("aria-controls")).toBe("views-panel");
    // The selection moves with the panel, so it stays shown, and no other panel takes value
    // one: only the registration's cleanup can drop tab One's link.
    view.rerender(<MovablePanel selected="two" panelValue="two" />);
    expect(screen.getByRole("tabpanel", { name: "Two" })).toBe(panel);
    expect(one).not.toHaveAttribute("aria-controls");
    expect(two.getAttribute("aria-controls")).toBe("views-panel");
    expect(panel).toHaveAttribute("aria-labelledby", "views-two-tab");
  } finally {
    view.unmount();
  }
});

test.each(navigation)(
  "Segmented $key roves to $expected and Space makes it the only selection",
  async ({ key, expected }) => {
    const user = userEvent.setup();
    const view = render(
      <Segmented defaultValue="two" aria-label="Density">
        <SegmentedItem value="one">One</SegmentedItem>
        <SegmentedItem value="two">Two</SegmentedItem>
        <SegmentedItem value="three">Three</SegmentedItem>
      </Segmented>
    );
    try {
      await user.click(screen.getByRole("button", { name: "Two" }));
      expect(screen.getByRole("button", { name: "Two" })).toHaveFocus();
      await user.keyboard(`{${key}}`);
      const target = screen.getByRole("button", { name: expected });
      expect(target).toHaveFocus();
      await user.keyboard(" ");
      expect(target).toHaveAttribute("aria-pressed", "true");
      expect(
        screen
          .getAllByRole("button")
          .filter((button) => button.getAttribute("aria-pressed") === "true")
      ).toHaveLength(1);
      expect(screen.getAllByRole("button").filter((button) => button.tabIndex === 0)).toHaveLength(
        1
      );
    } finally {
      view.unmount();
    }
  }
);

test("Segmented Enter selects once and a repeated press cannot clear the selection", async () => {
  const user = userEvent.setup();
  const change = mock();
  const view = render(
    <Segmented defaultValue="one" onValueChange={change} aria-label="Density">
      <SegmentedItem value="one">One</SegmentedItem>
      <SegmentedItem value="two">Two</SegmentedItem>
    </Segmented>
  );
  try {
    await user.tab();
    await user.keyboard("{ArrowRight}{Enter}");
    const target = screen.getByRole("button", { name: "Two" });
    expect(target).toHaveAttribute("aria-pressed", "true");
    expect(change).toHaveBeenCalledTimes(1);
    expect(change.mock.calls[0]?.[0]).toBe("two");
    await user.keyboard("{Enter}");
    expect(target).toHaveAttribute("aria-pressed", "true");
    expect(change).toHaveBeenCalledTimes(1);
  } finally {
    view.unmount();
  }
});
