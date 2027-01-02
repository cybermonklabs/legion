import { expect, test } from "bun:test";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useState } from "react";
import { MemoryRouter } from "react-router-dom";

import { KeymapPersonContext } from "../../hooks/keymap";
import { NO_PERSON_KEYS, type PersonKeys } from "../../hooks/keymap-catalogue";
import { KeyboardShortcutsSection } from "./KeyboardShortcutsSection";

function Person({
  children,
  kept,
  start = NO_PERSON_KEYS,
}: {
  children: ReactNode;
  kept: PersonKeys[];
  start?: PersonKeys;
}): ReactNode {
  const [personKeys, setPersonKeys] = useState(start);
  return (
    <KeymapPersonContext
      value={{
        login: "alice",
        personKeys,
        update: (keys) => {
          kept.push(keys);
          setPersonKeys(keys);
        },
      }}
    >
      {children}
    </KeymapPersonContext>
  );
}

function shown(at = "/settings", start: PersonKeys = NO_PERSON_KEYS) {
  const kept: PersonKeys[] = [];
  const view = render(
    <MemoryRouter initialEntries={[at]}>
      <Person kept={kept} start={start}>
        <KeyboardShortcutsSection />
      </Person>
    </MemoryRouter>
  );
  return { kept, view };
}

function row(label: string): HTMLElement {
  return screen.getByRole("listitem", { name: label });
}

test("the section lists each action of the catalogue under its scope, with its keys", () => {
  const { view } = shown();
  try {
    const global = screen.getByRole("region", { name: "Global" });
    const inbox = within(global).getByRole("listitem", { name: "Go to Inbox" });
    expect(within(inbox).getByRole("button", { name: "Change g then i" })).toBeVisible();
    expect(within(global).getByRole("listitem", { name: "Create issue" })).toBeVisible();
    expect(screen.getByRole("button", { name: "Reset all" })).toBeVisible();
  } finally {
    view.unmount();
  }
});

test("the global actions come first, a limit names only its place, and each fixed key of an action stands on its own", () => {
  const { view } = shown();
  try {
    const headings = screen.getAllByRole("heading", { level: 3 });
    expect(headings[0]).toHaveTextContent("Global");
    expect(within(row("Search")).getByText("Not on the Agents page.")).toBeVisible();
    const option = row("Pick an option");
    expect(within(option).queryAllByText("or")).toHaveLength(0);
    expect(within(option).getByText("0")).toBeVisible();
  } finally {
    view.unmount();
  }
});

test("a key pressed after Add key becomes a second key of the action, and two presses in one second are one key", async () => {
  const user = userEvent.setup();
  const { kept, view } = shown();
  try {
    await user.click(within(row("Go to Inbox")).getByRole("button", { name: "Add key" }));
    await user.keyboard("{Alt>}{Shift>}Q{/Shift}{/Alt}");
    await waitFor(() => expect(kept).toEqual([{ "global.go-inbox": ["g i", "Alt+Shift+Q"] }]), {
      timeout: 3000,
    });
    await user.click(within(row("Create issue")).getByRole("button", { name: "Change c" }));
    await user.keyboard("gz");
    expect(kept.at(-1)).toEqual({
      "global.go-inbox": ["g i", "Alt+Shift+Q"],
      "global.create": ["g z"],
    });
    expect(within(row("Create issue")).getByText("Changed from c")).toBeVisible();
    expect(
      within(row("Create issue")).getByRole("button", { name: "Change g then z" })
    ).toHaveFocus();
  } finally {
    view.unmount();
  }
});

test("a key another action holds is refused with that action's name, and the recorder waits for another key", async () => {
  const user = userEvent.setup();
  const { kept, view } = shown();
  try {
    await user.click(within(row("Go to Inbox")).getByRole("button", { name: "Add key" }));
    await user.keyboard("c");
    const refusal = await within(row("Go to Inbox")).findByRole("alert", {}, { timeout: 3000 });
    expect(refusal).toHaveTextContent("c is already the key of Create issue. Press another key.");
    expect(
      within(row("Go to Inbox")).getByRole("button", { name: "Press the new key" })
    ).toHaveFocus();
    await user.keyboard("{Escape}");
    expect(within(row("Go to Inbox")).queryByRole("alert")).toBeNull();
    expect(kept).toEqual([]);
  } finally {
    view.unmount();
  }
});

test("Remove takes a key away, Reset gives the action its keys back, and Reset all gives back every key", async () => {
  const user = userEvent.setup();
  const { kept, view } = shown("/settings", { "global.create": ["n"] });
  try {
    await user.click(within(row("Go to Inbox")).getByRole("button", { name: "Remove g then i" }));
    expect(kept.at(-1)).toEqual({ "global.create": ["n"], "global.go-inbox": [] });
    expect(within(row("Go to Inbox")).getByText("No key")).toBeVisible();
    expect(within(row("Go to Inbox")).getByRole("button", { name: "Add key" })).toHaveFocus();
    await user.click(within(row("Go to Inbox")).getByRole("button", { name: "Reset" }));
    expect(kept.at(-1)).toEqual({ "global.create": ["n"] });
    await user.click(screen.getByRole("button", { name: "Reset all" }));
    expect(kept.at(-1)).toEqual({});
    expect(within(row("Create issue")).getByRole("button", { name: "Change c" })).toBeVisible();
  } finally {
    view.unmount();
  }
});

test("a Reset whose default key another action now holds is refused and names that action", async () => {
  const user = userEvent.setup();
  const { kept, view } = shown("/settings", {
    "global.create": ["n"],
    "global.help": ["c"],
  });
  try {
    await user.click(within(row("Create issue")).getByRole("button", { name: "Reset" }));
    expect(within(row("Create issue")).getByRole("alert")).toHaveTextContent(
      "Reset is refused: c is already the key of Keyboard shortcuts. Change that action's keys first."
    );
    expect(kept).toEqual([]);
  } finally {
    view.unmount();
  }
});

test("the address's #keyboard-shortcuts puts the focus on the section", async () => {
  const { view } = shown("/settings#keyboard-shortcuts");
  try {
    await waitFor(() =>
      expect(screen.getByRole("region", { name: "Keyboard shortcuts" })).toHaveFocus()
    );
  } finally {
    view.unmount();
  }
});
