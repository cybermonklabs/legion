import { beforeAll, describe, expect, test } from "bun:test";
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
import { formatUtc } from "./present";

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
    const response = await f.get(
      "/api/overview/checkin",
      { ...query, since },
      { "Activity-Build-Observation": "1" }
    );
    const checkin = checkinSchema.parse(response.body);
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
      lastComment: await read({}, null),
      staleSessions: await flipped(f.flip.staleSessions),
      overviewBehind: await flipped(() => f.flip.overviewBehind(fixtureCut.to - hour / 2)),
      overviewMissing: await flipped(f.flip.overviewMissing),
      pullsMissing: await flipped(f.flip.pullsMissing),
      omittedMerge: await flipped(() => f.flip.omitPullCredit(11), { root: "DEMO-3" }),
      omittedOpen: await flipped(() => f.flip.omitPullCredit(12), { root: "DEMO-2" }),
      keptMerge: await read({ root: "DEMO-3" }),
      pullsLoading: await flipped(() =>
        f.flip.pullsLoading(Date.parse("2026-12-23T00:00:00.000Z"))
      ),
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
// The Work chart is loaded lazily; loading it here keeps that cost out of the chart's test.
await import("./completions");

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

/**
 * Each figure shows its claim's state. An unknown one says "Unknown" and its reason, with no
 * number and no time; a known one never says "Unknown" and never carries its own gap, which the
 * page states once in the line under its figures.
 */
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
        if (claim.detail) expect([figure, text.includes(claim.detail)]).toEqual([figure, false]);
      }
    }
  }
}

const rendered = (container: HTMLElement, figure: string) =>
  container.querySelectorAll(`[data-figure="${figure}"]`).length;

const kpi = (container: HTMLElement, label: string) =>
  [...container.querySelectorAll<HTMLElement>(".overview-kpi")].find(
    (node) => node.querySelector("dt")?.textContent === label
  ) ?? expect.unreachable();

const times = (node: Element | null | undefined) =>
  [...(node?.querySelectorAll("time") ?? [])].map((time) => time.getAttribute("dateTime"));

test("a ready page renders every figure through its claim and keeps the session count as data", () => {
  const container = show(pages.ready);
  expectClaimed(container, pages.ready);
  for (const figure of Object.keys(claimsOf(pages.ready)))
    expect([figure, rendered(container, figure) > 0]).toEqual([figure, figure !== "sessions"]);
  expect(container.querySelectorAll("[data-empty]")).toHaveLength(0);
  expect(container.querySelector("[data-overview-ready]")?.getAttribute("data-session-count")).toBe(
    String(pages.ready.overview.activity.linkedSessions)
  );
  expect(container.querySelector('[data-hold="dependency"]')).not.toBeNull();
});

test("the production card is unknown and the merge row dates its recorded build evidence", () => {
  const container = show(pages.ready);
  const card = kpi(container, "In production");
  expect(card.querySelector('[data-figure="production"]')?.textContent).toMatch(
    /Unknown.*current deployments/
  );
  expect(times(card)).toEqual([]);
  const row = container.querySelector("[data-merged-pull]") ?? expect.unreachable();
  expect(row.textContent).toContain("contain this merge for 2 of 2 affected programs in that read");
  expect(times(row)).toContain(iso(fixtureCut.observedAt));
});

// Fails if a merge row counts one affected program in the plural, or writes a count of 1,000 or
// more without the thousands separator that the count beside it has.
test.each([
  { deployed: 1, affected: 1, said: "contain this merge for 1 of 1 affected program in that read" },
  {
    deployed: 1_234,
    affected: 2_345,
    said: "contain this merge for 1,234 of 2,345 affected programs in that read",
  },
])("a merge row agrees with $deployed of $affected", ({ deployed, affected, said }) => {
  const { checkin } = pages.ready;
  const doneByIssue = checkin.doneByIssue ?? expect.unreachable();
  const container = show({
    ...pages.ready,
    checkin: {
      ...checkin,
      doneByIssue: {
        ...doneByIssue,
        rows: doneByIssue.rows.map((issue) => ({
          ...issue,
          pulls: issue.pulls.map((pull) => ({
            ...pull,
            production: pull.production && { ...pull.production, deployed, affected },
          })),
        })),
      },
    },
  });
  const row = container.querySelector("[data-merged-pull]") ?? expect.unreachable();
  expect(row.textContent).toContain(said);
});

// Fails if the forecast's test details put a plural noun or verb after a count of one, or write a
// count of 1,000 or more without the thousands separator that the other counts have. The details
// show whenever the forecast has a test, also when no date shows. Control: counts of two keep the
// plural.
test.each([
  {
    count: 1,
    said: [
      "1 of 1 counted issue finished inside its range.",
      "1 finished outside its range and 1 is still open.",
      "The method gave no range for 1 test issue. It had too few earlier times, or it was done before its first open record arrived.",
      "The range of 1 test issue ends at or after the cutoff. The test does not count it, finished or open.",
      "1 earlier finished issue gave times to the counted ranges.",
    ],
  },
  {
    count: 2,
    said: [
      "2 of 2 counted issues finished inside their ranges.",
      "2 finished outside their ranges and 2 are still open.",
      "The method gave no range for 2 test issues. They had too few earlier times, or they were done before their first open record arrived.",
      "The ranges of 2 test issues end at or after the cutoff. The test does not count them, finished or open.",
      "2 earlier finished issues gave times to the counted ranges.",
    ],
  },
  {
    count: 1_234,
    said: [
      "1,234 of 1,234 counted issues finished inside their ranges.",
      "1,234 finished outside their ranges and 1,234 are still open.",
      "The method gave no range for 1,234 test issues.",
      "The ranges of 1,234 test issues end at or after the cutoff.",
      "1,234 earlier finished issues gave times to the counted ranges.",
    ],
  },
])("the forecast's test details agree with a count of $count", ({ count, said }) => {
  const { overview } = pages.ready;
  const validation = {
    method: "Earlier finishes of the same project and type",
    outcome: "First close to done",
    testFrom: overview.work.asOf,
    testTo: overview.work.asOf,
    training: count,
    targetCoverage: 0.8 as const,
    minimumCoverage: 0.7 as const,
    minimumSample: 20 as const,
    finished: 2 * count,
    overdue: count,
    sample: count,
    covered: count,
    coverage: 1,
    abstained: count,
    censored: count,
  };
  const container = show({
    ...pages.ready,
    overview: {
      ...overview,
      work: {
        ...overview.work,
        forecast: { status: "unavailable", reason: "No date.", validation },
      },
    },
  });
  const card = container.querySelector("#open-work") ?? expect.unreachable();
  const details = (card.querySelector("details")?.textContent ?? "").replace(/\s+/g, " ");
  expect(said.filter((text) => !details.includes(text))).toEqual([]);
});

// Fails if a done issue row counts one agent hour in the plural. Control: 1.5 hours keeps it.
test.each([
  { agentMs: 3_600_000, said: "1 agent hour" },
  { agentMs: 5_400_000, said: "1.5 agent hours" },
])("a done issue row agrees with $said", ({ agentMs, said }) => {
  const { checkin } = pages.ready;
  const issue = checkin.doneByIssue?.rows[0] ?? expect.unreachable();
  const container = show({
    ...pages.ready,
    checkin: {
      ...checkin,
      doneByIssue: { total: 1, rows: [{ ...issue, agentMs }], next: null },
    },
  });
  const hours = container.querySelector("[data-row-hours]")?.textContent ?? "";
  expect(hours).toBe(` · ${said}`);
});

test("the state cards come first, whole, then the issue rows, then Done beside Not merged, Open work and the changes", () => {
  const container = show(pages.ready);
  expect(
    [...container.querySelectorAll(".overview-kpi dt")].map((node) => node.textContent)
  ).toEqual([
    "Done since the checkpoint",
    "In production",
    "Not merged",
    "Open work",
    "Should move, does not",
  ]);
  const cards = container.querySelector(".overview-kpis") ?? expect.unreachable();
  const order = [
    cards,
    ...["#issue-rows", "#done", "#not-merged", "#open-work", "#should-move", "#records"].map(
      (id) => container.querySelector(id) ?? expect.unreachable()
    ),
  ];
  for (const [before, after] of order.slice(0, -1).map((node, i) => [node, order[i + 1]] as const))
    expect(before.compareDocumentPosition(after as Node) & Node.DOCUMENT_POSITION_FOLLOWING).toBe(
      Node.DOCUMENT_POSITION_FOLLOWING
    );
  // Every section is shown whole: the approved page has no tab and no switch anywhere.
  expect(container.querySelectorAll('[role="tab"], [role="tablist"]')).toHaveLength(0);
  const columns = container.querySelector(".overview-columns");
  expect([...(columns?.children ?? [])].map((node) => node.id)).toEqual(["done", "not-merged"]);
});

test("no figure's number is stated in two cards: a summary card's count, and its card's own words", () => {
  const { overview } = pages.ready;
  const count = 382;
  const issue = overview.work.issues.rows[0] ?? expect.unreachable();
  // A page whose should-move card carries a distinctive count, and a row and a next page so
  // that its "Show all" control is rendered at all: a sweep over a card with no control would
  // pass while reading nothing.
  const container = show({
    ...pages.ready,
    overview: {
      ...overview,
      work: {
        ...overview.work,
        shouldMove: {
          ...overview.work.shouldMove,
          count,
          unclaimed: count + 1,
          rows: [
            {
              key: issue.key,
              title: issue.title,
              status: issue.status,
              href: issue.href,
              priority: 0,
              priorityFrom: "own",
              lastChangeAt: overview.work.shouldMove.checkpoint,
            },
          ],
          next: "should-move-cursor",
        },
      },
    },
  });
  const numbers = (text: string | null) =>
    (text?.match(/\d[\d,]*/g) ?? []).map((found) => found.replaceAll(",", ""));
  let checked = 0;
  for (const tile of container.querySelectorAll<HTMLElement>(".overview-kpi")) {
    const href = tile.querySelector("a[href^='#']")?.getAttribute("href");
    const card = href ? container.querySelector<HTMLElement>(href) : null;
    if (!card) continue;
    const label = tile.querySelector("dt")?.textContent ?? "";
    const stated = new Set(numbers(tile.textContent));
    // A card states its own rows; what it may not do is repeat, in its headings or its
    // controls, a number its summary card already gives.
    for (const node of card.querySelectorAll("h3, button"))
      for (const found of numbers(node.textContent)) {
        checked++;
        expect([label, node.textContent, found, stated.has(found)]).toEqual([
          label,
          node.textContent,
          found,
          false,
        ]);
      }
  }
  // The sweep read something: one that enumerated nothing would pass while saying nothing.
  expect(checked).toBeGreaterThan(0);
});

test("the Not merged figure gives each reason with its count, the largest first, and each count links to its group", () => {
  const container = show(pages.ready);
  const { notMerged } = pages.ready.checkin;
  const groups = notMerged?.groups ?? expect.unreachable();
  const links = [
    ...kpi(container, "Not merged").querySelectorAll<HTMLAnchorElement>("[data-reason-count]"),
  ];
  expect(links.map((link) => [link.dataset.reasonCount, link.textContent])).toEqual(
    groups.map(({ reason, count }) => [reason, String(count)])
  );
  for (const link of links) {
    const target = container.querySelector(link.getAttribute("href") ?? "");
    expect(target?.getAttribute("data-not-merged") ?? null).toBe(link.dataset.reasonCount ?? null);
  }
  const total = notMerged?.total ?? expect.unreachable();
  expect(groups.reduce((sum, { count }) => sum + count, 0)).toBe(total);
});

test("the issue rows and a Not merged group each show their first rows and then Show all N", () => {
  const { checkin } = pages.ready;
  const issue = checkin.doneByIssue?.rows[0] ?? expect.unreachable();
  const row = checkin.notMerged?.groups[0]?.rows[0] ?? expect.unreachable();
  const rowTotal = 12;
  const groupCount = 9;
  const container = show({
    ...pages.ready,
    checkin: {
      ...checkin,
      doneByIssue: { total: rowTotal, rows: [issue], next: "done-cursor" },
      notMerged: {
        total: groupCount,
        groups: [
          { reason: "draft", label: "Draft", count: groupCount, rows: [row], next: "group-cursor" },
        ],
      },
    },
  });
  const rows = container.querySelector<HTMLElement>("#issue-rows") ?? expect.unreachable();
  expect(within(rows).getByRole("button", { name: /^Show all/ }).textContent).toContain(
    String(rowTotal)
  );
  // The Not merged card states each reason's count, so the group below repeats no number: its
  // heading names the reason and its button only opens the rest.
  const group =
    container.querySelector<HTMLElement>('[data-not-merged="draft"]') ?? expect.unreachable();
  expect(within(group).getByRole("button", { name: /^Show all/ })).not.toBeNull();
  expect(group.textContent).not.toContain(String(groupCount));
  const card = kpi(container, "Not merged");
  expect(card.querySelector('[data-reason-count="draft"]')?.textContent).toBe(String(groupCount));
});

test("an issue row shows its own open counts, its tree's hours, and folds its merge titles after the third", () => {
  const { checkin } = pages.ready;
  const issue = checkin.doneByIssue?.rows[0] ?? expect.unreachable();
  const pull = issue.pulls[0] ?? expect.unreachable();
  const titles = [1, 2, 3, 4, 5].map((number) => ({ ...pull, number, title: `Change ${number}` }));
  const row = {
    ...issue,
    merges: titles.length,
    pulls: titles,
    openByReason: [
      { reason: "draft" as const, label: "Draft", count: 4 },
      { reason: "failing_check" as const, label: "Failing check", count: 1 },
    ],
    agentMs: 5_400_000,
  };
  const container = show({
    ...pages.ready,
    checkin: { ...checkin, doneByIssue: { total: 1, rows: [row], next: null } },
  });
  const node =
    container.querySelector<HTMLElement>(`[data-done-issue="${row.key}"]`) ?? expect.unreachable();
  // The row's own counts, read back from the row's own values.
  const openText = node.querySelector("[data-row-open]")?.textContent ?? "";
  for (const { label, count } of row.openByReason)
    expect([label, openText.includes(`${label} ${count}`)]).toEqual([label, true]);
  const absent = checkin.notMerged?.groups.find(
    ({ reason }) => !row.openByReason.some((own) => own.reason === reason)
  );
  if (absent) expect(openText).not.toContain(absent.label);
  // The hours are the row's own milliseconds, read back as hours.
  const hoursText = node.querySelector("[data-row-hours]")?.textContent ?? "";
  expect(Number(hoursText.match(/[\d.]+/)?.[0])).toBe(row.agentMs / 3_600_000);
  // Three titles stand and the rest wait behind one summary, which names only the folded ones,
  // because the row's own line already gives the whole count once.
  const shown = [...node.querySelectorAll("[data-merged-pull]")];
  const folded = [...(node.querySelector("details")?.querySelectorAll("[data-merged-pull]") ?? [])];
  expect(shown).toHaveLength(titles.length);
  expect(shown.length - folded.length).toBe(3);
  expect(folded).toHaveLength(titles.length - 3);
  const summary = node.querySelector("details > summary")?.textContent ?? "";
  expect(summary).toContain(String(folded.length));
  expect(summary).not.toContain(String(titles.length));
  // The whole count stands once in the row, in its own line, and nowhere else.
  const rowText = node.textContent ?? "";
  expect(rowText.match(new RegExp(`${titles.length} merged pull request`, "g"))).toHaveLength(1);
  expect(node.querySelector(".overview-meta")?.textContent).toContain(
    `${titles.length} merged pull request`
  );
  // When the hours are not known the claim says so, and the row renders that claim: it shows no
  // number and invents no words of its own, and the section above the rows gives the reason once.
  const detail = "The agent hours are not ready: the last refresh prepared none.";
  const unknown = show({
    ...pages.ready,
    checkin: {
      ...checkin,
      claims: {
        ...checkin.claims,
        agentHours: { ...checkin.claims.agentHours, state: "unknown", detail },
      },
      doneByIssue: { total: 1, rows: [{ ...row, agentMs: null }], next: null },
    },
  });
  const unknownRow =
    unknown.querySelector<HTMLElement>(`[data-done-issue="${row.key}"]`) ?? expect.unreachable();
  expect(unknownRow.querySelector("[data-row-hours]")).toBeNull();
  expect(unknownRow.textContent).not.toContain("agent hours");
  const said = [...unknown.querySelectorAll('[data-figure="agentHours"]')].filter((node) =>
    node.textContent?.includes(detail)
  );
  expect(said).toHaveLength(1);
  expect(said[0]?.textContent).toContain("Unknown");
});

test("a tree the Timeline measures nothing for names its hours and a reason, never a zero", () => {
  const { checkin } = pages.ready;
  const issue = checkin.doneByIssue?.rows[0] ?? expect.unreachable();
  // The claim is complete: the hours were read. This one tree has no measured work, which the
  // server states as no value, so the row must neither turn that into a zero nor leave a bare
  // "Unknown" that names no figure.
  expect(checkin.claims.agentHours.state).not.toBe("unknown");
  const container = show({
    ...pages.ready,
    checkin: {
      ...checkin,
      doneByIssue: { total: 1, rows: [{ ...issue, agentMs: null }], next: null },
    },
  });
  const node =
    container.querySelector<HTMLElement>(`[data-done-issue="${issue.key}"]`) ??
    expect.unreachable();
  const cell = node.querySelector('[data-row-hours="none"]') ?? expect.unreachable();
  const said = cell.textContent ?? "";
  expect(said).toContain("agent hours");
  expect(said).toContain("not known");
  // It names why, and it is not a bare word hanging off the merge line.
  expect(
    said
      .replace(/[^a-z ]/gi, "")
      .trim()
      .split(/\s+/).length
  ).toBeGreaterThan(4);
  expect(said.startsWith(" · ")).toBe(true);
  expect(said).not.toMatch(/\d/);
  expect(node.textContent).not.toContain("0 agent hours");
  // A measured tree still reads its hours, in the same cell.
  const measured = show({
    ...pages.ready,
    checkin: {
      ...checkin,
      doneByIssue: { total: 1, rows: [{ ...issue, agentMs: 5_400_000 }], next: null },
    },
  });
  const number = measured.querySelector("[data-row-hours]") ?? expect.unreachable();
  expect(number.getAttribute("data-row-hours")).toBe("5400000");
  expect(number.textContent).toContain("1.5 agent hours");
});

test("a partial production claim says in its own card when its data is old and why", () => {
  const { checkin } = pages.ready;
  // The live shape the tester saw: the deploy records are older than the cut, and the refresh
  // that would have renewed them failed.
  const detail =
    "The production data is from 26 Dec 01:58 UTC: its refresh failed: the read failed.";
  const production = {
    inProduction: 1,
    partly: 0,
    waiting: 0,
    notKnown: 0,
    reasons: [],
    repositories: [],
    newestDeployAt: null,
  };
  const partial = (claim: typeof checkin.claims.production) => ({
    ...pages.ready,
    checkin: { ...checkin, production, claims: { ...checkin.claims, production: claim } },
  });
  const container = show(partial({ ...checkin.claims.production, state: "partial", detail }));
  const card = kpi(container, "In production");
  expect(card.querySelector("[data-production-gap]")?.textContent).toBe(detail);
  // It stands in the card and nowhere else: the page's line of gaps leaves production out.
  expect((container.textContent ?? "").split(detail).length - 1).toBe(1);
  expect(container.querySelector("[data-gaps]")?.textContent ?? "").not.toContain(detail);
  // A complete claim has no gap to state, so the card shows none.
  const complete = show(partial({ ...checkin.claims.production, state: "complete", detail: null }));
  expect(kpi(complete, "In production").querySelector("[data-production-gap]")).toBeNull();
  // A sentence the page's line already carries stays there, and the card does not repeat it.
  const shared = pages.pullsLoading.checkin.claims.merged.detail ?? expect.unreachable();
  const both = show({
    ...pages.pullsLoading,
    checkin: {
      ...pages.pullsLoading.checkin,
      production,
      claims: {
        ...pages.pullsLoading.checkin.claims,
        production: {
          ...pages.pullsLoading.checkin.claims.production,
          state: "partial",
          detail: `${shared} ${detail}`,
        },
      },
    },
  });
  const shownGap = kpi(both, "In production").querySelector("[data-production-gap]")?.textContent;
  expect(shownGap).toBe(detail);
  expect(shownGap).not.toContain(shared);
});

test("open work shows its blocked and in-progress issues, and the rest only after Show all N", async () => {
  const container = show(pages.ready);
  const card = container.querySelector<HTMLElement>("#open-work") ?? expect.unreachable();
  const { rows, total } = pages.ready.overview.work.issues;
  if (total === null) expect.unreachable();
  const leading = rows.filter(({ group }) => group !== "rest").map(({ key }) => key);
  expect(leading.length).toBeGreaterThan(0);
  expect(leading.length).toBeLessThan(rows.length);
  const shown = () =>
    [...card.querySelectorAll<HTMLElement>("[data-work-issue]")].map(
      (node) => node.dataset.workIssue
    );
  expect(shown()).toEqual(leading);
  const button = within(card).getByRole("button", { name: /^Show all/ });
  expect(button.textContent).toBe(`Show all ${total - leading.length}`);
  fireEvent.click(button);
  await waitFor(() => expect(shown()).toEqual(rows.map(({ key }) => key)));
});

test("every time on the page reads to the minute and keeps the time to the second in its title", () => {
  const container = show(pages.ready);
  const all = [...container.querySelectorAll(".overview-kpis time, .overview-card time")];
  expect(all.length).toBeGreaterThan(5);
  for (const time of all) {
    expect([time.textContent, /\d\d:\d\d:\d\d/.test(time.textContent ?? "")]).toEqual([
      time.textContent,
      false,
    ]);
    expect(time.getAttribute("title")).toMatch(/\d\d:\d\d:\d\d UTC$/);
  }
  for (const name of ["ready", "overviewBehind", "hostBeforeWindow", "hostGap"] as const) {
    const text = [...show(pages[name]).querySelectorAll(".overview-kpis, .overview-card")]
      .map((node) => node.textContent)
      .join(" ");
    expect([name, text.match(/\d\d:\d\d:\d\d/)?.[0] ?? null]).toEqual([name, null]);
  }
});

test("each number states the time or period it covers", () => {
  const container = show(pages.ready);
  const { overview, checkin } = pages.ready;
  expect(times(container.querySelector('[data-figure="issues"]'))).toEqual([overview.work.asOf]);
  expect(times(kpi(container, "Done since the checkpoint"))).toEqual([
    checkin.checkpoint.at,
    checkin.asOf,
  ]);
  expect(times(kpi(container, "Not merged"))).toEqual([checkin.pullsObservedAt]);
  expect(times(kpi(container, "Open work"))).toEqual([overview.work.asOf]);
});

test("finished work carries no attention colour: no done issue or merged pull request row has a hold mark", () => {
  const container = show(pages.ready);
  const finished = container.querySelectorAll(
    "#issue-rows [data-done-issue], #issue-rows [data-merged-pull]"
  );
  expect(finished.length).toBeGreaterThan(1);
  for (const row of finished) expect(row.querySelector(".overview-hold, [data-hold]")).toBeNull();
});

test("an open issue with no status leaves the label out, and one sentence above the list counts such rows", () => {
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
  expect(card.querySelector("[data-no-status]")?.getAttribute("data-no-status")).toBe("1");
  expect(show(pages.ready).querySelector("[data-no-status]")).toBeNull();
});

test("each host line says its read time once, and the page says once what the lists leave out", () => {
  const container = show(pages.hostBeforeWindow);
  const line = container.querySelector('[data-lagging-host="beta"]') ?? expect.unreachable();
  expect(times(line)).toHaveLength(1);
  const detail = pages.hostBeforeWindow.checkin.claims.hosts.detail ?? expect.unreachable();
  expect((container.textContent ?? "").split(detail).length - 1).toBe(1);
  expect(container.querySelector("[data-gaps]")?.textContent).toContain(detail);
});

test("the forecast line is the server's reason, once, and its test summary does not repeat the numbers", () => {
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
  const reason = "Example reason with 17 of 34.";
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
  expect(card.querySelector("[data-forecast-line]")?.textContent).toBe(reason);
  expect(container.textContent?.split(reason).length).toBe(2);
});

for (const [name, figures] of [
  ["staleSessions", ["hosts"]],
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

test("Pulls missing while the check-in is current: the Done line shows the check-in's time, and the reason stands only where a figure is unknown", () => {
  const container = show(pages.pullsMissing);
  const line = container.querySelector('[data-figure="doneThrough"]');
  expect(line?.getAttribute("data-claim")).toBe("partial");
  expect(times(line)).toEqual([iso(fixtureCut.to)]);
  const reason = pages.pullsMissing.checkin.claims.merged.detail ?? expect.unreachable();
  expect(line?.textContent).not.toContain(reason);
  expect(container.querySelector("[data-gaps]")?.textContent ?? "").not.toContain(reason);
  expect(kpi(container, "Done since the checkpoint").textContent).toContain(reason);
});

test("an omitted merge credit hides the count but keeps the finished issue row", () => {
  const control = show(pages.keptMerge);
  const merged = kpi(control, "Done since the checkpoint").querySelector('[data-figure="merged"]');
  expect(merged?.getAttribute("data-claim")).toBe("partial");
  expect(merged?.textContent).toMatch(/\b1\b/);
  expect(control.querySelector('[data-merged-pull="example/overview#11"]')).not.toBeNull();

  const container = show(pages.omittedMerge);
  const done = kpi(container, "Done since the checkpoint");
  expect(done.querySelector('[data-figure="merged"]')?.textContent).toMatch(
    /Unknown.*every pull request credit/i
  );
  expect(done.querySelector('[data-figure="finished"]')?.textContent).toMatch(/\b1\b/);
  expect(
    kpi(container, "Not merged").querySelector('[data-figure="openPulls"]')?.textContent
  ).toMatch(/Unknown.*every pull request credit/i);
  const issue = container.querySelector('[data-done-issue="DEMO-3"]');
  expect(issue).not.toBeNull();
  expect(issue?.querySelector('[data-figure="merged"]')).toBeNull();
  expect(issue?.querySelector("[data-row-hours]")).not.toBeNull();
  expect(container.querySelector("#not-merged [data-empty]")).toBeNull();
});

test("an omitted open credit shows neither an empty Done list nor an empty Not merged list", () => {
  const container = show(pages.omittedOpen);
  expect(
    kpi(container, "Not merged").querySelector('[data-figure="openPulls"]')?.textContent
  ).toMatch(/Unknown.*every pull request credit/i);
  expect(container.querySelector("#issue-rows [data-empty]")).toBeNull();
  expect(container.querySelector("#not-merged [data-empty]")).toBeNull();
});

test("older check-in and work data: each figure keeps its number, and a pull request with no hold is in the group whose reason is not known, its row with no label", () => {
  const page = pages.overviewBehind;
  const container = show(page);
  expectClaimed(container, page);
  const groups = page.checkin.notMerged?.groups ?? expect.unreachable();
  const unknown = groups.find(({ reason }) => reason === "reason_not_known");
  const group = container.querySelector('[data-not-merged="reason_not_known"]');
  expect(group?.querySelectorAll("[data-open-pull]").length).toBe(unknown?.count);
  expect(group?.querySelector("[data-hold]")).toBeNull();
  expect(show(pages.ready).querySelector('[data-not-merged="reason_not_known"]')).toBeNull();
});

test("with the Dispatch data behind, a Pulls hold ages against the Pulls read cutoff, not the older Dispatch cutoff", () => {
  const page = pages.overviewBehind;
  const { checkin } = page;
  expect(checkin.observedAt).toBe(iso(fixtureCut.to - hour / 2));
  expect(checkin.pullsObservedAt).toBe(iso(fixtureCut.observedAt));
  const [row] = checkin.notMerged?.groups[0]?.rows ?? [];
  if (!row) expect.unreachable();
  const hold = {
    kind: "check" as const,
    label: "CI / unit",
    outcome: "failure",
    at: iso(Date.parse(checkin.pullsObservedAt) - 15 * 60_000),
    receivedAt: checkin.pullsObservedAt,
    href: "https://github.com/example/overview/actions/runs/1",
  };
  const groups = [
    {
      reason: "failing_check" as const,
      label: "Failing check",
      count: 1,
      rows: [{ ...row, hold }],
      next: null,
    },
  ];
  const container = show({ ...page, checkin: { ...checkin, notMerged: { total: 1, groups } } });
  expect(container.querySelector("[data-hold-age]")?.textContent?.match(/\d+/g)).toEqual(["15"]);
});

test("a failed refresh: every read-through line keeps its time, and the page says once that the refresh failed", () => {
  const container = show(pages.refreshFailed);
  expectClaimed(container, pages.refreshFailed);
  const detail = "The latest data refresh failed, so changes after that time are not shown.";
  expect(pages.refreshFailed.checkin.claims.recordsThrough.detail).toContain(detail);
  for (const line of ["doneThrough", "notMergedThrough", "recordsThrough", "workThrough"])
    expect([line, times(container.querySelector(`[data-figure="${line}"]`)).length]).toEqual([
      line,
      1,
    ]);
  expect((container.textContent ?? "").split(detail).length - 1).toBe(1);
  expect(container.querySelector("[data-gaps]")?.textContent).toContain(detail);
});

test("unproved Dispatch coverage is stated once and keeps the last-read time", () => {
  const container = show(pages.ready);
  const notice = "Activity could not verify that it read every Dispatch record.";
  expect((container.textContent ?? "").split(notice).length - 1).toBe(1);
  expect(container.querySelector("[data-gaps]")?.textContent).toContain(notice);
  const through = container.querySelector('[data-figure="recordsThrough"]');
  expect(through?.textContent).toContain("Last read");
  expect(times(through)).toEqual([pages.ready.checkin.claims.recordsThrough.through]);
});

test("an experiment selection: open work, the check-in and the forecast say that experiments have no issue records, never 0", () => {
  const container = show(pages.experiments);
  expectClaimed(container, pages.experiments);
  for (const figure of ["merged", "counts", "forecast", "series"])
    expect([figure, rendered(container, figure) > 0]).toEqual([figure, true]);
  expect(container.querySelectorAll("[data-empty]")).toHaveLength(0);
});

test("a ready cohort with no pull credits renders known session and finished counts as zero", () => {
  const container = show(pages.empty);
  expectClaimed(container, pages.empty);
  expect(container.querySelector("[data-overview-ready]")?.getAttribute("data-session-count")).toBe(
    "0"
  );
  expect(
    kpi(container, "Done since the checkpoint").querySelector('[data-figure="finished"]')
      ?.textContent
  ).toMatch(/\b0\b/);
  expect(container.querySelector('[data-figure="merged"]')?.textContent).toMatch(
    /Unknown.*every pull request credit/i
  );
  expect(container.querySelector("#records [data-empty]")).not.toBeNull();
  expect(container.querySelector("#issue-rows [data-empty]")).toBeNull();
  expect(container.querySelector("#not-merged [data-empty]")).toBeNull();
});

// Fails if the Done figure joins its two counts with a comma while one of them is unknown: the
// comma then starts the other count on the line after the unknown one's reason.
test("the Done figure puts a comma only between two shown counts", () => {
  const figure = (page: Page) =>
    kpi(show(page), "Done since the checkpoint").querySelector("strong") ?? expect.unreachable();
  const unknown = figure(pages.empty);
  expect(unknown.textContent).toMatch(/^Unknown.*every pull request credit.*0 issues done$/i);
  expect(unknown.textContent).not.toMatch(/,\s*0 issues done/);
  expect(unknown.querySelectorAll("[data-figure-break]")).toHaveLength(1);
  const known = figure(pages.keptMerge);
  expect(known.textContent).toMatch(/^1 pull request merged, \d+ issues? done$/);
  expect(known.querySelectorAll("[data-figure-break]")).toHaveLength(0);
});

// Fails if the experiment line joins an unknown session count to the sentence after it, which then
// reads "Unknown Experiments have no issue records."
test("the experiment line starts its sentence on a new line after an unknown session count", () => {
  const line = (page: Page) =>
    show(page).querySelector(".overview-intro p") ?? expect.unreachable();
  const { overview } = pages.experiments;
  const sessions = { ...overview.claims.sessions, state: "unknown" as const, detail: null };
  const unknown = line({
    ...pages.experiments,
    overview: { ...overview, claims: { ...overview.claims, sessions } },
  });
  expect(unknown.textContent).toBe("UnknownExperiments have no issue records.");
  expect(unknown.querySelectorAll("[data-figure-break]")).toHaveLength(1);
  const known = line(pages.experiments);
  expect(known.textContent).toMatch(/sessions in the selected experiments, .+\. Experiments have/);
  expect(known.querySelectorAll("[data-figure-break]")).toHaveLength(0);
});

// Fails if the intro line puts a plural noun after a count of one, as in "1 sessions" or "1 issues".
test("the intro line counts one session or one issue in the singular", () => {
  const line = (page: Page, activity: Partial<Page["overview"]["activity"]>) =>
    show({
      ...page,
      overview: { ...page.overview, activity: { ...page.overview.activity, ...activity } },
    }).querySelector(".overview-intro p")?.textContent ?? expect.unreachable();
  expect([
    line(pages.experiments, { linkedSessions: 1 }),
    line(pages.experiments, { linkedSessions: 2 }),
    line(pages.ready, { issues: 1 }),
    line(pages.ready, { issues: 2 }),
  ]).toEqual([
    expect.stringMatching(/^1 session in the selected experiments, /),
    expect.stringMatching(/^2 sessions in the selected experiments, /),
    expect.stringMatching(/^1 issue at /),
    expect.stringMatching(/^2 issues at /),
  ]);
});

// Fails if a figure puts a plural noun after a count of one, as in "1 pull requests merged".
test("each figure counts one item in the singular", () => {
  const { checkin, overview } = pages.ready;
  const container = show({
    ...pages.ready,
    checkin: {
      ...checkin,
      pullCounts: checkin.pullCounts && { ...checkin.pullCounts, merged: 1 },
      counts: checkin.counts && { ...checkin.counts, finished: 1 },
      notMerged: checkin.notMerged && { ...checkin.notMerged, total: 1 },
      // The fixture's store cannot verify deployments, so the production card gets its own count.
      claims: {
        ...checkin.claims,
        production: { ...checkin.claims.production, state: "complete", detail: null },
      },
      production: {
        inProduction: 1,
        partly: 0,
        waiting: 0,
        notKnown: 0,
        reasons: [],
        repositories: [],
        newestDeployAt: null,
      },
    },
    overview: {
      ...overview,
      work: {
        ...overview.work,
        counts: overview.work.counts && { ...overview.work.counts, open: 1, unknown: 1 },
        shouldMove: { ...overview.work.shouldMove, count: 1 },
      },
    },
  });
  const text = (selector: string) => container.querySelector(selector)?.textContent;
  expect({
    merged: text('[data-figure="merged"]'),
    finished: text('[data-figure="finished"]'),
    openPulls: text('[data-figure="openPulls"]'),
    production: text('[data-figure="production"]'),
    counts: text('[data-figure="counts"]'),
    shouldMove: text('[data-figure="shouldMove"]'),
    unknownStates: text("[data-unknown-states]"),
  }).toEqual({
    merged: "1 pull request merged",
    finished: "1 issue done",
    openPulls: "1 open pull request",
    production: expect.stringMatching(/^1 merge live, /),
    counts: expect.stringMatching(/^1 open issue with recorded activity, /),
    shouldMove: "1 critical or high issue nobody moves",
    unknownStates: expect.stringMatching(/^State unknown for 1 issue\. /),
  });
});

test("a host whose agent records stop between the checkpoint and the window start is listed with the hosts that can hide work since the checkpoint", () => {
  const container = show(pages.hostBeforeWindow);
  const lagging = container.querySelector("[data-lagging-hosts]");
  expect(lagging?.textContent).toContain("beta");
  expect(container.querySelector("[data-older-hosts]")).toBeNull();
});

test("the pull requests whose state at the cutoff is not known are counted once, in the coverage panel, and none gives no sentence", () => {
  const notices = (container: HTMLElement) =>
    [...container.querySelectorAll(".coverage-notices li")].map((node) => node.textContent ?? "");
  expect(pages.ready.checkin.pullCounts?.unknown).toBe(0);
  expect(notices(show(pages.ready))).toEqual([]);
  const counts = pages.ready.checkin.pullCounts ?? expect.unreachable();
  const page = {
    ...pages.ready,
    checkin: { ...pages.ready.checkin, pullCounts: { ...counts, unknown: 2 } },
  };
  const container = show(page);
  const [notice, ...more] = notices(container);
  expect(more).toEqual([]);
  expect(notice?.match(/\d+/)?.[0]).toBe("2");
  expect(notice).toContain(formatUtc(page.checkin.pullsObservedAt));
  expect(container.querySelector("#not-merged")?.textContent).not.toContain(notice ?? "");
});

test("the hosts whose agent records are not complete through the cutoff are folded under one sentence that counts them, also one read through the cutoff with an earlier gap", () => {
  const container = show(pages.hostGap);
  const line = container.querySelector('[data-lagging-host="beta"]') ?? expect.unreachable();
  expect(times(line)).toEqual([iso(fixtureCut.to)]);
  const summary = line.closest("details")?.querySelector("summary") ?? expect.unreachable();
  expect(summary.getAttribute("data-host-count")).toBe("1");
  expect(summary.textContent?.match(/\d+/g)).toEqual(["1"]);
  expect(summary.textContent).not.toContain("end before");
});

test("the Done figure gives its numbers without their gaps, which the line under the figures states", () => {
  let checked = 0;
  for (const page of [pages.overviewBehind, pages.pullsMissing]) {
    const container = show(page);
    const figure = kpi(container, "Done since the checkpoint").textContent ?? "";
    const gaps = container.querySelector("[data-gaps]")?.textContent ?? "";
    const partial = (["merged", "finished"] as const).flatMap((name) => {
      const { state, detail } = page.checkin.claims[name];
      return state === "partial" && detail !== null ? detail.split(". ") : [];
    });
    checked += partial.length;
    for (const detail of partial) {
      expect([detail, figure.includes(detail)]).toEqual([detail, false]);
      expect([detail, gaps.includes(detail)]).toEqual([detail, true]);
    }
  }
  expect(checked).toBeGreaterThan(0);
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
  await waitFor(() => expect(within(same).queryByRole("button") === null).toBe(true), {
    container: same,
  });
  expect(same.querySelector("[data-page-claim]")).toBeNull();
});

test("the changes and open-work readers pass on the claim each later page's response gives", async () => {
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
    for (const [id, name] of [
      ["#records", /^Show more$/],
      ["#open-work", /^Show all/],
    ] as const) {
      const card = container.querySelector<HTMLElement>(id) ?? expect.unreachable();
      fireEvent.click(within(card).getByRole("button", { name }));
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

describe("Overview copy", () => {
  const renderedPages: { name: string; container: HTMLElement }[] = [];

  beforeAll(() => {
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
      finished: 20,
      overdue: 0,
      sample: 20,
      covered: 16,
      coverage: 0.8,
      abstained: 0,
      censored: 0,
    } as const;
    const dated: Page = {
      ...pages.ready,
      overview: {
        ...overview,
        work: {
          ...overview.work,
          forecast: { status: "available", reason: null, validation, dated: 1 },
        },
      },
    };
    for (const [name, page] of [...Object.entries(pages), ["dated", dated] as const])
      renderedPages.push({ name, container: show(page) });
  });

  test("the page outside the coverage panel uses none of the internal words, and no link reads record or evidence", () => {
    // Text of adjacent elements runs together in `textContent`, so only the start of a word is anchored.
    const banned =
      /\b(generation|observation|completeness|watermark|membership rows|retained snapshot|credited|at the cut|ended range)/i;
    expect(pages.lastComment.checkin.checkpoint.kind).toBe("comment");
    for (const { name, container } of renderedPages) {
      for (const panel of container.querySelectorAll(".coverage")) panel.remove();
      const text = container.textContent ?? "";
      expect([name, text.match(banned)?.[0] ?? null]).toEqual([name, null]);
      expect([name, text.includes("does not show what you read")]).toEqual([name, false]);
      const links = [...container.querySelectorAll("a")].map((link) => link.textContent?.trim());
      for (const words of ["record", "Source record", "evidence", "Measure change effect"])
        expect([name, words, links.includes(words)]).toEqual([name, words, false]);
    }
  });
});

test("an open issue names its assignee only when the assignee is not the reader", () => {
  const { overview, checkin } = pages.ready;
  const owners = overview.work.issues.rows.flatMap(({ owner }) => (owner ? [owner] : []));
  expect(owners.length).toBeGreaterThan(0);
  expect(owners.every((owner) => owner === checkin.reader)).toBe(true);
  const card = (page: Page) => show(page).querySelector("#open-work")?.textContent ?? "";
  expect(card(pages.ready)).not.toContain(checkin.reader);
  const other = card({ ...pages.ready, checkin: { ...checkin, reader: "someone@example.com" } });
  expect(other).toContain(checkin.reader);
});

test("a Done figure whose counts are both unknown shows no period, so the window start never reads as a checkpoint", () => {
  const unknown = show(pages.experiments);
  expect(times(kpi(unknown, "Done since the checkpoint"))).toEqual([]);
  expect(times(kpi(unknown, "Not merged"))).toEqual([]);
  expect(times(kpi(unknown, "Open work"))).toEqual([]);
  const { checkin } = pages.ready;
  expect(times(kpi(show(pages.ready), "Done since the checkpoint"))).toEqual([
    checkin.checkpoint.at,
    checkin.asOf,
  ]);
});

// Fails if the chart's values or its accessible name write a count of 1,000 or more without the
// thousands separator that the line above the chart has.
test("the chart's values and its name format counts of 1,000 or more", async () => {
  const { overview } = pages.ready;
  const history = overview.work.history ?? expect.unreachable();
  const points = history.points.map((point) => ({
    ...point,
    done: 1_234,
    total: 2_345,
    unknown: 1_001,
  }));
  const container = show({
    ...pages.ready,
    overview: { ...overview, work: { ...overview.work, history: { ...history, points } } },
  });
  const values = [...container.querySelectorAll("[data-chart-values] li")].map(
    (item) => item.textContent ?? ""
  );
  expect(values).toHaveLength(points.length);
  for (const value of values) expect(value).toEndWith(": 1,234 done of 2,345 · 1,001 unknown");
  const chart = await within(container).findByRole("img", {
    name: /^Recorded issue states across the window/,
  });
  expect(chart.getAttribute("aria-label")).toBe(
    "Recorded issue states across the window, ending with 1,234 known done of 2,345."
  );
});

test("the chart's values give each point's time to the minute with its full time as the title", () => {
  const container = show(pages.ready);
  const points = pages.ready.overview.work.history?.points ?? expect.unreachable();
  const list = [...container.querySelectorAll("[data-chart-values] li")].map((item) =>
    item.querySelector("time")
  );
  expect(list.map((time) => time?.getAttribute("dateTime"))).toEqual(points.map(({ at }) => at));
  for (const time of list) expect(time?.getAttribute("title")).toMatch(/\d\d:\d\d:\d\d UTC$/);
});

const sentence = /(?<=[.!?])\s+(?=[A-Z0-9])/;
const gapsSeen = new Map<string, string[]>();

// One row per page: each row renders its page once, the costly step of the check.
test.each(Object.keys(pages))(
  "each gap of a partial figure appears once on the %s page, in the line under the figures, unless an unknown figure gives it as its reason",
  (name) => {
    const page = pages[name as keyof typeof pages];
    const seen: string[] = [];
    const container = show(page);
    for (const panel of container.querySelectorAll(".coverage")) panel.remove();
    const text = container.textContent ?? "";
    const gaps = container.querySelector("[data-gaps]")?.textContent ?? "";
    const shown = Object.entries(claimsOf(page))
      .filter(([figure]) => rendered(container, figure) > 0)
      .map(([, claim]) => claim);
    const reasons = shown.flatMap(({ state, detail }) =>
      state === "unknown" && detail ? [detail] : []
    );
    for (const { state, detail } of shown)
      for (const gap of state === "partial" && detail ? detail.split(sentence) : []) {
        if (reasons.some((reason) => reason.includes(gap))) continue;
        seen.push(gap);
        expect([name, gap, text.split(gap).length - 1]).toEqual([name, gap, 1]);
        expect([name, gap, gaps.includes(gap)]).toEqual([name, gap, true]);
      }
    gapsSeen.set(name, seen);
  }
);

// Reads what the rows above saw, so it fails when they did not all run before it.
test("the rows of each page check more than three gaps, among them each gap that the loading pull requests share", () => {
  expect([...gapsSeen.keys()]).toEqual(Object.keys(pages));
  const seen = [...gapsSeen.values()].flat();
  const loading = pages.pullsLoading.checkin.claims;
  const shared = loading.merged.detail ?? expect.unreachable();
  expect(
    [loading.openPulls, loading.doneThrough, loading.notMergedThrough].map(({ detail }) =>
      detail?.includes(shared)
    )
  ).toEqual([true, true, true]);
  for (const gap of shared.split(sentence)) expect(seen).toContain(gap);
  expect(new Set(seen).size).toBeGreaterThan(3);
});
