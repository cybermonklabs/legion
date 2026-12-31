import { afterAll, afterEach, beforeAll, expect, spyOn, test } from "bun:test";
import { join } from "node:path";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { type QueryClient, QueryClientProvider } from "@tanstack/react-query";
import type { ReactNode } from "react";
import {
  caller,
  type HoldService,
  heldText,
  holdService,
  sharedTitle,
} from "../../server/access-hold.fixture";
import {
  holdIssueTimelineVisibility,
  restoreIssueTimelineVisibility,
} from "../../server/model/issue-timeline";
import { fixtureQuery } from "../../server/surfaces/overview/claims-fixture";
import type { AskJob } from "../../shared/ask";
import {
  accessMessage,
  type Selection,
  withheldSessionsText,
  withheldTitleText,
} from "../../shared/contract";
import { registerDom } from "../test/dom";
import { activityQueryClient } from "./query-client";
import type { SurfaceDescriptor } from "./surface";

// The service answers with Bun's own Request, which the DOM registration below replaces.
const ServiceRequest = Request;
// Bun's own fetch, which afterAll puts back. The DOM's fetch would outlive the DOM: the registration's
// own afterAll, which runs first, closes the window, and later test files would get its fetch.
const realFetch = globalThis.fetch;
const { fireEvent, render, waitFor, within } = await registerDom("http://activity.test/");
// React DOM checks for a document when it loads, so the pages load after the registration.
const overview: SurfaceDescriptor = (await import("./surfaces/overview/index")).default;
const timelineModule = await import("./surfaces/timeline/index");
const pulls: SurfaceDescriptor = (await import("./surfaces/pulls/index")).default;
const experiment: SurfaceDescriptor = (await import("./surfaces/experiment/index")).default;
const timeline: SurfaceDescriptor = timelineModule.default;
const { AskDrawer } = await import("./surfaces/ask/drawer");

const memory = memoryRoot({ need: 64 * 1024 * 1024 });
const modelDirectory = temporaryDirectory("activity-held-pages", { root: memory });
let service: HoldService;
/** Answers to Ask requests that a test gives in place of the service, or undefined. */
let askAnswer: ((path: string, method: string) => Response | undefined) | undefined;
/** Each path and query that a page read from the service. */
const requested: string[] = [];
beforeAll(async () => {
  service = await holdService(join(modelDirectory, "model.sqlite"));
  globalThis.fetch = (async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = new URL(input instanceof Request ? input.url : String(input), location.href);
    const method = init?.method ?? "GET";
    const standIn = askAnswer?.(url.pathname, method);
    if (standIn) return standIn;
    requested.push(`${url.pathname}${url.search}`);
    const headers = new Headers(init?.headers);
    headers.set("Tailscale-User-Login", caller);
    return service.handle(new ServiceRequest(url, { method, headers, body: init?.body }));
  }) as typeof fetch;
});
// The chart needs a canvas, which the test DOM lacks; the page shows a note in its place.
const chart = spyOn(timelineModule.minimapChunk, "load").mockImplementation(() =>
  Promise.reject(new Error("No chart in this test."))
);
afterAll(() => {
  chart.mockRestore();
  globalThis.fetch = realFetch;
  service.close();
});
afterEach(() => {
  askAnswer = undefined;
  restoreIssueTimelineVisibility(service.db, ["DEMO"]);
});

const window = { from: fixtureQuery.from, to: fixtureQuery.to };
const tree: Selection = { scope: { kind: "roots", roots: ["DEMO-1"] }, window };

function pageTree(
  client: QueryClient,
  page: SurfaceDescriptor,
  selection: Selection,
  drawer?: ReactNode
) {
  return (
    <QueryClientProvider client={client}>
      <div data-page="">
        <page.Component
          selection={selection}
          queryParameters={new URLSearchParams()}
          setQueryParameters={() => undefined}
          setSelection={() => undefined}
          onWindowRead={() => undefined}
          ask={() => undefined}
        />
      </div>
      {drawer}
    </QueryClientProvider>
  );
}

function show(client: QueryClient, page: SurfaceDescriptor, selection: Selection) {
  return render(pageTree(client, page, selection));
}

/** The held project's text on the page, and the page's own sample row if it is still shown. */
const shownHeldText = (rows = "") =>
  [...heldText, rows].filter((part) => part && document.body.textContent?.includes(part));
const hold = () => holdIssueTimelineVisibility(service.db, service.generation(), ["DEMO"]);

async function untilRows(expected: string) {
  await waitFor(() => expect(shownHeldText(expected)).toContain(expected), { timeout: 4_000 });
}

/**
 * Waits until no read is under way and the page shows a refusal or a held-project row, and
 * returns which of them it shows.
 */
async function settled(client: QueryClient, rows: string, root: Element = document.body) {
  const state = () => ({
    refused: root.textContent?.includes(accessMessage) ?? false,
    shown: [...heldText, rows].filter((part) => part && root.textContent?.includes(part)),
  });
  await waitFor(
    () => {
      expect(client.isFetching()).toBe(0);
      expect(document.querySelector("[aria-busy='true']")).toBeNull();
      const { refused, shown } = state();
      expect(refused || shown.length > 0).toBe(true);
    },
    { timeout: 4_000 }
  );
  return state();
}

type Page = {
  name: string;
  page: SurfaceDescriptor;
  selection: Selection;
  /** Text of a held-project row that the page shows before the hold. */
  rows: string;
  /** Held-project text that named cards of the page show before the hold. */
  cards?: Record<string, string>;
  /** The first key part of each read the page sends again, one per test. */
  reads: string[];
  /** A page with a read of the held project that the reader opens in between. */
  other: SurfaceDescriptor;
};

const pages: Page[] = [
  {
    name: "Overview",
    page: overview,
    selection: tree,
    rows: "A normal comment",
    cards: { "Open work": "Example DEMO-", "Changes since the checkpoint": "A normal comment" },
    // The Overview read carries the Work card's rows; the Check-in read carries the Check-in cards'.
    reads: ["overview", "overview-checkin-first"],
    other: timeline,
  },
  {
    name: "Timeline",
    page: timeline,
    selection: tree,
    rows: "DEMO-",
    reads: ["/api/timeline"],
    other: overview,
  },
  {
    name: "Pulls",
    page: pulls,
    selection: tree,
    rows: "DEMO-",
    reads: ["/api/pulls"],
    other: overview,
  },
  {
    name: "Experiment",
    page: experiment,
    selection: { scope: { kind: "experiments", ids: ["exp-held"] }, window },
    // The experiment's one session links to DEMO-2; the page shows it in the worker role's row.
    rows: "worker",
    reads: ["experiment"],
    other: overview,
  },
];

async function showRows(client: QueryClient, { page, selection, rows, cards = {} }: Page) {
  const view = show(client, page, selection);
  await untilRows(rows);
  for (const [label, text] of Object.entries(cards))
    expect(document.querySelector(`section[aria-label="${label}"]`)?.textContent).toContain(text);
  return view;
}

// Fails if a read the page sends again under a hold leaves any earlier row on the page.
for (const shown of pages)
  for (const read of shown.reads)
    test(`${shown.name}: a ${read} read refused under a recorded hold leaves no earlier row of the held project on the page`, async () => {
      const client = activityQueryClient();
      await showRows(client, shown);
      hold();
      await client.refetchQueries({ predicate: ({ queryKey }) => queryKey[0] === read });
      expect(await settled(client, shown.rows)).toEqual({ refused: true, shown: [] });
    });

// Fails if a Check-in page refused under a hold leaves the rows of the first page, or the page's
// other cards, on screen.
test("Overview: a further Check-in page refused under a recorded hold leaves no earlier row of the held project on the page", async () => {
  const client = activityQueryClient();
  const [overviewPage] = pages;
  if (!overviewPage) throw new Error("The Overview page is missing.");
  await showRows(client, overviewPage);
  const changes = document.querySelector('section[aria-label="Changes since the checkpoint"]');
  const more = [...(changes?.querySelectorAll("button") ?? [])].find(
    (button) => button.textContent === "Show more"
  );
  if (!more) throw new Error("The Check-in changes have no further page.");
  hold();
  fireEvent.click(more);
  expect(await settled(client, overviewPage.rows)).toEqual({ refused: true, shown: [] });
});

// Fails if the answers the page saved before a refusal on another page are shown again.
for (const shown of pages)
  test(`${shown.name}: after a refusal on another page, coming back shows no saved row of the held project`, async () => {
    const { page, selection, rows, other } = shown;
    const client = activityQueryClient();
    (await showRows(client, shown)).unmount();
    hold();
    const between = show(client, other, tree);
    expect(await settled(client, "")).toEqual({ refused: true, shown: [] });
    between.unmount();
    show(client, page, selection);
    expect(await settled(client, rows)).toEqual({ refused: true, shown: [] });
  });

// Fails if the Overview of a project that no hold covers still names a held project's issue as a
// prerequisite after the hold, or leaves it out without saying that it is withheld and why.
test("Overview: another project's open work shows a held project's prerequisite as withheld, with the reason", async () => {
  const client = activityQueryClient();
  show(client, overview, { scope: { kind: "project", project: "OTHER" }, window });
  const work = () => document.querySelector('section[aria-label="Open work"]')?.textContent ?? "";
  const withheld = "1 prerequisite is withheld because access to a project was withdrawn.";
  await waitFor(() => expect(work()).toContain("DEMO-6"), { timeout: 4_000 });
  expect(work()).not.toContain(withheld);
  hold();
  await client.refetchQueries({ predicate: ({ queryKey }) => queryKey[0] === "overview" });
  await waitFor(() => expect(work()).toContain(withheld), { timeout: 4_000 });
  expect({
    named: document.body.textContent?.includes("DEMO-6"),
    refused: document.body.textContent?.includes(accessMessage),
    // Once in OTHER-2's row, once at the end of the chain.
    withheld: document.querySelectorAll("[data-withheld-prerequisites]").length,
    rows: [...document.querySelectorAll("[data-work-issue]")].map((row) =>
      row.getAttribute("data-work-issue")
    ),
  }).toEqual({ named: false, refused: false, withheld: 2, rows: ["OTHER-1", "OTHER-2"] });
});

// Fails if the Overview of an experiment counts a withheld session without saying that it is
// withheld and why. While a hold is recorded, the session of exp-free also links to an issue of no
// known project.
test("Overview: an experiment's session count says how many of its sessions are withheld", async () => {
  const ghost = "issue_key = 'GHOST-9' AND session_id = 'free-run'";
  const client = activityQueryClient();
  show(client, overview, { scope: { kind: "experiments", ids: ["exp-free"] }, window });
  const intro = () => document.querySelector(".overview-intro")?.textContent ?? "";
  await waitFor(() => expect(intro()).toContain("1 session in the selected experiments,"), {
    timeout: 4_000,
  });
  expect(intro()).not.toContain(withheldSessionsText(1));
  service.db.run(
    `INSERT INTO memberships (issue_key, host, session_id, title, role, started_at, ended_at, evidence)
     SELECT 'GHOST-9', host, session_id, title, role, started_at, ended_at, evidence
     FROM memberships WHERE session_id = 'free-run'`
  );
  try {
    hold();
    await client.refetchQueries({ predicate: ({ queryKey }) => queryKey[0] === "overview" });
    await waitFor(() => expect(intro()).toContain(withheldSessionsText(1)), { timeout: 4_000 });
    expect({
      refused: document.body.textContent?.includes(accessMessage),
      sessions: document.querySelector("[data-overview-ready]")?.getAttribute("data-session-count"),
      counts: document.querySelectorAll("[data-withheld-sessions]").length,
    }).toEqual({ refused: false, sessions: "1", counts: 1 });
  } finally {
    service.db.run(`DELETE FROM memberships WHERE ${ghost}`);
  }
});

// Fails if the Timeline of another project names a session that links to a held project, reads
// its transcript or Skills, or shows a count that includes it without saying that it is withheld
// and why.
test("Timeline: another project's page withholds a shared session's title and transcript, and its counts say so", async () => {
  const client = activityQueryClient();
  const view = show(client, timeline, { scope: { kind: "project", project: "OTHER" }, window });
  const page = within(view.container);
  fireEvent.click(await page.findByRole("button", { name: "Expand OTHER-1" }));
  fireEvent.click(await page.findByRole("button", { name: "Expand Reviewer for OTHER-1" }));
  await page.findByText(sharedTitle);
  const marks = () => ({
    titles: [...document.querySelectorAll("[data-withheld-title]")].map((node) => node.textContent),
    counts: [...document.querySelectorAll("[data-withheld-sessions]")].map((node) =>
      node.textContent?.includes(withheldSessionsText(1))
    ),
  });
  expect(marks()).toEqual({ titles: [], counts: [] });
  hold();
  await client.refetchQueries();
  await waitFor(() => expect(document.body.textContent).not.toContain(sharedTitle), {
    timeout: 4_000,
  });
  // The OTHER-1 row, the Reviewer row and the scope's totals each count the shared session.
  expect(marks()).toEqual({ titles: [withheldTitleText], counts: [true, true, true] });
  requested.length = 0;
  fireEvent.click(page.getByRole("button", { name: "Inspect Session …ed-run" }));
  const inspector = within(document.body);
  fireEvent.click(await inspector.findByRole("tab", { name: "Transcript" }));
  await inspector.findByText(/This session's title and transcript are withheld/);
  fireEvent.click(inspector.getByRole("tab", { name: "Skills" }));
  await waitFor(() =>
    expect(document.querySelectorAll("[data-withheld-transcript]").length).toBeGreaterThan(0)
  );
  expect({
    refused: document.body.textContent?.includes(accessMessage),
    named: document.body.textContent?.includes(sharedTitle),
    reads: requested.filter((path) => path.includes("session=shared-run")),
  }).toEqual({ refused: false, named: false, reads: [] });
});

// Fails if a transcript or Skills read refused because a hold landed after the session list was
// read shows a retry, or refuses the rest of the page, in place of the withheld note.
test("Timeline: a transcript refused after the list was read says that it is withheld and keeps the page", async () => {
  const client = activityQueryClient();
  const view = show(client, timeline, { scope: { kind: "project", project: "OTHER" }, window });
  const page = within(view.container);
  fireEvent.click(await page.findByRole("button", { name: "Expand OTHER-1" }));
  fireEvent.click(await page.findByRole("button", { name: "Expand Reviewer for OTHER-1" }));
  await page.findByText(sharedTitle);
  hold();
  fireEvent.click(page.getByRole("button", { name: `Inspect ${sharedTitle}` }));
  const inspector = within(document.body);
  fireEvent.click(await inspector.findByRole("tab", { name: "Transcript" }));
  const note =
    "This session's title and transcript are withheld because access to a project was withdrawn.";
  await inspector.findByText(note);
  // A refusal of this one session is final: the tab offers no retry.
  expect(inspector.queryAllByRole("button", { name: "Retry" }).length).toBe(0);
  fireEvent.click(inspector.getByRole("tab", { name: "Skills" }));
  // The Skills tab shows the same note once its own read is refused.
  const skillsRead = () =>
    requested.some(
      (path) => path.startsWith("/api/timeline/skills?") && path.includes("shared-run")
    );
  await waitFor(
    () => expect([skillsRead(), inspector.getAllByText(note).length]).toEqual([true, 1]),
    {
      timeout: 4_000,
    }
  );
  expect({
    retry: inspector.queryAllByRole("button", { name: "Retry" }).length,
    refused: document.body.textContent?.includes(accessMessage),
    rows: view.container.textContent?.includes("OTHER-1"),
  }).toEqual({ retry: 0, refused: false, rows: true });
});

// Fails if the experiment list counts a session linked to a held project without saying that it is
// withheld and why.
test("Experiment: the experiment list says how many of an experiment's sessions are withheld", async () => {
  const client = activityQueryClient();
  const view = show(client, experiment, { scope: { kind: "project", project: "OTHER" }, window });
  const item = async () =>
    (await within(view.container).findByRole("button", { name: "exp-held" })).parentElement
      ?.textContent ?? "";
  expect(await item()).not.toContain(withheldSessionsText(1));
  hold();
  await client.refetchQueries();
  // The count and the withheld sentence are two statements, so a joiner stands between them.
  await waitFor(
    async () => expect(await item()).toContain(`1 session · ${withheldSessionsText(1)}`),
    { timeout: 4_000 }
  );
});

const job = { id: "0194224e-0000-7000-8000-0000000000a1", elapsedMs: 900 };
const saved: AskJob = {
  ...job,
  status: "complete",
  answer: {
    kind: "verified",
    text: "Saved count of the held tree.",
    receipt: {
      scope: tree.scope,
      window,
      label: "DEMO-1",
      generation: "generation-1",
      publishedAt: window.to,
      coverage: [
        { source: "read model", host: null, through: null, state: "unknown", detail: null },
      ],
      refreshError: null,
    },
    focus: null,
    queries: [],
    links: [],
  },
};

/**
 * How the Ask request refused in each test is answered: by the service, which refuses a new
 * question in a held scope; or in its place, with a saved answer the service refuses to show again
 * under the hold, or with a question that the hold ended while it ran.
 */
const askRefusals: { name: string; answers?: (held: () => boolean) => typeof askAnswer }[] = [
  { name: "a new question" },
  {
    name: "a saved answer reopened",
    answers: (held) => (path) =>
      path === "/api/ask/status" && held()
        ? Response.json(
            { error: { code: "access_denied", message: accessMessage } },
            { status: 403 }
          )
        : path.startsWith("/api/ask")
          ? Response.json(saved)
          : undefined,
  },
  {
    name: "a question ended by the hold",
    answers: (held) => (path) =>
      !path.startsWith("/api/ask")
        ? undefined
        : Response.json(
            held()
              ? {
                  ...job,
                  status: "failed",
                  error: { code: "access_denied", message: accessMessage },
                }
              : { ...job, status: "planning" }
          ),
  },
];

// Fails if a refusal of an Ask request, which the drawer sends outside the page's saved reads,
// leaves the page behind the drawer with its earlier rows of the held project.
for (const { name, answers } of askRefusals)
  test(`Timeline: after ${name} is refused in the Ask drawer, the page behind it shows no earlier row of the held project`, async () => {
    let held = false;
    askAnswer = answers?.(() => held);
    const client = activityQueryClient();
    const drawer = (open: boolean) => (
      <AskDrawer request={{ selection: tree }} open={open} onOpenChange={() => undefined} />
    );
    const view = render(pageTree(client, timeline, tree, drawer(true)));
    const page = view.container.querySelector("[data-page]");
    if (!page) throw new Error("The page is missing.");
    await untilRows("DEMO-");
    const dialog = () => within(document.querySelector("[role='dialog']") as HTMLElement);
    const ask = () => {
      fireEvent.change(dialog().getByRole("textbox"), {
        target: { value: "How many issues are in scope?" },
      });
      fireEvent.click(dialog().getByRole("button", { name: "Ask" }));
    };
    if (name === "a saved answer reopened") {
      ask();
      await dialog().findByText(saved.answer.text);
      view.rerender(pageTree(client, timeline, tree, drawer(false)));
    } else if (name === "a question ended by the hold") {
      ask();
      await dialog().findAllByText("Planning the query…");
    }
    hold();
    held = true;
    if (name === "a saved answer reopened")
      view.rerender(pageTree(client, timeline, tree, drawer(true)));
    else if (name === "a new question") ask();
    await waitFor(() => expect(dialog().getByRole("alert").textContent).toBe(accessMessage), {
      timeout: 4_000,
    });
    view.rerender(pageTree(client, timeline, tree, drawer(false)));
    expect(await settled(client, "DEMO-", page)).toEqual({ refused: true, shown: [] });
  });
