import { expect, jest, type Mock, spyOn, test } from "bun:test";
import { GITHUB_ADDRESSES } from "@legion/contracts/github-addresses";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, type RenderResult, render, waitFor, within } from "@testing-library/react";

import { appQueryClient, inABrowser } from "../../__tests__/app-query-client";
import { onRealTurns, realClock, tick } from "../../__tests__/fake-clock";
import { restorePageVisibility, setPageHidden } from "../../__tests__/page-visibility";
import { ApiError, api, REQUEST_DEADLINE_MS } from "../../api/client";
import type { ExternalLink } from "../../api/types";
import { GitHubLink, isPullRequestLink } from "./GitHubLink";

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

for (const { value, address } of GITHUB_ADDRESSES) {
  test(`the link ${value} ${address === null ? "is drawn as its address and asks GitHub nothing" : `reads GitHub's ${address.kind} ${address.owner}/${address.name}#${address.number}`}`, async () => {
    const answer = (path: string) => `The answer to ${path}`;
    const githubRest = spyOn(api, "githubRest").mockImplementation(async (path) =>
      json({ state: "open", title: answer(path) })
    );
    const link: ExternalLink = { kind: "url", url: value };
    const view = renderLink(link);
    try {
      expect(isPullRequestLink(link)).toBe(address?.kind === "pull");
      const drawn = view.q.getByRole("link");
      if (address === null) {
        expect(drawn.textContent).toBe(value);
        expect(githubRest).not.toHaveBeenCalled();
        return;
      }
      const reference = `${address.owner}/${address.name}#${address.number}`;
      const path = `repos/${address.owner}/${address.name}/${address.kind === "pull" ? "pulls" : "issues"}/${address.number}`;
      expect(within(drawn).getByText(`#${address.number}`)).toBeDefined();
      expect(within(drawn).getByText(`${address.owner}/${address.name}`)).toBeDefined();
      await within(drawn).findByText(answer(path));
      expect(drawn.getAttribute("title")).toBe(`${reference}: ${answer(path)}`);
      expect(githubRest.mock.calls).toEqual(
        address.kind === "pull" ? [[path, { headers: { "Cache-Control": "no-cache" } }]] : [[path]]
      );
    } finally {
      view.unmount();
      githubRest.mockRestore();
    }
  });
}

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

const sourced = (body: unknown, source: string, record?: "whole" | "partial") =>
  new Response(JSON.stringify(body), {
    headers: {
      "Content-Type": "application/json",
      "X-Dispatch-Source": source,
      ...(record === undefined ? {} : { "X-Dispatch-Record": record }),
    },
  });
const buildPassed = { conclusion: "success", id: 1, name: "build", status: "completed" };
const lintFailed = { conclusion: "failure", id: 2, name: "lint", status: "completed" };
const checkPage = "repos/owner/repository/commits/abc123/check-runs?per_page=100&page=1";
const workflowPage = "repos/owner/repository/actions/runs?head_sha=abc123&per_page=100&page=1";
const pinnedHeaders = { "Cache-Control": "no-cache", "X-Dispatch-Source": "github" };
const sourcedPull = "https://github.com/owner/repository/pull/7";
type ListRead = { path: string; headers: unknown; at: number };

for (const stored of ["check runs", "workflow runs", "both lists"] as const) {
  test(`a first check pass with stored ${stored} waits for verification at the read floor`, () =>
    inABrowser(async () => {
      jest.useFakeTimers();
      const listReads: ListRead[] = [];
      const githubRest = spyOn(api, "githubRest").mockImplementation(async (path, init) => {
        if (path === "repos/owner/repository/pulls/7") {
          return json({ head: { sha: "abc123" }, state: "open", title: "Ship the header" });
        }
        const pinned = init?.headers?.["X-Dispatch-Source"] === "github";
        const record = pinned ? (stored === "both lists" ? "whole" : "partial") : undefined;
        listReads.push({ path, headers: init?.headers, at: Date.now() });
        if (path === checkPage) {
          return !pinned && stored !== "workflow runs"
            ? sourced({ check_runs: [buildPassed] }, "stored")
            : sourced({ check_runs: [buildPassed, lintFailed] }, "github", record);
        }
        if (path === workflowPage) {
          return sourced(
            { total_count: 0, workflow_runs: [] },
            !pinned && stored !== "check runs" ? "stored" : "github",
            record
          );
        }
        throw new Error(`no answer for ${path}`);
      });
      const client = appQueryClient();
      const view = render(
        <QueryClientProvider client={client}>
          <GitHubLink link={{ kind: "github_pr", url: sourcedPull }} />
        </QueryClientProvider>
      );
      try {
        await tick(100);
        const card = within(view.container);
        if (stored === "both lists") {
          expect(card.getByText("checks: success")).toBeDefined();
        } else {
          expect(card.queryByText(/^checks:/)).toBeNull();
        }
        expect(listReads.map(({ path, headers }) => [path, headers])).toEqual([
          [checkPage, {}],
          [workflowPage, {}],
        ]);
        expect(client.getQueryData(["github-link-checks", sourcedPull, "abc123"])).toMatchObject({
          verifyPending: true,
          whole: false,
        });
        const lastPage = listReads.at(-1)?.at ?? 0;
        await tick(lastPage + 29_500 - Date.now());
        expect(listReads).toHaveLength(2);
        if (stored !== "both lists") expect(card.queryByText(/^checks:/)).toBeNull();
        await tick(1_000);
        await within(view.container).findByText("checks: failure");
        expect(listReads.slice(2).map(({ path, headers }) => [path, headers])).toEqual([
          [checkPage, pinnedHeaders],
          [workflowPage, pinnedHeaders],
        ]);
        const verifiedAt = listReads[2]?.at ?? 0;
        expect(verifiedAt - lastPage).toBeGreaterThanOrEqual(30_000);
        expect(verifiedAt - lastPage).toBeLessThan(31_000);
        expect(client.getQueryData(["github-link-checks", sourcedPull, "abc123"])).toMatchObject({
          verdict: "failure",
          verifyPending: false,
          whole: stored === "both lists",
        });
      } finally {
        view.unmount();
        client.clear();
        githubRest.mockRestore();
        realClock();
      }
    }));
}

test("a later check pass from both sources keeps the card's verdict until GitHub verifies it", () =>
  inABrowser(async () => {
    jest.useFakeTimers();
    let later = false;
    const listReads: ListRead[] = [];
    const githubRest = spyOn(api, "githubRest").mockImplementation(async (path, init) => {
      if (path === "repos/owner/repository/pulls/7") {
        return json({ head: { sha: "abc123" }, state: "open", title: "Ship the header" });
      }
      const pinned = init?.headers?.["X-Dispatch-Source"] === "github";
      listReads.push({ path, headers: init?.headers, at: Date.now() });
      if (path === checkPage) {
        if (!later) return sourced({ check_runs: [buildPassed, lintFailed] }, "github");
        return sourced({ check_runs: [buildPassed] }, pinned ? "github" : "stored");
      }
      if (path === workflowPage) return sourced({ total_count: 0, workflow_runs: [] }, "github");
      throw new Error(`no answer for ${path}`);
    });
    const client = appQueryClient();
    const view = render(
      <QueryClientProvider client={client}>
        <GitHubLink link={{ kind: "github_pr", url: sourcedPull }} />
      </QueryClientProvider>
    );
    try {
      await within(view.container).findByText("checks: failure");
      later = true;
      // The five-minute check of the incomplete record gets stored check runs and GitHub's workflow runs.
      await tick(300_000, 1_000);
      expect(listReads.slice(2).map(({ path, headers }) => [path, headers])).toEqual([
        [checkPage, {}],
        [workflowPage, {}],
      ]);
      expect(within(view.container).getByText("checks: failure")).toBeDefined();
      expect(client.getQueryData(["github-link-checks", sourcedPull, "abc123"])).toMatchObject({
        verdict: "failure",
        verifyPending: true,
        whole: false,
      });
      await tick(30_000, 1_000);
      await within(view.container).findByText("checks: success");
      expect(listReads.slice(4).map(({ path, headers }) => [path, headers])).toEqual([
        [checkPage, pinnedHeaders],
        [workflowPage, pinnedHeaders],
      ]);
      expect((listReads[4]?.at ?? 0) - (listReads[3]?.at ?? 0)).toBeGreaterThanOrEqual(30_000);
      expect(client.getQueryData(["github-link-checks", sourcedPull, "abc123"])).toMatchObject({
        verdict: "success",
        verifyPending: false,
        whole: false,
      });
    } finally {
      view.unmount();
      client.clear();
      githubRest.mockRestore();
      realClock();
    }
  }));

test("GitHubLink keeps the pull title and marks a first-byte-stalled checks stream unavailable at thirty seconds", async () => {
  jest.useFakeTimers();
  let signal: AbortSignal | undefined;
  let body: ReadableStreamDefaultController<Uint8Array> | undefined;
  let waiting = false;
  let fetch: Mock<typeof globalThis.fetch> | undefined;
  let client: QueryClient | undefined;
  let view: RenderResult | undefined;
  try {
    fetch = spyOn(globalThis, "fetch");
    fetch.mockImplementation((async (input: RequestInfo | URL, init?: RequestInit) => {
      const path = input.toString();
      if (path.endsWith("/pulls/7")) {
        return Response.json({ head: { sha: "abc123" }, state: "open", title: "Streamed checks" });
      }
      if (!path.includes("/check-runs?")) throw new Error(`Unexpected GitHub read: ${path}`);
      signal = init?.signal ?? undefined;
      return new Response(
        new ReadableStream<Uint8Array>(
          {
            start(controller) {
              body = controller;
              signal?.addEventListener("abort", () => controller.error(signal?.reason), {
                once: true,
              });
            },
            pull() {
              waiting = true;
            },
          },
          { highWaterMark: 0 }
        )
      );
    }) as typeof globalThis.fetch);
    client = new QueryClient({
      defaultOptions: { queries: { gcTime: Infinity, retry: false } },
    });
    view = render(
      <QueryClientProvider client={client}>
        <GitHubLink link={{ kind: "github_pr", url: "https://github.com/acme/widgets/pull/7" }} />
      </QueryClientProvider>
    );
    const { container } = view;
    await onRealTurns(() => waiting, "GitHubLink waiting for the first checks byte");
    act(() => jest.advanceTimersByTime(REQUEST_DEADLINE_MS - 1));
    expect(signal?.aborted).toBe(false);
    expect(within(container).queryByText("checks: unavailable")).toBeNull();
    act(() => jest.advanceTimersByTime(1));
    expect(signal?.aborted).toBe(true);
    expect(signal?.reason).toMatchObject({ name: "AbortError" });
    await onRealTurns(
      () => within(container).queryByText("checks: unavailable") !== null,
      "GitHubLink showing the failed checks read",
      { each: () => act(() => jest.advanceTimersByTime(1)) }
    );
    expect(within(container).getByText("Streamed checks")).toBeInTheDocument();
    expect(within(container).getByText("open")).toBeInTheDocument();
    expect(within(container).getByRole("link")).toHaveAttribute(
      "href",
      "https://github.com/acme/widgets/pull/7"
    );
  } finally {
    try {
      view?.unmount();
    } finally {
      try {
        client?.clear();
      } finally {
        try {
          body?.error(new Error("the checks reader was removed"));
        } finally {
          try {
            fetch?.mockRestore();
          } finally {
            try {
              realClock();
            } finally {
              jest.useRealTimers();
            }
          }
        }
      }
    }
  }
});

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

test("a remount inside thirty seconds reuses both GitHub answers", async () => {
  jest.useFakeTimers();
  let reads = 0;
  const githubRest = spyOn(api, "githubRest").mockImplementation(async (path) => {
    reads += 1;
    if (path.endsWith("/pulls/7")) {
      return json({ head: { sha: "abc123" }, state: "open", title: "Shared answer" });
    }
    return json({ check_runs: [], workflow_runs: [] });
  });
  const client = appQueryClient();
  const link: ExternalLink = { kind: "github_pr", url: "https://github.com/acme/widgets/pull/7" };
  const content = (
    <QueryClientProvider client={client}>
      <GitHubLink link={link} />
    </QueryClientProvider>
  );
  let view = render(content);
  try {
    await within(view.container).findByText("checks: no checks yet");
    view.unmount();
    await tick(29_000);
    view = render(content);
    await within(view.container).findByText("checks: no checks yet");
    await waitFor(() => expect(client.isFetching()).toBe(0));
    expect(reads).toBe(3);
  } finally {
    view.unmount();
    client.clear();
    githubRest.mockRestore();
    realClock();
  }
});

test("showing the tab refreshes pull details while incomplete checks keep their deadline", () =>
  inABrowser(async () => {
    jest.useFakeTimers();
    let title = "Before checks finished";
    let conclusion = "failure";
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
                status: "completed",
                conclusion,
              },
            ]
          : [],
        workflow_runs: [],
      });
    });
    const client = appQueryClient();
    const view = render(
      <QueryClientProvider client={client}>
        <GitHubLink link={{ kind: "github_pr", url: "https://github.com/acme/widgets/pull/7" }} />
      </QueryClientProvider>
    );
    try {
      await within(view.container).findByText("checks: failure");
      title = "Checks finished";
      conclusion = "success";
      await tick(90_000);
      expect(reads).toBe(3);
      expect(within(view.container).queryByText("Checks finished")).toBeNull();
      expect(within(view.container).getByText("checks: failure")).toBeDefined();
      setPageHidden(true);
      setPageHidden(false);
      await within(view.container).findByText("Checks finished");
      expect(reads).toBe(4);
      expect(within(view.container).getByText("checks: failure")).toBeDefined();
      await tick(211_000);
      await within(view.container).findByText("checks: success");
      expect(reads).toBe(6);
      const pullReads = githubRest.mock.calls.filter(([path]) => path.endsWith("/pulls/7"));
      expect(pullReads.map(([, init]) => init?.headers)).toEqual([
        { "Cache-Control": "no-cache" },
        { "Cache-Control": "no-cache", "X-Dispatch-Source": "github" },
      ]);
    } finally {
      restorePageVisibility();
      view.unmount();
      client.clear();
      githubRest.mockRestore();
      realClock();
    }
  }));

for (const [code, status] of [
  ["GITHUB_APP_NOT_INSTALLED", 404],
  ["GITHUB_TOKEN_UNAVAILABLE", 503],
] as const) {
  test(`a shown link answered ${code} makes one read and shows that details are unavailable`, () =>
    inABrowser(async () => {
      jest.useFakeTimers();
      const githubRest = spyOn(api, "githubRest").mockRejectedValue(
        new ApiError(status, { code, error: "GitHub could not be read" })
      );
      const client = appQueryClient();
      const view = render(
        <QueryClientProvider client={client}>
          <GitHubLink link={{ kind: "github_pr", url: "https://github.com/acme/widgets/pull/7" }} />
        </QueryClientProvider>
      );
      try {
        await waitFor(() =>
          expect(
            client.getQueryState(["github-link", "https://github.com/acme/widgets/pull/7"])?.status
          ).toBe("error")
        );
        await tick(90_000);
        expect(githubRest).toHaveBeenCalledTimes(1);
        expect(within(view.container).getByRole("link")).toHaveAttribute(
          "title",
          "GitHub details are unavailable for this repository."
        );
      } finally {
        view.unmount();
        client.clear();
        githubRest.mockRestore();
        realClock();
      }
    }));
}
