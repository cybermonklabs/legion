import { afterEach, expect, type Mock, spyOn, test } from "bun:test";
import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter, Route, Routes } from "react-router-dom";

import { stubKnownSessions } from "../../__tests__/known-sessions-stub";
import { renderWithQueries } from "../../__tests__/query-provider";
import { api } from "../../api/client";
import type { DispatchEvent } from "../../api/types";
import { issueDetails } from "../issue-page/decisions-filter/decisions-fixtures";
import { ActivityIssuePage } from "./ActivityIssuePage";
import { ActivitySessionPage } from "./ActivitySessionPage";
import { ISSUE_SESSIONS_ROUTE, SESSION_ACTIVITY_ROUTE } from "./activity-contract";
import {
  FIXTURE_AGENTS,
  FIXTURE_ISSUE,
  FIXTURE_PULL,
  FIXTURE_SUBAGENTS,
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
const [ARCHITECT, IMPLEMENTER] = FIXTURE_AGENTS;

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

function stubReads(): Mock<typeof api.get> {
  stubs.push(stubKnownSessions());
  stubs.push(
    spyOn(api, "getIssue").mockResolvedValue({
      ...issueDetails(),
      key: FIXTURE_ISSUE,
      status: "needs_review",
      title: FIXTURE_TITLE,
    })
  );
  stubs.push(spyOn(api, "getIssueEvents").mockResolvedValue(issueEvents()));
  const get = spyOn(api, "get").mockImplementation((async (
    path: string,
    params: { id?: string }
  ) => {
    switch (path) {
      case ISSUE_SESSIONS_ROUTE:
        return fixtureIssueSessions(WINDOW, NOW);
      case SESSION_ACTIVITY_ROUTE:
        return fixtureSessionDetail(params.id ?? "", WINDOW, NOW);
      case "/api/v2/activity":
        return fixtureStuckPage(WINDOW, NOW);
      case "/api/v2/issues/{key}/pull-requests":
        return fixturePulls();
      default:
        throw new Error(`unexpected read of ${path}`);
    }
  }) as unknown as typeof api.get);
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

test("the issue page says what the issue waits for, draws one lane per agent and lists the pull requests", async () => {
  const get = stubReads();
  const view = renderAt(`/activity/issues/${FIXTURE_ISSUE}?${SCOPE}`);
  try {
    const page = await screen.findByTestId("activity-issue");
    const wait = await within(page).findByTestId("activity-issue-wait");
    await waitFor(() =>
      expect(wait).toHaveTextContent(`Waits for review of #${FIXTURE_PULL.number}`)
    );
    expect(wait).toHaveTextContent("2 h · Reviewer");
    expect(within(page).getByRole("heading", { level: 1 })).toHaveTextContent(
      `${FIXTURE_ISSUE} ${FIXTURE_TITLE}`
    );

    const lanes = await within(page).findAllByRole("listitem", {}, { timeout: 5000 });
    const agentLanes = lanes.filter((lane) => lane.hasAttribute("data-lane"));
    expect(agentLanes.map((lane) => lane.getAttribute("data-lane"))).toEqual([
      ...[...FIXTURE_AGENTS].sort((a, b) => a.lastMin - b.lastMin).map((agent) => agent.id),
      "subagents-parent-unknown",
    ]);
    expect(agentLanes.at(-1)).toHaveTextContent("Other 1 subagent");
    const implementer = page.querySelector(`[data-lane="${IMPLEMENTER?.id}"]`);
    expect(implementer?.querySelector("[data-quiet-since]")).toHaveTextContent("idle for 2 h");
    expect(implementer?.querySelectorAll("[data-compaction-at]")).toHaveLength(2);
    expect(
      within(implementer as HTMLElement).getByRole("link", { name: "Implementer" })
    ).toHaveAttribute("href", expect.stringContaining(`/activity/sessions/${IMPLEMENTER?.id}?`));

    expect(within(page).getByText("Model")).toBeInTheDocument();
    expect(within(page).getByText(/of agent work$/u)).toBeInTheDocument();
    expect(page.querySelectorAll("[data-pull]")).toHaveLength(3);
    expect(get).toHaveBeenCalledWith(
      ISSUE_SESSIONS_ROUTE,
      { key: FIXTURE_ISSUE },
      expect.objectContaining({ from: FROM, project: "INFRA", to: TO }),
      expect.anything()
    );
  } finally {
    view.unmount();
  }
});

test("an issue whose own line moved names the stuck pull request it waits on, and links the wait", async () => {
  stubReads();
  const page = fixtureStuckPage(WINDOW, NOW);
  const [row] = page.items;
  const get = spyOn(api, "get").mockImplementation((async (
    path: string,
    params: { id?: string }
  ) => {
    if (path === "/api/v2/activity") {
      return { ...page, items: [{ ...row, stuck: { ...row?.stuck, line: null } }] };
    }
    if (path === ISSUE_SESSIONS_ROUTE) return fixtureIssueSessions(WINDOW, NOW);
    if (path === SESSION_ACTIVITY_ROUTE) return fixtureSessionDetail(params.id ?? "", WINDOW, NOW);
    return fixturePulls();
  }) as unknown as typeof api.get);
  stubs.push(get);
  const view = renderAt(`/activity/issues/${FIXTURE_ISSUE}?${SCOPE}`);
  try {
    const wait = await screen.findByTestId("activity-issue-wait");
    await waitFor(() =>
      expect(wait).toHaveTextContent(
        `legion #${FIXTURE_PULL.number} waits for review of #${FIXTURE_PULL.number}`
      )
    );
    expect(
      within(wait).getByRole("link", { name: `review of #${FIXTURE_PULL.number}` })
    ).toHaveAttribute(
      "href",
      `https://github.com/${FIXTURE_PULL.repo}/pull/${FIXTURE_PULL.number}`
    );
  } finally {
    view.unmount();
  }
});

test("an issue that is not stuck says when a record last moved it, and a title edit is not movement", async () => {
  stubReads();
  const page = fixtureStuckPage(WINDOW, NOW);
  const titleEdit = event(4, 5, {
    actor: { id: "devon", kind: "user" },
    payload: { ...issueDetails(), changed: ["title"], key: FIXTURE_ISSUE, status: "needs_review" },
    type: "issue.updated",
  });
  stubs.push(spyOn(api, "getIssueEvents").mockResolvedValue([titleEdit, ...issueEvents()]));
  const get = spyOn(api, "get").mockImplementation((async (path: string) => {
    if (path === "/api/v2/activity") return { ...page, items: [], total: 0 };
    if (path === ISSUE_SESSIONS_ROUTE) return fixtureIssueSessions(WINDOW, NOW);
    return fixturePulls();
  }) as unknown as typeof api.get);
  stubs.push(get);
  const view = renderAt(`/activity/issues/${FIXTURE_ISSUE}?${SCOPE}`);
  try {
    const wait = await screen.findByTestId("activity-issue-wait");
    await waitFor(() => expect(wait).toHaveTextContent("Moved 30 min ago"));
  } finally {
    view.unmount();
  }
});

test("the issue's events read newest first with the agent's role, and a chip keeps only people's comments", async () => {
  stubReads();
  const user = userEvent.setup();
  const view = renderAt(`/activity/issues/${FIXTURE_ISSUE}?${SCOPE}`);
  try {
    const page = await screen.findByTestId("activity-issue");
    await waitFor(() => expect(page.querySelectorAll("[data-event]")).toHaveLength(3));
    const rows = [...page.querySelectorAll("[data-event]")];
    expect(rows[0]).toHaveTextContent("devon");
    expect(rows[0]).toHaveTextContent("commented: “Keep the old queue for one day.”");
    expect(rows[1]).toHaveTextContent("Architect");
    expect(rows[1]).toHaveTextContent("moved it to In progress");
    expect(rows[2]).toHaveTextContent("claimed the issue");

    await user.click(within(page).getByRole("button", { name: "Comments by people" }));
    expect(page.querySelectorAll("[data-event]")).toHaveLength(1);
    await user.click(within(page).getByRole("button", { name: "Status changes" }));
    expect(page.querySelectorAll("[data-event]")).toHaveLength(1);
    expect(page.querySelector("[data-event]")).toHaveTextContent("moved it to In progress");
    await user.click(within(page).getByRole("button", { name: "Questions" }));
    expect(within(page).getByText("No events of this kind.")).toBeInTheDocument();
  } finally {
    view.unmount();
  }
});

test("the events page through the issue's whole record when it holds more than one page", async () => {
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
    await waitFor(() => expect(page.querySelectorAll("[data-event]")).toHaveLength(200));
    await user.click(within(page).getByRole("button", { name: "Show older events" }));
    await waitFor(() => expect(page.querySelectorAll("[data-event]")).toHaveLength(201));
    expect(within(page).getByText(/The first note\./u)).toBeInTheDocument();
    expect(within(page).queryByRole("button", { name: "Show older events" })).toBeNull();
  } finally {
    view.unmount();
  }
});

test("the session page shows its subagents, longest tool calls and compactions", async () => {
  stubReads();
  const view = renderAt(`/activity/sessions/${IMPLEMENTER?.id}?project=INFRA&${SCOPE}`);
  try {
    const page = await screen.findByTestId("activity-session");
    expect(within(page).getByRole("heading", { level: 1 })).toHaveTextContent(
      `Implementer · ${IMPLEMENTER?.title}`
    );
    expect(within(page).getByRole("link", { name: FIXTURE_ISSUE })).toHaveAttribute(
      "href",
      expect.stringContaining(`/activity/issues/${FIXTURE_ISSUE}?`)
    );
    expect(page.querySelectorAll("[data-lane]")).toHaveLength(3);
    const tester = FIXTURE_SUBAGENTS.find(
      (agent) => agent.parent === IMPLEMENTER?.id && agent.role === "tester"
    );
    expect(within(page).getByRole("link", { name: "Tester" })).toHaveAttribute(
      "href",
      expect.stringContaining(`/activity/sessions/${tester?.id}?`)
    );
    expect(within(page).getByText("failed: exit_status")).toBeInTheDocument();
    expect(page.querySelector("[data-session-now]")).toHaveAttribute(
      "data-session-now",
      expect.stringMatching(/^last step at \d\d:\d\d, 2 h ago$/u)
    );
    expect(within(page).queryByRole("button", { name: "Comments by people" })).toBeNull();
    expect(within(page).getByRole("link", { name: `claimed ${FIXTURE_ISSUE}` })).toHaveAttribute(
      "href",
      expect.stringContaining(`/issues/${FIXTURE_ISSUE}`)
    );
    expect(within(page).getByText(/^2 compactions:/u)).toBeInTheDocument();
  } finally {
    view.unmount();
  }
});

test("a session whose spans could not be read shows the reason for each figure, never a zero", async () => {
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
    expect(
      within(page).getByText("Time not recorded: the store refused the read")
    ).toBeInTheDocument();
    expect(
      within(page).getByText("Tool calls not recorded: the store refused the read")
    ).toBeInTheDocument();
    expect(
      within(page).getByText("Compactions not recorded: the store refused the read")
    ).toBeInTheDocument();
    expect(page.querySelector(`[data-lane="${ARCHITECT?.id}"]`)).toHaveTextContent(
      "the store refused the read"
    );
    expect(within(page).queryByText("Model")).toBeNull();
    expect(within(page).queryByText("None in this window.")).toBeNull();
  } finally {
    view.unmount();
  }
});
