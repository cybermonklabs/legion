import { expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";

import { api } from "./api/client";
import { AuthGate } from "./app";
import { LATER_PART_CODE } from "./features/shell/later-parts";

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
