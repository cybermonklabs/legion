import { expect, spyOn, test } from "bun:test";
import { readFileSync } from "node:fs";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen } from "@testing-library/react";
import { plugin } from "bun";
import type { ReactNode } from "react";
import { MemoryRouter, type NavigateFunction, useNavigate } from "react-router-dom";

import { details } from "../../__tests__/issue-picks";
import { api } from "../../api/client";
import { buildIssuePath } from "../refs/page-routes";
import { MarginColumn } from "./MarginColumn";
import { MarginProvider } from "./margin-context";

// What this file watches: when the margin's own module loads. `MarginColumn` imports it lazily,
// and `--parallel` implies `--isolate`, so this file loads it at most once, and through
// `MarginColumn` alone: no module this file imports imports it (`margin-fixture.tsx` does, so this
// file reads none of it). The plugin is registered as the file loads, before its one row, so it
// sees that load whenever the row makes it.
const events: string[] = [];
plugin({
  name: "margin loads",
  setup(build) {
    build.onLoad({ filter: /\/features\/margin\/Margin\.tsx$/ }, ({ path }) => {
      events.push("the margin's code loaded");
      // An `onLoad` cannot hand the load back to Bun, so it reads the file itself, and Bun picks
      // the loader from the extension (`__tests__/hold-lazy-loads.ts` says the same).
      return { contents: readFileSync(path, "utf8") };
    });
  },
});

let navigateTo: NavigateFunction | undefined;

function Navigator(): ReactNode {
  navigateTo = useNavigate();
  return null;
}

/** Lets a load a render started reach the plugin: it does within a few tasks. */
async function settle(): Promise<void> {
  await act(() => Bun.sleep(50));
}

async function moveTo(path: string): Promise<void> {
  events.push(`moved to ${path}`);
  await act(async () => {
    await navigateTo?.(path);
  });
  await settle();
}

// A route with no margin draws none on a desktop (`Margin.tsx` returns null there), so it fetches
// none of the margin's code either (dispatch://INFRA-5939's page-weight report: 109,071 to 147,910
// bytes of each such route's first load). The first route that has a margin loads it.
test("a desktop route with no margin loads none of the margin's code; the first route with one does", async () => {
  // A desktop window: no compact or phone query holds, as in `Margin.test.tsx`'s row of the
  // desktop margin on a route with none.
  const matchMedia = window.matchMedia;
  const innerWidth = Object.getOwnPropertyDescriptor(window, "innerWidth");
  Object.defineProperty(window, "innerWidth", { configurable: true, value: 1280 });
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
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  queryClient.setQueryData(["user-state"], {});
  // The margin's own reads of the issue, each empty here.
  const getIssue = spyOn(api, "getIssue").mockResolvedValue(details);
  const listIssueAsks = spyOn(api, "listIssueAsks").mockResolvedValue([]);
  const listComments = spyOn(api, "listComments").mockResolvedValue([]);
  const issuePath = buildIssuePath({ key: details.key, kind: "issue" });
  events.push("drew /");
  const view = render(
    <MemoryRouter initialEntries={["/"]}>
      <QueryClientProvider client={queryClient}>
        <MarginProvider>
          <Navigator />
          <MarginColumn />
        </MarginProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );

  try {
    await settle();
    await moveTo("/settings");
    await moveTo(issuePath);
    expect(await screen.findByTestId("desktop-margin-shell")).toBeTruthy();
    await moveTo("/");
    expect(events).toEqual([
      "drew /",
      "moved to /settings",
      `moved to ${issuePath}`,
      "the margin's code loaded",
      "moved to /",
    ]);
  } finally {
    view.unmount();
    getIssue.mockRestore();
    listIssueAsks.mockRestore();
    listComments.mockRestore();
    window.matchMedia = matchMedia;
    if (innerWidth === undefined) {
      Reflect.deleteProperty(window, "innerWidth");
    } else {
      Object.defineProperty(window, "innerWidth", innerWidth);
    }
  }
});
