import { expect, mock, test } from "bun:test";
import { act, render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useState } from "react";

import { COMPOSING, KEY_CODE_229, pressInputMethodKey } from "../__tests__/input-method-keys";
import type { BarActionProps } from "./BarAction";
import { MoreMenu } from "./MoreMenu";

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

test("the arrow keys stop at the first and the last item", async () => {
  const user = userEvent.setup();
  const view = render(<MoreMenu actions={[action("Mark all read"), action("Upload")]} />);
  try {
    await user.click(screen.getByRole("button", { name: "More" }));
    const first = screen.getByRole("menuitem", { name: "Mark all read" });
    const last = screen.getByRole("menuitem", { name: "Upload" });
    await user.keyboard("{ArrowUp}");
    expect(first).toHaveFocus();
    await user.keyboard("{ArrowDown}{ArrowDown}");
    expect(last).toHaveFocus();
  } finally {
    view.unmount();
  }
});

test("Tab and Shift+Tab walk the items, and past either end they shut the menu and go back to More", async () => {
  const user = userEvent.setup();
  const view = render(<MoreMenu actions={[action("Mark all read"), action("Upload")]} />);
  try {
    const more = screen.getByRole("button", { name: "More" });
    await user.click(more);
    await user.tab();
    expect(screen.getByRole("menuitem", { name: "Upload" })).toHaveFocus();
    await user.tab({ shift: true });
    expect(screen.getByRole("menuitem", { name: "Mark all read" })).toHaveFocus();
    await user.tab({ shift: true });
    expect(screen.queryByRole("menu")).toBeNull();
    expect(more).toHaveFocus();
    await user.click(more);
    await user.tab();
    await user.tab();
    expect(screen.queryByRole("menu")).toBeNull();
    expect(more).toHaveFocus();
  } finally {
    view.unmount();
  }
});

for (const { key, label, more, role = "menuitem", sign } of [
  { key: "m", label: "Mark all read", sign: "✓" },
  { key: "u", label: "Upload", sign: "↑" },
  { key: "n", label: "New document", sign: "+" },
  { key: "n", label: "New priority", sign: "+" },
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

for (const modifier of ["Control", "Alt", "Meta"]) {
  test(`Enter with ${modifier} presses no item, and the menu stays open`, async () => {
    const user = userEvent.setup();
    const pressed = mock(() => {});
    const view = render(
      <MoreWithView
        actions={[
          action("Upload", { onPress: pressed }),
          action("Done", { checked: false, onPress: pressed }),
        ]}
      />
    );
    try {
      await user.click(screen.getByRole("button", { name: "More" }));
      for (const [role, name] of [
        ["menuitem", "View"],
        ["menuitem", "Upload"],
        ["menuitemcheckbox", "Done"],
      ] as const) {
        const item = screen.getByRole(role, { name });
        act(() => item.focus());
        await user.keyboard(`{${modifier}>}{Enter}{/${modifier}}`);
        expect(pressed, name).not.toHaveBeenCalled();
        expect(screen.queryByRole("dialog"), name).toBeNull();
        expect(item, name).toHaveFocus();
      }
      await user.keyboard("{Enter}");
      expect(pressed).toHaveBeenCalledTimes(1);
    } finally {
      view.unmount();
    }
  });
}

test("Space presses an item when it is released, and only the item it went down on", async () => {
  const user = userEvent.setup();
  const pressed = mock(() => {});
  const view = render(
    <MoreWithView
      actions={[
        action("Done", { checked: false, onPress: pressed }),
        action("Upload", { onPress: pressed }),
      ]}
    />
  );
  try {
    await user.click(screen.getByRole("button", { name: "More" }));
    await user.keyboard("[Space>]");
    expect(screen.queryByRole("dialog", { name: "View" })).toBeNull();
    await user.keyboard("[/Space]");
    expect(screen.getByRole("dialog", { name: "View" })).toBeTruthy();
    await user.keyboard("{Escape}");
    act(() => screen.getByRole("menuitemcheckbox", { name: "Done" }).focus());
    await user.keyboard("[Space>]");
    expect(pressed).not.toHaveBeenCalled();
    act(() => screen.getByRole("menuitem", { name: "Upload" }).focus());
    await user.keyboard("[/Space]");
    expect(pressed).not.toHaveBeenCalled();
    await user.keyboard("[Space>]");
    act(() => screen.getByRole("menuitemcheckbox", { name: "Done" }).focus());
    await user.keyboard("[/Space]");
    expect(pressed).not.toHaveBeenCalled();
    await user.keyboard("[Space>]");
    expect(pressed).not.toHaveBeenCalled();
    await user.keyboard("[/Space]");
    expect(pressed).toHaveBeenCalledTimes(1);
  } finally {
    view.unmount();
  }
});

test("Space held down on New document writes no space in the title the press opens", async () => {
  const user = userEvent.setup();
  const view = render(
    <>
      <MoreMenu
        actions={[
          action("New document", { onPress: () => screen.getByLabelText("Title").focus() }),
        ]}
      />
      <input aria-label="Title" />
    </>
  );
  try {
    await user.click(screen.getByRole("button", { name: "More" }));
    await user.keyboard("[Space>4/]");
    expect(screen.getByLabelText("Title")).toHaveFocus();
    expect(screen.getByLabelText("Title")).toHaveValue("");
  } finally {
    view.unmount();
  }
});

for (const [mark, marked] of [
  ["isComposing", COMPOSING],
  ["key code 229", KEY_CODE_229],
] as const) {
  test(`Space of an input method, marked by ${mark}, presses no item, and the next Space does`, async () => {
    const pressed = mock(() => {});
    const user = userEvent.setup();
    const view = render(<MoreMenu actions={[action("Upload", { onPress: pressed })]} />);
    try {
      await user.click(screen.getByRole("button", { name: "More" }));
      await user.keyboard("[Space>]");
      pressInputMethodKey(screen.getByRole("menuitem", { name: "Upload" }), " ", marked);
      await user.keyboard("[/Space]");
      expect(pressed).not.toHaveBeenCalled();
      await user.keyboard("[Space]");
      expect(pressed).toHaveBeenCalledTimes(1);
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
    await user.click(item);
    await user.keyboard("{ArrowDown}");
    expect(check).toHaveFocus();
    await user.keyboard("{Enter}{ }");
    await user.click(check);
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
