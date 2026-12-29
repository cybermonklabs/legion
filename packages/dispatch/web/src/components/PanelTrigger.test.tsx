import { expect, test } from "bun:test";
import { act, render, screen, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { type ReactNode, useState } from "react";

import { disarm } from "../__tests__/armed-press";
import { pressAsInputMethod } from "../__tests__/input-method-keys";
import {
  BELOW_VIEW_AT,
  COLUMN_PLACES,
  landingFrom,
  layOutColumn,
  watchMoves,
} from "../__tests__/laid-out-rows";
import { NoTooltips } from "../features/issue-page/NoTooltips";
import { tableFilterActive } from "../theme/classes";
import type { BarLook } from "./bar-look";

import { holdHandOff } from "./focus-place";
import { ControlRow } from "./list/ControlRow";
import { MultiSelect } from "./MultiSelect";
import { PanelTrigger, type PanelTriggerProps } from "./PanelTrigger";

function Host({
  count,
  held = false,
  openOnArrow,
}: {
  count?: number;
  held?: boolean;
  openOnArrow?: boolean;
}) {
  const [open, setOpen] = useState(false);
  return (
    <>
      <PanelTrigger
        ariaDisabled={held}
        count={count}
        label="Columns"
        onOpenChange={setOpen}
        open={open}
        openOnArrow={openOnArrow}
      >
        {(close) => (
          <button onClick={close} type="button">
            Done
          </button>
        )}
      </PanelTrigger>
      <button type="button">Elsewhere</button>
    </>
  );
}

test("a closed panel makes no content", async () => {
  const user = userEvent.setup();
  let made = 0;
  function Counted() {
    const [open, setOpen] = useState(false);
    return (
      <PanelTrigger label="Columns" onOpenChange={setOpen} open={open}>
        {() => {
          made++;
          return <button type="button">Title</button>;
        }}
      </PanelTrigger>
    );
  }
  const view = render(<Counted />);
  try {
    expect(made).toBe(0);
    await user.click(screen.getByRole("button", { name: "Columns" }));
    expect(screen.getByRole("button", { name: "Title" })).toBeTruthy();
    expect(made).toBeGreaterThan(0);
    const drawn = made;
    await user.keyboard("{Escape}");
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    expect(made).toBe(drawn);
  } finally {
    view.unmount();
  }
});

test("the panel is on the page only while it is open, and the trigger names what it opens", async () => {
  const user = userEvent.setup();
  const view = render(<Host />);
  try {
    const trigger = screen.getByRole("button", { name: "Columns" });
    expect(trigger).toHaveAttribute("data-control", "panel-trigger");
    expect(trigger).toHaveAttribute("aria-haspopup", "dialog");
    expect(trigger).toHaveAttribute("aria-expanded", "false");
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();

    await user.click(trigger);
    expect(screen.getByRole("dialog", { name: "Columns" })).toBeTruthy();
    expect(trigger).toHaveAttribute("aria-expanded", "true");
  } finally {
    view.unmount();
  }
});

test("a panel with a frame of its own takes the new issue page's palette there, and no other panel does", async () => {
  const panel = (panelClassName?: string) => (
    <PanelTrigger
      label="Asked by"
      onOpenChange={() => undefined}
      open
      panelClassName={panelClassName}
    >
      {() => null}
    </PanelTrigger>
  );
  const view = render(<NoTooltips>{panel("w-80 border-page-hair bg-page-paper")}</NoTooltips>);
  const palette = async () => {
    await act(async () => undefined);
    return screen.getByRole("dialog").getAttribute("data-palette");
  };
  expect(await palette()).toBe("page");
  view.rerender(<NoTooltips>{panel()}</NoTooltips>);
  expect(await palette()).toBeNull();
  view.rerender(panel("w-80 border-line bg-surface"));
  expect(await palette()).toBeNull();
});

test("a panel with a frame of its own keeps the page's text size, and another panel has the popup's", async () => {
  const panel = (panelClassName?: string) => (
    <PanelTrigger
      label="Asked by"
      onOpenChange={() => undefined}
      open
      panelClassName={panelClassName}
    >
      {() => <p>Goes to: the claimant</p>}
    </PanelTrigger>
  );
  const sized = async () => {
    await act(async () => undefined);
    return screen.getByText("Goes to: the claimant").closest("[class*='text-']");
  };
  const view = render(panel("w-80 p-3"));
  expect(await sized()).toHaveClass("text-base");
  view.rerender(panel());
  expect(await sized()).toBe(screen.getByRole("dialog"));
  expect(await sized()).toHaveClass("text-sm");
});

test("a press tells the host to open, and the next one to close: the host owns which is open", async () => {
  const user = userEvent.setup();
  const presses: boolean[] = [];
  const view = render(
    <PanelTrigger label="Columns" onOpenChange={(next) => presses.push(next)} open={false}>
      {() => <span>Nothing here.</span>}
    </PanelTrigger>
  );
  try {
    await user.click(screen.getByRole("button", { name: "Columns" }));
    expect(presses).toEqual([true]);

    view.rerender(
      <PanelTrigger label="Columns" onOpenChange={(next) => presses.push(next)} open>
        {() => <span>Nothing here.</span>}
      </PanelTrigger>
    );
    expect(screen.getByRole("button", { name: "Columns" })).toHaveAttribute(
      "aria-expanded",
      "true"
    );
    await user.click(screen.getByRole("button", { name: "Columns" }));
    expect(presses).toEqual([true, false]);
  } finally {
    view.unmount();
  }
});

test("the close the panel is handed shuts it and leaves the reader on the trigger", async () => {
  const user = userEvent.setup();
  const view = render(<Host />);
  try {
    const trigger = screen.getByRole("button", { name: "Columns" });
    await user.click(trigger);
    await user.click(screen.getByRole("button", { name: "Done" }));
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    expect(trigger).toHaveFocus();
  } finally {
    view.unmount();
  }
});

test.each(COLUMN_PLACES)(
  "the close the panel is handed puts the reader back on the trigger drawn %s and leaves it in view, scrolling only where it was out of it",
  async (_place, at) => {
    const user = userEvent.setup();
    const view = render(<Host />);
    view.container.setAttribute("data-inbox-pane-scroller", "");
    const moves = watchMoves();
    try {
      const trigger = screen.getByRole("button", { name: "Columns" });
      await user.click(trigger);
      const column = layOutColumn(view.container, at);
      try {
        await user.click(screen.getByRole("button", { name: "Done" }));
        expect(trigger).toHaveFocus();
        expect(column.landing(trigger)).toEqual(landingFrom(at));
      } finally {
        column.restore();
      }
      expect(moves.focused.filter(({ target }) => target === trigger).at(-1)?.options).toEqual({
        preventScroll: true,
      });
    } finally {
      moves.restore();
      view.unmount();
    }
  }
);

test("outside the reading column the close the panel is handed puts the reader back on the trigger by the engine's own focus, writing no scroll", async () => {
  const user = userEvent.setup();
  const view = render(<Host />);
  const moves = watchMoves();
  try {
    const trigger = screen.getByRole("button", { name: "Columns" });
    await user.click(trigger);
    const column = layOutColumn(view.container, BELOW_VIEW_AT);
    try {
      const from = moves.focused.length;
      await user.click(screen.getByRole("button", { name: "Done" }));
      expect(trigger).toHaveFocus();
      expect(
        moves.focused
          .slice(from)
          .filter(({ target }) => target === trigger)
          .map(({ options }) => options)
      ).toEqual([undefined]);
      expect(column.landing(trigger).scrolled).toBe(false);
    } finally {
      column.restore();
    }
  } finally {
    moves.restore();
    view.unmount();
  }
});

test("a held trigger closes the panel it has open, and opens none while closed", async () => {
  const user = userEvent.setup();
  const view = render(<Host />);
  try {
    const trigger = screen.getByRole("button", { name: "Columns" });
    await user.click(trigger);
    expect(screen.getByRole("dialog", { name: "Columns" })).toBeTruthy();

    view.rerender(<Host held />);
    expect(trigger).toHaveAttribute("aria-disabled", "true");
    await user.click(trigger);
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    expect(trigger).toHaveAttribute("aria-expanded", "false");

    await user.click(trigger);
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    expect(trigger).toHaveAttribute("aria-expanded", "false");
    expect(trigger).toHaveFocus();
  } finally {
    view.unmount();
  }
});

function FocusKeepingRow() {
  const [open, setOpen] = useState(false);
  return (
    // biome-ignore lint/a11y/noStaticElementInteractions: nothing here is made interactive - the handler only keeps a press on the trigger inside it from moving the focus, as the view chooser's row does.
    <div
      onMouseDown={(event) => {
        if (event.target instanceof Node && event.currentTarget.contains(event.target)) {
          event.preventDefault();
        }
      }}
    >
      <PanelTrigger label="Columns" onOpenChange={setOpen} open={open}>
        {(close) => (
          <button onClick={close} type="button">
            Done
          </button>
        )}
      </PanelTrigger>
    </div>
  );
}

test("a press on the open trigger that moves no focus closes the panel with the focus on the trigger", async () => {
  const user = userEvent.setup();
  const view = render(<FocusKeepingRow />);
  try {
    const trigger = screen.getByRole("button", { name: "Columns" });
    await user.click(trigger);
    expect(screen.getByRole("button", { name: "Done" }), "the panel took no focus").toHaveFocus();
    await user.click(trigger);
    expect(screen.queryByRole("dialog"), "the press left the panel open").not.toBeInTheDocument();
    expect(trigger, "the press left the focus off the trigger").toHaveFocus();
  } finally {
    view.unmount();
  }
});

test("a count given is read on the trigger, the way a multi-select counts its picks", () => {
  const view = render(<Host count={2} />);
  try {
    expect(screen.getByRole("button", { name: "Columns · 2" })).toBeTruthy();
  } finally {
    view.unmount();
  }
});

test("with openOnArrow, Down and Up on the closed trigger open the panel, and on no other trigger", async () => {
  const user = userEvent.setup();
  const view = render(<Host openOnArrow />);
  try {
    const trigger = screen.getByRole("button", { name: "Columns" });
    for (const key of ["{ArrowDown}", "{ArrowUp}"]) {
      act(() => trigger.focus());
      await user.keyboard(key);
      expect(
        screen.queryByRole("dialog", { name: "Columns" }),
        `${key} opened no panel`
      ).toBeTruthy();
      await user.click(screen.getByRole("button", { name: "Done" }));
      expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    }

    view.rerender(<Host held openOnArrow />);
    act(() => trigger.focus());
    await user.keyboard("{ArrowDown}");
    expect(
      screen.queryByRole("dialog"),
      "Down opened a held trigger's panel"
    ).not.toBeInTheDocument();

    view.rerender(<Host />);
    act(() => trigger.focus());
    await user.keyboard("{ArrowDown}");
    expect(
      screen.queryByRole("dialog"),
      "Down opened a panel without openOnArrow"
    ).not.toBeInTheDocument();
  } finally {
    view.unmount();
  }
});

test("with openOnArrow, an input method's Down or Up opens nothing, and the plain one after it opens the panel", async () => {
  const user = userEvent.setup();
  const view = render(<Host openOnArrow />);
  try {
    const trigger = screen.getByRole("button", { name: "Columns" });
    for (const key of ["ArrowDown", "ArrowUp"]) {
      act(() => trigger.focus());
      expect(
        pressAsInputMethod(trigger, key, {
          beforePlain: () =>
            expect(
              screen.queryByRole("dialog"),
              `an input method's ${key} opened the panel`
            ).not.toBeInTheDocument(),
        })
      ).toEqual({ composing: true, plain: false, safari: true });
      expect(
        screen.queryByRole("dialog", { name: "Columns" }),
        `the plain ${key} opened no panel`
      ).toBeTruthy();
      await user.click(screen.getByRole("button", { name: "Done" }));
    }
  } finally {
    view.unmount();
  }
});

test("a title is the accessible name of both the trigger and the panel it opens", async () => {
  const user = userEvent.setup();
  const view = render(
    <PanelTrigger
      label={<span aria-hidden="true">▾</span>}
      onOpenChange={() => undefined}
      open={false}
      title="Filter Status"
    >
      {() => <span>Nothing here.</span>}
    </PanelTrigger>
  );
  try {
    expect(screen.getByRole("button", { name: "Filter Status" })).toBeTruthy();
    view.rerender(
      <PanelTrigger
        label={<span aria-hidden="true">▾</span>}
        onOpenChange={() => undefined}
        open
        title="Filter Status"
      >
        {() => <span>Nothing here.</span>}
      </PanelTrigger>
    );
    await user.click(screen.getByRole("button", { name: "Filter Status" }));
    expect(screen.getByRole("dialog", { name: "Filter Status" })).toBeTruthy();
  } finally {
    view.unmount();
  }
});

function MenuWithPanelItem() {
  const [open, setOpen] = useState(false);
  return (
    <div aria-label="More" role="menu">
      <PanelTrigger label="Save view" onOpenChange={setOpen} open={open} role="menuitem">
        {(close) => (
          <button onClick={close} type="button">
            Save
          </button>
        )}
      </PanelTrigger>
    </div>
  );
}

test("a trigger given the menuitem role is an item of its menu that opens its panel and takes the reader back", async () => {
  const user = userEvent.setup();
  const view = render(<MenuWithPanelItem />);
  try {
    const item = within(screen.getByRole("menu", { name: "More" })).getByRole("menuitem", {
      name: "Save view",
    });
    expect(item).toHaveAttribute("aria-haspopup", "dialog");
    expect(screen.queryByRole("button", { name: "Save view" })).toBeNull();
    await user.click(item);
    const panel = screen.getByRole("dialog", { name: "Save view" });
    await user.click(within(panel).getByRole("button", { name: "Save" }));
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    expect(item).toHaveFocus();
  } finally {
    view.unmount();
  }
});

function BarTrigger({ count, look }: { count?: number; look: BarLook }) {
  return (
    <PanelTrigger
      appearance={{ kind: "bar", look }}
      count={count}
      label="Filter"
      onOpenChange={() => undefined}
      open={false}
    >
      {() => <span>Nothing here.</span>}
    </PanelTrigger>
  );
}

test("in the bar's look the trigger is quiet at rest, on a tint with its count while the count is above zero, and its glyph alone with its count as a badge where the bar asks", () => {
  const view = render(<BarTrigger count={0} look={{}} />);
  try {
    const quiet = screen.getByRole("button", { name: "Filter" });
    expect(quiet.textContent).toBe("Filter");
    expect(quiet).toHaveClass("bg-transparent");
    expect(quiet).not.toHaveClass("border");

    view.rerender(<BarTrigger count={2} look={{}} />);
    const tinted = screen.getByRole("button", { name: "Filter · 2" });
    expect(tinted).not.toHaveClass("bg-transparent");
    for (const name of tableFilterActive.split(" ")) expect(tinted).toHaveClass(name);

    view.rerender(<BarTrigger count={2} look={{ icon: "funnel" }} />);
    const glyph = screen.getByRole("button", { name: "Filter · 2" });
    expect(glyph.querySelector("svg")).not.toBeNull();
    expect(glyph.textContent).toBe("2");
    view.rerender(
      <PanelTrigger
        appearance={{ kind: "bar", look: { icon: "funnel" } }}
        count={2}
        label="Filter"
        onOpenChange={() => undefined}
        open
      >
        {() => <span>Nothing here.</span>}
      </PanelTrigger>
    );
    expect(screen.getByRole("dialog", { name: "Filter" })).toBeTruthy();
  } finally {
    view.unmount();
  }
});

test("a trigger in the bar's look takes words alone for its label", () => {
  const rest = { children: () => null, onOpenChange: () => undefined, open: false };
  const inBar = { appearance: { kind: "bar", look: {} }, label: "Filter" } as const;
  const own: PanelTriggerProps = { ...rest, label: <b>Filter</b> };
  const words: PanelTriggerProps = { ...rest, ...inBar };
  // @ts-expect-error the bar's look draws words, so an element has no place in it
  const element: PanelTriggerProps = { ...rest, ...inBar, label: <b>Filter</b> };
  expect([own, words, element]).toHaveLength(3);
});

test("a trigger outside any bar keeps its own look, its count said at zero as well", () => {
  const view = render(<Host count={0} />);
  try {
    const trigger = screen.getByRole("button", { name: "Columns · 0" });
    expect(trigger).toHaveClass("border");
    expect(trigger).not.toHaveClass("bg-transparent");
  } finally {
    view.unmount();
  }
});

function ShrinkingPanel({ names }: { names: readonly string[] }) {
  const [open, setOpen] = useState(false);
  const [left, setLeft] = useState(names);
  return (
    <PanelTrigger label="Filter" onOpenChange={setOpen} open={open}>
      {() =>
        left.map((name) => (
          <button
            key={name}
            onClick={() => setLeft((all) => all.filter((other) => other !== name))}
            type="button"
          >
            {name}
          </button>
        ))
      }
    </PanelTrigger>
  );
}

test("a control that takes itself out of an open panel hands the focus to the next control in it, then the one before it, then the panel itself", async () => {
  const user = userEvent.setup();
  const view = render(<ShrinkingPanel names={["Project", "Status", "Author"]} />);
  try {
    await user.click(screen.getByRole("button", { name: "Filter" }));
    const panel = screen.getByRole("dialog", { name: "Filter" });
    act(() => within(panel).getByRole("button", { name: "Project" }).focus());
    await user.keyboard("{Enter}");
    expect(within(panel).queryByRole("button", { name: "Project" })).toBeNull();
    expect(within(panel).getByRole("button", { name: "Status" })).toHaveFocus();
    act(() => within(panel).getByRole("button", { name: "Author" }).focus());
    await user.keyboard("{Enter}");
    expect(within(panel).getByRole("button", { name: "Status" })).toHaveFocus();
    await user.keyboard("{Enter}");
    expect(panel).toHaveFocus();
    await user.keyboard("{Escape}");
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Filter" })).toHaveFocus();
  } finally {
    view.unmount();
  }
});

function BlockPanel() {
  const [open, setOpen] = useState(false);
  const [left, setLeft] = useState(["Project", "Status", "Author", "Owner"]);
  return (
    <PanelTrigger label="Filter" onOpenChange={setOpen} open={open}>
      {() =>
        left.map((name) => (
          <button
            key={name}
            onClick={() =>
              setLeft((all) =>
                name === "Owner" ? all.slice(0, -2) : all.filter((o) => o !== name)
              )
            }
            type="button"
          >
            {name}
          </button>
        ))
      }
    </PanelTrigger>
  );
}

test("a block of controls taken out of an open panel hands the focus to the control before the block", async () => {
  const user = userEvent.setup();
  const view = render(<BlockPanel />);
  try {
    await user.click(screen.getByRole("button", { name: "Filter" }));
    const panel = screen.getByRole("dialog", { name: "Filter" });
    act(() => within(panel).getByRole("button", { name: "Owner" }).focus());
    await user.keyboard("{Enter}");
    expect(within(panel).queryByRole("button", { name: "Author" })).toBeNull();
    expect(within(panel).getByRole("button", { name: "Status" })).toHaveFocus();
  } finally {
    view.unmount();
  }
});

function PanelWithMenu() {
  const [open, setOpen] = useState(false);
  const [menuOpen, setMenuOpen] = useState(false);
  const [picked, setPicked] = useState(false);
  return (
    <PanelTrigger label="Filter" onOpenChange={setOpen} open={open}>
      {() => (
        <>
          {picked ? null : (
            <PanelTrigger label="Project" onOpenChange={setMenuOpen} open={menuOpen}>
              {() => (
                <button onClick={() => setPicked(true)} type="button">
                  CORE
                </button>
              )}
            </PanelTrigger>
          )}
          <button type="button">Author</button>
        </>
      )}
    </PanelTrigger>
  );
}

test("a menu inside the panel that goes with the focus in its own list hands the focus to the control now at its trigger's place", async () => {
  const user = userEvent.setup();
  const view = render(<PanelWithMenu />);
  try {
    await user.click(screen.getByRole("button", { name: "Filter" }));
    const panel = screen.getByRole("dialog", { name: "Filter" });
    act(() => within(panel).getByRole("button", { name: "Project" }).focus());
    await user.keyboard("{Enter}");
    const menu = screen.getByRole("dialog", { name: "Project" });
    expect(within(menu).getByRole("button", { name: "CORE" })).toHaveFocus();
    await user.keyboard("{Enter}");
    expect(screen.queryByRole("dialog", { name: "Project" })).not.toBeInTheDocument();
    expect(within(panel).getByRole("button", { name: "Author" })).toHaveFocus();
  } finally {
    view.unmount();
  }
});

function ProjectFilterRow({ answers }: { readonly answers: (() => void)[] }) {
  const [open, setOpen] = useState(false);
  const [listOpen, setListOpen] = useState(false);
  const [picked, setPicked] = useState<readonly string[]>(["PANE", "ZZZ"]);
  const pick = (next: readonly string[]) => {
    const answered = holdHandOff();
    answers.push(() => {
      setPicked(next);
      answered();
    });
  };
  return (
    <ControlRow
      chips={picked.map((project) => ({
        label: `Project: ${project}`,
        remove: () => pick(picked.filter((other) => other !== project)),
      }))}
      trigger={{
        children: () => (
          <>
            <button type="button">Blocked on you</button>
            <MultiSelect
              emptyMessage="No matching project."
              label="Project"
              onChange={pick}
              onOpenChange={setListOpen}
              open={listOpen}
              options={["PANE", ...picked.filter((project) => project !== "PANE")]}
              searchLabel="Search project"
              selected={picked}
              triggerAriaLabel="Filter by project"
            />
          </>
        ),
        onOpenChange: setOpen,
        open,
        stacked: true,
      }}
    />
  );
}

async function openProjectList(user: UserEvent): Promise<void> {
  await user.click(screen.getByRole("button", { name: "Filter" }));
  const panel = screen.getByRole("dialog", { name: "Filter" });
  await user.click(within(panel).getByRole("button", { name: "Filter by project" }));
}

function recordFocusMoves(): () => string[] {
  const moves: string[] = [];
  const note = (event: FocusEvent) => {
    const { target } = event;
    if (target instanceof Element) {
      moves.push(target.getAttribute("aria-label") ?? target.textContent ?? "");
    }
  };
  document.addEventListener("focusin", note);
  return () => {
    document.removeEventListener("focusin", note);
    return moves;
  };
}

test("a focused option its unpick takes out of a list the panel portals out hands the focus to the list's search box in the commit that takes it away", async () => {
  const user = userEvent.setup();
  const landed: Record<string, readonly string[]> = {};
  for (const key of ["{Enter}", " "]) {
    const answers: (() => void)[] = [];
    const view = render(<ProjectFilterRow answers={answers} />);
    try {
      await openProjectList(user);
      const search = screen.getByRole("combobox", { name: "Search project" });
      const zzz = screen.getByRole("option", { name: "ZZZ" });
      act(() => zzz.focus());
      await user.keyboard(key);
      expect(answers.length, "the unpick of ZZZ was not handed to the host").toBe(1);
      expect(zzz, "the press's own commit moved the focus off the row it kept").toHaveFocus();
      const moves = recordFocusMoves();
      act(() => answers.shift()?.());
      landed[key] = moves();
      expect(zzz.isConnected, "the answer did not take ZZZ's row away").toBe(false);
      expect(screen.getByRole("listbox", { name: "Project options" })).toBeInTheDocument();
      expect(search, "the focus did not end in the list's search box").toHaveFocus();
    } finally {
      view.unmount();
      disarm();
    }
  }
  expect(landed).toEqual({ " ": ["Search project"], "{Enter}": ["Search project"] });
});

test("a chip taken off the row hands the focus to the chip before it, with the panel shut or its list holding the focus", async () => {
  const user = userEvent.setup();
  const landed: Record<string, readonly string[]> = {};
  for (const way of ["the panel shut", "the panel's list on ZZZ's row"] as const) {
    const answers: (() => void)[] = [];
    const view = render(<ProjectFilterRow answers={answers} />);
    try {
      const chip = screen.getByRole("button", { name: "Remove Project: ZZZ filter" });
      if (way === "the panel shut") {
        act(() => chip.focus());
        await user.keyboard("{Enter}");
      } else {
        await openProjectList(user);
        const zzz = screen.getByRole("option", { name: "ZZZ" });
        act(() => zzz.focus());
        await user.click(chip);
        expect(screen.queryByRole("dialog", { name: "Filter" })).not.toBeInTheDocument();
      }
      expect(answers.length, "the chip's removal was not handed to the host").toBe(1);
      const moves = recordFocusMoves();
      act(() => answers.shift()?.());
      landed[way] = moves();
      expect(chip.isConnected, "the answer did not take ZZZ's chip away").toBe(false);
      expect(screen.getByRole("button", { name: "Remove Project: PANE filter" })).toHaveFocus();
    } finally {
      view.unmount();
      disarm();
    }
  }
  expect(landed).toEqual({
    "the panel shut": ["Remove Project: PANE filter"],
    "the panel's list on ZZZ's row": ["Remove Project: PANE filter"],
  });
});

function PanelInDialog({ children }: { children: ReactNode }) {
  const [open, setOpen] = useState(false);
  return (
    <>
      <button type="button">Behind the dialog</button>
      <div aria-label="Search" aria-modal="true" role="dialog">
        <PanelTrigger label="Filter" onOpenChange={setOpen} open={open}>
          {() => children}
        </PanelTrigger>
        <button type="button">After the trigger</button>
      </div>
    </>
  );
}

test("Tab past the panel's last control closes it and puts the reader on its trigger, whose next Tab goes on in the dialog", async () => {
  const user = userEvent.setup();
  const view = render(
    <PanelInDialog>
      <button type="button">Project</button>
      <button type="button">Updated since</button>
    </PanelInDialog>
  );
  try {
    const trigger = screen.getByRole("button", { name: "Filter" });
    await user.click(trigger);
    const panel = screen.getByRole("dialog", { name: "Filter" });
    expect(within(panel).getByRole("button", { name: "Project" })).toHaveFocus();
    await user.tab();
    expect(within(panel).getByRole("button", { name: "Updated since" })).toHaveFocus();
    await user.tab();
    expect(screen.queryByRole("dialog", { name: "Filter" })).not.toBeInTheDocument();
    expect(trigger).toHaveAttribute("aria-expanded", "false");
    expect(trigger).toHaveFocus();
    await user.tab();
    expect(screen.getByRole("button", { name: "After the trigger" })).toHaveFocus();
  } finally {
    view.unmount();
  }
});

test("Shift+Tab past the panel's first control closes it and puts the reader on its trigger", async () => {
  const user = userEvent.setup();
  const view = render(
    <PanelInDialog>
      <button type="button">Project</button>
      <button type="button">Updated since</button>
    </PanelInDialog>
  );
  try {
    const trigger = screen.getByRole("button", { name: "Filter" });
    await user.click(trigger);
    const panel = screen.getByRole("dialog", { name: "Filter" });
    expect(within(panel).getByRole("button", { name: "Project" })).toHaveFocus();
    await user.tab({ shift: true });
    expect(screen.queryByRole("dialog", { name: "Filter" })).not.toBeInTheDocument();
    expect(trigger).toHaveFocus();
  } finally {
    view.unmount();
  }
});

test("a group of radios is one Tab stop: Tab from the chosen radio of the panel's last group closes it", async () => {
  const user = userEvent.setup();
  const view = render(
    <PanelInDialog>
      <fieldset>
        <legend>Thread order</legend>
        <label>
          <input defaultChecked name="order" type="radio" value="oldest" />
          Oldest first
        </label>
        <label>
          <input name="order" type="radio" value="newest" />
          Newest first
        </label>
      </fieldset>
    </PanelInDialog>
  );
  try {
    const trigger = screen.getByRole("button", { name: "Filter" });
    await user.click(trigger);
    const oldest = screen.getByRole("radio", { name: "Oldest first" });
    act(() => oldest.focus());
    await user.tab();
    expect(screen.queryByRole("dialog", { name: "Filter" })).not.toBeInTheDocument();
    expect(trigger).toHaveFocus();
  } finally {
    view.unmount();
  }
});

test("opening a panel puts the focus on its first control that takes the focus, else on the panel", async () => {
  const user = userEvent.setup();
  const view = render(
    <PanelInDialog>
      <button disabled type="button">
        Saved views
      </button>
      <a href="/help">How filters work</a>
    </PanelInDialog>
  );
  try {
    await user.click(screen.getByRole("button", { name: "Filter" }));
    expect(screen.getByRole("link", { name: "How filters work" })).toHaveFocus();
  } finally {
    view.unmount();
  }
  const prose = render(
    <PanelInDialog>
      <p>No filter applies to this list.</p>
    </PanelInDialog>
  );
  try {
    await user.click(screen.getByRole("button", { name: "Filter" }));
    expect(screen.getByRole("dialog", { name: "Filter" })).toHaveFocus();
  } finally {
    prose.unmount();
  }
});
