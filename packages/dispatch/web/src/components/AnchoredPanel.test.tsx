import { expect, spyOn, test } from "bun:test";
import { DialogPopup, Popover, PopoverPopup, Dialog as SharedDialog } from "@legion/design/ui";
// biome-ignore lint/style/noRestrictedImports: the outside press below is a pointerdown with no release, which user-event has no form for.
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { createContext, type ReactNode, useContext, useRef, useState } from "react";

import { pressAsInputMethod } from "../__tests__/input-method-keys";
import { installResizeObserver, layOutPanel, stacked } from "../__tests__/scroll-box";
import { KeymapProvider } from "../features/shell/KeymapProvider";
import { MOD_KEY_LABEL, useKeymap, useKeymapScope } from "../features/shell/keymap";
import { useDialog } from "../features/shell/useDialog";
import { AnchoredPanel } from "./AnchoredPanel";
import { ContextRing } from "./ContextRing";
import { DisplayMenu } from "./DisplayMenu";
import { PanelPopover } from "./PanelPopover";
import type { PanelDismissal } from "./PanelPopoverBody";
import { PanelTrigger } from "./PanelTrigger";

function LayeredPanel() {
  const anchor = useRef<HTMLButtonElement>(null);
  const [open, setOpen] = useState(false);
  return (
    <>
      <button onClick={() => setOpen(true)} ref={anchor} type="button">
        Labels
      </button>
      {open ? (
        <AnchoredPanel
          anchorRef={anchor}
          className=""
          label="Labels"
          onDismiss={() => setOpen(false)}
          role="dialog"
        >
          <button type="button">Bug</button>
        </AnchoredPanel>
      ) : null}
    </>
  );
}

test("a panel lies on the layer of the design package's popups, and on the layer above its modal dialog when it opens inside one", async () => {
  const user = userEvent.setup();
  const layers: Record<string, string> = {};
  for (const [place, page] of [
    ["on the page", <LayeredPanel key="page" />],
    [
      "in a popover",
      <Popover key="popover" open>
        <PopoverPopup aria-label="Filter">
          <LayeredPanel />
        </PopoverPopup>
      </Popover>,
    ],
    [
      "in a modal dialog",
      <SharedDialog key="dialog" open>
        <DialogPopup aria-label="Edit">
          <LayeredPanel />
        </DialogPopup>
      </SharedDialog>,
    ],
  ] as const) {
    const view = render(page);
    try {
      await user.click(screen.getByRole("button", { name: "Labels" }));
      layers[place] = screen.getByRole("dialog", { name: "Labels" }).style.zIndex;
    } finally {
      view.unmount();
    }
  }
  expect(layers).toEqual({
    "in a modal dialog": "var(--layer-popup-in-modal)",
    "in a popover": "var(--layer-popup)",
    "on the page": "var(--layer-popup)",
  });
});

function LayeredPanel() {
  const anchor = useRef<HTMLButtonElement>(null);
  const [open, setOpen] = useState(false);
  return (
    <>
      <button onClick={() => setOpen(true)} ref={anchor} type="button">
        Labels
      </button>
      {open ? (
        <AnchoredPanel
          anchorRef={anchor}
          className=""
          label="Labels"
          onDismiss={() => setOpen(false)}
          role="dialog"
        >
          <button type="button">Bug</button>
        </AnchoredPanel>
      ) : null}
    </>
  );
}

test("a panel lies on the layer of the design package's popups, and on the layer above its modal dialog when it opens inside one", async () => {
  const user = userEvent.setup();
  const layers: Record<string, string> = {};
  for (const [place, page] of [
    ["on the page", <LayeredPanel key="page" />],
    [
      "in a popover",
      <Popover key="popover" open>
        <PopoverPopup aria-label="Filter">
          <LayeredPanel />
        </PopoverPopup>
      </Popover>,
    ],
    [
      "in a modal dialog",
      <SharedDialog key="dialog" open>
        <DialogPopup aria-label="Edit">
          <LayeredPanel />
        </DialogPopup>
      </SharedDialog>,
    ],
  ] as const) {
    const view = render(page);
    try {
      await user.click(screen.getByRole("button", { name: "Labels" }));
      layers[place] = screen.getByRole("dialog", { name: "Labels" }).style.zIndex;
    } finally {
      view.unmount();
    }
  }
  expect(layers).toEqual({
    "in a modal dialog": "var(--layer-popup-in-modal)",
    "in a popover": "var(--layer-popup)",
    "on the page": "var(--layer-popup)",
  });
});

function Page({ taken }: { taken: string[] }) {
  const [open, setOpen] = useState(false);
  const [sort, setSort] = useState("newest");
  useKeymapScope("inbox");
  useKeymap("inbox", [
    {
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

    await user.keyboard("{ArrowDown}");
    expect(taken, "ArrowDown on the menu's radio").toEqual([]);
    const urgency = screen.getByRole("radio", { name: "Urgency" });
    expect(urgency).toHaveFocus();
    expect(urgency).toBeChecked();

    await user.keyboard("{Escape}");
    expect(screen.queryByRole("dialog", { name: "View" })).not.toBeInTheDocument();
    expect(trigger).toHaveFocus();

    await user.click(trigger);
    act(() => screen.getByRole("button", { name: "On the page" }).focus());
    await user.keyboard("j");
    expect(taken, "j on the page with the menu open").toEqual(["j"]);
    expect(screen.getByRole("dialog", { name: "View" })).toBeInTheDocument();
  } finally {
    view.unmount();
  }
});

function DismissedPanel({ dismissals }: { dismissals: PanelDismissal[] }) {
  const [open, setOpen] = useState(false);
  const [anchored, setAnchored] = useState(true);
  const anchor = useRef<HTMLButtonElement>(null);
  return (
    <>
      {anchored ? (
        <button onClick={() => setOpen(true)} ref={anchor} type="button">
          Open
        </button>
      ) : null}
      <button onClick={() => setAnchored(false)} type="button">
        Outside
      </button>
      {open ? (
        <AnchoredPanel
          anchorRef={anchor}
          className=""
          id="dismissed-panel"
          label="Panel"
          onDismiss={(how) => {
            dismissals.push(how);
            setOpen(false);
          }}
          role="dialog"
        >
          <button type="button">Inside</button>
        </AnchoredPanel>
      ) : null}
    </>
  );
}

test("a panel tells its host what dismissed it: Escape, Tab past its end, a press outside, its anchor gone", async () => {
  const user = userEvent.setup();
  const dismissals: PanelDismissal[] = [];
  const view = render(<DismissedPanel dismissals={dismissals} />);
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
    act(() => outside.click());
    expect(dismissals).toEqual(["escape", "tab", "press", "gone"]);
    expect(screen.queryByRole("dialog", { name: "Panel" })).toBeNull();
  } finally {
    view.unmount();
  }
});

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
    expect(screen.queryByRole("dialog", { name: "Panel" })).toBeNull();
    expect(dismissals).toEqual(["escape"]);
  } finally {
    view.unmount();
  }
});

function PanelBesideAStoppedPress({ dismissals }: { dismissals: PanelDismissal[] }) {
  const [open, setOpen] = useState(false);
  const anchor = useRef<HTMLButtonElement>(null);
  return (
    <>
      <button onClick={() => setOpen(true)} ref={anchor} type="button">
        Open
      </button>
      <button onPointerDown={(event) => event.stopPropagation()} type="button">
        Stopped
      </button>
      {open ? (
        <AnchoredPanel
          anchorRef={anchor}
          className=""
          label="Panel"
          onDismiss={(how) => {
            dismissals.push(how);
            setOpen(false);
          }}
          role="dialog"
        >
          <button type="button">Inside</button>
        </AnchoredPanel>
      ) : null}
    </>
  );
}

test("a press outside on a control that stops it from propagating still closes the panel", async () => {
  const user = userEvent.setup();
  const dismissals: PanelDismissal[] = [];
  const view = render(<PanelBesideAStoppedPress dismissals={dismissals} />);
  try {
    await user.click(screen.getByRole("button", { name: "Open" }));
    expect(screen.getByRole("dialog", { name: "Panel" })).toBeTruthy();
    // A press with no release, as the outside press above is.
    fireEvent.pointerDown(screen.getByRole("button", { name: "Stopped" }));
    expect(screen.queryByRole("dialog", { name: "Panel" })).toBeNull();
    expect(dismissals).toEqual(["press"]);
  } finally {
    view.unmount();
  }
});

const PANEL_KINDS = ["drawn by hand", "of the design package"] as const;

const PanelKind = createContext<(typeof PANEL_KINDS)[number]>("drawn by hand");

function OpenPanel({
  children,
  label,
  onDismiss,
  opened = false,
}: {
  children: ReactNode;
  label: string;
  onDismiss?: (how: PanelDismissal) => void;
  opened?: boolean;
}) {
  const [open, setOpen] = useState(opened);
  const anchor = useRef<HTMLButtonElement>(null);
  if (useContext(PanelKind) === "of the design package") {
    return (
      <PanelTrigger label={label} onOpenChange={setOpen} open={open}>
        {() => children}
      </PanelTrigger>
    );
  }
  return (
    <>
      <button onClick={() => setOpen(true)} ref={anchor} type="button">
        {label}
      </button>
      {open ? (
        <AnchoredPanel
          anchorRef={anchor}
          className=""
          label={label}
          onDismiss={(how) => {
            onDismiss?.(how);
            setOpen(false);
          }}
          role="dialog"
        >
          {children}
        </AnchoredPanel>
      ) : null}
    </>
  );
}

function buttons(names: string[]): ReactNode {
  return names.map((name) => (
    <button key={name} type="button">
      {name}
    </button>
  ));
}

function Dialog({
  children,
  label,
  onClose,
}: {
  children?: ReactNode;
  label: string;
  onClose: () => void;
}) {
  const dialog = useDialog<HTMLDivElement>({ onClose, open: true });
  return (
    <div aria-label={label} ref={dialog.containerRef} role="dialog">
      <input aria-label={`${label} words`} />
      {children}
    </div>
  );
}

function PanelUnderTheSearchKey({ dismissals }: { dismissals: PanelDismissal[] }) {
  const [searching, setSearching] = useState(false);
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
      <OpenPanel label="Filters" onDismiss={(how) => dismissals.push(how)}>
        {buttons(["Assignee", "Status"])}
      </OpenPanel>
      {searching ? <Dialog label="Search" onClose={() => setSearching(false)} /> : null}
    </>
  );
}

for (const kind of PANEL_KINDS) {
  test(`a dialog a key opens with the focus in an open panel ${kind} closes the panel first, and Escape then closes the dialog alone and puts the focus on the panel's trigger`, async () => {
    const user = userEvent.setup();
    const dismissals: PanelDismissal[] = [];
    const view = render(
      <KeymapProvider>
        <PanelKind.Provider value={kind}>
          <PanelUnderTheSearchKey dismissals={dismissals} />
        </PanelKind.Provider>
      </KeymapProvider>
    );
    try {
      const trigger = screen.getByRole("button", { name: "Filters" });
      await user.click(trigger);
      expect(screen.getByRole("button", { name: "Assignee" })).toHaveFocus();
      const mod = MOD_KEY_LABEL === "⌘" ? "Meta" : "Control";
      await user.keyboard(`{${mod}>}k{/${mod}}`);
      expect(screen.queryByRole("dialog", { name: "Filters" }), "the panel stayed open").toBeNull();
      if (kind === "drawn by hand") expect(dismissals).toEqual(["dialog"]);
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
}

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

function heldFrames(): { pending: () => number; release: () => void; restore: () => void } {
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
    release: () =>
      act(() => {
        const callbacks = [...held.values()];
        held.clear();
        for (const callback of callbacks) callback(performance.now());
      }),
    restore: () => {
      frames.mockRestore();
      cancels.mockRestore();
    },
  };
}

test("a panel opened inside a dialog, as the dialog opens or once it is open, stays open while the dialog stays open", async () => {
  const user = userEvent.setup();
  const view = render(
    <KeymapProvider>
      <SheetWithItsLists />
    </KeymapProvider>
  );
  const frames = heldFrames();
  try {
    await user.click(screen.getByRole("button", { name: "Edit" }));
    const sheet = screen.getByRole("dialog", { name: "Sheet" });
    const first = screen.getByRole("button", { name: "Open" });
    expect(first, "the list that opened with the sheet took no focus").toHaveFocus();
    expect(frames.pending(), "the sheet asked for no frame").toBeGreaterThan(0);
    expect(sheet.getAttribute("tabindex"), "the sheet took no focus as it opened").toBe("-1");
    frames.release();
    expect(sheet.getAttribute("tabindex"), "the sheet's frame did not run").toBeNull();
    expect(first, "the sheet's frame took the focus from its own list").toHaveFocus();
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
    frames.restore();
  }
});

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

for (const kind of PANEL_KINDS) {
  test(`a dialog drawn inside a panel's own element, a panel ${kind}, closes neither that panel, nor a panel opened from inside it, nor the panel it was opened from`, async () => {
    const user = userEvent.setup();
    const view = render(
      <KeymapProvider>
        <PanelKind.Provider value={kind}>
          <OpenPanel label="Filters">
            <OpenPanel label="Due">
              <DueChoices />
            </OpenPanel>
          </OpenPanel>
        </PanelKind.Provider>
      </KeymapProvider>
    );
    try {
      await user.click(screen.getByRole("button", { name: "Filters" }));
      await user.click(screen.getByRole("button", { name: "Due" }));
      await user.click(screen.getByRole("button", { name: "Time" }));
      await user.click(screen.getByRole("button", { name: "Pick a date" }));
      const due = screen.getByRole("dialog", { name: "Due" });
      expect(due.contains(screen.getByRole("dialog", { name: "Calendar" }))).toBe(true);
      const open = ["Filters", "Due", "Time"].filter(
        (name) => screen.queryByRole("dialog", { name }) !== null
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
}

for (const kind of PANEL_KINDS) {
  test(`Escape in a dialog drawn inside a panel's own element, a panel ${kind}, closes the dialog alone, and every panel stays open`, async () => {
    const user = userEvent.setup();
    const view = render(
      <KeymapProvider>
        <PanelKind.Provider value={kind}>
          <OpenPanel label="Filters">
            <OpenPanel label="Due">
              <DueChoices />
            </OpenPanel>
          </OpenPanel>
        </PanelKind.Provider>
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
}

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
    expect(screen.getByRole("dialog", { name: "Due" })).toContainElement(
      screen.getByRole("dialog", { name: "Calendar" })
    );
    expect(
      screen.queryByRole("dialog", { name: "Time" }),
      "the date picker closed the panel opened with it"
    ).not.toBeNull();
  } finally {
    view.unmount();
  }
});

// If this test fails because it is brittle, delete it.
for (const kind of PANEL_KINDS) {
  test(`a control a pointer press focuses in a panel ${kind} scrolls nothing while the press is down, and a key's focus after it still shows its control whole`, async () => {
    const user = userEvent.setup();
    const view = render(
      <PanelKind.Provider value={kind}>
        <OpenPanel label="Filters">
          {buttons(["Alpha", "Beta", "Gamma", "Delta", "Epsilon", "Zeta"])}
        </OpenPanel>
      </PanelKind.Provider>
    );
    try {
      await user.click(screen.getByRole("button", { name: "Filters" }));
      const panel = screen.getByRole("dialog", { name: "Filters" });
      layOutPanel(panel, 320, stacked(within(panel).getAllByRole("button")));
      const delta = screen.getByRole("button", { name: "Delta" });
      await user.pointer({ keys: "[MouseLeft>]", target: delta });
      expect([document.activeElement?.textContent, panel.scrollTop]).toEqual(["Delta", 0]);
      await user.pointer({ keys: "[/MouseLeft]", target: delta });
      await user.tab();
      expect([document.activeElement?.textContent, panel.scrollTop]).toEqual(["Epsilon", 62]);
    } finally {
      view.unmount();
    }
  });
}

for (const kind of PANEL_KINDS)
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
    // If this test fails because it is brittle, delete it.
    test(`a pointer press in a panel ${kind} that ends at ${ending} lets a key's focus after it show its control whole`, async () => {
      const user = userEvent.setup();
      const view = render(
        <PanelKind.Provider value={kind}>
          <OpenPanel label="Filters">
            {buttons(["Alpha", "Beta", "Gamma", "Delta", "Epsilon", "Zeta"])}
          </OpenPanel>
        </PanelKind.Provider>
      );
      try {
        await user.click(screen.getByRole("button", { name: "Filters" }));
        const panel = screen.getByRole("dialog", { name: "Filters" });
        layOutPanel(panel, 320, stacked(within(panel).getAllByRole("button")));
        const delta = screen.getByRole("button", { name: "Delta" });
        await user.pointer({ keys: "[MouseLeft>]", target: delta });
        act(() => end(delta));
        await user.tab();
        expect([document.activeElement?.textContent, panel.scrollTop]).toEqual(["Epsilon", 62]);
      } finally {
        view.unmount();
      }
    });
  }

// If this test fails because it is brittle, delete it.
for (const kind of PANEL_KINDS) {
  test(`a control in a scroll box of its own inside a panel ${kind}: the panel scrolls the least that shows whole what that box shows of it, and nothing for one that box shows none of`, async () => {
    const user = userEvent.setup();
    const view = render(
      <PanelKind.Provider value={kind}>
        <OpenPanel label="Filters">
          {buttons(["Before", "Middle"])}
          <div data-testid="scroll-box" style={{ overflowY: "auto" }}>
            {buttons(["First", "Second", "Third", "Fourth"])}
          </div>
          {buttons(["After"])}
        </OpenPanel>
      </PanelKind.Provider>
    );
    try {
      await user.click(screen.getByRole("button", { name: "Filters" }));
      const panel = screen.getByRole("dialog", { name: "Filters" });
      const box = screen.getByTestId("scroll-box");
      const [before, middle, first, second, third, fourth, after] =
        within(panel).getAllByRole("button");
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
        ["Third", 34],
        ["Fourth", 34],
        ["After", 86],
      ]);
    } finally {
      view.unmount();
    }
  });
}

// If this test fails because it is brittle, delete it.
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
    layOutPanel(panel, 300, [
      [alpha, 50, 40],
      [beta, 98, 40],
      [gamma, 148, 40],
    ]);
    screen.getByTestId("head").getBoundingClientRect = () => new DOMRect(1, 101, 254, 50);
    screen.getByTestId("foot").getBoundingClientRect = () => new DOMRect(1, 239, 254, 60);
    clear.getBoundingClientRect = () => new DOMRect(9, 247, 238, 44);
    expect(alpha).toHaveFocus();
    const walked: [string, number][] = [];
    for (const shift of [false, false, false, true, true, true]) {
      await user.tab({ shift });
      walked.push([document.activeElement?.textContent ?? "nothing", panel.scrollTop]);
    }
    expect(walked).toEqual([
      ["Beta", 0],
      ["Gamma", 50],
      ["Clear", 50],
      ["Gamma", 50],
      ["Beta", 48],
      ["Alpha", 0],
    ]);
  } finally {
    view.unmount();
  }
});

// If this test fails because it is brittle, delete it.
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
    layOutPanel(filters, 320, stacked(within(filters).getAllByRole("button")));
    await user.click(screen.getByRole("button", { name: "Assignee" }));
    const assignee = screen.getByRole("dialog", { name: "Assignee" });
    expect(screen.getByRole("button", { name: "alice" })).toHaveFocus();
    layOutPanel(assignee, 268, stacked(within(assignee).getAllByRole("button")), 400);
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

function FlooredPanel({ parts }: { parts: boolean }) {
  const [open, setOpen] = useState(false);
  const anchor = useRef<HTMLButtonElement>(null);
  const placed = { anchorRef: anchor, className: "", focusOnOpen: false, label: "Labels" };
  const drawn = (
    <>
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
    </>
  );
  return (
    <>
      <button onClick={() => setOpen(true)} ref={anchor} type="button">
        Labels
      </button>
      {useContext(PanelKind) === "of the design package" ? (
        <PanelPopover {...placed} onOpenChange={setOpen} open={open}>
          {drawn}
        </PanelPopover>
      ) : open ? (
        <AnchoredPanel {...placed} onDismiss={() => setOpen(false)} role="dialog">
          {drawn}
        </AnchoredPanel>
      ) : null}
    </>
  );
}

interface WindowLayout {
  readonly height: number;
  readonly pageAt?: number;
  readonly pageEnd: number;
  readonly top: number;
}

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

async function openFloored(layout: WindowLayout, parts = true): Promise<[string, string, number]> {
  const user = userEvent.setup();
  const view = render(<FlooredPanel parts={parts} />);
  const trigger = screen.getByRole("button", { name: "Labels" });
  const laid = layOutWindow(trigger, layout, parts);
  try {
    await user.click(trigger);
    const panel = screen.getByRole("dialog", { name: "Labels" });
    return [panel.style.top, panel.style.maxHeight || "none", laid.page()];
  } finally {
    laid.restore();
    view.unmount();
  }
}

// If this test fails because it is brittle, delete it.
test("a panel whose roomier side holds less than its text box, one row and its foot takes that side at that height, and the page scrolls the least that shows it", async () => {
  const placed = [
    await openFloored({ height: 360, pageEnd: 400, top: 158 }),
    await openFloored({ height: 300, pageAt: 100, pageEnd: 400, top: 140 }),
    await openFloored({ height: 120, pageEnd: 400, top: 38 }, false),
  ];
  expect(placed).toEqual([
    ["184px", "168px", 22],
    ["8px", "168px", 60],
    ["66px", "46px", 20],
  ]);
});

// If this test fails because it is brittle, delete it.
test("a panel the page cannot scroll far enough to show at its least height is cut to the room it then has, never past the window's edge", async () => {
  const placed = [
    await openFloored({ height: 360, pageEnd: 0, top: 158 }),
    await openFloored({ height: 360, pageEnd: 10, top: 158 }),
  ];
  expect(placed).toEqual([
    ["206px", "146px", 0],
    ["196px", "156px", 10],
  ]);
});

test("a panel whose button stands below or above the window opens whole inside the window", async () => {
  const placed = [
    await openFloored({ height: 900, pageEnd: 1200, top: 1000 }),
    await openFloored({ height: 360, pageEnd: 400, top: -100 }),
  ];
  expect(placed).toEqual([
    ["240px", "none", 0],
    ["8px", "344px", 0],
  ]);
});

// If this test fails because it is brittle, delete it.
test("a scroll of the reader's that leaves an open panel less room than its least height cuts it to that room, and the page stays where the reader put it", async () => {
  const user = userEvent.setup();
  const view = render(<FlooredPanel parts />);
  const trigger = screen.getByRole("button", { name: "Labels" });
  const laid = layOutWindow(trigger, { height: 360, pageEnd: 400, top: 158 }, true);
  try {
    await user.click(trigger);
    const panel = screen.getByRole("dialog", { name: "Labels" });
    const placed = () => [panel.style.top, panel.style.maxHeight || "none", laid.page()];
    const seen = [placed()];
    document.documentElement.scrollTop = 0;
    // user-event has no form for a scroll of the page.
    fireEvent.scroll(window);
    seen.push(placed());
    view.rerender(<FlooredPanel parts />);
    seen.push(placed());
    expect(seen).toEqual([
      ["184px", "168px", 22],
      ["206px", "146px", 0],
      ["206px", "146px", 0],
    ]);
  } finally {
    laid.restore();
    view.unmount();
  }
});

// If this test fails because it is brittle, delete it.
test("under a panel of the design package too the page scrolls the least that gives it its text box, one row and its foot, or as far as it can, and never after a scroll of the reader's", async () => {
  const user = userEvent.setup();
  const pages: number[][] = [];
  for (const [layout, parts] of [
    [{ height: 360, pageEnd: 400, top: 158 }, true],
    [{ height: 300, pageAt: 100, pageEnd: 400, top: 140 }, true],
    [{ height: 120, pageEnd: 400, top: 38 }, false],
    [{ height: 360, pageEnd: 0, top: 158 }, true],
    [{ height: 360, pageEnd: 10, top: 158 }, true],
    [{ height: 900, pageEnd: 1200, top: 1000 }, true],
  ] as const) {
    const panel = (
      <PanelKind.Provider value="of the design package">
        <FlooredPanel parts={parts} />
      </PanelKind.Provider>
    );
    const resizes = installResizeObserver();
    const view = render(panel);
    const trigger = screen.getByRole("button", { name: "Labels" });
    const laid = layOutWindow(trigger, layout, parts);
    try {
      await user.click(trigger);
      expect(screen.getByRole("dialog", { name: "Labels" })).toBeInTheDocument();
      const opened = laid.page();
      document.documentElement.scrollTop = 0;
      // user-event has no form for a scroll of the page.
      fireEvent.scroll(window);
      resizes.resize(screen.getByRole("dialog", { name: "Labels" }));
      await act(async () => undefined);
      pages.push([opened, laid.page()]);
    } finally {
      laid.restore();
      view.unmount();
      resizes.restore();
    }
  }
  expect(pages).toEqual([
    [22, 0],
    [60, 0],
    [20, 0],
    [0, 0],
    [10, 0],
    [0, 0],
  ]);
});

// If this test fails because it is brittle, delete it.
test("in a low window, a panel opened from inside an open panel leaves the page where it was", async () => {
  const user = userEvent.setup();
  const pages: Record<string, number> = {};
  for (const outer of PANEL_KINDS) {
    for (const inner of PANEL_KINDS) {
      const view = render(
        <PanelKind.Provider value={outer}>
          <OpenPanel label="Filter">
            <PanelKind.Provider value={inner}>
              <FlooredPanel parts={false} />
            </PanelKind.Provider>
          </OpenPanel>
        </PanelKind.Provider>
      );
      try {
        await user.click(screen.getByRole("button", { name: "Filter" }));
        const trigger = screen.getByRole("button", { name: "Labels" });
        const laid = layOutWindow(
          trigger,
          { height: 120, pageAt: 100, pageEnd: 400, top: 38 },
          false
        );
        try {
          await user.click(trigger);
          expect(screen.getByRole("dialog", { name: "Labels" })).toBeInTheDocument();
          pages[`${inner}, in one ${outer}`] = laid.page();
        } finally {
          laid.restore();
        }
      } finally {
        view.unmount();
      }
    }
  }
  expect(pages).toEqual({
    "drawn by hand, in one drawn by hand": 100,
    "drawn by hand, in one of the design package": 100,
    "of the design package, in one drawn by hand": 100,
    "of the design package, in one of the design package": 100,
  });
});

function Ring() {
  const [open, setOpen] = useState(false);
  return (
    <ContextRing
      onOpenChange={setOpen}
      open={open}
      usage={{ contextWindow: 200_000, tokens: 68_000 }}
    />
  );
}

// If this test fails because it is brittle, delete it.
test("in a low window, the context ring's panel leaves the page where it was", async () => {
  const user = userEvent.setup();
  const view = render(<Ring />);
  const trigger = screen.getByRole("button");
  const laid = layOutWindow(trigger, { height: 60, pageAt: 100, pageEnd: 400, top: 8 }, false);
  try {
    await user.click(trigger);
    expect(screen.getByRole("dialog", { name: "Context window" })).toBeInTheDocument();
    expect(laid.page()).toBe(100);
  } finally {
    laid.restore();
    view.unmount();
  }
});

function SplitFocusPanel({ separate }: { separate: boolean }) {
  const [open, setOpen] = useState(false);
  const anchor = useRef<HTMLDivElement>(null);
  const focusBack = useRef<HTMLButtonElement>(null);
  return (
    <div ref={anchor} tabIndex={-1}>
      <button onClick={() => setOpen(true)} ref={focusBack} type="button">
        Trigger
      </button>
      {open ? (
        <AnchoredPanel
          anchorRef={anchor}
          className=""
          label="Panel"
          onDismiss={() => setOpen(false)}
          returnFocusRef={separate ? focusBack : undefined}
          role="dialog"
        >
          <button type="button">Inside</button>
        </AnchoredPanel>
      ) : null}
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
    expect(trigger.parentElement).toHaveFocus();
  } finally {
    defaultTarget.unmount();
  }
});
