import { expect, spyOn, test } from "bun:test";
import { act, render } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { type ReactNode, StrictMode, useEffect, useRef, useState } from "react";

import { disarm } from "../__tests__/armed-press";
import { afterFrameAndTasks } from "../__tests__/frames";
import { AnchoredPanel } from "../components/AnchoredPanel";
import { controlBehind } from "../components/focus-place";
import { heldPress } from "../components/held-press";
import { KeptPanel } from "../components/KeptPanel";
import { KeymapProvider } from "../components/KeymapProvider";
import { PanelTrigger } from "../components/PanelTrigger";
import { emulateChromiumFocusFixup } from "../features/issue-page/chromium-focus-fixup";
import { useKeymap } from "./keymap";
import { dialogOpen, type UseDialogOptions, useDialog } from "./useDialog";

function Dialog({
  label,
  onClose,
  open,
  children,
}: {
  label: string;
  onClose: () => void;
  open: boolean;
  children?: ReactNode;
}) {
  const dialog = useDialog<HTMLDivElement>({ onClose, open });
  if (!open) return null;
  return (
    <div aria-label={label} ref={dialog.containerRef} role="dialog">
      <button type="button">{`First control of ${label}`}</button>
      {children}
    </div>
  );
}

function RemovingOpener({
  answer,
  closeAtPress,
}: {
  answer: Promise<void>;
  closeAtPress: boolean;
}) {
  const [open, setOpen] = useState(false);
  const [pending, setPending] = useState(false);
  const [removed, setRemoved] = useState(false);
  return (
    <main>
      <button type="button">Back</button>
      <input aria-label="Skip this text box" />
      {!removed && (
        <button {...heldPress(pending, () => setOpen(true))} type="button">
          Open question
        </button>
      )}
      <Dialog label="Question" onClose={() => setOpen(false)} open={open}>
        <button
          {...heldPress(false, () => {
            setPending(true);
            if (closeAtPress) setOpen(false);
            void answer.then(() => {
              setRemoved(true);
              setOpen(false);
            });
          })}
          type="button"
        >
          Confirm
        </button>
      </Dialog>
    </main>
  );
}

test.each([
  ["a dialog whose opener has left hands the focus on from the opener's place", false],
  ["a press live inside the dialog is handed over to the opener", true],
] as const)("%s", async (_title, closeAtPress) => {
  const answer = Promise.withResolvers<void>();
  const user = userEvent.setup();
  const stopFocusFixup = emulateChromiumFocusFixup();
  const page = render(<RemovingOpener answer={answer.promise} closeAtPress={closeAtPress} />);
  try {
    const opener = page.getByRole("button", { name: "Open question" });
    act(() => opener.focus());
    await user.keyboard("{Enter}");
    const confirm = page.getByRole("button", { name: "Confirm" });
    act(() => confirm.focus());
    await user.keyboard("{Enter}");
    if (closeAtPress) {
      expect(document.activeElement).toBe(opener);
      expect(opener).toHaveAttribute("aria-disabled", "true");
      await afterFrameAndTasks();
    }
    await act(async () => answer.resolve());
    await afterFrameAndTasks();
    expect(opener).not.toBeInTheDocument();
    expect(document.activeElement).toBe(page.getByRole("button", { name: "Back" }));
  } finally {
    disarm();
    page.unmount();
    stopFocusFixup();
  }
});

test("Escape pressed outside an open dialog still closes it", async () => {
  const user = userEvent.setup();
  let closed = 0;
  const view = render(
    <KeymapProvider>
      <Dialog label="Sheet" onClose={() => (closed += 1)} open>
        <p>body</p>
      </Dialog>
    </KeymapProvider>
  );
  try {
    act(() => (document.activeElement as HTMLElement | null)?.blur());
    await user.keyboard("{Escape}");
    expect(closed).toBe(1);
  } finally {
    view.unmount();
  }
});

test("while a dialog that stays in the page is open, the page behind it is not read", () => {
  const page = (open: boolean) => (
    <KeymapProvider>
      <main>
        <button type="button">Behind</button>
        <Dialog label="Details" onClose={() => undefined} open={open} />
      </main>
    </KeymapProvider>
  );
  const view = render(page(true));
  expect(view.getByRole("button", { name: "First control of Details" })).toBeVisible();
  expect(view.queryByRole("button", { name: "Behind" })).toBeNull();
  view.rerender(page(false));
  expect(view.getByRole("button", { name: "Behind" })).toBeVisible();
});

test("a dialog in a hidden view holds neither the page nor its keys, and takes the focus again with its view", async () => {
  let closes = 0;
  let pressed = 0;
  function PageKey(): ReactNode {
    useKeymap("global", [
      { effect: "moves nothing", id: "test.p", keys: "p", label: "P", run: () => (pressed += 1) },
    ]);
    return null;
  }
  const page = (shown: boolean) => (
    <KeymapProvider>
      <PageKey />
      <button type="button">Other view</button>
      <KeptPanel shown={shown}>
        <Dialog label="Reviews" onClose={() => (closes += 1)} open />
      </KeptPanel>
    </KeymapProvider>
  );
  const user = userEvent.setup();
  const view = render(page(true));
  await act(afterFrameAndTasks);
  expect(focusedName()).toBe("First control of Reviews");
  expect(view.queryByRole("button", { name: "Other view" })).toBeNull();
  await user.keyboard("p");
  expect(pressed, "a key of the page went past the open dialog").toBe(0);

  view.rerender(page(false));
  await act(afterFrameAndTasks);
  expect(dialogOpen()).toBe(false);
  const other = view.getByRole("button", { name: "Other view" });
  expect(document.body).toHaveFocus();
  await user.click(other);
  await user.keyboard("p{Escape}");
  expect([pressed, closes], "the hidden dialog still takes the keys").toEqual([1, 0]);

  view.rerender(page(true));
  await act(afterFrameAndTasks);
  expect(focusedName()).toBe("First control of Reviews");
  expect(view.queryByRole("button", { name: "Other view" })).toBeNull();
  await user.keyboard("{Escape}");
  expect(closes).toBe(1);
});

function Notice(): ReactNode {
  return (
    <section className="z-(--layer-notice)">
      <button type="button">Reload</button>
      <button type="button">Dismiss</button>
    </section>
  );
}

const focusedName = () => document.activeElement?.textContent;

for (const nested of [false, true]) {
  test(`Tab leads from ${nested ? "a dialog inside another" : "an open dialog"} through each control of the notice above it and back`, async () => {
    const user = userEvent.setup();
    const rename = (
      <Dialog label="Rename" onClose={() => undefined} open>
        <button type="button">Save</button>
      </Dialog>
    );
    const view = render(
      <KeymapProvider>
        <button type="button">Behind</button>
        {nested ? (
          <Dialog label="Move" onClose={() => undefined} open>
            {rename}
          </Dialog>
        ) : (
          rename
        )}
        <Notice />
      </KeymapProvider>
    );
    try {
      act(() => view.getByRole("button", { name: "Save" }).focus());
      const walked: unknown[] = [];
      for (const shift of [false, false, false, true, true, true]) {
        await user.tab({ shift });
        walked.push(focusedName());
      }
      const first = "First control of Rename";
      expect(walked).toEqual(["Reload", "Dismiss", first, "Dismiss", "Reload", "Save"]);
    } finally {
      view.unmount();
    }
  });
}

test("Escape closes only the innermost of two nested open dialogs", async () => {
  const user = userEvent.setup();
  const closed = { picker: 0, sheet: 0 };
  const view = render(
    <KeymapProvider>
      <Dialog label="Sheet" onClose={() => (closed.sheet += 1)} open>
        <Dialog label="Picker" onClose={() => (closed.picker += 1)} open />
      </Dialog>
    </KeymapProvider>
  );
  try {
    await user.keyboard("{Escape}");
    expect(closed).toEqual({ picker: 1, sheet: 0 });
    await user.click(view.getByRole("dialog", { name: "Picker" }));
    await user.keyboard("{Escape}");
    expect(closed).toEqual({ picker: 2, sheet: 0 });
  } finally {
    view.unmount();
  }
});

test("Escape closes the most recently opened of two sibling (non-nested) open dialogs", async () => {
  const user = userEvent.setup();
  const closed = { drawer: 0, nav: 0 };
  const view = render(
    <KeymapProvider>
      <Dialog label="Nav" onClose={() => (closed.nav += 1)} open />
      <Dialog label="Drawer" onClose={() => (closed.drawer += 1)} open />
    </KeymapProvider>
  );
  try {
    await user.keyboard("{Escape}");
    expect(closed).toEqual({ drawer: 1, nav: 0 });
  } finally {
    view.unmount();
  }
});

function ApproveOrRequestChanges({
  children,
  onApprove,
}: {
  children?: ReactNode;
  onApprove: () => void;
}): ReactNode {
  const [open, setOpen] = useState(false);
  const reason = useRef<HTMLTextAreaElement>(null);
  useKeymap("global", [
    {
      effect: "moves the reader",
      id: "request-changes",
      keys: "Shift+R",
      label: "Request changes",
      run: () => setOpen(true),
    },
  ]);
  const dialog = useDialog<HTMLDivElement>({
    initialFocusRef: reason,
    onClose: () => setOpen(false),
    open,
  });
  return (
    <>
      <button onClick={onApprove} type="button">
        Approve
      </button>
      {open ? (
        <div aria-label="Request changes" ref={dialog.containerRef} role="dialog">
          <button type="button">Cancel</button>
          <textarea aria-label="What should change" ref={reason} />
          {children}
        </div>
      ) : null}
    </>
  );
}

test("keys typed straight after a dialog opens land in its initial focus and none in its opener", async () => {
  const user = userEvent.setup({ delay: null });
  const frames = spyOn(window, "requestAnimationFrame").mockImplementation(() => 0);
  let approvals = 0;
  const view = render(
    <KeymapProvider>
      <ApproveOrRequestChanges onApprove={() => (approvals += 1)} />
    </KeymapProvider>
  );
  try {
    const approve = view.getByRole("button", { name: "Approve" });
    act(() => approve.focus());
    await user.keyboard("{Shift>}R{/Shift}One change.");

    expect(approvals, "a key typed after Shift+R pressed Approve").toBe(0);
    const reason = view.getByRole("textbox", { name: "What should change" });
    expect(document.activeElement, "the focus did not start on the reason").toBe(reason);
    expect(reason).toHaveValue("One change.");

    await user.keyboard("{Escape}");
    expect(view.queryByRole("dialog", { name: "Request changes" })).toBeNull();
    expect(document.activeElement, "closing left the focus off Approve").toBe(approve);
  } finally {
    frames.mockRestore();
    view.unmount();
  }
});

function FocusesItselfInAnEffect(): ReactNode {
  const field = useRef<HTMLTextAreaElement>(null);
  useEffect(() => field.current?.focus(), []);
  return <textarea aria-label="Comment" ref={field} />;
}

function SheetAroundAField({ field }: { field: "autoFocus" | "effect" }): ReactNode {
  const [open, setOpen] = useState(false);
  const dialog = useDialog<HTMLDivElement>({ onClose: () => setOpen(false), open });
  return (
    <>
      <button onClick={() => setOpen(true)} type="button">
        Open
      </button>
      {open ? (
        <div aria-label="Sheet" ref={dialog.containerRef} role="dialog">
          <button type="button">Close</button>
          {field === "effect" ? (
            <FocusesItselfInAnEffect />
          ) : (
            // biome-ignore lint/a11y/noAutofocus: a field that takes the focus as it is drawn is the case under test
            <textarea aria-label="Comment" autoFocus />
          )}
        </div>
      ) : null}
    </>
  );
}

test("a field that focuses itself as its dialog opens keeps the focus, and closing gives it back to the opener", async () => {
  for (const field of ["autoFocus", "effect"] as const) {
    const user = userEvent.setup();
    const view = render(
      <KeymapProvider>
        <SheetAroundAField field={field} />
      </KeymapProvider>
    );
    try {
      const opener = view.getByRole("button", { name: "Open" });
      await user.click(opener);
      expect(document.activeElement, `the ${field} field lost the focus`).toBe(
        view.getByRole("textbox", { name: "Comment" })
      );
      await user.keyboard("{Escape}");
      expect(
        view.queryByRole("dialog", { name: "Sheet" }),
        `the ${field} sheet stayed open`
      ).toBeNull();
      expect(document.activeElement, `closing the ${field} sheet left the focus off Open`).toBe(
        opener
      );
    } finally {
      view.unmount();
    }
  }
});

function ControlUnderADialog({ onPress }: { onPress: () => void }) {
  const [open, setOpen] = useState(false);
  return (
    <>
      <button
        onClick={onPress}
        onKeyDown={(event) => {
          if (event.key === "R") setOpen(true);
        }}
        type="button"
      >
        Approve
      </button>
      <Dialog label="Request changes" onClose={() => setOpen(false)} open={open}>
        <p>Words of the dialog</p>
        <textarea aria-label="Reason" />
      </Dialog>
    </>
  );
}

test("a key typed in a dialog's first frame presses nothing behind the dialog", async () => {
  const user = userEvent.setup();
  let pressed = 0;
  const view = render(
    <KeymapProvider>
      <ControlUnderADialog onPress={() => (pressed += 1)} />
    </KeymapProvider>
  );
  const frames = spyOn(window, "requestAnimationFrame").mockImplementation(() => 0);
  try {
    act(() => view.getByRole("button", { name: "Approve" }).focus());
    await user.keyboard("R");
    const dialog = view.getByRole("dialog", { name: "Request changes" });
    await user.keyboard(" a{Enter}");
    expect(pressed, "a key typed in the dialog's first frame pressed the control under it").toBe(0);
    expect(document.activeElement, "the dialog left the focus behind it").toBe(dialog);
  } finally {
    frames.mockRestore();
    view.unmount();
  }
});

test("a Shift+Tab and a key in a dialog's first frame stay inside the dialog", async () => {
  const user = userEvent.setup();
  let pressed = 0;
  const view = render(
    <KeymapProvider>
      <ControlUnderADialog onPress={() => (pressed += 1)} />
    </KeymapProvider>
  );
  const frames = spyOn(window, "requestAnimationFrame").mockImplementation(() => 0);
  try {
    act(() => view.getByRole("button", { name: "Approve" }).focus());
    await user.keyboard("R");
    const dialog = view.getByRole("dialog", { name: "Request changes" });
    expect(document.activeElement, "the dialog left the focus behind it as it opened").toBe(dialog);
    await user.tab({ shift: true });
    await user.keyboard(" ");
    expect(
      pressed,
      "a Shift+Tab and a Space in the dialog's first frame pressed the control under it"
    ).toBe(0);
    expect(
      document.activeElement,
      "a Shift+Tab in the dialog's first frame went to no last control of it"
    ).toBe(view.getByRole("textbox", { name: "Reason" }));
  } finally {
    frames.mockRestore();
    view.unmount();
  }
});

function holdFrames(): { pending: () => number; restore: () => void; run: () => void } {
  const held = new Map<number, FrameRequestCallback>();
  let next = 0;
  const frames = spyOn(window, "requestAnimationFrame").mockImplementation((callback) => {
    next += 1;
    held.set(next, callback);
    return next;
  });
  const cancels = spyOn(window, "cancelAnimationFrame").mockImplementation((id) => {
    held.delete(id);
  });
  return {
    pending: () => held.size,
    restore: () => {
      frames.mockRestore();
      cancels.mockRestore();
    },
    run: () =>
      act(() => {
        const callbacks = [...held.values()];
        held.clear();
        for (const callback of callbacks) callback(performance.now());
      }),
  };
}

test("the frame after it opens, a dialog gives the focus to its first control and is no longer focusable", async () => {
  const user = userEvent.setup();
  const view = render(
    <KeymapProvider>
      <ControlUnderADialog onPress={() => {}} />
    </KeymapProvider>
  );
  const frames = holdFrames();
  try {
    act(() => view.getByRole("button", { name: "Approve" }).focus());
    await user.keyboard("R");
    frames.run();
    expect(document.activeElement, "the frame gave the focus to no control of the dialog").toBe(
      view.getByRole("button", { name: "First control of Request changes" })
    );
    await user.click(view.getByText("Words of the dialog"));
    expect(document.activeElement, "a press on the dialog's text focused the dialog").toBe(
      document.body
    );
  } finally {
    frames.restore();
    view.unmount();
  }
});

test("Tab wraps from a dialog's last stop the keyboard reaches, past a control with tabindex -1 and a disabled control, and stops on a disclosure's summary", async () => {
  const user = userEvent.setup();
  const frames = holdFrames();
  const view = render(
    <KeymapProvider>
      <Dialog label="Settings" onClose={() => {}} open>
        <details>
          <summary>More settings</summary>
          <p>Words of the disclosure</p>
        </details>
        <button tabIndex={-1} type="button">
          Out of the Tab order
        </button>
        <button disabled type="button">
          Disabled
        </button>
      </Dialog>
      <button type="button">Behind the dialog</button>
    </KeymapProvider>
  );
  try {
    frames.run();
    const first = view.getByRole("button", { name: "First control of Settings" });
    const summary = view.getByText("More settings");
    expect(document.activeElement, "the frame gave the focus to no control of the dialog").toBe(
      first
    );
    await user.tab();
    expect(document.activeElement, "Tab from the first control skipped the summary").toBe(summary);
    await user.tab();
    expect(
      document.activeElement,
      "Tab from the summary, the dialog's last stop, did not wrap to its first control"
    ).toBe(first);
    await user.tab({ shift: true });
    expect(
      document.activeElement,
      "Shift+Tab from the first control went to no last stop the keyboard reaches"
    ).toBe(summary);
  } finally {
    frames.restore();
    view.unmount();
  }
});

test("Tab and Shift+Tab from a pressed control out of the Tab order stay in the dialog", async () => {
  const user = userEvent.setup();
  const view = render(
    <KeymapProvider>
      <button type="button">Before the dialog</button>
      <Dialog label="Rename" onClose={() => {}} open>
        <button aria-disabled="true" tabIndex={-1} type="button">
          Save
        </button>
      </Dialog>
      <button type="button">Behind the dialog</button>
    </KeymapProvider>
  );
  try {
    const first = view.getByRole("button", { name: "First control of Rename" });
    const save = view.getByRole("button", { name: "Save" });
    for (const shift of [false, true]) {
      await user.click(save);
      expect(save).toHaveFocus();
      await user.tab({ shift });
      expect(first).toHaveFocus();
    }
  } finally {
    view.unmount();
  }
});

function ConfirmOverAControl({ onConfirm }: { onConfirm: () => void }): ReactNode {
  const [open, setOpen] = useState(false);
  const confirm = useRef<HTMLButtonElement>(null);
  const dialog = useDialog<HTMLDivElement>({
    initialFocusRef: confirm,
    onClose: () => setOpen(false),
    open,
  });
  return (
    <>
      <button onClick={() => setOpen(true)} type="button">
        Delete
      </button>
      {open ? (
        <div aria-label="Delete it?" ref={dialog.containerRef} role="dialog">
          <button type="button">Cancel</button>
          <button onClick={onConfirm} ref={confirm} type="button">
            Confirm
          </button>
        </div>
      ) : null}
    </>
  );
}

test("an Enter or a Space typed in the first frame of a dialog that names its Confirm presses nothing, and the frame gives Confirm the focus", async () => {
  const user = userEvent.setup();
  let confirmed = 0;
  const view = render(
    <KeymapProvider>
      <ConfirmOverAControl onConfirm={() => (confirmed += 1)} />
    </KeymapProvider>
  );
  const frames = holdFrames();
  try {
    await user.click(view.getByRole("button", { name: "Delete" }));
    const dialog = view.getByRole("dialog", { name: "Delete it?" });
    await user.keyboard("{Enter} ");
    expect(confirmed, "a key typed in the dialog's first frame pressed its Confirm").toBe(0);
    expect(document.activeElement, "the dialog gave its Confirm the focus as it opened").toBe(
      dialog
    );
    frames.run();
    expect(document.activeElement, "the frame gave the dialog's Confirm no focus").toBe(
      view.getByRole("button", { name: "Confirm" })
    );
  } finally {
    frames.restore();
    view.unmount();
  }
});

function NamesAListOpener({ held, onSend }: { held: boolean; onSend: () => void }): ReactNode {
  const opener = useRef<HTMLButtonElement>(null);
  const dialog = useDialog<HTMLDivElement>({
    initialFocusRef: opener,
    onClose: () => {},
    open: true,
  });
  return (
    <div aria-label="New message" ref={dialog.containerRef} role="dialog">
      <button onClick={onSend} type="button">
        Send
      </button>
      <button aria-haspopup="listbox" disabled={held} ref={opener} type="button">
        Recipients
      </button>
    </div>
  );
}

for (const held of [false, true]) {
  test(`a dialog that names a control which opens a list gives the focus ${held ? "to its first control with the frame where that one is disabled" : "to it as the dialog opens"}`, () => {
    let sent = 0;
    const frames = holdFrames();
    const view = render(
      <KeymapProvider>
        <NamesAListOpener held={held} onSend={() => (sent += 1)} />
      </KeymapProvider>
    );
    try {
      const atOnce = held
        ? view.getByRole("dialog")
        : view.getByRole("button", { name: "Recipients" });
      expect(document.activeElement).toBe(atOnce);
      frames.run();
      const after = view.getByRole("button", { name: held ? "Send" : "Recipients" });
      expect(document.activeElement).toBe(after);
      expect(sent).toBe(0);
    } finally {
      frames.restore();
      view.unmount();
    }
  });
}

test("a focus moved off a dialog's named text field to the body before its first frame stays on the body", async () => {
  const user = userEvent.setup();
  const view = render(
    <KeymapProvider>
      <ApproveOrRequestChanges onApprove={() => {}} />
    </KeymapProvider>
  );
  const frames = holdFrames();
  try {
    act(() => view.getByRole("button", { name: "Approve" }).focus());
    await user.keyboard("{Shift>}R{/Shift}");
    const reason = view.getByRole("textbox", { name: "What should change" });
    expect(document.activeElement, "the reason took no focus as the dialog opened").toBe(reason);
    act(() => reason.blur());
    expect(document.activeElement, "the blur left the focus off the body").toBe(document.body);
    frames.run();
    expect(document.activeElement, "the first frame took the focus back to the reason").toBe(
      document.body
    );
  } finally {
    frames.restore();
    view.unmount();
  }
});

test("a focus a dialog inside gives back to a dialog's element before its first frame goes to the dialog's named text field", async () => {
  const user = userEvent.setup();
  const view = render(
    <KeymapProvider>
      <ApproveOrRequestChanges onApprove={() => {}}>
        <ChildDialog label="Inner" opener="Pick a status">
          <StatusListOfTheSameCommit />
        </ChildDialog>
      </ApproveOrRequestChanges>
    </KeymapProvider>
  );
  const frames = holdFrames();
  try {
    act(() => view.getByRole("button", { name: "Approve" }).focus());
    await user.keyboard("{Shift>}R{/Shift}");
    const outer = view.getByRole("dialog", { name: "Request changes" });
    const reason = view.getByRole("textbox", { name: "What should change" });
    expect(document.activeElement, "the reason took no focus as the dialog opened").toBe(reason);
    await user.click(view.getByRole("button", { name: "Pick a status" }));
    expect(document.activeElement, "the list's box took no focus as it mounted").toBe(
      view.getByRole("textbox", { name: "Status words" })
    );
    await user.keyboard("{Escape}");
    expect(
      view.queryByRole("dialog", { name: "Status" }),
      "the first Escape left the Status list open"
    ).toBeNull();
    expect(
      view.queryByRole("dialog", { name: "Inner" }),
      "the first Escape closed the inner dialog with its list"
    ).not.toBeNull();
    await user.keyboard("{Escape}");
    expect(
      view.queryByRole("dialog", { name: "Inner" }),
      "the second Escape left the inner dialog open"
    ).toBeNull();
    expect(document.activeElement, "the inner dialog gave the focus to no outer element").toBe(
      outer
    );
    frames.run();
    expect(document.activeElement, "the first frame gave the reason no focus").toBe(reason);
    expect(
      outer.getAttribute("tabindex"),
      "the dialog's element stayed focusable after its first frame"
    ).toBeNull();
  } finally {
    frames.restore();
    view.unmount();
  }
});

test("a dialog opened with the design package's panel, before the first frame of the dialog around it, gives the focus back to its opener, which keeps it", async () => {
  const user = userEvent.setup();
  const view = render(
    <KeymapProvider>
      <ApproveOrRequestChanges onApprove={() => {}}>
        <ChildDialog label="Inner" opener="Pick a status">
          <AutofocusedStatusList />
        </ChildDialog>
      </ApproveOrRequestChanges>
    </KeymapProvider>
  );
  const frames = holdFrames();
  try {
    act(() => view.getByRole("button", { name: "Approve" }).focus());
    await user.keyboard("{Shift>}R{/Shift}");
    const opener = view.getByRole("button", { name: "Pick a status" });
    await user.click(opener);
    expect(document.activeElement, "the list's box took no focus as it mounted").toBe(
      view.getByRole("textbox", { name: "Status words" })
    );
    await user.keyboard("{Escape}{Escape}");
    expect(
      view.queryByRole("dialog", { name: "Inner" }),
      "the second Escape left the inner dialog open"
    ).toBeNull();
    expect(document.activeElement, "the inner dialog gave its opener no focus").toBe(opener);
    frames.run();
    expect(document.activeElement, "the outer dialog's frame took the focus from it").toBe(opener);
  } finally {
    frames.restore();
    view.unmount();
  }
});

function SheetThatOpensAnother({
  onMenu,
  staysMounted,
  withInner = false,
  withList = false,
  restoreFocusTo,
}: {
  onMenu: () => void;
  staysMounted: boolean;
  withInner?: boolean;
  withList?: boolean;
  restoreFocusTo?: UseDialogOptions["restoreFocusTo"];
}) {
  const [sheet, setSheet] = useState(false);
  const [search, setSearch] = useState(false);
  const [inner, setInner] = useState(false);
  const sheetDialog = useDialog<HTMLDivElement>({
    onClose: () => setSheet(false),
    open: sheet,
    restoreFocusTo,
  });
  return (
    <>
      <button
        onClick={() => {
          onMenu();
          setSheet(true);
        }}
        type="button"
      >
        Menu
      </button>
      {sheet || staysMounted ? (
        // biome-ignore lint/a11y/useAriaPropsSupportedByRole: named only while it is an open dialog, so a closed sheet is no dialog of that name; its role follows the open state, as the margin sheet's `aside`'s role and `aria-modal` do
        <div
          aria-label={sheet ? "Sheet" : undefined}
          ref={sheetDialog.containerRef}
          role={sheet ? "dialog" : undefined}
        >
          <button
            onClick={() => {
              setSheet(false);
              setSearch(true);
              setInner(withInner);
            }}
            type="button"
          >
            Search
          </button>
        </div>
      ) : null}
      <Dialog label="Search" onClose={() => setSearch(false)} open={search}>
        <Dialog label="Inner" onClose={() => setInner(false)} open={search && inner} />
        {withList ? <AutofocusedStatusList /> : null}
      </Dialog>
    </>
  );
}

for (const staysMounted of [false, true]) {
  test(`a dialog opened as another closes keeps the focus, then gives it back to that one's opener${staysMounted ? ", the closing one's element still mounted" : ""}`, async () => {
    const user = userEvent.setup();
    let menus = 0;
    const view = render(
      <KeymapProvider>
        <SheetThatOpensAnother onMenu={() => (menus += 1)} staysMounted={staysMounted} />
      </KeymapProvider>
    );
    const frames = holdFrames();
    try {
      await user.click(view.getByRole("button", { name: "Menu" }));
      frames.run();
      await user.click(view.getByRole("button", { name: "Search" }));
      expect(view.queryByLabelText("Sheet"), "Search left the sheet open").toBeNull();
      expect(document.activeElement, "the closing sheet took the focus from Search's dialog").toBe(
        view.getByRole("dialog", { name: "Search" })
      );
      await user.keyboard(" ");
      expect(menus, "a Space in the Search dialog's first frame pressed Menu behind it").toBe(1);
      frames.run();
      await user.keyboard("{Escape}");
      expect(view.queryByRole("dialog", { name: "Search" }), "Escape left Search open").toBeNull();
      expect(
        document.activeElement,
        staysMounted
          ? "Search gave the focus back to its own opener in the closed sheet, not to Menu"
          : "Search gave the focus back to no opener"
      ).toBe(view.getByRole("button", { name: "Menu" }));
    } finally {
      frames.restore();
      view.unmount();
    }
  });
}

test("a nested pair opened as another closes gives the focus back in turn, then to that one's opener", async () => {
  const user = userEvent.setup();
  const view = render(
    <KeymapProvider>
      <SheetThatOpensAnother onMenu={() => {}} staysMounted={false} withInner />
    </KeymapProvider>
  );
  const frames = holdFrames();
  try {
    await user.click(view.getByRole("button", { name: "Menu" }));
    frames.run();
    await user.click(view.getByRole("button", { name: "Search" }));
    expect(document.activeElement, "the inner dialog took no focus as it opened").toBe(
      view.getByRole("dialog", { name: "Inner" })
    );
    frames.run();
    await user.keyboard("{Escape}");
    expect(
      document.activeElement,
      "the inner dialog gave the focus to no control of Search's dialog"
    ).toBe(view.getByRole("button", { name: "First control of Search" }));
    await user.keyboard("{Escape}");
    expect(view.queryByRole("dialog", { name: "Search" }), "Escape left Search open").toBeNull();
    expect(document.activeElement, "the outer of the pair gave the focus back to no opener").toBe(
      view.getByRole("button", { name: "Menu" })
    );
  } finally {
    frames.restore();
    view.unmount();
  }
});

function NestedInAChild({
  children,
  outerControl = true,
}: {
  children?: ReactNode;
  outerControl?: boolean;
}) {
  const [outer, setOuter] = useState(false);
  const [inner, setInner] = useState(false);
  const outerDialog = useDialog<HTMLDivElement>({ onClose: () => setOuter(false), open: outer });
  return (
    <>
      <button
        onClick={() => {
          setOuter(true);
          setInner(true);
        }}
        type="button"
      >
        Opener
      </button>
      {outer ? (
        <div aria-label="Outer" ref={outerDialog.containerRef} role="dialog">
          <p>Words of Outer</p>
          {outerControl ? <button type="button">First control of Outer</button> : null}
          <Dialog label="Inner" onClose={() => setInner(false)} open={inner}>
            {children}
          </Dialog>
        </div>
      ) : null}
    </>
  );
}

function NestedInOneComponent({
  children,
  outerTabIndex,
  withMiddle = false,
}: {
  children?: ReactNode;
  outerTabIndex?: number;
  withMiddle?: boolean;
}) {
  const [outer, setOuter] = useState(false);
  const [middle, setMiddle] = useState(false);
  const [inner, setInner] = useState(false);
  const outerDialog = useDialog<HTMLDivElement>({ onClose: () => setOuter(false), open: outer });
  const middleDialog = useDialog<HTMLDivElement>({
    onClose: () => setMiddle(false),
    open: outer && middle,
  });
  const innerShown = inner && (middle || !withMiddle);
  const innerDialog = useDialog<HTMLDivElement>({
    onClose: () => setInner(false),
    open: outer && innerShown,
  });
  const innerElement = innerShown ? (
    <div aria-label="Inner" ref={innerDialog.containerRef} role="dialog">
      <button type="button">First control of Inner</button>
      {children}
    </div>
  ) : null;
  return (
    <>
      <button
        onClick={() => {
          setOuter(true);
          setMiddle(withMiddle);
          setInner(true);
        }}
        type="button"
      >
        Opener
      </button>
      {outer ? (
        <div
          aria-label="Outer"
          ref={outerDialog.containerRef}
          role="dialog"
          tabIndex={outerTabIndex}
        >
          <p>Words of Outer</p>
          <button type="button">First control of Outer</button>
          {middle ? (
            <div aria-label="Middle" ref={middleDialog.containerRef} role="dialog">
              <button type="button">First control of Middle</button>
              {innerElement}
            </div>
          ) : null}
          {withMiddle ? null : innerElement}
        </div>
      ) : null}
    </>
  );
}

function ChildDialog({
  children,
  label,
  opener,
}: {
  children?: ReactNode;
  label: string;
  opener?: string;
}) {
  const [open, setOpen] = useState(opener === undefined);
  return (
    <>
      {opener === undefined ? null : (
        <button onClick={() => setOpen(true)} type="button">
          {opener}
        </button>
      )}
      <Dialog label={label} onClose={() => setOpen(false)} open={open}>
        {children}
      </Dialog>
    </>
  );
}

test("two nested dialogs of a parent and a child opened in one commit give the focus back in turn", async () => {
  const user = userEvent.setup();
  const view = render(
    <KeymapProvider>
      <NestedInAChild />
    </KeymapProvider>
  );
  const frames = holdFrames();
  try {
    await user.click(view.getByRole("button", { name: "Opener" }));
    expect(document.activeElement, "the inner dialog took no focus as it opened").toBe(
      view.getByRole("dialog", { name: "Inner" })
    );
    frames.run();
    await user.keyboard("{Escape}");
    expect(
      view.queryByRole("dialog", { name: "Inner" }),
      "Escape left the inner dialog open"
    ).toBeNull();
    expect(
      document.activeElement,
      "the inner dialog gave the focus to no control of the outer"
    ).toBe(view.getByRole("button", { name: "First control of Outer" }));
    await user.click(view.getByText("Words of Outer"));
    expect(document.activeElement, "a press on the outer dialog's text focused the dialog").toBe(
      document.body
    );
    await user.keyboard("{Escape}");
    expect(
      view.queryByRole("dialog", { name: "Outer" }),
      "Escape left the outer dialog open"
    ).toBeNull();
    expect(document.activeElement, "the outer dialog gave the focus back to no opener").toBe(
      view.getByRole("button", { name: "Opener" })
    );
  } finally {
    frames.restore();
    view.unmount();
  }
});

test("a dialog inside another that closes before the outer's frame gives the focus to the outer", async () => {
  const user = userEvent.setup();
  const view = render(
    <KeymapProvider>
      <NestedInAChild />
    </KeymapProvider>
  );
  const frames = holdFrames();
  try {
    await user.click(view.getByRole("button", { name: "Opener" }));
    const outer = view.getByRole("dialog", { name: "Outer" });
    expect(
      outer.getAttribute("tabindex"),
      "the outer dialog could take no focus back from the inner one before its frame"
    ).toBe("-1");
    await user.keyboard("{Escape}");
    expect(
      view.queryByRole("dialog", { name: "Inner" }),
      "Escape left the inner dialog open"
    ).toBeNull();
    expect(document.activeElement, "the inner dialog gave the focus to no part of the outer").toBe(
      outer
    );
    frames.run();
    expect(document.activeElement, "the outer's frame gave the focus to no control of it").toBe(
      view.getByRole("button", { name: "First control of Outer" })
    );
  } finally {
    frames.restore();
    view.unmount();
  }
});

test("a dialog whose only controls are inside a dialog inside it gets the focus back on itself", async () => {
  const user = userEvent.setup();
  const view = render(
    <KeymapProvider>
      <NestedInAChild outerControl={false} />
    </KeymapProvider>
  );
  const frames = holdFrames();
  try {
    await user.click(view.getByRole("button", { name: "Opener" }));
    frames.run();
    expect(
      view.getByRole("dialog", { name: "Outer" }).getAttribute("tabindex"),
      "the outer dialog, with no field of its own, stopped being focusable at its frame"
    ).toBe("-1");
    await user.keyboard("{Escape}");
    expect(
      view.queryByRole("dialog", { name: "Inner" }),
      "Escape left the inner dialog open"
    ).toBeNull();
    expect(
      document.activeElement,
      "the inner dialog gave the focus to the body, not to the outer"
    ).toBe(view.getByRole("dialog", { name: "Outer" }));
    await user.keyboard("{Escape}");
    expect(document.activeElement, "the outer dialog gave the focus back to no opener").toBe(
      view.getByRole("button", { name: "Opener" })
    );
  } finally {
    frames.restore();
    view.unmount();
  }
});

function SheetThatOpensASheetWithThread() {
  const [sheet, setSheet] = useState(false);
  const [pair, setPair] = useState(false);
  const [thread, setThread] = useState(false);
  const sheetDialog = useDialog<HTMLDivElement>({ onClose: () => setSheet(false), open: sheet });
  const pairDialog = useDialog<HTMLDivElement>({ onClose: () => setPair(false), open: pair });
  const threadDialog = useDialog<HTMLDivElement>({
    onClose: () => setThread(false),
    open: pair && thread,
  });
  return (
    <>
      <button onClick={() => setSheet(true)} type="button">
        Menu
      </button>
      {sheet ? (
        <div aria-label="Sheet" ref={sheetDialog.containerRef} role="dialog">
          <button
            onClick={() => {
              setSheet(false);
              setPair(true);
              setThread(true);
            }}
            type="button"
          >
            Open the pair
          </button>
        </div>
      ) : null}
      {pair ? (
        <div aria-label="Pair" ref={pairDialog.containerRef} role="dialog">
          <button type="button">First control of Pair</button>
          {thread ? (
            <div aria-label="Thread" ref={threadDialog.containerRef} role="dialog">
              <button type="button">First control of Thread</button>
            </div>
          ) : null}
        </div>
      ) : null}
    </>
  );
}

test("a pair of one component opened as another closes gives the focus back in turn, then to that one's opener", async () => {
  const user = userEvent.setup();
  const view = render(
    <KeymapProvider>
      <SheetThatOpensASheetWithThread />
    </KeymapProvider>
  );
  const frames = holdFrames();
  try {
    await user.click(view.getByRole("button", { name: "Menu" }));
    frames.run();
    await user.click(view.getByRole("button", { name: "Open the pair" }));
    expect(document.activeElement, "the thread took no focus as it opened").toBe(
      view.getByRole("dialog", { name: "Thread" })
    );
    frames.run();
    await user.keyboard("{Escape}");
    expect(document.activeElement, "the thread gave the focus to no control of the pair").toBe(
      view.getByRole("button", { name: "First control of Pair" })
    );
    await user.keyboard("{Escape}");
    expect(view.queryByRole("dialog", { name: "Pair" }), "Escape left the pair open").toBeNull();
    expect(document.activeElement, "the pair gave the focus back to no opener").toBe(
      view.getByRole("button", { name: "Menu" })
    );
  } finally {
    frames.restore();
    view.unmount();
  }
});

test("a dialog opened inside another in one commit gives the focus back into the other", async () => {
  const user = userEvent.setup();
  const view = render(
    <KeymapProvider>
      <NestedInOneComponent />
    </KeymapProvider>
  );
  const frames = holdFrames();
  try {
    await user.click(view.getByRole("button", { name: "Opener" }));
    expect(document.activeElement, "the inner dialog took no focus as it opened").toBe(
      view.getByRole("dialog", { name: "Inner" })
    );
    frames.run();
    await user.keyboard("{Escape}");
    expect(
      view.queryByRole("dialog", { name: "Inner" }),
      "Escape left the inner dialog open"
    ).toBeNull();
    expect(
      document.activeElement,
      "the inner dialog gave the focus to no control of the outer dialog"
    ).toBe(view.getByRole("button", { name: "First control of Outer" }));
  } finally {
    frames.restore();
    view.unmount();
  }
});

function Palette({ onClose }: { onClose: () => void }) {
  const [filter, setFilter] = useState(false);
  const [status, setStatus] = useState(false);
  const dialog = useDialog<HTMLDivElement>({ onClose, open: true });
  return (
    <div aria-label="Palette" ref={dialog.containerRef} role="dialog">
      <input aria-label="Palette words" />
      <PanelTrigger label="Filter" onOpenChange={setFilter} open={filter}>
        {() => (
          <>
            <button type="button">Author</button>
            <PanelTrigger label="Status" onOpenChange={setStatus} open={status}>
              {() => <button type="button">Todo</button>}
            </PanelTrigger>
          </>
        )}
      </PanelTrigger>
    </div>
  );
}

function PageWithPalette() {
  const [searching, setSearching] = useState(false);
  return (
    <>
      <button onClick={() => setSearching(true)} type="button">
        Search
      </button>
      <button type="button">Elsewhere</button>
      {searching ? <Palette onClose={() => setSearching(false)} /> : null}
    </>
  );
}

for (const { control, opens, where } of [
  { control: "Author", opens: ["Filter"], where: "a panel of its own" },
  { control: "Todo", opens: ["Filter", "Status"], where: "a panel opened inside its own panel" },
]) {
  test(`a dialog's late frame leaves the focus on a control of ${where}, outside the dialog's element`, async () => {
    const user = userEvent.setup();
    const view = render(
      <KeymapProvider>
        <PageWithPalette />
      </KeymapProvider>
    );
    const frames = holdFrames();
    try {
      await user.click(view.getByRole("button", { name: "Search" }));
      const palette = view.getByRole("dialog", { name: "Palette" });
      for (const name of opens) {
        await user.click(view.getByRole("button", { name }));
      }
      const held = view.getByRole("button", { name: control });
      act(() => held.focus());
      expect(held.isConnected, `${control} is on no page`).toBe(true);
      expect(document.activeElement, `${control} took no focus`).toBe(held);
      expect(palette.contains(held), `${control} is inside the palette's element`).toBe(false);
      expect(palette.getAttribute("tabindex"), "the palette took no focus as it opened").toBe("-1");
      frames.run();
      expect(palette.getAttribute("tabindex"), "the palette's frame did not run").toBeNull();
      expect(document.activeElement, `the palette's frame took the focus from ${control}`).toBe(
        held
      );
    } finally {
      view.unmount();
      frames.restore();
    }
  });
}

function PaletteInsideAPanel() {
  const [more, setMore] = useState(false);
  const [labels, setLabels] = useState(false);
  const [searching, setSearching] = useState(false);
  return (
    <PanelTrigger label="More" onOpenChange={setMore} open={more}>
      {() => (
        <>
          <button type="button">Snooze</button>
          <PanelTrigger label="Labels" onOpenChange={setLabels} open={labels}>
            {() => <button type="button">bug</button>}
          </PanelTrigger>
          <button onClick={() => setSearching(true)} type="button">
            Search
          </button>
          {searching ? <Palette onClose={() => setSearching(false)} /> : null}
        </>
      )}
    </PanelTrigger>
  );
}

for (const { control, list, where } of [
  { control: "Snooze", list: "More", where: "the panel the dialog is drawn inside" },
  { control: "bug", list: "Labels", where: "a panel opened inside the panel it is drawn inside" },
]) {
  test(`a dialog's late frame takes the focus from a control of ${where} to its field`, async () => {
    const user = userEvent.setup();
    const view = render(
      <KeymapProvider>
        <PaletteInsideAPanel />
      </KeymapProvider>
    );
    const frames = holdFrames();
    try {
      await user.click(view.getByRole("button", { name: "More" }));
      await user.click(view.getByRole("button", { name: "Search" }));
      const palette = view.getByRole("dialog", { name: "Palette" });
      if (list === "Labels") await user.click(view.getByText("Labels"));
      const away = view.getByText(control);
      act(() => away.focus());
      expect(document.activeElement, `${control} took no focus`).toBe(away);
      expect(palette.contains(away), `${control} is inside the palette's element`).toBe(false);
      frames.run();
      expect(view.queryByRole("dialog", { name: list }), `the ${list} panel closed`).not.toBeNull();
      expect(document.activeElement, `the palette's frame left the focus on ${control}`).toBe(
        view.getByRole("textbox", { name: "Palette words" })
      );
    } finally {
      view.unmount();
      frames.restore();
    }
  });
}

test("a dialog's late frame takes the focus from a control of the page to its field", async () => {
  const user = userEvent.setup();
  const view = render(
    <KeymapProvider>
      <PageWithPalette />
    </KeymapProvider>
  );
  const frames = holdFrames();
  try {
    await user.click(view.getByRole("button", { name: "Search" }));
    const elsewhere = view.getByText("Elsewhere");
    act(() => elsewhere.focus());
    expect(document.activeElement, "Elsewhere took no focus").toBe(elsewhere);
    frames.run();
    expect(document.activeElement, "the palette's frame left the focus on the page").toBe(
      view.getByRole("textbox", { name: "Palette words" })
    );
  } finally {
    view.unmount();
    frames.restore();
  }
});

function PanelThatOpensThePalette() {
  const [filters, setFilters] = useState(false);
  const [searching, setSearching] = useState(false);
  return (
    <>
      <PanelTrigger label="Filters" onOpenChange={setFilters} open={filters}>
        {() => (
          <button onClick={() => setSearching(true)} type="button">
            Search
          </button>
        )}
      </PanelTrigger>
      {searching ? <Palette onClose={() => setSearching(false)} /> : null}
    </>
  );
}

test("under StrictMode a panel closes as a dialog opens outside it, and again once both are opened again", async () => {
  const user = userEvent.setup();
  const view = render(
    <StrictMode>
      <KeymapProvider>
        <PanelThatOpensThePalette />
      </KeymapProvider>
    </StrictMode>
  );
  try {
    for (const round of ["first", "second"]) {
      await user.click(view.getByRole("button", { name: "Filters" }));
      await user.click(view.getByRole("button", { name: "Search" }));
      expect(view.getByRole("dialog", { name: "Palette" })).toBeTruthy();
      expect(
        view.queryByRole("dialog", { name: "Filters" }),
        `the palette's ${round} opening left the panel open`
      ).toBeNull();
      await user.keyboard("{Escape}");
      expect(
        view.queryByRole("dialog", { name: "Palette" }),
        "Escape left the palette open"
      ).toBeNull();
    }
  } finally {
    view.unmount();
  }
});

function AutofocusedStatusList() {
  const [open, setOpen] = useState(true);
  return (
    <PanelTrigger label="Status" onOpenChange={setOpen} open={open}>
      {() => (
        <>
          <button type="button">Open</button>
          <input
            aria-label="Status words"
            // biome-ignore lint/a11y/noAutofocus: the box this row is about, which takes the focus as it mounts
            autoFocus
          />
        </>
      )}
    </PanelTrigger>
  );
}

function StatusListOfTheSameCommit() {
  const [open, setOpen] = useState(true);
  const trigger = useRef<HTMLButtonElement>(null);
  return (
    <>
      <button onClick={() => setOpen(true)} ref={trigger} type="button">
        Status
      </button>
      {open ? (
        <AnchoredPanel
          anchorRef={trigger}
          className=""
          label="Status"
          onDismiss={() => setOpen(false)}
          role="dialog"
        >
          <input
            aria-label="Status words"
            // biome-ignore lint/a11y/noAutofocus: the box this row is about, which takes the focus as it mounts
            autoFocus
          />
        </AnchoredPanel>
      ) : null}
    </>
  );
}

function SheetWithAnAutofocusedList({ list = <AutofocusedStatusList /> }: { list?: ReactNode }) {
  const [open, setOpen] = useState(false);
  const sheet = useDialog<HTMLDivElement>({ onClose: () => setOpen(false), open });
  return (
    <>
      <button onClick={() => setOpen(true)} type="button">
        Edit
      </button>
      {open ? (
        <div aria-label="Sheet" ref={sheet.containerRef} role="dialog">
          <input aria-label="Sheet words" />
          {list}
        </div>
      ) : null}
    </>
  );
}

for (const { drawn, list, sameCommit } of [
  { drawn: "by hand", list: <StatusListOfTheSameCommit />, sameCommit: true },
  { drawn: "by the design package", list: <AutofocusedStatusList />, sameCommit: false },
]) {
  test(`a dialog opened with its own panel, drawn ${drawn}, in one commit leaves the focus on the panel's box that took it as it mounted`, async () => {
    const user = userEvent.setup();
    const view = render(
      <KeymapProvider>
        <SheetWithAnAutofocusedList list={list} />
      </KeymapProvider>
    );
    const frames = holdFrames();
    try {
      await user.click(view.getByRole("button", { name: "Edit" }));
      const sheet = view.getByRole("dialog", { name: "Sheet" });
      const box = view.getByRole("textbox", { name: "Status words" });
      expect(sheet.contains(box), "the list's box is inside the sheet's element").toBe(false);
      expect(
        document.activeElement,
        "the sheet took the focus from its list's box as it opened"
      ).toBe(box);
      if (sameCommit) {
        expect(
          sheet.getAttribute("tabindex"),
          "the sheet made itself focusable as it opened"
        ).toBeNull();
      }
      expect(frames.pending(), "the sheet asked for no frame").toBeGreaterThan(0);
      frames.run();
      expect(document.activeElement, "the sheet's frame took the focus from its list's box").toBe(
        box
      );
      expect(
        sheet.getAttribute("tabindex"),
        "the sheet stayed focusable after its first frame"
      ).toBeNull();
    } finally {
      view.unmount();
      frames.restore();
    }
  });
}

for (const { afterInitialFrames, oneComponent } of [
  { afterInitialFrames: false, oneComponent: false },
  { afterInitialFrames: true, oneComponent: false },
  { afterInitialFrames: false, oneComponent: true },
  { afterInitialFrames: true, oneComponent: true },
]) {
  test(`a nested dialog${oneComponent ? " in the outer's component, the outer hook first," : ""} opened with its own autofocused panel gives the focus back to the outer dialog, closing ${afterInitialFrames ? "after" : "before"} the initial frames`, async () => {
    const user = userEvent.setup();
    const Pair = oneComponent ? NestedInOneComponent : NestedInAChild;
    const view = render(
      <KeymapProvider>
        <Pair>
          <AutofocusedStatusList />
        </Pair>
      </KeymapProvider>
    );
    const frames = holdFrames();
    try {
      await user.click(view.getByRole("button", { name: "Opener" }));
      const outer = view.getByRole("dialog", { name: "Outer" });
      const inner = view.getByRole("dialog", { name: "Inner" });
      const box = view.getByRole("textbox", { name: "Status words" });
      expect(inner.contains(box), "the list's box is inside the inner dialog's element").toBe(
        false
      );
      expect(
        document.activeElement,
        "a dialog took the focus from the list's box as it opened"
      ).toBe(box);
      expect(frames.pending(), "the dialogs asked for no frame").toBeGreaterThan(0);
      if (afterInitialFrames) {
        frames.run();
        expect(document.activeElement, "a dialog's frame took the focus from the list's box").toBe(
          box
        );
      }
      await user.keyboard("{Escape}");
      expect(
        view.queryByRole("dialog", { name: "Status" }),
        "the first Escape left the Status list open"
      ).toBeNull();
      expect(
        document.activeElement,
        "the Status list gave the focus back to no trigger inside the inner dialog"
      ).toBe(view.getByRole("button", { name: "Status" }));
      expect(inner.isConnected, "the first Escape closed the inner dialog with its list").toBe(
        true
      );
      await user.keyboard("{Escape}");
      expect(
        view.queryByRole("dialog", { name: "Inner" }),
        "the second Escape left the inner dialog open"
      ).toBeNull();
      const outerControl = view.getByRole("button", { name: "First control of Outer" });
      expect(
        document.activeElement,
        afterInitialFrames
          ? "the inner dialog gave the focus to no first control of the outer dialog"
          : "the inner dialog gave the focus to no outer dialog before its initial frame"
      ).toBe(afterInitialFrames ? outerControl : outer);
      if (!afterInitialFrames) {
        expect(
          outer.getAttribute("tabindex"),
          "the outer dialog could take no focus back before its initial frame"
        ).toBe("-1");
      }
      frames.run();
      expect(
        document.activeElement,
        "the outer dialog's frame gave the focus to no first control of its own"
      ).toBe(outerControl);
      expect(
        outer.getAttribute("tabindex"),
        "the outer dialog stayed focusable after its initial frame"
      ).toBeNull();
    } finally {
      view.unmount();
      frames.restore();
    }
  });
}

for (const staysMounted of [false, true]) {
  test(`a dialog opened with its own autofocused panel as another closes leaves the focus on the panel's box${staysMounted ? ", the closing one's element still mounted" : ""}`, async () => {
    const user = userEvent.setup();
    const view = render(
      <KeymapProvider>
        <SheetThatOpensAnother onMenu={() => {}} staysMounted={staysMounted} withList />
      </KeymapProvider>
    );
    const frames = holdFrames();
    const focused: Element[] = [];
    const recordFocus = (event: FocusEvent) => {
      if (event.target instanceof Element) focused.push(event.target);
    };
    try {
      await user.click(view.getByRole("button", { name: "Menu" }));
      frames.run();
      document.addEventListener("focusin", recordFocus);
      await user.click(view.getByRole("button", { name: "Search" }));
      expect(view.queryByLabelText("Sheet"), "Search left the sheet open").toBeNull();
      const search = view.getByRole("dialog", { name: "Search" });
      const list = view.getByRole("dialog", { name: "Status" });
      expect(
        focused
          .filter((element) => !search.contains(element) && !list.contains(element))
          .map(
            (element) =>
              `${element.tagName} ${element.getAttribute("aria-label") ?? element.textContent}`
          ),
        "the closing sheet gave the focus to a control behind the Search dialog"
      ).toEqual([]);
      const box = view.getByRole("textbox", { name: "Status words" });
      expect(search.contains(box), "the list's box is inside the Search dialog's element").toBe(
        false
      );
      expect(
        document.activeElement,
        "the closing sheet took the focus from the Search dialog's list box"
      ).toBe(box);
      frames.run();
      expect(
        document.activeElement,
        "the Search dialog's frame took the focus from its list's box"
      ).toBe(box);
      await user.keyboard("{Escape}");
      expect(
        view.queryByRole("dialog", { name: "Status" }),
        "the first Escape left the Status list open"
      ).toBeNull();
      expect(
        document.activeElement,
        "the Status list gave the focus back to no trigger inside the Search dialog"
      ).toBe(view.getByRole("button", { name: "Status" }));
      expect(search.isConnected, "the first Escape closed the Search dialog with its list").toBe(
        true
      );
    } finally {
      document.removeEventListener("focusin", recordFocus);
      view.unmount();
      frames.restore();
    }
  });
}

test("three nested dialogs of one component, the outer hook first, opened with the innermost's own autofocused panel give the focus back each to the nearest one around it", async () => {
  const user = userEvent.setup();
  const view = render(
    <KeymapProvider>
      <NestedInOneComponent withMiddle>
        <AutofocusedStatusList />
      </NestedInOneComponent>
    </KeymapProvider>
  );
  const frames = holdFrames();
  try {
    await user.click(view.getByRole("button", { name: "Opener" }));
    const box = view.getByRole("textbox", { name: "Status words" });
    expect(document.activeElement, "a dialog took the focus from the list's box as it opened").toBe(
      box
    );
    frames.run();
    expect(document.activeElement, "a dialog's frame took the focus from the list's box").toBe(box);
    for (const label of ["Outer", "Middle"]) {
      expect(
        view.getByRole("dialog", { name: label }).getAttribute("tabindex"),
        `the ${label} dialog stayed focusable after its initial frame`
      ).toBeNull();
    }
    await user.keyboard("{Escape}");
    expect(
      view.queryByRole("dialog", { name: "Status" }),
      "the first Escape left the Status list open"
    ).toBeNull();
    expect(
      document.activeElement,
      "the Status list gave the focus back to no trigger inside the inner dialog"
    ).toBe(view.getByRole("button", { name: "Status" }));
    await user.keyboard("{Escape}");
    expect(
      view.queryByRole("dialog", { name: "Inner" }),
      "the second Escape left the inner dialog open"
    ).toBeNull();
    expect(
      document.activeElement,
      "the inner dialog gave the focus to no first control of the middle dialog, the nearest around it"
    ).toBe(view.getByRole("button", { name: "First control of Middle" }));
    await user.keyboard("{Escape}");
    expect(
      view.queryByRole("dialog", { name: "Middle" }),
      "the third Escape left the middle dialog open"
    ).toBeNull();
    expect(
      document.activeElement,
      "the middle dialog gave the focus to no first control of the outer dialog"
    ).toBe(view.getByRole("button", { name: "First control of Outer" }));
  } finally {
    view.unmount();
    frames.restore();
  }
});

test("a dialog in a child component inside a nested pair of one component, opened with them and its own autofocused panel, gives the focus back to the pair's inner dialog, which gives it to the outer", async () => {
  const user = userEvent.setup();
  const view = render(
    <KeymapProvider>
      <NestedInOneComponent>
        <ChildDialog label="Innermost">
          <AutofocusedStatusList />
        </ChildDialog>
      </NestedInOneComponent>
    </KeymapProvider>
  );
  const frames = holdFrames();
  try {
    await user.click(view.getByRole("button", { name: "Opener" }));
    const box = view.getByRole("textbox", { name: "Status words" });
    expect(document.activeElement, "a dialog took the focus from the list's box as it opened").toBe(
      box
    );
    frames.run();
    expect(document.activeElement, "a dialog's frame took the focus from the list's box").toBe(box);
    await user.keyboard("{Escape}");
    expect(
      view.queryByRole("dialog", { name: "Status" }),
      "the first Escape left the Status list open"
    ).toBeNull();
    expect(
      document.activeElement,
      "the Status list gave the focus back to no trigger inside the innermost dialog"
    ).toBe(view.getByRole("button", { name: "Status" }));
    await user.keyboard("{Escape}");
    expect(
      view.queryByRole("dialog", { name: "Innermost" }),
      "the second Escape left the innermost dialog open"
    ).toBeNull();
    expect(
      document.activeElement,
      "the innermost dialog gave the focus to no first control of the pair's inner dialog"
    ).toBe(view.getByRole("button", { name: "First control of Inner" }));
    await user.keyboard("{Escape}");
    expect(
      view.queryByRole("dialog", { name: "Inner" }),
      "the third Escape left the pair's inner dialog open"
    ).toBeNull();
    expect(
      document.activeElement,
      "the pair's inner dialog gave the focus to no first control of the outer dialog"
    ).toBe(view.getByRole("button", { name: "First control of Outer" }));
  } finally {
    view.unmount();
    frames.restore();
  }
});

test("a dialog opened with its own autofocused panel inside a dialog whose first frame has run leaves that dialog unfocusable", async () => {
  const user = userEvent.setup();
  const view = render(
    <KeymapProvider>
      <ChildDialog label="Sheet" opener="Open the sheet">
        <ChildDialog label="Inner" opener="Open the inner">
          <AutofocusedStatusList />
        </ChildDialog>
      </ChildDialog>
    </KeymapProvider>
  );
  const frames = holdFrames();
  try {
    await user.click(view.getByRole("button", { name: "Open the sheet" }));
    frames.run();
    const sheet = view.getByRole("dialog", { name: "Sheet" });
    await user.click(view.getByRole("button", { name: "Open the inner" }));
    expect(
      view.queryByRole("dialog", { name: "Inner" }),
      "the press opened no inner dialog"
    ).not.toBeNull();
    expect(
      sheet.getAttribute("tabindex"),
      "the inner dialog made the sheet focusable as it opened after the sheet's frame"
    ).toBeNull();
    frames.run();
    expect(
      sheet.getAttribute("tabindex"),
      "the sheet was focusable after the inner dialog's frame"
    ).toBeNull();
    await user.keyboard("{Escape}");
    expect(
      view.queryByRole("dialog", { name: "Status" }),
      "the first Escape left the Status list open"
    ).toBeNull();
    await user.keyboard("{Escape}");
    expect(
      view.queryByRole("dialog", { name: "Inner" }),
      "the second Escape left the inner dialog open"
    ).toBeNull();
    expect(
      sheet.getAttribute("tabindex"),
      "the sheet was focusable after the inner dialog closed"
    ).toBeNull();
  } finally {
    view.unmount();
    frames.restore();
  }
});

function SheetWithAMountedThread({ closeThread }: { closeThread: { current: () => void } }) {
  const [thread, setThread] = useState(false);
  const [list, setList] = useState(false);
  const threadDialog = useDialog<HTMLDivElement>({ onClose: () => setThread(false), open: thread });
  closeThread.current = () => setThread(false);
  return (
    <Dialog label="Sheet" onClose={() => {}} open>
      <button onClick={() => setThread(true)} type="button">
        Open the thread
      </button>
      {/* biome-ignore lint/a11y/useAriaPropsSupportedByRole: named only while it is an open dialog, so a closed thread is no dialog of that name; its role follows the open state, as the margin sheet's thread section's does */}
      <div
        aria-label={thread ? "Thread" : undefined}
        ref={threadDialog.containerRef}
        role={thread ? "dialog" : undefined}
      >
        <PanelTrigger label="Status" onOpenChange={setList} open={list}>
          {() => <button type="button">Todo</button>}
        </PanelTrigger>
      </div>
    </Dialog>
  );
}

test("a dialog that stays mounted as it closes, the focus in its own panel, gives the focus back to its opener", async () => {
  const user = userEvent.setup();
  const closeThread = { current: () => {} };
  const frames = holdFrames();
  const view = render(
    <KeymapProvider>
      <SheetWithAMountedThread closeThread={closeThread} />
    </KeymapProvider>
  );
  try {
    frames.run();
    await user.click(view.getByRole("button", { name: "Open the thread" }));
    frames.run();
    await user.click(view.getByRole("button", { name: "Status" }));
    const thread = view.getByRole("dialog", { name: "Thread" });
    const list = view.getByRole("dialog", { name: "Status" });
    expect(thread.contains(list), "the thread's list is inside the thread's element").toBe(false);
    expect(
      list.contains(document.activeElement),
      "the Status list took no focus as it opened"
    ).toBe(true);
    act(() => closeThread.current());
    expect(view.queryByRole("dialog", { name: "Thread" }), "the thread stayed open").toBeNull();
    expect(
      document.activeElement,
      "the closing thread left the focus in its own list, not on its opener"
    ).toBe(view.getByRole("button", { name: "Open the thread" }));
  } finally {
    view.unmount();
    frames.restore();
  }
});

test("tester: a nested dialog of one component keeps the tabindex its page set on the outer element", async () => {
  const user = userEvent.setup();
  const view = render(
    <KeymapProvider>
      <NestedInOneComponent outerTabIndex={0}>
        <AutofocusedStatusList />
      </NestedInOneComponent>
    </KeymapProvider>
  );
  const frames = holdFrames();
  try {
    await user.click(view.getByRole("button", { name: "Opener" }));
    const outer = view.getByRole("dialog", { name: "Outer" });
    const box = view.getByRole("textbox", { name: "Status words" });
    expect(document.activeElement, "a dialog took the focus from the list's box as it opened").toBe(
      box
    );
    expect(
      outer.getAttribute("tabindex"),
      "the inner dialog changed the tabindex the page set on the outer dialog as it opened"
    ).toBe("0");
    frames.run();
    expect(
      outer.getAttribute("tabindex"),
      "the outer dialog's frame took off the tabindex the page set on it"
    ).toBe("0");
    await user.keyboard("{Escape}");
    await user.keyboard("{Escape}");
    expect(
      view.queryByRole("dialog", { name: "Inner" }),
      "the second Escape left the inner dialog open"
    ).toBeNull();
    frames.run();
    expect(
      outer.getAttribute("tabindex"),
      "the tabindex the page set on the outer dialog was gone after the inner dialog closed"
    ).toBe("0");
  } finally {
    view.unmount();
    frames.restore();
  }
});

test("a dialog whose first frame is pending keeps ownership of its temporary tabindex when a child opens with its own autofocused panel", async () => {
  const user = userEvent.setup();
  const view = render(
    <KeymapProvider>
      <ChildDialog label="Sheet" opener="Open the sheet">
        <ChildDialog label="Inner" opener="Open the inner">
          <AutofocusedStatusList />
        </ChildDialog>
      </ChildDialog>
    </KeymapProvider>
  );
  const frames = holdFrames();
  try {
    await user.click(view.getByRole("button", { name: "Open the sheet" }));
    const sheet = view.getByRole("dialog", { name: "Sheet" });
    expect(
      sheet.getAttribute("tabindex"),
      "the sheet took no temporary tabindex as it opened"
    ).toBe("-1");
    expect(frames.pending(), "the sheet asked for no frame").toBeGreaterThan(0);
    await user.click(view.getByRole("button", { name: "Open the inner" }));
    const box = view.getByRole("textbox", { name: "Status words" });
    expect(document.activeElement, "the inner dialog took the focus from its list's box").toBe(box);
    frames.run();
    expect(document.activeElement, "a dialog's frame took the focus from the list's box").toBe(box);
    expect(
      sheet.getAttribute("tabindex"),
      "the sheet kept its temporary tabindex after its initial frame"
    ).toBeNull();
  } finally {
    view.unmount();
    frames.restore();
  }
});

for (const target of ["saved", "veto", "override"] as const) {
  test(`a cleanup-time ${target} return target is read once before a nested dialog inherits it`, async () => {
    const user = userEvent.setup();
    const override = document.body.appendChild(document.createElement("button"));
    override.textContent = "Override";
    let reads = 0;
    const view = render(
      <KeymapProvider>
        <SheetThatOpensAnother
          onMenu={() => {}}
          restoreFocusTo={() => {
            reads += 1;
            return target === "saved" ? undefined : target === "veto" ? null : override;
          }}
          staysMounted={false}
          withInner
        />
      </KeymapProvider>
    );
    const frames = holdFrames();
    try {
      await user.click(view.getByRole("button", { name: "Menu" }));
      frames.run();
      expect(reads, "the return override was read before cleanup").toBe(0);
      await user.click(view.getByRole("button", { name: "Search" }));
      expect(reads, "the return override was not read once at cleanup").toBe(1);
      expect(document.activeElement, "the closing sheet took the nested dialog's focus").toBe(
        view.getByRole("dialog", { name: "Inner" })
      );
      frames.run();
      await user.keyboard("{Escape}");
      expect(document.activeElement, "the inner dialog lost its own return into Search").toBe(
        view.getByRole("button", { name: "First control of Search" })
      );
      await user.keyboard("{Escape}");
      expect(
        document.activeElement,
        `the nested dialog inherited a forbidden ${target} target`
      ).toBe(
        target === "saved"
          ? view.getByRole("button", { name: "Menu" })
          : target === "veto"
            ? document.body
            : override
      );
    } finally {
      frames.restore();
      view.unmount();
      override.remove();
    }
  });
}

test("a vetoed hidden parent gives its surviving nested dialog no return target", async () => {
  const user = userEvent.setup();
  const frames = holdFrames();
  function Parent({ open, inner }: { open: boolean; inner: boolean }) {
    const dialog = useDialog<HTMLDivElement>({
      onClose: () => {},
      open,
      restoreFocusTo: () => null,
    });
    return (
      <div hidden={!open} ref={dialog.containerRef}>
        <button type="button">Parent field</button>
        <Dialog label="Surviving child" onClose={() => {}} open={inner} />
      </div>
    );
  }
  const draw = (open: boolean, inner: boolean) => (
    <KeymapProvider>
      <button type="button">Persistent opener</button>
      <Parent inner={inner} open={open} />
    </KeymapProvider>
  );
  const view = render(draw(false, false));
  try {
    act(() => view.getByRole("button", { name: "Persistent opener" }).focus());
    view.rerender(draw(true, true));
    frames.run();
    const childField = view.getByRole("button", { name: "First control of Surviving child" });
    expect(document.activeElement, "the nested dialog took no focus before the parent closed").toBe(
      childField
    );
    act(() => childField.blur());
    view.rerender(draw(false, true));
    expect(document.activeElement, "hiding the vetoed parent moved the focus").toBe(document.body);
    await user.keyboard("{Escape}");
    view.rerender(draw(false, false));
    expect(document.activeElement, "the surviving dialog restored its vetoed parent's target").toBe(
      document.body
    );
  } finally {
    frames.restore();
    view.unmount();
  }
});

function AskedByPageKey({ answer }: { answer: Promise<void> }): ReactNode {
  const [open, setOpen] = useState(false);
  useKeymap("global", [
    {
      effect: "moves the reader",
      id: "ask",
      keys: "Shift+R",
      label: "Ask",
      run: () => setOpen(true),
    },
  ]);
  return (
    <>
      <button type="button">Elsewhere</button>
      <main id="main-content" tabIndex={-1}>
        <Dialog label="Question" onClose={() => setOpen(false)} open={open}>
          <button onClick={() => void answer.then(() => setOpen(false))} type="button">
            Send
          </button>
        </Dialog>
      </main>
    </>
  );
}

function PanelThatIsADialogForAWhile({ open }: { open: boolean }): ReactNode {
  const dialog = useDialog<HTMLDivElement>({ onClose: () => {}, open });
  return (
    <>
      <main>
        <button type="button">Open panel</button>
      </main>
      <div ref={dialog.containerRef}>
        <button type="button">In the panel</button>
      </div>
    </>
  );
}

test.each([
  ["gives a focus that is lost to the main part of the page", false],
  ["leaves the focus on a control the reader went to", true],
] as const)(
  "a dialog opened with no focus that closes with its answer %s",
  async (_title, went) => {
    const answer = Promise.withResolvers<void>();
    const user = userEvent.setup();
    const view = render(
      <KeymapProvider>
        <AskedByPageKey answer={answer.promise} />
      </KeymapProvider>
    );
    try {
      expect(document.activeElement, "the page opened with a focus").toBe(document.body);
      const elsewhere = view.getByRole("button", { name: "Elsewhere" });
      await user.keyboard("{Shift>}R{/Shift}");
      await user.click(view.getByRole("button", { name: "Send" }));
      await afterFrameAndTasks();
      if (went) act(() => elsewhere.focus());
      await act(async () => answer.resolve());
      await afterFrameAndTasks();
      expect(view.queryByRole("dialog"), "the answer left the dialog open").toBeNull();
      expect(document.activeElement).toBe(went ? elsewhere : view.getByRole("main"));
    } finally {
      disarm();
      view.unmount();
    }
  }
);

test("a panel that stays on the page once it is no dialog no longer stands for its opener", () => {
  const draw = (open: boolean) => (
    <KeymapProvider>
      <PanelThatIsADialogForAWhile open={open} />
    </KeymapProvider>
  );
  const view = render(draw(false));
  try {
    const opener = view.getByRole("button", { name: "Open panel" });
    const inPanel = view.getByRole("button", { name: "In the panel" });
    const main = view.getByRole("main");
    act(() => opener.focus());
    view.rerender(draw(true));
    expect(controlBehind(main, inPanel)).toBe(opener);
    view.rerender(draw(false));
    expect(controlBehind(main, inPanel)).toBe(inPanel);
  } finally {
    view.unmount();
  }
});
