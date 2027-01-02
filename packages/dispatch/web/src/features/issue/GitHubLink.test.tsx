import { expect, jest, type Mock, spyOn, test } from "bun:test";
import type { ExternalLink } from "@legion/contracts";
import { GITHUB_ADDRESSES } from "@legion/contracts/github-addresses";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, type RenderResult, render, waitFor, within } from "@testing-library/react";
import { appQueryClient, inABrowser } from "../../__tests__/app-query-client";
import { onRealTurns, realClock, tick } from "../../__tests__/fake-clock";
import { noAnswer, refusal } from "../../__tests__/kept-page";
import { restorePageVisibility, setPageHidden } from "../../__tests__/page-visibility";
import { ApiError, api, REQUEST_DEADLINE_MS } from "../../api/client";
import { DispatchQueryClient } from "../../api/query-client";
import { GitHubLink, isPullRequestLink } from "./GitHubLink";

function renderLink(link: ExternalLink) {
  const queryClient = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <QueryClientProvider client={queryClient}>
      <GitHubLink link={link} />
    </QueryClientProvider>
  );
  return { ...view, q: within(view.container), queryClient };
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
      expect(githubRest.mock.calls).toEqual([[path]]);
    } finally {
      view.unmount();
      githubRest.mockRestore();
    }
  });
}

test("a link keeps its title and state when a later read gets no answer, and gives them up once GitHub refuses it", async () => {
  const url = "https://github.com/owner/repository/issues/7";
  const githubRest = spyOn(api, "githubRest").mockResolvedValue(
    json({ state: "open", title: "Ship the header" })
  );
  const view = renderLink({ kind: "github_issue", url });
  const readAgain = (error: Error) => {
    githubRest.mockRejectedValue(error);
    return act(() => view.queryClient.invalidateQueries({ queryKey: ["github-link", url] }));
  };
  const drawn = () => view.q.getByRole("link").textContent;
  try {
    await view.q.findByText("Ship the header");
    await readAgain(noAnswer());
    expect(view.queryClient.getQueryState(["github-link", url])?.status).toBe("error");
    expect(drawn()).toBe("#7Ship the headeropen");
    await readAgain(new ApiError(404, { error: "Not Found" }));
    expect(drawn()).toBe("#7owner/repository");
    await readAgain(noAnswer());
    expect(drawn()).toBe("#7owner/repository");
  } finally {
    view.unmount();
    githubRest.mockRestore();
  }
});

test("a pull request keeps its checks when a later read gets no answer, and gives them up when they or the pull request are refused", async () => {
  const url = "https://github.com/owner/repository/pull/7";
  const failure: { checks?: Error | undefined; pull?: Error } = {};
  const githubRest = spyOn(api, "githubRest").mockImplementation(async (path) => {
    const pull = path.endsWith("/pulls/7");
    const error = pull ? failure.pull : failure.checks;
    if (error !== undefined) throw error;
    return json(
      pull
        ? { head: { sha: "abc123" }, state: "open", title: "Ship the header" }
        : { check_runs: [], workflow_runs: [] }
    );
  });
  const view = renderLink({ kind: "github_pr", url });
  const drawn = () => view.q.getByRole("link").textContent;
  const readAgain = (read: "github-link" | "github-link-checks") =>
    act(() => view.queryClient.invalidateQueries({ queryKey: [read, url] }));
  try {
    await view.q.findByText("checks: success");
    failure.checks = noAnswer();
    await readAgain("github-link-checks");
    expect(view.queryClient.isFetching()).toBe(0);
    expect(drawn()).toBe("#7Ship the headeropenchecks: success");

    failure.checks = new ApiError(503, { code: "GITHUB_TOKEN_UNAVAILABLE", error: "no token" });
    await readAgain("github-link-checks");
    expect(drawn()).toBe("#7Ship the headeropenchecks: unavailable");

    failure.checks = undefined;
    await readAgain("github-link-checks");
    expect(drawn()).toBe("#7Ship the headeropenchecks: success");
    failure.checks = refusal();
    await readAgain("github-link-checks");
    expect(drawn()).toBe("#7Ship the headeropenchecks: unavailable");

    failure.pull = refusal();
    await readAgain("github-link");
    expect(drawn()).toBe("#7owner/repository");
  } finally {
    view.unmount();
    githubRest.mockRestore();
  }
});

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

// The proxy answers a head's check runs from Dispatch's stored CI record or from GitHub and names
// which in X-Dispatch-Source. A read whose lists came from both is read again with each request
// pinned to GitHub. Here the proxy, left to choose, would always answer the check runs from the
// record (a passing run alone) and the workflow runs from GitHub; GitHub lists a failing run too.
test("a pull request's checks read from two sources are read again from GitHub alone", async () => {
  const sourced = (body: unknown, source: string) =>
    new Response(JSON.stringify(body), {
      headers: { "Content-Type": "application/json", "X-Dispatch-Source": source },
    });
  const reads: { path: string; pinned: boolean }[] = [];
  const githubRest = spyOn(api, "githubRest").mockImplementation(async (path, init) => {
    const pinned = init?.headers?.["X-Dispatch-Source"] === "github";
    reads.push({ path, pinned });
    if (path === "repos/owner/repository/pulls/7") {
      return json({ head: { sha: "abc123" }, state: "open", title: "Ship the header" });
    }
    if (path.startsWith("repos/owner/repository/commits/abc123/check-runs?")) {
      if (!pinned) {
        return sourced(
          { check_runs: [{ conclusion: "success", id: 1, name: "build", status: "completed" }] },
          "stored"
        );
      }
      return sourced(
        {
          check_runs: [
            { conclusion: "success", id: 1, name: "build", status: "completed" },
            { conclusion: "failure", id: 2, name: "lint", status: "completed" },
          ],
        },
        "github"
      );
    }
    if (path.startsWith("repos/owner/repository/actions/runs?head_sha=abc123&")) {
      return sourced({ total_count: 0, workflow_runs: [] }, "github");
    }
    throw new Error(`no answer for ${path}`);
  });
  const view = renderLink({ kind: "github_pr", url: "https://github.com/owner/repository/pull/7" });
  try {
    const link = await view.q.findByRole("link");
    expect(await within(link).findByText("checks: failure")).toBeDefined();
    const headReads = reads.filter(({ path }) => !path.endsWith("/pulls/7"));
    expect(headReads.map(({ pinned }) => pinned)).toEqual([false, false, true, true]);
  } finally {
    view.unmount();
    githubRest.mockRestore();
  }
});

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
    await within(view.container).findByText("checks: success");
    view.unmount();
    await tick(29_000);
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

test("a mounted GitHub pull refreshes every thirty seconds while visible, never while hidden", () =>
  inABrowser(async () => {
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
    const client = appQueryClient();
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
      restorePageVisibility();
      view.unmount();
      client.clear();
      githubRest.mockRestore();
      realClock();
    }
  }));

for (const [code, status, asksAgain] of [
  ["GITHUB_APP_NOT_INSTALLED", 404, false],
  ["GITHUB_TOKEN_UNAVAILABLE", 503, false],
  ["GITHUB_UPSTREAM", 502, true],
] as const) {
  test(`a shown link answered ${code} ${asksAgain ? "asks again on its interval" : "asks once"}`, () =>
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
        if (asksAgain) {
          expect(githubRest.mock.calls.length).toBeGreaterThan(1);
        } else {
          expect(githubRest).toHaveBeenCalledTimes(1);
          expect(within(view.container).getByRole("link")).toHaveAttribute(
            "title",
            "GitHub details are unavailable for this repository."
          );
        }
      } finally {
        view.unmount();
        client.clear();
        githubRest.mockRestore();
        realClock();
      }
    }));
}
