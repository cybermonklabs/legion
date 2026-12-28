import { afterAll, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import type { PullRow, PullsDetail, PullsList } from "../../../../server/surfaces/pulls/contract";
import type { Selection } from "../../../../shared/contract";
import {
  parseReadTag,
  pullsExperimentEmpty,
  type ReadTag,
  readHeader,
  windowKey,
} from "../../../../shared/page-markers";
import { registerDom } from "../../../test/dom";
import { pageReceipt } from "../../../test/page-answers";
import { readAddress } from "../../address";

const { render, until, within } = await registerDom(
  "http://activity.test/pulls?experiment=exp-alpha&hours=168"
);
// React DOM checks for a document when it loads, so the surfaces load after the registration.
const surface = (await import("./index")).default;
const experimentPage = (await import("../experiment/index")).default;
// The DOM registration installs its own globals, so the stub goes in after it.
const reads: string[] = [];
const realFetch = globalThis.fetch;
globalThis.fetch = (async (input: RequestInfo | URL) => {
  reads.push(String(input));
  return new Response("{}", { status: 500 });
}) as typeof fetch;
afterAll(() => {
  globalThis.fetch = realFetch;
});

const selection: Selection = {
  scope: { kind: "experiments", ids: ["exp-alpha"] },
  window: { hours: 168 },
};

// Fails if the page says that no record links a pull request to an experiment, which Experiment
// contradicts by listing the merges of the experiment's repositories, or if it does not send the
// reader to the Experiment page, by that page's own path and label, on the same selection.
test("an experiment selection sends the reader to Experiment's merged pull requests", () => {
  const { container } = render(
    <QueryClientProvider client={new QueryClient()}>
      <surface.Component
        selection={selection}
        queryParameters={new URLSearchParams()}
        setQueryParameters={() => undefined}
        setSelection={() => undefined}
        onWindowRead={() => undefined}
        ask={() => undefined}
      />
    </QueryClientProvider>
  );
  const [name, value] = Object.entries(pullsExperimentEmpty)[0] ?? expect.unreachable();
  expect(Boolean(container.querySelector(`[${name}="${value}"]`))).toBe(true);
  const link = [...container.querySelectorAll("a")].find(
    (anchor) => new URL(anchor.href, location.origin).pathname === experimentPage.path
  );
  expect(link?.parentElement?.textContent?.trim()).toBe(
    "Experiment lists the pull requests merged in the repositories of the selected experiments."
  );
  const href = new URL(link?.getAttribute("href") ?? expect.unreachable(), "http://activity.test");
  expect(href.pathname).toBe(experimentPage.path);
  const address = readAddress(href.pathname, href.search, experimentPage.queryParameters);
  expect(address.selection).toEqual(selection);
  expect(reads).toEqual([]);
});

test("a Pulls deep link tags the selected window and reads the clipped list bounds", async () => {
  const selection = {
    scope: { kind: "project", project: "DEMO" },
    window: { hours: 168 },
  } satisfies Selection;
  const receipt = pageReceipt(selection, 48);
  const pull: PullRow = {
    repo: "example/project",
    number: 17,
    title: "The fixture pull request",
    state: "open",
    decision: null,
    updatedAt: null,
    issues: ["DEMO-1"],
    counts: { reviews: 0, decisions: 0, attempts: 0, requests: 0, jobs: 1, unresolved: 0 },
    failedJobs: 1,
    changesRequested: 0,
    record: "loaded",
    behind: false,
  };
  const observedAt = receipt.window.to;
  const list = {
    receipt,
    observedAt,
    total: 1,
    behind: null,
    rows: [pull],
    next: null,
  } satisfies PullsList;
  const event = {
    id: "sample-job",
    kind: "job",
    label: "The fixture's failed job",
    outcome: "failure",
    at: receipt.window.from,
    receivedAt: observedAt,
    revision: null,
    url: null,
    runId: null,
    attempt: null,
    finding: true,
  } as const;
  const detail = {
    receipt,
    observedAt,
    behind: null,
    pull,
    events: [event],
    next: null,
  } satisfies PullsDetail;
  const requests: { search: URLSearchParams; tag: ReadTag | null }[] = [];
  const fetch = spyOn(globalThis, "fetch").mockImplementation(
    Object.assign(
      async (input: RequestInfo | URL, init?: RequestInit) => {
        const { searchParams } = new URL(String(input), location.origin);
        if (!searchParams.has("repo")) return Response.json(list);
        requests.push({
          search: searchParams,
          tag: parseReadTag(new Headers(init?.headers).get(readHeader)),
        });
        return Response.json(detail);
      },
      { preconnect: globalThis.fetch.preconnect }
    )
  );
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <QueryClientProvider client={client}>
      <surface.Component
        selection={selection}
        queryParameters={new URLSearchParams({ pull: `${pull.repo}#${pull.number}` })}
        setQueryParameters={() => {}}
        setSelection={() => {}}
        onWindowRead={() => {}}
        ask={() => {}}
      />
    </QueryClientProvider>
  );
  try {
    await until("the pull request event to appear", () =>
      within(view.container).queryByText(event.label)
    );
    expect(requests.map(({ search }) => Object.fromEntries(search))).toEqual([
      {
        ...receipt.window,
        project: selection.scope.project,
        repo: pull.repo,
        number: String(pull.number),
        generation: receipt.generation,
        observedAt,
        view: "findings",
      },
    ]);
    expect(requests.map(({ tag }) => tag)).toEqual([
      { role: "press", attempt: 1, window: windowKey(selection.window) },
    ]);
  } finally {
    view.unmount();
    client.clear();
    fetch.mockRestore();
  }
});
