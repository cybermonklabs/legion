import { expect, mock, test } from "bun:test";
import { type ColumnDef, getCoreRowModel, useReactTable } from "@tanstack/react-table";
import { act, render, screen, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { type ReactNode, useState } from "react";
import { MemoryRouter, useLocation } from "react-router-dom";

import { controlBar, layOutBar, layOutLine, withCss, wordsOf } from "../../__tests__/chips-line";
import { precedes } from "../../__tests__/document-order";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { watchMoves } from "../../__tests__/laid-out-rows";
import { expectSameElements } from "../../__tests__/same-elements";
import {
  installResizeObserver,
  type WatchedScroll,
  watchScrolls,
} from "../../__tests__/scroll-box";
import { tableFilterActive } from "../../theme/classes";
import type { BarActionProps } from "../BarAction";
import { ColumnsMenu } from "../ColumnsMenu";
import { CONTROL, controlIn } from "../control-names";
import type { DisplayMenuSection } from "../DisplayMenu";
import type { FilterChip } from "../filter-chips";
import { pressArmed } from "../focus-place";
import { MultiSelect } from "../MultiSelect";
import { armBarFor } from "../narrow-bar";
import {
  ControlRow,
  type ControlRowProps,
  PhoneRowMain,
  PhoneRowSearch,
  usePhoneRowControls,
} from "./ControlRow";

const HEIGHT_RULE_CSS =
  ".flex{display:flex}.flex-col{flex-direction:column}.flex-wrap{flex-wrap:wrap}.flex-nowrap{flex-wrap:nowrap}.shrink-0{flex-shrink:0}.flex-1{flex:1 1 0%}.min-w-0{min-width:0}.gap-2{gap:0.5rem}.overflow-x-auto{overflow-x:auto}" +
  String.raw`.\[\&\>\*\]\:shrink-0>*{flex-shrink:0}`;

const FUTURE = { v7_relativeSplatPath: true, v7_startTransition: true } as const;

function row(): HTMLElement {
  return controlBar("the page");
}

function chip(name: string): HTMLElement {
  return screen.getByRole("button", { name: `Remove ${name} filter` });
}

function queryChip(name: string): HTMLElement | null {
  return screen.queryByRole("button", { name: `Remove ${name} filter` });
}

function focusName(): string | null {
  const focused = document.activeElement;
  return focused === null || focused === document.body
    ? "the page"
    : focused.getAttribute("aria-label");
}

function lineChips(): string[] {
  const strip = document.querySelector("[data-chip-strip]");
  return Array.from(strip?.children ?? [], wordsOf);
}

function panelChips(name: string): string[] {
  return within(screen.getByRole("dialog", { name })).getAllByRole("button").map(wordsOf);
}

interface Deploy {
  readonly id: string;
  readonly service: string;
}

const DEPLOY_COLUMNS: ColumnDef<Deploy>[] = [
  { accessorFn: (deploy) => deploy.service, header: "Service", id: "service" },
];

const NO_DEPLOYS: Deploy[] = [];

const SORT: DisplayMenuSection = {
  id: "sort",
  label: "Sort by",
  onChange: () => undefined,
  options: [
    { label: "Newest", value: "newest" },
    { label: "Oldest", value: "oldest" },
  ],
  value: "newest",
};

const ICON = "funnel";

const PLACEHOLDER = "Issue, title, question or author";

function pressAction(label: string, more: Partial<BarActionProps> = {}): BarActionProps {
  return { icon: ICON, label, onPress: () => undefined, ...more };
}

function saveView(onPress: () => void = () => undefined): BarActionProps {
  return {
    icon: ICON,
    label: "Save view",
    onPress,
    panel: (close) => (
      <button onClick={close} type="button">
        Save
      </button>
    ),
  };
}

function Bar({
  narrowings = ["Type: Question"],
  ...props
}: Partial<ControlRowProps<Deploy>> & { readonly narrowings?: readonly string[] }): ReactNode {
  const [on, setOn] = useState(narrowings);
  const [filterOpen, setFilterOpen] = useState(false);
  const [displayOpen, setDisplayOpen] = useState(false);
  const [hintOpen, setHintOpen] = useState(false);
  const table = useReactTable({
    columns: DEPLOY_COLUMNS,
    data: NO_DEPLOYS,
    getCoreRowModel: getCoreRowModel(),
  });
  return (
    <MemoryRouter future={FUTURE}>
      <ControlRow<Deploy>
        actions={[
          saveView(),
          pressAction("New document"),
          pressAction("Mark all read", { more: true }),
        ]}
        chips={on.map((label) => ({
          label,
          remove: () => setOn((left) => left.filter((other) => other !== label)),
        }))}
        clear={on.length === 0 ? undefined : () => setOn([])}
        columns={{ columns: table.getAllLeafColumns(), Menu: ColumnsMenu }}
        display={{
          label: "View",
          onOpenChange: setDisplayOpen,
          open: displayOpen,
          sections: [SORT],
        }}
        hint={{
          children: () => <p>What this view lists.</p>,
          label: "i",
          onOpenChange: setHintOpen,
          open: hintOpen,
          title: "About this view",
        }}
        main={{ icon: ICON, label: "New message", onPress: () => undefined }}
        search={{
          label: "Search asks",
          onChange: () => undefined,
          placeholder: PLACEHOLDER,
          value: "",
        }}
        switch={{
          label: "Inbox section",
          onChange: () => undefined,
          parts: [
            { label: "All", value: "all" },
            { count: 2, label: "Blocked on you", value: "needs-you" },
          ],
          value: "all",
        }}
        trigger={{
          children: () => <p>The fields.</p>,
          count: on.length,
          onOpenChange: setFilterOpen,
          open: filterOpen,
          stacked: true,
        }}
        {...props}
      />
    </MemoryRouter>
  );
}

async function openMore(user: UserEvent): Promise<{ items: string[]; menu: HTMLElement }> {
  await user.click(within(row()).getByRole("button", { name: "More" }));
  const menu = screen.getByRole("menu", { name: "More" });
  const items = Array.from(
    menu.querySelectorAll<HTMLElement>('[role="menuitem"], [role="menuitemcheckbox"]'),
    (item) => item.getAttribute("aria-label") ?? (item.textContent ?? "").replace("✓", "")
  );
  return { items, menu };
}

function controlNames(): string[] {
  return Array.from(row().querySelectorAll<HTMLElement>("a[href], button, input"), (control) => {
    const label = control.getAttribute("aria-label");
    return label ?? (control.textContent ?? "").trim();
  });
}

function resizeWindow(width: number): () => void {
  const { happyDOM } = window as unknown as {
    happyDOM: { setViewport(size: { width: number }): void };
  };
  const was = window.innerWidth;
  act(() => happyDOM.setViewport({ width }));
  return () => act(() => happyDOM.setViewport({ width: was }));
}

test("it draws More only while it holds an action", () => {
  const view = render(<Bar actions={[]} />);
  try {
    expect(controlIn(document, CONTROL.moreMenu)).toBeNull();
    view.rerender(<Bar actions={[pressAction("New document")]} />);
    expect(within(row()).getByRole("button", { name: "New document" })).toHaveAttribute(
      "data-control",
      "bar-action"
    );
    expect(controlIn(document, CONTROL.moreMenu)).toBeNull();
    view.rerender(<Bar actions={[pressAction("Mark all read", { more: true })]} />);
    expect(within(row()).getByRole("button", { name: "More" })).toHaveAttribute(
      "data-control",
      "more-menu"
    );
    view.rerender(<Bar actions={[]} />);
    expect(controlIn(document, CONTROL.moreMenu)).toBeNull();
  } finally {
    view.unmount();
  }
});

test("by touch a bar with press room has each slot as high as the design's press square, and a bar without it keeps the height of its controls", () => {
  const slotOf = (name: string) =>
    within(row()).getByRole("button", { name }).parentElement ?? document.body;
  const kept = render(<Bar actions={[]} main={pressAction("New document")} />);
  expect(slotOf("New document").dataset.rowSlot).toBe("");
  expect(slotOf("New document").classList.contains("any-pointer-coarse:min-h-11")).toBe(false);
  kept.unmount();
  const view = render(<Bar actions={[]} main={pressAction("New thread")} pressRoom />);
  try {
    expect(slotOf("New thread").dataset.rowSlot).toBe("");
    expect(slotOf("New thread").classList.contains("any-pointer-coarse:min-h-11")).toBe(true);
    expect(slotOf("New thread").classList.contains("items-center")).toBe(true);
  } finally {
    view.unmount();
  }
});

test("an action the page keeps in More is an item of More at every width", async () => {
  const user = userEvent.setup();
  for (const width of [1280, 640, 390]) {
    const restore = layOutBar({ width });
    const view = render(
      <Bar actions={[pressAction("Mark all read", { more: true })]} narrowings={[]} />
    );
    try {
      expect(within(row()).queryByRole("button", { name: "Mark all read" })).toBeNull();
      expect((await openMore(user)).items).toEqual(["Mark all read"]);
    } finally {
      view.unmount();
      restore();
    }
  }
});

test("below 640 px of the bar's width every action is an item of More", async () => {
  const user = userEvent.setup();
  const sizes = installResizeObserver();
  const bar = { width: 1280 };
  const restore = layOutBar(bar);
  const view = render(
    <Bar actions={[pressAction("New document"), pressAction("Mark all read", { more: true })]} />
  );
  try {
    expect(within(row()).getByRole("button", { name: "New document" })).toBeTruthy();
    expect((await openMore(user)).items).toEqual(["Mark all read"]);
    await user.keyboard("{Escape}");
    bar.width = 639;
    sizes.resize();
    expect(within(row()).queryByRole("button", { name: "New document" })).toBeNull();
    expect((await openMore(user)).items).toEqual(["New document", "Mark all read"]);
  } finally {
    view.unmount();
    restore();
    sizes.restore();
  }
});

test("with the narrow display rule, the display menu is an item of More at 639 px and in its own slot at 640 px", async () => {
  const user = userEvent.setup();
  const sizes = installResizeObserver();
  const bar = { width: 639 };
  const restore = layOutBar(bar);
  const view = render(
    <Bar actions={[pressAction("Mark all read", { more: true })]} narrowDisplayInMore />
  );
  try {
    expect(within(row()).queryByRole("button", { name: "View" })).toBeNull();
    const { items, menu } = await openMore(user);
    expect(items).toEqual(["View", "Mark all read"]);
    const display = within(menu).getByRole("menuitem", { name: "View" });
    expect(display).toHaveAttribute("data-control", "display-menu");
    await user.click(display);
    expect(screen.getByRole("dialog", { name: "View" })).toBeTruthy();
    expect(screen.getByRole("menu", { name: "More" })).toBeTruthy();
    await user.keyboard("{Escape}");
    await user.keyboard("{Escape}");

    bar.width = 640;
    sizes.resize();
    const own = within(row()).getByRole("button", { name: "View" });
    expect(own).toHaveAttribute("data-control", "display-menu");
    expect(own.closest('[role="menu"]')).toBeNull();
    expect((await openMore(user)).items).toEqual(["Mark all read"]);
    await user.keyboard("{Escape}");

    view.rerender(<Bar actions={[]} narrowDisplayInMore />);
    expect(controlIn(document, CONTROL.moreMenu)).toBeNull();
    bar.width = 639;
    sizes.resize();
    expect((await openMore(user)).items).toEqual(["View"]);
  } finally {
    view.unmount();
    restore();
    sizes.restore();
  }
});

test("a bar with filters and no search box takes the narrow form at 733 px, and with one the wide form", async () => {
  const restore = layOutBar({ width: 733 });
  const bar = {
    actions: [pressAction("Mark all read", { more: true })],
    narrowDisplayInMore: true,
  };
  const view = render(<Bar {...bar} search={undefined} />);
  try {
    const inRow = within(row());
    expect(lineChips()).toEqual([]);
    expect(inRow.queryByRole("button", { name: /more filter/ })).toBeNull();
    expect(inRow.queryByRole("button", { name: "View" })).toBeNull();
    expect((await openMore(userEvent.setup())).items).toEqual(["View", "Mark all read"]);

    view.rerender(<Bar {...bar} />);
    expect(lineChips()).toEqual(["Type: Question"]);
    expect(inRow.getByRole("button", { name: "View" })).toBeVisible();
  } finally {
    view.unmount();
    restore();
  }
});

test("a bar with no search box keeps the narrow form at 733 px while no filter is on", async () => {
  const restore = layOutBar({ width: 733 });
  const view = render(
    <Bar
      actions={[pressAction("Mark all read", { more: true })]}
      narrowDisplayInMore
      narrowings={[]}
      search={undefined}
    />
  );
  try {
    expect(within(row()).queryByRole("button", { name: "View" })).toBeNull();
    expect((await openMore(userEvent.setup())).items).toEqual(["View", "Mark all read"]);
  } finally {
    view.unmount();
    restore();
  }
});

test("with the narrow display rule, an open display menu closes as the window narrows the bar and hands the focus to More", async () => {
  const user = userEvent.setup();
  const sizes = installResizeObserver();
  const bar = { width: 1280 };
  const restore = layOutBar(bar);
  const view = render(
    <Bar actions={[pressAction("Mark all read", { more: true })]} narrowDisplayInMore />
  );
  let restoreWindow = () => {};
  try {
    await user.click(within(row()).getByRole("button", { name: "View" }));
    expect(screen.getByRole("dialog", { name: "View" })).toBeTruthy();
    bar.width = 639;
    restoreWindow = resizeWindow(window.innerWidth - 400);
    sizes.resize();
    expect(screen.queryByRole("dialog", { name: "View" })).toBeNull();
    expect(within(row()).queryByRole("button", { name: "View" })).toBeNull();
    expect(within(row()).getByRole("button", { name: "More" })).toHaveFocus();
    const { menu } = await openMore(user);
    expect(within(menu).getByRole("menuitem", { name: "View" })).toHaveAttribute(
      "aria-expanded",
      "false"
    );
    expect(screen.queryByRole("dialog", { name: "View" })).toBeNull();
  } finally {
    view.unmount();
    restoreWindow();
    restore();
    sizes.restore();
  }
});

test("with the narrow display rule, a display menu open in More stays open as the bar widens, More closes, and Escape goes to the menu's own button", async () => {
  const user = userEvent.setup();
  const sizes = installResizeObserver();
  const bar = { width: 639 };
  const restore = layOutBar(bar);
  const view = render(
    <Bar actions={[pressAction("Mark all read", { more: true })]} narrowDisplayInMore />
  );
  try {
    const { menu } = await openMore(user);
    await user.click(within(menu).getByRole("menuitem", { name: "View" }));
    bar.width = 640;
    sizes.resize();
    expect(screen.queryByRole("menu", { name: "More" })).toBeNull();
    const panel = screen.getByRole("dialog", { name: "View" });
    expect(panel).toContainElement(document.activeElement as HTMLElement);
    await user.keyboard("{Escape}");
    expect(screen.queryByRole("dialog", { name: "View" })).toBeNull();
    expect(within(row()).getByRole("button", { name: "View" })).toHaveFocus();
  } finally {
    view.unmount();
    restore();
    sizes.restore();
  }
});

function OpenDisplayBar({ sort }: { sort: DisplayMenuSection }): ReactNode {
  const [open, setOpen] = useState(true);
  return (
    <Bar
      actions={[pressAction("Mark all read", { more: true })]}
      display={{ label: "View", onOpenChange: setOpen, open, sections: [sort] }}
      narrowDisplayInMore
    />
  );
}

const OLDEST_ONLY: DisplayMenuSection = {
  ...SORT,
  options: SORT.options.filter((option) => option.value === "oldest"),
  value: "oldest",
};

test("with the narrow display rule, a focus a live update took out of the open display menu stays on the page's body as the bar narrows and the menu closes", () => {
  const sizes = installResizeObserver();
  const bar = { width: 1280 };
  const restore = layOutBar(bar);
  const view = render(<OpenDisplayBar sort={SORT} />);
  try {
    const panel = screen.getByRole("dialog", { name: "View" });
    act(() => within(panel).getByRole("radio", { name: "Newest" }).focus());
    view.rerender(<OpenDisplayBar sort={OLDEST_ONLY} />);
    expect(within(panel).queryByRole("radio", { name: "Newest" })).toBeNull();
    expect(document.activeElement).toBe(document.body);
    bar.width = 639;
    sizes.resize();
    expect(within(row()).queryByRole("button", { name: "View" })).toBeNull();
    expect(screen.queryByRole("dialog", { name: "View" })).toBeNull();
    expect(document.activeElement).toBe(document.body);
  } finally {
    view.unmount();
    restore();
    sizes.restore();
  }
});

test("with the narrow display rule, a focus in the open display menu stays on the page's body as the bar alone narrows, with no viewport change and no press, and the menu closes", () => {
  const sizes = installResizeObserver();
  const bar = { width: 1280 };
  const restore = layOutBar(bar);
  const view = render(<OpenDisplayBar sort={SORT} />);
  try {
    const viewport = window.innerWidth;
    const newest = within(screen.getByRole("dialog", { name: "View" })).getByRole("radio", {
      name: "Newest",
    });
    act(() => newest.focus());
    expect(newest).toHaveFocus();
    bar.width = 639;
    sizes.resize();
    expect(window.innerWidth).toBe(viewport);
    expect(within(row()).queryByRole("button", { name: "View" })).toBeNull();
    expect(screen.queryByRole("dialog", { name: "View" })).toBeNull();
    expect(document.activeElement).toBe(document.body);
  } finally {
    view.unmount();
    restore();
    sizes.restore();
  }
});

test("below 640 px Filter, the display menu, More and the main action show their glyphs alone and keep their names, and the switch keeps its labels", () => {
  const restore = layOutBar({ width: 390 });
  const view = render(<Bar />);
  try {
    for (const [name, words] of [
      ["Filter · 1", "1"],
      ["View", ""],
      ["More", ""],
      ["New message", ""],
    ] as const) {
      const button = within(row()).getByRole("button", { name });
      expect(button.querySelector("svg")).not.toBeNull();
      expect(button.textContent).toBe(words);
    }
    const segments = screen.getByRole("group", { name: "Inbox section" });
    expect(
      within(segments)
        .getAllByRole("button")
        .map((part) => part.textContent)
    ).toEqual(["All", "Blocked on you 2"]);
  } finally {
    view.unmount();
    restore();
  }
});

test("below 640 px a part of the switch given a short label draws it, and keeps its name", () => {
  const sizes = installResizeObserver();
  const bar = { width: 1280 };
  const restore = layOutBar(bar);
  const title = "Blocked on you: 2 items, oldest 2 days";
  const view = render(
    <Bar
      switch={{
        label: "Inbox section",
        onChange: () => undefined,
        parts: [
          { label: "All", short: "All", value: "all" },
          { count: 2, label: "Blocked on you", short: "You", title, value: "needs-you" },
        ],
        value: "all",
      }}
    />
  );
  const parts = () =>
    within(screen.getByRole("group", { name: "Inbox section" }))
      .getAllByRole("button")
      .map((part) => [part.textContent, part.getAttribute("aria-label") ?? part.textContent]);
  try {
    expect(parts()).toEqual([
      ["All", "All"],
      ["Blocked on you 2", title],
    ]);
    bar.width = 639;
    sizes.resize();
    expect(parts()).toEqual([
      ["All", "All"],
      ["You · 2", title],
    ]);
  } finally {
    view.unmount();
    restore();
    sizes.restore();
  }
});

test("an action given a refusal is drawn refused with its refusal shown, and a press on it does nothing", async () => {
  const user = userEvent.setup();
  const onPress = mock(() => {});
  const refused = pressAction("New document", {
    onPress,
    refusal: { id: "closed-refusal", words: "This issue is closed." },
  });
  for (const width of [1280, 390]) {
    const restore = layOutBar({ width });
    const view = render(
      <>
        <Bar actions={[refused]} />
        <p id="closed-refusal">This issue is closed.</p>
      </>
    );
    try {
      let control: HTMLElement;
      if (width === 1280) {
        control = within(row()).getByRole("button", { name: "New document" });
        expect(control).toHaveAttribute("title", "This issue is closed.");
      } else {
        control = within((await openMore(user)).menu).getByRole("menuitem", {
          name: "New document",
        });
        expect(control).toHaveTextContent("This issue is closed.");
      }
      expect(control).toHaveAttribute("aria-disabled", "true");
      expect(control).toHaveAccessibleDescription("This issue is closed.");
      await user.click(control);
      expect(onPress).not.toHaveBeenCalled();
    } finally {
      view.unmount();
      restore();
    }
  }
});

test('an action given a panel opens that panel, with data-control="view-panel"', async () => {
  const user = userEvent.setup();
  for (const width of [1280, 390]) {
    const restore = layOutBar({ width });
    const opened = mock(() => {});
    const view = render(<Bar actions={[saveView(opened)]} />);
    try {
      const trigger =
        width === 1280
          ? within(row()).getByRole("button", { name: "Save view" })
          : within((await openMore(user)).menu).getByRole("menuitem", { name: "Save view" });
      expect(trigger).toHaveAttribute("data-control", "view-panel");
      expect(trigger).toHaveAttribute("aria-haspopup", "dialog");
      await user.click(trigger);
      expect(opened).toHaveBeenCalledTimes(1);
      const panel = screen.getByRole("dialog", { name: "Save view" });
      await user.click(within(panel).getByRole("button", { name: "Save" }));
      expect(screen.queryByRole("dialog", { name: "Save view" })).toBeNull();
      expect(trigger).toHaveFocus();
    } finally {
      view.unmount();
      restore();
    }
  }
});

test("a chip given a link draws the link beside the chip's remove control and outside it", async () => {
  const user = userEvent.setup();
  const remove = mock(() => {});
  const chips: FilterChip[] = [
    {
      label: "Asks from Planner",
      link: { label: "Open live conversation with Planner", to: "/agents/planner/live" },
      remove,
    },
  ];
  const view = render(<Bar chips={chips} />);
  try {
    const own = chip("Asks from Planner");
    const link = screen.getByRole("link", { name: "Open live conversation with Planner" });
    expect(link).toHaveAttribute("href", "/agents/planner/live");
    expect(own.contains(link)).toBe(false);
    expect(link.contains(own)).toBe(false);
    const lineChipOf = (element: Element) => element.closest("[data-chip-strip] > *");
    expect(lineChipOf(own)).not.toBeNull();
    expect(lineChipOf(link)).toBe(lineChipOf(own));
    expect(precedes(own, link)).toBe(true);
    await user.click(own);
    expect(remove).toHaveBeenCalledTimes(1);
  } finally {
    view.unmount();
  }
});

test("the hint slot draws its trigger inside the bar, as a view-panel trigger", async () => {
  const user = userEvent.setup();
  const view = render(<Bar />);
  try {
    const hint = within(row()).getByRole("button", { name: "About this view" });
    expect(hint).toHaveAttribute("data-control", "view-panel");
    expect(hint).toHaveAttribute("aria-haspopup", "dialog");
    expect(hint).toHaveClass("bg-transparent");
    await user.click(hint);
    const panel = screen.getByRole("dialog", { name: "About this view" });
    expect(within(panel).getByText("What this view lists.")).toBeTruthy();
  } finally {
    view.unmount();
  }
});

function BoardBar({ onIcebox }: { onIcebox: () => void }): ReactNode {
  const [icebox, setIcebox] = useState(false);
  return (
    <Bar
      actions={[
        pressAction("Show Icebox", {
          checked: icebox,
          onPress: () => {
            onIcebox();
            setIcebox((shown) => !shown);
          },
        }),
        pressAction("Lanes", { checked: true }),
      ]}
    />
  );
}

test("an item of More given a checked state is a check item (menuitemcheckbox) that shows its state and calls the page's handler", async () => {
  const user = userEvent.setup();
  const onIcebox = mock(() => {});
  const view = render(<BoardBar onIcebox={onIcebox} />);
  try {
    expect(within(row()).queryByRole("button", { name: "Show Icebox" })).toBeNull();
    const { menu } = await openMore(user);
    const icebox = within(menu).getByRole("menuitemcheckbox", { name: "Show Icebox" });
    expect(icebox).toHaveAttribute("aria-checked", "false");
    expect(within(menu).getByRole("menuitemcheckbox", { name: "Lanes" })).toHaveAttribute(
      "aria-checked",
      "true"
    );
    await user.click(icebox);
    expect(onIcebox).toHaveBeenCalledTimes(1);
    expect(
      within(screen.getByRole("menu", { name: "More" })).getByRole("menuitemcheckbox", {
        name: "Show Icebox",
      })
    ).toHaveAttribute("aria-checked", "true");
  } finally {
    view.unmount();
  }
});

test("with narrowings that differ, the trigger's count is their number and Clear filters calls the page's handler", async () => {
  const user = userEvent.setup();
  const clear = mock(() => {});
  const view = render(
    <Bar clear={clear} narrowings={["Type: Question", "Urgency: High", "Priority: P1"]} />
  );
  try {
    const trigger = within(row()).getByRole("button", { name: "Filter · 3" });
    expect(trigger).toHaveTextContent("Filter · 3");
    const button = within(row()).getByRole("button", { name: "Clear filters" });
    expect(trigger.contains(button)).toBe(false);
    expect(button.contains(trigger)).toBe(false);
    expect(button.parentElement).toBe(trigger.parentElement);
    for (const name of tableFilterActive.split(" ")) {
      expect(trigger).toHaveClass(name);
      expect(button).toHaveClass(name);
    }
    await user.click(button);
    expect(clear).toHaveBeenCalledTimes(1);
  } finally {
    view.unmount();
  }
});

test("below 640 px Clear filters is drawn at no count", () => {
  const restore = layOutBar({ width: 390 });
  const view = render(<Bar clear={() => undefined} narrowings={[]} />);
  try {
    for (const count of [0, 1, 3]) {
      const narrowings = ["Type: Question", "Urgency: High", "Priority: P1"].slice(0, count);
      view.rerender(
        <Bar
          chips={narrowings.map((label) => ({ label, remove: () => undefined }))}
          clear={() => undefined}
          trigger={{
            children: () => null,
            count,
            onOpenChange: () => undefined,
            open: false,
          }}
        />
      );
      expect(screen.queryByRole("button", { name: "Clear filters" })).toBeNull();
      const trigger = within(row()).getByRole("button", {
        name: count === 0 ? "Filter" : `Filter · ${count}`,
      });
      expect(trigger.querySelector("svg")).not.toBeNull();
      expect(trigger.textContent).toBe(count === 0 ? "" : String(count));
    }
  } finally {
    view.unmount();
    restore();
  }
});

test("a bar with no width read draws the wide layout", () => {
  const view = render(<Bar />);
  try {
    expect(row().getBoundingClientRect().width).toBe(0);
    expect(lineChips()).toEqual(["Type: Question"]);
    expect(within(row()).getByRole("button", { name: "New document" })).toBeTruthy();
    expect(within(row()).getByRole("button", { name: "Clear filters" })).toBeTruthy();
    expect(within(row()).getByRole("button", { name: "Filter · 1" })).toHaveTextContent(
      "Filter · 1"
    );
    expect(within(row()).getByRole("button", { name: "New message" })).toHaveTextContent(
      "New message"
    );
  } finally {
    view.unmount();
  }
});

test("a bar that widens past 640 px takes back its chips and its actions", () => {
  const sizes = installResizeObserver();
  const bar = { width: 390 };
  const restore = layOutBar(bar);
  const view = render(<Bar />);
  try {
    expect(lineChips()).toEqual([]);
    expect(within(row()).queryByRole("button", { name: "New document" })).toBeNull();
    bar.width = 640;
    sizes.resize();
    expect(lineChips()).toEqual(["Type: Question"]);
    expect(within(row()).getByRole("button", { name: "New document" })).toBeTruthy();
    expect(within(row()).getByRole("button", { name: "Clear filters" })).toBeTruthy();
  } finally {
    view.unmount();
    restore();
    sizes.restore();
  }
});

test("a panel open when the bar crosses 640 px stays open on its trigger", async () => {
  const user = userEvent.setup();
  const sizes = installResizeObserver();
  const bar = { width: 1280 };
  const restore = layOutBar(bar);
  const view = render(<Bar />);
  try {
    const trigger = within(row()).getByRole("button", { name: "Filter · 1" });
    await user.click(trigger);
    bar.width = 390;
    sizes.resize();
    expect(screen.getByRole("dialog", { name: "Filter" })).toBeTruthy();
    expect(within(row()).getByRole("button", { name: "Filter · 1" })).toBe(trigger);
    expect(trigger).toHaveAttribute("aria-expanded", "true");
    await user.keyboard("{Escape}");
    const display = within(row()).getByRole("button", { name: "View" });
    await user.click(display);
    bar.width = 1280;
    sizes.resize();
    expect(screen.getByRole("dialog", { name: "View" })).toBeTruthy();
    expect(within(row()).getByRole("button", { name: "View" })).toBe(display);
    expect(display).toHaveAttribute("aria-expanded", "true");
  } finally {
    view.unmount();
    restore();
    sizes.restore();
  }
});

test("an action that moves into More as the bar alone narrows, with no viewport change and no press, leaves the focus on the body", async () => {
  const sizes = installResizeObserver();
  const bar = { width: 1280 };
  const restore = layOutBar(bar);
  const view = render(<Bar />);
  const scrolls: WatchedScroll[] = [];
  const stopWatching = watchScrolls((scroll) => scrolls.push(scroll));
  try {
    const viewport = window.innerWidth;
    act(() => within(row()).getByRole("button", { name: "New document" }).focus());
    bar.width = 390;
    sizes.resize();
    expect(window.innerWidth).toBe(viewport);
    expect(within(row()).queryByRole("button", { name: "New document" })).toBeNull();
    expect(within(row()).getByRole("button", { name: "More" })).toBeTruthy();
    expect(document.activeElement).toBe(document.body);
    await afterFrameAndTasks();
    expect(document.activeElement).toBe(document.body);
    expect(scrolls).toEqual([]);
  } finally {
    view.unmount();
    stopWatching();
    restore();
    sizes.restore();
  }
});

test("an action that moves into More as the window narrows the bar hands the focus to More", () => {
  const sizes = installResizeObserver();
  const bar = { width: 1280 };
  const restore = layOutBar(bar);
  const view = render(<Bar />);
  let restoreWindow = () => {};
  try {
    act(() => within(row()).getByRole("button", { name: "New document" }).focus());
    bar.width = 390;
    restoreWindow = resizeWindow(window.innerWidth - 400);
    sizes.resize();
    expect(within(row()).queryByRole("button", { name: "New document" })).toBeNull();
    expect(within(row()).getByRole("button", { name: "More" })).toHaveFocus();
  } finally {
    view.unmount();
    restoreWindow();
    restore();
    sizes.restore();
  }
});

for (const { display, focus, name, resized } of [
  { focus: "on More", name: "Save view", resized: true },
  { focus: "in the open menu of More", name: "Save view", resized: true },
  { display: true, focus: "in the open menu of More", name: "View", resized: true },
  { focus: "on More", name: undefined, resized: false },
]) {
  test(`${resized ? "a window that widens the bar" : "a bar that widens alone"} takes More away and hands a focus ${focus} to ${name ?? "nothing"}`, async () => {
    const user = userEvent.setup();
    const sizes = installResizeObserver();
    const bar = { width: 390 };
    const restore = layOutBar(bar);
    const view = render(
      <Bar actions={[saveView(), pressAction("New document")]} narrowDisplayInMore={display} />
    );
    let restoreWindow = () => {};
    try {
      if (focus === "on More") {
        act(() => within(row()).getByRole("button", { name: "More" }).focus());
      } else {
        const { menu } = await openMore(user);
        await user.keyboard("{End}");
        expect(within(menu).getByRole("menuitem", { name: "New document" })).toHaveFocus();
      }
      bar.width = 1280;
      if (resized) restoreWindow = resizeWindow(window.innerWidth + 400);
      sizes.resize();
      expect(within(row()).queryByRole("button", { name: "More" })).toBeNull();
      expect(document.activeElement).toBe(
        name === undefined ? document.body : within(row()).getByRole("button", { name })
      );
    } finally {
      view.unmount();
      restoreWindow();
      restore();
      sizes.restore();
    }
  });
}

test("a window that widens the bar takes More away, and View, open in it, stays open with the focus, which goes nowhere on the way", async () => {
  const user = userEvent.setup();
  const sizes = installResizeObserver();
  const bar = { width: 390 };
  const restore = layOutBar(bar);
  const view = render(<Bar actions={[]} narrowDisplayInMore />);
  let restoreWindow = () => {};
  const focused: EventTarget[] = [];
  const note = ({ target }: Event) => {
    if (target !== null) focused.push(target);
  };
  try {
    const { menu } = await openMore(user);
    await user.click(within(menu).getByRole("menuitem", { name: "View" }));
    document.addEventListener("focusin", note);
    bar.width = 1280;
    restoreWindow = resizeWindow(window.innerWidth + 400);
    sizes.resize();
    expect(within(row()).queryByRole("button", { name: "More" })).toBeNull();
    const panel = screen.getByRole("dialog", { name: "View" });
    expect(panel).toContainElement(document.activeElement as HTMLElement);
    expect(focused).toEqual([document.activeElement as HTMLElement]);
    await user.keyboard("{Escape}");
    expect(within(row()).getByRole("button", { name: "View" })).toHaveFocus();
  } finally {
    document.removeEventListener("focusin", note);
    view.unmount();
    restoreWindow();
    restore();
    sizes.restore();
  }
});

test("an action that moves into More at a viewport whose resize event is still to come hands the focus to More", () => {
  const sizes = installResizeObserver();
  const bar = { width: 1280 };
  const restore = layOutBar(bar);
  const view = render(<Bar />);
  const descriptor = Object.getOwnPropertyDescriptor(window, "innerWidth");
  try {
    act(() => within(row()).getByRole("button", { name: "New document" }).focus());
    Object.defineProperty(window, "innerWidth", {
      configurable: true,
      value: window.innerWidth - 400,
    });
    bar.width = 390;
    sizes.resize();
    expect(within(row()).queryByRole("button", { name: "New document" })).toBeNull();
    expect(within(row()).getByRole("button", { name: "More" })).toHaveFocus();
  } finally {
    view.unmount();
    if (descriptor === undefined) Reflect.deleteProperty(window, "innerWidth");
    else Object.defineProperty(window, "innerWidth", descriptor);
    restore();
    sizes.restore();
  }
});

test("a window resized without narrowing the bar does not make a later narrowing at that size the reader's", () => {
  const sizes = installResizeObserver();
  const bar = { width: 1280 };
  const restore = layOutBar(bar);
  const view = render(<Bar />);
  let restoreWindow = () => {};
  try {
    act(() => within(row()).getByRole("button", { name: "New document" }).focus());
    restoreWindow = resizeWindow(window.innerWidth - 400);
    sizes.resize();
    expect(within(row()).getByRole("button", { name: "New document" })).toHaveFocus();
    const viewport = window.innerWidth;
    bar.width = 390;
    sizes.resize();
    expect(window.innerWidth).toBe(viewport);
    expect(within(row()).queryByRole("button", { name: "New document" })).toBeNull();
    expect(within(row()).getByRole("button", { name: "More" })).toBeTruthy();
    expect(document.activeElement).toBe(document.body);
  } finally {
    view.unmount();
    restoreWindow();
    restore();
    sizes.restore();
  }
});

function LiveBar({ link, newDocument }: { link: boolean; newDocument: boolean }): ReactNode {
  return (
    <>
      <Bar actions={newDocument ? [saveView(), pressAction("New document")] : [saveView()]} />
      {link ? <a href="#next-row">The next row</a> : null}
    </>
  );
}

test("a focus a live update left on the page's body stays there as the bar narrows, whether it had left the action for a link the update took away or the update took the action away", () => {
  const landed: Record<string, string | null> = {};
  for (const update of ["takes the link away", "takes the action away"] as const) {
    const sizes = installResizeObserver();
    const bar = { width: 1280 };
    const restore = layOutBar(bar);
    const view = render(<LiveBar link newDocument />);
    try {
      act(() => within(row()).getByRole("button", { name: "New document" }).focus());
      if (update === "takes the link away") {
        act(() => screen.getByRole("link", { name: "The next row" }).focus());
        view.rerender(<LiveBar link={false} newDocument />);
      } else {
        view.rerender(<LiveBar link newDocument={false} />);
      }
      expect(document.activeElement).toBe(document.body);
      bar.width = 390;
      sizes.resize();
      expect(within(row()).queryByRole("button", { name: "Save view" })).toBeNull();
      expect(within(row()).getByRole("button", { name: "More" })).toBeTruthy();
      const focused = document.activeElement;
      landed[update] =
        focused === document.body
          ? "the page's body"
          : (focused?.getAttribute("aria-label") ?? focused?.textContent ?? null);
    } finally {
      view.unmount();
      restore();
      sizes.restore();
    }
  }
  expect(landed).toEqual({
    "takes the action away": "the page's body",
    "takes the link away": "the page's body",
  });
});

test("a narrow bar with no trigger keeps one +N more that lists its chips", async () => {
  const user = userEvent.setup();
  const chips = ["Owner: alice", "State: live"].map((label) => ({
    label,
    remove: () => undefined,
  }));
  const restore = layOutBar({ width: 390 });
  const view = render(<Bar chips={chips} clear={undefined} trigger={undefined} />);
  try {
    expect(lineChips()).toEqual([]);
    const more = within(row()).getByRole("button", { name: "2 more filters" });
    expect(more).toHaveTextContent("+2 more");
    await user.click(more);
    expect(panelChips("2 more filters")).toEqual(["Owner: alice", "State: live"]);
  } finally {
    view.unmount();
    restore();
  }
});

function MarkAllBar({ main }: { main: boolean }): ReactNode {
  const [unread, setUnread] = useState(true);
  return (
    <Bar
      actions={
        unread
          ? [pressAction("Mark all read", { more: true, onPress: () => setUnread(false) })]
          : []
      }
      main={main ? { icon: ICON, label: "New message", onPress: () => undefined } : undefined}
    />
  );
}

test("More that goes hands the focus to the main action, else the control before it", async () => {
  const user = userEvent.setup();
  const landed: Record<string, string | null> = {};
  for (const main of [true, false]) {
    const view = render(<MarkAllBar main={main} />);
    try {
      const { menu } = await openMore(user);
      await user.click(within(menu).getByRole("menuitem", { name: "Mark all read" }));
      expect(controlIn(document, CONTROL.moreMenu)).toBeNull();
      landed[main ? "with a main action" : "with none"] =
        document.activeElement?.getAttribute("aria-label") ??
        document.activeElement?.textContent ??
        null;
    } finally {
      view.unmount();
    }
  }
  expect(landed).toEqual({ "with a main action": "New message", "with none": "View" });
});

test("the trigger's panel lists each chip at its top, at every width, each with its remove control", async () => {
  const user = userEvent.setup();
  for (const width of [1280, 390]) {
    const restore = layOutBar({ width });
    const view = render(<Bar narrowings={["Type: Question", "Urgency: High"]} />);
    try {
      await user.click(within(row()).getByRole("button", { name: "Filter · 2" }));
      const panel = screen.getByRole("dialog", { name: "Filter" });
      const listed = within(panel).getAllByRole("button", { name: /^Remove / });
      expect(listed.map((each) => each.getAttribute("aria-label"))).toEqual([
        "Remove Type: Question filter",
        "Remove Urgency: High filter",
      ]);
      const fields = within(panel).getByText("The fields.");
      for (const each of listed) {
        expect(precedes(each, fields)).toBe(true);
      }
      await user.click(listed[0] as HTMLElement);
      const still = screen.getByRole("dialog", { name: "Filter" });
      expect(
        within(still)
          .getAllByRole("button", { name: /^Remove / })
          .map((each) => each.getAttribute("aria-label"))
      ).toEqual(["Remove Urgency: High filter"]);
      expect(within(row()).getByRole("button", { name: "Filter · 1" })).toBeTruthy();
    } finally {
      view.unmount();
      restore();
    }
  }
});

test("a chip taken off in the trigger's panel hands the focus to the next chip, else the one before", async () => {
  const user = userEvent.setup();
  const view = render(
    <Bar
      narrowings={["Alpha", "Beta", "Gamma"]}
      trigger={{
        children: () => <button type="button">First field</button>,
        onOpenChange: () => undefined,
        open: true,
        stacked: true,
      }}
    />
  );
  try {
    const panel = screen.getByRole("dialog", { name: "Filter" });
    const chip = (name: string) =>
      within(panel).getByRole("button", { name: `Remove ${name} filter` });
    const take = async (name: string) => {
      const taken = chip(name);
      act(() => taken.focus());
      await user.keyboard("{Enter}");
      expect(taken.isConnected).toBe(false);
    };
    await take("Alpha");
    expect(chip("Beta")).toHaveFocus();
    await take("Gamma");
    expect(chip("Beta")).toHaveFocus();
    await take("Beta");
    expectSameElements(within(panel).queryAllByRole("button", { name: /^Remove / }), []);
    expect(within(panel).getByRole("button", { name: "First field" })).toHaveFocus();
  } finally {
    view.unmount();
  }
});

const PLACES = ["Berth", "Crane", "Depot"];

function PickedPlaces({ firstDrawn }: { readonly firstDrawn: boolean }): ReactNode {
  const [picked, setPicked] = useState<readonly string[]>([]);
  const [listed, setListed] = useState<string | null>(null);
  return (
    <Bar
      narrowings={[]}
      trigger={{
        children: () => (
          <div>
            {firstDrawn ? <span>Pick a place</span> : null}
            {PLACES.filter((place) => !picked.includes(place)).map((place) => (
              <MultiSelect
                emptyMessage="No side matches that."
                key={place}
                label={place}
                mode="single"
                onOpenChange={(open) => setListed(open ? place : null)}
                onPick={() => setPicked((before) => [...before, place])}
                open={listed === place}
                options={["North", "South"]}
                searchLabel="Search sides"
              />
            ))}
          </div>
        ),
        onOpenChange: () => undefined,
        open: true,
        stacked: true,
      }}
    />
  );
}

for (const firstDrawn of [false, true]) {
  test(`a list in the trigger's panel that its own pick takes away hands the focus to the list now at its place, ${firstDrawn ? "with words" : "with nothing"} drawn before it`, async () => {
    const user = userEvent.setup();
    const view = render(<PickedPlaces firstDrawn={firstDrawn} />);
    try {
      const panel = screen.getByRole("dialog", { name: "Filter" });
      const list = (name: string) => within(panel).getByRole("button", { name });
      const pickIn = async (name: string) => {
        const taken = list(name);
        act(() => taken.focus());
        await user.keyboard("{Enter}");
        await user.keyboard("South{Enter}");
        expect(taken.isConnected).toBe(false);
      };
      await pickIn("Berth");
      expect(list("Crane")).toHaveFocus();
      await pickIn("Crane");
      expect(list("Depot")).toHaveFocus();
    } finally {
      view.unmount();
    }
  });
}

test("the slots are drawn in the bar's own order, whatever order the page names them in", () => {
  const view = render(<Bar />);
  try {
    expect(controlNames()).toEqual([
      "Search asks",
      "All",
      "Blocked on you 2",
      "Filter · 1",
      "Clear filters",
      "Remove Type: Question filter",
      "Save view",
      "New document",
      "About this view",
      "Columns",
      "View",
      "More",
      "New message",
    ]);
  } finally {
    view.unmount();
  }
});

test("a chip is drawn in the bar's line only while one is on, and a bar with none draws no +N more", () => {
  const view = render(<Bar chips={[]} />);
  try {
    expect(lineChips()).toEqual([]);
    expect(screen.queryByRole("button", { name: /more filters?$/ })).toBeNull();
    view.rerender(<Bar chips={[{ label: "Type: Question", remove: () => undefined }]} />);
    expect(lineChips()).toEqual(["Type: Question"]);
    view.rerender(<Bar chips={undefined} />);
    expect(lineChips()).toEqual([]);
  } finally {
    view.unmount();
  }
});

test("with no chip on, a Clear filters given still stands right after the trigger, and the bar keeps its one line", () => {
  const removeCss = withCss(HEIGHT_RULE_CSS);
  const view = render(<Bar clear={() => undefined} narrowings={[]} />);
  try {
    const button = screen.getByRole("button", { name: "Clear filters" });
    expect(screen.getByRole("button", { name: "Filter" }).nextElementSibling).toBe(button);
    expect(lineChips()).toEqual([]);
    expect(getComputedStyle(row()).flexWrap).toBe("nowrap");
  } finally {
    view.unmount();
    removeCss();
  }
});

test("the bar draws no Clear filters without clear, chips or no chips", () => {
  const view = render(<Bar clear={undefined} />);
  try {
    expect(screen.queryByRole("button", { name: "Clear filters" })).toBeNull();
    view.rerender(<Bar clear={undefined} narrowings={[]} />);
    expect(screen.queryByRole("button", { name: "Clear filters" })).toBeNull();
  } finally {
    view.unmount();
  }
});

function ChipsBar({
  held,
  names,
  query = "",
  searchGivesWay = false,
  takesAlong = {},
}: {
  held?: () => Promise<void>;
  names: readonly string[];
  query?: string;
  searchGivesWay?: boolean;
  takesAlong?: Readonly<Record<string, string>>;
}) {
  const [on, setOn] = useState(names);
  const [going, setGoing] = useState<string>();
  const takeOff = (name: string) =>
    setOn((chips) => chips.filter((each) => each !== name && each !== takesAlong[name]));
  return (
    <>
      <ControlRow
        chips={on.map((label) => ({
          label,
          remove: () => {
            if (held === undefined) {
              takeOff(label);
              return;
            }
            setGoing(label);
            void held().then(() => takeOff(label));
          },
        }))}
        clear={on.length === 0 ? undefined : () => setOn([])}
        search={{ label: "Search", onChange: () => undefined, value: query }}
        searchGivesWay={searchGivesWay}
        trigger={{
          children: () => null,
          count: on.length,
          onOpenChange: () => undefined,
          open: false,
        }}
      />
      {going === undefined ? null : <span>{going} is going</span>}
    </>
  );
}

function heldRemovals(): { hold: () => Promise<void>; release: () => Promise<void> } {
  const waiting: (() => void)[] = [];
  return {
    hold: () => {
      const { promise, resolve } = Promise.withResolvers<void>();
      waiting.push(resolve);
      return promise;
    },
    release: () =>
      act(async () => {
        for (const resolve of waiting.splice(0)) resolve();
        await Promise.resolve();
      }),
  };
}

test("a chip taken off hands the focus to the chip now at its place", async () => {
  const user = userEvent.setup();
  const view = render(<ChipsBar names={["Alpha", "Beta", "Gamma"]} />);
  try {
    await user.click(chip("Beta"));
    expect(queryChip("Beta")).toBeNull();
    expect(chip("Gamma")).toHaveFocus();
  } finally {
    view.unmount();
  }
});

test("the last chip taken off hands the focus to the chip before it", async () => {
  const user = userEvent.setup();
  const view = render(<ChipsBar names={["Alpha", "Beta", "Gamma"]} />);
  try {
    await user.click(chip("Gamma"));
    expect(queryChip("Gamma")).toBeNull();
    expect(chip("Beta")).toHaveFocus();
  } finally {
    view.unmount();
  }
});

test("the only chip taken off hands the focus to the filter trigger", async () => {
  const user = userEvent.setup();
  const view = render(<ChipsBar names={["Alpha"]} />);
  try {
    await user.click(chip("Alpha"));
    expect(lineChips()).toEqual([]);
    expect(screen.getByRole("button", { name: "Filter" })).toHaveFocus();
  } finally {
    view.unmount();
  }
});

test("Clear filters hands the focus to the filter trigger", async () => {
  const user = userEvent.setup();
  const view = render(<ChipsBar names={["Alpha", "Beta", "Gamma"]} />);
  try {
    await user.click(screen.getByRole("button", { name: "Clear filters" }));
    expect(lineChips()).toEqual([]);
    expect(screen.queryByRole("button", { name: "Clear filters" })).toBeNull();
    expect(screen.getByRole("button", { name: "Filter" })).toHaveFocus();
  } finally {
    view.unmount();
  }
});

test("Delete on a focused chip takes it off, as Enter and Space do, and hands the focus on", async () => {
  const user = userEvent.setup();
  const view = render(<ChipsBar names={["Alpha", "Beta"]} />);
  try {
    act(() => chip("Alpha").focus());
    await user.keyboard("{Delete}");
    expect(queryChip("Alpha")).toBeNull();
    expect(chip("Beta")).toHaveFocus();
    await user.keyboard("{Delete}");
    expect(lineChips()).toEqual([]);
    expect(screen.getByRole("button", { name: "Filter" })).toHaveFocus();
  } finally {
    view.unmount();
  }
});

function Location(): ReactNode {
  return <output data-testid="location">{useLocation().pathname}</output>;
}

test("Delete on a chip's link beside its remove control takes nothing off and follows nothing", async () => {
  const user = userEvent.setup();
  const remove = mock(() => {});
  const view = render(
    <MemoryRouter future={FUTURE}>
      <ControlRow
        chips={[
          {
            label: "Asks from Planner",
            link: { label: "Open live conversation", to: "/agents/planner/live" },
            remove,
          },
        ]}
        search={{ label: "Search", onChange: () => undefined, value: "" }}
        trigger={{
          children: () => null,
          count: 1,
          onOpenChange: () => undefined,
          open: false,
        }}
      />
      <Location />
    </MemoryRouter>
  );
  try {
    const live = screen.getByRole("link", { name: "Open live conversation" });
    act(() => live.focus());
    await user.keyboard("{Delete}");
    expect(screen.getByTestId("location").textContent).toBe("/");
    expect(remove).not.toHaveBeenCalled();
    expect(live).toHaveFocus();
  } finally {
    view.unmount();
  }
});

test("a chip clicked with nothing taken off hands no focus on when a narrower layout takes it away after a live update left the focus on the body", async () => {
  const user = userEvent.setup();
  const sizes = installResizeObserver();
  const room = { width: 300 };
  const restore = layOutLine(room, { "Asks from Planner": 100, Beta: 100 }, { width: 1000 });
  const remove = mock(() => {});
  const chips: readonly FilterChip[] = [
    {
      label: "Asks from Planner",
      link: { label: "Open live conversation", to: "/agents/planner/live" },
      remove,
    },
    { label: "Beta", remove },
  ];
  const view = render(
    <>
      <Bar chips={chips} />
      <a href="#next-row">The next row</a>
    </>
  );
  const scrolls: WatchedScroll[] = [];
  const stopWatching = watchScrolls((scroll) => scrolls.push(scroll));
  try {
    const viewport = window.innerWidth;
    const live = screen.getByRole("link", { name: "Open live conversation" });
    await user.keyboard("{Control>}");
    await user.click(live);
    await user.keyboard("{/Control}");
    expect(remove).not.toHaveBeenCalled();
    expect(lineChips()).toEqual(["Asks from Planner", "Beta"]);
    act(() => screen.getByRole("link", { name: "The next row" }).focus());
    view.rerender(<Bar chips={chips} />);
    expect(document.activeElement).toBe(document.body);
    expect(live.isConnected).toBe(true);
    scrolls.length = 0;

    room.width = 80;
    sizes.resize();
    expect(window.innerWidth).toBe(viewport);
    expect(lineChips()).toEqual([]);
    expect(live.isConnected).toBe(false);
    expect(screen.getByRole("button", { name: "2 more filters" })).toBeTruthy();
    expect(document.activeElement).toBe(document.body);
    await afterFrameAndTasks();
    expect(document.activeElement).toBe(document.body);
    expect(scrolls).toEqual([]);
  } finally {
    view.unmount();
    stopWatching();
    restore();
    sizes.restore();
  }
});

test("a removal that commits later hands the focus on then, whatever held it meanwhile, and moves nothing once the reader has moved it elsewhere", async () => {
  const user = userEvent.setup();
  const removals = heldRemovals();
  const view = render(
    <ChipsBar held={removals.hold} names={["Alpha", "Beta", "Gamma", "Delta"]} />
  );
  try {
    await user.click(chip("Alpha"));
    screen.getByText("Alpha is going");
    expect(chip("Alpha")).toHaveFocus();
    await removals.release();
    expect(queryChip("Alpha")).toBeNull();
    expect(chip("Beta")).toHaveFocus();
    act(() => chip("Beta").blur());
    act(() => chip("Gamma").click());
    screen.getByText("Gamma is going");
    expect(document.activeElement).toBe(document.body);
    await removals.release();
    expect(queryChip("Gamma")).toBeNull();
    expect(chip("Delta")).toHaveFocus();
    await user.click(chip("Beta"));
    const search = screen.getByRole("searchbox", { name: "Search" });
    await user.click(search);
    await removals.release();
    expect(queryChip("Beta")).toBeNull();
    expect(search).toHaveFocus();
  } finally {
    view.unmount();
  }
});

test("a press outside the chip's box ends its delayed hand-off even when the focus stays on the body", async () => {
  const user = userEvent.setup();
  const removals = heldRemovals();
  const view = render(<ChipsBar held={removals.hold} names={["Alpha", "Beta"]} />);
  const scrolls: WatchedScroll[] = [];
  const stopWatching = watchScrolls((scroll) => scrolls.push(scroll));
  try {
    act(() => chip("Alpha").click());
    expect(document.activeElement).toBe(document.body);
    await user.click(document.body);
    expect(document.activeElement).toBe(document.body);
    scrolls.length = 0;
    await removals.release();
    expect(queryChip("Alpha")).toBeNull();
    expect(chip("Beta")).toBeTruthy();
    expect(document.activeElement).toBe(document.body);
    await afterFrameAndTasks();
    expect(document.activeElement).toBe(document.body);
    expect(scrolls).toEqual([]);
  } finally {
    view.unmount();
    stopWatching();
  }
});

const FOUR = { Alpha: 100, Beta: 100, Delta: 100, Gamma: 100 };

test("chips past the line's room are drawn behind one +N more, named for what it opens", () => {
  const restore = layOutLine({ width: 300 }, FOUR);
  const view = render(<ChipsBar names={["Alpha", "Beta", "Gamma", "Delta"]} />);
  try {
    expect(lineChips()).toEqual(["Alpha", "Beta"]);
    const more = screen.getByRole("button", { name: "2 more filters" });
    expect(more).toHaveTextContent("+2 more");
    expect(more).toHaveAttribute("data-control", "chip");
    expect(more).toHaveAttribute("aria-haspopup", "dialog");
    expect(more).toHaveAttribute("aria-expanded", "false");
    expect(document.querySelector("[data-chip-strip]")?.nextElementSibling).toBe(more);
    const button = screen.getByRole("button", { name: "Clear filters" });
    expect(precedes(button, more)).toBe(true);
    expect(queryChip("Gamma")).toBeNull();
    expect(queryChip("Delta")).toBeNull();
  } finally {
    view.unmount();
    restore();
  }
});

test("a focused chip taken off the line by a key hands the focus to a chip that stays there, where the next chip is too wide for the room", async () => {
  const user = userEvent.setup();
  const widths = { Alpha: 100, Beta: 100, Gamma: 140, Delta: 100, Epsilon: 100 };
  for (const key of ["{Delete}", "{Enter}", " "]) {
    const restore = layOutLine({ width: 300 }, widths);
    const view = render(<ChipsBar names={Object.keys(widths)} />);
    try {
      expect(lineChips()).toEqual(["Alpha", "Beta"]);
      act(() => chip("Beta").focus());
      await user.keyboard(key);
      expect([key, lineChips(), focusName()]).toEqual([key, ["Alpha"], "Remove Alpha filter"]);
    } finally {
      view.unmount();
      restore();
    }
  }
});

test("a drawn bar whose other controls leave the chips no width at all draws +N more alone", () => {
  const restore = layOutLine({ width: 0 }, FOUR, { width: 912 });
  const view = render(<ChipsBar names={["Alpha", "Beta"]} />);
  try {
    expect(lineChips()).toEqual([]);
    expect(screen.getByRole("button", { name: "2 more filters" })).toBeVisible();
  } finally {
    view.unmount();
    restore();
  }
});

test("a typed Inbox query keeps its room as filter chips move into more", () => {
  const query = "a long search query";
  const restore = layOutLine(
    { width: 300 },
    { ...FOUR, [query]: 360 },
    { width: 700 },
    { floor: 0, width: 0 }
  );
  const names = ["Alpha", "Beta", "Gamma", "Delta"];
  const view = render(<ChipsBar names={names} searchGivesWay />);
  try {
    expect(lineChips()).toEqual(names);
    view.rerender(<ChipsBar names={names} query={query} searchGivesWay />);
    expect(lineChips()).toEqual(["Alpha", "Beta"]);
    expect(screen.getByRole("button", { name: "2 more filters" })).toBeVisible();
  } finally {
    view.unmount();
    restore();
  }
});

test("+N more opens a panel of the chips left out, with the focus on its first, and each chip is drawn once", async () => {
  const user = userEvent.setup();
  const restore = layOutLine({ width: 300 }, FOUR);
  const view = render(<ChipsBar names={["Alpha", "Beta", "Gamma", "Delta"]} />);
  try {
    const more = screen.getByRole("button", { name: "2 more filters" });
    await user.click(more);
    expect(panelChips("2 more filters")).toEqual(["Gamma", "Delta"]);
    expect(more).toHaveAttribute("aria-expanded", "true");
    expect(chip("Gamma")).toHaveFocus();
    for (const name of ["Alpha", "Beta", "Gamma", "Delta"]) {
      expect(screen.getAllByRole("button", { name: `Remove ${name} filter` })).toHaveLength(1);
    }
  } finally {
    view.unmount();
    restore();
  }
});

test("Escape in the panel, and Tab past its last chip, close it and hand the focus back to +N more", async () => {
  const user = userEvent.setup();
  const restore = layOutLine({ width: 300 }, FOUR);
  const view = render(<ChipsBar names={["Alpha", "Beta", "Gamma", "Delta"]} />);
  try {
    const more = screen.getByRole("button", { name: "2 more filters" });
    await user.click(more);
    expect(chip("Gamma")).toHaveFocus();
    await user.keyboard("{Escape}");
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(more).toHaveFocus();
    expect(more).toHaveAttribute("aria-expanded", "false");
    await user.keyboard("{Enter}");
    expect(chip("Gamma")).toHaveFocus();
    await user.tab();
    expect(chip("Delta")).toHaveFocus();
    await user.tab();
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(more).toHaveFocus();
  } finally {
    view.unmount();
    restore();
  }
});

test("a chip taken off in the panel goes, and the room it frees takes the next chip into the line as +N counts down", async () => {
  const user = userEvent.setup();
  const restore = layOutLine(
    { width: 300 },
    { Alpha: 100, Beta: 100, Delta: 100, Gamma: 16, Wide: 200 }
  );
  const view = render(<ChipsBar names={["Alpha", "Beta", "Wide", "Gamma", "Delta"]} />);
  try {
    await user.click(screen.getByRole("button", { name: "3 more filters" }));
    expect(chip("Wide")).toHaveFocus();
    await user.keyboard("{Enter}");
    expect(queryChip("Wide")).toBeNull();
    expect(lineChips()).toEqual(["Alpha", "Beta", "Gamma"]);
    expect(screen.getByRole("button", { name: "1 more filter" })).toHaveTextContent("+1 more");
    expect(panelChips("1 more filter")).toEqual(["Delta"]);
    expect(chip("Delta")).toHaveFocus();
  } finally {
    view.unmount();
    restore();
  }
});

test("the panel's last chip taken off closes the panel, and the focus goes to the line's last chip", async () => {
  const user = userEvent.setup();
  const restore = layOutLine({ width: 300 }, { Alpha: 100, Beta: 100, Gamma: 100 });
  const view = render(<ChipsBar names={["Alpha", "Beta", "Gamma"]} />);
  try {
    await user.click(screen.getByRole("button", { name: "1 more filter" }));
    expect(chip("Gamma")).toHaveFocus();
    await user.keyboard("{Delete}");
    expect(queryChip("Gamma")).toBeNull();
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(screen.queryByRole("button", { name: /more filters?$/ })).toBeNull();
    expect(lineChips()).toEqual(["Alpha", "Beta"]);
    expect(chip("Beta")).toHaveFocus();
  } finally {
    view.unmount();
    restore();
  }
});

test("a chip taken off at the end of the panel that takes the chip before it along leaves the focus on the panel's new last chip", async () => {
  const user = userEvent.setup();
  const restore = layOutLine({ width: 300 }, { ...FOUR, Epsilon: 100, Zeta: 100 });
  const view = render(
    <ChipsBar
      names={["Alpha", "Beta", "Gamma", "Delta", "Epsilon", "Zeta"]}
      takesAlong={{ Zeta: "Epsilon" }}
    />
  );
  try {
    await user.click(screen.getByRole("button", { name: "4 more filters" }));
    await user.click(chip("Zeta"));
    expect(panelChips("2 more filters")).toEqual(["Gamma", "Delta"]);
    expect(focusName()).toBe("Remove Delta filter");
  } finally {
    view.unmount();
    restore();
  }
});

test("a line that widens takes back the chips that now fit, and one that narrows hands them to +N more again", () => {
  const sizes = installResizeObserver();
  const room = { width: 300 };
  const restore = layOutLine(room, FOUR);
  const view = render(<ChipsBar names={["Alpha", "Beta", "Gamma", "Delta"]} />);
  try {
    expect(lineChips()).toEqual(["Alpha", "Beta"]);
    room.width = 440;
    sizes.resize();
    expect(lineChips()).toEqual(["Alpha", "Beta", "Gamma", "Delta"]);
    expect(screen.queryByRole("button", { name: /more filters?$/ })).toBeNull();
    room.width = 300;
    sizes.resize();
    expect(lineChips()).toEqual(["Alpha", "Beta"]);
    expect(screen.getByRole("button", { name: "2 more filters" })).toHaveTextContent("+2 more");
  } finally {
    view.unmount();
    restore();
    sizes.restore();
  }
});

test("a focused chip that folds into +N more hands the focus to +N more when the reader's key or window narrows the line, and to nothing when the line narrows by itself", async () => {
  for (const [by, focused, width, focus] of [
    ["a key", "Delta", 300, "2 more filters"],
    ["a key, in a frame drawn once its press is over", "Delta", 300, "2 more filters"],
    ["the window", "Delta", 300, "2 more filters"],
    ["the window, once +N more is measured", "Gamma", 360, "2 more filters"],
    ["the line alone", "Delta", 300, "the page"],
  ] as const) {
    const sizes = installResizeObserver();
    const room = { width: 440 };
    const restore = layOutLine(room, FOUR);
    const view = render(<ChipsBar names={["Alpha", "Beta", "Gamma", "Delta"]} />);
    let restoreWindow = () => {};
    try {
      act(() => chip(focused).focus());
      if (by.startsWith("a key")) act(() => armBarFor(document.activeElement));
      if (by.endsWith("press is over")) {
        await afterFrameAndTasks();
        expect(pressArmed()).toBe(false);
      }
      room.width = width;
      if (by.startsWith("the window")) restoreWindow = resizeWindow(window.innerWidth - 140);
      sizes.resize();
      expect(lineChips()).toEqual(["Alpha", "Beta"]);
      await afterFrameAndTasks();
      expect([by, focusName()]).toEqual([by, focus]);
    } finally {
      view.unmount();
      restoreWindow();
      restore();
      sizes.restore();
    }
  }
});

test("a focused chip that a change of the chips folds away hands the focus to nothing, also after a key of the reader's whose press is over", async () => {
  const drawn = (names: readonly string[]) => (
    <Bar chips={names.map((label) => ({ label, remove: () => undefined }))} />
  );
  const before = ["Alpha", "Beta", "Gamma", "Delta"];
  for (const [change, width] of [
    ["a chip joins and leaves the focused one no room", 430],
    ["a chip joins, and +1 more, once measured, takes the focused one's room", 440],
  ] as const) {
    const sizes = installResizeObserver();
    const room = { width: 460 };
    const restore = layOutLine(room, { ...FOUR, Epsilon: 100 });
    const view = render(drawn(before));
    try {
      act(() => chip("Delta").focus());
      act(() => armBarFor(document.activeElement));
      room.width = width;
      sizes.resize();
      await afterFrameAndTasks();
      expect([change, pressArmed(), focusName()]).toEqual([change, false, "Remove Delta filter"]);
      view.rerender(drawn([...before, "Epsilon"]));
      expect([change, lineChips()]).toEqual([change, ["Alpha", "Beta", "Gamma"]]);
      await afterFrameAndTasks();
      expect([change, focusName()]).toEqual([change, "the page"]);
    } finally {
      view.unmount();
      restore();
      sizes.restore();
    }
  }
});

test("+N more that goes hands its focus to the last chip in the line when the reader widens the line, and to Filter when they narrow the bar below 640 px", async () => {
  for (const [change, line, bar, focus] of [
    ["the line widens", 440, 0, "Remove Delta filter"],
    ["the bar narrows", 300, 390, "Filter · 4"],
  ] as const) {
    const sizes = installResizeObserver();
    const room = { width: 440 };
    const row = { width: 0 };
    const restore = layOutLine(room, FOUR, row);
    const view = render(<ChipsBar names={["Alpha", "Beta", "Gamma", "Delta"]} />);
    const step = async (measure: () => void) => {
      act(() => armBarFor(document.activeElement));
      measure();
      sizes.resize();
      await afterFrameAndTasks();
      return focusName();
    };
    try {
      act(() => chip("Delta").focus());
      expect([change, await step(() => (room.width = 300))]).toEqual([change, "2 more filters"]);
      const after = await step(() => {
        room.width = line;
        row.width = bar;
      });
      expect([change, after]).toEqual([change, focus]);
    } finally {
      view.unmount();
      restore();
      sizes.restore();
    }
  }
});

test("the focus that the bar hands to +N more, to Filter or to More asks for no scroll", () => {
  for (const [from, bar, to] of [
    ["Remove Delta filter", 0, "2 more filters"],
    ["Remove Delta filter", 390, "Filter · 4"],
    ["New document", 390, "More"],
  ] as const) {
    const sizes = installResizeObserver();
    const room = { width: 440 };
    const row = { width: 0 };
    const restore = layOutLine(room, FOUR, row);
    const view = render(
      <Bar
        chips={Object.keys(FOUR).map((label) => ({ label, remove: () => undefined }))}
        narrowings={Object.keys(FOUR)}
      />
    );
    const button = (name: string) => screen.getByRole("button", { name });
    act(() => button(from).focus());
    const moves = watchMoves();
    try {
      act(() => armBarFor(document.activeElement));
      room.width = 300;
      row.width = bar;
      sizes.resize();
      expect(button(to)).toHaveFocus();
      expect([to, moves.focused.map(({ options }) => options), moves.scrolled.length]).toEqual([
        to,
        [{ preventScroll: true }],
        0,
      ]);
    } finally {
      moves.restore();
      view.unmount();
      restore();
      sizes.restore();
    }
  }
});

test("a focused chip hands the focus to Filter when the reader's key narrows the bar below 640 px", () => {
  const sizes = installResizeObserver();
  const bar = { width: 1280 };
  const restore = layOutBar(bar);
  const view = render(<Bar />);
  try {
    act(() => chip("Type: Question").focus());
    act(() => armBarFor(document.activeElement));
    bar.width = 390;
    sizes.resize();
    expect(queryChip("Type: Question")).toBeNull();
    expect(within(row()).getByRole("button", { name: "Filter · 1" })).toHaveFocus();
  } finally {
    view.unmount();
    restore();
    sizes.restore();
  }
});

test("where the line has room for less than one whole chip it draws +N more alone, which lists every chip", async () => {
  const user = userEvent.setup();
  const long = "Label: a name that runs past the line";
  const restore = layOutLine({ width: 300 }, { Beta: 50, [long]: 400 });
  const view = render(<ChipsBar names={[long, "Beta"]} />);
  try {
    expect(lineChips()).toEqual([]);
    const more = screen.getByRole("button", { name: "2 more filters" });
    expect(more).toHaveTextContent("+2 more");
    await user.click(more);
    expect(panelChips("2 more filters")).toEqual([long, "Beta"]);
  } finally {
    view.unmount();
    restore();
  }
});

test("a chip given a link is one chip of the line with its link, as the Inbox's agent chip comes before the rest", () => {
  const restore = layOutLine(
    { width: 300 },
    { "Asks from Planner": 100, "Type: Question": 100, "Urgency: High": 100 }
  );
  const view = render(
    <MemoryRouter future={FUTURE}>
      <ControlRow
        chips={[
          {
            label: "Asks from Planner",
            link: { label: "Open live conversation", to: "/agents/planner/live" },
            remove: () => undefined,
          },
          { label: "Type: Question", remove: () => undefined },
          { label: "Urgency: High", remove: () => undefined },
        ]}
        search={{ label: "Search", onChange: () => undefined, value: "" }}
      />
    </MemoryRouter>
  );
  try {
    expect(lineChips()).toEqual(["Asks from Planner", "Type: Question"]);
    expect(screen.getByRole("link", { name: "Open live conversation" })).toBeTruthy();
    expect(screen.getByRole("button", { name: "1 more filter" })).toHaveTextContent("+1 more");
  } finally {
    view.unmount();
    restore();
  }
});

function SelfRemovingActions({ names }: { names: readonly string[] }) {
  const [on, setOn] = useState(names);
  return (
    <ControlRow
      actions={on.map((name) =>
        pressAction(name, {
          onPress: () => setOn((left) => left.filter((other) => other !== name)),
        })
      )}
      search={{ label: "Search", onChange: () => undefined, value: "" }}
      trigger={{
        children: () => null,
        count: 0,
        onOpenChange: () => undefined,
        open: false,
      }}
    />
  );
}

test("an action that takes itself away hands the focus to the next control after it, then the one before it, then the filter trigger", async () => {
  const user = userEvent.setup();
  const view = render(
    <SelfRemovingActions names={["Mark all read", "Archive all", "Snooze all"]} />
  );
  try {
    act(() => screen.getByRole("button", { name: "Mark all read" }).focus());
    await user.keyboard("{Enter}");
    expect(screen.queryByRole("button", { name: "Mark all read" })).toBeNull();
    expect(screen.getByRole("button", { name: "Archive all" })).toHaveFocus();
    act(() => screen.getByRole("button", { name: "Snooze all" }).focus());
    await user.keyboard("{Enter}");
    expect(screen.getByRole("button", { name: "Archive all" })).toHaveFocus();
    await user.keyboard("{Enter}");
    expect(screen.queryByRole("button", { name: "Archive all" })).toBeNull();
    expect(screen.getByRole("button", { name: "Filter" })).toHaveFocus();
  } finally {
    view.unmount();
  }
});

test("a control of the bar that takes itself away hands the focus past the search box, which takes typed text, and never into it", async () => {
  const user = userEvent.setup();
  const landed: Record<string, string | null> = {};
  for (const withTrigger of [true, false]) {
    const Page = () => {
      const [shown, setShown] = useState(true);
      return (
        <ControlRow
          actions={shown ? [pressAction("New priority", { onPress: () => setShown(false) })] : []}
          search={{ label: "Search priorities", onChange: () => undefined, value: "" }}
          trigger={
            withTrigger
              ? {
                  children: () => null,
                  count: 0,
                  onOpenChange: () => undefined,
                  open: false,
                }
              : undefined
          }
        />
      );
    };
    const view = render(<Page />);
    try {
      act(() => screen.getByRole("button", { name: "New priority" }).focus());
      await user.keyboard("{Enter}");
      expect(screen.queryByRole("button", { name: "New priority" })).toBeNull();
      const focused = document.activeElement;
      landed[withTrigger ? "with a trigger" : "with no trigger"] =
        focused === null || focused === document.body
          ? "the page"
          : (focused.getAttribute("aria-label") ?? focused.textContent);
    } finally {
      view.unmount();
    }
  }
  expect(landed).toEqual({ "with a trigger": "Filter", "with no trigger": "the page" });
});

function LivePage({ names }: { names: readonly string[] }) {
  return (
    <main>
      <ControlRow
        actions={names.map((name) => pressAction(name))}
        trigger={{
          children: () => null,
          count: 0,
          onOpenChange: () => undefined,
          open: false,
        }}
      />
    </main>
  );
}

test("an action the reader scrolled out of sight goes with a live update and hands the focus to nothing", async () => {
  const view = render(<LivePage names={["Mark all read", "Archive all"]} />);
  try {
    const mark = screen.getByRole("button", { name: "Mark all read" });
    act(() => mark.focus());
    window.scrollTo(0, 2_000);
    mark.getBoundingClientRect = () => new DOMRect(0, -2_000, 120, 44);
    act(() => {
      document.dispatchEvent(new Event("scroll"));
    });
    view.rerender(<LivePage names={["Archive all"]} />);
    await afterFrameAndTasks();
    expect(screen.queryByRole("button", { name: "Mark all read" })).toBeNull();
    expect(screen.getByRole("button", { name: "Archive all" })).not.toHaveFocus();
    expect(document.activeElement).toBe(document.body);
  } finally {
    window.scrollTo(0, 0);
    view.unmount();
  }
});

function PanelInBar() {
  const [open, setOpen] = useState(true);
  const [deleted, setDeleted] = useState(false);
  return (
    <ControlRow
      hint={{
        children: () =>
          deleted ? (
            <p>No group.</p>
          ) : (
            <button onClick={() => setDeleted(true)} type="button">
              Delete group
            </button>
          ),
        label: "i",
        onOpenChange: setOpen,
        open,
        title: "Session groups",
      }}
      trigger={{
        children: () => null,
        count: 0,
        onOpenChange: () => undefined,
        open: false,
      }}
    />
  );
}

test("a control of a panel the bar opens hands its focus to no control of the bar", async () => {
  const user = userEvent.setup();
  const view = render(<PanelInBar />);
  const scrolls: WatchedScroll[] = [];
  const stopWatching = watchScrolls((scroll) => scrolls.push(scroll));
  try {
    const panel = screen.getByRole("dialog", { name: "Session groups" });
    const deleteGroup = within(panel).getByRole("button", { name: "Delete group" });
    act(() => deleteGroup.focus());
    await user.keyboard("{Enter}");
    expect(screen.queryByRole("button", { name: "Delete group" })).toBeNull();
    expect(row().contains(document.activeElement)).toBe(false);
    expect(panel.contains(document.activeElement)).toBe(true);
    expect(scrolls).toEqual([]);
  } finally {
    stopWatching();
    view.unmount();
  }
});

function PhoneBar({ label }: { label: string }) {
  const { options } = usePhoneRowControls();
  return (
    <header data-testid="bar">
      <PhoneRowSearch />
      <button {...options} type="button">
        {label}
      </button>
      <PhoneRowMain />
    </header>
  );
}

function PhoneRow({
  label = "Options",
  main,
  names,
}: {
  label?: string;
  main?: BarActionProps;
  names: readonly string[];
}) {
  const [on, setOn] = useState(names);
  const [markAll, setMarkAll] = useState(true);
  const [filterOpen, setFilterOpen] = useState(false);
  const [viewOpen, setViewOpen] = useState(false);
  return (
    <ControlRow
      actions={
        markAll
          ? [pressAction("Mark all read", { more: true, onPress: () => setMarkAll(false) })]
          : []
      }
      chips={on.map((label) => ({
        label,
        remove: () => setOn((left) => left.filter((other) => other !== label)),
      }))}
      clear={on.length === 0 ? undefined : () => setOn([])}
      display={{ label: "View", onOpenChange: setViewOpen, open: viewOpen, sections: [SORT] }}
      main={main}
      narrowDisplayInMore
      phone={{ label }}
      search={{ label: "Search", onChange: () => undefined, value: "" }}
      switch={{
        label: "Inbox section",
        onChange: () => undefined,
        parts: [
          { label: "All", value: "all" },
          { label: "Blocked on you", short: "You", value: "needs-you" },
        ],
        value: "all",
      }}
      trigger={{
        children: () => <button type="button">Project</button>,
        count: on.length,
        onOpenChange: setFilterOpen,
        open: filterOpen,
      }}
    >
      {(place) =>
        place === "lead" ? (
          <button aria-pressed={false} type="button">
            Done
          </button>
        ) : (
          <PhoneBar label={label} />
        )
      }
    </ControlRow>
  );
}

test("Inbox options names its panel in aria-controls only while the panel is drawn", async () => {
  const user = userEvent.setup();
  const name = "Inbox options";
  const view = render(<PhoneRow label={name} names={[]} />);
  try {
    const options = screen.getByRole("button", { name });
    expect(options.getAttribute("aria-controls")).toBeNull();

    await user.click(options);
    const panel = screen.getByRole("dialog", { name });
    expect(panel.id).not.toBe("");
    expect(options).toHaveAttribute("aria-controls", panel.id);

    await user.keyboard("{Escape}");
    expect(panel).not.toBeInTheDocument();
    expect(options.getAttribute("aria-controls")).toBeNull();
  } finally {
    view.unmount();
  }
});

test("on a phone the row draws the page's bar in its first line's place, and its first line in a panel the bar's control opens over the page", async () => {
  const user = userEvent.setup();
  const restoreLayout = layOutBar({ width: 390 });
  const view = render(<PhoneRow names={["Alpha"]} />);
  try {
    const options = screen.getByRole("button", { name: "Options" });
    const bar = screen.getByTestId("bar");
    expectSameElements(Array.from(row().children), [bar]);
    expect(queryChip("Alpha")).toBeNull();
    expect(bar.contains(screen.getByRole("searchbox", { name: "Search" }))).toBe(true);
    for (const name of ["All", "Blocked on you", "Filter · 1", "Mark all read", "View"]) {
      expect(screen.queryByRole("button", { name })).toBeNull();
    }
    expect(options).toHaveAttribute("aria-expanded", "false");
    expect(options).toHaveAttribute("aria-haspopup", "dialog");

    await user.click(options);
    const panel = screen.getByRole("dialog", { name: "Options" });
    expect(options).toHaveAttribute("aria-expanded", "true");
    expect(options).toHaveAttribute("aria-controls", panel.id);
    expect(view.container.contains(panel)).toBe(false);
    expectSameElements(
      Array.from(row().children).filter(
        (each) => !each.matches("[data-base-ui-focus-guard], span[aria-owns]")
      ),
      [bar]
    );
    const line = panel.lastElementChild;
    expect(line).not.toBeNull();
    expect(document.querySelectorAll('[data-control="control-row"]')).toHaveLength(1);
    expect(
      within(panel)
        .getAllByRole("button")
        .filter((each) => !(line as HTMLElement).contains(each))
        .map((each) => each.textContent)
    ).toEqual(["Done"]);
    expect(
      within(line as HTMLElement)
        .getAllByRole("button")
        .map((each) => each.textContent)
    ).toEqual(["All", "Blocked on you", "Filter · 1", "Mark all read", "View"]);
    expect(screen.queryByRole("button", { name: "Clear filters" })).toBeNull();
    expect(screen.queryByRole("button", { name: "More" })).toBeNull();
    expect(panel.contains(document.activeElement)).toBe(true);

    await user.keyboard("{Escape}");
    expect(screen.queryByRole("dialog", { name: "Options" })).toBeNull();
    expect(options).toHaveAttribute("aria-expanded", "false");
    expect(options).toHaveFocus();

    await user.click(options);
    expect(screen.getByRole("dialog", { name: "Options" })).toBeTruthy();
    await user.click(screen.getByRole("searchbox", { name: "Search" }));
    expect(screen.queryByRole("dialog", { name: "Options" })).toBeNull();
    expect(screen.getByRole("searchbox", { name: "Search" })).toHaveFocus();
  } finally {
    view.unmount();
    restoreLayout();
  }
});

test("on a phone removing the last chip keeps the focus in Filter, and closing each panel returns it to its trigger", async () => {
  const user = userEvent.setup();
  const restoreLayout = layOutBar({ width: 390 });
  const view = render(<PhoneRow names={["Alpha"]} />);
  try {
    const options = screen.getByRole("button", { name: "Options" });
    await user.click(options);
    await user.click(screen.getByRole("button", { name: "Filter · 1" }));
    const filter = screen.getByRole("dialog", { name: "Filter" });
    const alpha = within(filter).getByRole("button", { name: "Remove Alpha filter" });
    act(() => alpha.focus());
    await user.keyboard("{Enter}");
    expect(queryChip("Alpha")).toBeNull();
    expect(within(filter).getByRole("button", { name: "Project" })).toHaveFocus();
    await user.keyboard("{Escape}");
    expect(screen.getByRole("button", { name: "Filter" })).toHaveFocus();
    await user.keyboard("{Escape}");
    expect(options).toHaveFocus();
  } finally {
    view.unmount();
    restoreLayout();
  }
});

test("on a phone a page's own control in the panel that takes itself away hands the focus to the next control in its slot", async () => {
  const user = userEvent.setup();
  const restoreLayout = layOutBar({ width: 390 });
  const view = render(<PhoneRow names={[]} />);
  try {
    await user.click(screen.getByRole("button", { name: "Options" }));
    act(() => screen.getByRole("button", { name: "Mark all read" }).focus());
    await user.keyboard("{Enter}");
    expect(screen.queryByRole("button", { name: "Mark all read" })).toBeNull();
    expect(screen.getByRole("dialog", { name: "Options" })).toBeTruthy();
    expect(screen.getByRole("button", { name: "View" })).toHaveFocus();
  } finally {
    view.unmount();
    restoreLayout();
  }
});

test("on a phone the main action follows Options in the bar, filled and drawn as its icon", async () => {
  const user = userEvent.setup();
  const onPress = mock(() => undefined);
  const restoreLayout = layOutBar({ width: 390 });
  const view = render(<PhoneRow main={pressAction("Create", { onPress })} names={[]} />);
  try {
    const main = screen.getByRole("button", { name: "Create" });
    const options = screen.getByRole("button", { name: "Options" });
    expectSameElements(within(row()).getAllByRole("button"), [options, main]);
    expect(main).toHaveClass("bg-primary");
    expect(main).toHaveTextContent(/^$/);
    await user.click(main);
    expect(onPress).toHaveBeenCalledTimes(1);
  } finally {
    view.unmount();
    restoreLayout();
  }
});
