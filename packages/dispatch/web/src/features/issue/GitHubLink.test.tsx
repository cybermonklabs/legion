import { expect, jest, type Mock, spyOn, test } from "bun:test";
import { GITHUB_ADDRESSES } from "@legion/contracts/github-addresses";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, type RenderResult, render, waitFor, within } from "@testing-library/react";

import { appQueryClient, inABrowser } from "../../__tests__/app-query-client";
import { onRealTurns, realClock, tick } from "../../__tests__/fake-clock";
import { restorePageVisibility, setPageHidden } from "../../__tests__/page-visibility";
import { ApiError, api, REQUEST_DEADLINE_MS } from "../../api/client";
import type { ExternalLink } from "../../api/types";
import {
  GitHubLink,
  githubChecksQuery,
  githubLinkQuery,
  isPullRequestLink,
  sendGitHubLinkReads,
} from "./GitHubLink";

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

// Each row of the shared address table (`@legion/contracts`), which the server's citation reader
// is held to, as an issue's link. An issue or a pull request draws its repository and number
// and asks GitHub for that issue or pull request, and its tooltip, once GitHub answers, reads
// `<owner>/<name>#<number>` and the title; any other address asks GitHub nothing and is drawn as
// it is. A pull request is told by its address alone.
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
    // Each step runs whatever the step before it threw, in this order.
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

// The page keeps a GitHub answer fresh for its 30 s (`APP_QUERY_DEFAULTS`), as long as the
// interval it is read again on, so a remount inside it asks GitHub nothing.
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

for (const mount of ["ordinary", "unclaimed"] as const) {
  test.each(["stale answers", "failed reference", "failed checks"] as const)(
    `an ${mount} link respects the client's no-refetch/no-retry mount policy for %s`,
    async (held) => {
      const client = new QueryClient({
        defaultOptions: {
          queries: { refetchOnMount: false, retry: false, retryOnMount: false },
        },
      });
      const link: ExternalLink = {
        kind: "github_pr",
        url: "https://github.com/acme/widgets/pull/7",
      };
      const reference = githubLinkQuery(link);
      const checks = githubChecksQuery(link, "abc123");
      const githubRest = spyOn(api, "githubRest").mockRejectedValue(
        new ApiError(503, { code: "GITHUB_TOKEN_UNAVAILABLE", error: "No installation" })
      );
      if (held === "failed reference") {
        await client.fetchQuery(reference).catch(() => undefined);
      } else {
        client.setQueryData(
          reference.queryKey,
          { head: { sha: "abc123" }, state: "open", title: "Kept title" },
          { updatedAt: 1 }
        );
        if (held === "failed checks") {
          await client.fetchQuery(checks).catch(() => undefined);
        } else {
          client.setQueryData(checks.queryKey, "success", { updatedAt: 1 });
        }
      }
      githubRest.mockClear();
      const view = render(
        <QueryClientProvider client={client}>
          <GitHubLink
            link={link}
            openingReads={mount === "unclaimed" ? new Set<string>() : undefined}
          />
        </QueryClientProvider>
      );
      try {
        const drawn = within(view.container).getByRole("link");
        if (held === "failed reference") {
          expect(drawn).toHaveAttribute(
            "title",
            "GitHub details are unavailable for this repository."
          );
        } else {
          expect(drawn).toHaveTextContent("Kept title");
          expect(drawn).toHaveTextContent(
            `checks: ${held === "failed checks" ? "unavailable" : "success"}`
          );
        }
        await waitFor(() => expect(client.isFetching()).toBe(0));
        expect(
          githubRest,
          "mounting an unclaimed link overrode the client's policy"
        ).not.toHaveBeenCalled();
      } finally {
        view.unmount();
        client.clear();
        githubRest.mockRestore();
      }
    }
  );
}

// GitHub changes without a Dispatch event, so a mounted link reads its pull and checks again on
// its own 30 s interval; a hidden page reads nothing, and catches up when it is shown again.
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

// A repository Dispatch holds no App installation for answers 503 GITHUB_TOKEN_UNAVAILABLE until a
// person installs the App, so a shown link asks it once: not on its interval, and not in a retry.
// Any other failure, a GitHub outage, is asked again on the interval.
for (const [code, status, asksAgain] of [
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

test.each(["success", "failure"] as const)(
  "opening registration holds a GitHub reference and its dependent checks through %s",
  async (outcome) => {
    const reference = Promise.withResolvers<Response>();
    const checks = Promise.withResolvers<Response>();
    const githubRest = spyOn(api, "githubRest").mockImplementation((path) => {
      if (path === "repos/acme/web/pulls/7") return reference.promise;
      if (path.includes("/check-runs?")) return checks.promise;
      return Promise.resolve(json({ workflow_runs: [] }));
    });
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const link = { url: "https://github.com/acme/web/pull/7" };
    const held: Promise<unknown>[] = [];
    try {
      sendGitHubLinkReads(
        client,
        link,
        () => true,
        (read) => held.push(read)
      );
      expect(held).toHaveLength(1);
      reference.resolve(json({ head: { sha: "abc123" }, state: "open", title: "Ship the app" }));
      await held[0];
      expect(held).toHaveLength(2);
      expect(client.getQueryData(githubLinkQuery(link).queryKey)).toMatchObject({
        title: "Ship the app",
      });
      if (outcome === "success") checks.resolve(json({ check_runs: [] }));
      else checks.reject(new Error("checks unavailable"));
      await held[1];
      expect(client.getQueryState(githubChecksQuery(link, "abc123").queryKey)?.status).toBe(
        outcome === "success" ? "success" : "error"
      );
    } finally {
      client.clear();
      githubRest.mockRestore();
    }
  }
);
