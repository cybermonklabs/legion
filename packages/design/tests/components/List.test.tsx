import { expect, mock, test } from "bun:test";
import { List } from "@legion/design/components/List";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

const items = [
  { value: "one", label: "One" },
  { value: "two", label: "Two" },
  { value: "three", label: "Three" },
];

const moves = [
  { state: "middle", selected: "two", key: "ArrowDown", expected: "Three" },
  { state: "middle", selected: "two", key: "ArrowUp", expected: "One" },
  { state: "middle", selected: "two", key: "Home", expected: "One" },
  { state: "middle", selected: "two", key: "End", expected: "Three" },
  { state: "last", selected: "three", key: "ArrowDown", expected: "One" },
  { state: "first", selected: "one", key: "ArrowUp", expected: "Three" },
];

test.each(moves)(
  "List in $state, $key moves the active row to $expected",
  async ({ selected, key, expected }) => {
    const user = userEvent.setup();
    const view = render(<List items={items} defaultValue={selected} aria-label="Views" />);
    try {
      expect(screen.getByRole("listbox", { name: "Views" })).toBeInTheDocument();
      await user.tab();
      await user.keyboard(`{${key}}`);
      expect(screen.getByRole("option", { name: expected })).toHaveFocus();
      expect(screen.getAllByRole("option").filter((option) => option.tabIndex === 0)).toHaveLength(
        1
      );
      const previous = screen.getByRole("option", {
        name: items.find((item) => item.value === selected)?.label,
      });
      expect(previous).toHaveAttribute("aria-selected", "true");
    } finally {
      view.unmount();
    }
  }
);

test.each([" ", "{Enter}"])(
  "List %s selects the active row and moves the selected mark",
  async (key) => {
    const user = userEvent.setup();
    const change = mock();
    const view = render(
      <List items={items} defaultValue="one" onValueChange={change} aria-label="Views" />
    );
    try {
      const one = screen.getByRole("option", { name: "One" });
      const two = screen.getByRole("option", { name: "Two" });
      const mark = "[data-selected-mark]";
      expect(one.querySelector(mark)).not.toBeNull();
      await user.tab();
      await user.keyboard("{ArrowDown}");
      expect(two).toHaveFocus();
      expect(two).toHaveAttribute("aria-selected", "false");
      await user.keyboard(key);
      expect(two).toHaveAttribute("aria-selected", "true");
      expect(one).toHaveAttribute("aria-selected", "false");
      expect(two.querySelector(mark)).not.toBeNull();
      expect(one.querySelector(mark)).toBeNull();
      expect(change).toHaveBeenCalledWith("two");
    } finally {
      view.unmount();
    }
  }
);

test("click selects a row and a controlled value retains ownership of the mark", async () => {
  const user = userEvent.setup();
  const change = mock();
  const view = render(<List items={items} value="one" onValueChange={change} aria-label="Views" />);
  try {
    const two = screen.getByRole("option", { name: "Two" });
    await user.click(two);
    expect(two).toHaveFocus();
    expect(change).toHaveBeenCalledWith("two");
    expect(screen.getByRole("option", { name: "One" })).toHaveAttribute("aria-selected", "true");
    view.rerender(<List items={items} value="two" onValueChange={change} aria-label="Views" />);
    expect(two).toHaveAttribute("aria-selected", "true");
  } finally {
    view.unmount();
  }
});
