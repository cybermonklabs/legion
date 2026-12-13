import { expect, mock, test } from "bun:test";
import { Checkbox } from "@legion/design/components/Checkbox";
import { Chip, FoundationChip } from "@legion/design/components/FoundationChip";
import { Radio, RadioGroup } from "@legion/design/components/Radio";
import { Switch } from "@legion/design/components/Switch";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

test("Checkbox Space toggles the mark and preserves focus", async () => {
  const user = userEvent.setup();
  const change = mock();
  const view = render(<Checkbox label="Notify" onCheckedChange={change} />);
  try {
    const checkbox = screen.getByRole("checkbox", { name: "Notify" });
    await user.tab();
    expect(checkbox).toHaveFocus();
    expect(checkbox).not.toBeChecked();
    await user.keyboard(" ");
    expect(checkbox).toBeChecked();
    expect(checkbox).toHaveFocus();
    expect(change).toHaveBeenCalledTimes(1);
    await user.keyboard(" ");
    expect(checkbox).not.toBeChecked();
  } finally {
    view.unmount();
  }
});

test("the Checkbox label toggles the same target", async () => {
  const user = userEvent.setup();
  const view = render(<Checkbox label="Notify" />);
  try {
    const byLabel = screen.getByLabelText("Notify");
    expect(byLabel).toBe(screen.getByRole("checkbox", { name: "Notify" }));
    await user.click(screen.getByText("Notify"));
    expect(byLabel).toBeChecked();
    await user.click(screen.getByText("Notify"));
    expect(byLabel).not.toBeChecked();
  } finally {
    view.unmount();
  }
});

test.each([
  { key: "ArrowDown", from: "alpha", expected: "Beta" },
  { key: "ArrowUp", from: "beta", expected: "Alpha" },
  { key: "ArrowRight", from: "alpha", expected: "Beta" },
  { key: "ArrowLeft", from: "beta", expected: "Alpha" },
])("Radio $key moves focus and selection to $expected", async ({ key, from, expected }) => {
  const user = userEvent.setup();
  const view = render(
    <RadioGroup defaultValue={from} aria-label="Delivery">
      <Radio value="alpha" label="Alpha" />
      <Radio value="beta" label="Beta" />
    </RadioGroup>
  );
  try {
    await user.tab();
    await user.keyboard(`{${key}}`);
    const selected = screen.getByRole("radio", { name: expected });
    expect(screen.getByLabelText(expected)).toBe(selected);
    expect(selected).toHaveFocus();
    expect(selected).toBeChecked();
    expect(
      screen.getAllByRole("radio").filter((radio) => radio.getAttribute("aria-checked") === "true")
    ).toHaveLength(1);
  } finally {
    view.unmount();
  }
});

test.each([" ", "{Enter}"])("Switch toggles with %s", async (key) => {
  const user = userEvent.setup();
  const view = render(<Switch label="Notifications" />);
  try {
    const control = screen.getByRole("switch", { name: "Notifications" });
    await user.tab();
    expect(control).toHaveFocus();
    await user.keyboard(key);
    expect(control).toBeChecked();
    await user.keyboard(key);
    expect(control).not.toBeChecked();
  } finally {
    view.unmount();
  }
});

test("the Switch label toggles the same target", async () => {
  const user = userEvent.setup();
  const view = render(<Switch label="Notifications" />);
  try {
    const byLabel = screen.getByLabelText("Notifications");
    expect(byLabel).toBe(screen.getByRole("switch", { name: "Notifications" }));
    await user.click(screen.getByText("Notifications"));
    expect(byLabel).toBeChecked();
  } finally {
    view.unmount();
  }
});

test("FoundationChip press and remove are separate actions, and Chip is its alias", async () => {
  const user = userEvent.setup();
  const press = mock();
  const remove = mock();
  const view = render(
    <FoundationChip selected onPress={press} onRemove={remove} removeLabel="Remove urgent">
      Urgent
    </FoundationChip>
  );
  try {
    expect(Chip).toBe(FoundationChip);
    const chip = screen.getByRole("button", { name: "Urgent" });
    expect(chip).toHaveAttribute("aria-pressed", "true");
    await user.click(chip);
    expect(press).toHaveBeenCalledTimes(1);
    expect(remove).not.toHaveBeenCalled();
    await user.click(screen.getByRole("button", { name: "Remove urgent" }));
    expect(remove).toHaveBeenCalledTimes(1);
    expect(press).toHaveBeenCalledTimes(1);
  } finally {
    view.unmount();
  }
});

test("a held FoundationChip blocks both actions without removing their Tab stops", async () => {
  const user = userEvent.setup();
  const press = mock();
  const remove = mock();
  const view = render(
    <FoundationChip held onPress={press} onRemove={remove} removeLabel="Remove urgent">
      Urgent
    </FoundationChip>
  );
  try {
    for (const button of screen.getAllByRole("button")) {
      await user.tab();
      expect(button).toHaveFocus();
      expect(button).not.toBeDisabled();
      expect(button).toHaveAttribute("aria-disabled", "true");
      await user.keyboard("{Enter}");
      await user.click(button);
    }
    expect(press).not.toHaveBeenCalled();
    expect(remove).not.toHaveBeenCalled();
  } finally {
    view.unmount();
  }
});

test.each(["neutral", "accent", "attention", "danger", "success", "progress", "merged"] as const)(
  "FoundationChip draws the %s tone with a full-radius meta label",
  (tone) => {
    const view = render(<FoundationChip tone={tone}>Label</FoundationChip>);
    try {
      const chip = screen.getByText("Label");
      expect(chip).toHaveAttribute("data-tone", tone);
      expect(chip).toHaveClass(
        "rounded-full",
        "type-meta",
        tone === "neutral" ? "text-text" : `text-${tone}`
      );
      expect(screen.queryByRole("button")).not.toBeInTheDocument();
    } finally {
      view.unmount();
    }
  }
);
