import { expect, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { whoAmIQuery } from "../../api/queries";
import { KeymapPersonContext } from "../../hooks/keymap";
import { usePersonKeys } from "../../hooks/keymap-keys";
import { userPreferenceStorageKey } from "../../hooks/userPreference";
import { KeyboardShortcutsSection } from "./KeyboardShortcutsSection";

const STORED = userPreferenceStorageKey("alice", "shell.keymap");

function Alice({ children }: { children: ReactNode }): ReactNode {
  return <KeymapPersonContext value={usePersonKeys("alice")}>{children}</KeymapPersonContext>;
}

function shown(start: object) {
  window.localStorage.setItem(STORED, JSON.stringify(start));
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  client.setQueryData(whoAmIQuery().queryKey, { event_head: "0", kind: "user", login: "alice" });
  return render(
    <MemoryRouter initialEntries={["/settings"]}>
      <QueryClientProvider client={client}>
        <Alice>
          <KeyboardShortcutsSection />
        </Alice>
      </QueryClientProvider>
    </MemoryRouter>
  );
}

function stored(): unknown {
  return JSON.parse(window.localStorage.getItem(STORED) ?? "null");
}

function row(label: string): HTMLElement {
  return screen.getByRole("listitem", { name: label });
}

test("a key that another tab stored between the two presses of a new key is refused with that action's name, and nothing is written", async () => {
  const user = userEvent.setup();
  const view = shown({});
  try {
    await user.click(screen.getByRole("button", { name: /^Global \(\d+\)$/ }));
    await user.click(within(row("Keyboard shortcuts")).getByRole("button", { name: "Add key" }));
    await user.keyboard("z");
    window.localStorage.setItem(STORED, JSON.stringify({ "global.create": ["c", "z z"] }));
    await user.keyboard("z");
    expect(within(row("Keyboard shortcuts")).getByRole("alert")).toHaveTextContent(
      "z then z is already the key of Create issue. Press another key."
    );
    expect(stored(), "the store holds only Create issue's keys").toEqual({
      "global.create": ["c", "z z"],
    });
  } finally {
    view.unmount();
    window.localStorage.removeItem(STORED);
  }
});

test("a key replaced after another tab stored the action's keys anew is replaced where it stands in what that tab stored", async () => {
  const user = userEvent.setup();
  const view = shown({});
  try {
    await user.click(screen.getByRole("button", { name: /^Global \(\d+\)$/ }));
    await user.click(within(row("Keyboard shortcuts")).getByRole("button", { name: "Change ?" }));
    window.localStorage.setItem(STORED, JSON.stringify({ "global.help": ["n", "?"] }));
    await user.keyboard("m");
    await waitFor(
      () =>
        expect(stored(), "the other tab's n stays and ? becomes m").toEqual({
          "global.help": ["n", "m"],
        }),
      { timeout: 3000 }
    );
  } finally {
    view.unmount();
    window.localStorage.removeItem(STORED);
  }
});

test("a Reset whose default key another tab stored since the section was drawn is refused with that action's name, and nothing is written", async () => {
  const user = userEvent.setup();
  const view = shown({ "global.create": ["n"] });
  try {
    await user.click(screen.getByRole("button", { name: /^Global \(\d+\)$/ }));
    window.localStorage.setItem(
      STORED,
      JSON.stringify({ "global.create": ["n"], "global.help": ["c"] })
    );
    await user.click(within(row("Create issue")).getByRole("button", { name: "Reset" }));
    expect(within(row("Create issue")).getByRole("alert")).toHaveTextContent(
      "Reset is refused: c is already the key of Keyboard shortcuts. Change that action's keys first."
    );
    expect(stored(), "the store holds what the other tab wrote").toEqual({
      "global.create": ["n"],
      "global.help": ["c"],
    });
  } finally {
    view.unmount();
    window.localStorage.removeItem(STORED);
  }
});
