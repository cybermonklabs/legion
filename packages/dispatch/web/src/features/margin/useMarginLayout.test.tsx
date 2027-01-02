import { expect, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { renderHook } from "@testing-library/react";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { whoAmIQuery } from "../../api/queries";
import { type MarginDrawer, MarginSlotProvider } from "../issue-page/margin-slot";
import { DESKTOP_WIDTH, stubViewport } from "./margin-fixture";
import { useMarginLayout } from "./useMarginLayout";

const PLAIN = "/issues/CORE-1/conversation";

const TREE = "/issues/CORE-1/conversation?conversation=tree";

const DETAILS_DRAWER: MarginDrawer = {
  closedByReader: () => false,
  open: false,
  setOpen: () => {},
  setPage: () => {},
};

function layoutAt(path: string, drawer?: MarginDrawer) {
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
      return { columnShown, draws, hasMargin };
    },
    { wrapper }
  );
  try {
    return hook.result.current;
  } finally {
    hook.unmount();
    restoreViewport();
  }
}

const KEPT = { columnShown: true, draws: true, hasMargin: true };

test("with no tree parameter, the margin stays", () => {
  expect(layoutAt(PLAIN, DETAILS_DRAWER)).toEqual(KEPT);
});

test("the tree's address keeps the margin while the Details drawer stands in the slot", () => {
  expect(layoutAt(TREE, DETAILS_DRAWER)).toEqual(KEPT);
});

test("where the shell draws the new page's frame, its details drawer in the slot, the margin counts no tree, as at the same address without the parameter", () => {
  expect(layoutAt(TREE, DETAILS_DRAWER)).toEqual(layoutAt(PLAIN, DETAILS_DRAWER));
  expect(layoutAt(TREE, DETAILS_DRAWER).hasMargin).toBe(true);
});
