import { expect, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import {
  fixtureQuery,
  type OverviewFixture,
  overviewFixture,
} from "../../../../server/surfaces/overview/claims-fixture";
import { seedStuckWork } from "../../../../server/surfaces/overview/stuck-fixture";
import type { Selection } from "../../../../shared/contract";
import { unverifiedIssueSnapshotsReason } from "../../../../shared/issue-coverage";
import { registerDom } from "../../../test/dom";

const { render, within } = await registerDom("http://activity.test/");
// The surface needs the DOM globals that registerDom installs, so it loads after them.
const surface = (await import("./index")).default;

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

test("the selected issue's Overview shows recorded stuck work without waiting on other Overview reads", async () => {
  const fixture = await overviewFixture();
  // The counts row above the list reads /api/overview and then its check-in. Neither answers in
  // this test, so the list shows with both pending: the stuck list never waits on the other reads.
  const counts = new Set(["/api/overview", "/api/overview/checkin"]);
  const never = new Promise<void>(() => undefined);
  const view = await mountOverview(fixture, {
    hold: ({ pathname }) => (counts.has(pathname) ? never : undefined),
  });
  try {
    const screen = within(view.mounted.container);
    const list = await screen.findByRole("table", { name: /stuck work/i });
    const issue = within(list).getByRole("link", { name: /DEMO-2/ });
    const blocker = within(list).getByRole("link", { name: /DEMO-6/ });
    expect(issue.getAttribute("href")).toBe("dispatch://DEMO-2");
    expect(blocker.getAttribute("href")).toBe("dispatch://DEMO-6");
    const dates = [...list.querySelectorAll("time")].map((time) => time.dateTime);
    expect(dates).toContain("2026-12-16T22:00:00.000Z");
    expect(dates).toContain("2026-12-23T18:30:00.000Z");
    expect(view.mounted.container.querySelector("[data-overview-ready]")).not.toBeNull();
    const stuckReads = view.reads.filter(({ pathname }) => pathname === "/api/overview/stuck");
    expect(stuckReads).toHaveLength(1);
    expect(stuckReads[0]?.searchParams.get("root")).toBe("DEMO-2");
    // The counts row was read and has no answer: every count still says it is loading.
    expect(view.reads.some(({ pathname }) => pathname === "/api/overview")).toBe(true);
    const row = view.mounted.container.querySelector("[data-overview-facts]");
    expect(row?.getAttribute("data-overview-facts")).toBe("loading");
    const reasons = [...(row?.querySelectorAll("[data-fact-reason]") ?? [])];
    expect(reasons.map((reason) => reason.textContent)).toEqual(Array(6).fill("Loading…"));
  } finally {
    view.close();
    fixture.close();
  }
});

test("each stuck line shows its wait, wait start, last movement and next actor with their reasons, and the page states the rule", async () => {
  const fixture = await overviewFixture();
  seedStuckWork(fixture);
  const undo = fixture.flip.pullsBehind(Date.parse("2026-12-23T21:05:00.000Z"));
  const view = await mountOverview(fixture);
  try {
    const screen = within(view.mounted.container);
    const list = await screen.findByRole("table", { name: /stuck work/i });
    const row = (name: RegExp) => {
      const header = within(list).getByRole("rowheader", { name });
      const found = header.closest("tr");
      if (!found) throw new Error(`No row for ${name}`);
      return found;
    };
    const link = (scope: HTMLElement, name: RegExp | string) =>
      within(scope).getByRole("link", { name }).getAttribute("href");

    const main = view.mounted.container.querySelector("main");
    if (!main) throw new Error("No Overview main element");
    const page = main.textContent ?? "";
    expect(page).toContain(
      "An open issue or pull request is listed when no record moved it for at least 2 hours before"
    );
    expect(page).toContain(
      "For an issue, these records count as movement: a Dispatch status change, comment, document, document review, claim, release or ask step on the issue; a new head commit, review or check on a pull request credited to it; or a transcript step of the session that holds its claim."
    );
    expect(page).toContain(
      "For a pull request, these records count as movement: a new head commit, review or check on the pull request, each at its own recorded time; with none of those dated, its first saved record."
    );
    // The movement lists open from the rule; the old coverage panel is gone.
    expect(main.querySelector("details.coverage")).toBeNull();
    expect(main.querySelector("details.overview-stuck-movement")).not.toBeNull();
    const count = screen.getByText(/^\d+ recorded stuck items$/);
    const countLine = count.parentElement?.textContent ?? "";
    expect(countLine).toContain("The full count is not given.");
    expect(countLine).toContain(
      "The store could not verify that it has every pull request credit."
    );
    expect(countLine).toContain(
      "The last pull request refresh is older than this read model's generation"
    );
    expect(page).not.toMatch(/unknown/i);

    const blocked = row(/DEMO-2 /);
    expect(blocked.textContent).toContain("Blocked by DEMO-6");
    expect(blocked.textContent).toContain("When both issues were open with this prerequisite.");
    expect(blocked.textContent).toContain("Comment in Dispatch");
    expect(link(blocked, "Session holder-six")).toBe("dispatch://agent/holder-six");
    expect(blocked.textContent).toContain("Holds the claim on DEMO-6.");

    const asked = row(/DEMO-70/);
    expect(link(asked, /Open ask/)).toBe("dispatch://DEMO-70/ask/ask-70");
    expect(asked.textContent).toContain("When the ask opened.");
    // The age is measured from the read's `asOf` (21:00), never from the wall clock.
    expect(asked.textContent).toContain("for 5 h");
    expect(asked.textContent).toContain("Ask opened in Dispatch");
    expect(link(asked, "owner@example.com")).toBe("dispatch://person/owner@example.com");
    expect(asked.textContent).toContain(
      "Assignee of DEMO-70. The ask names no recipient, so it waits on the issue's assignee."
    );

    const review = row(/DEMO-71/);
    expect(review.textContent).toContain("Needs review");
    expect(review.textContent).toContain("When the issue entered review.");
    expect(review.textContent).toContain("Status change in Dispatch");
    expect(review.textContent).toContain("The saved records do not name a requested reviewer.");

    const unclaimed = row(/DEMO-72/);
    expect(unclaimed.textContent).toContain("No claim recorded");
    expect(unclaimed.textContent).toContain("When the last claim was released.");
    expect(link(unclaimed, "owner@example.com")).toBe("dispatch://person/owner@example.com");
    expect(unclaimed.textContent).toContain(
      "Assignee of DEMO-72. No recorded claim names a holder."
    );

    const stopped = row(/DEMO-73/);
    expect(link(stopped, /Agent stopped: session stopped-agent/)).toBe(
      "dispatch://agent/stopped-agent"
    );
    expect(stopped.textContent).toContain("The session's last transcript step that Activity read.");
    expect(stopped.textContent).toContain(
      "Transcript step of session stopped-agent, which holds the claim"
    );
    expect(link(stopped, "Session stopped-agent")).toBe("dispatch://agent/stopped-agent");
    expect(stopped.querySelector('time[datetime="2026-12-23T16:00:00.000Z"]')).not.toBeNull();

    const unread = row(/DEMO-74/);
    expect(unread.textContent).toContain("Claimed by session unread-agent; transcript not read");
    expect(unread.textContent).not.toContain("Agent stopped");
    expect(unread.textContent).toContain(
      "Session not read: No issue link in the read model's window"
    );
    expect(unread.textContent).toContain("The session's last Dispatch record on this issue.");
    expect(unread.textContent).toContain(
      "A transcript step of session unread-agent, which holds the claim, may be missing."
    );

    const old = row(/DEMO-75/);
    expect(old.textContent).toContain("No wait recorded");
    expect(old.textContent).toContain("The issue records do not establish a current wait.");
    expect(old.textContent).toContain(
      "Comments and documents before 2026-12-16 21:00 UTC are not kept"
    );
    expect(link(old, "person@example.com")).toBe("dispatch://person/person@example.com");
    expect(old.textContent).toContain("Holds the claim on DEMO-75.");

    const check = row(/example\/overview #12/);
    expect(check.textContent).toContain("Failed check");
    expect(link(check, /unit tests/)).toBe(
      "https://github.com/example/overview/actions/runs/812/job/4012"
    );
    expect(check.textContent).toContain("When the failed check started.");
    expect(link(check, "lead@example.com")).toBe("dispatch://person/lead@example.com");
    expect(check.textContent).toContain(
      "Holds the claim on DEMO-2, which this pull request is credited to."
    );
    expect(check.textContent).toContain(
      "The saved pull records do not name the pull request's author."
    );

    const changes = row(/example\/overview #13/);
    expect(changes.textContent).toContain("Changes requested by sample-reviewer");
    expect(changes.textContent).toContain("When the change request was submitted.");
    expect(changes.textContent).toContain("Review");

    const queued = row(/example\/overview #14/);
    expect(queued.textContent).toContain("In the merge queue");
    expect(queued.querySelector('time[datetime="2026-12-23T18:00:00.000Z"]')).not.toBeNull();
    expect(queued.textContent).toContain(
      "When Activity received GitHub's record of the queue action. GitHub gave no time for it, so the wait began at or before this."
    );
    expect(link(queued, "Merge queue")).toBe("https://github.com/example/overview/pull/14");
    expect(queued.textContent).toContain(
      "GitHub's merge queue acts next on this pull request, not a person."
    );

    const approved = row(/example\/overview #15/);
    expect(approved.textContent).toContain("Approved, not in GitHub's merge queue");
    expect(approved.textContent).toContain(
      "Activity reads GitHub's merge queue and auto-merge only, not a merge bot's queue."
    );
    expect(approved.textContent).toContain("When the approval was submitted.");
    expect(link(approved, "lead@example.com")).toBe("dispatch://person/lead@example.com");

    const unapproved = row(/example\/overview #16/);
    expect(unapproved.textContent).toContain("No approval recorded");
    expect(unapproved.querySelector('time[datetime="2026-12-22T15:00:00.000Z"]')).not.toBeNull();
    expect(unapproved.textContent).toContain(
      "The first saved record of the current head commit. No earlier head is saved, so the commit can be older."
    );
    expect(unapproved.textContent).toContain(
      "The saved pull records do not name a requested reviewer."
    );
  } finally {
    view.close();
    undo();
    fixture.close();
  }
});

test("the stuck page states a failed refresh and old data as plain lines", async () => {
  const fixture = await overviewFixture();
  const view = await mountOverview(fixture, {
    editStuck: (body) => {
      const receipt = body.receipt as Record<string, unknown>;
      // 179.5 minutes, which the page rounds up to 180.
      const old = new Date(Date.now() - 180 * 60_000 + 30_000).toISOString();
      return {
        ...body,
        receipt: {
          ...receipt,
          refreshError: "store timed out",
          publishedAt: old,
          dataThrough: old,
          ageLimitSeconds: 600,
        },
      };
    },
  });
  try {
    const screen = within(view.mounted.container);
    await screen.findByRole("table", { name: /stuck work/i });
    const main = view.mounted.container.querySelector("main");
    if (!main) throw new Error("No Overview main element");
    expect(main.querySelector("details.coverage")).toBeNull();
    expect(screen.getByText("Refresh failed: store timed out")).not.toBeNull();
    const data = main.querySelector(".overview-stuck-data");
    if (!data) throw new Error("No data line on the stuck page");
    // The publish time ends its own sentence before the age sentence starts.
    expect(data.textContent).toMatch(
      /Last good data: .* UTC\. Old data: 180 min old\. In normal running, at most 10 min old\.$/
    );
    expect(data.querySelector("strong.data-old")).not.toBeNull();
  } finally {
    view.close();
    fixture.close();
  }
});

test("an experiment scope shows the stuck page with the reason it lists nothing, not a coverage panel", async () => {
  const fixture = await overviewFixture();
  seedStuckWork(fixture);
  const view = await mountOverview(fixture, {
    scope: { kind: "experiments", ids: ["case-one"] },
  });
  try {
    const screen = within(view.mounted.container);
    const count = await screen.findByText("Stuck work is not known for this selection");
    expect(count.parentElement?.textContent).toContain(
      "Issue and pull records do not establish which work belongs to this experiment."
    );
    const main = view.mounted.container.querySelector("main");
    expect(main?.querySelector("details.coverage")).toBeNull();
    expect(main?.querySelector("table")).toBeNull();
    expect(main?.textContent).not.toMatch(/unknown|partial coverage|No recorded stuck work/i);
    const overviewReads = view.reads.filter(({ pathname }) => pathname.startsWith("/api/overview"));
    expect(overviewReads.map(({ pathname }) => pathname)).toEqual(["/api/overview/stuck"]);
    expect(overviewReads[0]?.searchParams.get("experiment")).toBe("case-one");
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

/** The count line and the reason line the page shows beside it. */
function stuckCount(container: HTMLElement) {
  const count = container.querySelector(".overview-stuck-count");
  if (!count) throw new Error("No stuck-work count");
  return { count: count.textContent ?? "", reason: count.nextElementSibling?.textContent ?? "" };
}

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
  test(`with ${state}, a root with no recorded issue shows stuck work as not known with the reason, never 0`, async () => {
    const fixture = await build();
    const view = await mountOverview(fixture, { scope: { kind: "roots", roots: ["DEMO-99"] } });
    try {
      const screen = within(view.mounted.container);
      await screen.findByText("Stuck work is not known for this selection");
      expect(stuckCount(view.mounted.container).reason).toContain(reason);
      const main = view.mounted.container.querySelector("main");
      expect(main?.querySelector("table")).toBeNull();
      expect(main?.textContent).not.toMatch(/No recorded stuck work|\b0 recorded/);
    } finally {
      view.close();
      fixture.close();
    }
  });
}

/** The issue keys that start the stuck list's item cells. */
function listedIssues(list: HTMLElement) {
  return [...list.querySelectorAll("tbody tr")].map(
    (row) => (row.querySelector("td, th")?.textContent ?? "").split(" ")[0]
  );
}

test("control: with a complete issue-snapshot receipt the list holds DEMO-6 and gives no snapshot reason", async () => {
  const fixture = await overviewFixture();
  const view = await mountOverview(fixture, { scope: { kind: "roots", roots: ["DEMO-1"] } });
  try {
    const list = await within(view.mounted.container).findByRole("table", { name: /stuck work/i });
    expect(listedIssues(list)).toContain("DEMO-6");
    expect(stuckCount(view.mounted.container).reason).not.toMatch(/snapshot|top-level issue/);
  } finally {
    view.close();
    fixture.close();
  }
});

for (const { state, build, reason } of gaps.slice(2)) {
  test(`with ${state}, the recorded stuck items show the reason beside their count, and the issue that leaves the tree is not listed`, async () => {
    const fixture = await build();
    const view = await mountOverview(fixture, { scope: { kind: "roots", roots: ["DEMO-1"] } });
    try {
      const screen = within(view.mounted.container);
      const list = await screen.findByRole("table", { name: /stuck work/i });
      const { count, reason: shown } = stuckCount(view.mounted.container);
      const rows = list.querySelectorAll("tbody tr").length;
      expect(rows).toBeGreaterThan(0);
      expect(count).toBe(`${rows} recorded stuck ${rows === 1 ? "item" : "items"}`);
      expect(shown).toContain(reason);
      expect(listedIssues(list)).not.toContain("DEMO-6");
    } finally {
      view.close();
      fixture.close();
    }
  });
}
