import { afterEach, expect, type Mock, spyOn, test } from "bun:test";
import type { IssueReadV2 } from "@legion/contracts/dispatch-api-v2";
import { act, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter, Route, Routes } from "react-router-dom";
import { stubKnownSessions } from "../../__tests__/known-sessions-stub";
import { renderWithQueries } from "../../__tests__/query-provider";
import { ApiError, api } from "../../api/client";
import { eventRefreshTargets } from "../../api/event-refresh";
import { refreshQueries } from "../../api/query-refresh";
import type { DispatchEvent } from "../../api/types";
import { issueDetails } from "../issue-page/decisions-filter/decisions-fixtures";
import { ActivityIssuePage } from "./ActivityIssuePage";
import { ActivitySessionPage } from "./ActivitySessionPage";
import {
  FIXTURE_AGENTS,
  FIXTURE_ISSUE,
  FIXTURE_PULL,
  FIXTURE_TITLE,
  fixtureIssueSessions,
  fixturePulls,
  fixtureSessionDetail,
  fixtureStuckPage,
} from "./activity-fixture";
import { ACTIVITY_ISSUE_PATH, ACTIVITY_SESSION_PATH } from "./detail-address";

const TO = "2027-01-02T07:00:00.000Z";
const FROM = "2027-01-01T07:00:00.000Z";
const NOW = Date.parse(TO);
const WINDOW = { from: FROM, to: TO };
const SCOPE = `from=${encodeURIComponent(FROM)}&to=${encodeURIComponent(TO)}`;
const LIVE = "project=INFRA";
const [ARCHITECT, IMPLEMENTER, TESTER, REVIEWER] = FIXTURE_AGENTS;

const stubs: { mockRestore(): void }[] = [];

afterEach(() => {
  for (const stub of stubs.splice(0)) stub.mockRestore();
});

function event(
  seq: number,
  minutesAgo: number,
  given: Pick<DispatchEvent, "actor" | "payload" | "type">
): DispatchEvent {
  return {
    created_at: new Date(NOW - minutesAgo * 60_000).toISOString(),
    id: seq,
    issue_key: FIXTURE_ISSUE,
    notify: false,
    seq,
    ...given,
  } as DispatchEvent;
}

function issueEvents(): DispatchEvent[] {
  const person = { id: "devon", kind: "user" as const };
  const architect = { id: ARCHITECT?.id ?? "", kind: "session" as const };
  return [
    event(3, 30, {
      actor: person,
      payload: {
        anchor: null,
        artifact_name: "",
        ask_id: null,
        author: person,
        body: "Keep the old queue for one day.\nWe may need to go back.",
        created_at: new Date(NOW - 30 * 60_000).toISOString(),
        edited_at: null,
        id: "comment-3",
        issue_key: FIXTURE_ISSUE,
        reply_to: null,
        resolved: false,
        resolved_at: null,
        resolved_by: null,
        turn: null,
      },
      type: "comment.created",
    }),
    event(2, 600, {
      actor: architect,
      payload: {
        ...issueDetails(),
        changed: ["status"],
        key: FIXTURE_ISSUE,
        status: "in_progress",
      },
      type: "issue.updated",
    }),
    event(1, 2 * 24 * 60, {
      actor: architect,
      payload: {
        ancestors: [],
        claim: { actor: architect, at: FROM },
        key: FIXTURE_ISSUE,
        reason: "claimed",
        repo: null,
        resolved_repo: null,
        status: "todo",
      },
      type: "issue.claimed",
    }),
  ];
}

const ISSUE_ROUTE = "/api/v2/issues/{key}";

function issueRead(key: string, given: Partial<IssueReadV2> = {}): IssueReadV2 {
  const own = key === FIXTURE_ISSUE;
  return {
    ...issueDetails(),
    eligible: true,
    key,
    open_asks: [],
    status: own ? "needs_review" : "in_progress",
    title: own ? FIXTURE_TITLE : "Give the grading cluster a second node pool",
    unmet_blockers: [],
    ...(own ? given : {}),
  } as unknown as IssueReadV2;
}

type Read = (path: string, params: { id?: string; key?: string }, query: object) => unknown;

function reads(issue: Partial<IssueReadV2> = {}): Read {
  return (path, params) => {
    switch (path) {
      case ISSUE_ROUTE:
        return issueRead(params.key ?? "", issue);
      case "/api/v2/issues/{key}/activity/sessions":
        return fixtureIssueSessions(WINDOW, NOW);
      case "/api/v2/sessions/{id}/activity":
        return fixtureSessionDetail(params.id ?? "", WINDOW, NOW);
      case "/api/v2/activity":
        return fixtureStuckPage(WINDOW, NOW);
      case "/api/v2/issues/{key}/pull-requests":
        return fixturePulls();
      default:
        throw new Error(`unexpected read of ${path}`);
    }
  };
}

function readWith(read: Read): typeof api.get {
  return (async (path: string, params: { id?: string; key?: string }, query: object) =>
    read(path, params, query)) as unknown as typeof api.get;
}

function stubReads(issue: Partial<IssueReadV2> = {}): Mock<typeof api.get> {
  stubs.push(stubKnownSessions());
  stubs.push(spyOn(api, "getIssueEvents").mockResolvedValue(issueEvents()));
  const get = spyOn(api, "get").mockImplementation(readWith(reads(issue)));
  stubs.push(get);
  return get;
}

function renderAt(address: string) {
  return renderWithQueries(
    <MemoryRouter
      future={{ v7_relativeSplatPath: true, v7_startTransition: true }}
      initialEntries={[address]}
    >
      <Routes>
        <Route element={<ActivityIssuePage />} path={ACTIVITY_ISSUE_PATH} />
        <Route element={<ActivitySessionPage />} path={ACTIVITY_SESSION_PATH} />
      </Routes>
    </MemoryRouter>
  );
}

function chartRows(page: HTMLElement): string[] {
  return [...page.querySelectorAll("[data-chart-row]")].map(
    (row) => row.getAttribute("data-chart-row") ?? ""
  );
}

test("the issue page says what the issue waits for and who works on it, then draws a lane per agent", async () => {
  const get = stubReads();
  const view = renderAt(`/activity/issues/${FIXTURE_ISSUE}?${SCOPE}`);
  try {
    const page = await screen.findByTestId("activity-issue");
    expect(await within(page).findByRole("heading", { level: 1 })).toHaveTextContent(
      `${FIXTURE_ISSUE}${FIXTURE_TITLE}`
    );
    const wait = await within(page).findByTestId("activity-issue-wait");
    await waitFor(() =>
      expect(wait).toHaveTextContent("Waits for an agent to act on devon’s comment")
    );
    expect(wait).toHaveTextContent("(30 min ago) · reviewer, architect at work now");
    expect(within(wait).getByRole("link", { name: "reviewer" })).toHaveAttribute(
      "href",
      expect.stringContaining(`/activity/sessions/${REVIEWER?.id}?`)
    );
    expect(within(page).getByText(/^Data to 2 Jan 07:00 UTC$/u)).toBeInTheDocument();
    expect(get).toHaveBeenCalledWith(
      ISSUE_ROUTE,
      { key: FIXTURE_ISSUE },
      { as_of: TO, exclude: ["artifacts"], include: ["open_asks", "progress"] },
      expect.anything()
    );

    await waitFor(() => expect(chartRows(page)).toContain("subagents-parent-unknown"));
    const rows = chartRows(page);
    expect(rows[0]).toBe("people");
    expect(rows.filter((id) => FIXTURE_AGENTS.some((agent) => agent.id === id))).toEqual([
      REVIEWER?.id,
      ARCHITECT?.id,
      IMPLEMENTER?.id,
      TESTER?.id,
      FIXTURE_AGENTS[4]?.id,
    ]);
    expect(rows).toContain(`${IMPLEMENTER?.id}-subagents`);
    const implementer = page.querySelector(`[data-chart-row="${IMPLEMENTER?.id}"]`) as HTMLElement;
    expect(within(implementer).getByRole("link", { name: "implementer" })).toHaveAttribute(
      "href",
      expect.stringContaining(`/activity/sessions/${IMPLEMENTER?.id}?`)
    );
    expect(implementer.querySelectorAll("[data-chart-compaction]")).toHaveLength(2);
    expect(get).toHaveBeenCalledWith(
      "/api/v2/issues/{key}/activity/sessions",
      { key: FIXTURE_ISSUE },
      expect.objectContaining({ from: FROM, project: "INFRA", to: TO }),
      expect.anything()
    );
  } finally {
    view.unmount();
  }
});

test("a live issue page reads each record now and its links carry no window", async () => {
  const get = stubReads();
  const view = renderAt(`/activity/issues/${FIXTURE_ISSUE}?project=INFRA`);
  try {
    const page = await screen.findByTestId("activity-issue");
    await waitFor(() => expect(chartRows(page)).toContain(IMPLEMENTER?.id));
    const issueReads = get.mock.calls.filter(([path]) => path === ISSUE_ROUTE);
    expect(issueReads.length).toBeGreaterThan(0);
    for (const [, , query] of issueReads) expect(query).not.toHaveProperty("as_of");
    for (const [, options] of (api.getIssueEvents as Mock<typeof api.getIssueEvents>).mock.calls) {
      expect(options).not.toHaveProperty("as_of");
    }
    const sessionReads = get.mock.calls.filter(
      ([path]) => path === "/api/v2/issues/{key}/activity/sessions"
    );
    for (const [, , query] of sessionReads) expect(query).not.toHaveProperty("cut");
    const observed = fixtureIssueSessions(WINDOW, NOW).observed_at;
    const link = page.querySelector(`[data-chart-row="${IMPLEMENTER?.id}"] a`);
    const address = new URL(link?.getAttribute("href") ?? "", "https://dispatch.test");
    expect(address.searchParams.get("cut")).toBe(observed);
    expect(address.searchParams.has("from")).toBe(false);
    expect(address.searchParams.has("to")).toBe(false);
  } finally {
    view.unmount();
  }
});

test("the issue page splits the time by role and lists its pull requests, open first", async () => {
  stubReads();
  const view = renderAt(`/activity/issues/${FIXTURE_ISSUE}?${LIVE}`);
  try {
    const page = await screen.findByTestId("activity-issue");
    const time = await within(page).findByRole("region", { name: /^Where the time went/u });
    expect(time.querySelector('[data-time-row="role-implementer"]')).toHaveTextContent(
      /h work · model .* · tools .* · waiting /u
    );
    expect(time.querySelector('[data-time-row="subagents-parent-unknown"]')).toHaveTextContent(
      "other subagents"
    );
    const pulls = await within(page).findByRole("region", { name: /^Pull requests/u });
    await waitFor(() => expect(pulls.querySelectorAll("[data-pull]")).toHaveLength(3));
    expect(pulls).toHaveTextContent("1 merged · 1 closed · 1 open");
    const [open, merged] = [...pulls.querySelectorAll("[data-pull]")];
    expect(open).toHaveTextContent(`open#${FIXTURE_PULL.number} Queue grading Jobs`);
    expect(open).toHaveTextContent("waits for review");
    expect(merged).toHaveTextContent("merged#22597");
    expect(within(page).getByRole("region", { name: "Longest tool calls" })).toHaveTextContent(
      "bash"
    );
  } finally {
    view.unmount();
  }
});

test("an open question outranks every other wait, and names who must answer it", async () => {
  stubReads({
    open_asks: [
      {
        asked_of: "sam@example.com",
        created_at: new Date(NOW - 90 * 60_000).toISOString(),
        id: "ask-1",
        question: "Should the **old** queue stay for one day?",
        waiting_on_person: null,
      },
    ] as unknown as IssueReadV2["open_asks"],
  });
  const view = renderAt(`/activity/issues/${FIXTURE_ISSUE}?${SCOPE}`);
  try {
    const wait = await screen.findByTestId("activity-issue-wait");
    await waitFor(() => expect(wait).toHaveAttribute("data-wait-rule", "ask"));
    expect(wait).toHaveTextContent(
      "Waits for sam to answer · since 2 Jan 05:30 (2 h): “Should the old queue stay for one day?”"
    );
  } finally {
    view.unmount();
  }
});

test("an issue blocked by an open issue names the blocker and links its Activity page", async () => {
  stubReads({
    blocked_by: ["INFRA-9000", "INFRA-8000"],
    eligible: false,
    unmet_blockers: ["INFRA-9000"],
  });
  const view = renderAt(`/activity/issues/${FIXTURE_ISSUE}?${SCOPE}`);
  try {
    const wait = await screen.findByTestId("activity-issue-wait");
    await waitFor(() => expect(wait).toHaveAttribute("data-wait-rule", "blocker"));
    expect(wait).toHaveTextContent(
      "Waits for INFRA-9000 (in progress) Give the grading cluster a second node pool"
    );
    expect(within(wait).getByRole("link", { name: "INFRA-9000" })).toHaveAttribute(
      "href",
      expect.stringContaining("/activity/issues/INFRA-9000?")
    );
    expect(wait).not.toHaveTextContent("INFRA-8000");
  } finally {
    view.unmount();
  }
});

test("the events read newest first: a person's login in bold, an agent's name linked to its page", async () => {
  stubReads();
  const view = renderAt(`/activity/issues/${FIXTURE_ISSUE}?${SCOPE}`);
  try {
    const page = await screen.findByTestId("activity-issue");
    const log = await within(page).findByRole("region", { name: /^What happened/u });
    await waitFor(() => expect(log.querySelectorAll("[data-event-id]")).toHaveLength(3));
    const rows = [...log.querySelectorAll("[data-event-id]")] as HTMLElement[];
    expect(rows[0]).toHaveTextContent("devon");
    expect(rows[0]).toHaveTextContent("Keep the old queue for one day.");
    expect(rows[1]).toHaveTextContent("moved to in progress");
    expect(within(rows[1] as HTMLElement).getByRole("link", { name: "architect" })).toHaveAttribute(
      "href",
      expect.stringContaining(`/activity/sessions/${ARCHITECT?.id}?`)
    );
    expect(rows[2]).toHaveTextContent("claimed the issue");
    expect(within(log).queryByRole("button", { name: "Comments by people" })).toBeNull();
  } finally {
    view.unmount();
  }
});

test("the events read the issue's whole record at the page's time, page by page, before they show", async () => {
  stubReads();
  const user = userEvent.setup();
  const person = { id: "devon", kind: "user" as const };
  const comment = (seq: number, body: string) =>
    event(seq, 1000 - seq, {
      actor: person,
      payload: {
        anchor: null,
        artifact_name: "",
        ask_id: null,
        author: person,
        body,
        created_at: new Date(NOW - (1000 - seq) * 60_000).toISOString(),
        edited_at: null,
        id: `comment-${seq}`,
        issue_key: FIXTURE_ISSUE,
        reply_to: null,
        resolved: false,
        resolved_at: null,
        resolved_by: null,
        turn: null,
      },
      type: "comment.created",
    });
  const newest = Array.from({ length: 200 }, (_, index) =>
    comment(300 - index, `Note ${300 - index}`)
  );
  const read = spyOn(api, "getIssueEvents").mockImplementation(async (_key, options) =>
    options?.before === undefined ? newest : [comment(1, "The first note.")]
  );
  stubs.push(read);
  const view = renderAt(`/activity/issues/${FIXTURE_ISSUE}?${SCOPE}`);
  try {
    const page = await screen.findByTestId("activity-issue");
    await waitFor(() => expect(page.querySelectorAll("[data-event-id]")).toHaveLength(201));
    await user.click(within(page).getByText("171 older events"));
    expect(within(page).getByText("The first note.")).toBeInTheDocument();
    expect(within(page).queryByRole("button", { name: "Show older events" })).toBeNull();
    expect(read).toHaveBeenCalledWith(
      FIXTURE_ISSUE,
      { as_of: TO, limit: 200, order: "desc" },
      expect.anything()
    );
    expect(read).toHaveBeenCalledWith(
      FIXTURE_ISSUE,
      { as_of: TO, before: 101, limit: 200 },
      expect.anything()
    );
  } finally {
    view.unmount();
  }
});

test("the agent page names the agent and its issue, says how it ended, and shows its subagents", async () => {
  stubReads();
  const view = renderAt(
    `/activity/sessions/${IMPLEMENTER?.id}?project=INFRA&issue=${FIXTURE_ISSUE}&${SCOPE}`
  );
  try {
    const page = await screen.findByTestId("activity-session");
    expect(await within(page).findByRole("heading", { level: 1 })).toHaveTextContent(
      `implementeron ${FIXTURE_ISSUE} ${FIXTURE_TITLE}`
    );
    expect(within(page).getByRole("link", { name: `← ${FIXTURE_ISSUE}` })).toHaveAttribute(
      "href",
      expect.stringContaining(`/activity/issues/${FIXTURE_ISSUE}?`)
    );
    expect(within(page).getByTestId("activity-session-end")).toHaveTextContent(
      /^Open, quiet · last step 2 Jan 04:52 \(2 h ago\)/u
    );
    const counts = within(page).getByTestId("activity-session-counts");
    expect(counts).toHaveTextContent("2 compactions");
    expect(counts).toHaveTextContent(/\d subagents?/u);
    expect(counts).toHaveTextContent("most time in bash");
    expect(chartRows(page)).toEqual([
      IMPLEMENTER?.id,
      `${IMPLEMENTER?.id}-subagents`,
      "its-events",
    ]);
    expect(within(page).getByRole("region", { name: "Longest tool calls" })).toHaveTextContent(
      "bash"
    );
    expect(within(page).getByRole("region", { name: /^Where the time went/u })).toHaveTextContent(
      "Its subagents"
    );
    expect(within(page).getByRole("region", { name: /^What it did/u })).toBeInTheDocument();
  } finally {
    view.unmount();
  }
});

test("an agent whose newest result failed reads Failed, in red, with the failed check", async () => {
  stubReads();
  const tester = { id: TESTER?.id ?? "", kind: "session" as const };
  const result = (seq: number, minutesAgo: number, verdict: "fail" | "pass") =>
    event(seq, minutesAgo, {
      actor: tester,
      payload: {
        check_artifact_id: "verification",
        check_block_id: "grading-suite",
        check_issue: FIXTURE_ISSUE,
        check_version: 1,
        issue: FIXTURE_ISSUE,
        result_id: `result-${seq}`,
        role: "tester",
        verdict,
        when: "before_merge",
      },
      type: "result.recorded",
    });
  stubs.push(
    spyOn(api, "getIssueEvents").mockResolvedValue([
      result(12, 395, "fail"),
      result(11, 440, "pass"),
      ...issueEvents(),
    ])
  );
  const view = renderAt(
    `/activity/sessions/${TESTER?.id}?project=INFRA&issue=${FIXTURE_ISSUE}&${SCOPE}`
  );
  try {
    const page = await screen.findByTestId("activity-session");
    const end = await within(page).findByTestId("activity-session-end");
    await waitFor(() =>
      expect(end).toHaveTextContent(/^Failed · last step .* · checks failed: grading-suite$/u)
    );
    expect(within(end).getByText("Failed")).toHaveClass("text-danger");
    const lane = page.querySelector(`[data-chart-row="${TESTER?.id}"]`) as HTMLElement;
    expect(lane.querySelectorAll("[data-chart-stage]")).toHaveLength(2);
    expect(lane.querySelector("[data-chart-stop]")).not.toBeNull();
    const log = within(page).getByRole("region", { name: /^What it did/u });
    await waitFor(() =>
      expect(within(log).getByText("result: tester grading-suite fail")).toHaveClass("text-danger")
    );
  } finally {
    view.unmount();
  }
});

test("the agent page reads the issue's whole record at its time, so an older failed result counts", async () => {
  stubReads();
  const tester = { id: TESTER?.id ?? "", kind: "session" as const };
  const person = { id: "devon", kind: "user" as const };
  const fillers = Array.from({ length: 200 }, (_, index) =>
    event(2_000 - index, 1 + index, {
      actor: person,
      payload: { changed: ["title"], key: FIXTURE_ISSUE, title: FIXTURE_TITLE },
      type: "issue.updated",
    } as unknown as Pick<DispatchEvent, "actor" | "payload" | "type">)
  );
  const failed = event(12, 395, {
    actor: tester,
    payload: {
      check_artifact_id: "verification",
      check_block_id: "grading-suite",
      check_issue: FIXTURE_ISSUE,
      check_version: 1,
      issue: FIXTURE_ISSUE,
      result_id: "result-12",
      role: "tester",
      verdict: "fail",
      when: "before_merge",
    },
    type: "result.recorded",
  });
  const read = spyOn(api, "getIssueEvents").mockImplementation(async (_key, options) =>
    options?.before === undefined ? fillers : [failed, ...issueEvents()]
  );
  stubs.push(read);
  const view = renderAt(
    `/activity/sessions/${TESTER?.id}?project=INFRA&issue=${FIXTURE_ISSUE}&${SCOPE}`
  );
  try {
    const page = await screen.findByTestId("activity-session");
    const end = await within(page).findByTestId("activity-session-end");
    expect(end).toHaveTextContent(/^Failed · .* · checks failed: grading-suite$/u);
    const observed = fixtureSessionDetail(TESTER?.id ?? "", WINDOW, NOW)?.observed_at;
    expect(read).toHaveBeenCalledWith(
      FIXTURE_ISSUE,
      { as_of: observed, limit: 200, order: "desc" },
      expect.anything()
    );
    expect(read).toHaveBeenCalledWith(
      FIXTURE_ISSUE,
      { as_of: observed, before: 1_801, limit: 200 },
      expect.anything()
    );
  } finally {
    view.unmount();
  }
});

test("an agent whose spans could not be read says no agent data, never a zero", async () => {
  stubReads();
  const detail = fixtureSessionDetail(ARCHITECT?.id ?? "", WINDOW, NOW);
  stubs.push(
    spyOn(api, "get").mockResolvedValue({
      ...detail,
      activity: [],
      compactions: [],
      longest_tool_calls: [],
      spans_unknown: { detail: "the store refused the read", reason: "store_refused" },
      subagents: [],
      time_by_part: null,
    } as never)
  );
  const view = renderAt(`/activity/sessions/${ARCHITECT?.id}?project=INFRA&${SCOPE}`);
  try {
    const page = await screen.findByTestId("activity-session");
    const counts = await within(page).findByTestId("activity-session-counts");
    expect(counts).toHaveTextContent("no agent data");
    expect(counts).not.toHaveTextContent(/\b0 h\b/u);
    expect(within(page).getByText("no agent data: the store refused the read")).toBeInTheDocument();
    expect(within(page).queryByRole("region", { name: /^Where the time went/u })).toBeNull();
    expect(within(page).queryByRole("region", { name: "Longest tool calls" })).toBeNull();
  } finally {
    view.unmount();
  }
});

test("an ended agent claimed before the window says when it ran, not open since or to now", async () => {
  stubReads();
  const detail = fixtureSessionDetail(TESTER?.id ?? "", WINDOW, NOW);
  if (detail?.ended == null) throw new Error("the fixture's tester ended");
  stubs.push(
    spyOn(api, "get").mockResolvedValue({
      ...detail,
      claimed_at: new Date(NOW - 30 * 60 * 60_000).toISOString(),
    } as never)
  );
  const view = renderAt(`/activity/sessions/${TESTER?.id}?project=INFRA&${SCOPE}`);
  try {
    const page = await screen.findByTestId("activity-session");
    const counts = await within(page).findByTestId("activity-session-counts");
    expect(counts).toHaveTextContent(
      /^ran from 1 Jan to 2 Jan \d\d:\d\d · 1 Jan to 2 Jan \d\d:\d\d: /u
    );
    expect(counts).not.toHaveTextContent(/open since|to now/u);
  } finally {
    view.unmount();
  }
});

test("a tied agent whose spans could not be read leaves the issue page whole and says no agent data", async () => {
  const get = stubReads();
  const sessions = fixtureIssueSessions(WINDOW, NOW);
  get.mockImplementation(
    readWith((path, params, query) =>
      path === "/api/v2/issues/{key}/activity/sessions"
        ? {
            ...sessions,
            items: sessions.items.map((agent) => ({
              ...agent,
              activity: [],
              subagents: null,
              time_by_part: null,
            })),
            spans_unknown: { detail: "the read holds too many spans", reason: "too_many_spans" },
            subagents_parent_unknown: null,
          }
        : reads()(path, params, query)
    )
  );
  const view = renderAt(`/activity/issues/${FIXTURE_ISSUE}?${SCOPE}`);
  try {
    const page = await screen.findByTestId("activity-issue");
    const counts = await within(page).findByTestId("activity-issue-counts");
    await waitFor(() => expect(counts).toHaveTextContent(/^no agent data/u));
    expect(
      await within(page).findByText("no agent data: the read holds too many spans")
    ).toBeInTheDocument();
    expect(chartRows(page).some((id) => id.endsWith("-subagents"))).toBe(false);
    expect(within(page).queryByRole("region", { name: /^Where the time went/u })).toBeNull();
  } finally {
    view.unmount();
  }
});

test("a tied agent with no spans and no step keeps its last write in view", async () => {
  const get = stubReads();
  const sessions = fixtureIssueSessions(WINDOW, NOW);
  get.mockImplementation(
    readWith((path, params, query) =>
      path === "/api/v2/issues/{key}/activity/sessions"
        ? {
            ...sessions,
            items: sessions.items.map((agent) => ({
              ...agent,
              activity: [],
              last_step: null,
              started_at: null,
              subagents: null,
              time_by_part: null,
            })),
          }
        : reads()(path, params, query)
    )
  );
  const view = renderAt(`/activity/issues/${FIXTURE_ISSUE}?${SCOPE}`);
  try {
    const page = await screen.findByTestId("activity-issue");
    await waitFor(() =>
      expect(page.querySelector(`[data-chart-row="${ARCHITECT?.id}"]`)).not.toBeNull()
    );
    const lane = page.querySelector(`[data-chart-row="${ARCHITECT?.id}"]`) as HTMLElement;
    expect(lane).toHaveTextContent(/no agent data · last wrote /u);
  } finally {
    view.unmount();
  }
});

test("a blocker whose title the reader cannot read still holds the issue, by its key alone", async () => {
  const blocked = { blocked_by: ["OTHER-7"], eligible: false, unmet_blockers: ["OTHER-7"] };
  const get = stubReads(blocked);
  get.mockImplementation(
    readWith((path, params, query) => {
      if (path === ISSUE_ROUTE && params.key === "OTHER-7") {
        throw new ApiError(404, { code: "ISSUE_NOT_FOUND", error: "issue not found" });
      }
      return reads(blocked)(path, params, query);
    })
  );
  const view = renderAt(`/activity/issues/${FIXTURE_ISSUE}?${SCOPE}`);
  try {
    const wait = await screen.findByTestId("activity-issue-wait");
    await waitFor(() => expect(wait).toHaveAttribute("data-wait-rule", "blocker"));
    expect(within(wait).getByRole("link", { name: "OTHER-7" })).toBeInTheDocument();
    expect(wait).not.toHaveTextContent("Give the grading cluster a second node pool");
  } finally {
    view.unmount();
  }
});

test("an issue held by a blocker the reader cannot see says so, with no key and no link", async () => {
  stubReads({ blocked_by: [], eligible: false, unmet_blockers: [] });
  const view = renderAt(`/activity/issues/${FIXTURE_ISSUE}?${SCOPE}`);
  try {
    const wait = await screen.findByTestId("activity-issue-wait");
    await waitFor(() => expect(wait).toHaveAttribute("data-wait-rule", "blocker"));
    expect(wait).toHaveTextContent("Waits for an issue you cannot see");
    expect(within(wait).queryByRole("link")).toBeNull();
  } finally {
    view.unmount();
  }
});

test("an eligible issue whose blockers are all met waits for none of them", async () => {
  stubReads({ blocked_by: ["INFRA-9000"], eligible: true, unmet_blockers: [] });
  const view = renderAt(`/activity/issues/${FIXTURE_ISSUE}?${SCOPE}`);
  try {
    const wait = await screen.findByTestId("activity-issue-wait");
    await waitFor(() => expect(wait).toHaveAttribute("data-wait-rule"));
    expect(wait).not.toHaveAttribute("data-wait-rule", "blocker");
    expect(wait).not.toHaveTextContent("INFRA-9000");
  } finally {
    view.unmount();
  }
});

test("the issue read at the page's time refused for access shows only the refusal, not the issue's events", async () => {
  const get = stubReads();
  get.mockImplementation(
    readWith((path, params, query) => {
      if (path === ISSUE_ROUTE) {
        throw new ApiError(404, { code: "ISSUE_NOT_FOUND", error: "issue not found" });
      }
      return reads()(path, params, query);
    })
  );
  const view = renderAt(`/activity/issues/${FIXTURE_ISSUE}?${SCOPE}`);
  try {
    const page = await screen.findByTestId("activity-issue");
    expect(await within(page).findByText("Could not load the issue.")).toBeInTheDocument();
    expect(within(page).queryByText(FIXTURE_TITLE)).toBeNull();
    expect(within(page).queryByRole("region", { name: /^What happened/u })).toBeNull();
    expect(page.querySelector("[data-event-id]")).toBeNull();
    expect(get).toHaveBeenCalledWith(
      ISSUE_ROUTE,
      { key: FIXTURE_ISSUE },
      expect.objectContaining({ as_of: TO }),
      expect.anything()
    );
  } finally {
    view.unmount();
  }
});

test("a stuck list refused for a child the reader cannot see keeps the page and says no record for holds", async () => {
  const get = stubReads();
  get.mockImplementation(
    readWith((path, params, query) => {
      if (path === "/api/v2/activity") {
        throw new ApiError(404, { code: "PROJECT_NOT_FOUND", error: "project not found" });
      }
      return reads()(path, params, query);
    })
  );
  const view = renderAt(`/activity/issues/${FIXTURE_ISSUE}?${LIVE}`);
  try {
    const page = await screen.findByTestId("activity-issue");
    expect(await within(page).findByText(FIXTURE_TITLE)).toBeInTheDocument();
    const pulls = await within(page).findByRole("region", { name: /^Pull requests/u });
    expect(await within(pulls).findByText("no record")).toBeInTheDocument();
    expect(within(page).queryByText("Could not load the issue.")).toBeNull();
  } finally {
    view.unmount();
  }
});

test("a pinned page reads the stuck list up to its cut through the window's end, never with a cut key", async () => {
  const get = stubReads();
  const cut = new Date(NOW - 3 * 60 * 60_000).toISOString();
  const view = renderAt(
    `/activity/issues/${FIXTURE_ISSUE}?${SCOPE}&cut=${encodeURIComponent(cut)}`
  );
  try {
    await screen.findByTestId("activity-issue-wait");
    const stuckReads = get.mock.calls.filter(([path]) => path === "/api/v2/activity");
    expect(stuckReads.length).toBeGreaterThan(0);
    for (const [, , query] of stuckReads) {
      expect(query).toMatchObject({ from: FROM, to: cut });
      expect(query).not.toHaveProperty("cut");
    }
    expect(get).toHaveBeenCalledWith(
      ISSUE_ROUTE,
      { key: FIXTURE_ISSUE },
      expect.objectContaining({ as_of: cut }),
      expect.anything()
    );
    expect(get).toHaveBeenCalledWith(
      "/api/v2/issues/{key}/activity/sessions",
      { key: FIXTURE_ISSUE },
      { cut, from: FROM, project: "INFRA", to: TO },
      expect.anything()
    );
    expect(api.getIssueEvents).toHaveBeenCalledWith(
      FIXTURE_ISSUE,
      expect.objectContaining({ as_of: cut }),
      expect.anything()
    );
  } finally {
    view.unmount();
  }
});

test("the pull list reads every page before it sorts, so an open pull on a later page leads", async () => {
  const get = stubReads();
  const page = (offset: number, revision: string) => ({
    items:
      offset === 0
        ? [
            {
              draft: false,
              failed_checks: [],
              number: 90,
              repo: FIXTURE_PULL.repo,
              state: "merged",
            },
          ]
        : [{ draft: false, failed_checks: [], number: 12, repo: FIXTURE_PULL.repo, state: "open" }],
    limit: 200,
    offset,
    revision,
    total: 2,
  });
  let firstReads = 0;
  get.mockImplementation(
    readWith((path, params, query) => {
      if (path !== "/api/v2/issues/{key}/pull-requests") return reads()(path, params, query);
      if (((query as { offset?: number }).offset ?? 0) === 0) {
        firstReads += 1;
        return page(0, firstReads === 1 ? "r1" : "r2");
      }
      return page(1, "r2");
    })
  );
  const view = renderAt(`/activity/issues/${FIXTURE_ISSUE}?${LIVE}`);
  try {
    const pulls = await screen.findByRole("region", { name: /^Pull requests/u });
    await waitFor(() => expect(pulls.querySelectorAll("[data-pull]")).toHaveLength(2));
    expect(firstReads).toBeGreaterThan(1);
    expect(pulls).toHaveTextContent("1 merged · 1 open");
    const [first, second] = [...pulls.querySelectorAll("[data-pull]")];
    expect(first).toHaveTextContent("open#12");
    expect(second).toHaveTextContent("merged#90");
    expect(screen.getByTestId("activity-issue-counts")).toHaveTextContent(
      "2 pull requests, 1 open"
    );
  } finally {
    view.unmount();
  }
});

test("a truncated mark whose event the record lacks is read by its id from the issue it names", async () => {
  const get = stubReads();
  const detail = fixtureSessionDetail(ARCHITECT?.id ?? "", WINDOW, NOW);
  if (detail === undefined) throw new Error("the fixture has the architect");
  const person = { id: "devon", kind: "user" as const };
  const late = event(77, 20, {
    actor: person,
    payload: {
      anchor: null,
      artifact_name: "",
      ask_id: null,
      author: person,
      body: "The second node pool is live in us-central1.",
      created_at: new Date(NOW - 20 * 60_000).toISOString(),
      edited_at: null,
      id: "comment-77",
      issue_key: "INFRA-9000",
      reply_to: null,
      resolved: false,
      resolved_at: null,
      resolved_by: null,
      turn: null,
    },
    type: "comment.created",
  });
  get.mockImplementation(
    readWith((path, params, query) =>
      path === "/api/v2/sessions/{id}/activity"
        ? {
            ...detail,
            events: [
              {
                at: late.created_at,
                author: "devon",
                author_kind: "person",
                bucket: 23,
                href: "dispatch://INFRA-9000/comment/comment-77",
                id: "dispatch-77",
                kind: "comment.created",
                label: "The second node pool",
                truncated: true,
              },
            ],
          }
        : reads()(path, params, query)
    )
  );
  const read = spyOn(api, "getIssueEvents").mockImplementation(async (_key, options) =>
    options?.ids === undefined ? issueEvents() : [late]
  );
  stubs.push(read);
  const view = renderAt(
    `/activity/sessions/${ARCHITECT?.id}?project=INFRA&issue=${FIXTURE_ISSUE}&${SCOPE}`
  );
  try {
    const page = await screen.findByTestId("activity-session");
    const log = await within(page).findByRole("region", { name: /^What it did/u });
    await waitFor(() =>
      expect(log).toHaveTextContent("The second node pool is live in us-central1.")
    );
    expect(read).toHaveBeenCalledWith(
      "INFRA-9000",
      { as_of: detail.observed_at, ids: "77" },
      expect.anything()
    );
  } finally {
    view.unmount();
  }
});

test("the agent page keeps a missing name, a truncated mark's whole text and a hold it has no record of", async () => {
  const get = stubReads();
  const detail = fixtureSessionDetail(ARCHITECT?.id ?? "", WINDOW, NOW);
  if (detail === undefined) throw new Error("the fixture has the architect");
  const quiet = new Date(NOW - 3 * 60 * 60_000).toISOString();
  get.mockImplementation((async (path: string) => {
    if (path === "/api/v2/sessions/{id}/activity") {
      return {
        ...detail,
        agent_name: null,
        alive: null,
        ended: null,
        events: [
          {
            at: new Date(NOW - 30 * 60_000).toISOString(),
            author: "devon",
            author_kind: "person",
            bucket: 23,
            href: null,
            id: "dispatch-3",
            kind: "comment.created",
            label: "Keep the old queue",
            truncated: true,
          },
        ],
        last_step: detail.last_step === null ? null : { ...detail.last_step, at: quiet },
        role: null,
      };
    }
    if (path === "/api/v2/issues/{key}/activity/sessions") throw new Error("no issue read");
    return fixturePulls();
  }) as unknown as typeof api.get);
  const architect = { id: ARCHITECT?.id ?? "", kind: "session" as const };
  stubs.push(
    spyOn(api, "getIssueEvents").mockResolvedValue(
      issueEvents().map((one) => (one.id === 3 ? { ...one, actor: architect } : one))
    )
  );
  const view = renderAt(
    `/activity/sessions/${ARCHITECT?.id}?project=INFRA&issue=${FIXTURE_ISSUE}&${SCOPE}`
  );
  try {
    const page = await screen.findByTestId("activity-session");
    expect(await within(page).findByRole("heading", { level: 1 })).toHaveTextContent(/^agenton /u);
    expect(within(page).getByTestId("activity-session-end")).toHaveTextContent(
      /^Quiet · last step 2 Jan 04:00 \(3 h ago\) · no record of its end$/u
    );
    const log = within(page).getByRole("region", { name: /^What it did/u });
    await waitFor(() =>
      expect(log).toHaveTextContent("Keep the old queue for one day. We may need to go back.")
    );
  } finally {
    view.unmount();
  }
});

function testerResult(
  seq: number,
  minutesAgo: number,
  given: { check?: string; checkIssue?: string; issue?: string; onRecord?: string }
): DispatchEvent {
  const recorded = event(seq, minutesAgo, {
    actor: { id: TESTER?.id ?? "", kind: "session" },
    payload: {
      check_artifact_id: "verification",
      check_block_id: given.check ?? "grading-suite",
      check_issue: given.checkIssue ?? FIXTURE_ISSUE,
      check_version: 1,
      issue: given.issue ?? FIXTURE_ISSUE,
      result_id: `result-${seq}`,
      role: "tester",
      verdict: "fail",
      when: "before_merge",
    },
    type: "result.recorded",
  });
  return { ...recorded, issue_key: given.onRecord ?? FIXTURE_ISSUE } as DispatchEvent;
}

function personComment(seq: number, minutesAgo: number, body: string): DispatchEvent {
  const person = { id: "devon", kind: "user" as const };
  return event(seq, minutesAgo, {
    actor: person,
    payload: {
      anchor: null,
      artifact_name: "",
      ask_id: null,
      author: person,
      body,
      created_at: new Date(NOW - minutesAgo * 60_000).toISOString(),
      edited_at: null,
      id: `comment-${seq}`,
      issue_key: FIXTURE_ISSUE,
      reply_to: null,
      resolved: false,
      resolved_at: null,
      resolved_by: null,
      turn: null,
    },
    type: "comment.created",
  });
}

function readsOf(get: Mock<typeof api.get>, path: string) {
  return get.mock.calls.filter(([called]) => called === path);
}

test("a live page reads its issue, agents, holds and pull requests again when a person comments, and its headline and log move", async () => {
  const get = stubReads();
  const before = issueEvents().filter((one) => one.id !== 3);
  const events = spyOn(api, "getIssueEvents").mockResolvedValue(before);
  stubs.push(events);
  const view = renderAt(`/activity/issues/${FIXTURE_ISSUE}?${LIVE}`);
  try {
    const wait = await screen.findByTestId("activity-issue-wait");
    await waitFor(() => expect(wait).toHaveTextContent(/^Agents work on it:/u));
    const agentReads = readsOf(get, "/api/v2/issues/{key}/activity/sessions").length;
    const holdReads = readsOf(get, "/api/v2/activity").length;
    const later = personComment(4, -2, "Stop the rollout now.");
    events.mockResolvedValue([later, ...before]);
    const pullReads = readsOf(get, "/api/v2/issues/{key}/pull-requests").length;
    await act(async () => {
      refreshQueries(view.client, eventRefreshTargets(later, "devon"));
    });
    await waitFor(() =>
      expect(wait).toHaveTextContent("Waits for an agent to act on devon’s comment of 07:02")
    );
    const log = screen.getByRole("region", { name: /^What happened/u });
    expect(log).toHaveTextContent("Stop the rollout now.");
    expect(readsOf(get, "/api/v2/issues/{key}/activity/sessions").length).toBeGreaterThan(
      agentReads
    );
    expect(readsOf(get, "/api/v2/activity").length).toBeGreaterThan(holdReads);
    expect(readsOf(get, "/api/v2/issues/{key}/pull-requests").length).toBeGreaterThan(pullReads);
    const windows = readsOf(get, "/api/v2/issues/{key}/activity/sessions").map(
      ([, , query]) => query as { from: string; to: string }
    );
    for (const window of windows) {
      expect(Date.parse(window.to) - Date.parse(window.from)).toBe(7 * 24 * 60 * 60_000);
    }
  } finally {
    view.unmount();
  }
});

test("an agents read refused on a later read drops the agents from every part of the page", async () => {
  const get = stubReads();
  const view = renderAt(`/activity/issues/${FIXTURE_ISSUE}?${LIVE}`);
  try {
    const page = await screen.findByTestId("activity-issue");
    await waitFor(() => expect(chartRows(page)).toContain(IMPLEMENTER?.id));
    expect(screen.getByTestId("activity-issue-counts")).toHaveTextContent("5 agents");
    get.mockImplementation(
      readWith((path, params, query) => {
        if (path === "/api/v2/issues/{key}/activity/sessions") {
          throw new ApiError(403, { code: "FORBIDDEN", error: "You may not read this project." });
        }
        return reads()(path, params, query);
      })
    );
    void view.client.refetchQueries({ queryKey: ["activity", "issue-sessions"] });
    await waitFor(() => expect(chartRows(page)).not.toContain(IMPLEMENTER?.id));
    expect(screen.getByTestId("activity-issue-counts")).toHaveTextContent("no agent data");
    expect(screen.getByTestId("activity-issue-counts")).not.toHaveTextContent("agents");
    expect(within(page).queryByRole("region", { name: /^Where the time went/u })).toBeNull();
    expect(within(page).queryByRole("region", { name: "Longest tool calls" })).toBeNull();
    const wait = screen.getByTestId("activity-issue-wait");
    expect(within(wait).queryByRole("link")).toBeNull();
  } finally {
    view.unmount();
  }
});

test("a pinned page says Dispatch keeps no past record of pull requests, links the live page and reads none", async () => {
  const get = stubReads();
  const view = renderAt(`/activity/issues/${FIXTURE_ISSUE}?${SCOPE}`);
  try {
    const pulls = await screen.findByRole("region", { name: /^Pull requests/u });
    expect(pulls).toHaveTextContent("Dispatch keeps no past record of pull requests. See them now");
    const live = within(pulls).getByRole("link", { name: "See them now" });
    const address = new URL(live.getAttribute("href") ?? "", "https://dispatch.test");
    expect(address.pathname).toBe(`/activity/issues/${FIXTURE_ISSUE}`);
    expect(["cut", "from", "to"].filter((name) => address.searchParams.has(name))).toEqual([]);
    await waitFor(() =>
      expect(screen.getByTestId("activity-issue-counts")).toHaveTextContent("5 agents")
    );
    expect(screen.getByTestId("activity-issue-counts")).not.toHaveTextContent("pull request");
    expect(readsOf(get, "/api/v2/issues/{key}/pull-requests")).toEqual([]);
  } finally {
    view.unmount();
  }
});

test("a cut at or before the window's start keeps that cut and says these days hold no agent data", async () => {
  const get = stubReads();
  const cut = new Date(Date.parse(FROM) - 60 * 60_000).toISOString();
  const view = renderAt(
    `/activity/issues/${FIXTURE_ISSUE}?${SCOPE}&cut=${encodeURIComponent(cut)}`
  );
  try {
    expect(await screen.findByTestId("activity-issue-empty")).toHaveTextContent(
      "No agent data: these days start after the page's time, 1 Jan 06:00 UTC."
    );
    expect(get).toHaveBeenCalledWith(
      ISSUE_ROUTE,
      { key: FIXTURE_ISSUE },
      expect.objectContaining({ as_of: cut }),
      expect.anything()
    );
    await waitFor(() =>
      expect(api.getIssueEvents).toHaveBeenCalledWith(
        FIXTURE_ISSUE,
        expect.objectContaining({ as_of: cut }),
        expect.anything()
      )
    );
    expect(readsOf(get, "/api/v2/activity")).toEqual([]);
    expect(readsOf(get, "/api/v2/issues/{key}/activity/sessions")).toEqual([]);
    expect(screen.queryByRole("figure")).toBeNull();
  } finally {
    view.unmount();
  }
});

test("a cut after the window's end reads every figure at that cut", async () => {
  const get = stubReads();
  const cut = new Date(NOW + 60 * 60_000).toISOString();
  const view = renderAt(
    `/activity/issues/${FIXTURE_ISSUE}?${SCOPE}&cut=${encodeURIComponent(cut)}`
  );
  try {
    await screen.findByTestId("activity-issue-wait");
    await waitFor(() => expect(readsOf(get, "/api/v2/activity").length).toBeGreaterThan(0));
    expect(get).toHaveBeenCalledWith(
      "/api/v2/issues/{key}/activity/sessions",
      { key: FIXTURE_ISSUE },
      { cut, from: FROM, project: "INFRA", to: TO },
      expect.anything()
    );
    for (const [, , query] of readsOf(get, "/api/v2/activity")) {
      expect(query).toMatchObject({ from: FROM, to: cut });
    }
    expect(get).toHaveBeenCalledWith(
      ISSUE_ROUTE,
      { key: FIXTURE_ISSUE },
      expect.objectContaining({ as_of: cut }),
      expect.anything()
    );
  } finally {
    view.unmount();
  }
});

test("an agent's name in the events of a live page opens its live page", async () => {
  stubReads();
  const view = renderAt(`/activity/issues/${FIXTURE_ISSUE}?${LIVE}`);
  try {
    const log = await screen.findByRole("region", { name: /^What happened/u });
    const links = await within(log).findAllByRole("link", { name: "architect" });
    expect(links.length).toBeGreaterThan(0);
    for (const link of links) {
      const address = new URL(link.getAttribute("href") ?? "", "https://dispatch.test");
      expect(address.pathname).toBe(`/activity/sessions/${ARCHITECT?.id}`);
      expect(["cut", "from", "to"].filter((name) => address.searchParams.has(name))).toEqual([]);
    }
  } finally {
    view.unmount();
  }
});

test("a pinned agent page names its issue by the title the issue had at the page's time", async () => {
  const get = stubReads();
  get.mockImplementation(
    readWith((path, params, query) => {
      if (path === ISSUE_ROUTE && "as_of" in query) {
        return { ...issueRead(params.key ?? ""), title: "Queue grading Jobs (old title)" };
      }
      return reads()(path, params, query);
    })
  );
  const view = renderAt(
    `/activity/sessions/${IMPLEMENTER?.id}?project=INFRA&issue=${FIXTURE_ISSUE}&${SCOPE}`
  );
  try {
    const heading = await screen.findByRole("heading", { level: 1 });
    await waitFor(() =>
      expect(heading).toHaveTextContent(
        `implementeron ${FIXTURE_ISSUE} Queue grading Jobs (old title)`
      )
    );
    expect(heading).not.toHaveTextContent(FIXTURE_TITLE);
  } finally {
    view.unmount();
  }
});

test("a result the tester recorded for this issue against its parent's check counts on the issue page", async () => {
  stubReads({ parent: "INFRA-9300" });
  const parent = testerResult(50, 60, {
    check: "parent-suite",
    checkIssue: "INFRA-9300",
    onRecord: "INFRA-9300",
  });
  const sibling = testerResult(51, 30, {
    check: "parent-suite",
    checkIssue: "INFRA-9300",
    issue: "INFRA-9413",
    onRecord: "INFRA-9300",
  });
  const events = spyOn(api, "getIssueEvents").mockImplementation(async (key) =>
    key === "INFRA-9300" ? [sibling, parent] : issueEvents()
  );
  stubs.push(events);
  const view = renderAt(`/activity/issues/${FIXTURE_ISSUE}?${SCOPE}`);
  try {
    const page = await screen.findByTestId("activity-issue");
    await waitFor(() => {
      const lane = page.querySelector(`[data-chart-row="${TESTER?.id}"]`);
      expect(lane?.querySelector("[data-chart-stop]")?.getAttribute("data-chart-stop")).toBe(
        "failed"
      );
      expect(lane?.querySelectorAll("[data-chart-stage]")).toHaveLength(1);
    });
    expect(events).toHaveBeenCalledWith(
      "INFRA-9300",
      expect.objectContaining({ as_of: TO }),
      expect.anything()
    );
  } finally {
    view.unmount();
  }
});

test("the agent page lists every event it wrote in these days from the record, and a mark of the same event once", async () => {
  const get = stubReads();
  const detail = fixtureSessionDetail(ARCHITECT?.id ?? "", WINDOW, NOW);
  if (detail === undefined) throw new Error("the fixture has the architect");
  get.mockImplementation(
    readWith((path, params, query) => {
      if (path !== "/api/v2/sessions/{id}/activity") return reads()(path, params, query);
      return {
        ...detail,
        events: [
          {
            at: new Date(NOW - 600 * 60_000).toISOString(),
            author: "architect",
            author_kind: "agent",
            bucket: 14,
            href: `dispatch://${FIXTURE_ISSUE}`,
            id: "dispatch-2",
            kind: "issue.updated",
            label: "moved to in progress",
            truncated: false,
          },
        ],
      };
    })
  );
  const architect = { id: ARCHITECT?.id ?? "", kind: "session" as const };
  const document = event(40, 90, {
    actor: architect,
    payload: { artifact: { name: "Design of the grading queue" } },
    type: "artifact.created",
  } as unknown as Pick<DispatchEvent, "actor" | "payload" | "type">);
  stubs.push(spyOn(api, "getIssueEvents").mockResolvedValue([document, ...issueEvents()]));
  const view = renderAt(
    `/activity/sessions/${ARCHITECT?.id}?project=INFRA&issue=${FIXTURE_ISSUE}&${SCOPE}`
  );
  try {
    const log = await screen.findByRole("region", { name: /^What it did/u });
    await waitFor(() =>
      expect(log).toHaveTextContent("wrote a document: Design of the grading queue")
    );
    expect(log.querySelectorAll('[data-event-id="dispatch-2"]')).toHaveLength(1);
    expect(log).not.toHaveTextContent("Keep the old queue");
    const chart = screen.getByRole("figure", { name: /^This session over time/u });
    expect(chart.querySelector('[data-chart-row="its-events"]')).toHaveTextContent("2 events");
  } finally {
    view.unmount();
  }
});

test("a done issue says Done before its record arrives", async () => {
  stubReads({ closed_at: new Date(NOW - 60 * 60_000).toISOString(), status: "done" });
  stubs.push(spyOn(api, "getIssueEvents").mockReturnValue(new Promise(() => undefined)));
  const view = renderAt(`/activity/issues/${FIXTURE_ISSUE}?${SCOPE}`);
  try {
    const wait = await screen.findByTestId("activity-issue-wait");
    await waitFor(() => expect(wait).toHaveTextContent(/^Done · closed 2 Jan 06:00/u));
  } finally {
    view.unmount();
  }
});

test("an agent page whose record read fails keeps its heading, counts and chart, and says its results could not be read", async () => {
  stubReads();
  stubs.push(
    spyOn(api, "getIssueEvents").mockRejectedValue(
      new ApiError(500, { code: "INTERNAL", error: "The store did not answer." })
    )
  );
  const view = renderAt(
    `/activity/sessions/${TESTER?.id}?project=INFRA&issue=${FIXTURE_ISSUE}&${SCOPE}`
  );
  try {
    const page = await screen.findByTestId("activity-session");
    expect(await within(page).findByRole("heading", { level: 1 })).toHaveTextContent(
      `testeron ${FIXTURE_ISSUE}`
    );
    expect(within(page).getByTestId("activity-session-counts")).toHaveTextContent(/h work/u);
    expect(chartRows(page)).toContain(TESTER?.id);
    const log = within(page).getByRole("region", { name: /^What it did/u });
    expect(await within(log).findByText("Could not load the issue's events.")).toBeInTheDocument();
    expect(within(page).getByTestId("activity-session-end")).toHaveTextContent(
      "its results could not be read"
    );
  } finally {
    view.unmount();
  }
});

test("an agent page reads no issue its session does not list, even when the address names it", async () => {
  stubReads();
  const view = renderAt(
    `/activity/sessions/${IMPLEMENTER?.id}?project=INFRA&issue=INFRA-1&${SCOPE}`
  );
  try {
    const page = await screen.findByTestId("activity-session");
    expect(await within(page).findByRole("heading", { level: 1 })).toHaveTextContent(
      `implementeron ${FIXTURE_ISSUE}`
    );
    await waitFor(() => expect(api.getIssueEvents).toHaveBeenCalled());
    const keys = (api.getIssueEvents as Mock<typeof api.getIssueEvents>).mock.calls.map(
      ([key]) => key
    );
    expect(keys).not.toContain("INFRA-1");
    const back = within(page).getByRole("link", { name: `← ${FIXTURE_ISSUE}` });
    expect(new URL(back.getAttribute("href") ?? "", "https://dispatch.test").pathname).toBe(
      `/activity/issues/${FIXTURE_ISSUE}`
    );
    expect(within(page).queryByRole("link", { name: "← INFRA-1" })).toBeNull();
  } finally {
    view.unmount();
  }
});

test("the stuck list is read page by page until the issue's own row, so a root ranked late keeps its holds", async () => {
  const get = stubReads();
  const stuck = fixtureStuckPage(WINDOW, NOW);
  const root = stuck.items?.[0];
  if (root === undefined) throw new Error("the fixture has the issue's row");
  const others = Array.from({ length: 200 }, (_, index) => ({
    ...root,
    key: `INFRA-${20_000 + index}`,
    stuck: { line: root.stuck?.line ?? null, pulls: [] },
  }));
  get.mockImplementation(
    readWith((path, params, query) => {
      if (path !== "/api/v2/activity") return reads()(path, params, query);
      const offset = (query as { offset?: number }).offset ?? 0;
      return { ...stuck, items: offset === 0 ? others : [root], offset, total: 201 };
    })
  );
  const view = renderAt(`/activity/issues/${FIXTURE_ISSUE}?${LIVE}`);
  try {
    const pulls = await screen.findByRole("region", { name: /^Pull requests/u });
    await waitFor(() => expect(pulls).toHaveTextContent("waits for review Reviewer"));
    expect(
      readsOf(get, "/api/v2/activity").map(([, , query]) => (query as { offset: number }).offset)
    ).toEqual([0, 180]);
  } finally {
    view.unmount();
  }
});

test("an open pull's failing check holds its row in red and joins the headline, and a draft reads draft", async () => {
  const get = stubReads();
  const failedAt = new Date(NOW - 8 * 60 * 60_000).toISOString();
  get.mockImplementation(
    readWith((path, params, query) => {
      if (path !== "/api/v2/issues/{key}/pull-requests") return reads()(path, params, query);
      const pulls = fixturePulls();
      return {
        ...pulls,
        items: [
          ...(pulls.items ?? []).map((pull) =>
            pull.number === FIXTURE_PULL.number
              ? { ...pull, failed_checks: [{ at: failedAt, name: "ci" }] }
              : pull
          ),
          { draft: true, failed_checks: [], number: 22701, repo: FIXTURE_PULL.repo, state: "open" },
        ],
        total: 4,
      };
    })
  );
  const view = renderAt(`/activity/issues/${FIXTURE_ISSUE}?${LIVE}`);
  try {
    const pulls = await screen.findByRole("region", { name: /^Pull requests/u });
    await waitFor(() => expect(pulls.querySelectorAll("[data-pull]")).toHaveLength(4));
    const [draft, open] = [...pulls.querySelectorAll("[data-pull]")];
    expect(draft).toHaveTextContent("draft#22701");
    expect(open).toHaveTextContent(`open#${FIXTURE_PULL.number}`);
    expect(within(open as HTMLElement).getByText("check ci failed · 8 h ago")).toHaveClass(
      "text-danger"
    );
    expect(pulls).toHaveTextContent("2 open");
    expect(screen.getByTestId("activity-issue-wait")).toHaveTextContent(
      `check ci failed on #${FIXTURE_PULL.number} 8 h ago`
    );
  } finally {
    view.unmount();
  }
});

const REFUSED = new ApiError(403, { code: "FORBIDDEN", error: "forbidden" });

const FAILED = new ApiError(500, { code: "INTERNAL", error: "The store did not answer." });

function markedDetail(id: string) {
  const detail = fixtureSessionDetail(id, WINDOW, NOW);
  if (detail === undefined) throw new Error("the fixture has the agent");
  return {
    ...detail,
    events: [
      {
        at: new Date(NOW - 600 * 60_000).toISOString(),
        author: "implementer",
        author_kind: "agent",
        bucket: 14,
        href: `dispatch://${FIXTURE_ISSUE}`,
        id: "dispatch-2",
        kind: "issue.updated",
        label: "moved to in progress",
        truncated: false,
      },
    ],
  };
}

test("an agent page refused its issue's record and heading shows neither the marks' text nor the issue's title", async () => {
  const get = stubReads();
  get.mockImplementation(
    readWith((path, params, query) => {
      if (path === "/api/v2/sessions/{id}/activity") return markedDetail(params.id ?? "");
      if (path === ISSUE_ROUTE && params.key === FIXTURE_ISSUE) throw REFUSED;
      return reads()(path, params, query);
    })
  );
  stubs.push(spyOn(api, "getIssueEvents").mockRejectedValue(REFUSED));
  const view = renderAt(
    `/activity/sessions/${TESTER?.id}?project=INFRA&issue=${FIXTURE_ISSUE}&${LIVE}`
  );
  try {
    const page = await screen.findByTestId("activity-session");
    expect(await within(page).findByTestId("activity-session-refused")).toHaveTextContent(
      `You may not read the events of ${FIXTURE_ISSUE}, so they are left out.`
    );
    expect(within(page).getByRole("heading", { level: 1 })).toHaveTextContent(
      `testeron ${FIXTURE_ISSUE}`
    );
    expect(page).not.toHaveTextContent(FIXTURE_TITLE);
    expect(page).not.toHaveTextContent("moved to in progress");
    await waitFor(() =>
      expect(within(page).getByTestId("activity-session-end")).toHaveTextContent(
        "its results could not be read"
      )
    );
  } finally {
    view.unmount();
  }
});

test("a parent issue that could not be read leaves the results unread on the agent page and says so on the issue page", async () => {
  const get = stubReads({ parent: "INFRA-9300" });
  get.mockImplementation(
    readWith((path, params, query) => {
      if (path === ISSUE_ROUTE && params.key === "INFRA-9300") throw FAILED;
      return reads({ parent: "INFRA-9300" })(path, params, query);
    })
  );
  const agent = renderAt(
    `/activity/sessions/${TESTER?.id}?project=INFRA&issue=${FIXTURE_ISSUE}&${SCOPE}`
  );
  try {
    const end = await screen.findByTestId("activity-session-end");
    await waitFor(() => expect(end).toHaveTextContent("its results could not be read"));
  } finally {
    agent.unmount();
  }
  const issue = renderAt(`/activity/issues/${FIXTURE_ISSUE}?${SCOPE}`);
  try {
    expect(await screen.findByTestId("activity-issue-results-unread")).toHaveTextContent(
      "Results recorded on a parent issue could not be read, so a failed check may not show."
    );
  } finally {
    issue.unmount();
  }
});

test("a parent's record that failed to load offers a retry on the issue page", async () => {
  stubReads({ parent: "INFRA-9300" });
  stubs.push(
    spyOn(api, "getIssueEvents").mockImplementation(async (key) => {
      if (key === "INFRA-9300") throw FAILED;
      return issueEvents();
    })
  );
  const view = renderAt(`/activity/issues/${FIXTURE_ISSUE}?${SCOPE}`);
  try {
    expect(
      await screen.findByText("Could not read the results recorded on a parent issue.")
    ).toBeInTheDocument();
    expect(screen.getByRole("button", { name: /^Retry/u })).toBeInTheDocument();
  } finally {
    view.unmount();
  }
});

test("failed checks on pulls in two repositories name each repository, and the rest are counted", async () => {
  const get = stubReads();
  const failed = (hours: number) => [
    { at: new Date(NOW - hours * 60 * 60_000).toISOString(), name: "ci" },
  ];
  const open = (repo: string, number: number, hours: number) => ({
    draft: false,
    failed_checks: failed(hours),
    number,
    repo,
    state: "open" as const,
  });
  get.mockImplementation(
    readWith((path, params, query) => {
      if (path !== "/api/v2/issues/{key}/pull-requests") return reads()(path, params, query);
      const items = [
        open(FIXTURE_PULL.repo, FIXTURE_PULL.number, 1),
        open("cybermonklabs/other", FIXTURE_PULL.number, 2),
        open(FIXTURE_PULL.repo, 22701, 3),
        open(FIXTURE_PULL.repo, 22702, 4),
        open(FIXTURE_PULL.repo, 22703, 5),
      ];
      return { ...fixturePulls(), items, total: items.length };
    })
  );
  const view = renderAt(`/activity/issues/${FIXTURE_ISSUE}?${LIVE}`);
  try {
    const checks = await screen.findByTestId("activity-issue-checks");
    expect(checks).toHaveTextContent(
      `check ci failed on ${FIXTURE_PULL.repo}#${FIXTURE_PULL.number} 1 h ago (and on cybermonklabs/other#${FIXTURE_PULL.number}, ${FIXTURE_PULL.repo}#22701 and 2 more)`
    );
    expect(checks.getAttribute("title")).toContain(`${FIXTURE_PULL.repo}#22703`);
  } finally {
    view.unmount();
  }
});

test("a live pull list that failed to load says not all checks could be read", async () => {
  const get = stubReads();
  get.mockImplementation(
    readWith((path, params, query) => {
      if (path === "/api/v2/issues/{key}/pull-requests") throw FAILED;
      return reads()(path, params, query);
    })
  );
  const view = renderAt(`/activity/issues/${FIXTURE_ISSUE}?${LIVE}`);
  try {
    const wait = await screen.findByTestId("activity-issue-wait");
    await waitFor(() => expect(wait).toHaveTextContent("not all checks could be read"));
  } finally {
    view.unmount();
  }
});

test("a pinned agent page with a cut after the window's end lists nothing after the end, and its events lane counts every entry", async () => {
  const get = stubReads();
  const architect = { id: ARCHITECT?.id ?? "", kind: "session" as const };
  const result = (seq: number, minutesAgo: number) =>
    event(seq, minutesAgo, {
      actor: architect,
      payload: {
        check_artifact_id: "verification",
        check_block_id: `suite-${seq}`,
        check_issue: FIXTURE_ISSUE,
        check_version: 1,
        issue: FIXTURE_ISSUE,
        result_id: `result-${seq}`,
        role: "architect",
        verdict: "pass",
        when: "before_merge",
      },
      type: "result.recorded",
    });
  const later = event(40, -30, {
    actor: architect,
    payload: { artifact: { name: "Design written after the window" } },
    type: "artifact.created",
  } as unknown as Pick<DispatchEvent, "actor" | "payload" | "type">);
  stubs.push(
    spyOn(api, "getIssueEvents").mockResolvedValue([
      later,
      result(41, 90),
      result(42, 100),
      ...issueEvents(),
    ])
  );
  const cut = new Date(NOW + 60 * 60_000).toISOString();
  const view = renderAt(
    `/activity/sessions/${ARCHITECT?.id}?project=INFRA&issue=${FIXTURE_ISSUE}&${SCOPE}&cut=${encodeURIComponent(cut)}`
  );
  try {
    const log = await screen.findByRole("region", { name: /^What it did/u });
    await waitFor(() => expect(log).toHaveTextContent("suite-41"));
    expect(log).not.toHaveTextContent("Design written after the window");
    const chart = screen.getByRole("figure", { name: /^This session over time/u });
    expect(chart.querySelector('[data-chart-row="its-events"]')).toHaveTextContent("4 events");
    expect(get).toHaveBeenCalledWith(
      "/api/v2/sessions/{id}/activity",
      { id: ARCHITECT?.id },
      expect.objectContaining({ cut, to: TO }),
      expect.anything()
    );
  } finally {
    view.unmount();
  }
});

test("a start at or after a lone cut keeps both times, says these days hold no agent data and reads no agents", async () => {
  const get = stubReads();
  const cut = "2027-01-01T06:00:00.123456Z";
  const view = renderAt(
    `/activity/issues/${FIXTURE_ISSUE}?project=INFRA&from=${encodeURIComponent(FROM)}&cut=${encodeURIComponent(cut)}`
  );
  try {
    expect(await screen.findByTestId("activity-issue-empty")).toHaveTextContent(
      "No agent data: these days start after the page's time, 1 Jan 06:00 UTC."
    );
    expect(get).toHaveBeenCalledWith(
      ISSUE_ROUTE,
      { key: FIXTURE_ISSUE },
      expect.objectContaining({ as_of: cut }),
      expect.anything()
    );
    expect(readsOf(get, "/api/v2/activity")).toEqual([]);
    expect(readsOf(get, "/api/v2/issues/{key}/activity/sessions")).toEqual([]);
  } finally {
    view.unmount();
  }
});

test("a pinned page sends the times of its address unchanged, to the microsecond", async () => {
  const get = stubReads();
  const to = "2027-01-02T06:59:59.999999Z";
  const from = "2027-01-01T07:00:00.000001Z";
  const view = renderAt(
    `/activity/issues/${FIXTURE_ISSUE}?project=INFRA&from=${encodeURIComponent(from)}&to=${encodeURIComponent(to)}`
  );
  try {
    await screen.findByTestId("activity-issue-wait");
    await waitFor(() =>
      expect(get).toHaveBeenCalledWith(
        "/api/v2/issues/{key}/activity/sessions",
        { key: FIXTURE_ISSUE },
        { cut: to, from, project: "INFRA", to },
        expect.anything()
      )
    );
  } finally {
    view.unmount();
  }
});

test("the stuck list pages overlap, so a row that moves up between pages is still found", async () => {
  const get = stubReads();
  const stuck = fixtureStuckPage(WINDOW, NOW);
  const root = stuck.items?.[0];
  if (root === undefined) throw new Error("the fixture has the issue's row");
  const rows = [
    ...Array.from({ length: 200 }, (_, index) => ({
      ...root,
      key: `INFRA-${20_000 + index}`,
      stuck: { line: root.stuck?.line ?? null, pulls: [] },
    })),
    root,
  ];
  get.mockImplementation(
    readWith((path, params, query) => {
      if (path !== "/api/v2/activity") return reads()(path, params, query);
      const offset = (query as { offset?: number }).offset ?? 0;
      const items = rows.slice(offset, offset + 200);
      if (offset === 0) rows.shift();
      return { ...stuck, items, offset, total: null };
    })
  );
  const view = renderAt(`/activity/issues/${FIXTURE_ISSUE}?${LIVE}`);
  try {
    const pulls = await screen.findByRole("region", { name: /^Pull requests/u });
    await waitFor(() => expect(pulls).toHaveTextContent("waits for review Reviewer"));
  } finally {
    view.unmount();
  }
});

test("a stuck list whose total changes between pages is read again from the start", async () => {
  const get = stubReads();
  const stuck = fixtureStuckPage(WINDOW, NOW);
  const root = stuck.items?.[0];
  if (root === undefined) throw new Error("the fixture has the issue's row");
  const rows = [
    ...Array.from({ length: 230 }, (_, index) => ({
      ...root,
      key: `INFRA-${20_000 + index}`,
      stuck: { line: root.stuck?.line ?? null, pulls: [] },
    })),
    root,
  ];
  let reads0 = 0;
  get.mockImplementation(
    readWith((path, params, query) => {
      if (path !== "/api/v2/activity") return reads()(path, params, query);
      const offset = (query as { offset?: number }).offset ?? 0;
      if (offset === 0) reads0 += 1;
      if (offset === 0 && reads0 === 1) {
        const items = rows.slice(0, 200);
        rows.splice(0, 40);
        return { ...stuck, items, offset, total: 231 };
      }
      return { ...stuck, items: rows.slice(offset, offset + 200), offset, total: rows.length };
    })
  );
  const view = renderAt(`/activity/issues/${FIXTURE_ISSUE}?${LIVE}`);
  try {
    const pulls = await screen.findByRole("region", { name: /^Pull requests/u });
    await waitFor(() => expect(pulls).toHaveTextContent("waits for review Reviewer"));
    expect(
      readsOf(get, "/api/v2/activity").map(([, , query]) => (query as { offset: number }).offset)
    ).toEqual([0, 180, 0]);
  } finally {
    view.unmount();
  }
});
