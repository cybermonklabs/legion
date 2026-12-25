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
  const card = container.querySelector("#check-in")?.textContent ?? "";
  for (const [figure, claim] of Object.entries(claimsOf(page))) {
    for (const node of container.querySelectorAll(`[data-figure="${figure}"]`)) {
      const text = node.textContent ?? "";
      const terse = node.hasAttribute("data-terse");
      expect([figure, node.getAttribute("data-claim")]).toEqual([figure, claim.state]);
      if (terse && claim.state !== "complete" && claim.detail !== null) {
        expect([figure, text.includes(claim.detail)]).toEqual([figure, false]);
        expect([figure, card.includes(claim.detail)]).toEqual([figure, true]);
      }
      if (claim.state === "unknown") {
        expect([figure, text.startsWith("Unknown")]).toEqual([figure, true]);
        if (!terse) expect(text).toContain(claim.detail ?? expect.unreachable());
        const rest = text.replace(claim.detail ?? "", "");
        expect([figure, rest, /\d/.test(rest)]).toEqual([figure, rest, false]);
        expect([figure, node.querySelector("time")]).toEqual([figure, null]);
        expect(node.querySelector("[data-empty]")).toBeNull();
      } else {
        expect([figure, text.includes("Unknown")]).toEqual([figure, false]);
        const quiet = node.hasAttribute("data-quiet");
        if (claim.state === "partial" && claim.detail !== null && !quiet && !terse)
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

const kpi = (container: HTMLElement, label: string) =>
  [...container.querySelectorAll<HTMLElement>(".overview-kpi")].find(
    (node) => node.querySelector("dt")?.textContent === label
  ) ?? expect.unreachable();

test("every time on the page reads to the minute and keeps the time to the second in its title", () => {
  const container = show(pages.ready);
  const times = [
    ...container.querySelectorAll(
      '[data-figure="issues"] time, .overview-kpis time, .overview-columns time'
    ),
  ];
  expect(times.length).toBeGreaterThan(5);
  for (const time of times) {
    expect([time.textContent, /\d\d:\d\d:\d\d/.test(time.textContent ?? "")]).toEqual([
      time.textContent,
      false,
    ]);
    expect(time.getAttribute("title")).toMatch(/\d\d:\d\d:\d\d UTC$/);
  }
  for (const name of ["ready", "overviewBehind", "hostBeforeWindow", "hostGap"] as const) {
    const text = [...show(pages[name]).querySelectorAll(".overview-kpis, .overview-columns")]
      .map((node) => node.textContent)
      .join(" ");
    expect([name, text.match(/\d\d:\d\d:\d\d/)?.[0] ?? null]).toEqual([name, null]);
  }
});

test("each number states the time or period it covers", () => {
  const container = show(pages.ready);
  const { overview, checkin } = pages.ready;
  const times = (node: Element | null | undefined) =>
    [...(node?.querySelectorAll("time") ?? [])].map((time) => time.getAttribute("dateTime"));
  expect(times(container.querySelector('[data-figure="issues"]'))).toEqual([overview.work.asOf]);
  expect(times(kpi(container, "Since check-in"))).toEqual([checkin.checkpoint.at, checkin.asOf]);
  expect(times(kpi(container, "Forecast"))).toEqual([overview.work.asOf]);
  expect(times(kpi(container, "Agent activity"))).toEqual([
    overview.receipt.window.from,
    overview.receipt.window.to,
  ]);
  expect(times(container.querySelector("#done-heading"))).toEqual([
    checkin.checkpoint.at,
    checkin.asOf,
  ]);
  expect(times(container.querySelector("#open-pulls-heading"))).toEqual([checkin.pullsObservedAt]);
});

test("finished work carries no attention colour: no merged pull request or done issue row has a hold mark", () => {
  const container = show(pages.ready);
  const finished = container.querySelectorAll(
    '[data-merged-pull], [aria-labelledby="done-heading"] .overview-item'
  );
  expect(finished.length).toBeGreaterThan(1);
  for (const row of finished) expect(row.querySelector(".overview-hold, [data-hold]")).toBeNull();
});

test("an open issue with no status leaves the label out, and one sentence above the list says for how many shown rows", () => {
  const { overview } = pages.ready;
  const [first, ...rest] = overview.work.issues.rows;
  if (!first) expect.unreachable();
  const container = show({
    ...pages.ready,
    overview: {
      ...overview,
      work: {
        ...overview.work,
        issues: { ...overview.work.issues, rows: [{ ...first, status: null }, ...rest] },
      },
    },
  });
  const card = container.querySelector("#open-work") ?? expect.unreachable();
  expect(card.textContent).not.toContain("Status unknown");
  expect(card.querySelector("[data-no-status]")?.textContent).toContain(
    `1 of the ${rest.length + 1} issues shown`
  );
  expect(show(pages.ready).querySelector("[data-no-status]")).toBeNull();
});

test("each host line says its read time once, and the block says once what the lists leave out", () => {
  const container = show(pages.hostBeforeWindow);
  const line = container.querySelector('[data-lagging-host="beta"]') ?? expect.unreachable();
  expect(line.textContent).not.toContain("not shown");
  const detail = pages.hostBeforeWindow.checkin.claims.hosts.detail ?? expect.unreachable();
  const card = container.querySelector("#check-in")?.textContent ?? "";
  expect(card.split(detail).length - 1).toBe(1);
});

test("the forecast detail says why there is no date once, and its test summary does not repeat the numbers", () => {
  const { overview } = pages.ready;
  const validation = {
    method: "Earlier finishes of the same project and type",
    outcome: "First close to done",
    testFrom: overview.work.asOf,
    testTo: overview.work.asOf,
    training: 40,
    targetCoverage: 0.8,
    minimumCoverage: 0.7,
    minimumSample: 20,
    finished: 30,
    overdue: 4,
    sample: 34,
    covered: 17,
    coverage: 0.5,
    abstained: 0,
    censored: 0,
  } as const;
  const reason =
    "Only 17 of 34 test issues with an ended range (50%) finished inside it, but the test needs 70%.";
  const container = show({
    ...pages.ready,
    overview: {
      ...overview,
      work: { ...overview.work, forecast: { status: "unavailable", reason, validation } },
    },
  });
  const card = container.querySelector("#open-work") ?? expect.unreachable();
  const summary = card.querySelector("details > summary")?.textContent ?? "";
  expect([summary, /\d/.test(summary)]).toEqual([summary, false]);
  expect(card.querySelector(".overview-section-note > p")?.textContent).toBe(
    "No reliable date, because only 17 of 34 test issues with an ended range (50%) finished inside it, but the test needs 70%."
  );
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

test("older check-in and work data: each figure keeps its number and its gap, and one sentence above the open pull requests says for how many shown rows the reason is not known, while the rows leave the label out", () => {
  expectClaimed(show(pages.overviewBehind), pages.overviewBehind);
  const { checkin } = pages.overviewBehind;
  const [row] = checkin.openPulls.rows;
  if (!row || row.hold !== null) expect.unreachable();
  const held = {
    ...row,
    number: row.number + 100,
    hold: {
      kind: "review" as const,
      label: "reviewer",
      outcome: "changes_requested",
      at: checkin.pullsObservedAt,
      receivedAt: checkin.pullsObservedAt,
      href: "https://github.com/example/overview/pull/112",
    },
  };
  const container = show({
    ...pages.overviewBehind,
    checkin: { ...checkin, openPulls: { ...checkin.openPulls, rows: [held, row] } },
  });
  expect(container.querySelector('[data-hold="none"]')).toBeNull();
  const unknownRows = container.querySelectorAll('[data-open-pull][data-reason="unknown"]');
  expect(unknownRows).toHaveLength(1);
  const sentence = container.querySelector("[data-unknown-reasons]");
  expect(sentence?.textContent).toContain("1 of the 2 pull requests shown");
  for (const unknown of unknownRows) expect(unknown.textContent).not.toContain("not known");
  const ready = show(pages.ready);
  expect(ready.querySelector("[data-unknown-reasons]")).toBeNull();
  expect(ready.querySelector('[data-reason="unknown"]')).toBeNull();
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

test("credited pull requests whose state at the cutoff is unknown are counted in one sentence by the open pull requests, and none gives no sentence", () => {
  const ready = show(pages.ready);
  expect(pages.ready.checkin.pullCounts?.unknown).toBe(0);
  expect(ready.querySelector("[data-unknown-pulls]")).toBeNull();
  const counts = pages.ready.checkin.pullCounts ?? expect.unreachable();
  const page = {
    ...pages.ready,
    checkin: { ...pages.ready.checkin, pullCounts: { ...counts, unknown: 2 } },
  };
  const sentence = show(page).querySelector('[data-unknown-pulls="2"]') ?? expect.unreachable();
  expect(sentence.textContent).toContain("is not known for 2 more credited pull requests");
});

test("the hosts whose agent records end before the cutoff are folded under one sentence that counts them", () => {
  const container = show(pages.hostGap);
  const line = container.querySelector('[data-lagging-host="beta"]') ?? expect.unreachable();
  const fold = line.closest("details") ?? expect.unreachable();
  expect(fold.querySelector("summary")?.textContent).toContain(
    "Agent records of 1 host end before the cutoff."
  );
});

test("the Done heading gives its numbers without their gaps, which the block's own lines state", () => {
  for (const page of [pages.overviewBehind, pages.pullsMissing]) {
    const container = show(page);
    const heading = container.querySelector("#done-heading")?.textContent ?? expect.unreachable();
    const card = container.querySelector("#check-in")?.textContent ?? expect.unreachable();
    const details = (["merged", "finished"] as const).flatMap((figure) => {
      const { detail } = page.checkin.claims[figure];
      return detail === null ? [] : [detail];
    });
    expect(details.length).toBeGreaterThan(0);
    for (const detail of details) {
      expect([detail, heading.includes(detail)]).toEqual([detail, false]);
      expect([detail, card.includes(detail)]).toEqual([detail, true]);
    }
  }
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
