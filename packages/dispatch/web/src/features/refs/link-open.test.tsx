import { expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, renderHook, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { api } from "../../api/client";
import type { IssueReferenceSummary } from "../../api/types";
import { LinkClickHost, useLinkOpener } from "./link-open";

function wrapper(client: QueryClient) {
  return function Wrapper({ children }: { children: ReactNode }) {
    return (
      <QueryClientProvider client={client}>
        <MemoryRouter>{children}</MemoryRouter>
      </QueryClientProvider>
    );
  };
}

const summary: IssueReferenceSummary = {
  documents: [
    {
      id: "a-1",
      kind: "markdown",
      latest_version: 3,
      name: "design.md",
      primary: true,
      slug: "design",
    },
  ],
  key: "CORE-1",
  project: "CORE",
  status: "todo",
  title: "Ship the release",
};

test("a pinned spec opens an isolated tab before the server answers its slug", async () => {
  const response = Promise.withResolvers<IssueReferenceSummary>();
  const read = spyOn(api, "getIssueSummary").mockReturnValue(response.promise);
  const replace = spyOn(window.location, "replace").mockImplementation(() => {});
  const tab = { close() {}, location: window.location, opener: window };
  const open = spyOn(window, "open").mockReturnValue(tab as unknown as Window);
  const view = renderHook(useLinkOpener, { wrapper: wrapper(new QueryClient()) });
  try {
    act(() => view.result.current("dispatch://CORE-1/spec#b-x@v2", { newTab: true }));
    expect(open.mock.calls).toEqual([["about:blank", "_blank"]]);
    expect(tab.opener).toBeNull();
    expect(replace).not.toHaveBeenCalled();
    response.resolve(summary);
    await waitFor(() => expect(replace).toHaveBeenCalledTimes(1));
    const path = new URL(String(replace.mock.calls[0]?.[0]));
    expect(path.origin).toBe(window.location.origin);
    expect(`${path.pathname}${path.search}${path.hash}`).toBe(
      "/issues/CORE-1/artifacts/design?v=2"
    );
  } finally {
    response.resolve(summary);
    view.unmount();
    open.mockRestore();
    replace.mockRestore();
    read.mockRestore();
  }
});

test("a rendered blank link refuses Ctrl, Cmd and middle clicks, and a usable link keeps native gestures", () => {
  const view = render(
    <>
      <LinkClickHost />
      <div className="dispatch-markdown" />
    </>,
    { wrapper: wrapper(new QueryClient()) }
  );
  try {
    const body = view.container.querySelector(".dispatch-markdown");
    if (body === null) throw new Error("missing Markdown body");
    for (const [href, prevented] of [
      ["", true],
      ["  ", true],
      ["https://example.test/", false],
    ] as const) {
      const link = document.createElement("a");
      link.setAttribute("href", href);
      body.append(link);
      for (const [type, gesture] of [
        ["click", { ctrlKey: true }],
        ["click", { metaKey: true }],
        ["auxclick", { button: 1 }],
      ] as const) {
        const event = new MouseEvent(type, { ...gesture, bubbles: true, cancelable: true });
        act(() => {
          link.dispatchEvent(event);
        });
        expect(
          event.defaultPrevented,
          `${type} ${JSON.stringify(gesture)} on ${JSON.stringify(href)}`
        ).toBe(prevented);
      }
    }
  } finally {
    view.unmount();
  }
});
