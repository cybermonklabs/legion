import { expect, mock, test } from "bun:test";
import {
  Popover,
  PopoverClose,
  PopoverPopup,
  PopoverTrigger,
} from "@legion/design/components/Popover";
import { onFakeClock, tick } from "@legion/design/testing/fake-clock";
import { userOnFakeClock } from "@legion/design/testing/user";
import { act, render, screen } from "@testing-library/react";
import { useState } from "react";

function Example({
  showTrigger = true,
  keepFocus = false,
  open,
  container,
}: {
  showTrigger?: boolean;
  keepFocus?: boolean;
  open?: boolean;
  container?: HTMLElement;
}) {
  return (
    <>
      <Popover open={open}>
        <section data-dialog-return="" tabIndex={-1} data-testid="successor">
          {showTrigger && <PopoverTrigger>Details</PopoverTrigger>}
        </section>
        <PopoverPopup aria-label="Issue details" container={container} keepFocus={keepFocus}>
          <button type="button">Edit title</button>
          <PopoverClose>Close details</PopoverClose>
        </PopoverPopup>
      </Popover>
      <button type="button">Outside</button>
    </>
  );
}

test("trigger click opens, Escape closes, and focus returns to the trigger", () =>
  onFakeClock(async () => {
    const user = userOnFakeClock();
    const view = render(<Example />);
    try {
      const trigger = screen.getByRole("button", { name: "Details" });
      expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
      await user.click(trigger);
      await tick(0);
      const popup = screen.getByRole("dialog", { name: "Issue details" });
      expect(popup).toBeInTheDocument();
      expect(popup.contains(document.activeElement)).toBe(true);
      await user.keyboard("{Escape}");
      await tick(0);
      expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
      expect(trigger).toHaveFocus();
    } finally {
      view.unmount();
    }
  }));

test("outside press closes an open popover", () =>
  onFakeClock(async () => {
    const user = userOnFakeClock();
    const view = render(<Example />);
    try {
      await user.click(screen.getByRole("button", { name: "Details" }));
      await tick(0);
      expect(screen.getByRole("dialog")).toBeInTheDocument();
      await user.click(screen.getByRole("button", { name: "Outside" }));
      await tick(0);
      expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    } finally {
      view.unmount();
    }
  }));

test("PopoverClose closes and restores focus", () =>
  onFakeClock(async () => {
    const user = userOnFakeClock();
    const view = render(<Example />);
    try {
      const trigger = screen.getByRole("button", { name: "Details" });
      await user.click(trigger);
      await tick(0);
      await user.click(screen.getByRole("button", { name: "Close details" }));
      await tick(0);
      expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
      expect(trigger).toHaveFocus();
    } finally {
      view.unmount();
    }
  }));

test("keepFocus opens from a trigger without taking focus from it", () =>
  onFakeClock(async () => {
    const user = userOnFakeClock();
    const view = render(<Example keepFocus />);
    try {
      const trigger = screen.getByRole("button", { name: "Details" });
      await user.click(trigger);
      await tick(0);
      expect(screen.getByRole("dialog")).toBeInTheDocument();
      expect(trigger).toHaveFocus();
    } finally {
      view.unmount();
    }
  }));

test("keepFocus opens programmatically without taking focus from an external element", () =>
  onFakeClock(async () => {
    const view = render(<Example keepFocus open={false} />);
    try {
      const external = screen.getByRole("button", { name: "Outside" });
      act(() => external.focus());
      view.rerender(<Example keepFocus open />);
      await tick(0);
      expect(screen.getByRole("dialog")).toBeInTheDocument();
      expect(external).toHaveFocus();
    } finally {
      view.unmount();
    }
  }));

test("Escape after removing the trigger returns focus to its marked successor", () =>
  onFakeClock(async () => {
    const user = userOnFakeClock();
    const view = render(<Example />);
    try {
      await user.click(screen.getByRole("button", { name: "Details" }));
      await tick(0);
      view.rerender(<Example showTrigger={false} />);
      await user.keyboard("{Escape}");
      await tick(0);
      expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
      expect(screen.getByTestId("successor")).toHaveFocus();
    } finally {
      view.unmount();
    }
  }));

test("controlled opening and closing report both transitions", () =>
  onFakeClock(async () => {
    const user = userOnFakeClock();
    const onOpenChange = mock();
    function Controlled() {
      const [open, setOpen] = useState(false);
      return (
        <Popover
          open={open}
          onOpenChange={(next, details) => {
            onOpenChange(next, details);
            setOpen(next);
          }}
        >
          <PopoverTrigger>Details</PopoverTrigger>
          <PopoverPopup aria-label="Details">
            <PopoverClose>Close</PopoverClose>
          </PopoverPopup>
        </Popover>
      );
    }
    const view = render(<Controlled />);
    try {
      await user.click(screen.getByRole("button", { name: "Details" }));
      await tick(0);
      expect(screen.getByRole("dialog")).toBeInTheDocument();
      await user.keyboard("{Escape}");
      await tick(0);
      expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
      expect(onOpenChange.mock.calls.map(([next]) => next)).toEqual([true, false]);
    } finally {
      view.unmount();
    }
  }));

test("a canceled open request leaves an uncontrolled popover closed", () =>
  onFakeClock(async () => {
    const user = userOnFakeClock();
    const view = render(
      <Popover onOpenChange={(_next, details) => details.cancel()}>
        <PopoverTrigger>Details</PopoverTrigger>
        <PopoverPopup>Details content</PopoverPopup>
      </Popover>
    );
    try {
      await user.click(screen.getByRole("button", { name: "Details" }));
      await tick(0);
      expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    } finally {
      view.unmount();
    }
  }));

test("a supplied portal container holds the popup DOM and keeps its trigger and Escape focus return", () =>
  onFakeClock(async () => {
    const destination = document.body.appendChild(document.createElement("div"));
    const user = userOnFakeClock();
    const view = render(<Example container={destination} />);
    try {
      const trigger = screen.getByRole("button", { name: "Details" });
      await user.click(trigger);
      await tick(0);
      const popup = screen.getByRole("dialog", { name: "Issue details" });
      expect(destination.contains(popup)).toBe(true);
      expect(view.container.contains(popup)).toBe(false);
      expect(popup.contains(document.activeElement)).toBe(true);
      await user.keyboard("{Escape}");
      await tick(0);
      expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
      expect(trigger).toHaveFocus();
    } finally {
      view.unmount();
      destination.remove();
    }
  }));
