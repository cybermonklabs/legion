import { expect, mock, test } from "bun:test";
import { Dialog, DialogPopup, DialogTitle } from "@legion/design/components/Dialog";
import {
  Select,
  SelectGroup,
  SelectGroupLabel,
  SelectItem,
  SelectPopup,
  SelectTrigger,
  SelectValue,
} from "@legion/design/components/Select";
import { onFakeClock, tick } from "@legion/design/testing/fake-clock";
import { userOnFakeClock } from "@legion/design/testing/user";
import { act, render, screen } from "@testing-library/react";

const OPTIONS = ["Alpha", "Bravo", "Charlie"];

function Example({ onValueChange = () => {} }: { onValueChange?: (value: string | null) => void }) {
  return (
    <>
      <Select defaultValue="Bravo" onValueChange={onValueChange}>
        <SelectTrigger aria-label="Priority">
          <SelectValue />
        </SelectTrigger>
        <SelectPopup>
          <SelectGroup>
            <SelectGroupLabel>Priorities</SelectGroupLabel>
            {OPTIONS.map((value) => (
              <SelectItem key={value} value={value}>
                {value}
              </SelectItem>
            ))}
          </SelectGroup>
        </SelectPopup>
      </Select>
      <button type="button">After select</button>
    </>
  );
}

for (const method of ["click", "ArrowDown"] as const) {
  test(`${method} opens a listbox trigger on the anchored popup layer`, () =>
    onFakeClock(async () => {
      const user = userOnFakeClock();
      const view = render(<Example />);
      try {
        const trigger = screen.getByRole("combobox", { name: "Priority" });
        expect(trigger).toHaveAttribute("aria-haspopup", "listbox");
        expect(trigger).toHaveAttribute("aria-expanded", "false");
        if (method === "click") await user.click(trigger);
        else {
          act(() => trigger.focus());
          await user.keyboard("{ArrowDown}");
        }
        await tick(0);
        expect(trigger).toHaveAttribute("aria-expanded", "true");
        const popup = screen.getByRole("listbox");
        expect(popup).toHaveAttribute("data-anchored-panel", "");
        expect(popup).toHaveClass("z-popup");
        expect(screen.getByRole("group", { name: "Priorities" })).toBeInTheDocument();
      } finally {
        view.unmount();
      }
    }));
}

const NAVIGATION_ROWS = [
  { keys: "{Home}", highlighted: "Alpha" },
  { keys: "{End}", highlighted: "Charlie" },
  { keys: "c", highlighted: "Charlie" },
  { keys: "{ArrowDown}", highlighted: "Charlie" },
  { keys: "{ArrowUp}", highlighted: "Alpha" },
  { keys: "{End}{ArrowDown}", highlighted: "Charlie" },
  { keys: "{Home}{ArrowUp}", highlighted: "Alpha" },
];
for (const { keys, highlighted } of NAVIGATION_ROWS) {
  test(`open select ${keys} highlights ${highlighted} without committing`, () =>
    onFakeClock(async () => {
      const user = userOnFakeClock();
      const onValueChange = mock();
      const view = render(<Example onValueChange={onValueChange} />);
      try {
        await user.click(screen.getByRole("combobox", { name: "Priority" }));
        await tick(0);
        await user.keyboard(keys);
        await tick(0);
        expect(screen.getByRole("option", { name: highlighted })).toHaveAttribute(
          "data-highlighted"
        );
        expect(screen.getByRole("option", { name: "Bravo" })).toHaveAttribute(
          "aria-selected",
          "true"
        );
        expect(onValueChange).not.toHaveBeenCalled();
      } finally {
        view.unmount();
      }
    }));
}

test("Enter commits the highlighted option and restores trigger focus", () =>
  onFakeClock(async () => {
    const user = userOnFakeClock();
    const onValueChange = mock();
    const view = render(<Example onValueChange={onValueChange} />);
    try {
      const trigger = screen.getByRole("combobox", { name: "Priority" });
      await user.click(trigger);
      await tick(0);
      await user.keyboard("{End}{Enter}");
      await tick(0);
      expect(onValueChange).toHaveBeenCalledWith("Charlie", expect.anything());
      expect(trigger).toHaveTextContent("Charlie");
      expect(screen.queryByRole("listbox")).not.toBeInTheDocument();
      expect(trigger).toHaveFocus();
    } finally {
      view.unmount();
    }
  }));

for (const key of ["Escape", "Tab"] as const) {
  test(`${key} closes without committing the browsed option`, () =>
    onFakeClock(async () => {
      const user = userOnFakeClock();
      const onValueChange = mock();
      const view = render(<Example onValueChange={onValueChange} />);
      try {
        const trigger = screen.getByRole("combobox", { name: "Priority" });
        await user.click(trigger);
        await tick(0);
        await user.keyboard(`{End}{${key}}`);
        await tick(0);
        expect(screen.queryByRole("listbox")).not.toBeInTheDocument();
        expect(trigger).toHaveTextContent("Bravo");
        expect(onValueChange).not.toHaveBeenCalled();
      } finally {
        view.unmount();
      }
    }));
}

test("a dialog's select popup uses the modal popup layer", () =>
  onFakeClock(async () => {
    const user = userOnFakeClock();
    const view = render(
      <Dialog defaultOpen>
        <DialogPopup>
          <DialogTitle>Edit issue</DialogTitle>
          <Example />
        </DialogPopup>
      </Dialog>
    );
    try {
      await tick(0);
      await user.click(screen.getByRole("combobox", { name: "Priority" }));
      await tick(0);
      expect(screen.getByRole("listbox")).toHaveClass("z-popup-modal");
      expect(screen.getByRole("listbox")).toHaveAttribute("data-anchored-panel", "");
    } finally {
      view.unmount();
    }
  }));
