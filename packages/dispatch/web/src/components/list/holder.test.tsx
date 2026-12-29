import { afterEach, beforeAll, expect, jest, spyOn, test } from "bun:test";
import { ISSUE_CLAIM_UNRESPONSIVE_GRACE_MS } from "@legion/contracts/dispatch-api-constants";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";
import { realClock, tick } from "../../__tests__/fake-clock";
import { ALICE_DETAILS_KEY, openIssueDetails } from "../../__tests__/issue-details";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { statesOf } from "../../__tests__/registry-states";
import { stopTheLateWrite } from "../../__tests__/stop-late-write";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, api, NetworkError } from "../../api/client";
import type { ClaimHolderLiveness, Issue, IssueDetails, Subscriber } from "../../api/types";
import { runningAgent } from "../../features/credentials/agent-fixture";
import { idlePriorityWrite, mockHeaderReads } from "../../features/issue/header-fixture";
import { IssueHeader } from "../../features/issue/IssueHeader";
import { stateForIssue } from "../../features/issue/pins";
import {
  claimIssue as base,
  sessionClaim as claim,
} from "../../features/issue-page/issue-fixtures";
import { MarginProvider } from "../../features/margin/margin-context";
import { warmMarkdownRenderer } from "../../features/refs/markdown-engine";
import { SendStoppedError, stoppedWriteNote } from "../../features/writes/keyed-write";
import { writesOf } from "../../features/writes/write-store";
import { claimIsTakeable } from "./holder";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

test("an untitled suspended session retains its claim on a registry-only read", () => {
  const registered = Date.parse(claim.at);
  const registry = {
    state: () => "suspended" as const,
    titles: new Map<string, string>(),
    lastSeen: () => registered,
  };
  expect(claimIsTakeable(claim, registry, registered + ISSUE_CLAIM_UNRESPONSIVE_GRACE_MS + 1)).toBe(
    false
  );
});

test("a suspended detail read keeps the claim over an older unresponsive registry entry", () => {
  const registered = Date.parse(claim.at);
  const registry = {
    state: () => "unresponsive" as const,
    titles: new Map<string, string>(),
    lastSeen: () => registered,
  };
  const now = registered + ISSUE_CLAIM_UNRESPONSIVE_GRACE_MS + 1;
  expect(claimIsTakeable(claim, registry, now, { holder_state: "unresponsive" })).toBe(true);
  expect(claimIsTakeable(claim, registry, now, { holder_state: "suspended" })).toBe(false);
});

function header(
  issue: Issue,
  liveness: ClaimHolderLiveness = {}
): { client: QueryClient; unmount: () => void; user: UserEvent } {
  const details: IssueDetails = {
    route_status: null,
    route_holder: null,
    route_status_reason: null,
    holder_state: null,
    last_seen: null,
    takeable_at: null,
    ...issue,
    ...liveness,
    artifacts: [],
    children: [],
    design_gates: [],
    open_asks: [],
    progress: { tasks: null, children: null },
    referenced_by_count: null,
  };
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const restoreReads = mockHeaderReads();
  const wrapper = ({ children }: { children: ReactNode }) => (
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <MarginProvider>{children}</MarginProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  const user = userEvent.setup();
  const view = render(
    <IssueHeader
      documentArtifact={undefined}
      isClosed={false}
      issue={details}
      priorityWrite={idlePriorityWrite}
      state={stateForIssue(undefined, issue.key)}
    />,
    { wrapper }
  );
  return {
    client,
    unmount: () => {
      view.unmount();
      restoreReads();
    },
    user,
  };
}

test("a claimed issue names its holder and releases the claim from the header", async () => {
  const subscribers = spyOn(api, "getIssueSubscribers").mockResolvedValue([]);
  const agents = spyOn(api, "listAgentStates").mockImplementation(
    statesOf([runningAgent({ session_id: "session-one", title: "Implementer" })])
  );
  const release = spyOn(api, "releaseIssueClaim").mockResolvedValue({ ...base, claim: null });
  const view = header({ ...base, claim });
  try {
    expect(await screen.findByTitle(/Claimed by Implementer/)).toBeDefined();
    expect(await screen.findByTitle(/two agents never take the same work/)).toBeDefined();
    const chip = screen.getByTestId("issue-claim");
    expect(within(chip).getByRole("link", { name: "Implementer" })).toHaveAttribute(
      "href",
      "/agents/session-one/live"
    );
    await waitFor(() =>
      expect(
        chip.querySelector('[data-agent-name="session-one"]')?.getAttribute("data-agent-state")
      ).toBe("running")
    );
    expect(screen.queryByText("not running")).not.toBeInTheDocument();
    await view.user.click(screen.getByRole("button", { name: "Release the claim on CORE-1" }));
    await waitFor(() => expect(release).toHaveBeenCalledWith("CORE-1", keyedAttempt));
  } finally {
    view.unmount();
    release.mockRestore();
    agents.mockRestore();
    subscribers.mockRestore();
  }
});

test("a holder confirmed gone by the issue read has a takeable claim", async () => {
  const subscribers = spyOn(api, "getIssueSubscribers").mockResolvedValue([]);
  const agents = spyOn(api, "listAgentStates").mockImplementation(
    statesOf([runningAgent({ session_id: "session-two", title: "Someone else" })])
  );
  const view = header({ ...base, claim }, { holder_state: "gone" });
  try {
    expect(await screen.findByText("not running")).toBeDefined();
    expect(screen.getByTitle(/no longer running, so anyone may claim it/)).toBeDefined();
    const chip = screen.getByTestId("issue-claim");
    expect(
      chip.querySelector('[data-agent-name="session-one"]')?.getAttribute("data-agent-state")
    ).toBe("not-running");
    expect(within(chip).getByRole("img", { name: "Not running" })).toBeDefined();
  } finally {
    view.unmount();
    agents.mockRestore();
    subscribers.mockRestore();
  }
});

test("a release that fails says so and offers a retry", async () => {
  const subscribers = spyOn(api, "getIssueSubscribers").mockResolvedValue([]);
  const agents = spyOn(api, "listAgentStates").mockImplementation(
    statesOf([runningAgent({ session_id: "session-one", title: "Implementer" })])
  );
  const release = spyOn(api, "releaseIssueClaim").mockRejectedValue(new Error("network error"));
  const view = header({ ...base, claim });
  try {
    await view.user.click(
      await screen.findByRole("button", { name: "Release the claim on CORE-1" })
    );
    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("Could not release this claim.");
    await view.user.click(screen.getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(release).toHaveBeenCalledTimes(2));
  } finally {
    view.unmount();
    release.mockRestore();
    agents.mockRestore();
    subscribers.mockRestore();
  }
});

test("the claim shows the holder's live title, not the one stamped on the claim", async () => {
  const subscribers = spyOn(api, "getIssueSubscribers").mockResolvedValue([]);
  const agents = spyOn(api, "listAgentStates").mockImplementation(
    statesOf([runningAgent({ session_id: "session-one", title: "Live registry title" })])
  );
  const view = header({ ...base, claim });
  try {
    expect(await screen.findByText("Live registry title")).toBeDefined();
    expect(screen.queryByText("Implementer")).not.toBeInTheDocument();
  } finally {
    view.unmount();
    agents.mockRestore();
    subscribers.mockRestore();
  }
});

test("over the holder's name the claim chip's own tooltip shows, not the name alone", async () => {
  const subscribers = spyOn(api, "getIssueSubscribers").mockResolvedValue([]);
  const agents = spyOn(api, "listAgentStates").mockImplementation(
    statesOf([runningAgent({ session_id: "session-one", title: "Implementer" })])
  );
  const view = header({ ...base, claim });
  try {
    const chip = await screen.findByTestId("issue-claim");
    const name = within(chip).getByRole("link", { name: "Implementer" });
    const tooltipOver = name.closest("[title]");
    expect(tooltipOver).toBe(chip);
    expect(tooltipOver?.getAttribute("title")).toMatch(
      /^Claimed by Implementer · since .*two agents never take the same work/
    );
  } finally {
    view.unmount();
    agents.mockRestore();
    subscribers.mockRestore();
  }
});

test("an unclaimed issue shows no holder and nothing to release", async () => {
  const subscribers = spyOn(api, "getIssueSubscribers").mockResolvedValue([]);
  const agents = spyOn(api, "listAgentStates").mockImplementation(statesOf([]));
  const view = header(base);
  try {
    expect(await screen.findByRole("heading", { level: 1 })).toBeDefined();
    expect(screen.queryByTitle(/Claimed by/)).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /Release the claim/ })).not.toBeInTheDocument();
  } finally {
    view.unmount();
    agents.mockRestore();
    subscribers.mockRestore();
  }
});

test("a holder that missed its heartbeats reads as unresponsive since its last heartbeat, not gone, and names when the claim comes free", async () => {
  const subscribers = spyOn(api, "getIssueSubscribers").mockResolvedValue([]);
  const lastSeen = Date.now() - 6 * 60_000;
  const agents = spyOn(api, "listAgentStates").mockImplementation(
    statesOf([
      runningAgent({
        session_id: "session-one",
        title: "Implementer",
        last_seen: lastSeen,
        state: "unresponsive",
      }),
    ])
  );
  const view = header({ ...base, claim });
  try {
    const stalled = await screen.findByTestId("issue-claim-unresponsive");
    expect(screen.queryByTestId("issue-claim-lapsed")).not.toBeInTheDocument();
    expect(screen.queryByText("not running")).not.toBeInTheDocument();
    expect(stalled).toHaveTextContent("unresponsive since");
    expect(
      within(stalled)
        .getByTestId("issue-claim-unresponsive-since")
        .querySelector("time")
        ?.getAttribute("datetime")
    ).toBe(new Date(lastSeen).toISOString());
    const chip = screen.getByTestId("issue-claim");
    expect(chip.getAttribute("title")).toContain("missed its heartbeats without ending");
    expect(chip.getAttribute("title")).toContain(
      `last seen ${new Date(lastSeen).toLocaleString()}`
    );
    const takeableAt = lastSeen + ISSUE_CLAIM_UNRESPONSIVE_GRACE_MS;
    expect(chip.getAttribute("title")).toContain(
      `keeps this issue until ${new Date(takeableAt).toLocaleString()}, when another agent may take it`
    );
    expect(
      within(stalled)
        .getByTestId("issue-claim-takeable")
        .querySelector("time")
        ?.getAttribute("datetime")
    ).toBe(new Date(takeableAt).toISOString());
    expect(
      chip.querySelector('[data-agent-name="session-one"]')?.getAttribute("data-agent-state")
    ).toBe("unresponsive");
    expect(within(chip).getByRole("img", { name: "Unresponsive" })).toBeDefined();
  } finally {
    view.unmount();
    agents.mockRestore();
    subscribers.mockRestore();
  }
});

test("an unresponsive holder past its takeable moment reads takeable now, still unresponsive and never not running", async () => {
  const subscribers = spyOn(api, "getIssueSubscribers").mockResolvedValue([]);
  const lastSeen = Date.now() - (ISSUE_CLAIM_UNRESPONSIVE_GRACE_MS + 60_000);
  const agents = spyOn(api, "listAgentStates").mockImplementation(
    statesOf([
      runningAgent({
        session_id: "session-one",
        title: "Implementer",
        last_seen: lastSeen,
        state: "unresponsive",
      }),
    ])
  );
  const view = header({ ...base, claim });
  try {
    const stalled = await screen.findByTestId("issue-claim-unresponsive");
    expect(stalled).toHaveTextContent("unresponsive since");
    expect(within(stalled).getByTestId("issue-claim-takeable").textContent).toBe(", takeable now");
    expect(screen.queryByTestId("issue-claim-lapsed")).not.toBeInTheDocument();
    expect(screen.queryByText("not running")).not.toBeInTheDocument();
    const chip = screen.getByTestId("issue-claim");
    expect(chip.getAttribute("title")).toContain("another agent may take it now");
    expect(chip.getAttribute("title")).toContain("It has not ended, and may yet answer.");
    expect(
      chip.querySelector('[data-agent-name="session-one"]')?.getAttribute("data-agent-state")
    ).toBe("unresponsive");
  } finally {
    view.unmount();
    agents.mockRestore();
    subscribers.mockRestore();
  }
});

test("the issue read's own holder_state outranks an agent list that does not name the holder", async () => {
  const subscribers = spyOn(api, "getIssueSubscribers").mockResolvedValue([]);
  const agents = spyOn(api, "listAgentStates").mockImplementation(statesOf([]));
  const lastSeen = new Date(Date.now() - 6 * 60_000).toISOString();
  const takeableAt = new Date(Date.now() + 14 * 60_000).toISOString();
  const liveness: ClaimHolderLiveness = {
    holder_state: "unresponsive",
    last_seen: lastSeen,
    takeable_at: takeableAt,
  };
  const view = header({ ...base, claim }, liveness);
  try {
    const stalled = await screen.findByTestId("issue-claim-unresponsive");
    expect(screen.queryByTestId("issue-claim-lapsed")).not.toBeInTheDocument();
    expect(
      within(stalled)
        .getByTestId("issue-claim-unresponsive-since")
        .querySelector("time")
        ?.getAttribute("datetime")
    ).toBe(lastSeen);
    expect(
      within(stalled)
        .getByTestId("issue-claim-takeable")
        .querySelector("time")
        ?.getAttribute("datetime")
    ).toBe(takeableAt);
    expect(screen.getByTestId("issue-claim").getAttribute("title")).toContain(
      `keeps this issue until ${new Date(takeableAt).toLocaleString()}`
    );
  } finally {
    view.unmount();
    agents.mockRestore();
    subscribers.mockRestore();
  }
});

test("a suspended holder is labelled Suspended, not Running, and keeps its claim over an older unresponsive registry entry", async () => {
  const subscribers = spyOn(api, "getIssueSubscribers").mockResolvedValue([]);
  const lastSeen = Date.now() - (ISSUE_CLAIM_UNRESPONSIVE_GRACE_MS + 60_000);
  const agents = spyOn(api, "listAgentStates").mockImplementation(
    statesOf([
      runningAgent({
        session_id: "session-one",
        title: "Implementer",
        last_seen: lastSeen,
        state: "unresponsive",
      }),
    ])
  );
  const view = header({ ...base, claim }, { holder_state: "suspended" });
  try {
    const chip = await screen.findByTestId("issue-claim");
    await waitFor(() =>
      expect(
        chip.querySelector('[data-agent-name="session-one"]')?.getAttribute("data-agent-state")
      ).toBe("suspended")
    );
    expect(within(chip).getByRole("img", { name: "Suspended" })).toBeDefined();
    expect(within(chip).queryByRole("img", { name: "Running" })).not.toBeInTheDocument();
    expect(screen.queryByTestId("issue-claim-unresponsive")).not.toBeInTheDocument();
    expect(screen.queryByTestId("issue-claim-lapsed")).not.toBeInTheDocument();
    expect(screen.queryByTestId("issue-claim-takeable")).not.toBeInTheDocument();
    expect(
      claimIsTakeable(
        claim,
        {
          lastSeen: () => lastSeen,
          state: () => "unresponsive" as const,
          titles: new Map([["session-one", "Implementer"]]),
        },
        Date.now(),
        { holder_state: "suspended" }
      )
    ).toBe(false);
  } finally {
    view.unmount();
    agents.mockRestore();
    subscribers.mockRestore();
  }
});

function stalledRegistry(sessionID: string, lastSeen: number | undefined) {
  return {
    lastSeen: (id: string) => (id === sessionID ? lastSeen : undefined),
    state: (id: string) =>
      id === sessionID ? ("unresponsive" as const) : ("not-running" as const),
    titles: new Map([[sessionID, "Implementer"]]),
  };
}

test("claimIsTakeable follows the server's refusal: held inside the grace, takeable past it", () => {
  const now = Date.parse("2026-09-24T07:00:00Z");
  const inside = now - (ISSUE_CLAIM_UNRESPONSIVE_GRACE_MS - 60_000);
  const past = now - (ISSUE_CLAIM_UNRESPONSIVE_GRACE_MS + 60_000);
  expect(claimIsTakeable(claim, stalledRegistry("session-one", inside), now)).toBe(false);
  expect(claimIsTakeable(claim, stalledRegistry("session-one", past), now)).toBe(true);
  expect(
    claimIsTakeable(
      claim,
      stalledRegistry("session-one", now - ISSUE_CLAIM_UNRESPONSIVE_GRACE_MS),
      now
    )
  ).toBe(false);
  expect(
    claimIsTakeable(
      claim,
      stalledRegistry("session-one", now - ISSUE_CLAIM_UNRESPONSIVE_GRACE_MS - 1),
      now
    )
  ).toBe(true);
  expect(claimIsTakeable(claim, stalledRegistry("session-one", undefined), now)).toBe(false);
  expect(claimIsTakeable(claim, stalledRegistry("session-two", now), now)).toBe(false);
  expect(
    claimIsTakeable(
      { actor: { id: "alice", kind: "user" }, at: claim.at },
      stalledRegistry("session-one", past),
      now
    )
  ).toBe(false);
});

const dropped = () => new NetworkError("/api/v1/issues/CORE-1", new TypeError("Failed to fetch"));

const planner: Subscriber = {
  last_seen: 1,
  live: true,
  removable: true,
  session_id: "session-two",
  title: "Planner",
  topics: [],
};

afterEach(() => window.localStorage.removeItem(ALICE_DETAILS_KEY));

async function unsubscribePlanner(user: UserEvent, held: boolean) {
  await openIssueDetails(user);
  await user.click(await screen.findByRole("button", { name: /^Subscribers: 1/ }));
  const subscribed = screen.getByRole("region", { name: "Subscribed agents" });
  await user.click(within(subscribed).getByRole("button", { name: "Unsubscribe" }));
  const confirm = within(screen.getByRole("dialog")).getByRole("button", { name: "Confirm" });
  if (held) jest.useFakeTimers();
  await (held ? userOnFakeClock() : user).click(confirm);
}

test("a release the reader stopped says Retry sends it again, not that it failed", async () => {
  const subscribers = spyOn(api, "getIssueSubscribers").mockResolvedValue([]);
  const agents = spyOn(api, "listAgentStates").mockImplementation(
    statesOf([runningAgent({ session_id: "session-one", title: "Implementer" })])
  );
  const release = spyOn(api, "releaseIssueClaim").mockRejectedValue(dropped());
  const view = header({ ...base, claim });
  try {
    const button = await screen.findByRole("button", { name: "Release the claim on CORE-1" });
    jest.useFakeTimers();
    await userOnFakeClock().click(button);
    await stopTheLateWrite(view.client);
    expect(screen.getByRole("alert").querySelector("p")?.textContent).toBe(
      stoppedWriteNote("the release of this claim", "made", {
        method: "DELETE",
        stopped: new SendStoppedError(),
      })
    );
  } finally {
    realClock();
    view.unmount();
    view.client.clear();
    release.mockRestore();
    agents.mockRestore();
    subscribers.mockRestore();
  }
});

test("a pin the reader stopped says Retry sends it again, not that it failed", async () => {
  const subscribers = spyOn(api, "getIssueSubscribers").mockResolvedValue([]);
  const agents = spyOn(api, "listAgentStates").mockImplementation(statesOf([]));
  const pin = spyOn(api, "putIssueState").mockRejectedValue(dropped());
  const state = spyOn(api, "getMyState").mockResolvedValue({});
  const view = header(base);
  try {
    const button = await screen.findByRole("button", { name: "Pin issue" });
    jest.useFakeTimers();
    await userOnFakeClock().click(button);
    await stopTheLateWrite(view.client);
    expect(screen.getByRole("alert").querySelector("p")?.textContent).toBe(
      stoppedWriteNote("the pin status", "saved", {
        method: "PUT",
        stopped: new SendStoppedError(),
      })
    );
  } finally {
    realClock();
    view.unmount();
    view.client.clear();
    pin.mockRestore();
    state.mockRestore();
    agents.mockRestore();
    subscribers.mockRestore();
  }
});

test("a stopped pin's line goes once the shell's Retry of it lands", async () => {
  const subscribers = spyOn(api, "getIssueSubscribers").mockResolvedValue([]);
  const agents = spyOn(api, "listAgentStates").mockImplementation(statesOf([]));
  const pin = spyOn(api, "putIssueState").mockRejectedValue(dropped());
  const state = spyOn(api, "getMyState").mockResolvedValue({});
  const view = header(base);
  try {
    const button = await screen.findByRole("button", { name: "Pin issue" });
    jest.useFakeTimers();
    await userOnFakeClock().click(button);
    await stopTheLateWrite(view.client);
    expect(screen.getByRole("alert").textContent).toStartWith(
      "Dispatch has not confirmed the pin status"
    );
    const stoppedTries = pin.mock.calls.length;
    pin.mockResolvedValue({ dismissed: [], last_read_seq: 0, pinned: true, seq: 1 });
    const [row] = writesOf(view.client).rows();
    act(() => writesOf(view.client).retry(row?.id ?? 0));
    await tick(1_000);
    expect(pin.mock.calls.length, "the shell's Retry sent the pin again").toBe(stoppedTries + 1);
    expect(writesOf(view.client).rows(), "the shell's Retry of the pin did not land").toEqual([]);
    expect(
      screen.queryByRole("alert"),
      "the stopped pin's line stayed after the shell's Retry of it landed"
    ).not.toBeInTheDocument();
  } finally {
    realClock();
    view.unmount();
    view.client.clear();
    pin.mockRestore();
    state.mockRestore();
    agents.mockRestore();
    subscribers.mockRestore();
  }
});

test("an unsubscribe the reader stopped says Retry sends it again, not that it failed", async () => {
  const subscribers = spyOn(api, "getIssueSubscribers").mockResolvedValue([planner]);
  const agents = spyOn(api, "listAgentStates").mockImplementation(statesOf([]));
  const unsubscribe = spyOn(api, "unsubscribeIssueSession").mockRejectedValue(dropped());
  const view = header(base);
  try {
    await unsubscribePlanner(view.user, true);
    await stopTheLateWrite(view.client);
    expect(screen.getByRole("alert").querySelector("p")?.textContent).toBe(
      "Your unsubscribe request may have been saved. Retry sends it again. If you retry within 24 hours of the first try, Dispatch keeps it only once. After 24 hours, a Retry is a new write, and it can be saved twice."
    );
  } finally {
    realClock();
    view.unmount();
    view.client.clear();
    unsubscribe.mockRestore();
    agents.mockRestore();
    subscribers.mockRestore();
  }
});

test("an unsubscribe answered SUBSCRIBER_NOT_FOUND says that it was not taken, and the count drops the agent", async () => {
  let listed: Subscriber[] = [planner];
  const subscribers = spyOn(api, "getIssueSubscribers").mockImplementation(async () => listed);
  const agents = spyOn(api, "listAgentStates").mockImplementation(statesOf([]));
  const unsubscribe = spyOn(api, "unsubscribeIssueSession").mockImplementation(async () => {
    listed = [];
    throw new ApiError(404, { code: "SUBSCRIBER_NOT_FOUND", error: "session is not subscribed" });
  });
  const view = header(base);
  try {
    await unsubscribePlanner(view.user, false);
    await waitFor(() =>
      expect(screen.getByRole("button", { name: /^Subscribers: 0/ })).toBeDefined()
    );
    expect(screen.getByRole("alert").querySelector("p")?.textContent).toBe(
      "Could not request the unsubscribe."
    );
  } finally {
    view.unmount();
    view.client.clear();
    unsubscribe.mockRestore();
    agents.mockRestore();
    subscribers.mockRestore();
  }
});
