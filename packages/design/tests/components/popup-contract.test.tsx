import { expect, mock, test } from "bun:test";
import {
  Dialog,
  DialogClose,
  DialogPopup,
  DialogTitle,
  DialogTrigger,
} from "@legion/design/components/Dialog";
import { Menu, MenuItem, MenuPopup, MenuTrigger } from "@legion/design/components/Menu";
import {
  OverlayModalProvider,
  useOverlayFinalFocus,
  usePopupLayerClass,
} from "@legion/design/components/overlay-layer";
import {
  Popover,
  PopoverClose,
  PopoverPopup,
  PopoverTrigger,
} from "@legion/design/components/Popover";
import { Tooltip } from "@legion/design/components/Tooltip";
import { KeymapProvider } from "@legion/design/shell/KeymapProvider";
import { PANEL_ATTRIBUTE, useKeymap } from "@legion/design/shell/keymap";
import { DIALOG_RETURN_ATTRIBUTE } from "@legion/design/shell/useDialog";
import { onFakeClock, tick } from "@legion/design/testing/fake-clock";
import { userOnFakeClock } from "@legion/design/testing/user";
import { LAYERS } from "@legion/design/theme/tokens";
// biome-ignore lint/style/noRestrictedImports: a tooltip popup does not take focus, so user-event cannot target keydown inside it.
import { act, fireEvent, render, renderHook, screen } from "@testing-library/react";
import type { UserEvent } from "@testing-library/user-event";
import type { ReactNode } from "react";

type PopupKind = "menu" | "popover" | "dialog" | "tooltip";
const popupKinds: PopupKind[] = ["menu", "popover", "dialog", "tooltip"];

function Example({ kind, showTrigger = true }: { kind: PopupKind; showTrigger?: boolean }) {
  const successor = (trigger: ReactNode) => (
    <section {...{ [DIALOG_RETURN_ATTRIBUTE]: "" }} tabIndex={-1} data-testid="successor">
      {showTrigger && trigger}
    </section>
  );
  if (kind === "menu")
    return (
      <Menu>
        {successor(<MenuTrigger>Open popup</MenuTrigger>)}
        <MenuPopup aria-label="Contract popup">
          <MenuItem>Popup action</MenuItem>
        </MenuPopup>
      </Menu>
    );
  if (kind === "popover")
    return (
      <Popover>
        {successor(<PopoverTrigger>Open popup</PopoverTrigger>)}
        <PopoverPopup aria-label="Contract popup">
          <PopoverClose>Popup action</PopoverClose>
        </PopoverPopup>
      </Popover>
    );
  if (kind === "dialog")
    return (
      <Dialog>
        {successor(<DialogTrigger>Open popup</DialogTrigger>)}
        <DialogPopup>
          <DialogTitle>Contract popup</DialogTitle>
          <DialogClose>Popup action</DialogClose>
        </DialogPopup>
      </Dialog>
    );
  return (
    <Tooltip content="Contract popup">
      <button type="button">Open popup</button>
    </Tooltip>
  );
}

async function openPopup(user: UserEvent, kind: PopupKind) {
  await user.tab();
  if (kind === "menu") await user.keyboard("{ArrowDown}");
  else if (kind !== "tooltip") await user.keyboard("{Enter}");
  await tick(32, 16);
}

function popupFor(kind: PopupKind) {
  return screen.getByRole(kind === "menu" ? "menu" : kind === "tooltip" ? "tooltip" : "dialog", {
    name: kind === "tooltip" ? undefined : "Contract popup",
  });
}

test.each(popupKinds)(
  "%s carries the shared data-anchored-panel marker and its layer class",
  (kind) =>
    onFakeClock(async () => {
      const user = userOnFakeClock();
      const view = render(<Example kind={kind} />);
      try {
        await openPopup(user, kind);
        const popup = popupFor(kind);
        expect(popup).toHaveAttribute(PANEL_ATTRIBUTE, "");
        expect(popup).toHaveClass(kind === "dialog" ? "z-modal" : "z-popup");
        if (kind !== "dialog") expect(popup.parentElement).toHaveClass("z-popup");
      } finally {
        view.unmount();
      }
    })
);

function PageBindings({ kind, onKey }: { kind: PopupKind; onKey: () => void }) {
  useKeymap("global", [
    { id: "popup-next", keys: "j", label: "Next issue", effect: "moves the reader", run: onKey },
    {
      id: "popup-previous",
      keys: "k",
      label: "Previous issue",
      effect: "moves the reader",
      run: onKey,
    },
  ]);
  return (
    <>
      <Example kind={kind} />
      <button type="button">Page target</button>
    </>
  );
}

test.each(popupKinds)("page j/k shortcuts do nothing for keys pressed inside an open %s", (kind) =>
  onFakeClock(async () => {
    const user = userOnFakeClock();
    const onKey = mock();
    const view = render(
      <KeymapProvider>
        <PageBindings kind={kind} onKey={onKey} />
      </KeymapProvider>
    );
    try {
      await openPopup(user, kind);
      const popup = popupFor(kind);
      // A tooltip does not take focus; dispatch at its real popup node to test the panel contract.
      act(() => {
        fireEvent.keyDown(popup, { key: "j", code: "KeyJ" });
        fireEvent.keyDown(popup, { key: "k", code: "KeyK" });
      });
      await tick(32, 16);
      expect(onKey).not.toHaveBeenCalled();
      await user.keyboard("{Escape}");
      await tick(32, 16);
      act(() => screen.getByRole("button", { name: "Page target" }).focus());
      await user.keyboard("jk");
      await tick(32, 16);
      expect(onKey).toHaveBeenCalledTimes(2);
    } finally {
      view.unmount();
    }
  })
);

test("layer tokens put popups above editor floating bars and keep modal popups below notices", () => {
  expect(LAYERS.popup).toBe(400);
  // Editor floating bars top out at 290; the design package imports no product implementation.
  expect(LAYERS.popup).toBeGreaterThan(290);
  expect(LAYERS.modal).toBe(500);
  expect(LAYERS.modal).toBeGreaterThan(LAYERS.popup);
  expect(LAYERS.popupInModal).toBe(600);
  expect(LAYERS.popupInModal).toBeGreaterThan(LAYERS.modal);
  expect(LAYERS.notice).toBe(700);
  expect(LAYERS.notice).toBeGreaterThan(LAYERS.popupInModal);
});

test.each(["menu", "popover"] as const)(
  "a real %s portal inside a modal carries z-popup-modal on popup and positioner",
  (kind) =>
    onFakeClock(async () => {
      const user = userOnFakeClock();
      const view = render(
        <Dialog>
          <DialogTrigger>Open dialog</DialogTrigger>
          <DialogPopup>
            <DialogTitle>Parent dialog</DialogTitle>
            <Example kind={kind} />
            <DialogClose>Close dialog</DialogClose>
          </DialogPopup>
        </Dialog>
      );
      try {
        await user.click(screen.getByRole("button", { name: "Open dialog" }));
        await tick(32, 16);
        expect(screen.getByRole("dialog", { name: "Parent dialog" })).toHaveClass("z-modal");
        await user.click(screen.getByRole("button", { name: "Open popup" }));
        await tick(32, 16);
        const popup = popupFor(kind);
        expect(popup).toHaveClass("z-popup-modal");
        expect(popup).not.toHaveClass("z-popup");
        expect(popup.parentElement).toHaveClass("z-popup-modal");
      } finally {
        view.unmount();
      }
    })
);

test("Escape closes a menu inside a dialog first, then a second Escape closes the dialog", () =>
  onFakeClock(async () => {
    const user = userOnFakeClock();
    const view = render(
      <Dialog>
        <DialogTrigger>Open dialog</DialogTrigger>
        <DialogPopup>
          <DialogTitle>Parent dialog</DialogTitle>
          <Example kind="menu" />
          <DialogClose>Close dialog</DialogClose>
        </DialogPopup>
      </Dialog>
    );
    try {
      const dialogTrigger = screen.getByRole("button", { name: "Open dialog" });
      await user.click(dialogTrigger);
      await tick(32, 16);
      const menuTrigger = screen.getByRole("button", { name: "Open popup" });
      act(() => menuTrigger.focus());
      await user.keyboard("{ArrowDown}");
      await tick(32, 16);
      expect(screen.getByRole("menuitem", { name: "Popup action" })).toHaveFocus();
      await user.keyboard("{Escape}");
      await tick(32, 16);
      expect(screen.queryByRole("menu")).not.toBeInTheDocument();
      expect(screen.getByRole("dialog", { name: "Parent dialog" })).toBeInTheDocument();
      expect(menuTrigger).toHaveFocus();
      await user.keyboard("{Escape}");
      await tick(32, 16);
      expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
      expect(dialogTrigger).toHaveFocus();
    } finally {
      view.unmount();
    }
  }));

test.each(["menu", "popover", "dialog"] as const)(
  "%s restores its marked successor after its trigger disappears",
  (kind) =>
    onFakeClock(async () => {
      const user = userOnFakeClock();
      const view = render(<Example kind={kind} />);
      try {
        await openPopup(user, kind);
        expect(popupFor(kind)).toBeInTheDocument();
        view.rerender(<Example kind={kind} showTrigger={false} />);
        await user.keyboard("{Escape}");
        await tick(32, 16);
        expect(screen.queryByRole(kind === "menu" ? "menu" : "dialog")).not.toBeInTheDocument();
        expect(screen.getByTestId("successor")).toHaveFocus();
      } finally {
        view.unmount();
      }
    })
);

function LayerProbe() {
  return <output data-testid="layer">{usePopupLayerClass()}</output>;
}

test("the modal provider changes the popup layer without changing its descendants", () => {
  const view = render(<LayerProbe />);
  try {
    expect(screen.getByTestId("layer")).toHaveTextContent("z-popup");
    view.rerender(
      <OverlayModalProvider>
        <LayerProbe />
      </OverlayModalProvider>
    );
    expect(screen.getByTestId("layer")).toHaveTextContent("z-popup-modal");
  } finally {
    view.unmount();
  }
});

test.each([
  {
    name: "a connected explicit target wins over a connected invoker",
    removeInvoker: false,
    removeSuccessor: false,
    explicit: "connected",
    expected: "target",
  },
  {
    name: "a connected invoker requests Base UI default restoration",
    removeInvoker: false,
    removeSuccessor: false,
    explicit: "undefined",
    expected: "default",
  },
  {
    name: "a disconnected explicit target falls back to a connected invoker",
    removeInvoker: false,
    removeSuccessor: false,
    explicit: "disconnected",
    expected: "default",
  },
  {
    name: "a removed invoker falls back to its connected successor",
    removeInvoker: true,
    removeSuccessor: false,
    explicit: "null",
    expected: "successor",
  },
  {
    name: "a disconnected explicit target falls back to the successor",
    removeInvoker: true,
    removeSuccessor: false,
    explicit: "disconnected",
    expected: "successor",
  },
  {
    name: "no remaining invoker or successor requests Base UI default restoration",
    removeInvoker: true,
    removeSuccessor: true,
    explicit: "undefined",
    expected: "default",
  },
])("finalFocus: $name", ({ removeInvoker, removeSuccessor, explicit, expected }) => {
  const successor = document.createElement("section");
  successor.setAttribute(DIALOG_RETURN_ATTRIBUTE, "");
  successor.tabIndex = -1;
  const invoker = document.createElement("button");
  successor.append(invoker);
  const target = document.createElement("button");
  document.body.append(successor);
  if (explicit === "connected") document.body.append(target);
  const restoreFocusTo = mock(() =>
    explicit === "undefined" ? undefined : explicit === "null" ? null : target
  );
  const view = renderHook(({ open }) => useOverlayFinalFocus(open, restoreFocusTo), {
    initialProps: { open: false },
  });
  try {
    act(() => invoker.focus());
    view.rerender({ open: true });
    if (removeInvoker) invoker.remove();
    if (removeSuccessor) successor.remove();
    const finalFocus = view.result.current("keyboard");
    expect(restoreFocusTo).toHaveBeenCalledTimes(1);
    expect(finalFocus).toBe(
      expected === "target" ? target : expected === "successor" ? successor : true
    );
  } finally {
    view.unmount();
    successor.remove();
    target.remove();
  }
});

test("finalFocus captures a new invoker and successor for every opening", () => {
  const first = document.createElement("section");
  const second = document.createElement("section");
  first.setAttribute(DIALOG_RETURN_ATTRIBUTE, "");
  second.setAttribute(DIALOG_RETURN_ATTRIBUTE, "");
  first.tabIndex = -1;
  second.tabIndex = -1;
  const firstInvoker = document.createElement("button");
  const secondInvoker = document.createElement("button");
  first.append(firstInvoker);
  second.append(secondInvoker);
  document.body.append(first, second);
  const view = renderHook(({ open }) => useOverlayFinalFocus(open), {
    initialProps: { open: false },
  });
  try {
    act(() => firstInvoker.focus());
    view.rerender({ open: true });
    firstInvoker.remove();
    expect(view.result.current("keyboard")).toBe(first);
    view.rerender({ open: false });
    act(() => secondInvoker.focus());
    view.rerender({ open: true });
    secondInvoker.remove();
    expect(view.result.current("keyboard")).toBe(second);
  } finally {
    view.unmount();
    first.remove();
    second.remove();
  }
});
