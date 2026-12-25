import { expect, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { type Checkin, checkinSchema } from "../../../../server/surfaces/overview/checkin/contract";
import {
  fixtureCut,
  fixtureSince,
  overviewFixture,
} from "../../../../server/surfaces/overview/claims-fixture";
import { type Overview, overviewSchema } from "../../../../server/surfaces/overview/contract";
import type { Coverage, Selection } from "../../../../shared/contract";
import { registerDom } from "../../../test/dom";

const hour = 3_600_000;
const iso = (at: number) => new Date(at).toISOString();
type Page = { overview: Overview; checkin: Checkin; selection: Selection; since: string | null };

const pages = await (async () => {
  const f = await overviewFixture();
  const read = async (
    query: Record<string, string | null> = {},
    since: string | null = fixtureSince
  ): Promise<Page> => {
    const overview = overviewSchema.parse((await f.get("/api/overview", query)).body);
    const checkin = checkinSchema.parse(
      (await f.get("/api/overview/checkin", { ...query, since })).body
    );
    return {
      overview,
      checkin,
      selection: { scope: overview.receipt.scope, window: overview.receipt.window },
      since,
    };
  };
  const flipped = async (flip: () => () => void, query = {}, since = fixtureSince) => {
    const restore = flip();
    try {
      return await read(query, since);
    } finally {
      restore();
    }
  };
  try {
    return {
      ready: await read(),
      staleSessions: await flipped(f.flip.staleSessions),
      overviewBehind: await flipped(() => f.flip.overviewBehind(fixtureCut.to - hour / 2)),
      overviewMissing: await flipped(f.flip.overviewMissing),
      pullsMissing: await flipped(f.flip.pullsMissing),
      refreshFailed: await flipped(f.flip.refreshFailed),
      experiments: await read({ root: null, experiment: "case-one" }, null),
      empty: await read({ root: "DEMO-6" }),
      hostBeforeWindow: await flipped(
        () => f.flip.hostThrough("beta", fixtureCut.to - 27 * hour),
        {},
        iso(fixtureCut.to - 30 * hour)
      ),
      hostGap: await flipped(() =>
        f.flip.hostPartial("beta", fixtureCut.to - hour, "Example transcript gap.")
      ),
    };
  } finally {
    f.close();
  }
})();

const { render, fireEvent, waitFor, within } = await registerDom("http://activity.test/");
// React DOM checks for a document when it loads, so the components load after the registration.
const { OverviewPage } = await import("./page");
const { PagedRows } = await import("./pages");

function show({ overview, checkin, selection, since }: Page) {
  const { container } = render(
    <QueryClientProvider client={new QueryClient()}>
      <OverviewPage
        overview={overview}
        checkin={checkin}
        checkinError={null}
        selection={selection}
        since={since}
        observedAt={null}
        apply={() => undefined}
        reload={() => undefined}
      />
    </QueryClientProvider>
  );
  return container;
}

const claimsOf = ({ overview, checkin }: Page): Record<string, Coverage> => ({
  ...overview.claims,
  ...overview.work.claims,
  ...checkin.claims,
});

function expectClaimed(container: HTMLElement, page: Page) {
  for (const [figure, claim] of Object.entries(claimsOf(page))) {
    for (const node of container.querySelectorAll(`[data-figure="${figure}"]`)) {
      const text = node.textContent ?? "";
      expect([figure, node.getAttribute("data-claim")]).toEqual([figure, claim.state]);
      if (claim.state === "unknown") {
        expect([figure, text.startsWith("Unknown")]).toEqual([figure, true]);
        expect(text).toContain(claim.detail ?? expect.unreachable());
        const rest = text.replace(claim.detail ?? "", "");
        expect([figure, rest, /\d/.test(rest)]).toEqual([figure, rest, false]);
        expect([figure, node.querySelector("time")]).toEqual([figure, null]);
        expect(node.querySelector("[data-empty]")).toBeNull();
      } else {
        expect([figure, text.includes("Unknown")]).toEqual([figure, false]);
        const quiet = node.hasAttribute("data-quiet");
        if (claim.state === "partial" && claim.detail !== null && !quiet)
          expect(text).toContain(claim.detail);
      }
    }
  }
}

const rendered = (container: HTMLElement, figure: string) =>
  container.querySelectorAll(`[data-figure="${figure}"]`).length;

test("a ready page renders every figure through its claim, with no word about certainty", () => {
  const container = show(pages.ready);
  expectClaimed(container, pages.ready);
  for (const figure of Object.keys(claimsOf(pages.ready)))
    expect([figure, rendered(container, figure) > 0]).toEqual([figure, true]);
  expect(container.querySelectorAll("[data-empty]")).toHaveLength(0);
  expect(container.querySelector('[data-figure="sessions"]')?.textContent).toContain("2");
  expect(container.querySelector('[data-hold="dependency"]')).not.toBeNull();
});

for (const [name, figures] of [
  ["staleSessions", ["sessions", "hosts"]],
  [
    "overviewMissing",
    [
      "finished",
      "records",
      "recordsThrough",
      "checkpoint",
      "counts",
      "series",
      "forecast",
      "workThrough",
    ],
  ],
  ["pullsMissing", ["merged", "openPulls"]],
] as const)
  test(`${name}: each unknown figure says "Unknown" and its reason, with no number, read-through time or empty-list text`, () => {
    const page = pages[name];
    const container = show(page);
    expectClaimed(container, page);
    for (const figure of figures) {
      expect([figure, claimsOf(page)[figure]?.state]).toEqual([figure, "unknown"]);
      expect([figure, rendered(container, figure) > 0]).toEqual([figure, true]);
    }
    expect(container.querySelectorAll("[data-empty]")).toHaveLength(0);
  });

test("Pulls missing while the check-in is current: the Done line shows the check-in's time and names Pulls", () => {
  const container = show(pages.pullsMissing);
  const line = container.querySelector('[data-figure="doneThrough"]');
  expect(line?.getAttribute("data-claim")).toBe("partial");
  expect(line?.querySelector("time")?.getAttribute("dateTime")).toBe(iso(fixtureCut.to));
  expect(line?.textContent).toContain(pages.pullsMissing.checkin.claims.merged.detail ?? "");
});

test("older check-in and work data: each figure keeps its number and its gap, and an open pull request with no Pulls hold says its reason is not known", () => {
  const container = show(pages.overviewBehind);
  expectClaimed(container, pages.overviewBehind);
  expect(container.querySelector('[data-hold="none"]')).toBeNull();
  expect(container.querySelector('[data-hold="unknown"]')).not.toBeNull();
});

test("with the Dispatch data behind, a Pulls hold ages against the Pulls read cutoff, not the older Dispatch cutoff", () => {
  const page = pages.overviewBehind;
  const { checkin } = page;
  expect(checkin.observedAt).toBe(iso(fixtureCut.to - hour / 2));
  expect(checkin.pullsObservedAt).toBe(iso(fixtureCut.observedAt));
  const [row] = checkin.openPulls.rows;
  if (!row) expect.unreachable();
  const hold = {
    kind: "check" as const,
    label: "CI / unit",
    outcome: "failure",
    at: iso(Date.parse(checkin.pullsObservedAt) - 15 * 60_000),
    receivedAt: checkin.pullsObservedAt,
    href: "https://github.com/example/overview/actions/runs/1",
  };
  const container = show({
    ...page,
    checkin: { ...checkin, openPulls: { ...checkin.openPulls, rows: [{ ...row, hold }] } },
  });
  expect(container.querySelector("[data-hold-age]")?.textContent).toBe("15 min before the cutoff");
});

test("a failed refresh: every read-through line says so beside its time", () => {
  const container = show(pages.refreshFailed);
  expectClaimed(container, pages.refreshFailed);
  const detail = pages.refreshFailed.checkin.claims.doneThrough.detail ?? expect.unreachable();
  for (const line of ["doneThrough", "notMergedThrough", "recordsThrough", "workThrough"]) {
    const node = container.querySelector(`[data-figure="${line}"]`);
    expect([line, node?.textContent?.includes(detail)]).toEqual([line, true]);
    expect(node?.querySelector("time")).not.toBeNull();
  }
});

test("an experiment selection: open work, the check-in and the forecast say that experiments have no issue records, never 0", () => {
  const container = show(pages.experiments);
  expectClaimed(container, pages.experiments);
  for (const figure of ["merged", "counts", "forecast", "series"])
    expect([figure, rendered(container, figure) > 0]).toEqual([figure, true]);
  expect(container.querySelectorAll("[data-empty]")).toHaveLength(0);
});

test("a ready cohort with no sessions or pull requests renders its zeros as zeros", () => {
  const container = show(pages.empty);
  expectClaimed(container, pages.empty);
  expect(container.querySelector('[data-figure="sessions"]')?.textContent).toMatch(/\b0\b/);
  expect(container.querySelector('[data-figure="merged"]')?.textContent).toMatch(/\b0\b/);
  expect(container.querySelectorAll("[data-empty]").length).toBeGreaterThan(0);
});

test("a host whose agent records stop between the checkpoint and the window start is listed with the hosts that can hide work since the checkpoint", () => {
  const container = show(pages.hostBeforeWindow);
  const lagging = container.querySelector("[data-lagging-hosts]");
  expect(lagging?.textContent).toContain("beta");
  expect(container.querySelector("[data-older-hosts]")).toBeNull();
});

test("a host read through the cutoff whose receipt is not complete is listed with the receipt's detail", () => {
  const container = show(pages.hostGap);
  expectClaimed(container, pages.hostGap);
  expect(container.querySelector('[data-lagging-host="beta"]')?.textContent).toContain(
    "Example transcript gap."
  );
  expect(container.querySelector('[data-lagging-host="alpha"]')).toBeNull();
});

test("a later page keeps the claim its response gave: an unknown one shows its reason after the rows, one equal to the first page's shows nothing", async () => {
  const first = { rows: ["first row"], next: "next-cursor" };
  const ready = pages.ready.checkin.claims.records;
  const later: Coverage = {
    ...ready,
    state: "unknown",
    through: null,
    detail: "Example later reason.",
  };
  const list = (claim: Coverage) => {
    const { container } = render(
      <QueryClientProvider client={new QueryClient()}>
        <PagedRows
          queryKey={["later-claim", claim.state]}
          first={first}
          claim={ready}
          read={async () => ({ page: { rows: [], next: null }, claim })}
          render={(row) => <li key={row}>{row}</li>}
          empty="No rows"
          reload={() => undefined}
        />
      </QueryClientProvider>
    );
    return container;
  };
  const unknown = list(later);
  fireEvent.click(within(unknown).getByRole("button", { name: "Show more" }));
  await waitFor(() => expect(unknown.querySelector("[data-page-claim]")).not.toBeNull());
  expect(unknown.querySelector('[data-page-claim="unknown"]')?.textContent).toContain(
    "Example later reason."
  );
  const same = list(ready);
  fireEvent.click(within(same).getByRole("button", { name: "Show more" }));
  await waitFor(() => expect(within(same).queryByRole("button")).toBeNull());
  expect(same.querySelector("[data-page-claim]")).toBeNull();
});

test("the check-in and open-work readers pass on the claim each later page's response gives", async () => {
  const { overview, checkin } = pages.ready;
  const reason = "Example later reason.";
  const unknown = (claim: Coverage): Coverage => ({
    ...claim,
    state: "unknown",
    through: null,
    detail: reason,
  });
  const responses: Record<string, unknown> = {
    "/api/overview/checkin/page": {
      section: "changes",
      claims: { records: unknown(checkin.claims.records) },
      page: { rows: [], next: null },
    },
    "/api/overview/work/page": {
      asOf: overview.work.asOf,
      observedAt: overview.work.observedAt,
      claims: {
        counts: unknown(overview.work.claims.counts),
        forecast: overview.work.claims.forecast,
      },
      forecastStatus: "unavailable",
      issues: { rows: [], next: null },
    },
  };
  const fetch = globalThis.fetch;
  globalThis.fetch = (async (input: string | URL | Request) =>
    Response.json(
      responses[new URL(String(input), "http://activity.test").pathname]
    )) as typeof globalThis.fetch;
  try {
    const container = show({
      ...pages.ready,
      overview: {
        ...overview,
        work: { ...overview.work, issues: { ...overview.work.issues, next: "work-cursor" } },
      },
      checkin: { ...checkin, changes: { ...checkin.changes, next: "changes-cursor" } },
    });
    for (const id of ["#check-in", "#open-work"]) {
      const card = container.querySelector<HTMLElement>(id) ?? expect.unreachable();
      fireEvent.click(within(card).getByRole("button", { name: "Show more" }));
      await waitFor(() => expect(card.querySelector('[data-page-claim="unknown"]')).not.toBeNull());
      expect([id, card.querySelector("[data-page-claim]")?.textContent?.includes(reason)]).toEqual([
        id,
        true,
      ]);
    }
  } finally {
    globalThis.fetch = fetch;
  }
});
