import { expect, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";

import { whoAmIQuery } from "../api/queries";
import { usePersonKeys } from "./keymap-keys";
import { userPreferenceStorageKey } from "./userPreference";

const STORED = userPreferenceStorageKey("alice", "shell.keymap");

function aliceSignedIn(): QueryClient {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  client.setQueryData(whoAmIQuery().queryKey, { event_head: "0", kind: "user", login: "alice" });
  return client;
}

function Tab(): ReactNode {
  const person = usePersonKeys("alice");
  return (
    <>
      <button onClick={() => person.change("global.create", () => ["n"])} type="button">
        Change Create issue
      </button>
      <button onClick={() => person.change("global.help", () => undefined)} type="button">
        Reset Keyboard shortcuts
      </button>
      <button onClick={person.resetAll} type="button">
        Reset all
      </button>
    </>
  );
}

function stored(): unknown {
  return JSON.parse(window.localStorage.getItem(STORED) ?? "null");
}

test("a change in one tab keeps what another tab stored since, a newer version's entry too, and Reset all clears both", async () => {
  const user = userEvent.setup();
  window.localStorage.setItem(STORED, JSON.stringify({ "global.help": ["h"] }));
  const view = render(
    <QueryClientProvider client={aliceSignedIn()}>
      <Tab />
    </QueryClientProvider>
  );
  try {
    window.localStorage.setItem(
      STORED,
      JSON.stringify({ "global.go-inbox": ["g x"], "global.help": ["h"], "later.action": ["z"] })
    );
    await user.click(screen.getByRole("button", { name: "Change Create issue" }));
    expect(stored(), "the other tab's keys and the newer version's entry stay").toEqual({
      "global.create": ["n"],
      "global.go-inbox": ["g x"],
      "global.help": ["h"],
      "later.action": ["z"],
    });
    await user.click(screen.getByRole("button", { name: "Reset Keyboard shortcuts" }));
    expect(stored(), "a reset of one action takes only that action").toEqual({
      "global.create": ["n"],
      "global.go-inbox": ["g x"],
      "later.action": ["z"],
    });
    await user.click(screen.getByRole("button", { name: "Reset all" }));
    expect(stored(), "Reset all takes every entry").toEqual({});
  } finally {
    view.unmount();
    window.localStorage.removeItem(STORED);
  }
});
