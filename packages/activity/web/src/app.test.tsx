import { afterEach, expect, mock, spyOn, test } from "bun:test";
import { until } from "@legion/test-fixtures/wait";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { z } from "zod";
import type { ExperimentList } from "../../server/surfaces/experiment/contract";
import { receiptSchema, selectionFrom } from "../../shared/contract";
import { registerDom } from "../test/dom";
import { readActivity } from "./api";
import type { SurfaceDescriptor, SurfaceProps } from "./surface";
import { startAsk } from "./surfaces/ask/api";
import { fixture as experimentFixture } from "./surfaces/experiment/page.fixture";

const { act, fireEvent, getConfig, render, waitFor, within } = await registerDom(
  "http://activity.test/probe?root=DEMO-3&related=DEMO-11&from=2025-01-01T00:00:00.000Z&to=2025-01-02T00:00:00.000Z"
);
// Load the views after DOM registration so React can mount their portals.
const { default: experiment } = await import("./surfaces/experiment");
const { default: changeEffect } = await import("./surfaces/change-effect");
const { default: overview } = await import("./surfaces/overview");

function Probe({ selection, ask }: SurfaceProps) {
  return (
    <main>
      <h1>Probe</h1>
      <button
        type="button"
        onClick={() =>
          ask(
            { scope: { kind: "roots", roots: ["DEMO-7"] }, window: selection.window },
            "What happened on DEMO-7?"
          )
        }
      >
        Ask about DEMO-7
      </button>
    </main>
  );
}

const probe: SurfaceDescriptor = { path: "/probe", label: "Probe", order: 1, Component: Probe };
// The probe page with the Overview's own redirect rule.
const redirecting: SurfaceDescriptor = {
  ...probe,
  path: "/redirecting",
  label: "Redirecting",
  order: 2,
  redirect: overview.redirect,
};
const views = [probe, redirecting, experiment, changeEffect];
mock.module("./routes", () => ({
  surfaces: views,
  resolveSurface: (path: string) =>
    views.find((view) => view.path === path) ?? (path === "/" ? probe : undefined),
}));
// The shell loads after the page registry is replaced.
const { App } = await import("./app");

const fetchSpy = spyOn(globalThis, "fetch");
const startAddress = `${location.pathname}${location.search}`;
afterEach(() => {
  fetchSpy.mockClear();
  history.replaceState(null, "", startAddress);
});

const experimentAddress =
  "/probe?experiment=exp-alpha&experiment=exp-beta&from=2025-01-01T00:00:00.000Z&to=2025-01-02T00:00:00.000Z";

function renderShell() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={client}>
      <App />
    </QueryClientProvider>
  );
  return within(document.body);
}

function drawerSelection() {
  const drawer = within(within(document.body).getByRole("dialog", { name: "Ask Activity" }));
  return drawer.getByText("Scope").nextElementSibling?.textContent;
}

// Fails if the header button does not open the drawer on the page's selection.
test("the header Ask button opens the drawer on the page selection", async () => {
  const page = renderShell();
  const button = page.getByRole("button", { name: "Ask" });
  expect(button.getAttribute("aria-keyshortcuts")).toBe("Control+K Meta+K");
  expect(page.queryByRole("dialog")).toBeNull();
  fireEvent.click(button);
  await page.findByRole("dialog", { name: "Ask Activity" });
  expect(drawerSelection()).toBe("DEMO-3 + DEMO-11");
  expect(fetchSpy).not.toHaveBeenCalled();
});

// Fails if Ctrl+K or Cmd+K does not open the same drawer, or lets the browser act on the key.
test.each([
  { name: "Ctrl+K", key: { ctrlKey: true } },
  { name: "Cmd+K", key: { metaKey: true } },
])("$name opens the drawer on the page selection", async ({ key }) => {
  const page = renderShell();
  expect(fireEvent.keyDown(document.body, { key: "k", ...key })).toBe(false);
  await page.findByRole("dialog", { name: "Ask Activity" });
  expect(drawerSelection()).toBe("DEMO-3 + DEMO-11");
});

// Fails if a plain K press opens the drawer while the person types.
test("K without Ctrl or Cmd does not open the drawer", () => {
  const page = renderShell();
  expect(fireEvent.keyDown(document.body, { key: "k" })).toBe(true);
  expect(page.queryByRole("dialog")).toBeNull();
});

// Fails if a page's ask call does not reach the drawer with its selection and draft question.
test("a page's ask call opens the drawer with the page's selection and question", async () => {
  const page = renderShell();
  fireEvent.click(page.getByRole("button", { name: "Ask about DEMO-7" }));
  await page.findByRole("dialog", { name: "Ask Activity" });
  expect(drawerSelection()).toBe("DEMO-7");
  await page.findByDisplayValue("What happened on DEMO-7?");
  expect(fetchSpy).not.toHaveBeenCalled();
});

// Fails if Ctrl+K in an open drawer moves it from the page's request to the URL selection.
test("Ctrl+K in an open drawer keeps the drawer on its request", async () => {
  const page = renderShell();
  fireEvent.click(page.getByRole("button", { name: "Ask about DEMO-7" }));
  const composer = await page.findByDisplayValue("What happened on DEMO-7?");
  expect(fireEvent.keyDown(composer, { key: "k", ctrlKey: true })).toBe(false);
  expect(drawerSelection()).toBe("DEMO-7");
});

// Fails if the shell ignores the drawer's close request, or if focus does not return to the button.
test("closing the drawer returns focus to the header Ask button", async () => {
  const page = renderShell();
  const button = page.getByRole("button", { name: "Ask" });
  button.focus();
  fireEvent.click(button);
  const drawer = await page.findByRole("dialog", { name: "Ask Activity" });
  fireEvent.click(within(drawer).getByRole("button", { name: "Close" }));
  await waitFor(() => expect(page.queryByRole("dialog")).toBeNull());
  expect(document.activeElement).toBe(button);
});

// Fails if the header Ask button refuses the experiment selection.
test("the header Ask button opens the drawer on the experiment selection", async () => {
  history.replaceState(null, "", experimentAddress);
  const page = renderShell();
  const button = page.getByRole("button", { name: "Ask" });
  fireEvent.click(button);
  await page.findByRole("dialog", { name: "Ask Activity" });
  expect(drawerSelection()).toBe("Experiments: exp-alpha + exp-beta");
});

// Fails if Ctrl+K leaves an experiment selection without the Ask drawer.
test("Ctrl+K opens the drawer on the experiment selection", async () => {
  history.replaceState(null, "", experimentAddress);
  const page = renderShell();
  expect(fireEvent.keyDown(document.body, { key: "k", ctrlKey: true })).toBe(false);
  await page.findByRole("dialog", { name: "Ask Activity" });
  expect(drawerSelection()).toBe("Experiments: exp-alpha + exp-beta");
});

test("the shared scope control shows the selected kind and keeps exact custom bounds visible", async () => {
  const from = "2025-02-01T16:22:18.123Z";
  const to = "2025-02-03T03:51:29.678Z";
  history.replaceState(null, "", `/probe?root=ORIOLE-17&from=${from}&to=${to}`);
  const page = renderShell();
  const trigger = page.getByRole("button", { name: /change scope.*ORIOLE-17/i });
  const rootLabel = trigger.textContent;
  expect(rootLabel).toContain("ORIOLE-17");
  expect([...document.querySelectorAll("header time")].map((time) => time.textContent)).toEqual([
    expect.stringMatching(/2025-02-01.*16:22:18\.123/),
    expect.stringMatching(/2025-02-03.*03:51:29\.678/),
  ]);
  fireEvent.click(trigger);
  fireEvent.change(await page.findByRole("combobox", { name: "Scope type" }), {
    target: { value: "project" },
  });
  const input = page.getByRole("textbox", { name: "Project key" });
  const apply = page.getByRole("button", { name: "Apply scope" });
  fireEvent.change(input, { target: { value: "oriole/17" } });
  fireEvent.click(apply);
  expect(await page.findByRole("alert")).toBeDefined();
  expect(new URLSearchParams(location.search).get("root")).toBe("ORIOLE-17");
  fireEvent.change(input, { target: { value: "oriole-17" } });
  fireEvent.click(apply);
  expect(Object.fromEntries(new URLSearchParams(location.search))).toEqual({
    project: "ORIOLE-17",
    from,
    to,
  });
  const project = page.getByRole("button", { name: /change scope.*ORIOLE-17/i });
  expect(project.textContent).toContain("ORIOLE-17");
  expect(project.textContent).not.toBe(rootLabel);
});

test("clearing a narrowed scope from its menu keeps the selected window", async () => {
  history.replaceState(null, "", "/probe?root=ORIOLE-17&related=ORIOLE-39&hours=168");
  const page = renderShell();
  expect(page.queryByRole("button", { name: /reset to all projects/i })).toBeNull();
  fireEvent.click(page.getByRole("button", { name: /change scope.*ORIOLE-17/i }));
  fireEvent.click(await page.findByRole("button", { name: /reset to all projects/i }));
  expect(Object.fromEntries(new URLSearchParams(location.search))).toEqual({
    scope: "all",
    hours: "168",
  });
  expect(page.queryByRole("button", { name: /reset to all projects/i })).toBeNull();
});

test("the shared scope and window follow page links, Back, and header Ask", async () => {
  history.replaceState(null, "", "/probe?project=ORIOLE-17&hours=168");
  fetchSpy.mockResolvedValueOnce(Response.json(experimentList));
  const page = renderShell();
  const [views] = page.getAllByRole("navigation", { name: "Activity views" });
  if (!views) throw new Error("The shell has no Activity views navigation.");
  const nav = within(views);
  fireEvent.click(nav.getByRole("link", { name: "Experiment" }), { button: 0 });
  expect(location.pathname).toBe("/experiment");
  expect(Object.fromEntries(new URLSearchParams(location.search))).toEqual({
    project: "ORIOLE-17",
    hours: "168",
  });
  fireEvent.click(page.getByRole("button", { name: /switch to all projects/i }));
  expect(location.pathname).toBe("/experiment");
  expect(Object.fromEntries(new URLSearchParams(location.search))).toEqual({
    scope: "all",
    hours: "168",
  });
  await page.findByRole("button", { name: "wren-one" });
  await act(async () => history.back());
  await waitFor(() => {
    expect(location.pathname).toBe("/experiment");
    expect(Object.fromEntries(new URLSearchParams(location.search))).toEqual({
      project: "ORIOLE-17",
      hours: "168",
    });
    expect(page.getByRole("button", { name: /switch to all projects/i })).toBeDefined();
  });
  fireEvent.click(page.getByRole("button", { name: "Ask" }));
  const drawer = within(await page.findByRole("dialog", { name: "Ask Activity" }));
  const question = "Which sessions ran in this project?";
  fetchSpy.mockResolvedValueOnce(
    Response.json(
      { error: { code: "fixture_complete", message: "Fixture complete." } },
      { status: 400 }
    )
  );
  fireEvent.change(drawer.getByRole("textbox"), { target: { value: question } });
  fireEvent.click(drawer.getByRole("button", { name: "Ask" }));
  await waitFor(() => {
    const ask = fetchSpy.mock.calls.find(([, init]) => init?.method === "POST");
    expect(ask).toBeDefined();
    const url = new URL(String(ask?.[0]), location.href);
    expect(Object.fromEntries(url.searchParams)).toEqual({ project: "ORIOLE-17", hours: "168" });
    expect(JSON.parse(String(ask?.[1]?.body))).toMatchObject({ question });
  });
});

test.each(["root=ORIOLE-17&related=ORIOLE-39", "project=ORIOLE-17", "experiment=wren-one"])(
  "Change effect asks before running a repository comparison from %s",
  async (scope) => {
    history.replaceState(null, "", `/change-effect?${scope}&hours=168&case=check-speed`);
    const calls: { path: string; method: string; body: unknown }[] = [];
    await fetchSpy.withImplementation(
      Object.assign(
        async (input: string | URL | Request, init?: RequestInit) => {
          const path = new URL(String(input), "http://activity.test").pathname;
          calls.push({
            path,
            method: init?.method ?? "GET",
            body: typeof init?.body === "string" ? JSON.parse(init.body) : null,
          });
          return path === "/api/change-effect/cases"
            ? Response.json({ rows: [{ id: "check-speed", label: "Faster checks" }] })
            : Response.json({ error: { message: "Fixture comparison ended." } }, { status: 400 });
        },
        { preconnect: fetch.preconnect }
      ),
      async () => {
        const page = renderShell();
        await act(async () => {});
        expect(calls).toEqual([]);
        fireEvent.click(page.getByRole("button", { name: /switch to all projects/i }));
        expect(location.pathname).toBe("/change-effect");
        expect(Object.fromEntries(new URLSearchParams(location.search))).toEqual({
          scope: "all",
          hours: "168",
          case: "check-speed",
        });
        expect(await page.findByRole("button", { name: /run case.*faster checks/i })).toBeDefined();
        await waitFor(() =>
          expect(calls).toContainEqual({
            path: "/api/change-effect",
            method: "POST",
            body: { case: "check-speed" },
          })
        );
      }
    );
  }
);

test("widening Change effect keeps a linked pull request and its custom dates", async () => {
  const link = {
    repository: "sample-labs/river",
    changeKind: "merge",
    number: "37",
    changeAt: "2025-03-03T18:00:00.000Z",
    destination: "refs/heads/main",
    from: "2025-02-27T13:14:15.000Z",
    to: "2025-03-09T04:03:02.123Z",
  };
  history.replaceState(
    null,
    "",
    `/change-effect?${new URLSearchParams({ root: "ORIOLE-17", ...link })}`
  );
  await fetchSpy.withImplementation(
    Object.assign(() => Promise.resolve(Response.json({ rows: [] })), {
      preconnect: fetch.preconnect,
    }),
    async () => {
      const page = renderShell();
      await act(async () => {});
      expect(fetchSpy).not.toHaveBeenCalled();
      fireEvent.click(page.getByRole("button", { name: /switch to all projects/i }));
      expect(Object.fromEntries(new URLSearchParams(location.search))).toEqual({
        scope: "all",
        ...link,
      });
      await waitFor(() => {
        const requests = fetchSpy.mock.calls.map(([input]) => {
          const url = new URL(String(input), location.href);
          return [url.pathname, Object.fromEntries(url.searchParams)];
        });
        expect(requests).toContainEqual([
          "/api/change-effect/merge",
          { repository: link.repository, number: link.number },
        ]);
      });
    }
  );
});

const listWindow = { from: "2025-02-02T01:00:00.123Z", to: "2025-02-02T02:00:00.456Z" };
const experimentList: ExperimentList = {
  items: [{ label: "Wren", experiment: "wren-one", sessions: 4, sessions_unknown: null }],
  total: 1,
  limit: 50,
  offset: 0,
  window: listWindow,
  total_unknown: null,
  sessions_partial: null,
};

test.each([
  { scope: "project=ORIOLE-17", search: "hours=24", period: "24 hours" },
  { scope: "root=ORIOLE-17&related=ORIOLE-39", search: "hours=168", period: "7 days" },
  {
    scope: "root=ORIOLE-17",
    search: "from=2025-02-02T00:00:00.789Z&to=2025-02-02T03:00:00.321Z",
    period: "custom dates",
  },
])(
  "the shared scope changes explicitly when browsing and selecting experiments over $period",
  async ({ scope, search }) => {
    const window = Object.fromEntries(new URLSearchParams(search));
    history.replaceState(null, "", `/experiment?${scope}&${search}`);
    await fetchSpy.withImplementation(
      Object.assign(
        async (input: string | URL | Request) => {
          const url = new URL(String(input), location.href);
          if (url.pathname.endsWith("/list")) return Response.json(experimentList);
          return Response.json(experimentFixture());
        },
        { preconnect: globalThis.fetch.preconnect }
      ),
      async () => {
        const page = renderShell();
        expect(fetchSpy.mock.calls).toHaveLength(0);
        expect(page.queryByRole("button", { name: "wren-one" })).toBeNull();
        fireEvent.click(page.getByRole("button", { name: /switch to all projects/i }));
        expect(Object.fromEntries(new URLSearchParams(location.search))).toEqual({
          scope: "all",
          ...window,
        });
        fireEvent.click(await page.findByRole("button", { name: "wren-one" }));
        await page.findByRole("region", { name: "Summary" });
        expect(Object.fromEntries(new URLSearchParams(location.search))).toEqual({
          experiment: "wren-one",
          ...window,
        });
        expect(
          fetchSpy.mock.calls.map(([input]) => {
            const url = new URL(String(input), location.href);
            url.searchParams.delete("limit");
            url.searchParams.delete("offset");
            return [url.pathname, Object.fromEntries(url.searchParams)];
          })
        ).toEqual([
          ["/api/experiment/list", { scope: "all", ...window }],
          ["/api/experiment", { experiment: "wren-one", ...window }],
        ]);
      }
    );
  }
);

test("the Experiment role link keeps the shell's scope and rolling window in Timeline", async () => {
  history.replaceState(null, "", "/experiment?experiment=wren-one&hours=168");
  fetchSpy.mockResolvedValueOnce(Response.json(experimentFixture()));
  const page = renderShell();
  await page.findByRole("region", { name: "Summary" });
  fireEvent.click(page.getByRole("button", { name: "prover" }));
  const link = page.getByRole<HTMLAnchorElement>("link", { name: /experiment.*timeline/i });
  const target = new URL(link.href);
  expect(target.pathname).toBe("/timeline");
  expect([...target.searchParams].sort()).toEqual([
    ["experiment", "wren-one"],
    ["hours", "168"],
  ]);
});

// Fails if a view's redirect does not take an experiments selection to the Experiment page with
// the same selection, or if the redirecting view still renders.
test("an experiments selection on the Overview opens the Experiment page with the same selection", async () => {
  const search = "?experiment=wren-one&from=2025-01-01T00:00:00.000Z&to=2025-01-02T00:00:00.000Z";
  history.replaceState(null, "", `/redirecting${search}`);
  fetchSpy.mockResolvedValue(Response.json(experimentFixture()));
  const page = renderShell();
  await page.findByRole("region", { name: "Summary" });
  expect(location.pathname).toBe("/experiment");
  expect([...new URLSearchParams(location.search)].sort()).toEqual([
    ["experiment", "wren-one"],
    ["from", "2025-01-01T00:00:00.000Z"],
    ["to", "2025-01-02T00:00:00.000Z"],
  ]);
  expect(page.queryByRole("heading", { name: "Probe" })).toBeNull();
  fetchSpy.mockReset();
});

// Fails if the redirect also moves an issue selection off the page.
test("an issue selection stays on the view that redirects only experiments", async () => {
  history.replaceState(
    null,
    "",
    "/redirecting?root=DEMO-3&from=2025-01-01T00:00:00.000Z&to=2025-01-02T00:00:00.000Z"
  );
  const page = renderShell();
  await page.findByRole("heading", { name: "Probe" });
  expect(location.pathname).toBe("/redirecting");
});

const revisionNotice = "The app was updated. Reload the page.";
const revisionHeader = "Activity-Revision";

// Fails if the shell misses a new revision or a schema rejection from a tagged Activity or Ask response.
test.each([
  { response: "a different revision", next: "build-b", invalid: false, ask: false, reload: true },
  {
    response: "a different revision on Ask start",
    next: "build-b",
    invalid: false,
    ask: true,
    reload: true,
  },
  {
    response: "an invalid tagged surface response",
    next: "build-a",
    invalid: true,
    ask: false,
    reload: true,
  },
  {
    response: "an invalid tagged Ask response",
    next: "build-a",
    invalid: true,
    ask: true,
    reload: true,
  },
  {
    response: "a valid response from the same revision",
    next: "build-a",
    invalid: false,
    ask: false,
    reload: false,
  },
  {
    response: "an invalid headerless response",
    next: null,
    invalid: true,
    ask: false,
    reload: false,
  },
])("the shell checks $response", async ({ next, invalid, ask, reload }) => {
  const page = renderShell();
  const selection = selectionFrom(new URLSearchParams(location.search));
  const snapshot = {
    receipt: {
      scope: selection.scope,
      window: { from: "2025-01-01T00:00:00.000Z", to: "2025-01-02T00:00:00.000Z" },
      label: "Demo",
      generation: "fixture",
      publishedAt: "2025-01-02T00:00:00.000Z",
      refreshError: null,
      coverage: [
        { source: "read model", host: null, through: null, state: "unknown", detail: null },
      ],
    },
  };
  fetchSpy.mockResolvedValueOnce(
    Response.json(snapshot, { headers: { [revisionHeader]: "build-a" } })
  );
  const body = invalid
    ? { unexpected: true }
    : ask
      ? { id: "0194224e-0000-7000-8000-000000000001", status: "planning", elapsedMs: 0 }
      : snapshot;
  fetchSpy.mockResolvedValueOnce(
    Response.json(body, {
      headers: next === null ? undefined : { [revisionHeader]: next },
    })
  );
  const read = () =>
    readActivity(
      "/api/probe",
      z.strictObject({ receipt: receiptSchema }),
      selection,
      new AbortController().signal
    );
  await act(async () => {
    await read();
  });
  expect(page.queryByText(revisionNotice)).toBeNull();
  await act(async () => {
    const request = ask ? startAsk(selection, { question: "How many sessions ran?" }) : read();
    if (invalid) await expect(request).rejects.toThrow(/invalid/i);
    else await request;
  });
  expect(page.queryAllByText(revisionNotice).length).toBe(reload ? 1 : 0);
  if (reload) {
    const reloadPage = spyOn(location, "reload").mockImplementation(() => undefined);
    try {
      fireEvent.click(page.getByRole("button", { name: "Reload" }));
      expect(reloadPage).toHaveBeenCalledTimes(1);
    } finally {
      reloadPage.mockRestore();
    }
  }
});

// Fails if a proxy error or an unreadable body raises a reload notice or prevents checking progress again.
test.each([
  {
    problem: "a proxy HTML 502",
    status: 502,
    body: "<html><h1>Bad Gateway</h1></html>",
    tagged: false,
  },
  { problem: "an empty 504", status: 504, body: null, tagged: false },
  { problem: "a cut-off JSON body", status: 200, body: '{"status":', tagged: false },
  { problem: "a tagged cut-off JSON body", status: 200, body: '{"status":', tagged: true },
])("Ask keeps its retry after $problem", async ({ status, body, tagged }) => {
  const id = "0194224e-0000-7000-8000-000000000001";
  const headers = { [revisionHeader]: "build-a" };
  fetchSpy.mockResolvedValueOnce(
    Response.json({ id, status: "planning", elapsedMs: 0 }, { headers })
  );
  fetchSpy.mockResolvedValueOnce(
    new Response(body, { status, headers: tagged ? headers : undefined })
  );
  const retryStarted = Promise.withResolvers<void>();
  const retryResponse = Promise.withResolvers<Response>();
  fetchSpy.mockImplementationOnce(
    Object.assign(
      () => {
        retryStarted.resolve();
        return retryResponse.promise;
      },
      { preconnect: fetch.preconnect }
    )
  );
  const page = renderShell();
  fireEvent.click(page.getByRole("button", { name: "Ask" }));
  const drawer = within(await page.findByRole("dialog", { name: "Ask Activity" }));
  fireEvent.change(drawer.getByRole("textbox"), {
    target: { value: "How many issues are there?" },
  });
  fireEvent.click(drawer.getByRole("button", { name: "Ask" }));
  const outcome = await getConfig().asyncWrapper(() =>
    until(
      "the poll error to render",
      () => page.queryByText(revisionNotice) ?? page.queryAllByText("Progress unavailable.")[0]
    )
  );
  expect(outcome.textContent).toContain("Progress unavailable.");
  expect(page.queryByText(revisionNotice)).toBeNull();
  fireEvent.click(drawer.getByRole("button", { name: "Check progress" }));
  await retryStarted.promise;
  // The cancelled status can render before React flushes the poll's effect cleanup.
  await act(async () => {
    retryResponse.resolve(Response.json({ id, status: "cancelled", elapsedMs: 600 }, { headers }));
  });
  expect(drawer.getByRole("status").textContent).toBe("Question cancelled.");
  expect(fetchSpy).toHaveBeenCalledTimes(3);
  expect(page.queryByText(revisionNotice)).toBeNull();
});
