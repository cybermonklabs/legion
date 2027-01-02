import { afterEach, expect, type Mock, spyOn, test } from "bun:test";
import type { Agent, UserAgentStates } from "@legion/contracts";
import { type QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter, useLocation, useNavigate } from "react-router-dom";
import { refuseToStore } from "../../__tests__/counting-storage";
import { afterFrameAndTasks, frameAndTasks } from "../../__tests__/frames";
import { noAnswer, refusal } from "../../__tests__/kept-page";
import { prioritiesAnswer } from "../../__tests__/priorities-answer";
import { statesOf } from "../../__tests__/registry-states";
import { answerAgentStates } from "../../__tests__/send-answers";
import { ApiError, api } from "../../api/client";
import { whoAmIQuery } from "../../api/queries";
import { DispatchQueryClient } from "../../api/query-client";
import { useAgentWorkspace } from "../agent-view/agent-workspace";
import { liveViewsOf } from "../agent-view/live-views";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import { DESKTOP_WIDTH, stubViewport } from "../margin/margin-fixture";
import { AgentWorkspaceNavigation } from "../refs/WorkspaceLink";
import { Sidebar } from "./Sidebar";

const PLANNER = "planner-session";
const REVIEWER = "reviewer-session";
const TESTER = "tester-session";

function agent(sessionId: string, title: string): Agent {
  return {
    capabilities: ["aside"],
    dir: "/workspaces/legion",
    host: "build-host",
    last_activity: null,
    last_seen: Date.now(),
    machine_id: "build-host",
    open_asks: 0,
    roles: [],
    session_id: sessionId,
    state: "running",
    title,
  };
}

const spies: { mockRestore: () => void }[] = [];
const clients: QueryClient[] = [];

afterEach(() => {
  cleanup();
  for (const client of clients.splice(0)) liveViewsOf(client).signOut("alice");
  window.sessionStorage.removeItem("dispatch.agents.open:alice");
  window.sessionStorage.removeItem("dispatch.agents.last-live:alice");
  for (const spy of spies.splice(0)) spy.mockRestore();
});

function Probe(): ReactNode {
  const location = useLocation();
  const navigate = useNavigate();
  return (
    <div>
      <span data-testid="address">{location.pathname}</span>
      <button onClick={() => navigate(-1)} type="button">
        Back
      </button>
    </div>
  );
}

function Rail(): ReactNode {
  const workspace = useAgentWorkspace("alice", false);
  return (
    <AgentWorkspaceNavigation.Provider value={workspace.navigation}>
      <Sidebar user={{ kind: "user", login: "alice" }} />
      <Probe />
    </AgentWorkspaceNavigation.Provider>
  );
}

function renderRail({
  agentState = {},
  entries = ["/"],
  listed = [agent(PLANNER, "Planner"), agent(REVIEWER, "Reviewer"), agent(TESTER, "Tester")],
}: {
  agentState?: UserAgentStates | Error;
  entries?: string[];
  listed?: Agent[];
} = {}): {
  getMyAgentState: Mock<typeof api.getMyAgentState>;
  putAgentState: Mock<typeof api.putAgentState>;
  queryClient: QueryClient;
} {
  const getMyAgentState = spyOn(api, "getMyAgentState");
  if (agentState instanceof Error) getMyAgentState.mockRejectedValue(agentState);
  else getMyAgentState.mockResolvedValue(agentState);
  spies.push(
    spyOn(api, "whoAmI").mockResolvedValue({ event_head: "0", kind: "user", login: "alice" }),
    spyOn(api, "getCredentialPending").mockResolvedValue(null),
    spyOn(api, "listPriorities").mockResolvedValue(
      prioritiesAnswer([], { empty: "No priority is live now, so the list is empty." })
    ),
    spyOn(api, "listIssues").mockResolvedValue([]),
    spyOn(api, "listProjects").mockResolvedValue([]),
    spyOn(api, "listAgentStates").mockImplementation(statesOf(listed)),
    getMyAgentState
  );
  const putAgentState = answerAgentStates().mockImplementation(async (session, input) => {
    const { pinned_at: held, ...rest } =
      (agentState instanceof Error ? {} : agentState)[session] ?? {};
    return input.pinned === true ? { ...rest, pinned_at: "2026-09-14T12:00:00Z" } : rest;
  });
  spies.push(putAgentState);
  const queryClient = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  clients.push(queryClient);
  queryClient.setQueryData(whoAmIQuery().queryKey, {
    event_head: "0",
    kind: "user",
    login: "alice",
  });
  render(
    <MemoryRouter initialEntries={entries} initialIndex={entries.length - 1}>
      <QueryClientProvider client={queryClient}>
        <Rail />
      </QueryClientProvider>
    </MemoryRouter>
  );
  return { getMyAgentState, putAgentState, queryClient };
}

function pinnedRows(): HTMLElement[] {
  const list = document.getElementById("rail-pinned-agents");
  if (list === null) throw new Error("the rail has no pinned-agents list");
  return [...list.querySelectorAll("li")];
}

function rowTexts(): (string | null)[] {
  return pinnedRows().map((row) => row.textContent);
}

const pins: UserAgentStates = {
  [TESTER]: { pinned_at: "2026-09-14T00:00:03Z", unread_replies: 0 },
  [PLANNER]: { pinned_at: "2026-09-14T00:00:01Z", unread_replies: 2 },
  [REVIEWER]: { pinned_at: "2026-09-14T00:00:02Z", unread_replies: 0 },
};

test("the rail lists the pinned agents, oldest pin first, with their state and unread count", async () => {
  const unpinned = agent("other-session", "Nobody pinned me");
  renderRail({
    agentState: { ...pins, "other-session": { unread_replies: 5 } },
    listed: [
      agent(PLANNER, "Planner"),
      agent(REVIEWER, "Reviewer"),
      agent(TESTER, "Tester"),
      unpinned,
    ],
  });

  await screen.findByRole("link", { name: "Running Planner" });
  await waitFor(() => expect(rowTexts()).toHaveLength(3));
  expect(rowTexts()).toEqual(["Planner2", "Reviewer", "Tester"]);
  expect(screen.getByRole("link", { name: "Agents" }).textContent).toBe("Agents");
  expect(screen.queryByRole("link", { name: "Nobody pinned me" })).toBeNull();
  const rows = pinnedRows();
  expect(
    within(rows[0] as HTMLElement)
      .getByRole("img")
      .getAttribute("aria-label")
  ).toBe("Running");
  expect(within(rows[0] as HTMLElement).getByRole("link")).toHaveAccessibleName("Running Planner");
  expect(within(rows[2] as HTMLElement).getByRole("link")).toHaveAccessibleName("Running Tester");
});

test("the selected pinned agent's row marks the current page once", async () => {
  renderRail({ agentState: pins, entries: [`/agents/${PLANNER}/live`] });

  await waitFor(() => expect(rowTexts()).toHaveLength(3));
  const row = pinnedRows()[0] as HTMLElement;
  const current = [row, ...row.querySelectorAll("*")]
    .filter((node) => node.hasAttribute("aria-current"))
    .map((node) => `${node.tagName.toLowerCase()} ${node.getAttribute("aria-current")}`);
  expect(current).toEqual(["a page"]);
  expect(within(row).getByRole("link")).toHaveAttribute("aria-current", "page");
});

test.each([
  { ending: "gets no answer", failure: noAnswer(), offers: "a Retry" },
  { ending: "is refused", failure: refusal(), offers: "no Retry" },
])(
  "a refresh of the pinned agents that $ending keeps the rows and the count, and says so above them, with $offers",
  async ({ failure, offers }) => {
    const { getMyAgentState, queryClient } = renderRail({ agentState: pins });

    await waitFor(() => expect(rowTexts()).toHaveLength(3));
    getMyAgentState.mockRejectedValue(failure);
    await act(() => queryClient.refetchQueries({ type: "active" }).then(() => undefined));

    const region = screen.getByRole("region", { name: "Pinned agents" });
    const alert = await within(region).findByRole("alert");
    expect(alert).toHaveTextContent("Could not refresh pinned agents.");
    const retry = within(region).queryByRole("button", { name: "Retry agents" });
    expect(retry === null ? "no Retry" : "a Retry").toBe(offers);
    expect(rowTexts()).toEqual(["Planner2", "Reviewer", "Tester"]);
    const first = within(region).getByRole("link", { name: "Running Planner" });
    expect(alert.compareDocumentPosition(first) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();

    getMyAgentState.mockResolvedValue(pins);
    if (retry === null) {
      await act(() => queryClient.refetchQueries({ type: "active" }).then(() => undefined));
    } else await userEvent.setup().click(retry);
    await waitFor(() => expect(within(region).queryByRole("alert")).toBeNull());
    expect(rowTexts()).toEqual(["Planner2", "Reviewer", "Tester"]);
  }
);

test("a first read of the pinned agents that fails stands in place of the rows, and its Retry holds the focus while it reads", async () => {
  const { getMyAgentState } = renderRail({ agentState: new Error("the read failed") });

  const region = await screen.findByRole("region", { name: "Pinned agents" });
  expect(await within(region).findByRole("alert")).toHaveTextContent(
    "Could not load pinned agents."
  );
  expect(within(region).queryAllByRole("link")).toEqual([]);
  const retry = within(region).getByRole("button", { name: "Retry agents" });
  expect(document.getElementById("rail-pinned-agents")).toContainElement(retry);

  const words = within(region).getByText("Could not load pinned agents.");
  await userEvent.setup().click(retry);
  await waitFor(() => expect(retry).not.toHaveAttribute("aria-busy"));
  expect(
    within(region).getByText("Could not load pinned agents."),
    "the second failure was not drawn afresh, so a screen reader would not say it"
  ).not.toBe(words);

  const answer = Promise.withResolvers<UserAgentStates>();
  getMyAgentState.mockReturnValue(answer.promise);
  act(() => retry.focus());
  await userEvent.setup().keyboard("{Enter}");
  expect(retry).toBeInTheDocument();
  expect(document.activeElement).toBe(retry);
  expect(retry).toHaveAttribute("aria-busy", "true");
  expect(retry).toHaveTextContent("Retrying…");
  expect(within(region).getByRole("alert")).toHaveTextContent("Could not load pinned agents.");

  await act(async () => answer.resolve(pins));
  await waitFor(() => expect(rowTexts()).toHaveLength(3));
  expect(within(region).queryByRole("alert")).toBeNull();
});

test.each(["never loaded", "loaded before"] as const)(
  "Retry of pinned agents that %s, pressed with a key, leaves the focus in the side bar once Dispatch refuses the read",
  async (before) => {
    const loaded = before === "loaded before";
    const { getMyAgentState, queryClient } = renderRail({
      agentState: loaded ? pins : noAnswer(),
    });
    if (loaded) {
      await waitFor(() => expect(rowTexts()).toHaveLength(3));
      getMyAgentState.mockRejectedValue(noAnswer());
      await act(() => queryClient.refetchQueries({ type: "active" }).then(() => undefined));
    }
    const region = await screen.findByRole("region", { name: "Pinned agents" });
    const retry = await within(region).findByRole("button", { name: "Retry agents" });
    getMyAgentState.mockRejectedValue(refusal());
    act(() => retry.focus());
    await userEvent.setup().keyboard("{Enter}");
    await waitFor(() => expect(retry).not.toBeInTheDocument());
    await afterFrameAndTasks();
    expect(within(region).getByRole("alert")).toHaveTextContent(
      loaded ? "Could not refresh pinned agents." : "Could not load pinned agents."
    );
    expect(screen.getByRole("navigation")).toContainElement(document.activeElement as HTMLElement);
  }
);

test("pinned agents that Dispatch refuses are named, with no Retry", async () => {
  renderRail({ agentState: new ApiError(403, { code: "FORBIDDEN", error: "no" }) });

  const region = await screen.findByRole("region", { name: "Pinned agents" });
  expect(await within(region).findByRole("alert")).toHaveTextContent(
    "Could not load pinned agents."
  );
  expect(within(region).queryByRole("button", { name: "Retry agents" })).toBeNull();
});

test("a pinned session Dispatch no longer lists reads as not running", async () => {
  renderRail({
    agentState: { [PLANNER]: { pinned_at: "2026-09-14T00:00:01Z", unread_replies: 0 } },
    listed: [agent(REVIEWER, "Reviewer")],
  });

  await waitFor(() => expect(rowTexts()).toEqual(["session:planner-…"]));
  const rows = pinnedRows();
  await waitFor(() =>
    expect(
      within(rows[0] as HTMLElement)
        .getByRole("img")
        .getAttribute("aria-label")
    ).toBe("Not running")
  );
  expect(within(rows[0] as HTMLElement).getByRole("link")).toHaveAccessibleName(
    "Not running session:planner-…"
  );
});

test("two pinned daemon sessions without a title keep their own names, on their rows and on their Unpin buttons", async () => {
  const east = "legion-daemon:build-east";
  const west = "legion-daemon:build-west";
  renderRail({
    agentState: {
      [east]: { pinned_at: "2026-09-14T00:00:01Z", unread_replies: 0 },
      [west]: { pinned_at: "2026-09-14T00:00:02Z", unread_replies: 0 },
    },
    listed: [],
  });

  await waitFor(() => expect(rowTexts()).toEqual([east, west]));
  expect(
    pinnedRows().map((row) => within(row).getByRole("button").getAttribute("aria-label"))
  ).toEqual([`Unpin ${east} from the sidebar`, `Unpin ${west} from the sidebar`]);
});

function foldInAnotherTab(section: string, folded: boolean): void {
  act(() => {
    window.dispatchEvent(
      new StorageEvent("storage", {
        key: `dispatch.sidebar.fold.${section}:alice`,
        newValue: String(folded),
      })
    );
  });
}

function focusAndSettle(control: HTMLElement): Promise<void> {
  return act(async () => {
    control.focus();
    await frameAndTasks();
  });
}

test("a list that another tab folds hands the focus inside it to its own fold button, and takes no other focus", async () => {
  renderRail({ agentState: pins });
  await waitFor(() => expect(rowTexts()).toHaveLength(3));

  await focusAndSettle(screen.getByRole("link", { name: "Running Reviewer" }));
  foldInAnotherTab("agents", true);
  expect(document.getElementById("rail-pinned-agents")).toBeNull();
  expect(document.activeElement).toBe(screen.getByRole("button", { name: "Show pinned agents" }));

  foldInAnotherTab("agents", false);
  expect(rowTexts()).toHaveLength(3);
  const away = screen.getByRole("link", { name: "Agents" });
  await focusAndSettle(away);
  foldInAnotherTab("agents", true);
  expect(document.getElementById("rail-pinned-agents")).toBeNull();
  expect(document.activeElement).toBe(away);
});

test("a list folds and opens when the browser refuses to store the choice", async () => {
  const user = userEvent.setup();
  renderRail({ agentState: pins });
  await waitFor(() => expect(rowTexts()).toHaveLength(3));
  spies.push(refuseToStore());

  await user.click(screen.getByRole("button", { name: "Hide pinned agents" }));
  expect(document.getElementById("rail-pinned-agents")).toBeNull();
  expect(window.localStorage.getItem("dispatch.sidebar.fold.agents:alice")).toBeNull();
  await user.click(screen.getByRole("button", { name: "Show pinned agents" }));
  expect(rowTexts()).toHaveLength(3);
});

test("a list whose fold could not be stored follows what another tab stores later", async () => {
  const user = userEvent.setup();
  renderRail({ agentState: pins });
  await waitFor(() => expect(rowTexts()).toHaveLength(3));
  spies.push(refuseToStore());

  await user.click(screen.getByRole("button", { name: "Hide pinned agents" }));
  expect(document.getElementById("rail-pinned-agents")).toBeNull();
  foldInAnotherTab("agents", true);
  expect(document.getElementById("rail-pinned-agents")).toBeNull();
  foldInAnotherTab("agents", false);
  expect(rowTexts()).toHaveLength(3);
});

test("a list whose fold could not be stored opens when another tab stores it as open for the first time", async () => {
  const user = userEvent.setup();
  spies.push(refuseToStore());
  renderRail({ agentState: pins });
  await waitFor(() => expect(rowTexts()).toHaveLength(3));

  await user.click(screen.getByRole("button", { name: "Hide pinned agents" }));
  expect(document.getElementById("rail-pinned-agents")).toBeNull();
  foldInAnotherTab("agents", false);
  expect(rowTexts()).toHaveLength(3);
});

test("an unread number is drawn as the other muted numbers, and still says what it counts", async () => {
  renderRail({ agentState: pins });
  await waitFor(() => expect(rowTexts()).toHaveLength(3));
  const number = within(pinnedRows()[0] as HTMLElement).getByTitle("New replies 2");
  expect(number.querySelector('[data-slot="count"]')).toHaveTextContent("2");
});

test("the rail says where the pin is when nothing is pinned", async () => {
  renderRail();

  expect(
    await screen.findByText(
      "Pin an agent on the Agents page, or in its live view, to keep it here."
    )
  ).toBeTruthy();
  expect(document.getElementById("rail-pinned-agents")?.tagName).toBe("P");
});

test("folding Pinned agents keeps the Agents link available", async () => {
  const user = userEvent.setup();
  renderRail({ agentState: pins });

  await waitFor(() => expect(rowTexts()).toHaveLength(3));
  expect(screen.getByRole("link", { name: "Agents" }).getAttribute("href")).toBe("/agents");
  const fold = screen.getByRole("button", { name: "Hide pinned agents" });
  expect(fold.getAttribute("aria-expanded")).toBe("true");
  expect(fold.getAttribute("aria-controls")).toBe("rail-pinned-agents");

  await user.click(fold);
  expect(document.getElementById("rail-pinned-agents")).toBeNull();
  expect(screen.getByRole("link", { name: "Agents" }).getAttribute("href")).toBe("/agents");

  await user.click(screen.getByRole("button", { name: "Show pinned agents" }));
  expect(rowTexts()).toHaveLength(3);
});

test("a rail row unpins its agent", async () => {
  const user = userEvent.setup();
  const { putAgentState } = renderRail({ agentState: pins });

  await waitFor(() => expect(rowTexts()).toHaveLength(3));
  await user.click(await screen.findByRole("button", { name: "Unpin Reviewer from the sidebar" }));

  await waitFor(() => expect(rowTexts()).toEqual(["Planner2", "Tester"]));
  expect(putAgentState.mock.calls.map(([session, input]) => [session, input])).toEqual([
    [REVIEWER, { pinned: false }],
  ]);
});

test("a rail row's Unpin is an action: it is not marked pressed, and its pin stays filled", async () => {
  renderRail({ agentState: pins });

  const unpin = await screen.findByRole("button", { name: "Unpin Reviewer from the sidebar" });
  expect(unpin.getAttribute("aria-pressed")).toBeNull();
  expect(unpin.querySelector('svg[data-icon="pin"]')?.getAttribute("fill")).toBe("currentColor");
});

test("Unpin hands the focus on at its press", async () => {
  const user = userEvent.setup();
  const restoreWidth = stubViewport(DESKTOP_WIDTH);
  const stopFocusFixup = emulateChromiumFocusFixup();
  const saved = Promise.withResolvers<UserAgentStates[string]>();
  const { putAgentState } = renderRail({ agentState: pins });
  putAgentState.mockReturnValue(saved.promise);
  try {
    const button = await screen.findByRole("button", { name: "Unpin Reviewer from the sidebar" });
    const prior = screen.getByRole("button", { name: "Unpin Planner from the sidebar" });
    act(() => button.focus());
    await user.keyboard("{Enter}");
    expect(putAgentState).toHaveBeenCalledTimes(1);
    expect(button).not.toBeInTheDocument();
    await afterFrameAndTasks();
    expect(document.activeElement).toBe(prior);
    await act(async () => saved.resolve({ unread_replies: 0 }));
  } finally {
    await act(async () => saved.resolve({ unread_replies: 0 }));
    stopFocusFixup();
    restoreWidth();
  }
});

test("a move between pinned agents from the rail replaces the address, and one from another page pushes", async () => {
  const user = userEvent.setup();
  renderRail({ agentState: pins, entries: ["/", `/agents/${PLANNER}/live`] });

  await waitFor(() => expect(rowTexts()).toHaveLength(3));
  await user.click(await screen.findByRole("link", { name: "Running Reviewer" }));
  expect(screen.getByTestId("address").textContent).toBe(`/agents/${REVIEWER}/live`);

  await user.click(screen.getByRole("button", { name: "Back" }));
  expect(screen.getByTestId("address").textContent).toBe("/");

  await user.click(screen.getByRole("link", { name: "Running Tester" }));
  expect(screen.getByTestId("address").textContent).toBe(`/agents/${TESTER}/live`);
  await user.click(screen.getByRole("button", { name: "Back" }));
  expect(screen.getByTestId("address").textContent).toBe("/");
});
