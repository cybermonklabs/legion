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
    } finally {
      view.unmount();
    }
  }
);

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
