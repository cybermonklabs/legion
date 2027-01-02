import { afterEach, expect, mock, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import type { MouseEvent } from "react";
import type { Receipt } from "../../../shared/contract";
import type {
  IssueRow,
  Markers,
  RoleRow,
  Roles,
  SessionRow,
  Sessions,
  Timeline,
} from "../../../shared/timeline";
import { registerDom } from "../../test/dom";
import type { SurfaceDescriptor, SurfaceProps } from "../surface";

const from = "2026-12-31T00:00:00.000Z";
const to = "2027-01-01T00:00:00.000Z";
const page = `/timeline?root=DEMO-3&from=${from}&to=${to}`;
const { act, fireEvent, render, waitFor, within } = await registerDom(
  `http://activity.test${page}`
);
const { openDetail } = await import("./open");

const generation = "detail-generation";
const issue: IssueRow = {
  key: "DEMO-5",
  title: "Fix the parser",
  status: "in_progress",
  sessions: 2,
  buckets: [0, 1],
  timeByState: null,
  timeByPart: null,
  partialWorkSessions: 0,
  activityThrough: null,
  marks: [],
};
const role: RoleRow = {
  role: "architect",
  sessions: 2,
  buckets: [0, 1],
  timeByState: null,
  timeByPart: null,
  partialWorkSessions: 0,
  activityThrough: null,
};
const sessionRow = (sessionId: string, title: string): SessionRow => ({
  host: "host-a",
  sessionId,
  title,
  startedAt: from,
  endedAt: to,
  evidence: ["claim"],
  buckets: [0, 1],
  timeByState: null,
  timeByPart: null,
  partialWorkSessions: 0,
  activityThrough: null,
});
const receipt: Receipt = {
  scope: { kind: "roots", roots: ["DEMO-5"] },
  window: { from, to },
  label: "DEMO-5",
  generation,
  publishedAt: to,
  refreshError: null,
  coverage: [{ source: "read model", host: null, through: to, state: "complete", detail: null }],
};
const timelinePage: Timeline = {
  receipt,
  totals: {
    issues: 1,
    sessions: 2,
    timeByState: null,
    timeByPart: null,
    partialWorkSessions: 0,
    activityThrough: null,
  },
  bucketMs: 3_600_000,
  density: [0, 1],
  issues: { rows: [issue], next: null },
};
const rolesPage: Roles = { receipt, roles: { rows: [role], next: null }, total: 1 };
const firstSessions: Sessions = {
  receipt,
  sessions: { rows: [sessionRow("session-1", "Read the parser")], next: "more-sessions" },
};
const lastSessions: Sessions = {
  receipt,
  sessions: { rows: [sessionRow("session-2", "Write the fix")], next: null },
};
const noMarkers: Markers = { receipt, markers: { rows: [], next: null } };

function Probe({ ask, selection }: SurfaceProps) {
  return (
    <main>
      <button
        key={location.search.includes("detail=") ? "under-detail" : "page"}
        type="button"
        aria-label="Inspect DEMO-5"
        onClick={(event: MouseEvent<HTMLButtonElement>) =>
          openDetail(
            { kind: "group", group: { kind: "issue", key: "DEMO-5" } },
            { opener: event.currentTarget }
          )
        }
      >
        Inspect DEMO-5
      </button>
      <button type="button" onClick={() => ask(selection)}>
        Ask here
      </button>
    </main>
  );
}

const probe: SurfaceDescriptor = {
  path: "/timeline",
  label: "Timeline",
  order: 1,
  Component: Probe,
};
mock.module("../routes", () => ({
  surfaces: [probe],
  resolveSurface: (path: string) => (path === "/timeline" || path === "/" ? probe : undefined),
}));
const { App } = await import("../app");

const reads: URL[] = [];

function reply(url: URL): Response {
  const params = url.searchParams;
  if (url.pathname === "/api/timeline") return Response.json(timelinePage);
  if (url.pathname === "/api/timeline/roles") return Response.json(rolesPage);
  if (url.pathname === "/api/timeline/sessions")
    return Response.json(params.get("cursor") === null ? firstSessions : lastSessions);
  if (url.pathname === "/api/timeline/markers") return Response.json(noMarkers);
  return Response.json({ error: { code: "not_found", message: url.pathname } }, { status: 404 });
}

function serve(answer: (url: URL) => Response = reply) {
  return spyOn(globalThis, "fetch").mockImplementation(
    Object.assign(
      async (input: RequestInfo | URL) => {
        const url = new URL(
          String(input instanceof Request ? input.url : input),
          "http://activity.test"
        );
        reads.push(url);
        return answer(url);
      },
      { preconnect: globalThis.fetch.preconnect }
    )
  );
}

function shell() {
  render(
    <QueryClientProvider
      client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
    >
      <App />
    </QueryClientProvider>
  );
  return within(document.body);
}

afterEach(() => {
  reads.length = 0;
  history.replaceState(null, "", page);
});

test("an address with a detail opens it over the page it belongs to", async () => {
  const fetchSpy = serve();
  try {
    history.replaceState(null, "", `${page}&detail=issue:DEMO-5`);
    const view = shell();
    await view.findByText("Fix the parser");
    expect(view.getByRole("button", { name: "Back to Timeline" })).toBeDefined();
    expect(view.queryByRole("button", { name: "Inspect DEMO-5" })).toBeNull();
    expect(document.title).toContain("DEMO-5");
    const read = reads.find(({ pathname }) => pathname === "/api/timeline");
    expect(read?.searchParams.get("root")).toBe("DEMO-5");
  } finally {
    fetchSpy.mockRestore();
  }
});

test("the open detail is not a side column or a dialog, and the page stays mounted", async () => {
  const fetchSpy = serve();
  try {
    history.replaceState(null, "", `${page}&detail=issue:DEMO-5`);
    const view = shell();
    const detail = await view.findByTestId("activity-detail");
    expect(view.queryByRole("dialog")).toBeNull();
    expect(detail.closest("[hidden]")).toBeNull();
    const hidden = document.querySelector("main")?.closest("[hidden]");
    expect(hidden).not.toBeNull();
    expect(
      within(hidden as HTMLElement).getByRole("button", { name: "Inspect DEMO-5", hidden: true })
    ).toBeDefined();
  } finally {
    fetchSpy.mockRestore();
  }
});

test("the stylesheet reserves no side column and no sheet for the detail", async () => {
  const styles = await Bun.file(new URL("../styles.css", import.meta.url)).text();
  expect(styles).not.toContain("has-inspector");
  expect(styles).not.toContain("activity-inspector-dialog");
});

test("Back closes the detail and gives the focus to the row that opened it", async () => {
  const fetchSpy = serve();
  try {
    const view = shell();
    const opener = await view.findByRole("button", { name: "Inspect DEMO-5" });
    fireEvent.click(opener);
    await view.findByText("Fix the parser");
    expect(new URLSearchParams(location.search).get("detail")).toBe("issue:DEMO-5");
    fireEvent.click(view.getByRole("button", { name: "Back to Timeline" }));
    await waitFor(() => expect(new URLSearchParams(location.search).has("detail")).toBe(false));
    await waitFor(() =>
      expect(document.activeElement?.getAttribute("aria-label")).toBe("Inspect DEMO-5")
    );
    expect(opener.isConnected).toBe(false);
    expect(view.queryByTestId("activity-detail")).toBeNull();
  } finally {
    fetchSpy.mockRestore();
  }
});

test("the browser's Back button closes the detail", async () => {
  const fetchSpy = serve();
  try {
    const view = shell();
    fireEvent.click(await view.findByRole("button", { name: "Inspect DEMO-5" }));
    await view.findByTestId("activity-detail");
    act(() => {
      history.back();
    });
    await waitFor(() => expect(view.queryByTestId("activity-detail")).toBeNull());
    expect(new URLSearchParams(location.search).has("detail")).toBe(false);
  } finally {
    fetchSpy.mockRestore();
  }
});

test("a session address reads the session pages until it finds the session", async () => {
  const fetchSpy = serve();
  try {
    history.replaceState(null, "", `${page}&detail=session:DEMO-5:architect:host-a:session-2`);
    const view = shell();
    await view.findByRole("heading", { name: "Write the fix" });
    expect(view.getByText(/Architect on DEMO-5 · started/)).toBeDefined();
    expect(reads.filter(({ pathname }) => pathname === "/api/timeline/sessions")).toHaveLength(2);
  } finally {
    fetchSpy.mockRestore();
  }
});

test("a session no page holds says it is not in this window", async () => {
  const fetchSpy = serve((url) =>
    url.pathname === "/api/timeline/sessions" ? Response.json(lastSessions) : reply(url)
  );
  try {
    history.replaceState(null, "", `${page}&detail=session:DEMO-5:architect:host-a:session-404`);
    const view = shell();
    await view.findByText(/not in this window/i);
    expect(view.getByRole("button", { name: "Back to Timeline" })).toBeDefined();
    expect(view.queryByText("Write the fix")).toBeNull();
  } finally {
    fetchSpy.mockRestore();
  }
});

test("an address that names no detail says so and keeps the way back", async () => {
  const fetchSpy = serve();
  try {
    history.replaceState(null, "", `${page}&detail=issue:`);
    const view = shell();
    await view.findByText(/does not name/i);
    expect(view.getByRole("button", { name: "Back to Timeline" })).toBeDefined();
  } finally {
    fetchSpy.mockRestore();
  }
});

test.each([
  ["issue:DEMO-5", "Fix the parser", [["DEMO-5", null]]],
  [
    "session:DEMO-5:architect:host-a:session-2",
    /Architect on DEMO-5 · started/,
    [[null, "session-2"]],
  ],
  ["role:DEMO-5:architect", /2 sessions on DEMO-5/, []],
] as const)(
  "the %s detail reads the pull request lines of an issue or a session only",
  async (detail, shown, pulls) => {
    const fetchSpy = serve();
    try {
      history.replaceState(null, "", `${page}&detail=${detail}`);
      const view = shell();
      await view.findByText(shown);
      if (pulls.length > 0) await view.findByRole("heading", { name: "Pull requests" });
      else expect(view.queryByRole("heading", { name: "Pull requests" })).toBeNull();
      expect(
        reads
          .filter(({ pathname }) => pathname === "/api/timeline/pull-lines")
          .map(({ searchParams }) => [searchParams.get("issue"), searchParams.get("session")])
      ).toEqual(pulls.map((pair) => [...pair]));
    } finally {
      fetchSpy.mockRestore();
    }
  }
);
