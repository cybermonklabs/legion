import { expect, spyOn, test } from "bun:test";
import { MultiSelect } from "@legion/design/components/MultiSelect";
import { PanelTrigger } from "@legion/design/components/PanelTrigger";
import { Popover, PopoverPopup, PopoverTrigger } from "@legion/design/components/Popover";
import { KeymapProvider } from "@legion/design/shell/KeymapProvider";
import { useDialog } from "@legion/design/shell/useDialog";
import { act, render } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useRef, useState } from "react";

// A legacy dialog (`useDialog`) holding a control that opens a Base UI popover (`PopoverPopup`),
// as the new issue dialog holds its Project list (`MultiSelect`). The popover is portalled to the
// body, outside the dialog's element, and the dialog counts a focus in it as its own only through
// the popup's count among the open panels (`countOpenPanel`). Each row names the focused element
// by its tag and name, so a failure prints a line rather than a DOM node.

/** The focused element by its tag and accessible name, or `body`. */
function focused(): string {
  const active = document.activeElement;
  if (active === null || active === document.body) return "body";
  const name = active.getAttribute("aria-label") ?? active.textContent ?? "";
  return `${active.tagName} ${name}`;
}

/** Holds every animation frame until `run`, as a loaded machine draws the dialog's first frame
 *  late. A cancelled frame does not run. */
function holdFrames(): { restore: () => void; run: () => void } {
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

/** A dialog a press on the page opens, with `children` drawn after its first control. */
function DialogOnAPage({ children, label }: { children: ReactNode; label: string }) {
  const [open, setOpen] = useState(false);
  const field = useRef<HTMLInputElement>(null);
  const dialog = useDialog<HTMLDivElement>({
    initialFocusRef: field,
    onClose: () => setOpen(false),
    open,
  });
  return (
    <>
      <button onClick={() => setOpen(true)} type="button">
        {`Open ${label}`}
      </button>
      {open ? (
        <div aria-label={label} ref={dialog.containerRef} role="dialog">
          <input aria-label={`${label} title`} ref={field} />
          {children}
        </div>
      ) : null}
    </>
  );
}

function ProjectList() {
  const [open, setOpen] = useState(false);
  const [project, setProject] = useState<string>();
  return (
    <MultiSelect
      emptyMessage="No projects"
      label="Project"
      mode="single"
      onOpenChange={setOpen}
      onPick={setProject}
      open={open}
      options={["ACME", "LEGION"]}
      searchLabel="Search projects"
      value={project}
    />
  );
}

// The new issue dialog's shape: the reader opens the Project list before a loaded machine draws
// the dialog's first frame, and the list puts the focus in its search box. The box is the dialog's
// own, though the list is portalled outside the dialog's element, so the frame leaves the focus
// there rather than putting it on the dialog's title field, and takes off the dialog's `tabindex`.
// The list opened after the dialog, not with it, so the dialog keeps that `tabindex` until then.
test("a legacy dialog's late frame leaves the focus in the search box of its own Base UI list", async () => {
  const user = userEvent.setup();
  const view = render(
    <KeymapProvider>
      <DialogOnAPage label="New issue">
        <ProjectList />
      </DialogOnAPage>
    </KeymapProvider>
  );
  const frames = holdFrames();
  try {
    await user.click(view.getByRole("button", { name: "Open New issue" }));
    const dialog = view.getByRole("dialog", { name: "New issue" });
    expect(dialog.getAttribute("tabindex"), "the dialog took the focus as it opened").toBe("-1");
    await user.click(view.getByRole("button", { name: "Project" }));
    const box = view.getByRole("combobox", { name: "Search projects" });
    expect(dialog.contains(box), "the list's box is inside the dialog's element").toBe(false);
    expect(focused(), "the list put the focus in its box").toBe("INPUT Search projects");
    expect(dialog.getAttribute("tabindex"), "the list took the dialog's tabindex off").toBe("-1");
    frames.run();
    expect(focused(), "the dialog's frame took the focus from its list's box").toBe(
      "INPUT Search projects"
    );
    expect(dialog.getAttribute("tabindex"), "the dialog stayed focusable after its frame").toBe(
      null
    );
  } finally {
    view.unmount();
    frames.restore();
  }
});

function AutofocusedStatusList() {
  const [open, setOpen] = useState(true);
  return (
    <PanelTrigger label="Status" onOpenChange={setOpen} open={open}>
      {() => (
        <>
          <button type="button">Todo</button>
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

// A dialog opened with its own Status list open from the same press. Base UI mounts the list's
// element in the commits after the one that opens the dialog, so its box takes the focus as it
// mounts after the dialog took the focus as it opened. The focus stays in the box, and the dialog
// gives up the `tabindex` it took, as where the list's element came in that commit itself.
test("a legacy dialog opened with its own Base UI list open leaves the focus on the list's autofocused box and gives up its tabindex", async () => {
  const user = userEvent.setup();
  const view = render(
    <KeymapProvider>
      <DialogOnAPage label="Sheet">
        <AutofocusedStatusList />
      </DialogOnAPage>
    </KeymapProvider>
  );
  const frames = holdFrames();
  try {
    await user.click(view.getByRole("button", { name: "Open Sheet" }));
    const sheet = view.getByRole("dialog", { name: "Sheet" });
    const box = view.getByRole("textbox", { name: "Status words" });
    expect(sheet.contains(box), "the list's box is inside the sheet's element").toBe(false);
    expect(focused(), "the sheet took the focus from its list's box").toBe("INPUT Status words");
    expect(sheet.getAttribute("tabindex"), "the sheet kept the tabindex it took").toBe(null);
    frames.run();
    expect(focused(), "the sheet's frame took the focus from its list's box").toBe(
      "INPUT Status words"
    );
    expect(sheet.getAttribute("tabindex"), "the sheet was focusable after its frame").toBe(null);
  } finally {
    view.unmount();
    frames.restore();
  }
});

/** Two dialogs of one component a press opens together, the outer one's hook first, as the
 *  margin sheet and its thread are, with the inner one's own Status list open from that press. */
function NestedPairWithAList() {
  const [open, setOpen] = useState(false);
  const outer = useDialog<HTMLDivElement>({ onClose: () => setOpen(false), open });
  const inner = useDialog<HTMLDivElement>({ onClose: () => setOpen(false), open });
  return (
    <>
      <button onClick={() => setOpen(true)} type="button">
        Open the pair
      </button>
      {open ? (
        <div aria-label="Outer" ref={outer.containerRef} role="dialog">
          <button type="button">First control of Outer</button>
          <div aria-label="Inner" ref={inner.containerRef} role="dialog">
            <AutofocusedStatusList />
          </div>
        </div>
      ) : null}
    </>
  );
}

// Each of the pair took the focus as it opened, the inner one last, from the outer one's element,
// which the inner one gives the focus back to. The list's box takes the focus after both: the
// inner dialog gives up the `tabindex` it took, and the outer one keeps its own until its frame,
// so the inner one, closed first, can still give the focus back to it.
test("of a legacy pair opened with the inner one's own Base UI list, the outer keeps the tabindex the inner gives the focus back to", async () => {
  const user = userEvent.setup();
  const view = render(
    <KeymapProvider>
      <NestedPairWithAList />
    </KeymapProvider>
  );
  const frames = holdFrames();
  try {
    await user.click(view.getByRole("button", { name: "Open the pair" }));
    const outer = view.getByRole("dialog", { name: "Outer" });
    const inner = view.getByRole("dialog", { name: "Inner" });
    expect(focused(), "a dialog took the focus from the list's box").toBe("INPUT Status words");
    expect(inner.getAttribute("tabindex"), "the inner dialog kept the tabindex it took").toBe(null);
    expect(outer.getAttribute("tabindex"), "the outer dialog gave up its tabindex").toBe("-1");
    frames.run();
    expect(focused(), "a dialog's frame took the focus from the list's box").toBe(
      "INPUT Status words"
    );
    expect(outer.getAttribute("tabindex"), "the outer dialog was focusable after its frame").toBe(
      null
    );
  } finally {
    view.unmount();
    frames.restore();
  }
});

function FilterWithStatus() {
  const [filter, setFilter] = useState(false);
  const [status, setStatus] = useState(false);
  return (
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
  );
}

// A Status list opened from inside the dialog's own Filter panel hangs off a control of that panel,
// not of the dialog, and is the dialog's because the Filter panel holds it (`EnclosingPanel`): the
// dialog's late frame leaves the focus on its control, and takes off the dialog's `tabindex`.
test("a legacy dialog's late frame leaves the focus in a Base UI list opened from inside its own panel", async () => {
  const user = userEvent.setup();
  const view = render(
    <KeymapProvider>
      <DialogOnAPage label="Palette">
        <FilterWithStatus />
      </DialogOnAPage>
    </KeymapProvider>
  );
  const frames = holdFrames();
  try {
    await user.click(view.getByRole("button", { name: "Open Palette" }));
    const palette = view.getByRole("dialog", { name: "Palette" });
    await user.click(view.getByRole("button", { name: "Filter" }));
    await user.click(view.getByRole("button", { name: "Status" }));
    const todo = view.getByRole("button", { name: "Todo" });
    act(() => todo.focus());
    expect(focused(), "Todo took no focus").toBe("BUTTON Todo");
    expect(palette.getAttribute("tabindex"), "the lists took the palette's tabindex off").toBe(
      "-1"
    );
    frames.run();
    expect(focused(), "the palette's frame took the focus from Todo").toBe("BUTTON Todo");
    expect(palette.getAttribute("tabindex"), "the palette stayed focusable after its frame").toBe(
      null
    );
    expect(view.queryByRole("dialog", { name: "Filter" }) !== null, "the Filter panel closed").toBe(
      true
    );
  } finally {
    view.unmount();
    frames.restore();
  }
});

function DetailsPopover() {
  return (
    <Popover>
      <PopoverTrigger>Details</PopoverTrigger>
      <PopoverPopup aria-label="Details" keepFocus>
        <button type="button">Edit details</button>
      </PopoverPopup>
    </Popover>
  );
}

// A popover with no `anchor` of its own hangs off its trigger, which is inside the dialog, so a
// focus in it is the dialog's: the dialog's late frame leaves the focus on its control.
test("a legacy dialog's late frame leaves the focus in a Base UI popover that hangs off its trigger", async () => {
  const user = userEvent.setup();
  const view = render(
    <KeymapProvider>
      <DialogOnAPage label="Card">
        <DetailsPopover />
      </DialogOnAPage>
    </KeymapProvider>
  );
  const frames = holdFrames();
  try {
    await user.click(view.getByRole("button", { name: "Open Card" }));
    const card = view.getByRole("dialog", { name: "Card" });
    await user.click(view.getByRole("button", { name: "Details" }));
    const edit = view.getByRole("button", { name: "Edit details" });
    act(() => edit.focus());
    expect(card.contains(edit), "the popover is inside the card's element").toBe(false);
    expect(focused(), "Edit details took no focus").toBe("BUTTON Edit details");
    frames.run();
    expect(focused(), "the card's frame took the focus from Edit details").toBe(
      "BUTTON Edit details"
    );
  } finally {
    view.unmount();
    frames.restore();
  }
});
