import { afterEach, beforeEach, describe, expect, type Mock, mock, spyOn, test } from "bun:test";
import { act, cleanup, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { createRef, type ReactNode, type Ref, useImperativeHandle, useState } from "react";

import type { BarActionProps } from "./BarAction";
import { MoreMenu, type MoreMenuProps } from "./MoreMenu";
import * as loader from "./panel-parts-loader";
import { loadPanelParts, resetPanelParts } from "./panel-parts-store";

const ICON = "funnel";

function action(label: string, more: Partial<BarActionProps> = {}): BarActionProps {
  return { icon: ICON, label, onPress: () => undefined, ...more };
}

test("its items are menu items, a check item where the action carries a checked state, and the arrow keys walk them", async () => {
  const user = userEvent.setup();
  const view = render(
    <MoreMenu
      actions={[
        action("Mark all read"),
        action("Show Icebox", { checked: false }),
        action("Lanes", { checked: true }),
      ]}
    />
  );
  try {
    await user.click(screen.getByRole("button", { name: "More" }));
    const menu = screen.getByRole("menu", { name: "More" });
    const mark = within(menu).getByRole("menuitem", { name: "Mark all read" });
    const icebox = within(menu).getByRole("menuitemcheckbox", { name: "Show Icebox" });
    const lanes = within(menu).getByRole("menuitemcheckbox", { name: "Lanes" });
    expect(icebox).toHaveAttribute("aria-checked", "false");
    expect(lanes).toHaveAttribute("aria-checked", "true");
    expect(mark).toHaveFocus();
    await user.keyboard("{ArrowDown}");
    expect(icebox).toHaveFocus();
    await user.keyboard("{ArrowDown}");
    expect(lanes).toHaveFocus();
    await user.keyboard("{ArrowUp}");
    expect(icebox).toHaveFocus();
  } finally {
    view.unmount();
  }
});

test("a press on an item shuts the menu, puts the reader back on More, and calls the page's handler; a check item leaves it open", async () => {
  const user = userEvent.setup();
  const marked = mock(() => {});
  const flipped = mock(() => {});
  const view = render(
    <MoreMenu
      actions={[
        action("Mark all read", { onPress: marked }),
        action("Show Icebox", { checked: false, onPress: flipped }),
      ]}
    />
  );
  try {
    const more = screen.getByRole("button", { name: "More" });
    await user.click(more);
    await user.click(screen.getByRole("menuitemcheckbox", { name: "Show Icebox" }));
    expect(flipped).toHaveBeenCalledTimes(1);
    expect(screen.getByRole("menu", { name: "More" })).toBeTruthy();
    await user.click(screen.getByRole("menuitem", { name: "Mark all read" }));
    expect(marked).toHaveBeenCalledTimes(1);
    expect(screen.queryByRole("menu")).toBeNull();
    expect(more).toHaveFocus();
  } finally {
    view.unmount();
  }
});

function MoreWithView({ actions }: { actions: readonly BarActionProps[] }): ReactNode {
  const [open, setOpen] = useState(false);
  const [value, setValue] = useState("board");
  return (
    <MoreMenu
      actions={actions}
      display={{
        label: "View",
        onOpenChange: setOpen,
        open,
        sections: [
          {
            id: "layout",
            onChange: setValue,
            options: [
              { label: "Board", value: "board" },
              { label: "List", value: "list" },
            ],
            value,
          },
        ],
      }}
    />
  );
}

test("More says that it opens a menu, and the menu stands in no dialog", async () => {
  const user = userEvent.setup();
  const view = render(<MoreMenu actions={[action("Mark all read")]} />);
  try {
    const more = screen.getByRole("button", { name: "More" });
    expect(more).toHaveAttribute("aria-haspopup", "menu");
    expect(more).toHaveAttribute("aria-expanded", "false");
    await user.click(more);
    expect(more).toHaveAttribute("aria-expanded", "true");
    expect(screen.getByRole("menu", { name: "More" })).toBeTruthy();
    expect(screen.queryByRole("dialog")).toBeNull();
    await user.click(more);
    expect(screen.queryByRole("menu")).toBeNull();
    expect(more).toHaveFocus();
  } finally {
    view.unmount();
  }
});

function MoreOnAPage(): ReactNode {
  return (
    <>
      <MoreWithView actions={[action("Mark all read")]} />
      <button type="button">Elsewhere</button>
    </>
  );
}

test("a press outside More takes effect at its click, not when it begins", async () => {
  const user = userEvent.setup();
  render(<MoreOnAPage />);
  const elsewhere = screen.getByRole("button", { name: "Elsewhere" });
  await user.click(screen.getByRole("button", { name: "More" }));
  await user.pointer({ keys: "[MouseLeft>]", target: elsewhere });
  expect(screen.getByRole("menu", { name: "More" })).toBeTruthy();
  await user.pointer({ keys: "[/MouseLeft]", target: elsewhere });
  expect(screen.queryByRole("menu")).toBeNull();
  expect(elsewhere).toHaveFocus();
});

test("a click with no pointer, as a screen reader sends it, shuts More too", async () => {
  const user = userEvent.setup();
  render(<MoreOnAPage />);
  const more = screen.getByRole("button", { name: "More" });
  await user.click(more);
  act(() => screen.getByRole("button", { name: "Elsewhere" }).click());
  expect(screen.queryByRole("menu")).toBeNull();
  expect(more).toHaveFocus();
});

for (const [from, to] of [
  ["Mark all read", "Elsewhere"],
  ["Elsewhere", "Mark all read"],
] as const) {
  test(`a press that begins on ${from} and ends on ${to} leaves More open`, async () => {
    const user = userEvent.setup();
    render(<MoreOnAPage />);
    await user.click(screen.getByRole("button", { name: "More" }));
    await user.pointer([
      { keys: "[MouseLeft>]", target: screen.getByText(from) },
      { target: screen.getByText(to) },
      { keys: "[/MouseLeft]" },
    ]);
    expect(screen.getByRole("menu", { name: "More" })).toBeTruthy();
  });
}

test("a press outside shuts View with the More that holds it, so More opens again without View", async () => {
  const user = userEvent.setup();
  render(<MoreOnAPage />);
  const more = screen.getByRole("button", { name: "More" });
  await user.click(more);
  await user.click(screen.getByRole("menuitem", { name: "View" }));
  expect(screen.getByRole("dialog", { name: "View" })).toBeTruthy();
  await user.click(screen.getByRole("button", { name: "Elsewhere" }));
  expect(screen.queryByRole("menu")).toBeNull();
  await user.click(more);
  expect(screen.getByRole("menuitem", { name: "View" })).toHaveFocus();
  expect(screen.queryByRole("dialog")).toBeNull();
});

interface ViewPage {
  readonly drawAgain: () => void;
  readonly dropView: () => void;
}

function MoreThatDropsView({ page }: { page: Ref<ViewPage> }): ReactNode {
  const [open, setOpen] = useState(false);
  const [shown, setShown] = useState(true);
  const [, setDrawn] = useState(0);
  useImperativeHandle(
    page,
    () => ({ drawAgain: () => setDrawn((drawn) => drawn + 1), dropView: () => setShown(false) }),
    []
  );
  return (
    <MoreMenu
      actions={[action("Mark all read")]}
      display={
        shown
          ? {
              label: "View",
              onOpenChange: setOpen,
              open,
              sections: [
                {
                  id: "layout",
                  onChange: () => undefined,
                  options: [{ label: "Board", value: "board" }],
                  value: "board",
                },
              ],
            }
          : undefined
      }
    />
  );
}

test("a page that takes View away while View is open shuts More, and a page drawn again with View still there leaves More open", async () => {
  const user = userEvent.setup();
  const page = createRef<ViewPage>();
  render(<MoreThatDropsView page={page} />);
  await user.click(screen.getByRole("button", { name: "More" }));
  await user.click(screen.getByRole("menuitem", { name: "View" }));
  expect(screen.getByRole("dialog", { name: "View" })).toBeTruthy();

  act(() => page.current?.drawAgain());
  expect(screen.getByRole("menu", { name: "More" })).toBeTruthy();
  expect(screen.getByRole("dialog", { name: "View" })).toBeTruthy();

  act(() => page.current?.dropView());
  expect(screen.queryByRole("menu")).toBeNull();
});

test("a page that takes View away while View is shut leaves More open", async () => {
  const user = userEvent.setup();
  const page = createRef<ViewPage>();
  render(<MoreThatDropsView page={page} />);
  await user.click(screen.getByRole("button", { name: "More" }));

  act(() => page.current?.dropView());

  expect(screen.getByRole("menu", { name: "More" })).toBeTruthy();
  expect(screen.queryByRole("menuitem", { name: "View" })).toBeNull();
});

test("the arrow keys go round from the last item to the first and back", async () => {
  const user = userEvent.setup();
  const view = render(<MoreMenu actions={[action("Mark all read"), action("Upload")]} />);
  try {
    await user.click(screen.getByRole("button", { name: "More" }));
    const first = screen.getByRole("menuitem", { name: "Mark all read" });
    const last = screen.getByRole("menuitem", { name: "Upload" });
    await user.keyboard("{ArrowUp}");
    await waitFor(() => expect(last).toHaveFocus());
    await user.keyboard("{ArrowDown}");
    await waitFor(() => expect(first).toHaveFocus());
  } finally {
    view.unmount();
  }
});

for (const shift of [false, true]) {
  test(`${shift ? "Shift+Tab" : "Tab"} on an item shuts the menu`, async () => {
    const user = userEvent.setup();
    const view = render(<MoreMenu actions={[action("Mark all read"), action("Upload")]} />);
    try {
      await user.click(screen.getByRole("button", { name: "More" }));
      expect(screen.getByRole("menuitem", { name: "Mark all read" })).toHaveFocus();
      await user.tab({ shift });
      expect(screen.queryByRole("menu")).toBeNull();
    } finally {
      view.unmount();
    }
  });
}

const ENDS = [
  { end: "first", key: "ArrowDown", name: "Mark all read" },
  { end: "last", key: "ArrowUp", name: "Upload" },
];

for (const { end, key, name } of ENDS) {
  test(`${key} on the closed More opens the menu on its ${end} item`, async () => {
    const user = userEvent.setup();
    const view = render(<MoreMenu actions={[action("Mark all read"), action("Upload")]} />);
    try {
      screen.getByRole("button", { name: "More" }).focus();
      await user.keyboard(`{${key}}`);
      expect(screen.getByRole("menuitem", { name })).toHaveFocus();
    } finally {
      view.unmount();
    }
  });
}

describe("while the menu's script is on its way", () => {
  let arrive: () => Promise<void>;
  let load: Mock<typeof loader.importPanelParts>;

  beforeEach(async () => {
    const parts = await loader.importPanelParts();
    const code = Promise.withResolvers<loader.PanelParts>();
    resetPanelParts();
    load = spyOn(loader, "importPanelParts").mockImplementation(() => code.promise);
    arrive = () =>
      act(async () => {
        code.resolve(parts);
        await code.promise;
      });
  });

  afterEach(async () => {
    cleanup();
    load.mockRestore();
    resetPanelParts();
    await loadPanelParts();
  });

  for (const { end, key, name } of [
    { end: "first", key: "Enter", name: "Mark all read" },
    ...ENDS,
  ]) {
    test(`${key} on More keeps the focus there, and the menu then opens on its ${end} item`, async () => {
      const user = userEvent.setup();
      render(<MoreMenu actions={[action("Mark all read"), action("Upload")]} />);
      const more = screen.getByRole("button", { name: "More" });
      more.focus();
      await user.keyboard(`{${key}}`);
      expect(more).toHaveFocus();
      expect(more).toHaveAttribute("aria-expanded", "true");
      expect(screen.queryByRole("menu")).toBeNull();
      await arrive();
      expect(screen.getByRole("menuitem", { name })).toHaveFocus();
    });
  }

  test("a second press on More takes the menu back, and the script then opens nothing", async () => {
    const user = userEvent.setup();
    render(<MoreMenu actions={[action("Mark all read")]} />);
    const more = screen.getByRole("button", { name: "More" });
    await user.click(more);
    expect(more).toHaveAttribute("aria-expanded", "true");
    await user.click(more);
    expect(more).toHaveAttribute("aria-expanded", "false");
    await arrive();
    expect(screen.queryByRole("menu")).toBeNull();
    expect(more).toHaveFocus();
  });
});

for (const { key, label, more, role = "menuitem", sign } of [
  { key: "u", label: "Upload", sign: "↑" },
  { key: "s", label: "Show Icebox", more: { checked: false }, role: "menuitemcheckbox", sign: "✓" },
  { key: "c", label: "Columns", more: { panel: () => null }, sign: "+" },
]) {
  test(`the letter ${key} goes to ${label}, which is drawn after a ${sign}`, async () => {
    const user = userEvent.setup();
    const view = render(
      <MoreMenu
        actions={[
          action("Done", { checked: false }),
          action(label, { ...more, icon: { text: sign } }),
        ]}
      />
    );
    try {
      await user.click(screen.getByRole("button", { name: "More" }));
      expect(screen.getByRole("menuitemcheckbox", { name: "Done" })).toHaveFocus();
      await user.keyboard(key);
      expect(screen.getByRole(role, { name: label })).toHaveFocus();
    } finally {
      view.unmount();
    }
  });
}

function InboxMore({ marked }: { marked: () => void }): ReactNode {
  const [done, setDone] = useState(false);
  return (
    <MoreMenu
      actions={[
        action("Done", { checked: done, onPress: () => setDone((was) => !was) }),
        action("Mark all read", { onPress: marked }),
      ]}
    />
  );
}

for (const key of ["Space", "Enter"]) {
  test(`${key} held down on Done turns it once, and the next press turns it back`, async () => {
    const user = userEvent.setup();
    const view = render(<InboxMore marked={() => undefined} />);
    try {
      await user.click(screen.getByRole("button", { name: "More" }));
      const done = screen.getByRole("menuitemcheckbox", { name: "Done" });
      expect(done).toHaveFocus();
      await user.keyboard(`[${key}>4/]`);
      expect(done).toHaveAttribute("aria-checked", "true");
      await user.keyboard(`[${key}]`);
      expect(done).toHaveAttribute("aria-checked", "false");
    } finally {
      view.unmount();
    }
  });

  test(`${key} held down on Mark all read marks once, and the menu stays shut`, async () => {
    const user = userEvent.setup();
    const marked = mock(() => {});
    const view = render(<InboxMore marked={marked} />);
    try {
      const more = screen.getByRole("button", { name: "More" });
      await user.click(more);
      await user.keyboard(`{ArrowDown}[${key}>4/]`);
      expect(marked).toHaveBeenCalledTimes(1);
      expect(screen.queryByRole("menu")).toBeNull();
      expect(more).toHaveFocus();
    } finally {
      view.unmount();
    }
  });
}

for (const { name, sign } of [
  { name: "Mark all read", sign: "✓" },
  { name: "New document", sign: "+" },
]) {
  test(`the whole name ${name}, typed with its spaces, goes to the item and presses nothing`, async () => {
    const user = userEvent.setup();
    const pressed = mock(() => {});
    const view = render(
      <MoreMenu
        actions={[
          action("Done", { checked: false, onPress: pressed }),
          action(name, { icon: { text: sign }, onPress: pressed }),
        ]}
      />
    );
    try {
      await user.click(screen.getByRole("button", { name: "More" }));
      await user.keyboard(name.toLowerCase());
      expect(screen.getByRole("menuitem", { name })).toHaveFocus();
      expect(pressed).not.toHaveBeenCalled();
    } finally {
      view.unmount();
    }
  });
}

test("the keys of the View panel stay in it, and Escape shuts it, then the menu", async () => {
  const user = userEvent.setup();
  const view = render(<MoreWithView actions={[action("Mark all read"), action("Upload")]} />);
  try {
    const more = screen.getByRole("button", { name: "More" });
    await user.click(more);
    const item = screen.getByRole("menuitem", { name: "View" });
    expect(item).toHaveFocus();
    expect(item).toHaveAttribute("aria-haspopup", "dialog");
    await user.keyboard("{Enter}");
    const panel = screen.getByRole("dialog", { name: "View" });
    expect(within(panel).getByRole("radio", { name: "Board" })).toHaveFocus();
    await user.keyboard("{ArrowDown}");
    expect(within(panel).getByRole("radio", { name: "List" })).toHaveFocus();
    expect(within(panel).getByRole("radio", { name: "List" })).toBeChecked();
    await user.keyboard("{Escape}");
    expect(screen.queryByRole("dialog", { name: "View" })).toBeNull();
    expect(screen.getByRole("menu", { name: "More" })).toBeTruthy();
    expect(item).toHaveFocus();
    await user.keyboard("{Escape}");
    expect(screen.queryByRole("menu")).toBeNull();
    expect(more).toHaveFocus();
  } finally {
    view.unmount();
  }
});

test("an Escape held down shuts View alone, and the next Escape shuts More", async () => {
  const user = userEvent.setup();
  const view = render(<MoreWithView actions={[action("Mark all read")]} />);
  try {
    await user.click(screen.getByRole("button", { name: "More" }));
    await user.click(screen.getByRole("menuitem", { name: "View" }));
    expect(screen.getByRole("dialog", { name: "View" })).toBeInTheDocument();
    await user.keyboard("{Escape}");
    expect(screen.queryByRole("dialog", { name: "View" })).toBeNull();
    for (let repeat = 0; repeat < 3; repeat += 1) {
      const held = { bubbles: true, cancelable: true, key: "Escape", repeat: true };
      act(() => void document.activeElement?.dispatchEvent(new KeyboardEvent("keydown", held)));
    }
    expect(screen.getByRole("menuitem", { name: "View" })).toHaveFocus();
    await user.keyboard("{Escape}");
    expect(screen.queryByRole("menu")).toBeNull();
    expect(screen.getByRole("button", { name: "More" })).toHaveFocus();
  } finally {
    view.unmount();
  }
});

test("a refused item takes the focus and says why, and a press on it does nothing and leaves the menu open", async () => {
  const user = userEvent.setup();
  const pressed = mock(() => {});
  const refusal = { id: "closed", words: "This issue is closed." };
  const view = render(
    <>
      <MoreMenu
        actions={[
          action("New document", { onPress: pressed, refusal }),
          action("Show Icebox", { checked: false, onPress: pressed, refusal }),
        ]}
      />
      <p id="closed">This issue is closed.</p>
    </>
  );
  try {
    await user.click(screen.getByRole("button", { name: "More" }));
    const item = screen.getByRole("menuitem", { name: "New document" });
    const check = screen.getByRole("menuitemcheckbox", { name: "Show Icebox" });
    expect(item).toHaveFocus();
    expect(item).toHaveAttribute("aria-disabled", "true");
    expect(item).toHaveAccessibleDescription("This issue is closed.");
    await user.keyboard("{Enter}{ }");
    await user.click(check);
    expect(check).toHaveFocus();
    await user.keyboard("{Enter}{ }{ArrowUp}");
    expect(item).toHaveFocus();
    await user.click(item);
    expect(pressed).not.toHaveBeenCalled();
    expect(screen.getByRole("menu", { name: "More" })).toBeTruthy();
  } finally {
    view.unmount();
  }
});

function Leaving(): ReactNode {
  const [gone, setGone] = useState(false);
  return (
    <MoreMenu
      actions={[
        ...(gone ? [] : [action("Show Icebox", { checked: false, onPress: () => setGone(true) })]),
        action("Lanes", { checked: true }),
      ]}
    />
  );
}

test("an item whose own press takes it away hands the focus to the next one", async () => {
  const user = userEvent.setup();
  const view = render(<Leaving />);
  try {
    await user.click(screen.getByRole("button", { name: "More" }));
    await user.click(screen.getByRole("menuitemcheckbox", { name: "Show Icebox" }));
    expect(screen.queryByRole("menuitemcheckbox", { name: "Show Icebox" })).toBeNull();
    expect(screen.getByRole("menuitemcheckbox", { name: "Lanes" })).toHaveFocus();
  } finally {
    view.unmount();
  }
});

// @ts-expect-error a caller that says whether the menu is open also hears when it opens and shuts
void ({ actions: [], open: true } satisfies MoreMenuProps);

// @ts-expect-error a caller that hears when the menu opens and shuts also says whether it is open
void ({ actions: [], onOpenChange: () => undefined } satisfies MoreMenuProps);
