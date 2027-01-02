import { expect, mock, spyOn, test } from "bun:test";
import { holdModal } from "@legion/design/ui";
import { act, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useLayoutEffect, useRef, useState } from "react";

import { layOutBar } from "../__tests__/chips-line";
import { installResizeObserver } from "../__tests__/scroll-box";
import { KeymapProvider } from "../features/shell/KeymapProvider";
import { appKeymap, type KeymapScope, useKeymapScope } from "../features/shell/keymap";
import { type ControlRowScope, openRowControl } from "./control-keys";
import { CONTROL, controlIn } from "./control-names";
import type { DisplayMenuSection } from "./DisplayMenu";
import { ControlRow } from "./list/ControlRow";

const FILTER_KEY = "{Shift>}F{/Shift}";
const VIEW_KEY = "{Shift>}V{/Shift}";

const SORTS: DisplayMenuSection["options"] = [
  { label: "Newest first", value: "newest" },
  { label: "Priority", value: "priority" },
];

function Scoped({
  children,
  scope,
}: {
  readonly children: ReactNode;
  readonly scope: KeymapScope;
}): ReactNode {
  useKeymapScope(scope);
  return children;
}

function OpenModal({
  children,
  label,
}: {
  readonly children?: ReactNode;
  readonly label: string;
}): ReactNode {
  const modal = useRef<HTMLDivElement>(null);
  useLayoutEffect(() => (modal.current === null ? undefined : holdModal(modal.current)), []);
  return (
    <div aria-label={label} aria-modal="true" ref={modal} role="dialog">
      {children}
    </div>
  );
}

function KeyedRow({
  display = true,
  keyScope,
  narrowDisplayInMore,
  standsOpen = false,
}: {
  readonly display?: boolean;
  readonly keyScope?: ControlRowScope;
  readonly narrowDisplayInMore?: boolean;
  readonly standsOpen?: boolean;
}): ReactNode {
  const [filterOpen, setFilterOpen] = useState(standsOpen);
  const [viewOpen, setViewOpen] = useState(false);
  const [sort, setSort] = useState("newest");
  return (
    <ControlRow
      actions={[{ label: "Export", more: true, onPress: () => undefined }]}
      display={
        display
          ? {
              label: "View",
              onOpenChange: setViewOpen,
              open: viewOpen,
              sections: [
                { id: "sort", label: "Sort by", onChange: setSort, options: SORTS, value: sort },
              ],
            }
          : undefined
      }
      filter={{
        count: 0,
        fields: () =>
          ["Project", "Priority"].map((label) => ({
            id: label.toLowerCase(),
            kind: "one" as const,
            label,
            onChange: () => undefined,
            options: [{ label: "Any", value: "" }],
            value: "",
          })),
        focusOnOpen: !standsOpen,
        onOpenChange: setFilterOpen,
        open: filterOpen,
      }}
      keyScope={keyScope}
      narrowDisplayInMore={narrowDisplayInMore}
      search={{ label: "Search", onChange: () => undefined, value: "" }}
    />
  );
}

function focusPage(): void {
  act(() => {
    if (document.activeElement instanceof HTMLElement) document.activeElement.blur();
  });
}

function registered(): string[] {
  return appKeymap
    .describe()
    .map(({ enabled, id, keys, label, scope }) =>
      [scope, id, keys.join(","), label, enabled ? "applies" : "does not apply"].join(" | ")
    );
}

test("in the page's scope Shift+F and Shift+V open the filter panel and the View menu on their first control, and Escape hands the focus back to where it was", async () => {
  const user = userEvent.setup();
  const view = render(
    <KeymapProvider>
      <Scoped scope="inbox">
        <button type="button">A row</button>
        <KeyedRow keyScope="inbox" />
      </Scoped>
    </KeymapProvider>
  );
  try {
    focusPage();
    await user.keyboard(FILTER_KEY);
    expect(screen.getByRole("dialog", { name: "Filter" })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Project" })).toHaveFocus();
    await user.keyboard("{Escape}");
    expect(screen.queryByRole("dialog", { name: "Filter" })).toBeNull();
    expect(document.body).toHaveFocus();

    const row = screen.getByRole("button", { name: "A row" });
    act(() => row.focus());
    await user.keyboard(VIEW_KEY);
    expect(screen.getByRole("dialog", { name: "View" })).toBeInTheDocument();
    expect(screen.getByRole("radio", { name: "Newest first" })).toHaveFocus();
    await user.keyboard("{Escape}");
    expect(screen.queryByRole("dialog", { name: "View" })).toBeNull();
    expect(row).toHaveFocus();
  } finally {
    view.unmount();
  }
});

test("a panel a key opened and Tab or a press on its trigger closed leaves the focus on its trigger, though an Escape came before", async () => {
  const user = userEvent.setup();
  const view = render(
    <KeymapProvider>
      <Scoped scope="inbox">
        <button type="button">A row</button>
        <KeyedRow keyScope="inbox" />
      </Scoped>
    </KeymapProvider>
  );
  try {
    const row = screen.getByRole("button", { name: "A row" });
    const trigger = screen.getByRole("button", { name: "Filter" });
    act(() => row.focus());
    await user.keyboard(FILTER_KEY);
    await user.tab();
    await user.tab();
    expect(screen.queryByRole("dialog", { name: "Filter" })).toBeNull();
    expect(trigger).toHaveFocus();

    act(() => row.focus());
    await user.keyboard(FILTER_KEY);
    expect(screen.getByRole("button", { name: "Project" })).toHaveFocus();
    act(() => {
      row.dispatchEvent(new KeyboardEvent("keydown", { bubbles: true, key: "Escape" }));
    });
    expect(screen.getByRole("dialog", { name: "Filter" })).toBeInTheDocument();
    const rowTakesFocus = mock(() => undefined);
    row.addEventListener("focus", rowTakesFocus);
    await user.click(trigger);
    expect(screen.queryByRole("dialog", { name: "Filter" })).toBeNull();
    expect(rowTakesFocus).not.toHaveBeenCalled();
    expect(trigger).toHaveFocus();
  } finally {
    view.unmount();
  }
});

test("a panel a key opened and a press elsewhere closed is no longer the key's, so Escape after a press on the trigger that moves no focus, as in Safari, goes to the trigger", async () => {
  const user = userEvent.setup();
  const view = render(
    <KeymapProvider>
      <Scoped scope="inbox">
        <button type="button">A row</button>
        <p>Words</p>
        <KeyedRow keyScope="inbox" />
      </Scoped>
    </KeymapProvider>
  );
  try {
    const trigger = screen.getByRole("button", { name: "Filter" });
    act(() => screen.getByRole("button", { name: "A row" }).focus());
    await user.keyboard(FILTER_KEY);
    act(() => screen.getByRole("button", { name: "Project" }).blur());
    await user.click(screen.getByText("Words"));
    expect(screen.queryByRole("dialog", { name: "Filter" })).toBeNull();
    expect(document.body).toHaveFocus();

    act(() => trigger.click());
    expect(screen.getByRole("button", { name: "Project" })).toHaveFocus();
    await user.keyboard("{Escape}");
    expect(screen.queryByRole("dialog", { name: "Filter" })).toBeNull();
    expect(trigger).toHaveFocus();
  } finally {
    view.unmount();
  }
});

test("Escape leaves the focus on the trigger once the place the key was pressed on has left the page", async () => {
  const user = userEvent.setup();
  const page = (rowDrawn: boolean) => (
    <KeymapProvider>
      <Scoped scope="inbox">
        <KeyedRow keyScope="inbox" />
        {rowDrawn ? <button type="button">A row</button> : null}
      </Scoped>
    </KeymapProvider>
  );
  const view = render(page(true));
  try {
    act(() => screen.getByRole("button", { name: "A row" }).focus());
    await user.keyboard(FILTER_KEY);
    view.rerender(page(false));
    await user.keyboard("{Escape}");
    expect(screen.queryByRole("dialog", { name: "Filter" })).toBeNull();
    expect(screen.getByRole("button", { name: "Filter" })).toHaveFocus();
  } finally {
    view.unmount();
  }
});

test("Shift+F on a filter panel that already stands open puts the focus in it and closes nothing", async () => {
  const user = userEvent.setup();
  const view = render(
    <KeymapProvider>
      <Scoped scope="board">
        <KeyedRow keyScope="board" standsOpen />
      </Scoped>
    </KeymapProvider>
  );
  try {
    const panel = screen.getByRole("dialog", { name: "Filter" });
    focusPage();
    await user.keyboard(FILTER_KEY);
    expect(screen.getByRole("dialog", { name: "Filter" })).toBe(panel);
    expect(screen.getByRole("button", { name: "Project" })).toHaveFocus();
    await user.keyboard("{Escape}");
    expect(screen.queryByRole("dialog", { name: "Filter" })).toBeNull();
    expect(document.body).toHaveFocus();
  } finally {
    view.unmount();
  }
});

test("neither key acts while the reader types", async () => {
  const user = userEvent.setup();
  const view = render(
    <KeymapProvider>
      <Scoped scope="inbox">
        <KeyedRow keyScope="inbox" />
        <input aria-label="Reply" />
      </Scoped>
    </KeymapProvider>
  );
  try {
    const box = screen.getByRole("textbox", { name: "Reply" });
    await user.click(box);
    await user.keyboard(`${FILTER_KEY}${VIEW_KEY}`);
    expect(box).toHaveValue("FV");
    expect(screen.queryByRole("dialog")).toBeNull();
  } finally {
    view.unmount();
  }
});

test("each scope's bar registers its own actions, the drawer's the Inbox's, and a bar with no scope none", () => {
  const registeredBy = (keyScope?: ControlRowScope) => {
    const bar = <KeyedRow keyScope={keyScope} />;
    const view = render(keyScope === "dialog" ? <OpenModal label="Drawer">{bar}</OpenModal> : bar);
    try {
      return registered();
    } finally {
      view.unmount();
    }
  };
  const filter = (scope: string, id: string) =>
    `${scope} | ${id} | Shift+F | Open the filter panel | applies`;
  const display = (scope: string, id: string) =>
    `${scope} | ${id} | Shift+V | Open the display menu | applies`;
  expect(registeredBy("agents")).toEqual([filter("agents", "agents.filter")]);
  expect(registeredBy("board")).toEqual([filter("board", "board.filter")]);
  expect(registeredBy("project")).toEqual([
    filter("project", "project.filter"),
    display("project", "project.display"),
  ]);
  expect(registeredBy("inbox")).toEqual([
    filter("inbox", "inbox.filter"),
    display("inbox", "inbox.display"),
  ]);
  expect(registeredBy("dialog")).toEqual([
    filter("dialog", "inbox.filter"),
    display("dialog", "inbox.display"),
  ]);
  expect(registeredBy()).toEqual([]);
});

test("a key applies only while the bar draws its control", () => {
  const view = render(<KeyedRow display={false} keyScope="inbox" />);
  try {
    expect(registered()).toEqual([
      "inbox | inbox.filter | Shift+F | Open the filter panel | applies",
      "inbox | inbox.display | Shift+V | Open the display menu | does not apply",
    ]);
  } finally {
    view.unmount();
  }
});

test("on a narrow bar that keeps View in More, Shift+V opens the View menu there, and one Escape closes both and hands the focus back", async () => {
  const user = userEvent.setup();
  const restore = layOutBar({ width: 390 });
  const view = render(
    <KeymapProvider>
      <Scoped scope="inbox">
        <button type="button">A row</button>
        <KeyedRow keyScope="inbox" narrowDisplayInMore />
      </Scoped>
    </KeymapProvider>
  );
  try {
    const row = screen.getByRole("button", { name: "A row" });
    const more = screen.getByRole("button", { name: "More" });
    expect(screen.queryByRole("button", { name: "View" })).toBeNull();
    for (const from of [row, document.body]) {
      if (from === row) act(() => row.focus());
      else focusPage();
      await user.keyboard(VIEW_KEY);
      expect(await screen.findByRole("dialog", { name: "View" })).toBeInTheDocument();
      expect(screen.getByRole("radio", { name: "Newest first" })).toHaveFocus();
      await user.keyboard("{Escape}");
      expect(screen.queryByRole("dialog", { name: "View" })).toBeNull();
      expect(more).toHaveAttribute("aria-expanded", "false");
      expect(from).toHaveFocus();
    }

    await user.click(more);
    await user.click(screen.getByRole("menuitem", { name: "View" }));
    await user.keyboard("{Escape}");
    expect(screen.getByRole("menuitem", { name: "View" })).toHaveFocus();
    expect(more).toHaveAttribute("aria-expanded", "true");
  } finally {
    view.unmount();
    restore();
  }
});

test("on a narrow bar with no View menu, Shift+V does not apply", () => {
  const restore = layOutBar({ width: 390 });
  const view = render(<KeyedRow display={false} keyScope="inbox" narrowDisplayInMore />);
  try {
    expect(screen.getByRole("button", { name: "More" })).toBeInTheDocument();
    expect(registered()).toContain(
      "inbox | inbox.display | Shift+V | Open the display menu | does not apply"
    );
  } finally {
    view.unmount();
    restore();
  }
});

test("a press reaches the drawer's bar alone, also beside a closed dialog, and no bar while another dialog is open over the drawer", async () => {
  const user = userEvent.setup();
  const page = (over: boolean, under: "agents" | "inbox") => (
    <KeymapProvider>
      <Scoped scope={under}>
        <section aria-label="Page">
          <KeyedRow keyScope={under} />
        </section>
        <Scoped scope="dialog">
          <OpenModal label="Drawer">
            <KeyedRow keyScope="dialog" />
            {over ? <OpenModal label="Compose" /> : null}
          </OpenModal>
          <div aria-label="Closed" aria-modal="true" hidden role="dialog" />
        </Scoped>
      </Scoped>
    </KeymapProvider>
  );
  const view = render(page(true, "agents"));
  try {
    const triggerIn = (name: string, role: string) =>
      controlIn(screen.getByRole(role, { name }), CONTROL.panelTrigger);
    focusPage();
    await user.keyboard(FILTER_KEY);
    expect(triggerIn("Drawer", "dialog")).toHaveAttribute("aria-expanded", "false");
    expect(triggerIn("Page", "region")).toHaveAttribute("aria-expanded", "false");

    for (const under of ["agents", "inbox"] as const) {
      view.rerender(page(false, under));
      focusPage();
      await user.keyboard(FILTER_KEY);
      expect(triggerIn("Drawer", "dialog")).toHaveAttribute("aria-expanded", "true");
      expect(triggerIn("Page", "region")).toHaveAttribute("aria-expanded", "false");
      await user.keyboard("{Escape}");
    }
  } finally {
    view.unmount();
  }
});

function InboxPage(): ReactNode {
  return (
    <KeymapProvider>
      <Scoped scope="inbox">
        <button type="button">A row</button>
        <KeyedRow keyScope="inbox" narrowDisplayInMore />
      </Scoped>
    </KeymapProvider>
  );
}

test("Escape hands the focus back to where Shift+V was pressed though the bar widened while its View menu stood open, and More is closed", async () => {
  const user = userEvent.setup();
  const sizes = installResizeObserver();
  const bar = { width: 639 };
  const restore = layOutBar(bar);
  const view = render(<InboxPage />);
  try {
    const row = screen.getByRole("button", { name: "A row" });
    act(() => row.focus());
    await user.keyboard(VIEW_KEY);
    expect(await screen.findByRole("dialog", { name: "View" })).toBeInTheDocument();
    bar.width = 640;
    sizes.resize();
    expect(screen.getByRole("dialog", { name: "View" })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "View" })).toHaveAttribute("aria-expanded", "true");
    expect(screen.getByRole("radio", { name: "Newest first" })).toHaveFocus();
    await user.keyboard("{Escape}");
    expect(screen.queryByRole("dialog", { name: "View" })).toBeNull();
    expect(screen.getByRole("button", { name: "More" })).toHaveAttribute("aria-expanded", "false");
    expect(row).toHaveFocus();
  } finally {
    view.unmount();
    restore();
    sizes.restore();
  }
});

test("a bar that narrows closes the View menu Shift+V opened and hands the focus back to where the key was pressed", async () => {
  const user = userEvent.setup();
  const sizes = installResizeObserver();
  const bar = { width: 640 };
  const restore = layOutBar(bar);
  const view = render(<InboxPage />);
  try {
    const row = screen.getByRole("button", { name: "A row" });
    act(() => row.focus());
    await user.keyboard(VIEW_KEY);
    expect(screen.getByRole("dialog", { name: "View" })).toBeInTheDocument();
    bar.width = 639;
    sizes.resize();
    expect(screen.queryByRole("dialog", { name: "View" })).toBeNull();
    expect(row).toHaveFocus();
  } finally {
    view.unmount();
    restore();
    sizes.restore();
  }
});

test("a View menu Shift+V opened in More and a press elsewhere closed with it is no longer the key's, so Escape after a press opened it again and the bar widened goes to the menu's own button", async () => {
  const user = userEvent.setup();
  const sizes = installResizeObserver();
  const bar = { width: 639 };
  const restore = layOutBar(bar);
  const view = render(
    <>
      <p>Words</p>
      <InboxPage />
    </>
  );
  try {
    const more = screen.getByRole("button", { name: "More" });
    act(() => screen.getByRole("button", { name: "A row" }).focus());
    await user.keyboard(VIEW_KEY);
    expect(await screen.findByRole("dialog", { name: "View" })).toBeInTheDocument();
    focusPage();
    await user.click(screen.getByText("Words"));
    expect(screen.queryByRole("dialog", { name: "View" })).toBeNull();
    expect(more).toHaveAttribute("aria-expanded", "false");

    await user.click(more);
    await user.click(screen.getByRole("menuitem", { name: "View" }));
    bar.width = 640;
    sizes.resize();
    expect(screen.getByRole("dialog", { name: "View" })).toBeInTheDocument();
    await user.keyboard("{Escape}");
    expect(screen.queryByRole("dialog", { name: "View" })).toBeNull();
    expect(screen.getByRole("button", { name: "View" })).toHaveFocus();
  } finally {
    view.unmount();
    restore();
    sizes.restore();
  }
});

test("Escape on the View menu Shift+V opened in More leaves the focus on More once the place the key was pressed on has left the page", async () => {
  const user = userEvent.setup();
  const sizes = installResizeObserver();
  const restore = layOutBar({ width: 639 });
  const page = (rowDrawn: boolean) => (
    <KeymapProvider>
      <Scoped scope="inbox">
        {rowDrawn ? <button type="button">A row</button> : null}
        <KeyedRow keyScope="inbox" narrowDisplayInMore />
      </Scoped>
    </KeymapProvider>
  );
  const view = render(page(true));
  try {
    act(() => screen.getByRole("button", { name: "A row" }).focus());
    await user.keyboard(VIEW_KEY);
    expect(await screen.findByRole("dialog", { name: "View" })).toBeInTheDocument();
    view.rerender(page(false));
    await user.keyboard("{Escape}");
    expect(screen.queryByRole("dialog", { name: "View" })).toBeNull();
    expect(screen.getByRole("button", { name: "More" })).toHaveFocus();
  } finally {
    view.unmount();
    restore();
    sizes.restore();
  }
});

test("inside an open panel neither key acts, and Escape still hands the focus back to where the panel's key was pressed", async () => {
  const user = userEvent.setup();
  const view = render(<InboxPage />);
  try {
    const row = screen.getByRole("button", { name: "A row" });
    for (const [key, panel] of [
      [FILTER_KEY, "Filter"],
      [VIEW_KEY, "View"],
    ] as const) {
      act(() => row.focus());
      await user.keyboard(key);
      if (panel === "Filter") act(() => screen.getByRole("button", { name: "Priority" }).focus());
      const focused = document.activeElement;
      await user.keyboard(`${FILTER_KEY}${VIEW_KEY}`);
      expect(screen.getAllByRole("dialog")).toEqual([screen.getByRole("dialog", { name: panel })]);
      expect(document.activeElement).toBe(focused);
      await user.keyboard("{Escape}");
      expect(screen.queryByRole("dialog")).toBeNull();
      expect(row).toHaveFocus();
    }
  } finally {
    view.unmount();
  }
});

test("a page that leaves with a key's panel open takes the key's listeners with it", async () => {
  const user = userEvent.setup();
  const added = spyOn(window, "addEventListener");
  const view = render(<InboxPage />);
  try {
    await user.keyboard(FILTER_KEY);
    const signals = added.mock.calls.flatMap(([, , options]) =>
      typeof options === "object" && options.signal !== undefined ? [options.signal] : []
    );
    expect(signals.map(({ aborted }) => aborted)).toEqual([false, false]);
    view.unmount();
    expect(signals.map(({ aborted }) => aborted)).toEqual([true, true]);
  } finally {
    view.unmount();
    added.mockRestore();
  }
});

test("a bar that goes with a key's panel open hands the focus back to where the key was pressed, unless another control took it", async () => {
  const user = userEvent.setup();
  const page = (form: "wide" | "phone", takes = false) => (
    <KeymapProvider>
      <Scoped scope="inbox">
        <button type="button">A row</button>
        <KeyedRow key={form} keyScope="inbox" />
        {takes ? (
          <button ref={(taker) => taker?.focus()} type="button">
            Takes the focus
          </button>
        ) : null}
      </Scoped>
    </KeymapProvider>
  );
  const view = render(page("wide"));
  try {
    const row = screen.getByRole("button", { name: "A row" });
    act(() => row.focus());
    await user.keyboard(FILTER_KEY);
    await act(async () => view.rerender(page("phone")));
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(row).toHaveFocus();

    await user.keyboard(FILTER_KEY);
    expect(screen.getByRole("dialog", { name: "Filter" })).toBeInTheDocument();
    await act(async () => view.rerender(page("wide", true)));
    expect(screen.getByRole("button", { name: "Takes the focus" })).toHaveFocus();
  } finally {
    view.unmount();
  }
});

test("Shift+V on a narrow bar opens the View menu of its own More while another bar's More stands open", async () => {
  const user = userEvent.setup();
  const restore = layOutBar({ width: 390 });
  const view = render(
    <>
      <section aria-label="First">
        <KeyedRow narrowDisplayInMore />
      </section>
      <section aria-label="Second">
        <KeyedRow narrowDisplayInMore />
      </section>
    </>
  );
  try {
    const [first, second] = ["First", "Second"].map((name) =>
      controlIn(screen.getByRole("region", { name }), CONTROL.controlRow)
    ) as [HTMLElement, HTMLElement];
    const moreIn = (row: HTMLElement) => controlIn(row, CONTROL.moreMenu) as HTMLElement;
    await user.click(moreIn(first));
    const held = screen.getByRole("menuitem", { name: "View" });
    await act(async () => {
      openRowControl(second, CONTROL.displayMenu);
    });
    expect(moreIn(second)).toHaveAttribute("aria-expanded", "true");
    expect(await screen.findByRole("dialog", { name: "View" })).toBeInTheDocument();
    expect(held).toHaveAttribute("aria-expanded", "false");
  } finally {
    view.unmount();
    restore();
  }
});

test("openRowControl answers whether the bar draws the control", () => {
  const view = render(<KeyedRow display={false} />);
  try {
    const bar = controlIn(document, CONTROL.controlRow) as HTMLElement;
    let opened = false;
    act(() => {
      opened = openRowControl(bar, CONTROL.displayMenu);
    });
    expect(opened).toBe(false);
    act(() => {
      opened = openRowControl(bar, CONTROL.panelTrigger);
    });
    expect(opened).toBe(true);
    expect(screen.getByRole("dialog", { name: "Filter" })).toBeInTheDocument();
  } finally {
    view.unmount();
  }
});
