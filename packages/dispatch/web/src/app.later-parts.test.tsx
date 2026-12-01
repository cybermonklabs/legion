import { expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";

import { api, NetworkError } from "./api/client";
import { AuthGate } from "./app";
// The issue route's page and the margin load apart from the entry: loaded before a row mounts the
// app, so that no import completes outside `act` in a row (as `app.test.tsx` does).
import "./features/issue-page/IssuePage";
import "./features/margin/Margin";
import { readRecents } from "./features/search/recents";
import { firstScreenPainted, holdBootWork, releaseBootWork } from "./features/shell/boot-work";
import { LATER_PART_CODE } from "./features/shell/later-parts";
import { userPreferenceStorageKey } from "./features/shell/userPreference";

// The shell's later parts whose code loads apart from the entry (dispatch://INFRA-2918, the
// architect's (d)): the shell asks for their code as it draws its later parts, and each opens
// from its key, as it did when its code was in the entry.
test("the shell asks for the bar's, the keyboard help's and the create dialog's code as it first commits, and each opens from its key", async () => {
  const user = userEvent.setup();
  const originalMatchMedia = window.matchMedia;
  window.matchMedia = (() =>
    ({
      addEventListener: () => {},
      addListener: () => {},
      dispatchEvent: () => true,
      matches: false,
      media: "",
      onchange: null,
      removeEventListener: () => {},
      removeListener: () => {},
    }) as MediaQueryList) as typeof window.matchMedia;
  // Each later part's code's `preload`, which still loads it: this test's own record that the
  // shell asked for it, whatever another file of the same worker loaded before.
  const preloads = LATER_PART_CODE.map((code) => spyOn(code, "preload"));
  const spies = [
    ...preloads,
    spyOn(api, "whoAmI").mockResolvedValue({ event_head: "0", kind: "user", login: "alice" }),
    spyOn(api, "getInbox").mockResolvedValue([]),
    spyOn(api, "getMyState").mockResolvedValue({}),
    spyOn(api, "listIssues").mockResolvedValue([]),
    spyOn(api, "listProjects").mockResolvedValue([]),
  ];
  const view = render(
    <MemoryRouter initialEntries={["/"]}>
      <QueryClientProvider
        client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
      >
        <AuthGate />
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    await screen.findByRole("heading", { name: "Inbox" });
    // Asked for as the shell first committed, with no route holding its later work, before the
    // reader presses a key.
    await waitFor(() => {
      for (const preload of preloads) expect(preload).toHaveBeenCalled();
    });

    await user.keyboard("{Control>}k{/Control}");
    expect(await screen.findByRole("dialog", { name: "Search" })).toBeInTheDocument();
    await user.keyboard("{Escape}");
    await waitFor(() => expect(screen.queryByRole("dialog", { name: "Search" })).toBeNull());

    await user.keyboard("?");
    expect(await screen.findByRole("dialog", { name: "Keyboard shortcuts" })).toBeInTheDocument();
    await user.keyboard("{Escape}");
    await waitFor(() =>
      expect(screen.queryByRole("dialog", { name: "Keyboard shortcuts" })).toBeNull()
    );

    await user.keyboard("c");
    expect(await screen.findByRole("dialog", { name: "Create issue" })).toBeInTheDocument();
    await user.keyboard("{Escape}");
    await waitFor(() => expect(screen.queryByRole("dialog", { name: "Create issue" })).toBeNull());
  } finally {
    view.unmount();
    for (const spy of spies) spy.mockRestore();
    window.matchMedia = originalMatchMedia;
  }
});

// The person's recent items (`features/search/recents.ts`) are recorded by a later part of the shell
// that draws nothing (dispatch://INFRA-2918): where a route holds the shell's later work as the page
// starts, none is recorded until that route's first screen has painted, and with no hold the page
// the shell is on is recorded as it first commits, as it was.
const RECENT_KEY = userPreferenceStorageKey("alice", "search.recents");

/** The shell at an issue's address, its reads answered at the client: the issue's own, which no
 *  Dispatch answers here, with the failure the page has always seen. Answers what takes it down. */
function renderShellAtIssue(): () => void {
  window.localStorage.removeItem(RECENT_KEY);
  const originalMatchMedia = window.matchMedia;
  window.matchMedia = (() =>
    ({
      addEventListener: () => {},
      addListener: () => {},
      dispatchEvent: () => true,
      matches: false,
      media: "",
      onchange: null,
      removeEventListener: () => {},
      removeListener: () => {},
    }) as MediaQueryList) as typeof window.matchMedia;
  const unread = new NetworkError("/api/v1/issues/CORE-1", new TypeError("Failed to fetch"));
  const spies = [
    spyOn(api, "whoAmI").mockResolvedValue({ event_head: "0", kind: "user", login: "alice" }),
    spyOn(api, "getInbox").mockResolvedValue([]),
    spyOn(api, "getMyState").mockResolvedValue({}),
    spyOn(api, "listIssues").mockResolvedValue([]),
    spyOn(api, "listProjects").mockResolvedValue([]),
    spyOn(api, "getIssue").mockRejectedValue(unread),
    spyOn(api, "listComments").mockRejectedValue(unread),
    spyOn(api, "listIssueAsks").mockRejectedValue(unread),
  ];
  const view = render(
    <MemoryRouter initialEntries={["/issues/CORE-1"]}>
      <QueryClientProvider
        client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
      >
        <AuthGate />
      </QueryClientProvider>
    </MemoryRouter>
  );
  return () => {
    view.unmount();
    for (const spy of spies) spy.mockRestore();
    window.matchMedia = originalMatchMedia;
    window.localStorage.removeItem(RECENT_KEY);
  };
}

test("held as the page starts, the shell records the issue the page is on as a recent item only once the route's first screen has painted", async () => {
  holdBootWork("tab");
  const takeDown = renderShellAtIssue();
  try {
    await screen.findByRole("navigation", { name: "Navigation" });
    // The shell has committed its first screen and run its effects: nothing is recorded yet.
    expect(readRecents("alice")).toEqual([]);

    act(() => firstScreenPainted("tab"));
    await waitFor(() =>
      expect(readRecents("alice").map((item) => item.path)).toEqual(["/issues/CORE-1"])
    );
  } finally {
    takeDown();
    releaseBootWork("tab");
  }
});

test("with no hold the shell records the issue the page is on as a recent item as it first commits", async () => {
  const takeDown = renderShellAtIssue();
  try {
    await screen.findByRole("navigation", { name: "Navigation" });
    await waitFor(() =>
      expect(readRecents("alice").map((item) => item.path)).toEqual(["/issues/CORE-1"])
    );
  } finally {
    takeDown();
  }
});
