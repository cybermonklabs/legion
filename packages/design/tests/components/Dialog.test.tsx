import { expect, mock, test } from "bun:test";
import {
  Dialog,
  DialogClose,
  DialogDescription,
  DialogPopup,
  DialogTitle,
  DialogTrigger,
} from "@legion/design/components/Dialog";
import { Menu, MenuItem, MenuPopup, MenuTrigger } from "@legion/design/components/Menu";
import {
  Popover,
  PopoverClose,
  PopoverPopup,
  PopoverTrigger,
} from "@legion/design/components/Popover";
import { KeymapProvider } from "@legion/design/shell/KeymapProvider";
import { useKeymap } from "@legion/design/shell/keymap";
import { onFakeClock, tick } from "@legion/design/testing/fake-clock";
import { userOnFakeClock } from "@legion/design/testing/user";
import { render, screen, within } from "@testing-library/react";
import { useRef, useState } from "react";

function Example({
  showTrigger = true,
  restoreFocusTo,
  irreversible = false,
}: {
  showTrigger?: boolean;
  restoreFocusTo?: () => HTMLElement | null | undefined;
  irreversible?: boolean;
}) {
  const cancelRef = useRef<HTMLButtonElement>(null);
  return (
    <Dialog restoreFocusTo={restoreFocusTo}>
      <section data-dialog-return="" tabIndex={-1} data-testid="successor">
        {showTrigger && <DialogTrigger>Delete issue</DialogTrigger>}
      </section>
      <DialogPopup irreversible={irreversible} cancelRef={cancelRef}>
        <DialogTitle>Delete this issue?</DialogTitle>
        <DialogDescription>This removes the issue permanently.</DialogDescription>
        <button type="button">Delete permanently</button>
        <DialogClose ref={cancelRef}>Cancel</DialogClose>
      </DialogPopup>
    </Dialog>
  );
}

test("opening focuses inside, Escape closes, and focus returns to the invoker", () =>
  onFakeClock(async () => {
    const user = userOnFakeClock();
    const view = render(<Example />);
    try {
      const trigger = screen.getByRole("button", { name: "Delete issue" });
      await user.click(trigger);
      await tick(0);
      const popup = screen.getByRole("dialog", { name: "Delete this issue?" });
      expect(popup).toHaveAccessibleDescription("This removes the issue permanently.");
      expect(popup.contains(document.activeElement)).toBe(true);
      await user.keyboard("{Escape}");
      await tick(0);
      expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
      expect(trigger).toHaveFocus();
    } finally {
      view.unmount();
    }
  }));

test("an irreversible dialog initially focuses Cancel, not its destructive first button", () =>
  onFakeClock(async () => {
    const user = userOnFakeClock();
    const view = render(<Example irreversible />);
    try {
      await user.click(screen.getByRole("button", { name: "Delete issue" }));
      await tick(0);
      expect(screen.getByRole("button", { name: "Cancel" })).toHaveFocus();
      expect(screen.getByRole("button", { name: "Delete permanently" })).not.toHaveFocus();
      await user.click(screen.getByRole("button", { name: "Cancel" }));
      await tick(0);
      expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
      expect(screen.getByRole("button", { name: "Delete issue" })).toHaveFocus();
    } finally {
      view.unmount();
    }
  }));

test("an explicit initialFocus ref is forwarded for a reversible dialog", () =>
  onFakeClock(async () => {
    const user = userOnFakeClock();
    function ExplicitFocus() {
      const target = useRef<HTMLButtonElement>(null);
      return (
        <Dialog>
          <DialogTrigger>Open</DialogTrigger>
          <DialogPopup initialFocus={target}>
            <DialogTitle>Choose an action</DialogTitle>
            <button type="button">First</button>
            <DialogClose ref={target}>Cancel</DialogClose>
          </DialogPopup>
        </Dialog>
      );
    }
    const view = render(<ExplicitFocus />);
    try {
      await user.click(screen.getByRole("button", { name: "Open" }));
      await tick(0);
      expect(screen.getByRole("button", { name: "Cancel" })).toHaveFocus();
    } finally {
      view.unmount();
    }
  }));

function PageBindings({ onKey }: { onKey: () => void }) {
  useKeymap("global", [
    {
      id: "dialog-page-key",
      keys: "j",
      label: "Next issue",
      effect: "moves the reader",
      inEditable: true,
      run: onKey,
    },
  ]);
  return <Example />;
}

test("DIALOG_SCOPE masks page useKeymap bindings even when they opt into editable targets", () =>
  onFakeClock(async () => {
    const user = userOnFakeClock();
    const onKey = mock();
    const view = render(
      <KeymapProvider>
        <PageBindings onKey={onKey} />
      </KeymapProvider>
    );
    try {
      await user.click(screen.getByRole("button", { name: "Delete issue" }));
      await tick(0);
      await user.keyboard("j");
      await tick(0);
      expect(onKey).not.toHaveBeenCalled();
      await user.keyboard("{Escape}");
      await tick(0);
      await user.keyboard("j");
      expect(onKey).toHaveBeenCalledTimes(1);
    } finally {
      view.unmount();
    }
  }));

test("a removed invoker returns focus to its marked successor on Escape", () =>
  onFakeClock(async () => {
    const user = userOnFakeClock();
    const view = render(<Example />);
    try {
      await user.click(screen.getByRole("button", { name: "Delete issue" }));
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

test("restoreFocusTo wins over the removed invoker's still-connected successor", () =>
  onFakeClock(async () => {
    const user = userOnFakeClock();
    const target = document.createElement("button");
    target.textContent = "Next issue";
    document.body.append(target);
    const restoreFocusTo = mock(() => target);
    const view = render(<Example restoreFocusTo={restoreFocusTo} />);
    try {
      await user.click(screen.getByRole("button", { name: "Delete issue" }));
      await tick(0);
      view.rerender(<Example showTrigger={false} restoreFocusTo={restoreFocusTo} />);
      await user.keyboard("{Escape}");
      await tick(0);
      expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
      expect(restoreFocusTo).toHaveBeenCalled();
      expect(target).toHaveFocus();
      expect(screen.getByTestId("successor")).not.toHaveFocus();
    } finally {
      view.unmount();
      target.remove();
    }
  }));

test.each(["menu", "popover"])("a %s inside a dialog automatically uses z-popup-modal", (kind) =>
  onFakeClock(async () => {
    const user = userOnFakeClock();
    const view = render(
      <Dialog>
        <DialogTrigger>Open dialog</DialogTrigger>
        <DialogPopup>
          <DialogTitle>Issue actions</DialogTitle>
          {kind === "menu" ? (
            <Menu>
              <MenuTrigger>More actions</MenuTrigger>
              <MenuPopup aria-label="Nested popup">
                <MenuItem>Archive</MenuItem>
              </MenuPopup>
            </Menu>
          ) : (
            <Popover>
              <PopoverTrigger>More actions</PopoverTrigger>
              <PopoverPopup aria-label="Nested popup">
                <PopoverClose>Close details</PopoverClose>
              </PopoverPopup>
            </Popover>
          )}
          <DialogClose>Close dialog</DialogClose>
        </DialogPopup>
      </Dialog>
    );
    try {
      await user.click(screen.getByRole("button", { name: "Open dialog" }));
      await tick(0);
      const dialog = screen.getByRole("dialog", { name: "Issue actions" });
      expect(dialog).toHaveClass("z-modal");
      await user.click(within(dialog).getByRole("button", { name: "More actions" }));
      await tick(32, 16);
      const popup = screen.getByRole(kind === "menu" ? "menu" : "dialog", { name: "Nested popup" });
      expect(popup).toHaveClass("z-popup-modal");
      expect(popup).not.toHaveClass("z-popup");
      expect(popup.parentElement).toHaveClass("z-popup-modal");
    } finally {
      view.unmount();
    }
  })
);

test("controlled state reports opening and closing and updates from its owner", () =>
  onFakeClock(async () => {
    const user = userOnFakeClock();
    const onOpenChange = mock();
    function Controlled() {
      const [open, setOpen] = useState(false);
      return (
        <Dialog
          open={open}
          onOpenChange={(next, details) => {
            onOpenChange(next, details);
            setOpen(next);
          }}
        >
          <DialogTrigger>Open</DialogTrigger>
          <DialogPopup>
            <DialogTitle>Controlled dialog</DialogTitle>
            <DialogClose>Close</DialogClose>
          </DialogPopup>
        </Dialog>
      );
    }
    const view = render(<Controlled />);
    try {
      await user.click(screen.getByRole("button", { name: "Open" }));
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

test("a nonmodal dialog leaves outside controls available while keeping its popups above its frame", () =>
  onFakeClock(async () => {
    const user = userOnFakeClock();
    const view = render(
      <>
        <Dialog modal={false}>
          <DialogTrigger>Open</DialogTrigger>
          <DialogPopup>
            <DialogTitle>Nonmodal</DialogTitle>
            <Popover>
              <PopoverTrigger>Details</PopoverTrigger>
              <PopoverPopup aria-label="Details">
                <PopoverClose>Close details</PopoverClose>
              </PopoverPopup>
            </Popover>
            <DialogClose>Close</DialogClose>
          </DialogPopup>
        </Dialog>
        <button type="button">Outside</button>
      </>
    );
    try {
      await user.click(screen.getByRole("button", { name: "Open" }));
      await tick(0);
      expect(screen.getByRole("button", { name: "Outside" })).toBeInTheDocument();
      await user.click(screen.getByRole("button", { name: "Details" }));
      await tick(0);
      expect(screen.getByRole("dialog", { name: "Details" })).toHaveClass("z-popup-modal");
    } finally {
      view.unmount();
    }
  }));

test("a left sheet stands against the left edge at full height, not centred", () =>
  onFakeClock(async () => {
    const user = userOnFakeClock();
    const view = render(
      <Dialog>
        <DialogTrigger>Open navigation</DialogTrigger>
        <DialogPopup aria-label="Navigation" placement="left">
          <DialogClose>Close</DialogClose>
        </DialogPopup>
      </Dialog>
    );
    try {
      await user.click(screen.getByRole("button", { name: "Open navigation" }));
      await tick(0);
      const sheet = screen.getByRole("dialog", { name: "Navigation" });
      expect(sheet).toHaveClass("fixed", "inset-y-0", "left-0", "h-dvh", "rounded-none", "z-modal");
      expect(sheet).not.toHaveClass("left-1/2");
      expect(sheet).not.toHaveClass("top-1/2");
      expect(sheet).not.toHaveClass("-translate-x-1/2");
      expect(sheet).not.toHaveClass("-translate-y-1/2");
      await user.keyboard("{Escape}");
      await tick(0);
      expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
      expect(screen.getByRole("button", { name: "Open navigation" })).toHaveFocus();
    } finally {
      view.unmount();
    }
  }));
