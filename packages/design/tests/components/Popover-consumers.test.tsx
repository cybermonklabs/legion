declare module "@legion/design/shell/keymap" {
  interface KeymapScopes {
    "sample-panel-page": true;
  }
}

import { expect, spyOn, test } from "bun:test";
import { readFileSync } from "node:fs";
import { DialogPopup, Dialog as FoundationDialog } from "@legion/design/components/Dialog";
import { DisplayMenu } from "@legion/design/components/DisplayMenu";
import { dialogOpenWithin } from "@legion/design/components/dialog-stack";
import { MultiSelect } from "@legion/design/components/MultiSelect";
import { Popover, PopoverPopup, PopoverTrigger } from "@legion/design/components/Popover";
import { type PanelDismissal, placePanel } from "@legion/design/components/panel-geometry";
import { KeymapProvider } from "@legion/design/shell/KeymapProvider";
import { MOD_KEY_LABEL, useKeymap, useKeymapScope } from "@legion/design/shell/keymap";
import { pressAsInputMethod } from "@legion/design/testing/input-method-keys";
import { layOutPanel, stacked } from "@legion/design/testing/scroll-box";
// biome-ignore lint/style/noRestrictedImports: the outside press below is a pointerdown with no release, which user-event has no form for.
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useRef, useState } from "react";

/** A page with keys of its own - `j` and ArrowDown, as a table's next row takes them - and its
 *  display menu, a real panel. Every key the page's binding takes is noted in `taken`. */
function Page({ taken }: { taken: string[] }) {
  const [open, setOpen] = useState(false);
  const [sort, setSort] = useState("newest");
  useKeymapScope("sample-panel-page");
  useKeymap("sample-panel-page", [
    {
      // It only notes the key it took, so it moves no one's focus.
      effect: "moves nothing",
      id: "next",
      keys: ["j", "ArrowDown"],
      label: "Next row",
      palette: false,
      run: (event) => taken.push(event.key),
    },
  ]);
  return (
    <>
      <button type="button">On the page</button>
      <DisplayMenu
        label="View"
        onOpenChange={setOpen}
        open={open}
        sections={[
          {
            id: "sort",
            label: "Sort by",
            onChange: setSort,
            options: [
              { label: "Newest first", value: "newest" },
              { label: "Urgency", value: "urgency" },
            ],
            value: sort,
          },
        ]}
      />
    </>
  );
}

// The display menu's radios take no text, so nothing but the keymap keeps a page's single keys
// from them: with the menu open, `j` on its radio must not walk the table behind it.
test("with the display menu open and its radio focused, the page's keys fire nothing, the arrows walk the radios, Escape closes it, and a key on the page with it open still fires", async () => {
  const user = userEvent.setup();
  const taken: string[] = [];
  const view = render(
    <KeymapProvider>
      <Page taken={taken} />
    </KeymapProvider>
  );
  try {
    const trigger = screen.getByRole("button", { name: "View" });
    await user.click(trigger);
    const newest = screen.getByRole("radio", { name: "Newest first" });
    expect(newest).toHaveFocus();

    await user.keyboard("j");
    expect(taken, "j on the menu's radio").toEqual([]);
    expect(newest).toHaveFocus();
    expect(screen.getByRole("dialog", { name: "View" })).toBeInTheDocument();

    // The arrows are the radio group's own: the next choice takes the focus and is chosen.
    await user.keyboard("{ArrowDown}");
    expect(taken, "ArrowDown on the menu's radio").toEqual([]);
    const urgency = screen.getByRole("radio", { name: "Urgency" });
    expect(urgency).toHaveFocus();
    expect(urgency).toBeChecked();

    await user.keyboard("{Escape}");
    expect(screen.queryByRole("dialog", { name: "View" })).not.toBeInTheDocument();
    expect(trigger).toHaveFocus();

    // Open, with the focus put back on the page: only a key pressed inside the panel is masked.
    await user.click(trigger);
    act(() => screen.getByRole("button", { name: "On the page" }).focus());
    await user.keyboard("j");
    expect(taken, "j on the page with the menu open").toEqual(["j"]);
    expect(screen.getByRole("dialog", { name: "View" })).toBeInTheDocument();
  } finally {
    view.unmount();
  }
});

/** A panel a host opens from its own anchor, noting each dismissal it is told of. `hideAnchor`
 *  takes the anchor off the page with no event at all, as a read that redraws the host does; a
 *  DOM click would be a press outside the panel. A control outside the panel can be pressed. */
function DismissedPanel({
  dismissals,
  hideAnchor,
}: {
  dismissals: PanelDismissal[];
  hideAnchor?: { current: (() => void) | null };
}) {
  const [open, setOpen] = useState(false);
  const [anchored, setAnchored] = useState(true);
  const anchor = useRef<HTMLButtonElement>(null);
  if (hideAnchor) hideAnchor.current = () => setAnchored(false);
  return (
    <Popover
      open={open}
      onOpenChange={(next, details) => {
        if (!next && details.panelDismissal) dismissals.push(details.panelDismissal);
        setOpen(next);
      }}
    >
      {anchored ? <PopoverTrigger ref={anchor}>Open</PopoverTrigger> : null}
      <button type="button">Outside</button>
      <PopoverPopup
        anchor={anchor}
        aria-label="Panel"
        closeOnTabExit
        closeOnOutsidePointerDown
        id="dismissed-panel"
      >
        <button type="button">Inside</button>
      </PopoverPopup>
    </Popover>
  );
}

// The Agents composer's Issue list hands the reader to the row on Escape alone, so the panel the
// list stands in tells its host what dismissed it, and carries the id its anchor names it by.
test("a panel tells its host what dismissed it: Escape, Tab past its end, a press outside, its anchor gone", async () => {
  const user = userEvent.setup();
  const dismissals: PanelDismissal[] = [];
  const hideAnchor: { current: (() => void) | null } = { current: null };
  const view = render(<DismissedPanel dismissals={dismissals} hideAnchor={hideAnchor} />);
  try {
    const open = screen.getByRole("button", { name: "Open" });
    const outside = screen.getByRole("button", { name: "Outside" });
    await user.click(open);
    expect(document.getElementById("dismissed-panel")).toBe(
      screen.getByRole("dialog", { name: "Panel" })
    );
    expect(screen.getByRole("button", { name: "Inside" })).toHaveFocus();
    await user.keyboard("{Escape}");
    await user.click(open);
    await user.tab();
    await user.click(open);
    // A press with no release, so the control under it does nothing of its own.
    fireEvent.pointerDown(outside);
    await user.click(open);
    // The anchor leaves the page with no press at all.
    act(() => hideAnchor.current?.());
    await waitFor(() => expect(screen.queryByRole("dialog", { name: "Panel" })).toBeNull());
    expect(dismissals).toEqual(["escape", "tab", "press", "gone"]);
  } finally {
    view.unmount();
  }
});

// The Escape that ends an input method's composition cancels what the reader was composing and is
// the input method's, marked `isComposing`, or sent unmarked with keyCode 229 after the
// composition's end, as Safari sends it (WebKit bug 165004): the panel stays open and its host is
// told of no dismissal. A plain Escape after it closes the panel.
test("an input method's Escape in the panel, marked composing or sent with keyCode 229, leaves the panel open, and a plain Escape closes it", async () => {
  const user = userEvent.setup();
  const dismissals: PanelDismissal[] = [];
  const view = render(<DismissedPanel dismissals={dismissals} />);
  try {
    await user.click(screen.getByRole("button", { name: "Open" }));
    expect(
      pressAsInputMethod(screen.getByRole("button", { name: "Inside" }), "Escape", {
        beforePlain: () => {
          expect(screen.queryByRole("dialog", { name: "Panel" })).not.toBeNull();
          expect(dismissals).toEqual([]);
        },
      })
    ).toEqual({ composing: true, plain: false, safari: true });
    await waitFor(() => expect(screen.queryByRole("dialog", { name: "Panel" })).toBeNull());
    expect(dismissals).toEqual(["escape"]);
  } finally {
    view.unmount();
  }
});

/** A panel beside a control that keeps its own press from propagating, as an ask card's hand-on
 *  keeps its press from the row it sits in. */
function PanelBesideAStoppedPress({ dismissals }: { dismissals: PanelDismissal[] }) {
  const [open, setOpen] = useState(false);
  const anchor = useRef<HTMLButtonElement>(null);
  return (
    <Popover
      open={open}
      onOpenChange={(next, details) => {
        if (!next && details.panelDismissal) dismissals.push(details.panelDismissal);
        setOpen(next);
      }}
    >
      <PopoverTrigger ref={anchor}>Open</PopoverTrigger>
      <button onPointerDown={(event) => event.stopPropagation()} type="button">
        Stopped
      </button>
      <PopoverPopup anchor={anchor} aria-label="Panel" closeOnTabExit closeOnOutsidePointerDown>
        <button type="button">Inside</button>
      </PopoverPopup>
    </Popover>
  );
}

// The panel hears a press outside it at the document's capture phase, so a control that stops its
// press on the way - the ask card's hand-on, which keeps the press from the row under it - still
// closes every open panel.
test("a press outside on a control that stops it from propagating still closes the panel", async () => {
  const user = userEvent.setup();
  const dismissals: PanelDismissal[] = [];
  const view = render(<PanelBesideAStoppedPress dismissals={dismissals} />);
  try {
    await user.click(screen.getByRole("button", { name: "Open" }));
    expect(screen.getByRole("dialog", { name: "Panel" })).toBeTruthy();
    // A press with no release, as the outside press above is.
    fireEvent.pointerDown(screen.getByRole("button", { name: "Stopped" }));
    await waitFor(() => expect(screen.queryByRole("dialog", { name: "Panel" })).toBeNull());
    expect(dismissals).toEqual(["press"]);
  } finally {
    view.unmount();
  }
});

/** A panel a host opens from its own anchor, both named `label`, or open from its first render
 *  where `opened`. */
function OpenPanel({
  children,
  label,
  opened = false,
}: {
  children: ReactNode;
  label: string;
  opened?: boolean;
}) {
  const [open, setOpen] = useState(opened);
  const anchor = useRef<HTMLButtonElement>(null);
  return (
    <Popover open={open} onOpenChange={setOpen}>
      <PopoverTrigger ref={anchor}>{label}</PopoverTrigger>
      <PopoverPopup
        anchor={anchor}
        aria-label={label}
        data-testid={`${label} panel`}
        closeOnTabExit
        closeOnOutsidePointerDown
      >
        {children}
      </PopoverPopup>
    </Popover>
  );
}

/** A button for each of `names`. */
function buttons(names: string[]): ReactNode {
  return names.map((name) => (
    <button key={name} type="button">
      {name}
    </button>
  ));
}

/** A dialog named `label` with an element of its own and a text box first, open while its host
 *  draws it, as the search bar is. */
function Dialog({
  children,
  label,
  onClose,
}: {
  children?: ReactNode;
  label: string;
  onClose: () => void;
}) {
  return (
    <FoundationDialog
      open
      onOpenChange={(next) => {
        if (!next) onClose();
      }}
    >
      <DialogPopup aria-label={label}>
        <input aria-label={`${label} words`} />
        {children}
      </DialogPopup>
    </FoundationDialog>
  );
}

/** A Filters panel its host opens from its trigger, noting each dismissal it is told of, on a page
 *  whose search bar `$mod+k` opens: a key that fires in a text field and in a panel, as the app's
 *  does (`app.tsx`). */
function PanelUnderTheSearchKey({ dismissals }: { dismissals: PanelDismissal[] }) {
  const [open, setOpen] = useState(false);
  const [searching, setSearching] = useState(false);
  const anchor = useRef<HTMLButtonElement>(null);
  useKeymap("global", [
    {
      effect: "moves the reader",
      id: "search",
      inEditable: true,
      keys: "$mod+k",
      label: "Search",
      run: () => setSearching(true),
    },
  ]);
  return (
    <>
      <Popover
        open={open}
        onOpenChange={(next, details) => {
          if (!next && details.panelDismissal) dismissals.push(details.panelDismissal);
          setOpen(next);
        }}
      >
        <PopoverTrigger ref={anchor}>Filters</PopoverTrigger>
        <PopoverPopup anchor={anchor} aria-label="Filters" closeOnTabExit closeOnOutsidePointerDown>
          {buttons(["Assignee", "Status"])}
        </PopoverPopup>
      </Popover>
      {searching ? <Dialog label="Search" onClose={() => setSearching(false)} /> : null}
    </>
  );
}

// `$mod+k` pressed on a choice of an open panel opened the search bar under the panel, whose layer
// stands over every dialog's, and Escape then closed the bar and left the panel standing over the
// page.
test("a dialog a key opens with the focus in an open panel closes the panel first, and Escape then closes the dialog alone and puts the focus on the panel's trigger", async () => {
  const user = userEvent.setup();
  const dismissals: PanelDismissal[] = [];
  const view = render(
    <KeymapProvider>
      <PanelUnderTheSearchKey dismissals={dismissals} />
    </KeymapProvider>
  );
  try {
    const trigger = screen.getByRole("button", { name: "Filters" });
    await user.click(trigger);
    expect(screen.getByRole("button", { name: "Assignee" })).toHaveFocus();
    const mod = MOD_KEY_LABEL === "⌘" ? "Meta" : "Control";
    await user.keyboard(`{${mod}>}k{/${mod}}`);
    expect(screen.queryByRole("dialog", { name: "Filters" }), "the panel stayed open").toBeNull();
    expect(dismissals).toEqual(["dialog"]);
    const search = screen.getByRole("dialog", { name: "Search" });
    await waitFor(() => expect(within(search).getByRole("textbox")).toHaveFocus());

    await user.keyboard("{Escape}");
    expect(
      screen.queryByRole("dialog", { name: "Search" }),
      "Escape left the dialog open"
    ).toBeNull();
    expect(
      trigger,
      `the dialog gave the focus to ${document.activeElement?.tagName}`
    ).toHaveFocus();
  } finally {
    view.unmount();
  }
});

/** A sheet a press opens, with its own Status list open from the commit that opens it and a
 *  Labels list its own trigger opens. */
function SheetWithItsLists() {
  const [open, setOpen] = useState(false);
  return (
    <>
      <button onClick={() => setOpen(true)} type="button">
        Edit
      </button>
      {open ? (
        <Dialog label="Sheet" onClose={() => setOpen(false)}>
          <OpenPanel label="Status" opened>
            {buttons(["Open", "Done"])}
          </OpenPanel>
          <OpenPanel label="Labels">{buttons(["bug", "chore"])}</OpenPanel>
        </Dialog>
      ) : null}
    </>
  );
}

test("a panel opened inside a dialog, as the dialog opens or once it is open, stays open while the dialog stays open", async () => {
  const user = userEvent.setup();
  const view = render(
    <KeymapProvider>
      <SheetWithItsLists />
    </KeymapProvider>
  );
  try {
    await user.click(screen.getByRole("button", { name: "Edit" }));
    const sheet = screen.getByRole("dialog", { name: "Sheet" });
    const first = screen.getByRole("button", { name: "Open" });
    expect(first, "the list that opened with the sheet took no focus").toHaveFocus();
    expect(first, "the modal took focus from its own portalled list").toHaveFocus();
    expect(
      screen.queryByRole("dialog", { name: "Status" }),
      "the list that opened with the sheet closed"
    ).not.toBeNull();

    await user.click(within(sheet).getByRole("button", { name: "Labels" }));
    expect(screen.getByRole("button", { name: "bug" })).toHaveFocus();
    expect(screen.getByRole("dialog", { name: "Sheet" })).toBe(sheet);
    expect(
      screen.queryByRole("dialog", { name: "Labels" }),
      "the list opened in the open sheet closed"
    ).not.toBeNull();
  } finally {
    view.unmount();
  }
});

/** The Due panel's content: a Time panel, opened from inside the Due panel, whose Pick a date
 *  opens a date picker drawn here, inside the Due panel's own element. */
function DueChoices() {
  const [picking, setPicking] = useState(false);
  return (
    <>
      <OpenPanel label="Time">
        <button onClick={() => setPicking(true)} type="button">
          Pick a date
        </button>
      </OpenPanel>
      {picking ? <Dialog label="Calendar" onClose={() => setPicking(false)} /> : null}
    </>
  );
}

// A dialog drawn inside a panel was opened from it, and the panel's close would take the dialog
// away with it: so would the close of the panel it was opened from inside. A panel opened from
// inside it is still the reader's, as a press there is no press outside it.
test("a dialog drawn inside a panel's own element closes neither that panel, nor a panel opened from inside it, nor the panel it was opened from", async () => {
  const user = userEvent.setup();
  const view = render(
    <KeymapProvider>
      <OpenPanel label="Filters">
        <OpenPanel label="Due">
          <DueChoices />
        </OpenPanel>
      </OpenPanel>
    </KeymapProvider>
  );
  try {
    await user.click(screen.getByRole("button", { name: "Filters" }));
    await user.click(screen.getByRole("button", { name: "Due" }));
    await user.click(screen.getByRole("button", { name: "Time" }));
    await user.click(screen.getByRole("button", { name: "Pick a date" }));
    const due = screen.getByTestId("Due panel");
    expect(due.contains(screen.getByRole("dialog", { name: "Calendar" }))).toBe(false);
    expect(dialogOpenWithin([due])).toBe(true);
    const open = ["Filters", "Due", "Time"].filter(
      (name) => screen.queryByTestId(`${name} panel`) !== null
    );
    expect(open, "the panels left open as the date picker opened").toEqual([
      "Filters",
      "Due",
      "Time",
    ]);
  } finally {
    view.unmount();
  }
});

// The panel took every Escape pressed inside its element, the field of a dialog drawn there among
// them, and closed, taking the dialog with it. While a dialog drawn inside the panel stands open it
// is the layer in front, and Escape is its own: it closes the dialog alone, and the focus goes back
// to the control that opened it, in the panels still open.
test("Escape in a dialog drawn inside a panel's own element closes the dialog alone, and every panel stays open", async () => {
  const user = userEvent.setup();
  const view = render(
    <KeymapProvider>
      <OpenPanel label="Filters">
        <OpenPanel label="Due">
          <DueChoices />
        </OpenPanel>
      </OpenPanel>
    </KeymapProvider>
  );
  try {
    await user.click(screen.getByRole("button", { name: "Filters" }));
    await user.click(screen.getByRole("button", { name: "Due" }));
    await user.click(screen.getByRole("button", { name: "Time" }));
    const pick = screen.getByRole("button", { name: "Pick a date" });
    await user.click(pick);
    const calendar = screen.getByRole("dialog", { name: "Calendar" });
    await waitFor(() => expect(within(calendar).getByRole("textbox")).toHaveFocus());

    await user.keyboard("{Escape}");
    expect(
      screen.queryByRole("dialog", { name: "Calendar" }),
      "Escape left the date picker open"
    ).toBeNull();
    const open = ["Filters", "Due", "Time"].filter(
      (name) => screen.queryByRole("dialog", { name }) !== null
    );
    expect(open, "the panels left open by the date picker's Escape").toEqual([
      "Filters",
      "Due",
      "Time",
    ]);
    expect(
      pick,
      `the date picker gave the focus to ${document.activeElement?.tagName}`
    ).toHaveFocus();
  } finally {
    view.unmount();
  }
});

/** The Due panel's content where one press opens two things in one commit: a Time panel, from a
 *  control inside the Due panel, and, drawn after it, a date picker inside the Due panel's own
 *  element. */
function DueAtOnce() {
  const [both, setBoth] = useState(false);
  return (
    <>
      <button onClick={() => setBoth(true)} type="button">
        Pick a time and a date
      </button>
      {both ? (
        <>
          <OpenPanel label="Time" opened>
            {buttons(["Morning"])}
          </OpenPanel>
          <Dialog label="Calendar" onClose={() => setBoth(false)} />
        </>
      ) : null}
    </>
  );
}

// A panel was counted by the panel it was opened from inside only once the browser had drawn it,
// after the layout phase in which a dialog opening in the same commit was heard: the dialog, drawn
// inside the outer panel, then closed the inner panel as a stranger's. A panel is counted in the
// layout phase of the commit that opens it, so it stays open with the panel it was opened from.
test("a panel opened in the commit that opens a dialog drawn inside the panel it was opened from stays open", async () => {
  const user = userEvent.setup();
  const view = render(
    <KeymapProvider>
      <OpenPanel label="Due">
        <DueAtOnce />
      </OpenPanel>
    </KeymapProvider>
  );
  try {
    await user.click(screen.getByRole("button", { name: "Due" }));
    await user.click(screen.getByRole("button", { name: "Pick a time and a date" }));
    expect(dialogOpenWithin([screen.getByTestId("Due panel")])).toBe(true);
    expect(
      screen.queryByTestId("Time panel"),
      "the date picker closed the panel opened with it"
    ).not.toBeNull();
  } finally {
    view.unmount();
  }
});

// Firefox can leave a control the Tab key reached partly outside a scrolled panel's box, where
// Chromium and WebKit scroll it in themselves, so the panel scrolls it in. Here no engine scrolls
// the panel itself.
test("a control the focus reaches in a panel stands whole in the panel's box, which scrolls the least that shows it, and nothing else scrolls", async () => {
  const user = userEvent.setup();
  const view = render(
    <OpenPanel label="Filters">
      {buttons(["Alpha", "Beta", "Gamma", "Delta", "Epsilon", "Zeta"])}
    </OpenPanel>
  );
  const scrolls = spyOn(Element.prototype, "scrollIntoView");
  try {
    await user.click(screen.getByRole("button", { name: "Filters" }));
    const panel = screen.getByRole("dialog", { name: "Filters" });
    // Six controls hold 8 + 6 × 52 px.
    layOutPanel(panel, 320, stacked(within(panel).getAllByRole("button")));
    expect(screen.getByRole("button", { name: "Alpha" })).toHaveFocus();
    // The control each key puts the focus on, and how far the panel has scrolled then: the panel
    // shows 0-198 px of what it holds, and the fourth control, Delta, stands at 164-208.
    const walked: [string, number][] = [];
    for (const shift of [false, false, false, false, false, true, true, true, true, true]) {
      await user.tab({ shift });
      walked.push([document.activeElement?.textContent ?? "nothing", panel.scrollTop]);
    }
    expect(walked).toEqual([
      ["Beta", 0],
      ["Gamma", 0],
      ["Delta", 10],
      ["Epsilon", 62],
      ["Zeta", 114],
      // Already whole, so nothing scrolls.
      ["Epsilon", 114],
      ["Delta", 114],
      // Gamma, at 112-156, starts 2 px above the box. Back up, each control stands at the box's
      // top edge, so the first leaves the panel's 8 px of padding above it out of sight.
      ["Gamma", 112],
      ["Beta", 60],
      ["Alpha", 8],
    ]);
    expect(scrolls).not.toHaveBeenCalled();
  } finally {
    scrolls.mockRestore();
    view.unmount();
  }
});

// A pointer press focuses its control as the pointer goes down, and a scroll then would move the
// control out from under the pointer before it comes up. So the focus a press makes scrolls
// nothing, and the next control a key reaches is still shown whole.
test("a control a pointer press focuses in a panel scrolls nothing while the press is down, and a key's focus after it still shows its control whole", async () => {
  const user = userEvent.setup();
  const view = render(
    <OpenPanel label="Filters">
      {buttons(["Alpha", "Beta", "Gamma", "Delta", "Epsilon", "Zeta"])}
    </OpenPanel>
  );
  try {
    await user.click(screen.getByRole("button", { name: "Filters" }));
    const panel = screen.getByRole("dialog", { name: "Filters" });
    // Six controls hold 8 + 6 × 52 px; the panel shows 0-198 px of them, and Delta stands at
    // 164-208, 10 px below what the panel shows.
    layOutPanel(panel, 320, stacked(within(panel).getAllByRole("button")));
    const delta = screen.getByRole("button", { name: "Delta" });
    // The press as a browser makes it: the pointer goes down on Delta, and its mousedown focuses
    // Delta, with the button still held.
    await user.pointer({ keys: "[MouseLeft>]", target: delta });
    expect([document.activeElement?.textContent, panel.scrollTop]).toEqual(["Delta", 0]);
    await user.pointer({ keys: "[/MouseLeft]", target: delta });
    // Epsilon, at 216-260, ends 62 px below what the panel shows.
    await user.tab();
    expect([document.activeElement?.textContent, panel.scrollTop]).toEqual(["Epsilon", 62]);
  } finally {
    view.unmount();
  }
});

// A press can end with no release: the browser cancels a press it turns into a scroll or a drag,
// a context menu opened as the button goes down takes the pointerup itself, a drag ends at its
// dragend, and the window can lose the focus mid-press. Each ends the press, as `hearPresses`
// reads one, so a key's focus after it still shows its control.
for (const [ending, end] of [
  // user-event has no form for a press the browser cancels.
  ["its pointercancel", (target: HTMLElement) => fireEvent.pointerCancel(target)],
  // user-event has no form for a context menu that takes the press's release.
  ["its context menu", (target: HTMLElement) => fireEvent.contextMenu(target)],
  // user-event has no form for a drag, and so none for a drag's end.
  ["its drag's end", (target: HTMLElement) => fireEvent.dragEnd(target)],
  // user-event has no form for the window losing the focus.
  ["the window's blur", () => fireEvent.blur(window)],
] as const) {
  test(`a pointer press in a panel that ends at ${ending} lets a key's focus after it show its control whole`, async () => {
    const user = userEvent.setup();
    const view = render(
      <OpenPanel label="Filters">
        {buttons(["Alpha", "Beta", "Gamma", "Delta", "Epsilon", "Zeta"])}
      </OpenPanel>
    );
    try {
      await user.click(screen.getByRole("button", { name: "Filters" }));
      const panel = screen.getByRole("dialog", { name: "Filters" });
      layOutPanel(panel, 320, stacked(within(panel).getAllByRole("button")));
      const delta = screen.getByRole("button", { name: "Delta" });
      // The pointer goes down on Delta and focuses it, and no release follows.
      await user.pointer({ keys: "[MouseLeft>]", target: delta });
      act(() => end(delta));
      await user.tab();
      expect([document.activeElement?.textContent, panel.scrollTop]).toEqual(["Epsilon", 62]);
    } finally {
      view.unmount();
    }
  });
}

// What a box inside the panel cuts off is drawn nowhere, so no scroll of the panel shows it: the
// panel shows whole what that box draws of the control.
test("a control in a scroll box of its own inside the panel: the panel scrolls the least that shows whole what that box shows of it, and nothing for one that box shows none of", async () => {
  const user = userEvent.setup();
  const view = render(
    <OpenPanel label="Filters">
      {buttons(["Before", "Middle"])}
      <div data-testid="scroll-box" style={{ overflowY: "auto" }}>
        {buttons(["First", "Second", "Third", "Fourth"])}
      </div>
      {buttons(["After"])}
    </OpenPanel>
  );
  try {
    await user.click(screen.getByRole("button", { name: "Filters" }));
    const panel = screen.getByRole("dialog", { name: "Filters" });
    const box = screen.getByTestId("scroll-box");
    const [before, middle, first, second, third, fourth, after] =
      within(panel).getAllByRole("button");
    // The box stands at 112-232 px of what the panel holds and shows 120 px of its controls,
    // scrolled to its top: it cuts Third, at 216-260, at 232, and draws nothing of Fourth, at
    // 268-312. After stands under the box, at 240-284, and the panel holds 292 px.
    Object.defineProperty(box, "clientHeight", { configurable: true, get: () => 120 });
    layOutPanel(panel, 292, [
      [before, 8, 44],
      [middle, 60, 44],
      [box, 112, 120],
      [first, 112, 44],
      [second, 164, 44],
      [third, 216, 44],
      [fourth, 268, 44],
      [after, 240, 44],
    ]);
    expect(before).toHaveFocus();
    const walked: [string, number][] = [];
    for (let press = 0; press < 6; press += 1) {
      await user.tab();
      walked.push([document.activeElement?.textContent ?? "nothing", panel.scrollTop]);
    }
    expect(walked).toEqual([
      ["Middle", 0],
      ["First", 0],
      ["Second", 10],
      // What the box draws of it, 216-232, stands at the panel's bottom edge.
      ["Third", 34],
      // The box draws nothing of it, so nothing scrolls.
      ["Fourth", 34],
      ["After", 86],
    ]);
  } finally {
    view.unmount();
  }
});

// The shared list's text box and its Clear foot are children of the panel's own box, stuck to its
// top and its bottom, and its rows scroll under both. A row that takes the focus under either, as a
// screen reader's cursor puts it there, would stand covered if the panel counted its whole box as
// in view. So a control the focus reaches stands whole in the part of the box neither covers, and a
// control inside one of them, which stands where it sticks whatever the panel's scroll, scrolls
// nothing.
test("a control the focus reaches in a panel stands whole between the panel's sticky top and bottom children, and one inside such a child scrolls nothing", async () => {
  const user = userEvent.setup();
  const view = render(
    <OpenPanel label="Status">
      <div data-testid="head" style={{ position: "sticky", top: 0 }}>
        Statuses
      </div>
      {buttons(["Alpha", "Beta", "Gamma"])}
      <div data-testid="foot" style={{ bottom: 0, position: "sticky" }}>
        {buttons(["Clear"])}
      </div>
    </OpenPanel>
  );
  try {
    await user.click(screen.getByRole("button", { name: "Status" }));
    const panel = screen.getByRole("dialog", { name: "Status" });
    const [alpha, beta, gamma, clear] = within(panel).getAllByRole("button");
    // The panel shows 0-198 px of the 300 px it holds. Its 50 px top child covers 0-50 of that,
    // and its 60 px bottom child 138-198, each where it sticks whatever the panel's scroll, so the
    // part neither covers is 50-138. Alpha stands at 50-90, Beta at 98-138, and Gamma at 148-188,
    // inside the box but under the bottom child, which holds Clear.
    layOutPanel(panel, 300, [
      [alpha, 50, 40],
      [beta, 98, 40],
      [gamma, 148, 40],
    ]);
    screen.getByTestId("head").getBoundingClientRect = () => new DOMRect(1, 101, 254, 50);
    screen.getByTestId("foot").getBoundingClientRect = () => new DOMRect(1, 239, 254, 60);
    clear.getBoundingClientRect = () => new DOMRect(9, 247, 238, 44);
    expect(alpha).toHaveFocus();
    // The control each key puts the focus on, and how far the panel has scrolled then.
    const walked: [string, number][] = [];
    for (const shift of [false, false, false, true, true, true]) {
      await user.tab({ shift });
      walked.push([document.activeElement?.textContent ?? "nothing", panel.scrollTop]);
    }
    expect(walked).toEqual([
      // Its bottom edge on the bottom child's top edge: whole, so nothing scrolls.
      ["Beta", 0],
      // Down to the bottom child's top edge.
      ["Gamma", 50],
      // Inside the bottom child, which no scroll moves.
      ["Clear", 50],
      ["Gamma", 50],
      // Beta, now at 48-88, starts 2 px under the top child: up to its bottom edge.
      ["Beta", 48],
      ["Alpha", 0],
    ]);
  } finally {
    view.unmount();
  }
});

// A panel opened from inside another - a filter panel's list - is portalled out of it to the body,
// so a focus there is that panel's own and none of the panel it was opened from.
test("a control the focus reaches in a panel opened from inside a panel stands whole in its own panel's box, and the panel it was opened from scrolls nothing", async () => {
  const user = userEvent.setup();
  const view = render(
    <OpenPanel label="Filters">
      <OpenPanel label="Assignee">{buttons(["alice", "bob", "carol", "dave", "erin"])}</OpenPanel>
      {buttons(["Labels", "Status", "Project", "Priority", "Epic"])}
    </OpenPanel>
  );
  try {
    await user.click(screen.getByRole("button", { name: "Filters" }));
    const filters = screen.getByRole("dialog", { name: "Filters" });
    // Six controls hold 8 + 6 × 52 px: Assignee, which opens the inner panel, and five more.
    layOutPanel(filters, 320, stacked(within(filters).getAllByRole("button")));
    await user.click(screen.getByRole("button", { name: "Assignee" }));
    const assignee = screen.getByRole("dialog", { name: "Assignee" });
    expect(screen.getByRole("button", { name: "alice" })).toHaveFocus();
    // Five controls hold 8 + 5 × 52 px, in a box 400 px down the window: each stands below the
    // Filters panel's box, which would scroll to its end to show any of them.
    layOutPanel(assignee, 268, stacked(within(assignee).getAllByRole("button")), 400);
    // The control each Tab puts the focus on, and how far each panel has scrolled then.
    const walked: [string, number, number][] = [];
    for (let press = 0; press < 3; press += 1) {
      await user.tab();
      walked.push([
        document.activeElement?.textContent ?? "nothing",
        assignee.scrollTop,
        filters.scrollTop,
      ]);
    }
    expect(walked).toEqual([
      ["bob", 0, 0],
      ["carol", 0, 0],
      ["dave", 10, 0],
    ]);
  } finally {
    view.unmount();
  }
});

/** A panel cut to the window as the shared list's is: a text box stuck to its top, twelve rows
 *  and a foot stuck to its bottom, or with `parts` false the twelve rows alone. It opens with the
 *  focus left where it is: nothing here reads where the focus goes. */
function FlooredPanel({ parts }: { parts: boolean }) {
  const [open, setOpen] = useState(false);
  const anchor = useRef<HTMLButtonElement>(null);
  return (
    <Popover open={open} onOpenChange={setOpen}>
      <PopoverTrigger ref={anchor}>Labels</PopoverTrigger>
      <PopoverPopup anchor={anchor} aria-label="Labels" closeOnTabExit keepFocus>
        {parts ? (
          <div data-testid="head" style={{ position: "sticky", top: 0 }}>
            <input aria-label="Search labels" />
          </div>
        ) : null}
        {buttons(Array.from({ length: 12 }, (_, at) => `lab-${at + 1}`))}
        {parts ? (
          <div data-testid="foot" style={{ bottom: 0, position: "sticky" }}>
            {buttons(["Clear labels"])}
          </div>
        ) : null}
      </PopoverPopup>
    </Popover>
  );
}

/** The window `FlooredPanel` opens in, and where its trigger stands in it. */
interface WindowLayout {
  /** The window's height. */
  readonly height: number;
  /** How far the page has scrolled at first, 0 where this is not given. */
  readonly pageAt?: number;
  /** How far the page scrolls at most. */
  readonly pageEnd: number;
  /** The trigger's top, in the window, as the page stands at first. */
  readonly top: number;
}

/**
 * Lays out what happy-dom does not for `FlooredPanel`, whose trigger is `trigger`: the window and
 * the page it shows, whose scroll stops at both ends as a browser's does; the trigger, 44 px tall,
 * moved up by the page's scroll; and the panel, whose text box and foot are each 61 px tall and
 * each row 44 px, inside a 1 px border: it holds 2 + 61 + 12 × 44 + 61 = 652 px with its text box
 * and foot, 530 without them, and shows as much as it is cut to. What is measured of the panel's
 * parts is their heights. Answers how far the page has scrolled, and what puts the layout back.
 */
function layOutWindow(
  trigger: HTMLElement,
  layout: WindowLayout,
  parts: boolean
): { page: () => number; restore: () => void } {
  const start = layout.pageAt ?? 0;
  let scrolled = start;
  const holds = 12 * 44 + (parts ? 2 * 61 : 0);
  const root = document.documentElement;
  const innerHeight = Object.getOwnPropertyDescriptor(window, "innerHeight");
  Object.defineProperty(window, "innerHeight", { configurable: true, value: layout.height });
  Object.defineProperties(root, {
    clientHeight: { configurable: true, get: () => layout.height },
    scrollHeight: { configurable: true, get: () => layout.height + layout.pageEnd },
    scrollTop: {
      configurable: true,
      get: () => scrolled,
      set: (value: number) => {
        scrolled = Math.min(Math.max(value, 0), layout.pageEnd);
      },
    },
  });
  // What the panel's box shows, with its border: all it holds, or as much as it is cut to.
  const shows = (panel: HTMLElement) => {
    const cut = Number.parseFloat(panel.style.maxHeight);
    return Number.isNaN(cut) ? holds + 2 : cut;
  };
  const sizes: Record<string, (panel: HTMLElement) => number> = {
    clientHeight: (panel) => shows(panel) - 2,
    offsetHeight: shows,
    scrollHeight: () => holds,
  };
  const own = Object.keys(sizes).map(
    (name) => [name, Object.getOwnPropertyDescriptor(HTMLElement.prototype, name)] as const
  );
  for (const [name, size] of Object.entries(sizes)) {
    Object.defineProperty(HTMLElement.prototype, name, {
      configurable: true,
      get(this: HTMLElement) {
        return this.getAttribute("role") === "dialog" ? size(this) : 0;
      },
    });
  }
  const measure = Element.prototype.getBoundingClientRect;
  const spy = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    if (this === trigger) return new DOMRect(10, layout.top + start - scrolled, 90, 44);
    const part = this.getAttribute("data-testid");
    if (part === "head" || part === "foot") return new DOMRect(1, 0, 254, 61);
    if (this.parentElement?.getAttribute("role") === "dialog") return new DOMRect(1, 0, 254, 44);
    return measure.call(this);
  });
  return {
    page: () => scrolled,
    restore: () => {
      spy.mockRestore();
      for (const [name, descriptor] of own) {
        if (descriptor === undefined) Reflect.deleteProperty(HTMLElement.prototype, name);
        else Object.defineProperty(HTMLElement.prototype, name, descriptor);
      }
      for (const name of ["clientHeight", "scrollHeight", "scrollTop"]) {
        Reflect.deleteProperty(root, name);
      }
      if (innerHeight === undefined) Reflect.deleteProperty(window, "innerHeight");
      else Object.defineProperty(window, "innerHeight", innerHeight);
    },
  };
}

/** Opens `FlooredPanel` in the window `layout` lays out, and answers where its panel stands: its
 *  top, the height it is cut to ("none" where it is not cut), and how far the page scrolled. */
async function openFloored(layout: WindowLayout, parts = true): Promise<[string, string, number]> {
  const user = userEvent.setup();
  const view = render(<FlooredPanel parts={parts} />);
  const trigger = screen.getByRole("button", { name: "Labels" });
  const laid = layOutWindow(trigger, layout, parts);
  try {
    await user.click(trigger);
    const panel = screen.getByRole("dialog", { name: "Labels" });
    const placement = placePanel(trigger, panel, false);
    expect(panel.getAttribute("data-side")).toBe(placement.side);
    return [`${placement.top}px`, panel.style.maxHeight || "none", laid.page()];
  } finally {
    laid.restore();
    view.unmount();
  }
}

// At 390x360 the issue header's Labels list, its trigger mid-window, was cut to 146 px, and at
// 390x300 to 116: its text box and its Clear foot left 22 px, and then none, for its 44 px rows,
// so it showed no row whole. A cut panel is never cut below its sticky parts and one row. Where
// the roomier side has less room than that, the panel takes that side at that height, and the
// page scrolls the least that shows it within the window.
test("a panel whose roomier side holds less than its text box, one row and its foot takes that side at that height, and the page scrolls the least that shows it", async () => {
  const placed = [
    // Mid-window at 360 px: 146 px under the trigger and 146 over it.
    await openFloored({ height: 360, pageEnd: 400, top: 158 }),
    // Mid-window at 300 px, the page scrolled 100 px: 104 px under the trigger and 128 over it.
    await openFloored({ height: 300, pageAt: 100, pageEnd: 400, top: 140 }),
    // A panel with no text box and no foot is never cut below its border and its first row,
    // 2 + 44 px: here 26 px under its trigger and 26 over it.
    await openFloored({ height: 120, pageEnd: 400, top: 38 }, false),
  ];
  expect(placed).toEqual([
    // 2 + 61 + 44 + 61 = 168 px under the trigger, which the page's scroll by 22 px took up to
    // 136-180: down to the window's 8 px margin.
    ["184px", "168px", 22],
    // 168 px over it, which the page's scroll back by 40 px took down to 180-224.
    ["8px", "168px", 60],
    // 46 px under it, which the page's scroll by 20 px took up to 18-62.
    ["66px", "46px", 20],
  ]);
});

// The least height never draws a panel past the window's edge: where the page cannot scroll so
// far, the panel is cut to the room it has then.
test("a panel the page cannot scroll far enough to show at its least height is cut to the room it then has, never past the window's edge", async () => {
  const placed = [
    // Mid-window at 360 px, the page at its end: 146 px under the trigger and 146 over it.
    await openFloored({ height: 360, pageEnd: 0, top: 158 }),
    // The same, the page 10 px from its end.
    await openFloored({ height: 360, pageEnd: 10, top: 158 }),
  ];
  expect(placed).toEqual([
    ["206px", "146px", 0],
    // The page scrolls its last 10 px, which leave 156 px under the trigger, at 148-192.
    ["196px", "156px", 10],
  ]);
});

// The page scrolls to give a panel its least height as the panel opens, never against a later
// scroll: a scroll of the reader's that leaves the room on the panel's side short of its least
// height cuts the panel to that room, and neither that placement nor one after a later render
// scrolls the page back.
test("a scroll of the reader's that leaves an open panel less room than its least height cuts it to that room, and the page stays where the reader put it", async () => {
  const user = userEvent.setup();
  const view = render(<FlooredPanel parts />);
  const trigger = screen.getByRole("button", { name: "Labels" });
  // Mid-window at 360 px: 146 px under the trigger and 146 over it.
  const laid = layOutWindow(trigger, { height: 360, pageEnd: 400, top: 158 }, true);
  try {
    await user.click(trigger);
    const panel = screen.getByRole("dialog", { name: "Labels" });
    const placed = () => [
      `${placePanel(trigger, panel, false).top}px`,
      panel.style.maxHeight || "none",
      laid.page(),
    ];
    // Where the panel stands as it opens, once the reader has scrolled the page back to its top,
    // and after a render of the page that follows.
    const seen = [placed()];
    document.documentElement.scrollTop = 0;
    // user-event has no form for a scroll of the page.
    fireEvent.scroll(window);
    seen.push(placed());
    view.rerender(<FlooredPanel parts />);
    seen.push(placed());
    expect(seen).toEqual([
      // At its least height, 168 px, with the page scrolled 22 px to show it.
      ["184px", "168px", 22],
      // Cut to the 146 px under the trigger, the page at the reader's 0.
      ["206px", "146px", 0],
      ["206px", "146px", 0],
    ]);
  } finally {
    laid.restore();
    view.unmount();
  }
});

// Where the side it takes has room for its least height, a panel is placed and cut as it always
// was, and nothing scrolls.
test("a panel with room for its text box, one row and its foot is placed and cut as before, and the page does not scroll", async () => {
  const placed = [
    // 744 px under the trigger: room for all 652 px.
    await openFloored({ height: 900, pageEnd: 400, top: 100 }),
    // 44 px under it and 788 over it: room over it for all 652 px.
    await openFloored({ height: 900, pageEnd: 400, top: 800 }),
    // 444 px under it and 88 over it.
    await openFloored({ height: 600, pageEnd: 400, top: 100 }),
    // 144 px under it and 388 over it.
    await openFloored({ height: 600, pageEnd: 400, top: 400 }),
  ];
  expect(placed).toEqual([
    ["148px", "none", 0],
    ["144px", "none", 0],
    // Cut to the room under it.
    ["148px", "444px", 0],
    // Cut to the room over it, from the window's 8 px margin.
    ["8px", "388px", 0],
  ]);
});

function SplitFocusPanel({ separate }: { separate: boolean }) {
  const [open, setOpen] = useState(false);
  const anchor = useRef<HTMLDivElement>(null);
  const focusBack = useRef<HTMLButtonElement>(null);
  return (
    <div>
      <div data-testid="split-anchor" ref={anchor} tabIndex={-1} />
      <button onClick={() => setOpen(true)} ref={focusBack} type="button">
        Trigger
      </button>
      <Popover
        open={open}
        onOpenChange={setOpen}
        restoreFocusTo={() => (separate ? focusBack.current : anchor.current)}
      >
        <PopoverPopup anchor={anchor} aria-label="Panel" closeOnTabExit closeOnOutsidePointerDown>
          <button type="button">Inside</button>
        </PopoverPopup>
      </Popover>
    </div>
  );
}

test("Escape returns focus to returnFocusRef when given, and to anchorRef otherwise", async () => {
  const user = userEvent.setup();
  const withTarget = render(<SplitFocusPanel separate />);
  try {
    const trigger = screen.getByRole("button", { name: "Trigger" });
    await user.click(trigger);
    expect(screen.getByRole("button", { name: "Inside" })).toHaveFocus();
    await user.keyboard("{Escape}");
    expect(screen.queryByRole("dialog", { name: "Panel" })).toBeNull();
    expect(trigger).toHaveFocus();
  } finally {
    withTarget.unmount();
  }

  const defaultTarget = render(<SplitFocusPanel separate={false} />);
  try {
    const trigger = screen.getByRole("button", { name: "Trigger" });
    await user.click(trigger);
    expect(screen.getByRole("button", { name: "Inside" })).toHaveFocus();
    await user.keyboard("{Escape}");
    expect(screen.queryByRole("dialog", { name: "Panel" })).toBeNull();
    expect(screen.getByTestId("split-anchor")).toHaveFocus();
  } finally {
    defaultTarget.unmount();
  }
});

const EDITOR_FLOATING_SELECTORS = [
  ".mark-popover",
  ".mark-selection-bar",
  ".dispatch-action-bar",
] as const;

function editorFloatingLayers(editor: string, tokens: string): number[] {
  return EDITOR_FLOATING_SELECTORS.map((selector) => {
    const escaped = selector.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
    const body = new RegExp(`(?:^|\\n)${escaped}\\s*\\{([^{}]*)\\}`).exec(editor)?.[1];
    const value = body?.match(/(?:^|;)\s*z-index\s*:\s*([^;]+);/)?.[1]?.trim();
    if (!value) throw new Error(`Unread editor layer: ${selector}`);
    const variable = /^var\((--[\w-]+)\)$/.exec(value)?.[1];
    const literal = variable
      ? new RegExp(`${variable}\\s*:\\s*(\\d+)\\s*;`).exec(tokens)?.[1]
      : value;
    if (!literal || !/^\d+$/.test(literal))
      throw new Error(`Unread editor layer: ${selector} ${value}`);
    return Number(literal);
  });
}

for (const consumer of ["DisplayMenu", "MultiSelect"] as const) {
  test(`${consumer}'s real portal stands over the actual editor stylesheet's floating bars`, async () => {
    const editorCss = readFileSync(
      new URL("../../../proof-editor/src/lib.css", import.meta.url),
      "utf8"
    );
    const tokens = readFileSync(new URL("../../css/tokens.css", import.meta.url), "utf8");
    const editorLayers = editorFloatingLayers(editorCss, tokens);
    expect(editorLayers).toHaveLength(EDITOR_FLOATING_SELECTORS.length);
    const user = userEvent.setup();
    function Consumer() {
      const [open, setOpen] = useState(false);
      const [value, setValue] = useState("newest");
      return (
        <>
          <div className="mark-selection-bar" data-testid="editor-bar">
            Comment and Suggest
          </div>
          {consumer === "DisplayMenu" ? (
            <DisplayMenu
              label="View"
              open={open}
              onOpenChange={setOpen}
              sections={[
                {
                  id: "sort",
                  label: "Sort",
                  value,
                  onChange: setValue,
                  options: [
                    { label: "Newest", value: "newest" },
                    { label: "Oldest", value: "oldest" },
                  ],
                },
              ]}
            />
          ) : (
            <MultiSelect
              label="Labels"
              open={open}
              onOpenChange={setOpen}
              mode="single"
              onPick={setValue}
              options={["bug", "chore"]}
              value={value}
              emptyMessage="No labels"
              searchLabel="Search labels"
            />
          )}
        </>
      );
    }
    const view = render(<Consumer />);
    try {
      await user.click(
        screen.getByRole("button", { name: consumer === "DisplayMenu" ? "View" : /^Labels\b/ })
      );
      const control =
        consumer === "DisplayMenu"
          ? screen.getByRole("radio", { name: "Newest" })
          : screen.getByRole("combobox", { name: "Search labels" });
      const panel = control.closest<HTMLElement>("[data-anchored-panel]");
      expect(panel).not.toBeNull();
      if (!panel) throw new Error("The real consumer mounted no panel");
      const utility = [...panel.classList].find((name) => /^z-popup(?:-modal)?$/.test(name));
      if (!utility) throw new Error("The consumer panel has no popup layer");
      const declaration = new RegExp(
        `@utility ${utility}\\s*\\{\\s*z-index:\\s*var\\((--[\\w-]+)\\)`
      ).exec(tokens)?.[1];
      const layer = declaration
        ? Number(new RegExp(`${declaration}\\s*:\\s*(\\d+)\\s*;`).exec(tokens)?.[1])
        : Number.NaN;
      expect(Number.isFinite(layer)).toBe(true);
      for (const editorLayer of editorLayers) expect(layer).toBeGreaterThanOrEqual(editorLayer);
      // The editor and popup can share a token; a later portal wins their equal-layer paint order.
      expect(
        screen.getByTestId("editor-bar").compareDocumentPosition(panel) &
          Node.DOCUMENT_POSITION_FOLLOWING
      ).not.toBe(0);
      expect(panel.parentElement).toHaveClass(utility);
    } finally {
      view.unmount();
    }
  });
}

test("the editor layer reader refuses a missing rule or an unread z-index", () => {
  const editor = readFileSync(
    new URL("../../../proof-editor/src/lib.css", import.meta.url),
    "utf8"
  );
  const tokens = readFileSync(new URL("../../css/tokens.css", import.meta.url), "utf8");
  expect(() =>
    editorFloatingLayers(editor.replace(".mark-selection-bar {", ".unread-selection-bar {"), tokens)
  ).toThrow("Unread editor layer: .mark-selection-bar");
  expect(() =>
    editorFloatingLayers(
      editor.replace(/z-index:\s*var\(--z-popup\)/g, "z-index: var(--unknown-layer)"),
      tokens
    )
  ).toThrow("Unread editor layer:");
});

test("a consumer can veto Escape after receiving panel dismissal metadata, then allow the next Escape", async () => {
  const user = userEvent.setup();
  const dismissals: PanelDismissal[] = [];
  function Consumer() {
    const [held, setHeld] = useState(true);
    return (
      <Popover
        onOpenChange={(open, details) => {
          if (open) return;
          if (details.panelDismissal) dismissals.push(details.panelDismissal);
          if (held) details.cancel();
        }}
      >
        <PopoverTrigger>Open guarded panel</PopoverTrigger>
        <PopoverPopup aria-label="Guarded panel">
          <button type="button" onClick={() => setHeld(false)}>
            Allow dismissal
          </button>
        </PopoverPopup>
      </Popover>
    );
  }
  const view = render(<Consumer />);
  try {
    const trigger = screen.getByRole("button", { name: "Open guarded panel" });
    await user.click(trigger);
    await user.keyboard("{Escape}");
    expect(screen.getByRole("dialog", { name: "Guarded panel" })).toBeVisible();
    expect(screen.getByRole("button", { name: "Allow dismissal" })).toHaveFocus();
    await user.click(screen.getByRole("button", { name: "Allow dismissal" }));
    await user.keyboard("{Escape}");
    expect(screen.queryByRole("dialog", { name: "Guarded panel" })).toBeNull();
    expect(trigger).toHaveFocus();
    expect(dismissals).toEqual(["escape", "escape"]);
  } finally {
    view.unmount();
  }
});

test("a connected anchor that stops being drawn closes its panel with the gone reason", async () => {
  const user = userEvent.setup();
  const dismissals: PanelDismissal[] = [];
  let hideAnchor: (() => void) | undefined;
  function Consumer() {
    const [hidden, setHidden] = useState(false);
    hideAnchor = () => setHidden(true);
    return (
      <Popover
        onOpenChange={(open, details) => {
          if (!open && details.panelDismissal) dismissals.push(details.panelDismissal);
        }}
      >
        <PopoverTrigger hidden={hidden}>Open disappearing anchor</PopoverTrigger>
        <PopoverPopup aria-label="Panel with disappearing anchor" closeOnTabExit>
          <button type="button">Inside</button>
        </PopoverPopup>
      </Popover>
    );
  }
  const view = render(<Consumer />);
  try {
    const trigger = screen.getByRole("button", { name: "Open disappearing anchor" });
    await user.click(trigger);
    const panel = screen.getByRole("dialog", { name: "Panel with disappearing anchor" });
    trigger.getBoundingClientRect = () =>
      trigger.hidden ? new DOMRect() : new DOMRect(0, 0, 44, 44);
    panel.getBoundingClientRect = () => new DOMRect(0, 48, 256, 100);
    // The anchor stops being drawn with no press: a DOM click would be a press outside the panel.
    act(() => hideAnchor?.());
    expect(trigger.isConnected).toBe(true);
    expect(trigger).toHaveAttribute("hidden");
    await waitFor(() =>
      expect(screen.queryByRole("dialog", { name: "Panel with disappearing anchor" })).toBeNull()
    );
    expect(dismissals).toEqual(["gone"]);
  } finally {
    view.unmount();
  }
});
