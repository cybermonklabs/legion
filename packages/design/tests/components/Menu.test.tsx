import { expect, mock, test } from "bun:test";
import {
  Menu,
  MenuCheckboxItem,
  MenuGroup,
  MenuGroupLabel,
  MenuItem,
  MenuPopup,
  MenuRadioGroup,
  MenuRadioItem,
  MenuSeparator,
  MenuSub,
  MenuSubTrigger,
  MenuTrigger,
} from "@legion/design/components/Menu";
import { KeymapProvider } from "@legion/design/shell/KeymapProvider";
import { useKeymap } from "@legion/design/shell/keymap";
import { onFakeClock, tick } from "@legion/design/testing/fake-clock";
import { userOnFakeClock } from "@legion/design/testing/user";
import { act, render, screen, within } from "@testing-library/react";
import type { UserEvent } from "@testing-library/user-event";
import { useState } from "react";

function Example({
  showTrigger = true,
  held = false,
  defaultOpen = false,
  onAction = () => {},
}: {
  showTrigger?: boolean;
  held?: boolean;
  defaultOpen?: boolean;
  onAction?: () => void;
}) {
  return (
    <>
      <Menu held={held} defaultOpen={defaultOpen}>
        <section data-dialog-return="" tabIndex={-1} data-testid="successor">
          {showTrigger && <MenuTrigger>Actions</MenuTrigger>}
        </section>
        <MenuPopup aria-label="Actions">
          <MenuGroup>
            <MenuGroupLabel>Issue actions</MenuGroupLabel>
            <MenuItem onClick={onAction}>Archive issue</MenuItem>
            <MenuItem>Bookmark issue</MenuItem>
            <MenuSeparator />
            <MenuItem>Copy link</MenuItem>
          </MenuGroup>
        </MenuPopup>
      </Menu>
      <button type="button">Outside</button>
    </>
  );
}

async function open(user: UserEvent, key = "{ArrowDown}") {
  await user.tab();
  await user.keyboard(key);
  await tick(32, 16);
}

async function press(user: UserEvent, keys: string) {
  await user.keyboard(keys);
  await tick(32, 16);
}

test.each([
  { key: "{Enter}", item: "Archive issue" },
  { key: " ", item: "Archive issue" },
  { key: "{ArrowDown}", item: "Archive issue" },
  { key: "{ArrowUp}", item: "Copy link" },
])("closed + $key opens with focus on $item", ({ key, item }) =>
  onFakeClock(async () => {
    const user = userOnFakeClock();
    const view = render(<Example />);
    try {
      expect(screen.queryByRole("menu")).not.toBeInTheDocument();
      await open(user, key);
      expect(screen.getByRole("menu", { name: "Actions" })).toBeInTheDocument();
      expect(screen.getByRole("menuitem", { name: item })).toHaveFocus();
    } finally {
      view.unmount();
    }
  })
);

test.each([
  { key: "{End}", item: "Copy link" },
  { key: "{Home}", item: "Archive issue" },
])("open + $key focuses $item", ({ key, item }) =>
  onFakeClock(async () => {
    const user = userOnFakeClock();
    const view = render(<Example />);
    try {
      await open(user);
      await press(user, "{ArrowDown}");
      expect(screen.getByRole("menuitem", { name: "Bookmark issue" })).toHaveFocus();
      await press(user, key);
      expect(screen.getByRole("menuitem", { name: item })).toHaveFocus();
    } finally {
      view.unmount();
    }
  })
);

test("open + an item's starting letter moves focus to that item", () =>
  onFakeClock(async () => {
    const user = userOnFakeClock();
    const view = render(<Example />);
    try {
      await open(user);
      await press(user, "b");
      expect(screen.getByRole("menuitem", { name: "Bookmark issue" })).toHaveFocus();
    } finally {
      view.unmount();
    }
  }));

test.each([
  { opening: "{ArrowUp}", key: "{ArrowDown}", item: "Archive issue" },
  { opening: "{ArrowDown}", key: "{ArrowUp}", item: "Copy link" },
])("Base UI 1.9.0 wraps $key at the list boundary", ({ opening, key, item }) =>
  onFakeClock(async () => {
    const user = userOnFakeClock();
    const view = render(<Example />);
    try {
      await open(user, opening);
      await press(user, key);
      expect(screen.getByRole("menuitem", { name: item })).toHaveFocus();
      expect(screen.getByRole("menu")).toBeInTheDocument();
    } finally {
      view.unmount();
    }
  })
);

test("open + Escape closes and restores trigger focus", () =>
  onFakeClock(async () => {
    const user = userOnFakeClock();
    const view = render(<Example />);
    try {
      await open(user);
      await press(user, "{Escape}");
      expect(screen.queryByRole("menu")).not.toBeInTheDocument();
      expect(screen.getByRole("button", { name: "Actions" })).toHaveFocus();
    } finally {
      view.unmount();
    }
  }));

test("open + Tab closes", () =>
  onFakeClock(async () => {
    const user = userOnFakeClock();
    const view = render(<Example />);
    try {
      await open(user);
      await user.tab();
      await tick(32, 16);
      expect(screen.queryByRole("menu")).not.toBeInTheDocument();
    } finally {
      view.unmount();
    }
  }));

test("open + outside press closes", () =>
  onFakeClock(async () => {
    const user = userOnFakeClock();
    const view = render(<Example />);
    try {
      const outside = screen.getByRole("button", { name: "Outside" });
      await open(user);
      await user.click(outside);
      await tick(32, 16);
      expect(screen.queryByRole("menu")).not.toBeInTheDocument();
    } finally {
      view.unmount();
    }
  }));

test("open + item press acts once and closes", () =>
  onFakeClock(async () => {
    const user = userOnFakeClock();
    const onAction = mock();
    const view = render(<Example onAction={onAction} />);
    try {
      await open(user);
      await user.click(screen.getByRole("menuitem", { name: "Archive issue" }));
      await tick(32, 16);
      expect(onAction).toHaveBeenCalledTimes(1);
      expect(screen.queryByRole("menu")).not.toBeInTheDocument();
    } finally {
      view.unmount();
    }
  }));

function PageBindings({ onKey }: { onKey: () => void }) {
  useKeymap("global", [
    {
      id: "menu-unmatched-key",
      keys: "z",
      label: "Page shortcut",
      effect: "moves nothing",
      run: onKey,
    },
  ]);
  return <Example />;
}

test("an unmatched letter changes nothing and does not reach page useKeymap bindings", () =>
  onFakeClock(async () => {
    const user = userOnFakeClock();
    const onKey = mock();
    const view = render(
      <KeymapProvider>
        <PageBindings onKey={onKey} />
      </KeymapProvider>
    );
    try {
      await open(user);
      const first = screen.getByRole("menuitem", { name: "Archive issue" });
      await press(user, "z");
      expect(first).toHaveFocus();
      expect(screen.getByRole("menu")).toBeInTheDocument();
      expect(onKey).not.toHaveBeenCalled();
      await press(user, "{Escape}");
      await press(user, "z");
      expect(onKey).toHaveBeenCalledTimes(1);
    } finally {
      view.unmount();
    }
  }));

test("Escape closes only the top submenu and leaves its parent open", () =>
  onFakeClock(async () => {
    const user = userOnFakeClock();
    const view = render(
      <Menu>
        <MenuTrigger>Actions</MenuTrigger>
        <MenuPopup aria-label="Parent actions">
          <MenuSub>
            <MenuSubTrigger>Share</MenuSubTrigger>
            <MenuPopup aria-label="Share actions">
              <MenuItem>Copy address</MenuItem>
            </MenuPopup>
          </MenuSub>
          <MenuItem>Archive</MenuItem>
        </MenuPopup>
      </Menu>
    );
    try {
      await open(user);
      await press(user, "{ArrowRight}");
      expect(screen.getByRole("menu", { name: "Share actions" })).toBeInTheDocument();
      expect(screen.getByRole("menuitem", { name: "Copy address" })).toHaveFocus();
      await press(user, "{Escape}");
      expect(screen.queryByRole("menu", { name: "Share actions" })).not.toBeInTheDocument();
      expect(screen.getByRole("menu", { name: "Parent actions" })).toBeInTheDocument();
      expect(screen.getByRole("menuitem", { name: "Share" })).toHaveFocus();
      await press(user, "{Escape}");
      expect(screen.queryByRole("menu")).not.toBeInTheDocument();
    } finally {
      view.unmount();
    }
  }));

test("Escape after the trigger is removed returns focus to its marked successor", () =>
  onFakeClock(async () => {
    const user = userOnFakeClock();
    const view = render(<Example />);
    try {
      await open(user);
      view.rerender(<Example showTrigger={false} />);
      await press(user, "{Escape}");
      expect(screen.queryByRole("menu")).not.toBeInTheDocument();
      expect(screen.getByTestId("successor")).toHaveFocus();
    } finally {
      view.unmount();
    }
  }));

test("keepSelection prevents mousedown default but still lets Base UI open the menu", () =>
  onFakeClock(async () => {
    const user = userOnFakeClock();
    const onMouseDown = mock((event: { defaultPrevented: boolean }) => event.defaultPrevented);
    const view = render(
      <Menu>
        <MenuTrigger keepSelection onMouseDown={onMouseDown}>
          Actions
        </MenuTrigger>
        <MenuPopup>
          <MenuItem>Archive</MenuItem>
        </MenuPopup>
      </Menu>
    );
    try {
      await user.click(screen.getByRole("button", { name: "Actions" }));
      await tick(32, 16);
      expect(onMouseDown).toHaveBeenCalledTimes(1);
      expect(onMouseDown.mock.results[0]?.value).toBe(true);
      expect(screen.getByRole("menu")).toBeInTheDocument();
    } finally {
      view.unmount();
    }
  }));

test("held rejects pointer and keyboard opening without removing the trigger's Tab stop", () =>
  onFakeClock(async () => {
    const user = userOnFakeClock();
    const view = render(<Example held />);
    try {
      const trigger = screen.getByRole("button", { name: "Actions" });
      expect(trigger).toHaveAttribute("aria-disabled", "true");
      expect(trigger).not.toBeDisabled();
      await user.tab();
      expect(trigger).toHaveFocus();
      await press(user, "{Enter}{ArrowDown}");
      expect(screen.queryByRole("menu")).not.toBeInTheDocument();
      await user.click(trigger);
      await tick(32, 16);
      expect(screen.queryByRole("menu")).not.toBeInTheDocument();
    } finally {
      view.unmount();
    }
  }));

test.each(["escape", "trigger"])(
  "held still permits closing an already-open menu by %s",
  (method) =>
    onFakeClock(async () => {
      const user = userOnFakeClock();
      const view = render(<Example />);
      try {
        const trigger = screen.getByRole("button", { name: "Actions" });
        await open(user);
        view.rerender(<Example held />);
        if (method === "escape") await press(user, "{Escape}");
        else {
          await user.click(trigger);
          await tick(32, 16);
        }
        expect(screen.queryByRole("menu")).not.toBeInTheDocument();
      } finally {
        view.unmount();
      }
    })
);

function CheckedItems() {
  const [checked, setChecked] = useState(false);
  const [sort, setSort] = useState("newest");
  return (
    <Menu>
      <MenuTrigger>Options</MenuTrigger>
      <MenuPopup>
        <MenuCheckboxItem checked={checked} onCheckedChange={setChecked}>
          Show closed
        </MenuCheckboxItem>
        <MenuRadioGroup value={sort} onValueChange={setSort} aria-label="Sort">
          <MenuRadioItem value="newest">Newest</MenuRadioItem>
          <MenuRadioItem value="oldest">Oldest</MenuRadioItem>
        </MenuRadioGroup>
      </MenuPopup>
    </Menu>
  );
}

test("checkbox and radio items update their controlled states and visible indicators", () =>
  onFakeClock(async () => {
    const user = userOnFakeClock();
    const view = render(<CheckedItems />);
    try {
      await open(user);
      const checkbox = screen.getByRole("menuitemcheckbox", { name: "Show closed" });
      expect(checkbox).toHaveAttribute("aria-checked", "false");
      await user.click(checkbox);
      await tick(32, 16);
      expect(checkbox).toHaveAttribute("aria-checked", "true");
      expect(checkbox.querySelector("svg path")).not.toBeNull();
      const group = screen.getByRole("group", { name: "Sort" });
      const newest = within(group).getByRole("menuitemradio", { name: "Newest" });
      const oldest = within(group).getByRole("menuitemradio", { name: "Oldest" });
      expect(newest).toHaveAttribute("aria-checked", "true");
      await user.click(oldest);
      await tick(32, 16);
      expect(newest).toHaveAttribute("aria-checked", "false");
      expect(oldest).toHaveAttribute("aria-checked", "true");
      expect(oldest.querySelector("svg circle")).not.toBeNull();
      await user.click(checkbox);
      await tick(32, 16);
      expect(checkbox).toHaveAttribute("aria-checked", "false");
      expect(screen.getByRole("menu")).toBeInTheDocument();
    } finally {
      view.unmount();
    }
  }));

test("controlled state reports opening and closing and respects a canceled request", () =>
  onFakeClock(async () => {
    const user = userOnFakeClock();
    const onOpenChange = mock((next: boolean, details: { cancel: () => void }) => {
      if (next) details.cancel();
    });
    const view = render(
      <Menu onOpenChange={onOpenChange}>
        <MenuTrigger>Actions</MenuTrigger>
        <MenuPopup>
          <MenuItem>Archive</MenuItem>
        </MenuPopup>
      </Menu>
    );
    try {
      await user.click(screen.getByRole("button", { name: "Actions" }));
      await tick(32, 16);
      expect(onOpenChange).toHaveBeenCalled();
      expect(screen.queryByRole("menu")).not.toBeInTheDocument();
      view.rerender(
        <Menu open onOpenChange={onOpenChange}>
          <MenuTrigger>Actions</MenuTrigger>
          <MenuPopup>
            <MenuItem>Archive</MenuItem>
          </MenuPopup>
        </Menu>
      );
      await tick(32, 16);
      act(() => screen.getByRole("menuitem", { name: "Archive" }).focus());
      await press(user, "{Escape}");
      expect(onOpenChange.mock.calls.some(([next]) => next === false)).toBe(true);
      expect(screen.getByRole("menu")).toBeInTheDocument();
      view.rerender(
        <Menu open={false} onOpenChange={onOpenChange}>
          <MenuTrigger>Actions</MenuTrigger>
          <MenuPopup>
            <MenuItem>Archive</MenuItem>
          </MenuPopup>
        </Menu>
      );
      await tick(32, 16);
      expect(screen.queryByRole("menu")).not.toBeInTheDocument();
    } finally {
      view.unmount();
    }
  }));

test("a composed trigger preserves its element, ref, and click handler", () =>
  onFakeClock(async () => {
    const user = userOnFakeClock();
    const onClick = mock();
    const ref = { current: null as HTMLButtonElement | null };
    const view = render(
      <Menu>
        <MenuTrigger
          render={<button type="button" className="custom-trigger" onClick={onClick} ref={ref} />}
        >
          Actions
        </MenuTrigger>
        <MenuPopup>
          <MenuItem>Archive</MenuItem>
        </MenuPopup>
      </Menu>
    );
    try {
      const trigger = screen.getByRole("button", { name: "Actions" });
      expect<HTMLElement | null>(ref.current).toBe(trigger);
      expect(trigger).toHaveClass("custom-trigger");
      await user.click(trigger);
      await tick(32, 16);
      expect(onClick).toHaveBeenCalledTimes(1);
      expect(screen.getByRole("menu")).toBeInTheDocument();
    } finally {
      view.unmount();
    }
  }));
