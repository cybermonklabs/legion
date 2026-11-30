import { beforeAll, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

import { api } from "./api/client";
import { AuthGate } from "./app";
import { INBOX_CODE_LOADING, inboxCode } from "./features/inbox/inbox-code";
// The margin loads lazily in the app, and the row can unmount the app before it has: React then
// reports the completed import outside `act` in another file's row (app.test.tsx says the same).
// So it loads before the row mounts the app, with the shared renderer's Markdown engine.
import "./features/margin/Margin";
import { warmMarkdownRenderer } from "./features/refs/markdown-engine";

beforeAll(async () => {
  await warmMarkdownRenderer();
});
// The Inbox's code loads apart from the entry (dispatch://INFRA-2918, the architect's Option A);
// an address that draws the Inbox as it loads starts it at its first byte, so it is in by the
// shell's first render, and the Inbox page then draws the Inbox in that render, with no fallback
// in its place at any moment.
test("with the Inbox's code in, the Inbox's address draws the Inbox in its first render, never the fallback for its code", async () => {
  await inboxCode.load();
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
  const spies = [
    spyOn(api, "whoAmI").mockResolvedValue({ event_head: "0", kind: "user", login: "alice" }),
    spyOn(api, "getInbox").mockResolvedValue([]),
    spyOn(api, "getMyState").mockResolvedValue({}),
    spyOn(api, "listIssues").mockResolvedValue([]),
    spyOn(api, "listProjects").mockResolvedValue([]),
  ];
  // Every element the page ever held in the Inbox's place while its code loads.
  let fallbacks = 0;
  const watcher = new MutationObserver(() => {
    if (document.querySelector(`[aria-label="${INBOX_CODE_LOADING}"]`) !== null) fallbacks += 1;
  });
  watcher.observe(document.body, { childList: true, subtree: true });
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
    expect(await screen.findByText("Nothing needs you")).toBeInTheDocument();
    expect(fallbacks).toBe(0);
  } finally {
    watcher.disconnect();
    view.unmount();
    for (const spy of spies) spy.mockRestore();
    window.matchMedia = originalMatchMedia;
  }
});
