import { expect, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import {
  fixtureQuery,
  type OverviewFixture,
  overviewFixture,
} from "../../../../server/surfaces/overview/claims-fixture";
import type { StuckOverview } from "../../../../server/surfaces/overview/stuck-contract";
import { seedStuckWork } from "../../../../server/surfaces/overview/stuck-fixture";
import type { Selection } from "../../../../shared/contract";
import { unverifiedIssueSnapshotsReason } from "../../../../shared/issue-coverage";
import { registerDom } from "../../../test/dom";

const { render, within } = await registerDom("http://activity.test/");
// The surface needs the DOM globals that registerDom installs, so it loads after them.
const surface = (await import("./index")).default;
const { groupRows } = await import("./stuck");

type Body = Record<string, unknown>;

async function mountOverview(
  fixture: OverviewFixture,
  {
    editStuck = (body) => body,
    scope = { kind: "roots", roots: ["DEMO-2"] },
    hold,
  }: {
    editStuck?: (body: Body) => Body;
    scope?: Selection["scope"];
    /** A read whose answer waits for the promise this returns. */
    hold?: (url: URL) => Promise<void> | undefined;
  } = {}
) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const realFetch = globalThis.fetch;
  const reads: URL[] = [];
  globalThis.fetch = (async (input: RequestInfo | URL) => {
    const url = new URL(
      typeof input === "string" ? input : input.toString(),
      "http://activity.test"
    );
    reads.push(url);
    await hold?.(url);
    // The fixture adds its default root unless the query names one; the page names its own scope.
    const result = await fixture.get(url.pathname, {
      root: null,
      ...Object.fromEntries(url.searchParams),
    });
    const body =
      url.pathname === "/api/overview/stuck" && result.status === 200
        ? editStuck(result.body as Body)
        : result.body;
    return Response.json(body, { status: result.status });
  }) as typeof fetch;
  const mounted = render(
    <QueryClientProvider client={client}>
      <surface.Component
        selection={{ scope, window: { from: fixtureQuery.from, to: fixtureQuery.to } }}
        queryParameters={new URLSearchParams()}
        setQueryParameters={() => undefined}
        setSelection={() => undefined}
        onWindowRead={() => undefined}
        ask={() => undefined}
      />
    </QueryClientProvider>
  );
  return {
    mounted,
    reads,
    close() {
      mounted.unmount();
      globalThis.fetch = realFetch;
      client.clear();
    },
  };
}

/** The page's own lines: the title, the rule and the data line. */
function headLine(container: HTMLElement) {
  const title = container.querySelector(".stuck-title");
  if (!title) throw new Error("No stuck title");
  return {
    title: title.textContent ?? "",
    gaps: title.querySelector("[title]")?.getAttribute("title") ?? "",
    data: container.querySelector(".stuck-data")?.textContent ?? "",
  };
}

/** The groups of the list, in the order the page shows them, each with its rows' text. */
function groupsOf(container: HTMLElement) {
  return [...container.querySelectorAll(".stuck-group")].map((group) => ({
    id: group.getAttribute("data-group") ?? "",
    heading: group.querySelector("h3")?.textContent ?? "",
    rows: [...group.querySelectorAll(".stuck-row")].map((row) => ({
      item: row.querySelector(".stuck-item")?.textContent ?? "",
      wait: row.querySelector(".stuck-wait")?.textContent ?? "",
      waitHref: row.querySelector(".stuck-wait")?.getAttribute("href") ?? null,
      waitNotes: row.querySelector(".stuck-wait")?.getAttribute("title") ?? "",
      age: row.querySelector(".stuck-age")?.textContent ?? "",
      ageNotes: row.querySelector(".stuck-age")?.getAttribute("title") ?? "",
      who: row.querySelector(".stuck-who")?.textContent ?? "",
      whoNotes: row.querySelector(".stuck-who")?.getAttribute("title") ?? "",
      under: row.hasAttribute("data-under"),
    })),
  }));
}

const rowOf = (container: HTMLElement, key: string) =>
  groupsOf(container)
    .flatMap(({ id, rows }) => rows.map((row) => ({ ...row, group: id })))
    .find(({ item }) => item.startsWith(key)) ??
  (() => {
    throw new Error(`No row for ${key}`);
  })();

test("the selected issue's Overview lists stuck work without waiting on the counts line", async () => {
  const fixture = await overviewFixture();
  // The counts line reads /api/overview and then its check-in. Neither answers in this test, so
  // the list shows with both pending: the stuck list never waits on the other reads.
  const counts = new Set(["/api/overview", "/api/overview/checkin"]);
  const never = new Promise<void>(() => undefined);
  const view = await mountOverview(fixture, {
    hold: ({ pathname }) => (counts.has(pathname) ? never : undefined),
  });
  try {
    const screen = within(view.mounted.container);
    const issue = await screen.findByRole("link", { name: /DEMO-2/ });
    expect(issue.getAttribute("href")).toBe("dispatch://DEMO-2");
    expect(view.mounted.container.querySelector("[data-overview-ready]")).not.toBeNull();
    const stuckReads = view.reads.filter(({ pathname }) => pathname === "/api/overview/stuck");
    expect(stuckReads).toHaveLength(1);
    expect(stuckReads[0]?.searchParams.get("root")).toBe("DEMO-2");
    expect(view.reads.some(({ pathname }) => pathname === "/api/overview")).toBe(true);
  } finally {
    view.close();
    fixture.close();
  }
});

test("the list groups the items by what would move them, and each item is one line", async () => {
  const fixture = await overviewFixture();
  seedStuckWork(fixture);
  const undo = fixture.flip.pullsBehind(Date.parse("2026-12-23T21:05:00.000Z"));
  const view = await mountOverview(fixture);
  try {
    const screen = within(view.mounted.container);
    await screen.findByText(/stuck$/);
    const container = view.mounted.container;
    const page = container.querySelector("main")?.textContent ?? "";

    // The title counts the items and states the rule in a few words; the gaps are its tooltip.
    const head = headLine(container);
    expect(head.title).toMatch(/^\d+\+ stucknothing moved for 2 h$/);
    expect(head.gaps).toContain(
      "The store could not verify that it has every pull request credit."
    );
    expect(head.data).toMatch(/^Data from \d\d:\d\d$/);

    // None of the words the design forbids is on the page.
    for (const word of [
      "Lower bound",
      "recorded",
      "read model",
      "credited to",
      "could not verify",
      "Next actor",
      "Wait started",
      "min old",
    ])
      expect(page).not.toContain(word);

    // Groups, the most held-up work first, and no empty group.
    const groups = groupsOf(container);
    expect(groups.map(({ heading }) => heading)).toEqual([
      "Waits for a person 4",
      "Agent stopped 2",
      "Approved, not merged 2",
      "Nobody claimed it 2",
      "Check failed 1",
      "Blocked by another issue 1",
    ]);

    // The blocker of DEMO-2 is not in this scope, so the row stands in its own group.
    const blocked = rowOf(container, "DEMO-2");
    expect(blocked.group).toBe("blocked");
    expect(blocked.under).toBe(false);
    expect(blocked.wait).toBe("Blocked by DEMO-6");

    // Every row says its wait in a few words, its age, and who can move it.
    const asked = rowOf(container, "DEMO-70");
    expect(asked.wait).toBe("Waits for an answer");
    expect(asked.waitHref).toBe("dispatch://DEMO-70/ask/ask-70");
    expect(asked.age).toBe("5 h");
    expect(asked.who).toBe("owner@example.com");
    // What the cells used to explain is the tooltip now.
    expect(asked.ageNotes).toContain("Waiting since 23 Dec 16:00 UTC.");
    expect(asked.whoNotes).toContain("Assignee of DEMO-70.");

    expect(rowOf(container, "DEMO-71").wait).toBe("Needs review");
    expect(rowOf(container, "DEMO-72").wait).toBe("Nobody claimed it");
    expect(rowOf(container, "DEMO-73").wait).toBe("Agent stopped");
    expect(rowOf(container, "DEMO-74").wait).toBe("Agent stopped");
    expect(rowOf(container, "DEMO-75").wait).toBe("Nothing to wait on");
    expect(rowOf(container, "#12").wait).toBe("unit tests failed");
    expect(rowOf(container, "#12").waitHref).toBe(
      "https://github.com/example/overview/actions/runs/812/job/4012"
    );
    expect(rowOf(container, "#13").wait).toBe("Changes requested by sample-reviewer");
    expect(rowOf(container, "#14").wait).toBe("In the merge queue");
    expect(rowOf(container, "#15").wait).toBe("Approved, not merged");
    expect(rowOf(container, "#16").wait).toBe("Needs review");
    // The ages come from the read's own time (21:00), never from the wall clock.
    expect(rowOf(container, "DEMO-2").age).toBe("6 d");
    expect(rowOf(container, "#12").age).toBe("4 h");
  } finally {
    view.close();
    undo();
    fixture.close();
  }
});

test("the page says when the data is from, and that a refresh failed", async () => {
  const fixture = await overviewFixture();
  const view = await mountOverview(fixture, {
    editStuck: (body) => {
      const receipt = body.receipt as Record<string, unknown>;
      return { ...body, receipt: { ...receipt, refreshError: "store timed out" } };
    },
  });
  try {
    const screen = within(view.mounted.container);
    await screen.findByText(/stuck$/);
    expect(headLine(view.mounted.container).data).toBe("Refresh failed");
    expect(
      view.mounted.container.querySelector(".stuck-data .form-error")?.getAttribute("title")
    ).toBe("store timed out");
  } finally {
    view.close();
    fixture.close();
  }
});

test("an experiment scope shows the reason it lists nothing, and no counts line", async () => {
  const fixture = await overviewFixture();
  seedStuckWork(fixture);
  const view = await mountOverview(fixture, {
    scope: { kind: "experiments", ids: ["case-one"] },
  });
  try {
    const screen = within(view.mounted.container);
    await screen.findByText("Not known");
    expect(headLine(view.mounted.container).gaps).toContain(
      "Issue and pull records do not establish which work belongs to this experiment."
    );
    expect(headLine(view.mounted.container).title).toContain("Not known");
    expect(view.mounted.container.querySelector(".stuck-row")).toBeNull();
    const overviewReads = view.reads.filter(({ pathname }) => pathname.startsWith("/api/overview"));
    expect(overviewReads.map(({ pathname }) => pathname)).toEqual(["/api/overview/stuck"]);
    expect(overviewReads[0]?.searchParams.get("experiment")).toBe("case-one");
  } finally {
    view.close();
    fixture.close();
  }
});

test("a blocked item stands under the item that blocks it, in that item's group", async () => {
  const fixture = await overviewFixture();
  seedStuckWork(fixture);
  const view = await mountOverview(fixture, { scope: { kind: "roots", roots: ["DEMO-1"] } });
  try {
    await within(view.mounted.container).findByText(/stuck$/);
    const container = view.mounted.container;
    const blocker = rowOf(container, "DEMO-6");
    const blocked = rowOf(container, "DEMO-2");
    expect(blocker.under).toBe(false);
    expect(blocked.under).toBe(true);
    expect(blocked.group).toBe(blocker.group);
    expect(blocked.wait).toBe("Blocked by DEMO-6");
    // The control: with the blocker out of the list, the row stands in its own group.
    const alone = await mountOverview(fixture, { scope: { kind: "roots", roots: ["DEMO-2"] } });
    try {
      await within(alone.mounted.container).findByText(/stuck$/);
      expect(rowOf(alone.mounted.container, "DEMO-2")).toMatchObject({
        group: "blocked",
        under: false,
      });
    } finally {
      alone.close();
    }
  } finally {
    view.close();
    fixture.close();
  }
});

const partialReason = "Some issue snapshots could not be read from the store.";
const loopReason = (count: number) =>
  count === 1
    ? "1 issue in the read model has parents that never reach a top-level issue, because the parents that the snapshots read say run into a loop. Its ancestors are unknown."
    : `${count} issues in the read model have parents that never reach a top-level issue, because the parents that the snapshots read say run into a loop. Their ancestors are unknown.`;

// Each state of the issue-snapshot receipt in which the snapshots do not prove which issues
// belong to the selection.
const gaps = [
  {
    state: "an absent issue-snapshot receipt",
    build: async () => {
      const fixture = await overviewFixture();
      fixture.db.run("DELETE FROM coverage WHERE source = 'issue snapshots'");
      return fixture;
    },
    reason: unverifiedIssueSnapshotsReason,
  },
  {
    state: "a partial issue-snapshot receipt",
    build: async () => {
      const fixture = await overviewFixture();
      fixture.db.run(
        `UPDATE coverage SET state = 'partial', through = NULL, complete_through = NULL, detail = ?
          WHERE source = 'issue snapshots'`,
        [partialReason]
      );
      return fixture;
    },
    reason: partialReason,
  },
  {
    state: "a parent cycle",
    build: () =>
      overviewFixture(":memory:", {
        // Dispatch follows the parents of a loop around it, so a chain through a loop repeats it.
        parents: {
          "DEMO-2": ["DEMO-6", "DEMO-2", "DEMO-6"],
          "DEMO-6": ["DEMO-2", "DEMO-6", "DEMO-2"],
        },
      }),
    reason: loopReason(2),
  },
  {
    state: "an issue that names itself as parent",
    build: () => overviewFixture(":memory:", { parents: { "DEMO-6": ["DEMO-6", "DEMO-6"] } }),
    reason: loopReason(1),
  },
] as const;

for (const { state, build, reason } of gaps) {
  test(`with ${state}, a root with no listed issue says the count is not known, never 0`, async () => {
    const fixture = await build();
    const view = await mountOverview(fixture, { scope: { kind: "roots", roots: ["DEMO-99"] } });
    try {
      const screen = within(view.mounted.container);
      await screen.findByText("Not known");
      expect(view.mounted.container.querySelector(".stuck-empty")?.textContent).toBe(
        "Which issues belong here is not known."
      );
      expect(headLine(view.mounted.container).gaps).toContain(reason);
      const head = headLine(view.mounted.container);
      expect(head.title).toContain("Not known");
      expect(head.title).not.toMatch(/\d+\+ stuck/);
      expect(view.mounted.container.querySelector(".stuck-row")).toBeNull();
      expect(view.mounted.container.querySelector("main")?.textContent).not.toContain(
        "Nothing is stuck."
      );
    } finally {
      view.close();
      fixture.close();
    }
  });
}

test("control: with a complete issue-snapshot receipt the list holds DEMO-6 and its count says no snapshot gap", async () => {
  const fixture = await overviewFixture();
  const view = await mountOverview(fixture, { scope: { kind: "roots", roots: ["DEMO-1"] } });
  try {
    await within(view.mounted.container).findByText(/stuck$/);
    expect(rowOf(view.mounted.container, "DEMO-6").item).toContain("DEMO-6");
    expect(headLine(view.mounted.container).gaps).not.toMatch(/snapshot|top-level issue/);
  } finally {
    view.close();
    fixture.close();
  }
});

for (const { state, build, reason } of gaps.slice(2)) {
  test(`with ${state}, the items are listed with the gap in the count's tooltip, and the issue that leaves the tree is not listed`, async () => {
    const fixture = await build();
    const view = await mountOverview(fixture, { scope: { kind: "roots", roots: ["DEMO-1"] } });
    try {
      await within(view.mounted.container).findByText(/stuck$/);
      const container = view.mounted.container;
      const rows = container.querySelectorAll(".stuck-row").length;
      expect(rows).toBeGreaterThan(0);
      const head = headLine(container);
      expect(head.title).toContain(`${rows}+ stuck`);
      expect(head.gaps).toContain(reason);
      expect(
        [...container.querySelectorAll(".stuck-item")].map((item) => item.textContent)
      ).not.toContain(expect.stringContaining("DEMO-6 "));
    } finally {
      view.close();
      fixture.close();
    }
  });
}

/** A row with only the fields the grouping reads. */
const blockedRow = (key: string, since: string, blocker?: string) =>
  ({
    item: { kind: "issue", key, title: null, href: `dispatch://${key}` },
    waitsOn: blocker
      ? { kind: "blocker", label: `Blocked by ${blocker}`, since }
      : { kind: "agent", label: "Agent stopped", since },
  }) as unknown as StuckOverview["rows"][number];

test("a chain or a loop of blockers keeps every row on the page", () => {
  const shown = (rows: StuckOverview["rows"]) =>
    groupRows(rows).flatMap(({ rows: listed }) =>
      listed.flatMap(({ row, blocks }) => [row, ...blocks].map(({ item }) => item.href))
    );
  const chain = [
    blockedRow("DEMO-1", "2026-12-20T00:00:00.000Z"),
    blockedRow("DEMO-2", "2026-12-21T00:00:00.000Z", "DEMO-1"),
    blockedRow("DEMO-3", "2026-12-22T00:00:00.000Z", "DEMO-2"),
  ];
  expect(shown(chain).sort()).toEqual([
    "dispatch://DEMO-1",
    "dispatch://DEMO-2",
    "dispatch://DEMO-3",
  ]);
  expect(groupRows(chain).map(({ id, held }) => [id, held])).toEqual([["agent", 3]]);
  const loop = [
    blockedRow("DEMO-4", "2026-12-21T00:00:00.000Z", "DEMO-5"),
    blockedRow("DEMO-5", "2026-12-20T00:00:00.000Z", "DEMO-4"),
  ];
  expect(shown(loop)).toEqual(["dispatch://DEMO-5", "dispatch://DEMO-4"]);
});
