import { expect, spyOn, test } from "bun:test";
import { act, render } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { type ReactNode, StrictMode, useEffect, useRef, useState } from "react";

import { disarm } from "../../__tests__/armed-press";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { heldPress } from "../../components/held-press";
import { PanelTrigger } from "../../components/PanelTrigger";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import { KeymapProvider } from "./KeymapProvider";
import { useKeymap } from "./keymap";
import { type UseDialogOptions, useDialog } from "./useDialog";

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
    // The dialog takes the focus in the commit that opens it, and user-event sends its key to
    // whatever holds the focus, so the focus the dialog took is given up here: the key has to
    // reach the dialog from outside it, as one does after a press on the dialog's own text has
    // given the focus to the page.
    act(() => (document.activeElement as HTMLElement | null)?.blur());
    await user.keyboard("{Escape}");
    expect(closed).toBe(1);
  } finally {
    view.unmount();
  }
});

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
  // Mirrors the phone nav sheet and the Inbox drawer its Peek button opens on top of it
  // (LEGION-547): neither contains the other, so containment alone can't say which is topmost.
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

/** The issue header's Approve, with Request changes over it that Shift+R opens, its focus to start
 *  on the reason field below its Cancel, and `children` drawn inside it after that field. */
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

// The dialog takes the focus in the commit that opens it, so the keys typed straight after the
// press that opened it are its own. A key that still reached the opener pressed it.
test("keys typed straight after a dialog opens land in its initial focus and none in its opener", async () => {
  // No wait between two keys, so Shift+R and the keys after it run in one task; and no frame
  // runs, so nothing a frame would do has happened by the time they are typed.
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

    // What held the focus before the dialog took it is where closing gives it back.
    await user.keyboard("{Escape}");
    expect(view.queryByRole("dialog", { name: "Request changes" })).toBeNull();
    expect(document.activeElement, "closing left the focus off Approve").toBe(approve);
  } finally {
    frames.mockRestore();
    view.unmount();
  }
});

/** A field that focuses itself in a passive effect as it mounts, as the margin sheet's composer
 *  does once the sheet is open (`MentionComposer`'s `autoFocus`). */
function FocusesItselfInAnEffect(): ReactNode {
  const field = useRef<HTMLTextAreaElement>(null);
  useEffect(() => field.current?.focus(), []);
  return <textarea aria-label="Comment" ref={field} />;
}

/** A sheet a press on Open opens, whose Comment field focuses itself: by its own passive effect,
 *  or by `autoFocus`, which React carries out in the commit before any layout effect of the
 *  sheet's. Its Close comes first, where the sheet's own initial focus would go. */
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

// A field inside the dialog that focuses itself as the dialog opens keeps that focus: one that
// did so first is left alone, and one that does so after the dialog has moved the focus moves it
// last. Either way, closing gives the focus back to the control the dialog was opened from, as
// WAI-ARIA's dialog pattern has it, and not to the page's body. So it does after the `autoFocus`
// field, which takes the focus in the commit that opens the dialog, before any layout effect of
// the dialog's, and which the dialog's close unmounts.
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

/** A control that opens a dialog over itself, as Approve's Shift+R opens Request changes over
 *  Approve, and counts its own presses. */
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

// A dialog that names no control gives the focus to its first control a frame after it opens, and
// a loaded machine draws that frame late. A key typed before it reaches nothing behind the dialog:
// the dialog holds the focus itself from the commit that opens it. The frame is held here, so the
// first control never takes it.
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

// In its first frame the dialog itself holds the focus, and it is the first element of the dialog
// in the Tab order, so a Shift+Tab from it would leave the dialog for the control behind it. The
// hook sends that Shift+Tab to the dialog's last control instead, and the key typed after it
// lands there, not on the control that opened the dialog.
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

/** Holds every animation frame the hook asks for until `run`, as a loaded machine draws its next
 *  frame late. A cancelled frame does not run. */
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

// The frame after it opens, the dialog gives the focus to its first control, and its element is
// focusable no longer: a press on the dialog's text puts the focus on the page's body, as it did
// before the dialog took the focus as it opened.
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

// The trap wraps at the stops the keyboard reaches, in the browser's Tab order: a disclosure's
// summary is one, as a button is, and a control the page took out of the Tab order with
// `tabindex="-1"` is none, as a tab of a tab list other than the selected one is not; nor is a
// `disabled` control, which the keyboard passes over. A trap that took either control for the
// dialog's last stop would let Tab from the summary leave the dialog for the page behind it, and
// aim Shift+Tab from the first control at a control no key reaches.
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

/** A control that opens a dialog naming its Confirm button as the control it opens on
 *  (`initialFocusRef`), as `ConfirmDialog` does, and counts the presses of that Confirm. */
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

// A named button is no field to type into: an Enter or a Space typed in the dialog's first frame,
// before the reader has seen what the dialog asks, would press it, and a Confirm would confirm.
// So a dialog that names one holds the focus itself as it opens, as one that names nothing does,
// and gives the focus to the button a frame later. A loaded machine draws that frame late, so the
// row holds it while it types.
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

// A dialog that names a text field gives it the focus in the commit that opens it, so the field
// holds the focus from then on, and a move of the focus from it to the page or the body before the
// dialog's first frame is the reader's: an Escape that the page takes from the field for itself
// takes the caret out of it and leaves the focus on the body (`ThreadRecord.tsx`). A first frame
// drawn after that, as a loaded machine draws it, leaves the focus there and does not hand it back
// to the field. The row holds the frame while the focus moves.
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

// A dialog that opens inside one whose first frame is still to run, with the focus in a panel of
// its own, gives the focus back to that dialog's element (`giveBackToEnclosing`), and closed before
// that frame it puts the focus there. That focus is the hook's, not the reader's, even in a dialog
// whose named text field took the focus as it opened: the frame hands it to the field, and the
// element stops being focusable.
test("a focus a dialog inside gives back to a dialog's element before its first frame goes to the dialog's named text field", async () => {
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

/** A sheet whose own Search closes it and opens another dialog in one handler, as the navigation
 *  sheet's Search and New issue do (`app.tsx`). With `staysMounted`, the closed sheet keeps its
 *  element and its Search, as the margin sheet's `aside` does; otherwise it is removed. With
 *  `withInner`, Search opens a second dialog inside the Search dialog, in a child component, in
 *  the same commit. With `withList`, the Search dialog holds its own Status list, open from the
 *  commit that opens it, whose box takes the focus as it mounts (`AutofocusedStatusList`). */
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

// A dialog opened in the commit that closes another holds the focus from its first frame: the
// closing dialog gives the focus back to nothing behind it. On close it gives the focus back where
// the closing one would have, to the control that opened that one, whether the closing one's
// element went with it or stayed with the control that opened the new dialog inside it.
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
      expect(
        view.queryByRole("dialog", { name: "Sheet" }),
        "Search left the sheet open"
      ).toBeNull();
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

// A pair of nested dialogs - one in a child component of the other - opened in the commit that
// closes another dialog. The outer one has no target of its own, and the closing one gives it its
// own; the inner one's target is the outer element, which stays. So the outer one gives the focus
// back to the closed one's opener.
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

/** Two dialogs, one in a child component of the other, opened by one press. The child's layout
 *  effect runs before the parent's. Without `outerControl`, the outer one has no control of its
 *  own: its only controls are the inner one's. */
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

/** `NestedInAChild`'s two dialogs drawn by one component, the outer one's hook first, as the
 *  margin sheet and its thread are (`MarginSheet`): the outer's layout effect runs before the
 *  inner's, and both run after the layout effects of `children`, drawn inside the inner dialog.
 *  With `withMiddle`, a third dialog of the component stands between the two, its hook between
 *  theirs, so the three run their layout effects outermost first. */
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

/** A child component so its dialog's opening layout effect runs before its parent's hooks. */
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

// A dialog in a child component of another, opened with it in one commit, takes the focus first.
// When it closes the focus goes to the outer dialog's first control, and when the outer one
// closes the focus goes back to the control that opened both.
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

// The late frame this hook is for: the inner dialog closes before the outer one's frame has run.
// Until that frame the inner one gives the focus back to the outer element, which is focusable
// for it (happy-dom focuses an element without `tabindex` too, so the row reads the attribute).
// The outer's frame then gives the focus to its first control.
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

// A dialog whose only controls are a dialog's inside it is its own field: when the inner one
// closes the focus goes to the outer element, which stays focusable for it, and not to a control
// the inner one took with it. happy-dom focuses an element without `tabindex` too, where a browser
// leaves the focus on the body, so the row reads the attribute after the frames.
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

/** A sheet whose own control closes it and opens a pair of nested dialogs of one component, the
 *  outer one's hook first, as the margin sheet and its thread are (`MarginSheet`). */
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

// A nested pair of one component, the outer hook first, opened in the commit that closes another
// dialog: both hold the focus, the outer's record comes first and has no target, and the inner's
// names the outer. The closing dialog gives its target to every holder whose own is none, so the
// outer gives the focus back to the closed one's opener: a hand-over to the last holder alone
// would leave the outer none.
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

// A dialog opened inside another in the same commit gives the focus back, when it closes, to the
// other one's first control: that one is still open, so the focus stays in it.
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

/** A palette with a text field first and a Filter panel of its own, from inside which a Status
 *  list opens, as the search bar's Filter panel and its Status list do (`SearchPalette`). Each
 *  panel is portalled to the body, outside the palette's element (`AnchoredPanel`). */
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

// A loaded machine draws the palette's frame late: after the reader has opened its Filter panel,
// or the Status list inside that, and the focus is on a control there. That panel is the palette's
// own, though it is portalled outside the palette's element, so the frame leaves the focus where
// it is and does not put it on the palette's field.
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

/** A More panel on the page, with a control of its own, a Labels list opened from inside it, and
 *  a Search that opens the palette drawn inside the panel's element, as a dialog is drawn among a
 *  phone reading view's More controls (`usePanelDismiss`). The palette names no text field: the
 *  frame of a dialog whose named text field took the focus as it opened, as Request changes' does,
 *  takes no such focus. */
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

// The panel a dialog is drawn inside, and a panel opened from inside that one, stay open under the
// dialog, but neither is the dialog's own: a focus there when the late frame of a dialog that names
// no text field comes is outside the dialog, and the frame puts it on the dialog's field.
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
      if (list === "Labels") await user.click(view.getByRole("button", { name: "Labels" }));
      const away = view.getByRole("button", { name: control });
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

// A control of the page that holds the focus when the late frame of a dialog that names no text
// field comes is no control of the dialog's: the frame puts the focus on the dialog's field.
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
    const elsewhere = view.getByRole("button", { name: "Elsewhere" });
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

// An open panel hears a dialog open through a listener its layout effect adds and its cleanup
// takes away (`closeUnderDialogs`). Under React's StrictMode, as the app is drawn (`main.tsx`), the
// panel's effect runs, is cleaned up and runs again as it mounts, so the listener that hears is the
// one the second run added: the panel closes as the palette opens outside it, and again once the
// reader has closed the palette and opened both a second time.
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

/** A sheet a press opens with its own Status list open from the commit that opens it, anchored
 *  inside the sheet, as a page opens a panel from a choice it stored. The list's box takes the
 *  focus as it mounts (React's `autoFocus`), in that commit's layout phase and before the sheet's
 *  layout effect reads where the focus is; it is not the list's first control, which the list
 *  focuses as it opens where the focus is not in it already. */
function SheetWithAnAutofocusedList() {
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
          <AutofocusedStatusList />
        </div>
      ) : null}
    </>
  );
}

// A focus the sheet owns as it opens - on a box of its own list, which took it as it mounted, in
// the list portalled outside the sheet's element - stays where it is: the sheet neither takes it
// as it opens nor at its frame.
test("a dialog opened with its own panel in one commit leaves the focus on the panel's box that took it as it mounted", async () => {
  const user = userEvent.setup();
  const view = render(
    <KeymapProvider>
      <SheetWithAnAutofocusedList />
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
    expect(
      sheet.getAttribute("tabindex"),
      "the sheet made itself focusable as it opened"
    ).toBeNull();
    expect(frames.pending(), "the sheet asked for no frame").toBeGreaterThan(0);
    frames.run();
    expect(document.activeElement, "the sheet's frame took the focus from its list's box").toBe(
      box
    );
  } finally {
    view.unmount();
    frames.restore();
  }
});

// Two nested dialogs opened by one press, the inner one holding its own Status list open from that
// commit, whose box takes the focus as it mounts. The inner dialog is in a child component, whose
// layout effect runs before the outer's, or in the outer's own component after the outer's hook,
// whose layout effect runs after the outer's. In either order the box keeps the focus while the
// list is open; once the list and then the inner dialog have closed, the focus is the outer
// dialog's: on its element before the outer's frame, which then gives it to its first control.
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

// A dialog opened in the commit that closes another, holding its own Status list open from that
// commit, owns the focus the list's box took as it mounted, in the list portalled outside the
// dialog's element: the closing dialog gives the focus to nothing behind it, not even for a moment,
// and the open dialog's frame leaves the focus on the box. The row records each element that takes
// the focus from the press on, because the list moves a focus that lands outside it to its own
// first control as it mounts (`AnchoredPanel`), which would hide a focus given behind the dialog.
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
      expect(
        view.queryByRole("dialog", { name: "Sheet" }),
        "Search left the sheet open"
      ).toBeNull();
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

// Three dialogs of one component, the outermost's hook first, opened by one press with the
// innermost's own Status list, whose box takes the focus as it mounts. Each dialog gives the focus
// back to the nearest one around it, not to the outermost: each frame points that at the dialog's
// own first control and takes off the `tabindex` the dialog was given for the one inside it.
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

// A dialog in a child component inside the inner one of a pair of one component, the outer's hook
// first, opened with the pair by one press and holding its own Status list, whose box takes the
// focus as it mounts. The child's layout effect runs first, then the outer's, then the inner's: the
// inner takes over the target the outer took from the child, so the child gives the focus back to
// the inner dialog and the inner to the outer, each at its own first control.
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

// A dialog whose first frame has run stands ready to take the focus back no more: its element is
// not focusable, and no frame of its own will point a record at its field. A dialog opened inside
// it later, with its own Status list whose box takes the focus as it mounts, leaves it so; where
// the focus goes when that dialog closes is not this row's question.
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

/** An open sheet whose control opens a thread inside it, whose element stays when it closes, as
 *  the margin sheet's thread section does (`MarginSheet`). The thread holds a Status list whose
 *  open state is the sheet's, so it stays open as the thread closes. `closeThread` is set to the
 *  thread's close, a change of state that moves no focus. */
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

// A dialog that stays mounted as it closes, inside an open sheet, with the focus in a list of its
// own, portalled outside its element: that focus is still the closing dialog's, though the list's
// anchor is inside the sheet too, so the sheet holds no focus, and the closing dialog gives the
// focus back to the control that opened it. The close is a change of state that moves no focus.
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

// A tabindex the page set on a dialog's element is the page's: the fallback that chains a nested
// dialog to it (`giveBackToEnclosing`) adds none and takes none away, before or after its frames.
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

// Unlike a tabindex the page set, one the hook added remains its responsibility when another
// dialog opens before its frame: making it focusable again must keep the flag that removes it.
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
    // happy-dom keeps a hidden control active; supply the engine's focus fixup for the hide.
    act(() => childField.blur());
    view.rerender(draw(false, true));
    expect(document.activeElement, "hiding the vetoed parent moved the focus").toBe(document.body);
    // The surviving child later closes in the hidden subtree. Its inherited parent field is
    // still connected, but it is no permitted return target.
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
