import { afterAll, afterEach, beforeAll, expect, spyOn, test } from "bun:test";
import { join } from "node:path";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { type QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { caller, type HoldService, heldText, holdService } from "../../server/access-hold.fixture";
import {
  holdIssueTimelineVisibility,
  restoreIssueTimelineVisibility,
} from "../../server/model/issue-timeline";
import { fixtureQuery } from "../../server/surfaces/overview/claims-fixture";
import { accessMessage, type Selection } from "../../shared/contract";
import { registerDom } from "../test/dom";
import { activityQueryClient } from "./query-client";
import type { SurfaceDescriptor } from "./surface";

// The service answers with Bun's own Request, which the DOM registration below replaces.
const ServiceRequest = Request;
const { fireEvent, render, waitFor } = await registerDom("http://activity.test/");
// React DOM checks for a document when it loads, so the pages load after the registration.
const overview: SurfaceDescriptor = (await import("./surfaces/overview/index")).default;
const timelineModule = await import("./surfaces/timeline/index");
const pulls: SurfaceDescriptor = (await import("./surfaces/pulls/index")).default;
const experiment: SurfaceDescriptor = (await import("./surfaces/experiment/index")).default;
const timeline: SurfaceDescriptor = timelineModule.default;

const memory = memoryRoot({ need: 64 * 1024 * 1024 });
const modelDirectory = temporaryDirectory("activity-held-pages", { root: memory });
let service: HoldService;
const realFetch = globalThis.fetch;
beforeAll(async () => {
  service = await holdService(join(modelDirectory, "model.sqlite"));
  globalThis.fetch = (async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = new URL(input instanceof Request ? input.url : String(input), location.href);
    const headers = new Headers(init?.headers);
    headers.set("Tailscale-User-Login", caller);
    return service.handle(new ServiceRequest(url, { method: init?.method, headers }));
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
afterEach(() => restoreIssueTimelineVisibility(service.db, ["DEMO"]));

const window = { from: fixtureQuery.from, to: fixtureQuery.to };
const tree: Selection = { scope: { kind: "roots", roots: ["DEMO-1"] }, window };

function show(client: QueryClient, page: SurfaceDescriptor, selection: Selection) {
  return render(
    <QueryClientProvider client={client}>
      <page.Component
        selection={selection}
        queryParameters={new URLSearchParams()}
        setQueryParameters={() => undefined}
        setSelection={() => undefined}
        onWindowRead={() => undefined}
        ask={() => undefined}
      />
    </QueryClientProvider>
  );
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
async function settled(client: QueryClient, rows: string) {
  const state = () => ({
    refused: document.body.textContent?.includes(accessMessage) ?? false,
    shown: shownHeldText(rows),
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
