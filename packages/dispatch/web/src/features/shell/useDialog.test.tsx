import { expect, spyOn, test } from "bun:test";
import { act, render } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { type ReactNode, StrictMode, useState } from "react";

import { PanelTrigger } from "../../components/PanelTrigger";
import { KeymapProvider } from "./KeymapProvider";
import { useDialog } from "./useDialog";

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

// The dialog's field takes the focus a frame after the dialog opens, and a loaded machine draws
// that frame late. A key typed before it reaches nothing behind the dialog: the dialog holds the
// focus itself from the commit that opens it. The frame is held here, so the field never takes it.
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
 *  frame late. A cancelled frame does not run. `pending` is how many frames it holds. */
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

/** A sheet whose own Search closes it and opens another dialog in one handler, as the navigation
 *  sheet's Search and New issue do (`app.tsx`). With `staysMounted`, the closed sheet keeps its
 *  element and its Search, as the margin sheet's `aside` does; otherwise it is removed. With
 *  `withInner`, Search opens a second dialog inside the Search dialog, in a child component, in
 *  the same commit. */
function SheetThatOpensAnother({
  onMenu,
  staysMounted,
  withInner = false,
}: {
  onMenu: () => void;
  staysMounted: boolean;
  withInner?: boolean;
}) {
  const [sheet, setSheet] = useState(false);
  const [search, setSearch] = useState(false);
  const [inner, setInner] = useState(false);
  const sheetDialog = useDialog<HTMLDivElement>({ onClose: () => setSheet(false), open: sheet });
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
function NestedInAChild({ outerControl = true }: { outerControl?: boolean }) {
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
          <Dialog label="Inner" onClose={() => setInner(false)} open={inner} />
        </div>
      ) : null}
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

/** A sheet and a thread inside it that one press opens, as a mark opens the margin sheet and its
 *  thread on a phone (`MarginSheet`: two dialogs of one component, the sheet's first). */
function SheetWithThread() {
  const [open, setOpen] = useState(false);
  const [thread, setThread] = useState(false);
  const sheet = useDialog<HTMLDivElement>({ onClose: () => setOpen(false), open });
  const threadDialog = useDialog<HTMLDivElement>({
    onClose: () => setThread(false),
    open: open && thread,
  });
  return (
    <>
      <button
        onClick={() => {
          setOpen(true);
          setThread(true);
        }}
        type="button"
      >
        Mark
      </button>
      {open ? (
        <div aria-label="Sheet" ref={sheet.containerRef} role="dialog">
          <button type="button">First control of the sheet</button>
          {thread ? (
            <div aria-label="Thread" ref={threadDialog.containerRef} role="dialog">
              <button type="button">First control of the thread</button>
            </div>
          ) : null}
        </div>
      ) : null}
    </>
  );
}

// A dialog opened inside another in the same commit gives the focus back, when it closes, to the
// other one's first control: that one is still open, so the focus stays in it.
test("a dialog opened inside another in one commit gives the focus back into the other", async () => {
  const user = userEvent.setup();
  const view = render(
    <KeymapProvider>
      <SheetWithThread />
    </KeymapProvider>
  );
  const frames = holdFrames();
  try {
    await user.click(view.getByRole("button", { name: "Mark" }));
    expect(document.activeElement, "the thread took no focus as it opened").toBe(
      view.getByRole("dialog", { name: "Thread" })
    );
    frames.run();
    await user.keyboard("{Escape}");
    expect(
      view.queryByRole("dialog", { name: "Thread" }),
      "Escape left the thread open"
    ).toBeNull();
    expect(document.activeElement, "the thread gave the focus to no control of the sheet").toBe(
      view.getByRole("button", { name: "First control of the sheet" })
    );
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

/** A page whose Search opens the palette, with a control of its own beside it. */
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
 *  a Search that opens the palette drawn inside the panel's element, as Request changes is drawn
 *  among a phone reading view's More controls (`usePanelDismiss`). */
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
// dialog, but neither is the dialog's own: a focus there when the dialog's late frame comes is
// outside the dialog, and the frame puts it on the dialog's field.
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

// A control of the page that holds the focus when a dialog's late frame comes is no control of the
// dialog's: the frame puts the focus on the dialog's field.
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

/** A Filters panel on the page whose own Search opens the palette outside it. */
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

/** A sheet a press opens with its own Status list open from the commit that opens it, anchored
 *  inside the sheet, as a page opens a panel from a choice it stored. The list's box takes the
 *  focus as it mounts (React's `autoFocus`), in that commit's layout phase and before the sheet's
 *  layout effect reads where the focus is; it is not the list's first control, which the list
 *  focuses as it opens where the focus is not in it already. */
function SheetWithAnAutofocusedList() {
  const [open, setOpen] = useState(false);
  const [list, setList] = useState(false);
  const sheet = useDialog<HTMLDivElement>({ onClose: () => setOpen(false), open });
  return (
    <>
      <button
        onClick={() => {
          setOpen(true);
          setList(true);
        }}
        type="button"
      >
        Edit
      </button>
      {open ? (
        <div aria-label="Sheet" ref={sheet.containerRef} role="dialog">
          <input aria-label="Sheet words" />
          <PanelTrigger label="Status" onOpenChange={setList} open={list}>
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
