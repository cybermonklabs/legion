import { expect, jest, spyOn, test } from "bun:test";
import { environmentManager, QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, waitFor, within } from "@testing-library/react";

import { realClock, tick } from "../../__tests__/fake-clock";
import { api } from "../../api/client";
import type { ExternalLink } from "../../api/types";
import { GitHubLink } from "./GitHubLink";

function renderLink(link: ExternalLink) {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <QueryClientProvider client={queryClient}>
      <GitHubLink link={link} />
    </QueryClientProvider>
  );
  return { ...view, q: within(view.container) };
}

const json = (body: unknown) =>
  new Response(JSON.stringify(body), { headers: { "Content-Type": "application/json" } });

// A checks read that failed is said where its result would stand, so a reader tells it from one
// that has not answered yet; the title and the state already read stay (dispatch://INFRA-5200,
// c-review F5).
test("a pull request whose checks could not be read says so beside its title and state", async () => {
  const githubRest = spyOn(api, "githubRest").mockImplementation(async (path) => {
    if (path === "repos/owner/repository/pulls/7") {
      return json({ head: { sha: "abc123" }, state: "open", title: "Ship the header" });
    }
    throw new Error(`GitHub refused ${path}`);
  });
  const view = renderLink({ kind: "github_pr", url: "https://github.com/owner/repository/pull/7" });
  try {
    const link = await view.q.findByRole("link");
    expect(await within(link).findByText("checks: unavailable")).toBeDefined();
    expect(within(link).getByText("Ship the header")).toBeDefined();
    expect(within(link).getByText("open")).toBeDefined();
  } finally {
    view.unmount();
    githubRest.mockRestore();
  }
});

// An address that is no safe link is text no click opens, cut to its cell; its title carries the
// whole address and why it is not a link (dispatch://INFRA-5200, c-review F4).
test("an unsafe address is no link, and its title holds the whole address", () => {
  const url = `javascript:alert(${"1".repeat(80)})`;
  const view = renderLink({ kind: "url", url });
  try {
    expect(view.q.queryByRole("link")).not.toBeInTheDocument();
    const text = view.q.getByText(url);
    expect(text.getAttribute("title")).toBe(`Unsafe external link, not opened: ${url}`);
  } finally {
    view.unmount();
  }
});

test("a remount inside fifteen seconds reuses both GitHub answers", async () => {
  jest.useFakeTimers();
  let reads = 0;
  const githubRest = spyOn(api, "githubRest").mockImplementation(async (path) => {
    reads += 1;
    if (path.endsWith("/pulls/7")) {
      return json({ head: { sha: "abc123" }, state: "open", title: "Shared answer" });
    }
    return json({ check_runs: [], workflow_runs: [] });
  });
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const link: ExternalLink = { kind: "github_pr", url: "https://github.com/acme/widgets/pull/7" };
  const content = (
    <QueryClientProvider client={client}>
      <GitHubLink link={link} />
    </QueryClientProvider>
  );
  let view = render(content);
  try {
    await within(view.container).findByText("checks: success");
    view.unmount();
    await tick(14_000);
    view = render(content);
    await within(view.container).findByText("checks: success");
    await waitFor(() => expect(client.isFetching()).toBe(0));
    expect(reads).toBe(3);
  } finally {
    view.unmount();
    client.clear();
    githubRest.mockRestore();
    realClock();
  }
});

/** Hides or shows the page as a browser does: `document.visibilityState`, and the
 *  `visibilitychange` that TanStack's `focusManager` hears on `window`. */
function setPageHidden(hidden: boolean): void {
  if (hidden) {
    Object.defineProperty(document, "visibilityState", { configurable: true, value: "hidden" });
  } else {
    Reflect.deleteProperty(document, "visibilityState");
  }
  act(() => {
    window.dispatchEvent(new Event("visibilitychange"));
  });
}

// GitHub changes without a Dispatch event, so a mounted link reads its pull and checks again on
// its own 30 s interval; a hidden page reads nothing, and catches up when it is shown again.
test("a mounted GitHub pull refreshes every thirty seconds while visible, never while hidden", async () => {
  // TanStack loaded before happy-dom may take the page for a server and schedule no refetch
  // interval at all; this test is about that interval.
  const wasServer = environmentManager.isServer();
  environmentManager.setIsServer(() => false);
  jest.useFakeTimers();
  let title = "Before checks finished";
  let conclusion: string | null = null;
  let reads = 0;
  const githubRest = spyOn(api, "githubRest").mockImplementation(async (path) => {
    reads += 1;
    if (path.endsWith("/pulls/7")) {
      return json({ head: { sha: "abc123" }, state: "open", title });
    }
    return json({
      check_runs: path.includes("check-runs")
        ? [
            {
              id: 1,
              name: "build",
              status: conclusion === null ? "in_progress" : "completed",
              conclusion,
            },
          ]
        : [],
      workflow_runs: [],
    });
  });
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <QueryClientProvider client={client}>
      <GitHubLink link={{ kind: "github_pr", url: "https://github.com/acme/widgets/pull/7" }} />
    </QueryClientProvider>
  );
  try {
    await within(view.container).findByText("checks: pending");
    title = "Checks finished";
    conclusion = "success";
    await tick(29_000);
    expect(within(view.container).queryByText("Checks finished")).toBeNull();
    expect(reads).toBe(3);
    await tick(1_000);
    await within(view.container).findByText("Checks finished");
    await within(view.container).findByText("checks: success");
    expect(reads).toBe(6);
    setPageHidden(true);
    title = "Changed while hidden";
    await tick(60_000);
    expect(within(view.container).queryByText("Changed while hidden")).toBeNull();
    expect(reads).toBe(6);
    setPageHidden(false);
    await within(view.container).findByText("Changed while hidden");
  } finally {
    Reflect.deleteProperty(document, "visibilityState");
    view.unmount();
    client.clear();
    githubRest.mockRestore();
    realClock();
    environmentManager.setIsServer(() => wasServer);
  }
});
