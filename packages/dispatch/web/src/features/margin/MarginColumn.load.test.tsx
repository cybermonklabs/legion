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

const events: string[] = [];
plugin({
  name: "margin loads",
  setup(build) {
    build.onLoad({ filter: /\/features\/margin\/Margin\.tsx$/ }, ({ path }) => {
      events.push("the margin's code loaded");
      return { contents: readFileSync(path, "utf8") };
    });
  },
});

let navigateTo: NavigateFunction | undefined;

function Navigator(): ReactNode {
  navigateTo = useNavigate();
  return null;
}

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

test("a desktop route with no margin loads none of the margin's code; the first route with one does", async () => {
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
