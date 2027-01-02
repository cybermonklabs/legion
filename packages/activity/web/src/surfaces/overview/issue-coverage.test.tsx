import { expect, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { type Checkin, checkinSchema } from "../../../../server/surfaces/overview/checkin/contract";
import { claimsFor } from "../../../../server/surfaces/overview/claims";
import {
  fixtureCut,
  fixtureSince,
  type OverviewFixture,
  overviewFixture,
} from "../../../../server/surfaces/overview/claims-fixture";
import { type Overview, overviewSchema } from "../../../../server/surfaces/overview/contract";
import type { Coverage, Selection } from "../../../../shared/contract";
import { unverifiedIssueSnapshotsReason } from "../../../../shared/issue-coverage";
import { registerDom } from "../../../test/dom";

/**
 * What the Overview page shows for each figure that counts the selection's issues: a number only
 * when the issue-snapshot receipt proves it or when it is a recorded positive count, and otherwise
 * "Unknown" with the reason beside it, never a 0.
 */

type Page = { overview: Overview; checkin: Checkin | undefined; selection: Selection };
const partialReason = "Some issue snapshots could not be read from the store.";
const missingLinksReason =
  "3 issues in the read model have no retained snapshot. Their titles, states, and ancestors are unknown.";
const loopReason =
  "2 issues in the read model have parents that never reach a top-level issue, because the parents that the snapshots read say run into a loop. Their ancestors are unknown.";
const selfParentReason =
  "1 issue in the read model has parents that never reach a top-level issue, because the parents that the snapshots read say run into a loop. Its ancestors are unknown.";

async function read(f: OverviewFixture, root: string): Promise<Page> {
  const query = { root, since: fixtureSince };
  const overview = overviewSchema.parse((await f.get("/api/overview", query)).body);
  const checkin = checkinSchema.parse(
    (await f.get("/api/overview/checkin", query, { "Activity-Build-Observation": "1" })).body
  );
  return {
    overview,
    checkin,
    selection: { scope: overview.receipt.scope, window: overview.receipt.window },
  };
}

const pages = await (async () => {
  // The issue-snapshot receipt alone proves the tree when the refresh reads no authorized tree.
  const base = await overviewFixture(":memory:", { urgent: ["DEMO-6"], authorizedTree: false });
  const missing = await overviewFixture(":memory:", {
    urgent: ["DEMO-6"],
    unlinked: ["DEMO-2", "DEMO-3", "DEMO-6"],
    authorizedTree: false,
  });
  // DEMO-2 (blocked) and DEMO-3 (done) name each other as parent; DEMO-6 (should move) names itself.
  const cycle = await overviewFixture(":memory:", {
    urgent: ["DEMO-6"],
    parents: { "DEMO-2": ["DEMO-3", "DEMO-2", "DEMO-3"], "DEMO-3": ["DEMO-2", "DEMO-3", "DEMO-2"] },
  });
  const selfParent = await overviewFixture(":memory:", {
    urgent: ["DEMO-6"],
    parents: { "DEMO-6": ["DEMO-6", "DEMO-6"] },
  });
  const receipt = (change: string, ...values: (string | number)[]) => {
    base.db.run(change, values);
    return () =>
      base.db.run(
        `DELETE FROM coverage WHERE source = 'issue snapshots';
        INSERT INTO coverage (source, host, through, state, detail, complete_through)
          VALUES ('issue snapshots', NULL, ${fixtureCut.to}, 'complete', NULL, ${fixtureCut.to})`
      );
  };
  try {
    const populated = await read(base, "DEMO-1");
    const provedEmpty = await read(base, "DEMO-99");
    const provedOpen = await read(base, "DEMO-6");
    let restore = receipt("DELETE FROM coverage WHERE source = 'issue snapshots'");
    const absent = await read(base, "DEMO-99");
    restore();
    restore = receipt(
      `UPDATE coverage SET state = 'partial', through = NULL, complete_through = NULL, detail = ?
        WHERE source = 'issue snapshots'`,
      partialReason
    );
    const partial = await read(base, "DEMO-99");
    const partialOpen = await read(base, "DEMO-6");
    // The populated root under the same partial receipt: an issue gap alone.
    const partialRoot = await read(base, "DEMO-1");
    restore();
    // The merge of DEMO-3 loses its credit, so the merge count is unknown beside the issues done.
    const credit = base.db.query("SELECT * FROM pulls_credit WHERE number = 11").all() as Record<
      string,
      string | number | null
    >[];
    base.db.run("DELETE FROM pulls_credit WHERE number = 11");
    const mergeUnknown = await read(base, "DEMO-3");
    for (const row of credit)
      base.db.run(
        `INSERT INTO pulls_credit (${Object.keys(row).join(", ")})
          VALUES (${Object.keys(row)
            .map(() => "?")
            .join(", ")})`,
        Object.values(row)
      );
    // Every snapshot and the receipt stay; the links that place DEMO-2, DEMO-3 and DEMO-6 under
    // DEMO-1 are gone, so the read finds that the parents disagree with the links.
    base.db.run(
      "DELETE FROM issue_ancestors WHERE ancestor = 'DEMO-1' AND issue_key IN ('DEMO-2', 'DEMO-3', 'DEMO-6')"
    );
    const detached = await read(base, "DEMO-1");
    return {
      populated,
      provedEmpty,
      provedOpen,
      absent,
      partial,
      partialOpen,
      partialRoot,
      missingLinks: await read(missing, "DEMO-1"),
      mergeUnknown,
      detached,
      cycle: await read(cycle, "DEMO-1"),
      selfParent: await read(selfParent, "DEMO-1"),
    };
  } finally {
    base.close();
    missing.close();
    cycle.close();
    selfParent.close();
  }
})();

const { render, within, waitFor } = await registerDom("http://activity.test/");
// React DOM checks for a document when it loads, so the page loads after the registration.
const { OverviewPage } = await import("./page");
// ECharts reads its environment when it loads, and the page's chart must find the same module in
// the same window, so it also loads after `registerDom`.
const { getInstanceByDom } = await import("echarts/core");

function show({ overview, checkin, selection }: Page) {
  const { container } = render(
    <QueryClientProvider client={new QueryClient()}>
      <OverviewPage
        overview={overview}
        checkin={checkin}
        checkinError={null}
        selection={selection}
        since={fixtureSince}
        observedAt={null}
        apply={() => undefined}
        reload={() => undefined}
      />
    </QueryClientProvider>
  );
  return container;
}

const kpi = (container: HTMLElement, label: string) =>
  [...container.querySelectorAll<HTMLElement>(".overview-kpi")].find(
    (node) => node.querySelector("dt")?.textContent === label
  ) ?? expect.unreachable();
const card = (container: HTMLElement, name: string) =>
  within(container).getByRole("region", { name });
const text = (node: Element | null | undefined) => node?.textContent ?? "";

/** The text of each issue figure on the page, for one table of expectations per state. */
function issueFigures(container: HTMLElement) {
  return {
    headline: text(container.querySelector('[data-figure="issues"]')),
    openWork: text(kpi(container, "Open work").querySelector("dd strong")),
    shouldMove: text(kpi(container, "Should move, does not").querySelector("dd strong")),
    shouldMoveCard: text(card(container, "Should move, does not")),
    series: text(card(container, "Scope and completions")),
    done: text(
      kpi(container, "Done since the checkpoint").querySelector('[data-figure="finished"]')
    ),
    records: text(card(container, "Changes since the checkpoint")),
  };
}

const emptyStates =
  /No completion history|Nothing of these priorities|No open issues|No changes recorded|No decision requests|No earlier summary/;

/**
 * No figure of the page is a 0 or an empty-state sentence, and the page states `reason`: each
 * figure is a recorded lower bound or "Unknown" with the reason. The chart's table of earlier
 * points is left out: a partial series keeps its recorded points, and its claim states the gap.
 */
function expectNoBareZero(container: HTMLElement, reason: string) {
  for (const [figure, whole] of Object.entries(issueFigures(container))) {
    const shown = whole.split("Read chart values")[0] ?? "";
    expect([figure, /\b0\b/.test(shown)]).toEqual([figure, false]);
    expect([figure, emptyStates.test(shown)]).toEqual([figure, false]);
  }
  expect(container.textContent).toContain(reason);
}

for (const [state, reason] of [
  ["an absent receipt", unverifiedIssueSnapshotsReason],
  ["a partial receipt", partialReason],
] as const) {
  test(`an empty root with ${state} shows each issue figure as unknown with its reason`, () => {
    const page = state === "an absent receipt" ? pages.absent : pages.partial;
    const figures = issueFigures(show(page));
    expect(figures.headline).toBe(`Unknown issue count${reason}`);
    expect(figures.openWork).toBe(`Unknown${reason}`);
    expect(figures.shouldMove).toBe(`Unknown${reason}`);
    expect(figures.series).toBe(`Scope and completionsUnknown${reason}`);
    expect(figures.done).toBe(`Unknown count of issues done${reason}`);
    // The card a reader reaches by the summary's link states the reason too.
    expect(figures.shouldMoveCard).toEndWith(`Unknown${reason}`);
    expect(figures.records).toEndWith(`Unknown${reason}`);
    for (const figure of Object.values(figures)) {
      expect(figure).not.toMatch(/\b0\b/);
      expect(figure).not.toMatch(emptyStates);
    }
  });
}

test("a missing ancestry link shows each figure that dropped to 0 as unknown with its reason", () => {
  const container = show(pages.missingLinks);
  const figures = issueFigures(container);
  // The recorded counts stay as lower bounds, each marked "recorded".
  expect(figures.headline).toMatch(/^2 issues recorded at /);
  expect(figures.openWork).toBe(
    `1 open issue recorded with activity, blocked count unknown${missingLinksReason}`
  );
  expect(figures.shouldMove).toBe(`Unknown${missingLinksReason}`);
  expect(figures.shouldMoveCard).not.toMatch(/Nothing of these priorities/);
  expect(figures.series).toBe(`Scope and completionsUnknown${missingLinksReason}`);
  expect(figures.done).toBe(`Unknown count of issues done${missingLinksReason}`);
  // The unknown figures state the reason, so the page's gaps line does not repeat it.
  expect(text(container.querySelector("[data-gaps]"))).not.toContain(missingLinksReason);
});

test("a recorded open issue under a partial receipt keeps its count and shows blocked as unknown", () => {
  const figures = issueFigures(show(pages.partialOpen));
  expect(figures.headline).toMatch(/^1 issue recorded at /);
  expect(figures.openWork).toBe(
    `1 open issue recorded with activity, blocked count unknown${partialReason}`
  );
  expect(issueFigures(show(pages.provedOpen)).openWork).toBe(
    "1 open issue with recorded activity, 0 blocked"
  );
});

test("a proved empty root shows each issue figure as 0 and the empty-state text", () => {
  const figures = issueFigures(show(pages.provedEmpty));
  expect(figures.headline).toMatch(/^0 issues at /);
  expect(figures.openWork).toBe("0 open issues with recorded activity, 0 blocked");
  expect(figures.shouldMove).toBe("0 critical or high issues nobody moves");
  expect(figures.shouldMoveCard).toContain("Nothing of these priorities is standing still.");
  expect(figures.series).toContain("No completion history for this selection");
  expect(figures.done).toBe("0 issues done");
  expect(figures.records).toContain("Changes 0No changes recorded after this checkpoint");
  expect(figures.records).toContain("Decisions in comments 0");
  expect(figures.records).toContain("No earlier summary recorded");
});

test("a populated root shows each recorded number in the singular where it is 1", () => {
  const container = show(pages.populated);
  const figures = issueFigures(container);
  expect(figures.headline).toMatch(/^5 issues at /);
  expect(figures.openWork).toBe("3 open issues with recorded activity, 1 blocked");
  expect(figures.shouldMove).toBe("1 critical or high issue nobody moves");
  expect(figures.series).toMatch(/^Scope and completions1 done of \d+ in scope at /);
  expect(figures.done).toBe("1 issue done");
  expect(figures.records).toContain("Changes 4");
  expect(figures.records).toContain("Decisions in comments 1");
  expect(container.querySelector("[data-unknown-states]")?.textContent).toMatch(
    /^State unknown for 1 issue\. The list leaves out those with no Dispatch record by /
  );
  // "State unknown for 1" in the chart is one issue's state, not a figure without a receipt.
  for (const figure of Object.values(figures)) expect(figure).not.toMatch(/Unknown|count unknown/);
});

/** The populated page with its unknown-state count and its shown open issues replaced. */
function withOpenWork(unknown: number, statuses: readonly boolean[]): Page {
  const { overview } = pages.populated;
  const { work } = overview;
  const template = work.issues.rows.find(({ status }) => status !== null) ?? expect.unreachable();
  const rows = statuses.map((known, n) => ({
    ...template,
    key: `DEMO-${100 + n}`,
    group: "in_progress" as const,
    status: known ? template.status : null,
  }));
  const counts = work.counts ?? expect.unreachable();
  return {
    ...pages.populated,
    overview: {
      ...overview,
      work: { ...work, counts: { ...counts, unknown }, issues: { ...work.issues, rows } },
    },
  };
}

for (const [unknown, statuses, unknownNote, statusNote] of [
  [0, [true, true], null, null],
  [
    2,
    [false, true],
    "State unknown for 2 issues.",
    "No status is recorded for 1 of the 2 issues shown.",
  ],
  [
    1000,
    [false, false, true],
    "State unknown for 1,000 issues.",
    "No status is recorded for 2 of the 3 issues shown.",
  ],
] as const) {
  test(`the Open work notes use the plural for ${unknown} unknown states and ${statuses.length} issues shown`, () => {
    const openWork = card(show(withOpenWork(unknown, statuses)), "Open work");
    const unknownText = openWork.querySelector("[data-unknown-states]")?.textContent ?? null;
    if (unknownNote === null) expect(unknownText).toBeNull();
    else
      expect(unknownText).toStartWith(
        `${unknownNote} The list leaves out those with no Dispatch record by `
      );
    expect(openWork.querySelector("[data-no-status]")?.textContent ?? null).toBe(statusNote);
  });
}

test("an unknown merge count ends its line, so the issues done follow with no stray comma", () => {
  const done = kpi(show(pages.mergeUnknown), "Done since the checkpoint");
  const merged = done.querySelector('[data-figure="merged"]');
  expect(merged?.getAttribute("data-claim")).toBe("unknown");
  expect(merged?.nextSibling?.nodeName).toBe("BR");
  expect(text(done.querySelector("dd strong"))).not.toMatch(/,\s*\d+ issues? done/);
  expect(text(done.querySelector('[data-figure="finished"]'))).toBe("1 issue done");
  // A known merge count keeps the comma.
  const known = kpi(show(pages.populated), "Done since the checkpoint");
  // The populated merge count is partial, so it reads as recorded.
  expect(text(known.querySelector("dd strong"))).toMatch(
    /^\d+ pull requests? recorded as merged, 1 issue done$/
  );
});

test("issues detached from their root's ancestor links show each figure as unknown or a lower bound with the reason", () => {
  const reason =
    "3 issues whose parent is in this selection are not placed under it in the read model. Activity cannot verify which issues belong to this selection.";
  const container = show(pages.detached);
  const figures = issueFigures(container);
  // The headline keeps its recorded count as a lower bound: its claim is partial, and the reason
  // stands beside the figures below that state it.
  expect(figures.headline).toMatch(/^2 issues recorded at /);
  expect(container.querySelector('[data-figure="issues"]')?.getAttribute("data-claim")).toBe(
    "partial"
  );
  expect(figures.openWork).toBe(
    `1 open issue recorded with activity, blocked count unknown${reason}`
  );
  expect(figures.shouldMove).toBe(`Unknown${reason}`);
  expect(figures.shouldMoveCard).not.toMatch(/Nothing of these priorities/);
  expect(figures.series).toBe(`Scope and completionsUnknown${reason}`);
  expect(figures.done).toBe(`Unknown count of issues done${reason}`);
  expect(figures.records).toEndWith(`Unknown${reason}`);
  expect(figures.shouldMoveCard).toEndWith(`Unknown${reason}`);
  expectNoBareZero(container, reason);
});

for (const [loop, state, reason] of [
  ["a parent cycle", "cycle", loopReason],
  ["an issue that names itself as parent", "selfParent", selfParentReason],
] as const) {
  test(`${loop} shows each figure that loses its issues as unknown or a lower bound with the reason`, () => {
    const container = show(pages[state]);
    expect(text(container.querySelector('[data-figure="issues"]'))).toMatch(
      /^\d+ issues? recorded at /
    );
    expect(container.querySelector('[data-figure="issues"]')?.getAttribute("data-claim")).toBe(
      "partial"
    );
    expectNoBareZero(container, reason);
  });
}

test("a completion point no receipt proves reads as unknown with the reason, never 0", () => {
  const series = show(pages.selfParent).querySelector('[data-figure="series"]');
  const rows = [...(series?.querySelectorAll("[data-chart-values] li") ?? [])].map(text);
  expect(rows.length).toBeGreaterThan(1);
  expect(rows.filter((row) => /: 0 done\b|\bof 0\b/.test(row))).toEqual([]);
  expect(rows.some((row) => /: done count unknown of \d+/.test(row))).toBe(true);
  expect(text(series?.querySelector("[data-unproved-points] .overview-gap"))).toBe(
    selfParentReason
  );
  expect(text(series?.querySelector("p"))).toMatch(/^1 done of \d+ in scope recorded at /);
  // A complete receipt proves the populated root's points, so its 0 points stay, with no reason.
  const proved = show(pages.populated).querySelector('[data-figure="series"]');
  const provedRows = [...(proved?.querySelectorAll("[data-chart-values] li") ?? [])].map(text);
  expect(provedRows.some((row) => /: 0 done of \d+/.test(row))).toBe(true);
  expect(provedRows.filter((row) => /unknown of/.test(row))).toEqual([]);
  expect(proved?.querySelector("[data-unproved-points]")).toBeNull();
});

for (const [count, words] of [
  [1, "Done count unknown at 1 point, where the line breaks."],
  [2, "Done count unknown at 2 points, where the line breaks."],
] as const)
  test(`the note under the chart uses the plural for ${count} points no receipt proves`, () => {
    const { overview } = pages.selfParent;
    const history = overview.work.history ?? expect.unreachable();
    const unproved = history.points.filter(({ done }) => done === null);
    expect(unproved.length).toBeGreaterThan(1);
    const points = [...unproved.slice(0, count), history.points.at(-1) ?? expect.unreachable()];
    const container = show({
      ...pages.selfParent,
      overview: { ...overview, work: { ...overview.work, history: { ...history, points } } },
    });
    const note = container.querySelector(`[data-unproved-points="${count}"]`);
    expect(text(note)).toBe(`${words}${selfParentReason}`);
  });

/** The populated page with the given check-in fields replaced. */
const withCheckin = (checkin: Partial<Checkin>): Page => ({
  ...pages.populated,
  checkin: { ...(pages.populated.checkin ?? expect.unreachable()), ...checkin },
});
const complete = pages.populated.overview.claims.issues;

for (const [count, words] of [
  [1, "1 merge live"],
  [2, "2 merges live"],
] as const)
  test(`the production line uses the plural for ${count} merges live`, () => {
    const page = withCheckin({
      claims: { ...(pages.populated.checkin ?? expect.unreachable()).claims, production: complete },
      production: {
        inProduction: count,
        partly: 0,
        waiting: 1,
        notKnown: 0,
        reasons: [],
        repositories: [],
        newestDeployAt: null,
      },
    });
    const line = text(show(page).querySelector('[data-figure="production"]'));
    expect(line).toStartWith(`${words}, 0 partly, 1 waiting for a deploy`);
  });

for (const [total, state, words] of [
  [1, "complete", "Show all 1 issue"],
  [2, "complete", "Show all 2 issues"],
  [1, "partial", "Show all 1 recorded issue"],
  [2, "partial", "Show all 2 recorded issues"],
] as const)
  test(`the issue rows' button uses the plural for ${total} issues, recorded under a ${state} claim`, () => {
    const checkin = pages.populated.checkin ?? expect.unreachable();
    // The rows are the issues done or merged, so their claim is the line's and both counts'.
    const claims = Object.fromEntries(
      (["doneThrough", "finished", "merged"] as const).map((figure) => [
        figure,
        { ...checkin.claims[figure], state, detail: state === "partial" ? partialReason : null },
      ])
    );
    const page = withCheckin({
      claims: { ...checkin.claims, ...claims },
      doneByIssue: { ...(checkin.doneByIssue ?? expect.unreachable()), next: "next-page", total },
    });
    const rows = card(show(page), "What the agents worked on since the checkpoint");
    expect(within(rows).getByRole("button", { name: /^Show all/ }).textContent).toBe(words);
  });

test("under an issue gap alone the issue rows read recorded, as the counts that bound them do", () => {
  const current = { state: "current", observed: fixtureCut.to, completeFrom: null } as const;
  // Every source is current and every pull request credit is held: the issue gap is the only gap.
  const gapClaims = claimsFor(
    {
      sessions: current,
      overview: current,
      pulls: current,
      deploys: current,
      hours: current,
      hosts: [],
      refreshError: null,
      pullsRead: { coverage: [], counts: { open: 1, merged: 1 } },
      issueGap: partialReason,
    },
    { experiments: false, from: fixtureCut.from, to: fixtureCut.to }
  );
  const { finished, merged, doneThrough } = gapClaims;
  // The gap reaches the issues done and the merges, not the line's read times.
  expect([finished.state, merged.state, doneThrough.state]).toEqual([
    "partial",
    "partial",
    "complete",
  ]);
  const checkin = pages.populated.checkin ?? expect.unreachable();
  const done = checkin.doneByIssue ?? expect.unreachable();
  const page = withCheckin({
    claims: { ...checkin.claims, finished, merged, doneThrough },
    doneByIssue: { ...done, next: "next-page", total: 2 },
  });
  const rows = card(show(page), "What the agents worked on since the checkpoint");
  const more = within(rows).getByRole("button", { name: /^Show all/ });
  expect(more.textContent).toBe("Show all 2 recorded issues");
  expect(more.closest("[data-count-claim]")?.getAttribute("data-count-claim")).toBe("partial");
  expect(rows.querySelector('[data-figure="issueRows"]')?.getAttribute("data-claim")).toBe(
    "partial"
  );
});

for (const figure of ["finished", "merged"] as const)
  test(`the issue rows read recorded when only the ${figure} count is partial`, () => {
    const checkin = pages.populated.checkin ?? expect.unreachable();
    const claims = Object.fromEntries(
      (["doneThrough", "finished", "merged"] as const).map((name) => [
        name,
        name === figure
          ? { ...checkin.claims[name], state: "partial", detail: partialReason }
          : { ...checkin.claims[name], state: "complete", detail: null },
      ])
    );
    const page = withCheckin({
      claims: { ...checkin.claims, ...claims },
      doneByIssue: {
        ...(checkin.doneByIssue ?? expect.unreachable()),
        next: "next-page",
        total: 2,
      },
    });
    const rows = card(show(page), "What the agents worked on since the checkpoint");
    const more = within(rows).getByRole("button", { name: /^Show all/ });
    expect([
      more.textContent,
      more.closest("[data-count-claim]")?.getAttribute("data-count-claim"),
    ]).toEqual(["Show all 2 recorded issues", "partial"]);
  });

test("under a partial receipt the tree hours' reason stands once, in the line under the cards", () => {
  const page = pages.partialRoot;
  const checkin = page.checkin ?? expect.unreachable();
  expect([checkin.claims.agentHours.state, checkin.claims.agentHours.detail]).toEqual([
    "partial",
    partialReason,
  ]);
  const container = show(page);
  expect(text(container.querySelector("[data-gaps]"))).toContain(partialReason);
  // The line under the cards already states the receipt's reason, so the hours do not repeat it.
  expect([...container.querySelectorAll("[data-hours-gap]")].map(text)).toEqual([]);
});

for (const [sessions, words] of [
  [1, "1 session in the selected experiments"],
  [2, "2 sessions in the selected experiments"],
] as const)
  test(`the experiment session count uses the plural for ${sessions} sessions`, () => {
    const { overview } = pages.populated;
    const page: Page = {
      selection: { ...pages.populated.selection, scope: { kind: "experiments", ids: ["exp-a"] } },
      checkin: undefined,
      overview: {
        ...overview,
        receipt: { ...overview.receipt, scope: { kind: "experiments", ids: ["exp-a"] } },
        claims: { ...overview.claims, sessions: complete },
        activity: { ...overview.activity, linkedSessions: sessions },
      },
    };
    expect(text(show(page).querySelector('[data-figure="sessions"]'))).toStartWith(`${words}, `);
  });

test("a partial records claim shows each section whose count is null as unknown with the reason", () => {
  const populated = pages.populated.checkin ?? expect.unreachable();
  const counts = populated.counts ?? expect.unreachable();
  const records = { ...populated.claims.records, state: "partial" as const, detail: partialReason };
  const empty = { rows: [], next: null };
  const sections = (checkin: Partial<Checkin>) => {
    const card_ = card(
      show(withCheckin({ claims: { ...populated.claims, records }, ...checkin })),
      "Changes since the checkpoint"
    );
    return Object.fromEntries(
      ["Changes", "Decisions in comments", "Earlier summaries"].map((name) => [
        name,
        text(within(card_).getByRole("region", { name })),
      ])
    );
  };
  const notes =
    "These requests appear in comments. This list does not say whether anyone answered them.";
  // 4 changes are recorded; no receipt proves the 0 decisions and 0 summaries.
  const decisionsUnknown = sections({
    counts: { ...counts, decisions: null, summaries: null },
    decisions: empty,
    summaries: empty,
  });
  expect(decisionsUnknown.Changes).toStartWith("Changes 4 recorded");
  expect(decisionsUnknown["Decisions in comments"]).toBe(
    `Decisions in comments${notes}Unknown${partialReason}`
  );
  expect(decisionsUnknown["Earlier summaries"]).toBe(`Earlier summariesUnknown${partialReason}`);
  // No receipt proves the 0 changes; the recorded decision stays.
  const changesUnknown = sections({ counts: { ...counts, changes: null }, changes: empty });
  expect(changesUnknown.Changes).toBe(`ChangesUnknown${partialReason}`);
  expect(changesUnknown["Decisions in comments"]).toStartWith("Decisions in comments 1 recorded");
});

/** The data of each series the completion chart draws, once it has drawn. */
async function chartSeries(page: Page) {
  const container = show(page);
  const option = await waitFor(() => {
    const host = container.querySelector<HTMLElement>('[data-figure="series"] [role="img"]');
    const chart = host && getInstanceByDom(host);
    if (!chart) throw new Error("The completion chart has not drawn yet.");
    return chart.getOption() as { series: { name: string; data: (number | null)[] }[] };
  });
  return Object.fromEntries(option.series.map(({ name, data }) => [name, data]));
}

test("the chart breaks its Done line at each point no receipt proves, and draws a proved 0", async () => {
  const unproved = await chartSeries(pages.selfParent);
  const points = pages.selfParent.overview.work.history?.points ?? expect.unreachable();
  expect(unproved.Done).toEqual(points.map(({ done }) => done));
  expect(unproved.Done).toContain(null);
  expect(unproved.Done).not.toContain(0);
  const proved = await chartSeries(pages.populated);
  expect(proved.Done).toContain(0);
  expect(proved.Done).not.toContain(null);
});

test("the chart's tooltip and label read recorded under a partial series claim, and a null reads unknown", async () => {
  const { overview } = pages.populated;
  const history = overview.work.history ?? expect.unreachable();
  const point = history.points.at(-1) ?? expect.unreachable();
  const read = async (series: Coverage) => {
    const points = [
      { ...point, at: "2026-12-23T09:00:00.000Z", done: null, total: 4, unknown: 0 },
      { ...point, done: 1, total: 4, unknown: 1 },
    ];
    const work = { ...overview.work, history: { ...history, points } };
    const container = show({
      ...pages.populated,
      overview: { ...overview, work: { ...work, claims: { ...work.claims, series } } },
    });
    return waitFor(() => {
      const host = container.querySelector<HTMLElement>('[data-figure="series"] [role="img"]');
      const chart = host && getInstanceByDom(host);
      if (!host || !chart) throw new Error("The completion chart has not drawn yet.");
      const { tooltip } = chart.getOption() as {
        tooltip: { valueFormatter?: (value: number | null) => string }[];
      };
      const format = tooltip[0]?.valueFormatter;
      if (!format) throw new Error("The tooltip has no value formatter.");
      return { label: host.getAttribute("aria-label"), values: [format(1), format(null)] };
    });
  };
  expect(await read({ ...complete, state: "partial", detail: partialReason })).toEqual({
    label: "Recorded issue states across the window, ending with 1 done of 4 recorded.",
    values: ["1 recorded", "unknown"],
  });
  expect(await read(complete)).toEqual({
    label: "Recorded issue states across the window, ending with 1 done of 4.",
    values: ["1", "unknown"],
  });
});

test("the chart's tooltip follows a new series claim that comes with the same points", async () => {
  const { overview } = pages.populated;
  const history = overview.work.history ?? expect.unreachable();
  // A refetch whose points did not change keeps the same points object, so only the claim moves.
  const view = (series: Coverage) => (
    <QueryClientProvider client={new QueryClient()}>
      <OverviewPage
        overview={{
          ...overview,
          work: { ...overview.work, history, claims: { ...overview.work.claims, series } },
        }}
        checkin={pages.populated.checkin}
        checkinError={null}
        selection={pages.populated.selection}
        since={fixtureSince}
        observedAt={null}
        apply={() => undefined}
        reload={() => undefined}
      />
    </QueryClientProvider>
  );
  const { container, rerender } = render(
    view({ ...complete, state: "partial", detail: partialReason })
  );
  const tooltipOfOne = (expected: string) =>
    waitFor(() => {
      const host = container.querySelector<HTMLElement>('[data-figure="series"] [role="img"]');
      const chart = host && getInstanceByDom(host);
      if (!chart) throw new Error("The completion chart has not drawn yet.");
      const { tooltip } = chart.getOption() as {
        tooltip: { valueFormatter?: (value: number | null) => string }[];
      };
      expect(tooltip[0]?.valueFormatter?.(1)).toBe(expected);
    });
  await tooltipOfOne("1 recorded");
  rerender(view(complete));
  await tooltipOfOne("1");
});

/**
 * The figures of DEMO-3's row and of the Not merged card's reasons, with the row's agent time
 * set to 1.5 hours and one open pull request of the card's first reason added to the row, so
 * that each page shows an hours figure and an open line in the row.
 */
function rowFigures(page: Page) {
  const checkin = page.checkin ?? expect.unreachable();
  const done = checkin.doneByIssue ?? expect.unreachable();
  const { reason, label } = checkin.notMerged?.groups[0] ?? expect.unreachable();
  const container = show({
    ...page,
    checkin: {
      ...checkin,
      doneByIssue: {
        ...done,
        rows: done.rows.map((row) => ({
          ...row,
          agentMs: 5_400_000,
          openByReason: [{ reason, label, count: 1 }],
        })),
      },
    },
  });
  return {
    label,
    row: text(container.querySelector('[data-done-issue="DEMO-3"] > p.overview-meta')),
    open: text(container.querySelector('[data-row-open="DEMO-3"]')),
    reasons: [...kpi(container, "Not merged").querySelectorAll(".overview-reasons li")].map(text),
  };
}

test("each positive figure of a partial claim is marked recorded, a lower bound", () => {
  const container = show(pages.selfParent);
  const figures = issueFigures(container);
  expect(figures.headline).toMatch(/^4 issues recorded at /);
  expect(figures.openWork).toBe("2 open issues recorded with activity, 1 recorded as blocked");
  expect(figures.done).toBe("1 issue recorded as done");
  expect(figures.series).toMatch(/^Scope and completions1 done of 4 in scope recorded at /);
  expect(figures.records).toContain("Changes 4 recorded");
  expect(figures.records).toContain("Decisions in comments 1 recorded");
  // A tree's row and the reasons the open pull requests wait are figures of partial claims too.
  const { claims } = pages.selfParent.checkin ?? expect.unreachable();
  expect([claims.merged.state, claims.agentHours.state, claims.openPulls.state]).toEqual([
    "partial",
    "partial",
    "partial",
  ]);
  const rows = rowFigures(pages.selfParent);
  expect(rows.row).toContain("done · 1 pull request recorded as merged · newest ");
  expect(rows.row).toEndWith(" · 1.5 agent hours recorded");
  expect(rows.open).toBe(`Open: ${rows.label} 1 recorded`);
  expect(rows.reasons).not.toEqual([]);
  for (const reason of rows.reasons) expect(reason).toMatch(/ \d+ recorded$/);
  // The same figures under a complete receipt carry no mark. The fixture's store cannot verify
  // its pull request credits, so the control also makes the merge and open claims complete.
  const proved = issueFigures(show(pages.populated));
  for (const figure of Object.values(proved)) expect(figure).not.toMatch(/\brecorded (at|as)\b/);
  expect(proved.records).not.toContain("recorded");
  const populatedClaims = (pages.populated.checkin ?? expect.unreachable()).claims;
  expect(populatedClaims.agentHours.state).toBe("complete");
  const provedRows = rowFigures(
    withCheckin({ claims: { ...populatedClaims, merged: complete, openPulls: complete } })
  );
  expect(provedRows.row).toContain("done · 1 merged pull request · newest ");
  expect(provedRows.row).toEndWith(" · 1.5 agent hours");
  expect(provedRows.open).toBe(`Open: ${provedRows.label} 1`);
  expect(provedRows.reasons.length).toBe(rows.reasons.length);
  for (const reason of provedRows.reasons) expect(reason).toMatch(/ \d+$/);
});

test("each row and reason figure reads recorded by its own claim alone", () => {
  const claims = (pages.populated.checkin ?? expect.unreachable()).claims;
  const partialClaim = { ...complete, state: "partial" as const, detail: partialReason };
  const read = (partialOne: "merged" | "agentHours" | "openPulls" | null) => {
    const rows = rowFigures(
      withCheckin({
        claims: {
          ...claims,
          merged: complete,
          agentHours: complete,
          openPulls: complete,
          ...(partialOne ? { [partialOne]: partialClaim } : {}),
        },
      })
    );
    return {
      merges: rows.row.includes("recorded as merged"),
      hours: rows.row.endsWith("agent hours recorded"),
      open: rows.open.endsWith(" recorded"),
      reasons:
        rows.reasons.length > 0 && rows.reasons.every((reason) => reason.endsWith(" recorded")),
    };
  };
  const none = { merges: false, hours: false, open: false, reasons: false };
  expect(read(null)).toEqual(none);
  expect(read("merged")).toEqual({ ...none, merges: true });
  expect(read("agentHours")).toEqual({ ...none, hours: true });
  // The open counts of a row and the Not merged reasons both count the open pull requests.
  expect(read("openPulls")).toEqual({ ...none, open: true, reasons: true });
});

test("the unknown states, the Show all buttons and the unknown pull requests read recorded under a partial claim", () => {
  const { overview } = pages.populated;
  const checkin = pages.populated.checkin ?? expect.unreachable();
  const partialClaim = { ...complete, state: "partial" as const, detail: partialReason };
  const page = (claim: Coverage): Page => ({
    ...pages.populated,
    overview: {
      ...overview,
      work: {
        ...overview.work,
        counts: { ...(overview.work.counts ?? expect.unreachable()), unknown: 2 },
        issues: {
          ...overview.work.issues,
          total: overview.work.issues.rows.length + 3,
          next: "next",
        },
        claims: { ...overview.work.claims, counts: claim },
      },
    },
    checkin: {
      ...checkin,
      claims: { ...checkin.claims, openPulls: claim },
      pullCounts: { ...(checkin.pullCounts ?? expect.unreachable()), unknown: 2 },
    },
  });
  const read = (claim: Coverage) => {
    const container = show(page(claim));
    const openWork = card(container, "Open work");
    const note = openWork.querySelector("[data-unknown-states] [data-count-claim]");
    const more = within(openWork).getByRole("button", { name: /^Show all/ });
    return {
      unknown: text(note),
      more: text(more),
      // Each count carries its claim's state, which the browser run reads to judge its words.
      tags: [
        note?.getAttribute("data-count-claim"),
        more.closest("[data-count-claim]")?.getAttribute("data-count-claim"),
      ],
      pulls: [...container.querySelectorAll(".coverage-notices li")]
        .map(text)
        .find((notice) => notice.startsWith("The state of")),
    };
  };
  const partial = read(partialClaim);
  expect(partial.unknown).toBe("State unknown for 2 recorded issues.");
  expect(partial.more).toMatch(/^Show all \d+ recorded$/);
  expect(partial.tags).toEqual(["partial", "partial"]);
  expect(partial.pulls).toStartWith(
    "The state of 2 more recorded pull requests linked to these issues"
  );
  const proved = read(complete);
  expect(proved.unknown).toBe("State unknown for 2 issues.");
  expect(proved.more).toMatch(/^Show all \d+$/);
  expect(proved.tags).toEqual(["complete", "complete"]);
  expect(proved.pulls).toStartWith("The state of 2 more pull requests linked to these issues");
});

test("each chart value and the completion line read recorded under a partial series claim", () => {
  const { overview } = pages.populated;
  const history = overview.work.history ?? expect.unreachable();
  const point = history.points.at(-1) ?? expect.unreachable();
  const page = (series: Coverage): Page => ({
    ...pages.populated,
    overview: {
      ...overview,
      work: {
        ...overview.work,
        history: {
          ...history,
          points: [
            { ...point, at: "2026-12-23T09:00:00.000Z", done: null, total: 4, unknown: 0 },
            { ...point, done: 1, total: 4, unknown: 1 },
          ],
        },
        claims: { ...overview.work.claims, series },
      },
    },
  });
  const read = (series: Coverage) => {
    const container = show(page(series));
    return {
      values: [...container.querySelectorAll("[data-chart-values] [data-count-claim]")].map(text),
      unknown: text(card(container, "Scope and completions").querySelector("p [data-count-claim]")),
    };
  };
  const partial = read({ ...complete, state: "partial", detail: partialReason });
  expect(partial.values).toEqual([
    "done count unknown of 4 recorded",
    "1 done of 4 recorded · state unknown for 1 recorded issue",
  ]);
  const proved = read(complete);
  expect(proved.values).toEqual(["done count unknown of 4", "1 done of 4 · 1 unknown"]);
  expect(partial.unknown).toBe("State unknown for 1 recorded issue.");
  expect(proved.unknown).toBe("State unknown for 1.");
});

test("the tree hours' own gap stands above the issue rows, not in the line under the state cards", () => {
  const checkin = pages.populated.checkin ?? expect.unreachable();
  const loop = "2 issues in the read model have parents that never reach a top-level issue.";
  const container = show(
    withCheckin({
      claims: { ...checkin.claims, agentHours: { ...complete, state: "partial", detail: loop } },
    })
  );
  expect(text(container.querySelector("[data-gaps]"))).not.toContain(loop);
  const rows = card(container, "What the agents worked on since the checkpoint");
  expect(text(rows.querySelector("[data-hours-gap]"))).toBe(loop);
  // Beside that, only a row whose tree has no agent records says why its hours are missing.
  const none = container.querySelectorAll('[data-row-hours="none"]').length;
  expect(text(container).split(loop).length - 1).toBe(1 + none);
});

test("the Should move figure of a partial claim reads recorded where it is a positive count", () => {
  // The cycle (DEMO-2 and DEMO-3) leaves DEMO-6 under DEMO-1; DEMO-6 is the root of the
  // partial-receipt page. A complete receipt gives the same figure with no mark.
  const figure = (page: Page) => {
    const kpi_ = kpi(show(page), "Should move, does not");
    return {
      claim: page.overview.work.claims.shouldMove.state,
      count: text(kpi_.querySelector("dd strong")),
      unclaimed: text(kpi_.querySelector("dd > div")).split(", unchanged since")[0],
    };
  };
  for (const page of [pages.cycle, pages.partialOpen])
    expect(figure(page)).toEqual({
      claim: "partial",
      count: "1 critical or high issue recorded that nobody moves",
      unclaimed: "of 1 recorded that nobody claims",
    });
  expect(figure(pages.populated)).toEqual({
    claim: "complete",
    count: "1 critical or high issue nobody moves",
    unclaimed: "of 1 that nobody claims",
  });
});

test("the Should move card under a partial claim says that nothing is recorded as standing still", () => {
  const { overview } = pages.populated;
  const none = (claim: Overview["work"]["claims"]["shouldMove"]): Page => ({
    ...pages.populated,
    overview: {
      ...overview,
      work: {
        ...overview.work,
        shouldMove: { ...overview.work.shouldMove, count: 0, unclaimed: 0, rows: [], next: null },
        claims: { ...overview.work.claims, shouldMove: claim },
      },
    },
  });
  const sentence = (page: Page) =>
    text(show(page).querySelector("[data-should-move-none]")) || "no sentence";
  const partial = { ...complete, state: "partial" as const, detail: partialReason };
  expect(sentence(none(partial))).toBe(
    "Nothing of these priorities is recorded as standing still."
  );
  expect(sentence(none(complete))).toBe("Nothing of these priorities is standing still.");
});

test("the production line and its merges not known read recorded under a partial claim", () => {
  const populated = pages.populated.checkin ?? expect.unreachable();
  const shown = (production: Coverage, notKnown = 1) => {
    const container = show(
      withCheckin({
        claims: { ...populated.claims, production },
        production: {
          inProduction: 1,
          partly: 2,
          waiting: 1,
          notKnown,
          reasons: [{ reason: "its repository has no deploy record", merges: notKnown }],
          repositories: [],
          newestDeployAt: null,
        },
      })
    );
    const notKnownNode = container.querySelector("[data-production-not-known]");
    return {
      line: text(container.querySelector('[data-figure="production"]')),
      notKnown: text(notKnownNode),
      // The browser run reads this tag to judge each count of the paragraph.
      tag: notKnownNode?.getAttribute("data-count-claim"),
    };
  };
  const partialClaim = { ...complete, state: "partial" as const, detail: partialReason };
  const partial = shown(partialClaim);
  // Each of the three counts is a lower bound, so each reads "recorded".
  expect(partial.line).toStartWith(
    "1 merge recorded as live, 2 recorded as partly live, 1 recorded as waiting for a deploy"
  );
  // So is the count of each reason.
  expect(partial.notKnown).toBe(
    "Not known for 1 recorded merge: its repository has no deploy record (1 recorded)."
  );
  expect(partial.tag).toBe("partial");
  expect(shown(partialClaim, 2).notKnown).toBe(
    "Not known for 2 recorded merges: its repository has no deploy record (2 recorded)."
  );
  const proved = shown(complete);
  expect(proved.line).toStartWith("1 merge live, 2 partly, 1 waiting for a deploy");
  expect(proved.notKnown).toBe("Not known for 1: its repository has no deploy record (1).");
  expect(proved.tag).toBe("complete");
});

test("under a partial claim a production count the server leaves null reads unknown", () => {
  const populated = pages.populated.checkin ?? expect.unreachable();
  const line = (inProduction: number | null, partly: number | null, waiting: number | null) => {
    // The contract carries the nulls: a 0 under a partial claim proves nothing.
    const checkin = checkinSchema.parse({
      ...populated,
      claims: {
        ...populated.claims,
        production: { ...complete, state: "partial", detail: partialReason },
      },
      production: {
        inProduction,
        partly,
        waiting,
        notKnown: 0,
        reasons: [],
        repositories: [],
        newestDeployAt: null,
      },
    });
    return text(show({ ...pages.populated, checkin }).querySelector('[data-figure="production"]'));
  };
  expect(line(null, null, null)).toStartWith(
    "Merges live unknown, partly live unknown, waiting for a deploy unknown"
  );
  expect(line(1, null, 2)).toStartWith(
    "1 merge recorded as live, partly live unknown, 2 recorded as waiting for a deploy"
  );
  // No count reads as a recorded 0.
  expect(line(null, null, null)).not.toMatch(/\b0\b/);
});

test("a row's merges past the first three read recorded under a partial merge claim", () => {
  const populated = pages.populated.checkin ?? expect.unreachable();
  const done = populated.doneByIssue ?? expect.unreachable();
  const [first] = done.rows;
  const [pull] = (first ?? expect.unreachable()).pulls;
  const pulls = [1, 2, 3, 4, 5, 6].map((number) => ({ ...(pull ?? expect.unreachable()), number }));
  const more = (merged: Coverage) => {
    const container = show(
      withCheckin({
        claims: { ...populated.claims, merged },
        doneByIssue: {
          ...done,
          rows: [{ ...(first ?? expect.unreachable()), pulls, merges: pulls.length }],
        },
      })
    );
    const summary = container.querySelector("[data-row-more] summary");
    return [text(summary), summary?.getAttribute("data-count-claim")];
  };
  expect(more({ ...complete, state: "partial", detail: partialReason })).toEqual([
    "Show 3 more recorded",
    "partial",
  ]);
  expect(more(complete)).toEqual(["Show 3 more", "complete"]);
});

test("the experiment session count of a partial claim reads recorded", () => {
  const { overview } = pages.populated;
  const sessions = (claim: Coverage) =>
    text(
      show({
        selection: { ...pages.populated.selection, scope: { kind: "experiments", ids: ["exp-a"] } },
        checkin: undefined,
        overview: {
          ...overview,
          receipt: { ...overview.receipt, scope: { kind: "experiments", ids: ["exp-a"] } },
          claims: { ...overview.claims, sessions: claim },
          activity: { ...overview.activity, linkedSessions: 2 },
        },
      }).querySelector('[data-figure="sessions"]')
    );
  expect(sessions({ ...complete, state: "partial", detail: partialReason })).toStartWith(
    "2 sessions recorded in the selected experiments, "
  );
  expect(sessions(complete)).toStartWith("2 sessions in the selected experiments, ");
});

for (const [total, words] of [
  [1, "1 open pull request"],
  [2, "2 open pull requests"],
] as const)
  test(`the open pull request count uses the plural for ${total}`, () => {
    const checkin = pages.populated.checkin ?? expect.unreachable();
    const page = withCheckin({
      claims: { ...checkin.claims, openPulls: complete },
      notMerged: { ...(checkin.notMerged ?? expect.unreachable()), total },
    });
    expect(text(kpi(show(page), "Not merged").querySelector("dd strong"))).toBe(words);
  });

test("a tree with no agent records ends that sentence before the hours claim's reason", () => {
  const populated = pages.populated.checkin ?? expect.unreachable();
  const done = populated.doneByIssue ?? expect.unreachable();
  const page = withCheckin({
    claims: {
      ...populated.claims,
      agentHours: { ...populated.claims.agentHours, state: "partial", detail: selfParentReason },
    },
    doneByIssue: { ...done, rows: done.rows.map((row) => ({ ...row, agentMs: null })) },
  });
  const row = show(page).querySelector('[data-row-hours="none"]');
  expect(text(row)).toBe(
    ` · agent hours not known: no agent records for this tree in the window. ${selfParentReason}`
  );
});
