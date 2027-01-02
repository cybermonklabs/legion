import { afterEach, beforeEach, expect, type Mock, setSystemTime, spyOn, test } from "bun:test";
import type { Agent, IssueCollaborators } from "@legion/contracts";
import { type QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { createRef } from "react";
import { MemoryRouter } from "react-router-dom";
import { emulateChromiumFocusFixup } from "../../__tests__/chromium-focus-fixup";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { statesOf } from "../../__tests__/registry-states";
import { api } from "../../api/client";
import { issueCollaboratorsQuery } from "../../api/queries";
import { DispatchQueryClient } from "../../api/query-client";
import { legionAgent, otherAgent } from "./collaborators-fixture";
import { IssueCollaboratorList } from "./IssueCollaboratorList";
import { NoTooltips } from "./NoTooltips";
import { ANSWER_LINES, CONTROL_LABELS, EMPTY_STATE_LINES, STATE_LINES } from "./page-words";
import { PROPERTY_LABELS } from "./property-labels";
import { SHOW_MORE, showMoreName } from "./show-more-fixture";

const NOON = new Date(2026, 10, 19, 12, 0, 0, 0);
beforeEach(() => setSystemTime(NOON));
afterEach(() => setSystemTime());

const COLLABORATORS = issueCollaboratorsQuery("CORE-1").queryKey;

const REFRESH_FAILED = "Could not refresh the collaborators. Showing what was last loaded.";

const REFRESH_RETRY = "Retry loading the collaborators";

const READ_FAILED = new Error("the collaborators' read failed");

function live(sessionId: string): Agent {
  return {
    capabilities: ["steer"],
    dir: "/w",
    host: "host",
    last_activity: null,
    last_seen: Date.now(),
    machine_id: "host",
    open_asks: 0,
    roles: [],
    session_id: sessionId,
    state: "live",
    title: sessionId,
  };
}

function renderCollaborators(
  collaborators: IssueCollaborators,
  agents: readonly Agent[] = [],
  firstFailure?: Error
) {
  const read = spyOn(api, "getIssueCollaborators").mockResolvedValue(collaborators);
  if (firstFailure !== undefined) read.mockRejectedValueOnce(firstFailure);
  const states = spyOn(api, "listAgentStates").mockImplementation(statesOf([...agents]));
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const owner = createRef<HTMLButtonElement>();
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <button ref={owner} type="button">
          {PROPERTY_LABELS.collaborators}
        </button>
        <IssueCollaboratorList issueKey="CORE-1" owner={owner} />
      </QueryClientProvider>
    </MemoryRouter>,
    { wrapper: NoTooltips }
  );
  return {
    client,
    owner,
    read,
    restore: () => {
      view.unmount();
      read.mockRestore();
      states.mockRestore();
    },
  };
}

function sessionsIn(container: HTMLElement): string[] {
  return [...container.querySelectorAll("[data-collaborator] [data-agent-name]")].map(
    (node) => node.getAttribute("data-agent-name") ?? ""
  );
}

async function failRefreshThenFirstRead(list: {
  readonly client: QueryClient;
  readonly read: Mock<typeof api.getIssueCollaborators>;
}): Promise<void> {
  list.read.mockRejectedValueOnce(READ_FAILED);
  await act(async () => {
    await list.client.invalidateQueries({ queryKey: COLLABORATORS });
  });
  expect(
    await screen.findByRole("alert"),
    "a failed refresh did not say so over the list it held"
  ).toHaveTextContent(REFRESH_FAILED);
  expect(
    sessionsIn(screen.getByRole("region", { name: CONTROL_LABELS.collaborators_others }))
  ).toEqual(["writer"]);
  list.read.mockRejectedValueOnce(READ_FAILED);
  await act(async () => {
    await list.client.resetQueries({ queryKey: COLLABORATORS });
  });
}

test("a failed refresh of the collaborators keeps the list it holds, says so above it, and its Retry reads again", async () => {
  const list = renderCollaborators({
    agents: [otherAgent("writer", "2026-10-26T01:00:00Z")],
    issue_key: "CORE-1",
    legion_registry: "ok",
    people: [],
  });
  try {
    const others = await screen.findByRole("region", {
      name: CONTROL_LABELS.collaborators_others,
    });
    list.read.mockRejectedValueOnce(READ_FAILED);
    await act(async () => {
      await list.client.invalidateQueries({ queryKey: COLLABORATORS });
    });
    expect(list.client.getQueryState(COLLABORATORS)?.status, "the refresh did not fail").toBe(
      "error"
    );
    const line = await screen.findByRole("alert");
    expect(line, "a failed refresh did not say so over the list it held").toHaveTextContent(
      REFRESH_FAILED
    );
    expect(others.isConnected, "a failed refresh dropped the list it held").toBe(true);
    expect(sessionsIn(others)).toEqual(["writer"]);
    expect(
      line.compareDocumentPosition(others) & Node.DOCUMENT_POSITION_FOLLOWING,
      "the failed refresh's line is not above the list"
    ).toBeTruthy();

    const reads = list.read.mock.calls.length;
    await userEvent.click(within(line).getByRole("button", { name: REFRESH_RETRY }));
    await waitFor(() => expect(screen.queryByRole("alert")).toBeNull());
    expect(list.read, "the failed refresh's Retry did not read again").toHaveBeenCalledTimes(
      reads + 1
    );
    expect(sessionsIn(others)).toEqual(["writer"]);
  } finally {
    list.restore();
  }
});

test("the collaborators split Legion agents into role sections and keep the server's order", async () => {
  const tab = renderCollaborators(
    {
      agents: [
        legionAgent("planner", "planner", "2026-10-26T00:00:00Z"),
        legionAgent("tester", "tester", "2026-10-26T03:00:00Z"),
        legionAgent("new-reviewer", "reviewer", "2026-10-26T05:00:00Z"),
        legionAgent("old-reviewer", "reviewer", "2026-10-26T01:00:00Z", "new-reviewer"),
        legionAgent("checker", "checker", "2026-10-26T04:00:00Z"),
        otherAgent("newer", "2026-10-26T02:00:00Z"),
        otherAgent("older", "2026-10-26T01:00:00Z"),
        otherAgent("quiet", null),
      ],
      issue_key: "CORE-1",
      legion_registry: "ok",
      people: [
        { kind: "user", last_at: "2026-10-26T02:00:00Z", login: "bob", reasons: ["posted"] },
        { kind: "user", last_at: null, login: "alice", reasons: ["assignee", "claimed"] },
      ],
    },
    [live("tester")]
  );

  try {
    const legion = await screen.findByRole("region", { name: CONTROL_LABELS.collaborators_legion });
    expect(
      within(legion)
        .getAllByRole("heading", { level: 3 })
        .map((heading) => heading.textContent)
    ).toEqual(["planner", "tester", "reviewer", "checker"]);
    expect(sessionsIn(legion)).toEqual([
      "planner",
      "tester",
      "new-reviewer",
      "old-reviewer",
      "checker",
    ]);
    const replaced = legion.querySelector('[data-replaced-by="new-reviewer"]');
    expect(replaced?.textContent).toBe("replaced by Legion reviewer · new-reviewer");
    expect(replaced?.querySelector("a")?.getAttribute("href")).toBe("/agents/new-reviewer/live");
    expect(
      within(legion)
        .getByRole("link", { name: "Legion reviewer · old-reviewer" })
        .getAttribute("href")
    ).toBe("/agents/old-reviewer/live");
    await waitFor(() =>
      expect(
        legion.querySelector('[data-agent-name="tester"]')?.getAttribute("data-agent-state")
      ).toBe("running")
    );
    expect(
      legion
        .querySelector('[data-collaborator] [data-agent-name="old-reviewer"]')
        ?.getAttribute("data-agent-state")
    ).toBe("not-running");

    const others = screen.getByRole("region", { name: CONTROL_LABELS.collaborators_others });
    expect(sessionsIn(others)).toEqual(["newer", "older", "quiet"]);

    const people = screen.getByRole("region", { name: CONTROL_LABELS.collaborators_people });
    expect(
      within(people)
        .getAllByRole("listitem")
        .map((row) => row.textContent)
    ).toEqual([expect.stringContaining("bobwrote here"), "aliceassigned, claimed it"]);
    expect(within(people).queryByRole("link")).toBeNull();
    expect(screen.queryByText(EMPTY_STATE_LINES.no_collaborators)).toBeNull();
  } finally {
    tab.restore();
  }
});

test("the collaborators say when Legion's record could not be read, and when nobody worked the issue", async () => {
  const unavailable = renderCollaborators({
    agents: [otherAgent("writer", "2026-10-26T01:00:00Z")],
    issue_key: "CORE-1",
    legion_registry: "unavailable",
    people: [],
  });
  try {
    await screen.findByText(STATE_LINES.legion_record_unreadable);
    expect(screen.queryByRole("region", { name: CONTROL_LABELS.collaborators_legion })).toBeNull();
    expect(
      sessionsIn(screen.getByRole("region", { name: CONTROL_LABELS.collaborators_others }))
    ).toEqual(["writer"]);

    await failRefreshThenFirstRead(unavailable);
    expect((await screen.findByRole("alert")).textContent).toBe(
      ANSWER_LINES.collaborators_unreadable
    );
    await userEvent.click(screen.getByRole("button", { name: CONTROL_LABELS.retry }));
    await waitFor(() => expect(screen.queryByRole("alert")).toBeNull());
    expect(document.activeElement, "the focus fell to the page with Retry").toBe(
      unavailable.owner.current
    );
  } finally {
    unavailable.restore();
  }

  const empty = renderCollaborators({
    agents: [],
    issue_key: "CORE-1",
    legion_registry: "ok",
    people: [],
  });
  try {
    await screen.findByText(EMPTY_STATE_LINES.no_collaborators);
    expect(screen.queryByText(STATE_LINES.legion_record_unreadable)).toBeNull();
    expect(empty.read).toHaveBeenCalledWith("CORE-1");
  } finally {
    empty.restore();
  }
});

test("the collaborators' Retry reads busy while its read is out, and a read that fails again is said again", async () => {
  const list = renderCollaborators({
    agents: [otherAgent("writer", "2026-10-26T01:00:00Z")],
    issue_key: "CORE-1",
    legion_registry: "ok",
    people: [],
  });
  const restoreFocus = emulateChromiumFocusFixup();
  try {
    await screen.findByRole("region", { name: CONTROL_LABELS.collaborators_others });
    await failRefreshThenFirstRead(list);
    const failed = await screen.findByRole("alert");
    const retry = screen.getByRole("button", { name: CONTROL_LABELS.retry });
    const again = Promise.withResolvers<IssueCollaborators>();
    list.read.mockImplementationOnce(() => again.promise);

    act(() => retry.focus());
    await userEvent.keyboard("{Enter}");
    await waitFor(() => expect(list.read).toHaveBeenCalledTimes(4));
    await waitFor(() =>
      expect(retry, "Retry does not read busy while the read it sent again is out").toHaveAttribute(
        "aria-busy",
        "true"
      )
    );
    expect(retry, "Retry turned disabled while the read it sent again is out").toBeEnabled();
    expect(document.activeElement, "Retry lost the focus once it read busy").toBe(retry);

    await act(async () => again.reject(new Error("the collaborators' read failed")));
    await waitFor(() =>
      expect(retry, "Retry still reads busy after the read failed again").not.toHaveAttribute(
        "aria-busy"
      )
    );
    const failedAgain = screen.getByRole("alert");
    expect(failedAgain.textContent).toBe(ANSWER_LINES.collaborators_unreadable);
    expect(
      failedAgain,
      "the second failure was not drawn afresh, so a screen reader would not say it"
    ).not.toBe(failed);
    expect(
      screen.getByRole("button", { name: CONTROL_LABELS.retry }),
      "the line came back with another Retry"
    ).toBe(retry);
    expect(document.activeElement, "Retry lost the focus when the read failed again").toBe(retry);
  } finally {
    restoreFocus();
    list.restore();
  }
});

test("two presses of the collaborators' Retry before a render send one read", async () => {
  const collaborators: IssueCollaborators = {
    agents: [otherAgent("writer", "2026-10-26T01:00:00Z")],
    issue_key: "CORE-1",
    legion_registry: "ok",
    people: [],
  };
  const list = renderCollaborators(collaborators);
  try {
    await screen.findByRole("region", { name: CONTROL_LABELS.collaborators_others });
    await failRefreshThenFirstRead(list);
    const retry = await screen.findByRole("button", { name: CONTROL_LABELS.retry });
    const again = Promise.withResolvers<IssueCollaborators>();
    list.read.mockImplementation(() => again.promise);

    act(() => {
      retry.click();
      retry.click();
    });
    expect(
      list.read,
      "the second press ended the read the first one sent and sent another"
    ).toHaveBeenCalledTimes(4);
    await waitFor(() => expect(retry).toHaveAttribute("aria-busy", "true"));

    await act(async () => again.resolve(collaborators));
    await waitFor(() => expect(screen.queryByRole("alert")).toBeNull());
    expect(list.read).toHaveBeenCalledTimes(4);
  } finally {
    list.restore();
  }
});

test("a first read of the collaborators that failed keeps its line and its Retry, with the focus, while Retry reads again", async () => {
  const collaborators: IssueCollaborators = {
    agents: [otherAgent("writer", "2026-10-26T01:00:00Z")],
    issue_key: "CORE-1",
    legion_registry: "ok",
    people: [],
  };
  const list = renderCollaborators(collaborators, [], new Error("the collaborators' read failed"));
  const restoreFocus = emulateChromiumFocusFixup();
  try {
    const failed = await screen.findByRole("alert");
    expect(failed.textContent).toBe(ANSWER_LINES.collaborators_unreadable);
    const retry = screen.getByRole("button", { name: CONTROL_LABELS.retry });
    const again = Promise.withResolvers<IssueCollaborators>();
    list.read.mockImplementationOnce(() => again.promise);

    act(() => retry.focus());
    await userEvent.keyboard("{Enter}");
    await waitFor(() => expect(list.read).toHaveBeenCalledTimes(2));
    await waitFor(() => {
      expect(
        retry,
        "the line and its Retry went while the read Retry sent again is out"
      ).toBeInTheDocument();
      expect(retry, "Retry does not read busy while the read it sent again is out").toHaveAttribute(
        "aria-busy",
        "true"
      );
    });
    expect(retry, "Retry turned disabled while the read it sent again is out").toBeEnabled();
    expect(document.activeElement, "Retry lost the focus while the read it sent again is out").toBe(
      retry
    );
    expect(
      screen.queryByText(ANSWER_LINES.loading_collaborators),
      "the list says it is loading beside the failure its Retry reads again"
    ).toBeNull();

    await act(async () => again.reject(new Error("the collaborators' read failed")));
    await waitFor(() =>
      expect(retry, "Retry still reads busy after the read failed again").not.toHaveAttribute(
        "aria-busy"
      )
    );
    const failedAgain = screen.getByRole("alert");
    expect(failedAgain.textContent).toBe(ANSWER_LINES.collaborators_unreadable);
    expect(
      failedAgain,
      "the second failure was not drawn afresh, so a screen reader would not say it"
    ).not.toBe(failed);
    expect(
      screen.getByRole("button", { name: CONTROL_LABELS.retry }),
      "the line came back with another Retry"
    ).toBe(retry);
    expect(document.activeElement, "Retry lost the focus when the read failed again").toBe(retry);

    await userEvent.keyboard("{Enter}");
    await screen.findByRole("region", { name: CONTROL_LABELS.collaborators_others });
    expect(screen.queryByRole("alert")).toBeNull();
    expect(
      document.activeElement,
      "the list answered, and the focus fell to the page rather than to the control that opens it"
    ).toBe(list.owner.current);
  } finally {
    restoreFocus();
    list.restore();
  }
});

test("a collaborator's reasons are the page's words, never their tokens", async () => {
  const words = CONTROL_LABELS.collaborator_reasons;
  expect([words.claimed, words.posted]).not.toEqual(["claimed", "posted"]);
  const list = renderCollaborators({
    agents: [otherAgent("writer", null)],
    issue_key: "CORE-1",
    legion_registry: "ok",
    people: [{ kind: "user", last_at: null, login: "carol", reasons: ["claimed", "posted"] }],
  });
  const reasonsIn = (region: HTMLElement) =>
    [...region.querySelectorAll("[data-collaborator]")].map(
      (name) => name.nextElementSibling?.textContent ?? ""
    );
  try {
    const people = await screen.findByRole("region", { name: CONTROL_LABELS.collaborators_people });
    expect(reasonsIn(people)).toEqual([`${words.claimed}, ${words.posted}`]);
    expect(
      reasonsIn(screen.getByRole("region", { name: CONTROL_LABELS.collaborators_others }))
    ).toEqual([words.posted]);
    expect(reasonsIn(people).flatMap((line) => line.split(", "))).not.toContain("posted");
  } finally {
    list.restore();
  }
});

test("each list of collaborators draws 20 at a time, Legion's agents as one list across their roles, and Show more moves the focus to the first it drew", async () => {
  const numbered = (stem: string, count: number) =>
    Array.from({ length: count }, (_, index) => `${stem}-${index + 1}`);
  const implementers = numbered("implementer", 15);
  const reviewers = numbered("reviewer", 10);
  const list = renderCollaborators({
    agents: [
      ...implementers.map((id) => legionAgent(id, "implementer", "2026-10-26T00:00:00Z")),
      ...reviewers.map((id) => legionAgent(id, "reviewer", "2026-10-26T01:00:00Z")),
      ...numbered("other", 25).map((id) => otherAgent(id, null)),
    ],
    issue_key: "CORE-1",
    legion_registry: "ok",
    people: numbered("person", 25).map((login) => ({
      kind: "user" as const,
      last_at: null,
      login,
      reasons: ["posted" as const],
    })),
  });
  try {
    const legion = await screen.findByRole("region", { name: CONTROL_LABELS.collaborators_legion });
    expect(
      sessionsIn(legion),
      "Legion's agents are not one list across their roles, cut after its first 20"
    ).toEqual([...implementers, ...reviewers.slice(0, 5)]);
    for (const name of [
      CONTROL_LABELS.collaborators_legion,
      CONTROL_LABELS.collaborators_others,
      CONTROL_LABELS.collaborators_people,
    ]) {
      const group = screen.getByRole("region", { name });
      const rows = () => within(group).getAllByRole("listitem");
      expect(rows(), `${name} does not draw its first 20`).toHaveLength(20);
      const more = within(group).getByRole("button", { name: SHOW_MORE });
      expect(more.textContent).toBe(showMoreName(5));
      act(() => more.focus());
      await userEvent.keyboard("{Enter}");
      expect(rows(), `${name}: Show more did not draw the rest`).toHaveLength(25);
      expect(more.isConnected, `${name}: Show more stayed once every one was drawn`).toBe(false);
      expect(
        rows()[20]?.contains(document.activeElement),
        `${name}: Show more did not move the focus to the first it drew`
      ).toBe(true);
    }
  } finally {
    list.restore();
  }
});

test("a collaborator's row a refetch takes away from under the focus hands it to no other row", async () => {
  const agents = [
    otherAgent("newer", "2026-10-26T02:00:00Z"),
    otherAgent("older", "2026-10-26T01:00:00Z"),
    otherAgent("quiet", null),
  ];
  const collaborators: IssueCollaborators = {
    agents,
    issue_key: "CORE-1",
    legion_registry: "ok",
    people: [],
  };
  const scrolls = spyOn(Element.prototype, "scrollIntoView");
  const list = renderCollaborators(collaborators);
  try {
    const others = await screen.findByRole("region", { name: CONTROL_LABELS.collaborators_others });
    const name = within(others).getByRole("link", { name: "older" });
    act(() => name.focus());

    list.read.mockResolvedValue({
      ...collaborators,
      agents: agents.filter((agent) => agent.session_id !== "older"),
    });
    await act(async () => {
      await list.client.refetchQueries({ queryKey: COLLABORATORS });
    });
    await waitFor(() => expect(name).not.toBeInTheDocument());
    await afterFrameAndTasks();

    expect(sessionsIn(others)).toEqual(["newer", "quiet"]);
    for (const row of within(others).getAllByRole("listitem")) {
      expect(row.contains(document.activeElement)).toBe(false);
    }
    expect(scrolls).not.toHaveBeenCalled();
  } finally {
    list.restore();
    scrolls.mockRestore();
  }
});
