import { expect, test } from "bun:test";
import { Dialog, DialogPopup } from "@legion/design/ui";
import { act, type RenderResult, render } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useLayoutEffect, useRef, useState } from "react";

import { afterFrameAndTasks } from "../../__tests__/frames";
import { closeUnderDialogs } from "../../components/panel-nesting";
import { KeymapProvider } from "./KeymapProvider";
import { DIALOG_SCOPE, useKeymap } from "./keymap";
import { dialogOpen, dialogOpenWithin, useDialog, usePackageDialog } from "./useDialog";

const measured: (string | null)[] = [];

function Rename({ children, onClose }: { children?: ReactNode; onClose: () => void }) {
  const name = useRef<HTMLInputElement>(null);
  const dialog = usePackageDialog({ initialFocusRef: name, onClose });
  const element = dialog.element;
  useLayoutEffect(() => {
    measured.push(element?.getAttribute("aria-label") ?? null);
  }, [element]);
  return (
    <Dialog {...dialog.root}>
      <DialogPopup {...dialog.popup} aria-label="Rename">
        <input aria-label="Name" ref={name} />
        <button type="button">Save</button>
        {children}
      </DialogPopup>
    </Dialog>
  );
}

function Page({
  children,
  onClose = () => undefined,
  onShortcut = () => undefined,
}: {
  children?: ReactNode;
  onClose?: () => void;
  onShortcut?: () => void;
}) {
  const [open, setOpen] = useState(false);
  useKeymap("global", [
    { effect: "moves the reader", id: "test.go", keys: "g", label: "Go", run: onShortcut },
  ]);
  return (
    <>
      <button onClick={() => setOpen(true)} type="button">
        Open rename
      </button>
      {open && (
        <Rename
          onClose={() => {
            onClose();
            setOpen(false);
          }}
        >
          {children}
        </Rename>
      )}
    </>
  );
}

async function openRename(view: RenderResult) {
  const user = userEvent.setup();
  await user.click(view.getByRole("button", { name: "Open rename" }));
  await act(afterFrameAndTasks);
  return user;
}

test("a package dialog is in the register that dialogOpen reads while it is open, and leaves it when it closes", async () => {
  let closes = 0;
  const view = render(
    <KeymapProvider>
      <Page onClose={() => (closes += 1)} />
    </KeymapProvider>
  );
  expect(dialogOpen()).toBe(false);
  const user = await openRename(view);
  const popup = view.getByRole("dialog", { name: "Rename" });
  expect(dialogOpen()).toBe(true);
  expect(dialogOpenWithin([popup.parentElement])).toBe(true);
  expect(document.activeElement).toBe(view.getByRole("textbox", { name: "Name" }));
  await user.keyboard("{Escape}");
  await act(afterFrameAndTasks);
  expect(closes).toBe(1);
  expect(view.queryByRole("dialog")).toBeNull();
  expect(dialogOpen()).toBe(false);
  expect(document.activeElement).toBe(view.getByRole("button", { name: "Open rename" }));
  view.unmount();
});

function DialogKey({ onPress }: { onPress: () => void }) {
  useKeymap(DIALOG_SCOPE, [
    { effect: "moves nothing", id: "test.quote", keys: "q", label: "Quote", run: onPress },
  ]);
  return null;
}

test("a package dialog hands out its popup for a layout effect once the popup is drawn", async () => {
  measured.length = 0;
  const view = render(
    <KeymapProvider>
      <Page />
    </KeymapProvider>
  );
  await openRename(view);
  expect(measured).toEqual([null, "Rename"]);
  view.unmount();
});

function Controlled({ open }: { open: boolean }) {
  const dialog = usePackageDialog({ onClose: () => undefined, open });
  return (
    <Dialog {...dialog.root}>
      <DialogPopup {...dialog.popup} aria-label="Held">
        <button type="button">Inside</button>
      </DialogPopup>
    </Dialog>
  );
}

test("a package dialog leaves the register as soon as it is told to close, before its popup goes", async () => {
  const view = render(
    <KeymapProvider>
      <Controlled open />
    </KeymapProvider>
  );
  await act(afterFrameAndTasks);
  expect(dialogOpen()).toBe(true);
  view.rerender(
    <KeymapProvider>
      <Controlled open={false} />
    </KeymapProvider>
  );
  expect(dialogOpen()).toBe(false);
  await act(afterFrameAndTasks);
  expect(view.queryByRole("dialog")).toBeNull();
  view.unmount();
});

test("a package dialog holds the page's shortcuts and lets the page's dialog keys through", async () => {
  let shortcuts = 0;
  let quotes = 0;
  const view = render(
    <KeymapProvider>
      <Page onShortcut={() => (shortcuts += 1)}>
        <DialogKey onPress={() => (quotes += 1)} />
      </Page>
    </KeymapProvider>
  );
  const user = userEvent.setup();
  await user.keyboard("g");
  expect(shortcuts).toBe(1);
  await openRename(view);
  view.getByRole("button", { name: "Save" }).focus();
  await user.keyboard("g");
  await user.keyboard("q");
  expect(shortcuts).toBe(1);
  expect(quotes).toBe(1);
  view.unmount();
});

test("opening a package dialog closes an open panel anchored outside it", async () => {
  const panel = document.createElement("div");
  const anchor = document.createElement("button");
  document.body.append(panel, anchor);
  let closed = 0;
  const stop = closeUnderDialogs(panel, { current: anchor }, new Set(), () => (closed += 1));
  const view = render(
    <KeymapProvider>
      <Page />
    </KeymapProvider>
  );
  await openRename(view);
  expect(closed).toBe(1);
  stop();
  view.unmount();
  panel.remove();
  anchor.remove();
});

function BackKey({ onBack }: { onBack: () => void }) {
  const backed = useRef(false);
  useKeymap(DIALOG_SCOPE, [
    {
      effect: "moves the reader",
      id: "test.back",
      inEditable: true,
      keys: "Escape",
      label: "Back out of the row",
      run: () => {
        backed.current = true;
        onBack();
      },
      when: () => !backed.current,
    },
  ]);
  return null;
}

test("an Escape that the page binds in the dialog runs first, and the next Escape closes the package dialog", async () => {
  let backs = 0;
  let closes = 0;
  const view = render(
    <KeymapProvider>
      <Page onClose={() => (closes += 1)}>
        <BackKey onBack={() => (backs += 1)} />
      </Page>
    </KeymapProvider>
  );
  const user = await openRename(view);
  await user.keyboard("{Escape}");
  await act(afterFrameAndTasks);
  expect([backs, closes]).toEqual([1, 0]);
  expect(view.getByRole("dialog", { name: "Rename" })).toBeTruthy();
  await user.keyboard("{Escape}");
  await act(afterFrameAndTasks);
  expect([backs, closes]).toEqual([1, 1]);
  expect(view.queryByRole("dialog")).toBeNull();
  view.unmount();
});

function HandDrawn({ onClose }: { onClose: () => void }) {
  const dialog = useDialog<HTMLDivElement>({ onClose, open: true });
  return (
    <div aria-label="Inner" ref={dialog.containerRef} role="dialog">
      <button type="button">Inner control</button>
    </div>
  );
}

function Nested({ onInnerClose }: { onInnerClose: () => void }) {
  const [inner, setInner] = useState(false);
  return (
    <>
      <button onClick={() => setInner(true)} type="button">
        Open inner
      </button>
      {inner && (
        <HandDrawn
          onClose={() => {
            onInnerClose();
            setInner(false);
          }}
        />
      )}
    </>
  );
}

test("Escape with a hand-drawn dialog open inside a package dialog closes only the hand-drawn one", async () => {
  let inner = 0;
  let outer = 0;
  const view = render(
    <KeymapProvider>
      <Page onClose={() => (outer += 1)}>
        <Nested onInnerClose={() => (inner += 1)} />
      </Page>
    </KeymapProvider>
  );
  const user = await openRename(view);
  await user.click(view.getByRole("button", { name: "Open inner" }));
  await act(afterFrameAndTasks);
  expect(view.getByRole("dialog", { name: "Inner" })).toBeTruthy();
  await user.keyboard("{Escape}");
  await act(afterFrameAndTasks);
  expect([inner, outer]).toEqual([1, 0]);
  expect(view.getByRole("dialog", { name: "Rename" })).toBeTruthy();
  view.unmount();
});

function bodyButton(name: string, live: boolean) {
  const holder = document.createElement("div");
  if (live) holder.setAttribute("aria-live", "off");
  const button = document.createElement("button");
  button.type = "button";
  button.textContent = name;
  let presses = 0;
  button.addEventListener("click", () => {
    presses += 1;
  });
  holder.append(button);
  document.body.append(holder);
  return { button, holder, presses: () => presses };
}

test("a press outside a package dialog closes it only on its backdrop, so the app's notices stay pressable", async () => {
  const retry = bodyButton("Retry", true);
  const elsewhere = bodyButton("Elsewhere", false);
  let closes = 0;
  const view = render(
    <KeymapProvider>
      <Page onClose={() => (closes += 1)} />
    </KeymapProvider>
  );
  try {
    const user = await openRename(view);
    await user.click(retry.button);
    await user.click(elsewhere.button);
    await act(afterFrameAndTasks);
    expect([retry.presses(), elsewhere.presses(), closes]).toEqual([1, 1, 0]);
    expect(view.getByRole("dialog", { name: "Rename" })).toBeTruthy();
    const backdrop = [...document.querySelectorAll<HTMLElement>("body *")].find((element) =>
      element.classList.contains("bg-text/25")
    );
    expect(backdrop, "the dialog drew no backdrop").toBeDefined();
    await user.click(backdrop as HTMLElement);
    await act(afterFrameAndTasks);
    expect(closes).toBe(1);
    expect(view.queryByRole("dialog")).toBeNull();
  } finally {
    view.unmount();
    retry.holder.remove();
    elsewhere.holder.remove();
  }
});

test("a press outside a package dialog on a control that goes away gives the focus back to the control it left", async () => {
  const retry = bodyButton("Retry", true);
  retry.button.addEventListener("click", () => retry.button.remove());
  const view = render(
    <KeymapProvider>
      <Page />
    </KeymapProvider>
  );
  try {
    const user = await openRename(view);
    const save = view.getByRole("button", { name: "Save" });
    await user.click(save);
    expect(document.activeElement).toBe(save);
    await user.click(retry.button);
    await act(afterFrameAndTasks);
    expect([retry.presses(), retry.button.isConnected]).toEqual([1, false]);
    expect(document.activeElement, "the focus stayed on the page").toBe(save);
  } finally {
    view.unmount();
    retry.holder.remove();
  }
});

test("a press outside a package dialog on a control that goes away gives the focus to the dialog when that control cannot take it", async () => {
  const retry = bodyButton("Retry", true);
  retry.button.addEventListener("click", () => retry.button.remove());
  const view = render(
    <KeymapProvider>
      <Page>
        <button type="button">Apply</button>
      </Page>
    </KeymapProvider>
  );
  try {
    const user = await openRename(view);
    const apply = view.getByRole("button", { name: "Apply" });
    await user.click(apply);
    expect(document.activeElement).toBe(apply);
    apply.setAttribute("disabled", "");
    await user.click(retry.button);
    await act(afterFrameAndTasks);
    expect([retry.presses(), retry.button.isConnected]).toEqual([1, false]);
    expect(document.activeElement, "the focus stayed on the page").toBe(
      view.getByRole("dialog", { name: "Rename" })
    );
  } finally {
    view.unmount();
    retry.holder.remove();
  }
});

test("a tap outside a package dialog on a control that stays leaves the focus where the tap left it", async () => {
  const stop = bodyButton("Stop trying", true);
  stop.button.addEventListener("mousedown", (event) => event.preventDefault());
  const view = render(
    <KeymapProvider>
      <Page />
    </KeymapProvider>
  );
  try {
    const user = await openRename(view);
    act(() => (document.activeElement as HTMLElement).blur());
    expect(document.activeElement).toBe(document.body);
    await user.click(stop.button);
    await act(afterFrameAndTasks);
    expect([stop.presses(), stop.button.isConnected]).toEqual([1, true]);
    expect(document.activeElement, "the focus went into the dialog").toBe(document.body);
  } finally {
    view.unmount();
    stop.holder.remove();
  }
});

test("selecting words outside a package dialog keeps them selected and the focus where the press left it", async () => {
  const holder = document.createElement("div");
  holder.setAttribute("aria-live", "off");
  const line = document.createElement("p");
  line.textContent = "Rename was refused";
  holder.append(line);
  document.body.append(holder);
  const view = render(
    <KeymapProvider>
      <Page />
    </KeymapProvider>
  );
  try {
    const user = await openRename(view);
    await user.pointer([
      { keys: "[MouseLeft>]", offset: 0, target: line },
      { offset: 6, target: line },
      { keys: "[/MouseLeft]", target: line },
    ]);
    await act(afterFrameAndTasks);
    expect(window.getSelection()?.toString()).toBe("Rename");
    expect(document.activeElement, "the focus went into the dialog").toBe(document.body);
  } finally {
    view.unmount();
    holder.remove();
  }
});

test("words selected before a press on a control that goes away stay selected and do not keep the focus on the page", async () => {
  const retry = bodyButton("Retry", true);
  retry.button.addEventListener("click", () => retry.button.remove());
  const words = document.createElement("p");
  words.textContent = "Rename was refused";
  retry.holder.prepend(words);
  const view = render(
    <KeymapProvider>
      <Page />
    </KeymapProvider>
  );
  try {
    const user = await openRename(view);
    const save = view.getByRole("button", { name: "Save" });
    await user.click(save);
    act(() => window.getSelection()?.selectAllChildren(words));
    await user.click(retry.button);
    await act(afterFrameAndTasks);
    expect([retry.presses(), retry.button.isConnected]).toEqual([1, false]);
    expect(window.getSelection()?.toString()).toBe("Rename was refused");
    expect(document.activeElement, "the focus stayed on the page").toBe(save);
  } finally {
    view.unmount();
    retry.holder.remove();
  }
});
