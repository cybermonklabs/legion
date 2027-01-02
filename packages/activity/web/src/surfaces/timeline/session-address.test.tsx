import { expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import type { BoundFunctions, queries } from "@testing-library/react";
import type { Receipt, Selection } from "../../../../shared/contract";
import type {
  IssueRow,
  RoleRow,
  SessionRow,
  Timeline,
  TimelinePage,
} from "../../../../shared/timeline";
import { registerDom } from "../../../test/dom";

const window = { from: "2025-01-01T00:00:00.000Z", to: "2025-01-02T00:00:00.000Z" };
const { fireEvent, render, waitFor, within } = await registerDom(
  `http://activity.test/timeline?project=DEMO&from=${window.from}&to=${window.to}&issue=DEMO-5&host=box-b&session=session-9`
);
// The page imports React DOM, which must load after the DOM registration above.
const { default: timeline, minimapChunk } = await import("./index");

const selection: Selection = { scope: { kind: "project", project: "DEMO" }, window };
const receipt: Receipt = {
  scope: selection.scope,
  window,
  label: "DEMO project",
  generation: "address-generation",
  publishedAt: window.to,
  refreshError: null,
  coverage: [
    { source: "read model", host: null, through: window.to, state: "complete", detail: null },
  ],
};
const buckets = Array<number>(24).fill(0);
const measures = {
  timeByState: null,
  timeByPart: null,
  partialWorkSessions: 0,
  activityThrough: window.to,
};
const issue = (key: string): IssueRow => ({
  key,
  title: `Work of ${key}`,
  status: "in_progress",
  sessions: 3,
  buckets,
  ...measures,
  marks: [],
});
const role = (name: string): RoleRow => ({ role: name, sessions: 2, buckets, ...measures });
const session = (host: string, id: string, title: string): SessionRow => ({
  host,
  sessionId: id,
  title,
  startedAt: "2025-01-01T02:00:00.000Z",
  endedAt: "2025-01-01T03:00:00.000Z",
  evidence: ["title"],
  buckets,
  ...measures,
});
const timelinePage: Timeline = {
  receipt,
  totals: { issues: 2, sessions: 3, ...measures },
  bucketMs: 3_600_000,
  density: buckets,
  issues: { rows: [issue("DEMO-4")], next: "issues-2" },
};
// The addressed issue is on the second page of the issues, its role on the second page of its
// roles, and the session on the second page of that role's sessions. The first page of that
// role has a session with the same id on another host, which the address does not name.
const laterIssues: TimelinePage = { receipt, issues: { rows: [issue("DEMO-5")], next: null } };
const sessionPages: Record<string, Record<string, SessionRow[]>> = {
  implementer: { "": [session("box-a", "session-1", "Write the parser")] },
  tester: {
    "": [session("box-a", "session-9", "Test on the other box")],
    next: [session("box-b", "session-9", "Test the parser")],
  },
};

let finishedRows: IssueRow[] = [];

// Holds the second page of the issues until the test releases it.
let issuesGate: Promise<void> = Promise.resolve();

function serve(reads: URL[]) {
  return spyOn(globalThis, "fetch").mockImplementation((async (input: string | URL | Request) => {
    const url = new URL(
      String(input instanceof Request ? input.url : input),
      "http://activity.test"
    );
    reads.push(url);
    const cursor = url.searchParams.get("cursor") ?? "";
    if (url.pathname === "/api/timeline") {
      if (url.searchParams.get("finished") === "1")
        return Response.json({ receipt, issues: { rows: finishedRows, next: null } });
      if (cursor !== "issues-2")
        return Response.json({
          ...timelinePage,
          ...(finishedRows.length > 0 && { finishedIssues: finishedRows.length }),
        });
      await issuesGate;
      return Response.json(laterIssues);
    }
    // Two pages of roles: the addressed session's role is on the second.
    if (url.pathname === "/api/timeline/roles")
      return Response.json({
        receipt,
        roles:
          cursor === ""
            ? { rows: [role("implementer")], next: "more" }
            : { rows: [role("tester")], next: null },
        total: 2,
      });
    const rows = sessionPages[url.searchParams.get("role") ?? ""]?.[cursor];
    if (url.pathname === "/api/timeline/sessions" && rows)
      return Response.json({
        receipt,
        sessions: {
          rows,
          next: cursor === "" && url.searchParams.get("role") === "tester" ? "next" : null,
        },
      });
    return Response.json({ error: { code: "not_found", message: url.pathname } }, { status: 404 });
  }) as typeof fetch);
}

async function withPage(
  queryParameters: URLSearchParams,
  check: (
    page: BoundFunctions<typeof queries>,
    written: (URLSearchParams | null)[],
    reads: URL[]
  ) => Promise<void>
) {
  // Each test starts with no detail open: an earlier test's detail stays in the shared history.
  const start = new URL(location.href);
  start.searchParams.delete("detail");
  history.replaceState(null, "", start);
  const reads: URL[] = [];
  const fetchSpy = serve(reads);
  const chart = spyOn(minimapChunk, "load").mockImplementation(() =>
    Promise.reject(new Error("No chart in this test."))
  );
  const viewport = globalThis.innerHeight;
  Object.defineProperty(globalThis, "innerHeight", { value: 6_000, configurable: true });
  const written: (URLSearchParams | null)[] = [];
  try {
    const { container, unmount } = render(
      <QueryClientProvider
        client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
      >
        <timeline.Component
          selection={selection}
          setSelection={() => {}}
          onWindowRead={() => {}}
          queryParameters={queryParameters}
          setQueryParameters={(next) => written.push(next)}
          ask={() => {}}
        />
      </QueryClientProvider>
    );
    try {
      await check(within(container), written, reads);
    } finally {
      unmount();
    }
  } finally {
    Object.defineProperty(globalThis, "innerHeight", { value: viewport, configurable: true });
    chart.mockRestore();
    fetchSpy.mockRestore();
  }
}

const address = new URLSearchParams({ issue: "DEMO-5", host: "box-b", session: "session-9" });
/** The detail the page's URL opens, or null: a found session opens the shared detail. */
const detail = () => new URLSearchParams(location.search).get("detail");

test("the timeline declares the session address, so the app accepts it", () => {
  expect(timeline.queryParameters.map(({ name }) => name)).toEqual(["issue", "host", "session"]);
  expect(timeline.queryParameters.every(({ resetOnScopeChange }) => resetOnScopeChange)).toBe(true);
});

test("an address that names a session opens its detail, with its issue and role expanded", async () => {
  let release = () => {};
  issuesGate = new Promise((resolve) => {
    release = resolve;
  });
  try {
    await withPage(address, async (page, written, reads) => {
      // While the page reads later pages of the issues, it does not say the session is missing.
      await page.findByRole("button", { name: "Expand DEMO-4" });
      await waitFor(() => expect(reads.some((url) => url.searchParams.has("cursor"))).toBe(true));
      expect(page.queryByText(/did not find the session/)).toBeNull();
      release();
      await waitFor(() => expect(detail()).toBe("session:DEMO-5:tester:box-b:session-9"));
      // The issue, its role and the session show in the tree, though each is on a later page.
      await page.findByRole("button", { name: "Inspect Test the parser" });
      expect(page.getByRole("button", { name: "Collapse Tester for DEMO-5" })).toBeDefined();
      expect(page.queryByRole("button", { name: "Load more roles" })).toBeNull();
      expect(page.getByRole("button", { name: "Collapse DEMO-5" })).toBeDefined();
      // The roles and sessions of the addressed issue only, each read with the page's generation.
      expect(
        reads
          .filter(({ pathname }) => pathname === "/api/timeline")
          .map((url) => url.searchParams.get("cursor"))
      ).toEqual([null, "issues-2"]);
      const found = reads.filter(({ pathname }) => pathname !== "/api/timeline");
      expect(found.every((url) => url.searchParams.get("issue") === "DEMO-5")).toBe(true);
      expect(found.every((url) => url.searchParams.get("generation") === receipt.generation)).toBe(
        true
      );
      // Opening the addressed session leaves the address as it is.
      expect(written).toEqual([]);
    });
  } finally {
    release();
    issuesGate = Promise.resolve();
  }
});

test("an address whose session the issue does not have says so and opens nothing", async () => {
  await withPage(
    new URLSearchParams({ issue: "DEMO-5", host: "box-c", session: "session-9" }),
    async (page, written) => {
      await page.findByText(
        "This page did not find the session in its address among DEMO-5's sessions. The session may be outside this window, or its issue on a later page."
      );
      expect(page.queryByRole("complementary")).toBeNull();
      expect(written).toEqual([]);
    }
  );
});

// Fails if an address with no host opens nothing and says nothing: the rows link a session so
// when its records do not say where it ran.
test("an address with no host opens the issue's session with that id", async () => {
  await withPage(new URLSearchParams({ issue: "DEMO-5", session: "session-1" }), async (page) => {
    await waitFor(() => expect(detail()).toMatch(/^session:DEMO-5:[^:]+:box-a:session-1$/));
    expect(page.queryByText(/did not find the session/)).toBeNull();
  });
});

test("an address with no host whose session the issue does not have says so and opens nothing", async () => {
  await withPage(
    new URLSearchParams({ issue: "DEMO-5", session: "session-7" }),
    async (page, written) => {
      await page.findByText(/did not find the session in its address among DEMO-5's sessions/);
      expect(page.queryByRole("complementary")).toBeNull();
      expect(written).toEqual([]);
    }
  );
});

test("an address whose issue is not among the rows says so without reading roles", async () => {
  await withPage(
    new URLSearchParams({ issue: "DEMO-6", host: "box-b", session: "session-9" }),
    async (page, _written, reads) => {
      await page.findByText(/did not find the session in its address among DEMO-6's sessions/);
      // Every page of the issues was read to look for it.
      expect(reads.map(({ pathname }) => pathname)).toEqual(["/api/timeline", "/api/timeline"]);
    }
  );
});

test("an address whose issue is done opens the finished issues and its session", async () => {
  finishedRows = [{ ...issue("DEMO-7"), status: "done" }];
  try {
    await withPage(
      new URLSearchParams({ issue: "DEMO-7", host: "box-a", session: "session-1" }),
      async (page, written, reads) => {
        await waitFor(() => expect(detail()).toMatch(/^session:DEMO-7:[^:]+:box-a:session-1$/));
        expect(page.getByRole("button", { name: "Collapse 1 finished issue" })).toBeDefined();
        expect(page.getByRole("button", { name: "Collapse DEMO-7" })).toBeDefined();
        expect(page.queryByText(/did not find the session/)).toBeNull();
        expect(
          reads
            .filter(({ pathname }) => pathname === "/api/timeline")
            .map((url) => url.searchParams.get("finished"))
        ).toEqual([null, null, "1"]);
        expect(written).toEqual([]);
      }
    );
  } finally {
    finishedRows = [];
  }
});

test("opening a session or an issue opens its detail and leaves the session address alone", async () => {
  await withPage(new URLSearchParams(), async (page, written, reads) => {
    // With no address, the page reads only the first page of the issues.
    await page.findByRole("button", { name: "Expand DEMO-4" });
    expect(reads.map(({ pathname }) => pathname)).toEqual(["/api/timeline"]);
    fireEvent.click(page.getByRole("button", { name: "Load more open issues" }));
    fireEvent.click(await page.findByRole("button", { name: "Expand DEMO-5" }));
    fireEvent.click(await page.findByRole("button", { name: "Expand Implementer for DEMO-5" }));
    fireEvent.click(await page.findByRole("button", { name: "Inspect Write the parser" }));
    expect(detail()).toMatch(/^session:DEMO-5:[^:]+:box-a:session-1$/);
    fireEvent.click(page.getByRole("button", { name: "Inspect DEMO-4" }));
    expect(detail()).toBe("issue:DEMO-4");
    expect(written).toEqual([]);
  });
});

test("opening the addressed session again or an issue keeps the session address", async () => {
  await withPage(
    new URLSearchParams({ issue: "DEMO-5", host: "box-a", session: "session-1" }),
    async (page, written) => {
      const row = await page.findByRole("button", { name: "Inspect Write the parser" });
      await waitFor(() => expect(detail()).toMatch(/^session:DEMO-5:[^:]+:box-a:session-1$/));
      fireEvent.click(row);
      fireEvent.click(page.getByRole("button", { name: "Inspect DEMO-4" }));
      expect(detail()).toBe("issue:DEMO-4");
      expect(written).toEqual([]);
    }
  );
});

// Fails if the session address pushes its session over a detail the URL already names.
test("a session address opens nothing over a detail the URL already names", async () => {
  await withPage(address, async (page) => {
    history.replaceState(null, "", `${location.pathname}${location.search}&detail=issue:DEMO-4`);
    const pushes = spyOn(history, "pushState");
    try {
      await page.findByRole("button", { name: "Inspect Test the parser" });
      expect(pushes).not.toHaveBeenCalled();
      expect(detail()).toBe("issue:DEMO-4");
    } finally {
      pushes.mockRestore();
    }
  });
});
