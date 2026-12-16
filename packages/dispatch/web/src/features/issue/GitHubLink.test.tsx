import { expect, jest, type Mock, spyOn, test } from "bun:test";
import type { CiHeadCheckV2, CiHeadV2 } from "@legion/contracts/dispatch-api-v2";
import { GITHUB_ADDRESSES } from "@legion/contracts/github-addresses";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, type RenderResult, render, waitFor, within } from "@testing-library/react";

import { appQueryClient, inABrowser } from "../../__tests__/app-query-client";
import { onRealTurns, realClock, tick } from "../../__tests__/fake-clock";
import { restorePageVisibility, setPageHidden } from "../../__tests__/page-visibility";
import { ApiError, api, REQUEST_DEADLINE_MS } from "../../api/client";
import type { ExternalLink } from "../../api/types";
import { NoTooltips } from "../issue-page/NoTooltips";
import { CONTROL_LABELS } from "../issue-page/page-words";
import { exactTimeLabel } from "../refs/Timestamp";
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
          expect(client.getQueryState(["github", "repos/acme/widgets/pulls/7"])?.status).toBe(
            "error"
          )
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

// Dispatch's copy of the CI evidence is read for a whole commit SHA alone, so a pull request of
// these rows has one as its head.
const HEAD = "4198cda5fd0ae76e055089846f40f7be0d10dcf4";
const STORED_AT = "2026-12-15T10:02:00Z";
const PULL_READ = "repos/acme/widgets/pulls/7";
const CHECK_RUNS_READ = `repos/acme/widgets/commits/${HEAD}/check-runs?per_page=100&page=1`;
const WORKFLOW_RUNS_READ = `repos/acme/widgets/actions/runs?head_sha=${HEAD}&per_page=100&page=1`;
const ACTIONS_APP = 15368;
const OTHER_APP = 99;

function storedCheck(check: {
  readonly app?: number;
  readonly conclusion: string | null;
  readonly event?: string;
  readonly id: number;
  readonly name: string;
  readonly suite: number;
  readonly unresolved?: boolean;
}): CiHeadCheckV2 {
  return {
    app_id: check.app ?? ACTIONS_APP,
    app_slug: "github-actions",
    check_run_id: check.id,
    check_suite_id: check.suite,
    completed_at: check.conclusion === null ? null : STORED_AT,
    conclusion: check.conclusion,
    name: check.name,
    revision: 3,
    started_at: STORED_AT,
    status: check.conclusion === null ? "in_progress" : "completed",
    unresolved: check.unresolved ?? false,
    url: null,
    workflow_event: check.event ?? "pull_request",
  };
}

/** The copy's answer for a head it holds, complete and settled unless `flags` says otherwise. */
function storedHead(
  checks: CiHeadCheckV2[],
  flags: Partial<Pick<CiHeadV2, "complete" | "settled">> = {}
): CiHeadV2 {
  return {
    checks,
    complete: true,
    held: true,
    repo: "acme/widgets",
    revision: 3,
    revision_at: STORED_AT,
    settled: true,
    sha: HEAD,
    statuses: [],
    unread: null,
    ...flags,
  };
}

/** One check run as GitHub's check-runs read answers it, trimmed by the proxy. */
interface GitHubCheckRun {
  readonly app: { readonly id: number } | null;
  readonly check_suite: { readonly id: number };
  readonly conclusion: string | null;
  readonly id: number;
  readonly name: string;
  readonly status: string;
}

/** One workflow run as GitHub's workflow-runs read answers it, trimmed by the proxy. */
interface GitHubWorkflowRun {
  readonly check_suite_id: number;
  readonly event: string;
  readonly id: number;
  readonly name: string;
}

/** A check run of GitHub Actions unless `app` names another App, or none (`null`); completed
 *  unless its conclusion is `null`. */
function githubRun(
  id: number,
  name: string,
  suite: number,
  conclusion: string | null,
  app: number | null = ACTIONS_APP
): GitHubCheckRun {
  return {
    app: app === null ? null : { id: app },
    check_suite: { id: suite },
    conclusion,
    id,
    name,
    status: conclusion === null ? "in_progress" : "completed",
  };
}

function githubWorkflow(suite: number, name: string, event = "pull_request"): GitHubWorkflowRun {
  return { check_suite_id: suite, event, id: 70_000 + suite, name };
}

const CI_WORKFLOWS = [
  githubWorkflow(701, "CI"),
  githubWorkflow(702, "Test"),
  githubWorkflow(703, "E2E"),
];

/** A pull request's checks at a whole head: what the copy answers, and GitHub's check runs and
 *  workflow runs; then the verdict the badge draws, which is always GitHub's, whether the badge
 *  names the copy (`stored`, with its age and that GitHub agrees) or GitHub alone, and every
 *  GitHub read after the pull request's, in order. In a row of a guard that keeps the copy off
 *  the badge, the copy's verdict matches GitHub's, so only the guard decides the naming. */
interface CopyRow {
  readonly name: string;
  readonly copy: CiHeadV2 | Error;
  readonly checkRuns: readonly GitHubCheckRun[];
  readonly workflowRuns: readonly GitHubWorkflowRun[];
  readonly verdict: "failure" | "pending" | "success";
  readonly decidedBy: "GitHub" | "stored";
  readonly reads: readonly string[];
}

const lintPassed = storedCheck({ conclusion: "success", id: 9101, name: "lint", suite: 701 });
const lintFailed = storedCheck({ conclusion: "failure", id: 9101, name: "lint", suite: 701 });
const buildFailed = storedCheck({ conclusion: "failure", id: 9201, name: "build", suite: 801 });
const twoBuildSuites = [
  buildFailed,
  storedCheck({ conclusion: "success", id: 9202, name: "build", suite: 802 }),
];
const githubTwoBuildSuites = [
  githubRun(9201, "build", 801, "failure"),
  githubRun(9202, "build", 802, "success"),
];
/** A head the copy holds no record of. */
const notHeld: CiHeadV2 = {
  checks: null,
  complete: null,
  held: false,
  repo: "acme/widgets",
  revision: null,
  revision_at: null,
  settled: null,
  sha: HEAD,
  statuses: null,
  unread: "absent",
};

const COPY_ROWS: readonly CopyRow[] = [
  {
    name: "a stored failure GitHub's check runs agree with is named beside GitHub's failure",
    copy: storedHead([lintFailed]),
    checkRuns: [githubRun(9101, "lint", 701, "failure")],
    workflowRuns: CI_WORKFLOWS,
    verdict: "failure",
    decidedBy: "stored",
    reads: [CHECK_RUNS_READ],
  },
  {
    name: "a stored failure beside a newer passing run of its suite on GitHub draws GitHub's success, with no workflow listing",
    copy: storedHead([lintFailed]),
    checkRuns: [githubRun(9101, "lint", 701, "failure"), githubRun(9104, "lint", 701, "success")],
    workflowRuns: CI_WORKFLOWS,
    verdict: "success",
    decidedBy: "GitHub",
    reads: [CHECK_RUNS_READ],
  },
  {
    name: "a stored success GitHub's check runs agree with is named, and the copy names their suites",
    copy: storedHead([
      lintPassed,
      storedCheck({ conclusion: "success", id: 9102, name: "test", suite: 702 }),
    ]),
    checkRuns: [githubRun(9101, "lint", 701, "success"), githubRun(9102, "test", 702, "success")],
    workflowRuns: CI_WORKFLOWS,
    verdict: "success",
    decidedBy: "stored",
    reads: [CHECK_RUNS_READ],
  },
  {
    name: "a stored success beside a newer failed run on GitHub draws GitHub's failure",
    copy: storedHead([lintPassed]),
    checkRuns: [githubRun(9101, "lint", 701, "success"), githubRun(9104, "lint", 701, "failure")],
    workflowRuns: CI_WORKFLOWS,
    verdict: "failure",
    decidedBy: "GitHub",
    reads: [CHECK_RUNS_READ],
  },
  {
    name: "a stored success beside a failed run of a suite the copy lacks lists the workflow runs and draws GitHub's failure",
    copy: storedHead([lintPassed]),
    checkRuns: [githubRun(9101, "lint", 701, "success"), githubRun(9105, "e2e", 703, "failure")],
    workflowRuns: CI_WORKFLOWS,
    verdict: "failure",
    decidedBy: "GitHub",
    reads: [CHECK_RUNS_READ, WORKFLOW_RUNS_READ],
  },
  {
    name: "a copy that files a failed check's suite under an event GitHub leaves out lists the workflow runs and draws GitHub's failure",
    copy: storedHead([
      lintPassed,
      storedCheck({
        conclusion: "failure",
        event: "workflow_dispatch",
        id: 9201,
        name: "build",
        suite: 801,
      }),
    ]),
    checkRuns: [githubRun(9101, "lint", 701, "success"), githubRun(9201, "build", 801, "failure")],
    workflowRuns: [...CI_WORKFLOWS, githubWorkflow(801, "Build")],
    verdict: "failure",
    decidedBy: "stored",
    reads: [CHECK_RUNS_READ, WORKFLOW_RUNS_READ],
  },
  {
    name: "a copy that files a running check's suite under an event GitHub leaves out lists the workflow runs and draws GitHub's pending",
    copy: storedHead([
      lintPassed,
      storedCheck({
        conclusion: "success",
        event: "workflow_dispatch",
        id: 9201,
        name: "build",
        suite: 801,
      }),
    ]),
    checkRuns: [githubRun(9101, "lint", 701, "success"), githubRun(9201, "build", 801, null)],
    workflowRuns: [...CI_WORKFLOWS, githubWorkflow(801, "Build")],
    verdict: "pending",
    decidedBy: "GitHub",
    reads: [CHECK_RUNS_READ, WORKFLOW_RUNS_READ],
  },
  {
    name: "a run GitHub gives a success but not a completed status counts as unfinished where the copy's event would drop it",
    copy: storedHead([
      lintPassed,
      storedCheck({
        conclusion: "success",
        event: "workflow_dispatch",
        id: 9201,
        name: "build",
        suite: 801,
      }),
    ]),
    checkRuns: [
      githubRun(9101, "lint", 701, "success"),
      { ...githubRun(9201, "build", 801, "success"), status: "in_progress" },
    ],
    workflowRuns: [...CI_WORKFLOWS, githubWorkflow(801, "Build")],
    verdict: "pending",
    decidedBy: "GitHub",
    reads: [CHECK_RUNS_READ, WORKFLOW_RUNS_READ],
  },
  {
    name: "a check the copy files under an event GitHub leaves out, which passed on GitHub, needs no workflow listing",
    copy: storedHead([
      lintPassed,
      storedCheck({
        conclusion: "success",
        event: "workflow_dispatch",
        id: 9201,
        name: "deploy",
        suite: 801,
      }),
    ]),
    checkRuns: [githubRun(9101, "lint", 701, "success"), githubRun(9201, "deploy", 801, "success")],
    workflowRuns: [...CI_WORKFLOWS, githubWorkflow(801, "Deploy", "workflow_dispatch")],
    verdict: "success",
    decidedBy: "stored",
    reads: [CHECK_RUNS_READ],
  },
  {
    name: "another App's check run beside the suites the copy names needs no workflow listing",
    copy: storedHead([lintPassed]),
    checkRuns: [
      githubRun(9101, "lint", 701, "success"),
      githubRun(9300, "coverage", 900, "success", OTHER_APP),
    ],
    workflowRuns: CI_WORKFLOWS,
    verdict: "success",
    decidedBy: "stored",
    reads: [CHECK_RUNS_READ],
  },
  {
    name: "a failed run of no named App beside another App's newer run in its suite lists the workflow runs and draws GitHub's failure",
    copy: storedHead([
      storedCheck({ app: OTHER_APP, conclusion: "success", id: 9202, name: "build", suite: 801 }),
    ]),
    checkRuns: [
      githubRun(9201, "build", 801, "failure", null),
      githubRun(9202, "build", 801, "success", OTHER_APP),
    ],
    workflowRuns: CI_WORKFLOWS,
    verdict: "failure",
    decidedBy: "GitHub",
    reads: [CHECK_RUNS_READ, WORKFLOW_RUNS_READ],
  },
  {
    name: "a check run id GitHub answers twice, once as a failed build the copy's keying drops, lists the workflow runs and draws GitHub's failure",
    copy: storedHead([
      lintPassed,
      storedCheck({ conclusion: "success", id: 9202, name: "build", suite: 802 }),
    ]),
    checkRuns: [
      githubRun(9101, "build", 701, "failure"),
      githubRun(9202, "build", 802, "success"),
      githubRun(9101, "lint", 701, "success"),
    ],
    workflowRuns: [githubWorkflow(701, "CI"), githubWorkflow(802, "Release")],
    verdict: "failure",
    decidedBy: "GitHub",
    reads: [CHECK_RUNS_READ, WORKFLOW_RUNS_READ],
  },
  {
    name: "a copy that files two suites of one check under one event GitHub tells apart lists the workflow runs and keeps the older suite's failure",
    copy: storedHead([
      buildFailed,
      storedCheck({ conclusion: "success", id: 9203, name: "lint", suite: 802 }),
    ]),
    checkRuns: [...githubTwoBuildSuites, githubRun(9203, "lint", 802, "success")],
    workflowRuns: [githubWorkflow(801, "CI"), githubWorkflow(802, "Deploy", "push")],
    verdict: "failure",
    decidedBy: "stored",
    reads: [CHECK_RUNS_READ, WORKFLOW_RUNS_READ],
  },
  {
    name: "a stored success beside no check runs on GitHub is GitHub's answer, not an agreement",
    copy: storedHead([lintPassed]),
    checkRuns: [],
    workflowRuns: CI_WORKFLOWS,
    verdict: "success",
    decidedBy: "GitHub",
    reads: [CHECK_RUNS_READ],
  },
  {
    name: "a copy that is not complete is not named, though its verdict is GitHub's",
    copy: storedHead([lintPassed], { complete: false }),
    checkRuns: [githubRun(9101, "lint", 701, "success")],
    workflowRuns: CI_WORKFLOWS,
    verdict: "success",
    decidedBy: "GitHub",
    reads: [CHECK_RUNS_READ, WORKFLOW_RUNS_READ],
  },
  {
    name: "a copy that is not settled is not named, though its verdict is GitHub's",
    copy: storedHead([lintPassed], { settled: false }),
    checkRuns: [githubRun(9101, "lint", 701, "success")],
    workflowRuns: CI_WORKFLOWS,
    verdict: "success",
    decidedBy: "GitHub",
    reads: [CHECK_RUNS_READ, WORKFLOW_RUNS_READ],
  },
  {
    name: "an unresolved stored check is not named, keyed by the suites the copy names",
    copy: storedHead([
      storedCheck({ conclusion: "success", id: 9101, name: "lint", suite: 701, unresolved: true }),
    ]),
    checkRuns: [githubRun(9101, "lint", 701, "success")],
    workflowRuns: CI_WORKFLOWS,
    verdict: "success",
    decidedBy: "GitHub",
    reads: [CHECK_RUNS_READ],
  },
  {
    name: "a settled copy with no checks is not named",
    copy: storedHead([]),
    checkRuns: [githubRun(9101, "lint", 701, "success")],
    workflowRuns: CI_WORKFLOWS,
    verdict: "success",
    decidedBy: "GitHub",
    reads: [CHECK_RUNS_READ, WORKFLOW_RUNS_READ],
  },
  {
    name: "a stored check still running is not named, though GitHub's is running too",
    copy: storedHead([storedCheck({ conclusion: null, id: 9101, name: "lint", suite: 701 })]),
    checkRuns: [githubRun(9101, "lint", 701, null)],
    workflowRuns: CI_WORKFLOWS,
    verdict: "pending",
    decidedBy: "GitHub",
    reads: [CHECK_RUNS_READ],
  },
  {
    name: "a copy that could not be read leaves the checks to GitHub",
    copy: new ApiError(500, { code: "INTERNAL", error: "the copy could not be read" }),
    checkRuns: [githubRun(9101, "lint", 701, "success")],
    workflowRuns: CI_WORKFLOWS,
    verdict: "success",
    decidedBy: "GitHub",
    reads: [CHECK_RUNS_READ, WORKFLOW_RUNS_READ],
  },
  {
    name: "a head the copy does not hold leaves the checks to GitHub",
    copy: notHeld,
    checkRuns: [githubRun(9101, "lint", 701, "success")],
    workflowRuns: CI_WORKFLOWS,
    verdict: "success",
    decidedBy: "GitHub",
    reads: [CHECK_RUNS_READ, WORKFLOW_RUNS_READ],
  },
  {
    name: "two suites of runs that name no App, which the workflow listing lacks, are two checks",
    copy: notHeld,
    checkRuns: [
      githubRun(9201, "build", 801, "failure", null),
      githubRun(9202, "build", 802, "success", null),
    ],
    workflowRuns: CI_WORKFLOWS,
    verdict: "failure",
    decidedBy: "GitHub",
    reads: [CHECK_RUNS_READ, WORKFLOW_RUNS_READ],
  },
  {
    name: "two Actions suites the workflow listing lacks are two checks, so a newer success hides no failure",
    copy: notHeld,
    checkRuns: githubTwoBuildSuites,
    workflowRuns: CI_WORKFLOWS,
    verdict: "failure",
    decidedBy: "GitHub",
    reads: [CHECK_RUNS_READ, WORKFLOW_RUNS_READ],
  },
  {
    name: "a stored success beside two Actions suites the workflow listing lacks draws GitHub's failure",
    copy: storedHead([lintPassed]),
    checkRuns: [githubRun(9101, "lint", 701, "success"), ...githubTwoBuildSuites],
    workflowRuns: CI_WORKFLOWS,
    verdict: "failure",
    decidedBy: "GitHub",
    reads: [CHECK_RUNS_READ, WORKFLOW_RUNS_READ],
  },
  {
    name: "two suites of one check that are two workflows: the names make the stored failure count, as GitHub's does",
    copy: storedHead(twoBuildSuites),
    checkRuns: githubTwoBuildSuites,
    workflowRuns: [githubWorkflow(801, "CI"), githubWorkflow(802, "Release")],
    verdict: "failure",
    decidedBy: "stored",
    reads: [CHECK_RUNS_READ, WORKFLOW_RUNS_READ],
  },
  {
    name: "two suites of one check that are one workflow's rerun: the newer success is named once GitHub agrees, with the names listed once",
    copy: storedHead(twoBuildSuites),
    checkRuns: githubTwoBuildSuites,
    workflowRuns: [githubWorkflow(801, "CI"), githubWorkflow(802, "CI")],
    verdict: "success",
    decidedBy: "stored",
    reads: [CHECK_RUNS_READ, WORKFLOW_RUNS_READ],
  },
  {
    name: "a suite the copy lacks beside two suites whose names the copy lacks asks for one workflow listing, after GitHub's check runs",
    copy: storedHead(twoBuildSuites),
    checkRuns: [...githubTwoBuildSuites, githubRun(9301, "e2e", 803, "success")],
    workflowRuns: [githubWorkflow(801, "CI"), githubWorkflow(802, "CI")],
    verdict: "success",
    decidedBy: "stored",
    reads: [CHECK_RUNS_READ, WORKFLOW_RUNS_READ],
  },
  {
    name: "two suites whose names the copy lacks are listed for the copy's verdict though GitHub's runs need no listing",
    copy: storedHead(twoBuildSuites),
    checkRuns: [...githubTwoBuildSuites, githubRun(9203, "build", 801, "success")],
    workflowRuns: [githubWorkflow(801, "CI"), githubWorkflow(802, "Release")],
    verdict: "success",
    decidedBy: "GitHub",
    reads: [CHECK_RUNS_READ, WORKFLOW_RUNS_READ],
  },
  {
    name: "another App's check run beside the listed workflow runs asks for no second listing",
    copy: storedHead(twoBuildSuites),
    checkRuns: [...githubTwoBuildSuites, githubRun(9300, "coverage", 900, "success", OTHER_APP)],
    workflowRuns: [githubWorkflow(801, "CI"), githubWorkflow(802, "CI")],
    verdict: "success",
    decidedBy: "stored",
    reads: [CHECK_RUNS_READ, WORKFLOW_RUNS_READ],
  },
  {
    name: "another App's check run asks for no second listing when an unresolved check leaves the checks to GitHub",
    copy: storedHead([
      buildFailed,
      storedCheck({ conclusion: "failure", id: 9202, name: "build", suite: 802, unresolved: true }),
    ]),
    checkRuns: [...githubTwoBuildSuites, githubRun(9300, "coverage", 900, "success", OTHER_APP)],
    workflowRuns: [githubWorkflow(801, "CI"), githubWorkflow(802, "CI")],
    verdict: "success",
    decidedBy: "GitHub",
    reads: [CHECK_RUNS_READ, WORKFLOW_RUNS_READ],
  },
];

// The copy is read for a whole SHA alone; a GitHub read a row does not list fails it.
for (const row of COPY_ROWS) {
  test(`the checks badge of a whole head: ${row.name}`, async () => {
    const githubRest = spyOn(api, "githubRest").mockImplementation(async (path) => {
      if (path === PULL_READ) {
        return json({ head: { sha: HEAD }, state: "open", title: "Read the copy" });
      }
      if (path === CHECK_RUNS_READ) return json({ check_runs: row.checkRuns });
      if (path === WORKFLOW_RUNS_READ) return json({ workflow_runs: row.workflowRuns });
      throw new Error(`Unexpected GitHub read: ${path}`);
    });
    const getCiHead = spyOn(api, "getCiHead").mockImplementation(async () => {
      if (row.copy instanceof Error) throw row.copy;
      return row.copy;
    });
    const view = renderLink({ kind: "github_pr", url: "https://github.com/acme/widgets/pull/7" });
    try {
      const badge = await view.q.findByText(`checks: ${row.verdict}`);
      const stored = badge.querySelector("time");
      if (row.decidedBy === "GitHub") {
        expect(badge.textContent).toBe(`checks: ${row.verdict} · GitHub`);
        expect(stored).toBeNull();
      } else {
        expect(stored?.getAttribute("datetime")).toBe(STORED_AT);
        expect(badge.textContent).toBe(
          `checks: ${row.verdict} · CI evidence stored ${stored?.textContent}; GitHub agrees`
        );
      }
      expect(getCiHead.mock.calls).toEqual([["acme/widgets", HEAD]]);
      expect(githubRest.mock.calls.map(([path]) => path)).toEqual([PULL_READ, ...row.reads]);
    } finally {
      view.unmount();
      githubRest.mockRestore();
      getCiHead.mockRestore();
    }
  });
}

// No tooltip carries the instant inside `NoTooltips`, so the badge draws it.
test("inside NoTooltips a confirmed stored success says so in the page's words", async () => {
  const githubRest = spyOn(api, "githubRest").mockImplementation(async (path) => {
    if (path === PULL_READ) {
      return json({ head: { sha: HEAD }, state: "open", title: "Read the copy" });
    }
    if (path === CHECK_RUNS_READ) {
      return json({ check_runs: [githubRun(9101, "lint", 701, "success")] });
    }
    throw new Error(`Unexpected GitHub read: ${path}`);
  });
  const getCiHead = spyOn(api, "getCiHead").mockResolvedValue(storedHead([lintPassed]));
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <QueryClientProvider client={queryClient}>
      <NoTooltips>
        <GitHubLink link={{ kind: "github_pr", url: "https://github.com/acme/widgets/pull/7" }} />
      </NoTooltips>
    </QueryClientProvider>
  );
  try {
    const badge = (await within(view.container).findByText("success")).parentElement;
    const stored = badge?.querySelector("time");
    expect(stored?.hasAttribute("title")).toBe(false);
    expect(stored?.textContent).toEndWith(`(${exactTimeLabel(new Date(STORED_AT))})`);
    expect(badge?.textContent).toBe(
      `${CONTROL_LABELS.github_checks}: success · ${CONTROL_LABELS.github_checks_stored} ${stored?.textContent}; ${CONTROL_LABELS.github_checks_confirmed}`
    );
  } finally {
    view.unmount();
    githubRest.mockRestore();
    getCiHead.mockRestore();
  }
});
