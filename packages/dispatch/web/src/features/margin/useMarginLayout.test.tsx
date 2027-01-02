import { expect, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { renderHook } from "@testing-library/react";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { whoAmIQuery } from "../../api/queries";
import { userPreferenceStorageKey } from "../../hooks/userPreference";
import { useIssuePageChoice } from "../issue-page/choice";
import { type MarginDrawer, MarginSlotProvider } from "../issue-page/margin-slot";
import { DESKTOP_WIDTH, stubViewport } from "./margin-fixture";
import { useMarginLayout } from "./useMarginLayout";

const PAGE_KEY = userPreferenceStorageKey("alice", "issue.page");

const PLAIN = "/issues/CORE-1/conversation";

const TREE = "/issues/CORE-1/conversation?conversation=tree";

const DETAILS_DRAWER: MarginDrawer = {
  closedByReader: () => false,
  open: false,
  setOpen: () => {},
  setPage: () => {},
};

function pageAndMargin(path: string, stored: string | null, drawer?: MarginDrawer) {
  if (stored === null) window.localStorage.removeItem(PAGE_KEY);
  else window.localStorage.setItem(PAGE_KEY, stored);
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  client.setQueryData(whoAmIQuery().queryKey, { event_head: "0", kind: "user", login: "alice" });
  const restoreViewport = stubViewport(DESKTOP_WIDTH);
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={[path]}>
        <MarginSlotProvider drawer={drawer}>{children}</MarginSlotProvider>
      </MemoryRouter>
    </QueryClientProvider>
  );
  const hook = renderHook(
    () => {
      const { columnShown, draws, hasMargin } = useMarginLayout({});
      const [page] = useIssuePageChoice();
      return { columnShown, draws, hasMargin, page };
    },
    { wrapper }
  );
  try {
    return hook.result.current;
  } finally {
    hook.unmount();
    restoreViewport();
    window.localStorage.removeItem(PAGE_KEY);
  }
}

const KEPT = { columnShown: true, draws: true, hasMargin: true };

const TAKEN = { columnShown: false, draws: false, hasMargin: false };

test("with `outline` stored and no tree parameter, the new page is drawn and the margin stays", () => {
  expect(pageAndMargin(PLAIN, "outline")).toEqual({ ...KEPT, page: "outline" });
});

test("with `outline` stored, the tree's address draws the new page too, and its Details drawer keeps the margin", () => {
  expect(pageAndMargin(TREE, "outline", DETAILS_DRAWER)).toEqual({ ...KEPT, page: "outline" });
});

test("with the setting off (`tabs` stored), today's page keeps the margin, and the tree's address takes it as before", () => {
  expect([pageAndMargin(PLAIN, "tabs"), pageAndMargin(TREE, "tabs")]).toEqual([
    { ...KEPT, page: "tabs" },
    { ...TAKEN, page: "tabs" },
  ]);
});

test("where the shell draws the new page's frame, its details drawer in the slot, the margin counts no tree, as at the same address without the parameter", () => {
  expect(pageAndMargin(TREE, null, DETAILS_DRAWER)).toEqual(
    pageAndMargin(PLAIN, null, DETAILS_DRAWER)
  );
  expect(pageAndMargin(TREE, null, DETAILS_DRAWER).hasMargin).toBe(true);
});
