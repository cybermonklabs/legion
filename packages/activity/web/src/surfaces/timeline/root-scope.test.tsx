import { expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { createHandler } from "../../../../server/http";
import { openModel } from "../../../../server/model";
import { createSources } from "../../../../server/sources";
import type { CoverageRecord, Sources } from "../../../../server/sources/types";
import { migrations, refresh, routes } from "../../../../server/surfaces/timeline";
import type { Scope, Selection } from "../../../../shared/contract";
import { unverifiedIssueSnapshotsReason } from "../../../../shared/issue-coverage";
import {
  rolesSchema,
  type Timeline,
  type TimelinePage,
  timelineSchema,
  workTimeClassification,
} from "../../../../shared/timeline";
import { registerDom } from "../../../test/dom";

const { act, fireEvent, render, within } = await registerDom("http://activity.test/timeline");
// The page's modules load after registerDom, so that they find the DOM it sets up.
const { default: timeline, minimapChunk } = await import("./index");
const { stamp } = await import("./present");
const { Inspector } = await import("./inspector");

const firstScope: Scope = { kind: "roots", roots: ["SAMPLE-1"] };
const nextScope: Scope = { kind: "roots", roots: ["SAMPLE-2"] };
const window = { from: "2025-04-06T00:00:00.000Z", to: "2025-04-06T00:00:30.000Z" };
const issueHoursEnd = new Date(Date.parse(window.from) + 2 * 3_600_000).toISOString();
const generation = "fixture-generation";
const emptyRoot = "SAMPLE-4";
const emptyScope: Scope = { kind: "roots", roots: [emptyRoot] };
const recordedIssue = "SAMPLE-5";
const emptyChild = "SAMPLE-6";
const unmeasuredSession = "fixture-unmeasured";
const measures = {
  timeByState: null,
  timeByPart: null,
  partialWorkSessions: 0,
  activityThrough: window.to,
};
const row = (key: string) => ({
  key,
  title: null,
  status: null,
  sessions: 0,
  buckets: [0],
  marks: [],
  ...measures,
});

function page(scope: Scope, key: string, next: string | null = null): Timeline {
  return {
    receipt: {
      scope,
      window,
      label: key,
      generation,
      publishedAt: window.to,
      refreshError: null,
      coverage: [
        { source: "read model", host: null, through: window.to, state: "complete", detail: null },
        // A read of an issue tree that a complete receipt proves.
        {
          source: "issue snapshots",
          host: null,
          through: window.to,
          state: "complete",
          detail: null,
        },
      ],
    },
    totals: { issues: next ? 2 : 1, sessions: 0, ...measures },
    density: [0],
    bucketMs: 60_000,
    issues: { rows: [row(key)], next },
  };
}

function view(client: QueryClient, scope: Scope, requested: Selection["window"] = window) {
  const selection: Selection = { scope, window: requested };
  return (
    <QueryClientProvider client={client}>
      <timeline.Component
        selection={selection}
        setSelection={() => {}}
        onWindowRead={() => {}}
        queryParameters={new URLSearchParams()}
        setQueryParameters={() => {}}
        ask={() => {}}
      />
    </QueryClientProvider>
  );
}

function timelineQuery(root: string, pagination: Record<string, string> = {}) {
  const params = new URLSearchParams({ root, ...window, compactions: "1", ...pagination });
  params.sort();
  return params.toString();
}

function mockTimelineFetch(
  replies: Record<string, (signal: AbortSignal | null | undefined) => Response | Promise<Response>>
) {
  return spyOn(globalThis, "fetch").mockImplementation(
    Object.assign(
      async (input: RequestInfo | URL, init?: RequestInit) => {
        const url = new URL(input instanceof Request ? input.url : String(input), location.href);
        url.searchParams.sort();
        const key =
          url.pathname === "/api/timeline"
            ? url.searchParams.toString()
            : `${url.pathname}?${url.searchParams}`;
        const reply = replies[key];
        return reply
          ? reply(init?.signal)
          : Response.json(
              { error: { code: "not_found", message: `Unexpected URL: ${url}` } },
              { status: 404 }
            );
      },
      { preconnect: fetch.preconnect }
    )
  );
}

async function scopeFixture(
  query: string,
  {
    missingParent = false,
    linksComplete = false,
    membershipsComplete = false,
    membershipsPartial = false,
    omitMembershipReceipts = false,
    issueCoverage,
    includeEmptyChild = false,
    includeUnmeasuredSubagent = false,
    recordedWork,
  }: {
    missingParent?: boolean;
    linksComplete?: boolean;
    membershipsComplete?: boolean;
    membershipsPartial?: boolean;
    omitMembershipReceipts?: boolean;
    /**
     * The issue evidence of an empty-root read. "absent" removes the issue-snapshot receipt;
     * "partial" makes it partial; "missing snapshot" drops the recorded issue's snapshot, and with
     * it the issue's parent, so the refresh writes its own partial receipt; "detached" puts the
     * issue under the root and then deletes only its ancestor link, keeping the snapshot and the
     * complete receipt; "cycle" makes the snapshots of the recorded issue and the child each record
     * a loop through both, and "self-parent" makes the recorded issue name itself, so the refresh
     * places them under no root and writes a partial receipt; "complete" keeps the issue outside the root and
     * "populated" puts it under the root, each with the complete receipt the refresh writes.
     */
    issueCoverage?:
      | "absent"
      | "partial"
      | "missing snapshot"
      | "detached"
      | "cycle"
      | "self-parent"
      | "complete"
      | "populated";
    includeEmptyChild?: boolean;
    includeUnmeasuredSubagent?: boolean;
    recordedWork?: "own" | "subagent";
  } = {}
) {
  const from = Date.parse(window.from);
  const to = Date.parse(recordedWork ? issueHoursEnd : window.to);
  const source = createSources({}, async function* () {});
  const sources: Sources = {
    async *issues() {
      yield {
        key: recordedIssue,
        project: "SAMPLE",
        title: "Test issue",
        status: null,
        ancestors:
          missingParent || issueCoverage === "missing snapshot"
            ? null
            : issueCoverage === "populated" || issueCoverage === "detached"
              ? [emptyRoot]
              : issueCoverage === "cycle"
                ? [emptyChild, recordedIssue, emptyChild]
                : issueCoverage === "self-parent"
                  ? [recordedIssue, recordedIssue]
                  : [],
      };
      if (includeEmptyChild || issueCoverage === "cycle")
        yield {
          key: emptyChild,
          project: "SAMPLE",
          title: "Test child issue",
          status: null,
          ancestors:
            issueCoverage === "cycle"
              ? [recordedIssue, emptyChild, recordedIssue]
              : [recordedIssue],
        };
    },
    async *memberships() {
      if (!recordedWork) return;
      yield {
        issueKey: recordedIssue,
        host: "fixture-host",
        sessionId: "fixture-worker",
        title: null,
        role: "worker",
        startedAt: from,
        endedAt: to,
        evidence: recordedWork === "own" ? ["title"] : ["parent"],
      };
      if (includeUnmeasuredSubagent)
        yield {
          issueKey: recordedIssue,
          host: "fixture-host",
          sessionId: unmeasuredSession,
          title: null,
          role: "worker",
          startedAt: from,
          endedAt: to,
          evidence: ["parent"],
        };
    },
    experimentHosts: { modern: "fixture-host", legacy: null },
    async *experiments() {},
    async *markers() {},
    async *activity() {
      if (recordedWork)
        yield { host: "fixture-host", sessionId: "fixture-worker", at: from, count: 1 };
      if (includeUnmeasuredSubagent)
        yield { host: "fixture-host", sessionId: unmeasuredSession, at: from, count: 1 };
    },
    async *transcriptSpans() {
      if (recordedWork) yield { host: "fixture-host", sessionId: "fixture-worker", from, to };
      if (includeUnmeasuredSubagent)
        yield { host: "fixture-host", sessionId: unmeasuredSession, from, to };
    },
    async *intervalRevisions() {
      if (recordedWork)
        yield { host: "fixture-host", sessionId: "fixture-worker", revision: "1", certified: true };
    },
    async *intervals() {
      if (!recordedWork) return;
      yield {
        host: "fixture-host",
        sessionId: "fixture-worker",
        classified: { from, to },
        intervals: [
          {
            from,
            to,
            state: "model",
            classifier: workTimeClassification.classifierVersion,
            revision: "1",
          },
        ],
      };
    },
    async transcript() {
      return [];
    },
    async coverage(cut, signal, links) {
      const rows = (await source.coverage(cut, signal, links)).map<CoverageRecord>((item) => {
        if (item.source === "memberships" && membershipsPartial)
          return {
            ...item,
            state: "partial",
            detail: "Some session memberships could not be read.",
          };
        if (
          (linksComplete && item.source === "issue links") ||
          (membershipsComplete && item.source === "memberships")
        )
          return { ...item, state: "complete", through: cut.to, detail: null };
        return item;
      });
      if (recordedWork)
        rows.push({
          source: "transcripts",
          host: "fixture-host",
          through: to,
          state: "complete",
          detail: null,
        });
      return omitMembershipReceipts
        ? rows.filter(({ source }) => source !== "issue links" && source !== "memberships")
        : rows;
    },
  };
  const model = openModel(":memory:", migrations);
  try {
    await model.refresh(
      sources,
      { from, to, observedAt: to },
      new AbortController().signal,
      recordedWork ? refresh() : []
    );
    const handle = createHandler(routes({ model, sources }));
    const get = async (path: string, query: string) => {
      const response = await handle(
        new Request(`http://activity.test${path}?${query}`, {
          headers: { "Tailscale-User-Login": "operator@example.test" },
        })
      );
      expect(response.status).toBe(200);
      return response.json();
    };
    if (issueCoverage === "absent")
      model.db.run("DELETE FROM coverage WHERE source = 'issue snapshots'");
    if (issueCoverage === "partial")
      model.db.run(
        `UPDATE coverage SET state = 'partial', through = NULL, complete_through = NULL,
          detail = 'Some selected issue snapshots could not be read.' WHERE source = 'issue snapshots'`
      );
    if (issueCoverage === "missing snapshot")
      // The issue stays in the read model; only its link to the root is unknown.
      expect(
        model.db.query("SELECT issue_key FROM issues WHERE issue_key = ?").get(recordedIssue)
      ).toEqual({ issue_key: recordedIssue });
    if (issueCoverage === "detached")
      // The snapshot, its parent and the complete receipt stay; only the ancestor link is gone.
      expect(
        model.db.run("DELETE FROM issue_ancestors WHERE ancestor = ? AND issue_key = ?", [
          emptyRoot,
          recordedIssue,
        ]).changes
      ).toBe(1);
    const page = timelineSchema.parse(await get("/api/timeline", query));
    if (!recordedWork) return { page, issueRoles: null };
    const params = new URLSearchParams(query);
    params.delete("compactions");
    params.set("issue", recordedIssue);
    params.set("generation", page.receipt.generation);
    params.sort();
    const rolesQuery = params.toString();
    const issueRoles = rolesSchema.parse(await get("/api/timeline/roles", rolesQuery));
    return { page, issueRoles: { query: rolesQuery, response: issueRoles } };
  } finally {
    model.close();
  }
}

async function scopePage(query: string, options?: Parameters<typeof scopeFixture>[1]) {
  return (await scopeFixture(query, options)).page;
}

test.each([
  {
    name: "unestablished ancestors and unverified issue links and memberships",
    missingParent: true,
    linksComplete: false,
    membershipsComplete: false,
    issueReason: "issue snapshots",
    sessionCountKnown: false,
  },
  {
    name: "complete records",
    missingParent: false,
    linksComplete: true,
    membershipsComplete: true,
    issueReason: null,
    sessionCountKnown: true,
  },
  {
    name: "unverified session memberships",
    missingParent: false,
    linksComplete: true,
    membershipsComplete: false,
    issueReason: "memberships",
    sessionCountKnown: false,
  },
  {
    name: "unverified issue links alone",
    missingParent: false,
    linksComplete: false,
    membershipsComplete: true,
    issueReason: "issue links",
    sessionCountKnown: false,
  },
  {
    name: "partial issue snapshots alone",
    missingParent: true,
    linksComplete: true,
    membershipsComplete: true,
    issueReason: "issue snapshots",
    sessionCountKnown: false,
  },
  {
    name: "partial issue snapshots in an empty project",
    project: "ORCHARD",
    missingParent: true,
    linksComplete: true,
    membershipsComplete: true,
    issueReason: "issue snapshots",
    sessionCountKnown: false,
  },
  {
    name: "unverified issue links and partial issue snapshots in an empty project",
    project: "ORCHARD",
    missingParent: true,
    linksComplete: false,
    membershipsComplete: true,
    issueReason: "issue links",
    sessionCountKnown: false,
  },
])("an empty Timeline with $name", async (fixture) => {
  const {
    missingParent,
    linksComplete,
    membershipsComplete,
    issueReason,
    sessionCountKnown,
    project,
  } = fixture;
  const scope: Scope = project === undefined ? emptyScope : { kind: "project", project };
  const queryParams = new URLSearchParams(
    project === undefined ? timelineQuery(emptyRoot) : { ...window, project, compactions: "1" }
  );
  queryParams.sort();
  const query = queryParams.toString();
  const result = await scopePage(query, { missingParent, linksComplete, membershipsComplete });
  expect(result.receipt.scope).toEqual(scope);
  expect(result.issues.rows).toEqual([]);
  expect(result.totals).toMatchObject({ issues: 0, sessions: 0 });
  const coverage = (source: string) =>
    result.receipt.coverage.find((item) => item.source === source);
  expect(coverage("issue links")?.state).toBe(linksComplete ? "complete" : "unknown");
  expect(coverage("memberships")?.state).toBe(membershipsComplete ? "complete" : "unknown");
  expect(coverage("issue snapshots")?.state).toBe(missingParent ? "partial" : "complete");

  const fetchMock = mockTimelineFetch({ [query]: () => Response.json(result) });
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  try {
    const { container } = render(view(client, scope));
    const screen = within(container);
    const empty = await screen.findByTestId("timeline-empty");
    const summary = container.querySelector<HTMLElement>(".scope-summary") ?? expect.unreachable();
    const figures = [...summary.children].map((figure) => figure.textContent).join(" ");
    if (issueReason) {
      expect(figures).not.toMatch(/\b0 issues?\b/i);
      expect(empty.textContent).not.toMatch(/\bno issues?\b/i);
      const count = within(summary).getByText(/^issue count\b[^.]*\bunknown\b/i);
      expect(count.closest(".scope-summary > span")?.textContent).toContain(
        String(coverage(issueReason)?.detail)
      );
    } else {
      expect(figures).toMatch(/\b0 issues\b/i);
      expect(within(empty).getByRole("heading", { name: /\bno issues\b/i })).toBeDefined();
    }
    if (sessionCountKnown) {
      expect(figures).toMatch(/\b0 linked sessions\b/i);
    } else {
      expect(figures).not.toMatch(/\b0 linked sessions?\b/i);
      const count = within(summary).getByText(/^(?:linked )?session count\b[^.]*\bunknown\b/i);
      const figure = count.closest(".scope-summary > span");
      if (!membershipsComplete) {
        expect(figure?.textContent).toContain(String(coverage("memberships")?.detail));
        expect(figure?.textContent).toMatch(/\bmemberships\b/i);
      }
      if (!linksComplete) {
        expect(figure?.textContent).toContain(String(coverage("issue links")?.detail));
        expect(figure?.textContent).toMatch(/\bissue links\b/i);
      }
      // An unknown session count points to the issue count's note for the same reason.
      if (missingParent && linksComplete && membershipsComplete) {
        expect(figure?.textContent).not.toContain(String(coverage("issue snapshots")?.detail));
        expect(figure?.getAttribute("aria-describedby")).toBe("timeline-issue-note");
        expect(summary.querySelector("#timeline-issue-note")?.textContent).toContain(
          String(coverage("issue snapshots")?.detail)
        );
      }
    }
  } finally {
    client.clear();
    fetchMock.mockRestore();
  }
});

test.each([
  {
    issueCoverage: "absent",
    receipt: null,
    reason: /^Activity could not verify issue snapshots for this selection\.$/,
    count: 0,
  },
  {
    issueCoverage: "partial",
    receipt: "partial",
    reason: /\bSome selected issue snapshots could not be read\.$/,
    count: 0,
  },
  {
    issueCoverage: "missing snapshot",
    receipt: "partial",
    reason: /\b1 issue in the read model has no retained snapshot\..*ancestors are unknown\.$/,
    count: 0,
  },
  {
    issueCoverage: "detached",
    receipt: "partial",
    reason:
      /\b1 issue whose parent is in this selection is not placed under it in the read model\. Activity cannot verify which issues belong to this selection\.$/,
    count: 0,
  },
  {
    issueCoverage: "cycle",
    receipt: "partial",
    reason:
      /\b2 issues in the read model have parents that never reach a top-level issue\b.*Their ancestors are unknown\.$/,
    count: 0,
  },
  {
    issueCoverage: "self-parent",
    receipt: "partial",
    reason:
      /\b1 issue in the read model has parents that never reach a top-level issue\b.*Its ancestors are unknown\.$/,
    count: 0,
  },
  { issueCoverage: "complete", receipt: "complete", reason: null, count: 0 },
  { issueCoverage: "populated", receipt: "complete", reason: null, count: 1 },
] as const)(
  "Timeline empty root issue count with $issueCoverage issue evidence",
  async (fixture) => {
    const query = timelineQuery(emptyRoot);
    const result = await scopePage(query, {
      issueCoverage: fixture.issueCoverage,
      linksComplete: true,
      membershipsComplete: true,
    });
    const snapshots = result.receipt.coverage.filter(({ source }) => source === "issue snapshots");
    expect(snapshots.map(({ state }) => state)).toEqual(fixture.receipt ? [fixture.receipt] : []);
    expect(result.totals.issues).toBe(fixture.count);
    const fetchMock = mockTimelineFetch({ [query]: () => Response.json(result) });
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const chart = spyOn(minimapChunk, "load").mockRejectedValue(
      new Error("No canvas in this DOM test.")
    );
    try {
      const { container } = render(view(client, emptyScope));
      const screen = within(container);
      if (fixture.count === 1)
        await screen.findByRole("button", { name: `Inspect ${recordedIssue}` });
      else await screen.findByTestId("timeline-empty");
      const figure = container.querySelector(".scope-summary > span:first-child");
      const text = figure?.textContent ?? "";
      if (fixture.reason !== null) {
        const reason = fixture.reason;
        expect(text).toMatch(/^Issue count unknown\b/);
        expect(text).not.toMatch(/\b0 issues?\b/);
        const notes = [...(figure?.querySelectorAll(".work-coverage-note") ?? [])].map((note) =>
          (note.textContent ?? "").replace(/^ · /, "")
        );
        // The note after the unknown count states the reason once, never also in the tree's note.
        expect(notes.filter((note) => reason.test(note)).length).toBe(1);
        expect(screen.queryByRole("heading", { name: /no issues in this scope/i })).toBeNull();
        expect(screen.getByRole("heading", { name: /issue list incomplete/i })).toBeDefined();
      } else if (fixture.count === 0) {
        expect(text).toMatch(/^0 issues · /);
        expect(text).not.toMatch(/recorded|unknown|could not verify/i);
        expect(screen.getByRole("heading", { name: /no issues in this scope/i })).toBeDefined();
      } else {
        expect(text).toMatch(/^1 issue · /);
        expect(text).not.toMatch(/recorded|unknown|could not verify/i);
      }
      // The linked sessions are those of the root's issues, so the same proof covers their count.
      const sessions = container.querySelector(".scope-summary > span:nth-child(2)");
      const sessionText = sessions?.textContent ?? "";
      if (fixture.reason !== null) {
        const reason = fixture.reason;
        // The session count points to the note beside the issue count instead of repeating it.
        expect(sessionText).toBe("Session count unknown");
        expect(sessions?.getAttribute("aria-describedby")).toBe("timeline-issue-note");
        const note = container.querySelector("#timeline-issue-note");
        expect(figure?.contains(note ?? null)).toBe(true);
        expect((note?.textContent ?? "").replace(/^ · (?:Issue snapshots\. )?/, "")).toMatch(
          reason
        );
        // The figures of the same sessions beside it read unknown without repeating it.
        expect(summaryFigure(container, "Active effort:")).toBe("Active effort: Unknown");
        expect(summaryFigure(container, "Classified waiting:")).toBe("Classified waiting: Unknown");
      } else if (fixture.count === 0) expect(sessionText).toBe("0 linked sessions");
    } finally {
      client.clear();
      chart.mockRestore();
      fetchMock.mockRestore();
    }
  }
);

test.each([
  { root: emptyRoot, issues: [] },
  { root: recordedIssue, issues: [recordedIssue] },
])(
  "a Timeline root without coverage receipts ($root) keeps only recorded counts",
  async ({ root, issues }) => {
    const scope: Scope = { kind: "roots", roots: [root] };
    const query = timelineQuery(root);
    const result = await scopePage(query, {
      omitMembershipReceipts: true,
      issueCoverage: "absent",
    });
    expect(result.receipt.scope).toEqual(scope);
    expect(result.issues.rows.map(({ key }) => key)).toEqual([...issues]);
    expect(
      result.receipt.coverage.filter(({ source }) =>
        ["issue links", "memberships", "issue snapshots"].includes(source)
      )
    ).toEqual([]);
    const fetchMock = mockTimelineFetch({ [query]: () => Response.json(result) });
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const chart = spyOn(minimapChunk, "load").mockRejectedValue(
      new Error("No canvas in this DOM test.")
    );
    try {
      const { container } = render(view(client, scope));
      const screen = within(container);
      if (issues.length === 0) {
        const empty = await screen.findByTestId("timeline-empty");
        const issueFigure = container.querySelector(".scope-summary > span:first-child");
        expect(issueFigure?.textContent).toMatch(/\bissue count unknown\b/i);
        expect(issueFigure?.querySelector(".work-coverage-note")?.textContent).toBe(
          " · Activity could not verify issue snapshots for this selection."
        );
        expect(empty.textContent).not.toMatch(/\bno issues\b/i);
      } else {
        await screen.findByRole("button", { name: `Inspect ${issues[0]}` });
        const issueFigure = container.querySelector(".scope-summary > span:first-child");
        expect(issueFigure?.textContent).toMatch(/^1 issue recorded · /);
        expect(issueFigure?.textContent).toContain(
          "Activity could not verify issue snapshots for this selection."
        );
      }
    } finally {
      client.clear();
      chart.mockRestore();
      fetchMock.mockRestore();
    }
  }
);

test("Timeline explains an empty experiment when its membership cannot establish a total", async () => {
  const experiment = "orchard-run";
  const scope: Scope = { kind: "experiments", ids: [experiment] };
  const query = new URLSearchParams({ experiment, ...window });
  query.sort();
  const result = await scopePage(query.toString(), { missingParent: true });
  const membership = result.receipt.coverage.find(
    ({ source }) => source === "experiment membership"
  );
  expect(result.receipt.scope).toEqual(scope);
  expect(result.experiments?.rows).toEqual([]);
  expect(result.totals).toMatchObject({ experiments: 0, sessions: 0 });
  expect(membership?.state).toBe("unknown");
  expect(result.receipt.coverage.some(({ source }) => source === "issue links")).toBe(false);
  const fetchMock = mockTimelineFetch({ [query.toString()]: () => Response.json(result) });
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  try {
    const { container } = render(view(client, scope));
    const screen = within(container);
    const empty = await screen.findByTestId("timeline-empty");
    const summary = container.querySelector<HTMLElement>(".scope-summary") ?? expect.unreachable();
    expect(empty.textContent).not.toMatch(/\bno experiments\b/i);
    const experiments = within(summary).getByText(/^experiment count\b[^.]*\bunknown\b/i);
    const sessions = within(summary).getByText(/^(?:linked )?session count\b[^.]*\bunknown\b/i);
    for (const count of [experiments, sessions])
      expect(count.closest(".scope-summary > span")?.textContent).toContain(
        String(membership?.detail)
      );
  } finally {
    client.clear();
    fetchMock.mockRestore();
  }
});

test("the Timeline reports the count and shows a coverage action when transcript evidence is partial", async () => {
  const partialScope: Scope = { kind: "roots", roots: ["SAMPLE-3"] };
  const partial = page(partialScope, "SAMPLE-30");
  partial.receipt.coverage.push({
    source: "transcripts",
    host: "sample-host",
    state: "partial",
    through: window.from,
    detail: "Transcript import is behind.",
  });
  // Receipts for the issue links and memberships prove that the empty tree has no session, so
  // its 0 compactions are a recorded 0, not unknown.
  const empty = page(nextScope, "SAMPLE-20");
  for (const source of ["issue links", "memberships"])
    empty.receipt.coverage.push({
      source,
      host: null,
      through: window.to,
      state: "complete",
      detail: null,
    });
  const fetchMock = mockTimelineFetch({
    [timelineQuery("SAMPLE-1")]: () =>
      Response.json({ ...page(firstScope, "SAMPLE-10"), recordedCompactions: 2 }),
    [timelineQuery("SAMPLE-2")]: () => Response.json({ ...empty, recordedCompactions: 0 }),
    [timelineQuery("SAMPLE-3")]: () => Response.json({ ...partial, recordedCompactions: 17 }),
  });
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  try {
    const { container, rerender } = render(view(client, firstScope));
    const screen = within(container);
    const count = () =>
      Number.parseInt(container.querySelector(".scope-summary output")?.textContent ?? "", 10);
    await screen.findByRole("button", { name: "Inspect SAMPLE-10" });
    expect(count()).toBe(2);
    rerender(view(client, nextScope));
    await screen.findByRole("button", { name: "Inspect SAMPLE-20" });
    expect(count()).toBe(0);
    expect(screen.queryByRole("button", { name: /compaction.*coverage/i })).toBeNull();
    rerender(view(client, partialScope));
    await screen.findByRole("button", { name: "Inspect SAMPLE-30" });
    expect(count()).toBe(17);
    fireEvent.click(screen.getByRole("button", { name: /compaction.*coverage/i }));
    expect(container.querySelector<HTMLDetailsElement>("#timeline-coverage")?.open).toBe(true);
    expect(fetchMock).toHaveBeenCalledTimes(3);
  } finally {
    client.clear();
    fetchMock.mockRestore();
  }
});

test("explains unknown parents beside the issue tree count only", async () => {
  const rootScope: Scope = { kind: "roots", roots: [recordedIssue] };
  const projectScope: Scope = { kind: "project", project: "SAMPLE" };
  const rootQuery = timelineQuery(recordedIssue);
  const projectQuery = new URLSearchParams({ ...window, project: "SAMPLE", compactions: "1" });
  projectQuery.sort();
  const coverage = { linksComplete: true, membershipsComplete: true };
  const root = await scopePage(rootQuery, coverage);
  const project = await scopePage(projectQuery.toString(), coverage);
  expect(project.receipt.scope).toEqual(projectScope);
  expect(root.totals.issues).toBe(1);
  expect(project.totals.issues).toBe(1);
  const fetchMock = mockTimelineFetch({
    [rootQuery]: () => Response.json(root),
    [projectQuery.toString()]: () => Response.json(project),
  });
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  try {
    const { container, rerender } = render(view(client, rootScope));
    const screen = within(container);
    await screen.findByRole("button", { name: `Inspect ${recordedIssue}` });
    const issueFigure = container.querySelector(".scope-summary > span:first-child");
    expect(issueFigure?.textContent).toMatch(/\b1 issue\b/i);
    const reason = issueFigure?.querySelector(".work-coverage-note");
    expect(reason?.textContent).toMatch(/\bparents?\b/i);
    expect(reason?.textContent).not.toMatch(/\breach the store\b/i);
    rerender(view(client, projectScope));
    await screen.findByText("1 issue");
    expect(
      container.querySelector(".scope-summary > span:first-child .work-coverage-note")
    ).toBeNull();
  } finally {
    client.clear();
    fetchMock.mockRestore();
  }
});

test.each([
  { name: "complete", linksComplete: true, membershipsComplete: true, source: null },
  {
    name: "partial memberships",
    linksComplete: true,
    membershipsPartial: true,
    source: "memberships",
  },
  {
    name: "unknown issue links",
    membershipsComplete: true,
    source: "issue links",
  },
  {
    name: "partial memberships alongside a populated issue",
    linksComplete: true,
    membershipsPartial: true,
    recordedWork: "own",
    includeEmptyChild: true,
    source: "memberships",
  },
] as const)("labels an issue's empty session count with $name coverage", async (fixture) => {
  const mixed = "includeEmptyChild" in fixture && fixture.includeEmptyChild;
  const issue = mixed ? emptyChild : recordedIssue;
  const scope: Scope = { kind: "roots", roots: [recordedIssue] };
  const query = mixed
    ? timelineQuery(recordedIssue, { to: issueHoursEnd })
    : timelineQuery(recordedIssue);
  const result = await scopePage(query, fixture);
  expect(result.issues.rows.find(({ key }) => key === issue)?.sessions).toBe(0);
  if (mixed) expect(result.issues.rows.find(({ key }) => key === recordedIssue)?.sessions).toBe(1);
  const gap = result.receipt.coverage.find(({ source }) => source === fixture.source);
  if (fixture.source) {
    expect(gap?.state).toBe(fixture.membershipsPartial ? "partial" : "unknown");
    expect(gap?.detail).toBeTruthy();
  }
  const fetchMock = mockTimelineFetch({ [query]: () => Response.json(result) });
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const chart = spyOn(minimapChunk, "load").mockRejectedValue(
    new Error("No canvas in this DOM test.")
  );
  const before = `${location.pathname}${location.search}`;
  try {
    const { container } = render(view(client, scope, result.receipt.window));
    const screen = within(container);
    const inspect = await screen.findByRole("button", { name: `Inspect ${issue}` });
    const effort = inspect.closest(".activity-lane")?.querySelector<HTMLElement>(".row-effort");
    if (!effort) throw new Error("The issue row has no effort cell.");
    if (mixed) {
      const populated = screen.getByRole("button", { name: `Inspect ${recordedIssue}` });
      const populatedEffort = populated.closest(".activity-lane")?.querySelector(".row-effort");
      expect(populatedEffort?.lastElementChild?.textContent).toMatch(/^1 session$/i);
    }
    if (gap) {
      const marker = within(effort).getByRole("button", { name: /\bunknown\b/i });
      expect(marker.textContent).toMatch(/\bsessions?\b/i);
      expect(marker.textContent).toMatch(/\bunknown\b/i);
      expect(effort.textContent).not.toMatch(/\b0 sessions\b/i);
      fireEvent.click(marker);
    } else {
      expect(effort.lastElementChild?.textContent).toMatch(/^0 sessions$/i);
      fireEvent.click(inspect);
    }
    expect(new URLSearchParams(location.search).get("detail")).toBe(`issue:${issue}`);
    const issueRow = result.issues.rows.find(({ key }) => key === issue) ?? expect.unreachable();
    const detail = render(
      <QueryClientProvider client={client}>
        <Inspector
          target={{ kind: "group", group: { kind: "issue", key: issue, row: issueRow } }}
          selection={{ scope, window: result.receipt.window }}
          receipt={result.receipt}
          initialTab="summary"
          backLabel="Back to Timeline"
          close={() => undefined}
          headingRef={null}
          reload={() => undefined}
          ask={() => undefined}
        />
      </QueryClientProvider>
    );
    const inspector = within(detail.container).getByText("Linked sessions").closest("div");
    expect(inspector).not.toBeNull();
    const count = inspector?.querySelector("dd")?.textContent;
    if (gap) {
      const reason = inspector?.querySelector(".work-coverage-note")?.textContent;
      expect(count).toMatch(/\bunknown\b/i);
      expect(reason?.trim()).toBeTruthy();
      const gapDetail = gap.detail ?? expect.unreachable();
      expect(reason).not.toContain(gapDetail);
      expect(container.querySelector("#timeline-coverage")?.textContent).toContain(gapDetail);
    } else {
      expect(count).toMatch(/\b0 sessions\b/i);
    }
  } finally {
    history.replaceState(null, "", before);
    client.clear();
    chart.mockRestore();
    fetchMock.mockRestore();
  }
});

test.each([
  { name: "complete memberships", recordedWork: "own", membershipsPartial: false },
  {
    name: "partial memberships with recorded own work",
    recordedWork: "own",
    membershipsPartial: true,
  },
  {
    name: "partial memberships with recorded subagent work",
    recordedWork: "subagent",
    membershipsPartial: true,
  },
  {
    name: "complete memberships with missing subagent work",
    recordedWork: "own",
    membershipsPartial: false,
    includeUnmeasuredSubagent: true,
  },
] as const)("expanded issue hours qualify empty cohorts for $name", async (fixture) => {
  const query = timelineQuery(recordedIssue, { to: issueHoursEnd });
  const { page, issueRoles } = await scopeFixture(query, {
    ...fixture,
    linksComplete: true,
    membershipsComplete: !fixture.membershipsPartial,
  });
  if (!issueRoles) throw new Error("The fixture has no issue roles.");
  const emptyCohort = fixture.recordedWork === "own" ? "subagents" : "own";
  const unmeasured = "includeUnmeasuredSubagent" in fixture && fixture.includeUnmeasuredSubagent;
  expect(issueRoles.response.issueHours?.[emptyCohort]).toEqual(
    fixture.membershipsPartial || unmeasured ? null : { activeMs: 0, sessions: 0 }
  );
  const fetchMock = mockTimelineFetch({
    [query]: () => Response.json(page),
    [`/api/timeline/roles?${issueRoles.query}`]: () => Response.json(issueRoles.response),
  });
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const chart = spyOn(minimapChunk, "load").mockRejectedValue(
    new Error("No canvas in this DOM test.")
  );
  try {
    const { container } = render(view(client, page.receipt.scope, page.receipt.window));
    const screen = within(container);
    fireEvent.click(await screen.findByRole("button", { name: `Expand ${recordedIssue}` }));
    const region = await screen.findByRole("region", { name: "Issue hours" });
    const hours = region.textContent ?? "";
    const reasonField = emptyCohort === "own" ? "ownReason" : "subagentsReason";
    const reportedReason = issueRoles.response.issueHours?.[reasonField];
    const reason = region.querySelector(".work-coverage-note");
    if (fixture.membershipsPartial) {
      const gap = issueRoles.response.receipt.coverage.find(
        ({ source }) => source === "memberships"
      );
      expect(gap?.state).toBe("partial");
      expect(hours).not.toMatch(/\b0 sessions\b/);
      expect(hours).toMatch(/\bunknown\b/i);
      expect(reportedReason?.trim()).toBeTruthy();
      expect(reason?.textContent?.trim()).toBe(reportedReason);
      expect(hours).not.toContain(gap?.detail ?? expect.unreachable());
    } else if (unmeasured) {
      expect(hours).toMatch(/\b2 h in 1 session\b/i);
      expect(hours).toMatch(/\bunknown\b/i);
      expect(reportedReason).toMatch(/\bwork\b/i);
      expect(reason?.textContent?.trim()).toBe(reportedReason);
    } else {
      expect(hours).toMatch(/\b0 sessions\b/);
      expect(reportedReason).toBeUndefined();
      expect(reason).toBeNull();
    }
  } finally {
    client.clear();
    chart.mockRestore();
    fetchMock.mockRestore();
  }
});

test.each([
  { requested: { hours: 168 }, query: "compactions=1&hours=168&root=SAMPLE-1" },
  {
    requested: { from: "2025-04-05T12:00:00.000Z", to: "2025-04-06T12:00:00.000Z" },
    query:
      "compactions=1&from=2025-04-05T12%3A00%3A00.000Z&root=SAMPLE-1&to=2025-04-06T12%3A00%3A00.000Z",
  },
])(
  "shows the served UTC dates when the requested window is clipped",
  async ({ requested, query }) => {
    const fetchMock = mockTimelineFetch({
      [query]: () => Response.json(page(firstScope, "SAMPLE-10")),
      [timelineQuery("SAMPLE-1")]: () => Response.json(page(firstScope, "SAMPLE-10")),
    });
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    try {
      const { container, rerender } = render(view(client, firstScope, requested));
      const screen = within(container);
      await screen.findByRole("button", { name: "Inspect SAMPLE-10" });
      const caption = container.querySelector(".window-caption");
      expect(caption?.textContent).toMatch(/\bUTC\b/);
      expect([...(caption?.querySelectorAll("time") ?? [])].map((part) => part.dateTime)).toEqual([
        window.from,
        window.to,
      ]);
      expect(screen.getByText(/shorter than requested/i)).toBeDefined();
      rerender(view(client, firstScope));
      await screen.findByRole("button", { name: "Inspect SAMPLE-10" });
      expect(screen.queryByText(/shorter than requested/i)).toBeNull();
    } finally {
      client.clear();
      fetchMock.mockRestore();
    }
  }
);

test.each([
  { outcome: "appends a held continuation under its original root", switchRoots: false },
  { outcome: "discards a held continuation after switching roots", switchRoots: true },
])("Timeline $outcome", async ({ switchRoots }) => {
  const cursor = "opaque-continuation-from-server";
  const former = page(firstScope, "SAMPLE-10", cursor);
  const later = page(nextScope, "SAMPLE-20");
  const continuation: TimelinePage = {
    receipt: former.receipt,
    issues: { rows: [row("SAMPLE-11")], next: null },
  };
  const pending = Promise.withResolvers<Response>();
  const pageRead = Promise.withResolvers<AbortSignal | null | undefined>();
  const fetchMock = mockTimelineFetch({
    [timelineQuery("SAMPLE-1")]: () => Response.json(former),
    [timelineQuery("SAMPLE-1", { cursor, generation })]: (signal) => {
      pageRead.resolve(signal);
      return pending.promise;
    },
    [timelineQuery("SAMPLE-2")]: () => Response.json(later),
  });
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  try {
    const { container, rerender } = render(view(client, firstScope));
    const screen = within(container);
    await screen.findByRole("button", { name: "Inspect SAMPLE-10" });
    fireEvent.click(screen.getByRole("button", { name: /load more open issues/i }));
    const signal = await pageRead.promise;
    expect(signal?.aborted).toBe(false);
    expect(screen.queryByRole("button", { name: "Inspect SAMPLE-11" })).toBeNull();
    if (switchRoots) {
      rerender(view(client, nextScope));
      await screen.findByRole("button", { name: "Inspect SAMPLE-20" });
      expect(signal?.aborted).toBe(true);
    }
    await act(async () => {
      pending.resolve(Response.json(continuation));
    });
    if (switchRoots) {
      expect(screen.getByRole("button", { name: "Inspect SAMPLE-20" })).toBeDefined();
      expect(screen.queryByRole("button", { name: "Inspect SAMPLE-10" })).toBeNull();
      expect(screen.queryByRole("button", { name: "Inspect SAMPLE-11" })).toBeNull();
    } else {
      await screen.findByRole("button", { name: "Inspect SAMPLE-11" });
      expect(screen.getByRole("button", { name: "Inspect SAMPLE-10" })).toBeDefined();
    }
    expect(screen.queryByRole("button", { name: /load more open issues/i })).toBeNull();
    expect(fetchMock).toHaveBeenCalledTimes(switchRoots ? 3 : 2);
  } finally {
    pending.resolve(Response.error());
    client.clear();
    fetchMock.mockRestore();
  }
});

/** The one figure of the summary line whose text starts with `label`. */
const summaryElement = (container: HTMLElement, label: string) =>
  [...container.querySelectorAll(".scope-summary > *")].find((node) =>
    (node.textContent ?? "").startsWith(label)
  );
/** The text of the one figure of the summary line that starts with `label`. */
const summaryFigure = (container: HTMLElement, label: string) =>
  summaryElement(container, label)?.textContent ?? "";

const partialSnapshotsReason = "Some selected issue snapshots could not be read.";

test.each([
  { receipt: "complete", zeroHours: false, compactions: 0 },
  { receipt: "partial", zeroHours: false, compactions: 0 },
  { receipt: "absent", zeroHours: false, compactions: 0 },
  { receipt: "partial", zeroHours: true, compactions: 2 },
] as const)(
  "a root with linked sessions under a $receipt receipt (no hours: $zeroHours, $compactions compactions) states its hours and compactions as recorded or unknown, with the reason",
  async ({ receipt, zeroHours, compactions }) => {
    const query = timelineQuery(recordedIssue, { to: issueHoursEnd });
    const { page: served } = await scopeFixture(query, {
      recordedWork: "own",
      linksComplete: true,
      membershipsComplete: true,
    });
    const parts = served.totals.timeByPart ?? expect.unreachable();
    expect(served.totals.sessions).toBeGreaterThan(0);
    expect(parts.work).toBeGreaterThan(0);
    const coverage = served.receipt.coverage.flatMap((row) =>
      row.source !== "issue snapshots" || receipt === "complete"
        ? [row]
        : receipt === "partial"
          ? [{ ...row, state: "partial" as const, through: null, detail: partialSnapshotsReason }]
          : []
    );
    const zero = <T extends Record<string, number>>(record: T) =>
      Object.fromEntries(Object.keys(record).map((key) => [key, 0])) as T;
    const totals = zeroHours
      ? {
          ...served.totals,
          timeByPart: zero(parts),
          timeByState: zero(served.totals.timeByState ?? {}),
        }
      : served.totals;
    const shown = {
      ...served,
      receipt: { ...served.receipt, coverage },
      totals,
      recordedCompactions: compactions,
    };
    const fetchMock = mockTimelineFetch({ [query]: () => Response.json(shown) });
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    try {
      const { container } = render(view(client, served.receipt.scope, served.receipt.window));
      await within(container).findByRole("button", { name: `Inspect ${recordedIssue}` });
      const effort = summaryFigure(container, "Active effort:");
      const waiting = summaryFigure(container, "Classified waiting:");
      const issues = container.querySelector(".scope-summary > span:first-child")?.textContent;
      const compacted = container.querySelector(".scope-summary output")?.textContent ?? "";
      if (receipt === "complete") {
        for (const figure of [effort, waiting]) {
          expect(figure).not.toContain("recorded");
          expect(figure).not.toContain("Unknown");
        }
        // A receipt that proves the tree proves its 0 compactions too.
        expect(compacted).toBe("0 recorded compactions");
        return;
      }
      const reason =
        receipt === "partial" ? partialSnapshotsReason : unverifiedIssueSnapshotsReason;
      // The issue figure of a tree gives the receipt's own reason, once.
      expect(issues).toContain(reason);
      expect(issues).not.toMatch(/Parent issues unknown/);
      const summary = container.querySelector(".scope-summary")?.textContent ?? "";
      expect(summary.split(reason).length).toBe(2);
      const label = (ms: number) => (ms > 0 && !zeroHours ? /^[\d.<]+ h recorded$/ : /^Unknown$/);
      expect(effort).toStartWith("Active effort: ");
      expect(effort.slice("Active effort: ".length).split(" · ")[0]).toMatch(label(parts.work));
      expect(waiting.slice("Classified waiting: ".length).split(" · ")[0]).toMatch(
        label(parts.waiting)
      );
      // The compactions are those of the same sessions: a 0 is unknown, a positive count a
      // recorded lower bound. Each figure points to the reason beside the issue count.
      expect(compacted.split(" · ")[0]).toBe(
        compactions === 0 ? "Compaction count unknown" : `${compactions} recorded compactions`
      );
      expect(container.querySelector("#timeline-issue-note")?.textContent).toContain(reason);
      expect(
        [
          container.querySelector(".scope-summary output"),
          summaryElement(container, "Active effort:"),
          summaryElement(container, "Classified waiting:"),
        ].map((figure) => figure?.getAttribute("aria-describedby"))
      ).toEqual(["timeline-issue-note", "timeline-issue-note", "timeline-issue-note"]);
    } finally {
      client.clear();
      fetchMock.mockRestore();
    }
  }
);

test.each([
  { issueCoverage: "absent", unknown: true },
  { issueCoverage: "complete", unknown: false },
] as const)(
  "an empty root with a $issueCoverage receipt shows its compactions as unknown beside an unknown session count, and a proved 0 as 0",
  async ({ issueCoverage, unknown }) => {
    const query = timelineQuery(emptyRoot);
    const served = await scopePage(query, {
      issueCoverage,
      linksComplete: true,
      membershipsComplete: true,
    });
    expect(served.recordedCompactions).toBe(0);
    const fetchMock = mockTimelineFetch({ [query]: () => Response.json(served) });
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    try {
      const { container } = render(view(client, emptyScope));
      const screen = within(container);
      await screen.findByText(/Session count unknown|0 linked sessions/);
      const compactions = container.querySelector(".scope-summary output")?.textContent;
      if (!unknown) {
        expect(compactions).toBe("0 recorded compactions");
        return;
      }
      const sessions = summaryElement(container, "Session count unknown");
      expect(sessions?.textContent).toBe("Session count unknown");
      expect(sessions?.getAttribute("aria-describedby")).toBe("timeline-issue-note");
      expect(container.querySelector("#timeline-issue-note")?.textContent).toContain(
        unverifiedIssueSnapshotsReason
      );
      expect(compactions).toBe("Compaction count unknown");
      // The link beside the counts opens a panel that states the same reason in its own row.
      fireEvent.click(screen.getByRole("button", { name: /compaction coverage/i }));
      const panel = container.querySelector<HTMLDetailsElement>("#timeline-coverage");
      expect(panel?.open).toBe(true);
      expect(panel?.textContent).toContain(unverifiedIssueSnapshotsReason);
    } finally {
      client.clear();
      fetchMock.mockRestore();
    }
  }
);

// An 8-hour window, long enough for the chart, whose activity is measured through 03:08.
const longWindow = { from: "2025-04-06T00:00:00.000Z", to: "2025-04-06T08:00:00.000Z" };
const measuredThrough = "2025-04-06T03:08:00.000Z";
const snapshotReason =
  "1 issue in the read model has no retained snapshot. Its ancestors are unknown.";

/** A page of `scope` over the long window whose issue-snapshot receipt is partial, with 2 sessions. */
function partialSnapshotPage(scope: Scope, activityThrough: string): Timeline {
  const base = page(scope, "SAMPLE-10");
  return {
    ...base,
    receipt: {
      ...base.receipt,
      window: longWindow,
      coverage: base.receipt.coverage.map((receipt) =>
        receipt.source === "issue snapshots"
          ? { ...receipt, state: "partial", detail: snapshotReason }
          : receipt
      ),
    },
    totals: { ...base.totals, sessions: 2, activityThrough },
    recordedCompactions: 3,
  };
}

const longQuery = (key: Record<string, string>) => {
  const params = new URLSearchParams({ ...key, ...longWindow, compactions: "1" });
  params.sort();
  return params.toString();
};

test.each([
  { scope: firstScope, key: { root: "SAMPLE-1" } as Record<string, string> },
  {
    scope: { kind: "project", project: "SAMPLE" } as Scope,
    key: { project: "SAMPLE" } as Record<string, string>,
  },
])(
  "a Timeline summary of $scope.kind states the issue snapshots' reason once, beside the issue count, and its other figures point to it",
  async ({ scope, key }) => {
    const fetchMock = mockTimelineFetch({
      [longQuery(key)]: () => Response.json(partialSnapshotPage(scope, measuredThrough)),
    });
    const chart = spyOn(minimapChunk, "load").mockRejectedValue(
      new Error("No canvas in this DOM test.")
    );
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    try {
      const { container } = render(view(client, scope, longWindow));
      await within(container).findByRole("button", { name: "Inspect SAMPLE-10" });
      const summary = container.querySelector(".scope-summary");
      // Four times before: beside the issue count, the compactions, Active effort and waiting.
      expect(summary?.textContent?.split(snapshotReason).length).toBe(2);
      const note = container.querySelector("#timeline-issue-note");
      expect(note?.closest(".scope-summary > span:first-child")).not.toBeNull();
      expect(note?.textContent).toContain(snapshotReason);
      const pointing = [...(summary?.querySelectorAll("[aria-describedby]") ?? [])];
      expect(
        pointing.map((figure) => [
          figure.getAttribute("aria-describedby"),
          figure.textContent?.split(" · ")[0],
        ])
      ).toEqual([
        ["timeline-issue-note", "3 recorded compactions"],
        ["timeline-issue-note", "Active effort: Unknown"],
        ["timeline-issue-note", "Classified waiting: Unknown"],
      ]);
      // Where the data stops comes first after Active effort's figure, before any other note.
      expect(summaryFigure(container, "Active effort:")).toBe(
        `Active effort: Unknown · measured through ${stamp(measuredThrough)} UTC`
      );
    } finally {
      client.clear();
      chart.mockRestore();
      fetchMock.mockRestore();
    }
  }
);

test.each([
  { activityThrough: measuredThrough, legend: `Not measured after ${stamp(measuredThrough)} UTC` },
  { activityThrough: longWindow.to, legend: "Incomplete activity coverage" },
])("the chart legend names the shading $legend", async ({ activityThrough, legend }) => {
  const fetchMock = mockTimelineFetch({
    [longQuery({ root: "SAMPLE-1" })]: () =>
      Response.json(partialSnapshotPage(firstScope, activityThrough)),
  });
  const chart = spyOn(minimapChunk, "load").mockRejectedValue(
    new Error("No canvas in this DOM test.")
  );
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  try {
    const { container } = render(view(client, firstScope, longWindow));
    await within(container).findByRole("button", { name: "Inspect SAMPLE-10" });
    const shading = container.querySelector(".plot-legend .activity-coverage-key")?.parentElement;
    expect(shading?.textContent?.trim()).toBe(legend);
  } finally {
    client.clear();
    chart.mockRestore();
    fetchMock.mockRestore();
  }
});
