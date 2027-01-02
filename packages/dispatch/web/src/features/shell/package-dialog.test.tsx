import { expect, test } from "bun:test";
import { Dialog, DialogPopup } from "@legion/design/ui";
import { act, type RenderResult, render } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useRef, useState } from "react";

import { afterFrameAndTasks, holdFrames } from "../../__tests__/frames";
import { KeptPanel } from "../../components/KeptPanel";
import { closeUnderDialogs, EnclosingPanel } from "../../components/panel-nesting";
import { KeymapProvider } from "./KeymapProvider";
import { DIALOG_SCOPE, useKeymap } from "./keymap";
import { dialogOpen, dialogOpenWithin, useDialog, usePackageDialog } from "./useDialog";

function Rename({ children, onClose }: { children?: ReactNode; onClose: () => void }) {
  const name = useRef<HTMLInputElement>(null);
  const dialog = usePackageDialog({ initialFocusRef: name, onClose });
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
}: {
  children?: ReactNode;
  onClose?: () => void;
}) {
  const [open, setOpen] = useState(false);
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

test("a package dialog closes by the onClose of its newest render", async () => {
  const closed: string[] = [];
  const page = (name: string) => (
    <KeymapProvider>
      <Page onClose={() => closed.push(name)} />
    </KeymapProvider>
  );
  const view = render(page("first"));
  try {
    const user = await openRename(view);
    view.rerender(page("newest"));
    await user.keyboard("{Escape}");
    await act(afterFrameAndTasks);
    expect(closed).toEqual(["newest"]);
  } finally {
    view.unmount();
  }
});

function Confirm({ onClose }: { onClose: () => void }) {
  const dialog = usePackageDialog({ onClose });
  return (
    <Dialog {...dialog.root}>
      <DialogPopup {...dialog.popup} aria-label="Revoke?">
        <button onClick={onClose} type="button">
          Cancel
        </button>
        <button type="button">Revoke</button>
      </DialogPopup>
    </Dialog>
  );
}

function ConfirmPage() {
  const [open, setOpen] = useState(false);
  return (
    <>
      <button onClick={() => setOpen(true)} type="button">
        Ask
      </button>
      <button type="button">Behind</button>
      {open && <Confirm onClose={() => setOpen(false)} />}
    </>
  );
}

test("a package dialog without a text field has the focus before the next frame, and a reader who goes on with Tab stays where they went", async () => {
  const view = render(
    <KeymapProvider>
      <ConfirmPage />
    </KeymapProvider>
  );
  const user = userEvent.setup();
  view.getByRole("button", { name: "Ask" }).focus();
  const release = holdFrames();
  try {
    await user.keyboard("{Enter}");
    expect(view.getByRole("dialog", { name: "Revoke?" }).contains(document.activeElement)).toBe(
      true
    );
    await user.tab();
    await user.tab();
    expect(document.activeElement).toBe(view.getByRole("button", { name: "Revoke" }));
  } finally {
    await release();
  }
  expect(document.activeElement).toBe(view.getByRole("button", { name: "Revoke" }));
  view.unmount();
});

test("Shift+Tab two times before the next frame stays in a package dialog without a text field", async () => {
  const view = render(
    <KeymapProvider>
      <ConfirmPage />
    </KeymapProvider>
  );
  const user = userEvent.setup();
  view.getByRole("button", { name: "Ask" }).focus();
  const release = holdFrames();
  try {
    await user.keyboard("{Enter}");
    await user.tab({ shift: true });
    expect(document.activeElement).toBe(view.getByRole("button", { name: "Revoke" }));
    await user.tab({ shift: true });
    expect(document.activeElement).toBe(view.getByRole("button", { name: "Cancel" }));
  } finally {
    await release();
  }
  view.unmount();
});

test("a package dialog without a text field gives its first control the focus with the next frame", async () => {
  const view = render(
    <KeymapProvider>
      <ConfirmPage />
    </KeymapProvider>
  );
  await userEvent.setup().click(view.getByRole("button", { name: "Ask" }));
  await act(afterFrameAndTasks);
  expect(document.activeElement).toBe(view.getByRole("button", { name: "Cancel" }));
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

test("a package dialog stays in the page, hidden, while its tab is hidden, and goes as it is closed there", async () => {
  const tab = (shown: boolean, open: boolean) => (
    <KeymapProvider>
      <KeptPanel shown={shown}>
        <Controlled open={open} />
      </KeptPanel>
    </KeymapProvider>
  );
  const view = render(tab(true, true));
  await act(afterFrameAndTasks);
  const popup = view.getByRole("dialog");
  view.rerender(tab(false, true));
  await act(afterFrameAndTasks);
  expect(view.queryByRole("dialog")).toBeNull();
  expect(view.getByRole("dialog", { hidden: true })).toBe(popup);
  view.rerender(tab(false, false));
  await act(afterFrameAndTasks);
  expect(view.queryByRole("dialog", { hidden: true })).toBeNull();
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

test("opening a package dialog from inside a panel keeps that panel and its inner list open, and closes a panel beside it", async () => {
  const panel = document.createElement("div");
  const list = document.createElement("div");
  const beside = document.createElement("div");
  const anchor = document.createElement("button");
  document.body.append(panel, list, beside, anchor);
  const inner = new Set<HTMLElement>([list]);
  const closed: string[] = [];
  const stops = [
    closeUnderDialogs(panel, { current: anchor }, inner, () => closed.push("panel")),
    closeUnderDialogs(list, { current: anchor }, new Set(), () => closed.push("list")),
    closeUnderDialogs(beside, { current: anchor }, new Set(), () => closed.push("beside")),
  ];
  const hold = (held: HTMLElement) => {
    inner.add(held);
    return () => {
      inner.delete(held);
    };
  };
  const view = render(
    <KeymapProvider>
      <EnclosingPanel.Provider value={hold}>
        <Page />
      </EnclosingPanel.Provider>
    </KeymapProvider>
  );
  try {
    const user = await openRename(view);
    expect(closed).toEqual(["beside"]);
    expect([...inner]).toEqual([list, view.getByRole("dialog", { name: "Rename" })]);
    await user.keyboard("{Escape}");
    await act(afterFrameAndTasks);
    expect(view.queryByRole("dialog")).toBeNull();
    expect([...inner]).toEqual([list]);
  } finally {
    view.unmount();
    for (const stop of stops) stop();
    for (const element of [panel, list, beside, anchor]) element.remove();
  }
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
  const { containerRef } = useDialog<HTMLDivElement>({ onClose, open: true });
  return (
    <div aria-label="Inner" ref={containerRef} role="dialog">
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
