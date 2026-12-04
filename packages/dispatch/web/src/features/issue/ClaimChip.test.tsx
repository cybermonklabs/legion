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
import { installResizeObserver } from "../../__tests__/scroll-box";
import { stopTheLateWrite } from "../../__tests__/stop-late-write";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, api, NetworkError } from "../../api/client";
import type {
  ClaimHolderLiveness,
  Issue,
  IssueClaim,
  IssueDetails,
  Subscriber,
} from "../../api/types";
import { runningAgent } from "../credentials/agent-fixture";
import { claimIssue as base, sessionClaim as claim } from "../issue-page/issue-fixtures";
import { MarginProvider } from "../margin/margin-context";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { SendStoppedError, stoppedWriteNote } from "../writes/keyed-write";
import { writesOf } from "../writes/write-store";
import { ClaimChip, claimIsTakeable } from "./ClaimChip";
import { IssueHeader } from "./IssueHeader";
import { issuePriority } from "./issue-priority";
import { stateForIssue } from "./pins";
import type { IssuePriorityWrite } from "./useIssuePriority";

// The rows draw through the shared renderer, whose Markdown engine loads lazily, and they run in
// random order, so the file loads the engine before its first row, whichever row that is.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

/** These rows are about the claim chip, not the priority: the header's write never runs, and it
 *  draws no priority, as `base` has none. */
const idlePriorityWrite: IssuePriorityWrite = {
  failed: false,
  pending: false,
  retry: () => undefined,
  shown: issuePriority({ priority: null }),
  stopped: undefined,
  submit: () => undefined,
};

/** The chip's help, as its tooltip says it while the pointer rests on the chip: its first line
 *  and the rest. The chip itself carries no native title. */
async function help(user: UserEvent): Promise<{ first: string; rest: string }> {
  const chip = screen.getByTestId("issue-claim");
  expect(chip).not.toHaveAttribute("title");
  await user.hover(chip);
  const [first, rest] = [...screen.getByRole("tooltip").querySelectorAll("p")].map(
    (line) => line.textContent ?? ""
  );
  return { first: first ?? "", rest: rest ?? "" };
}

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
    referenced_by_count: 0,
  };
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  // The components line reads the project's architecture sources at once, and a project with
  // none offers no picker, so the read does not reach the network.
  const architectureSources = spyOn(api, "listProjectArchitectureSources").mockResolvedValue([]);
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
      architectureSources.mockRestore();
    },
    user,
  };
}

test("a claimed issue names its holder and releases the claim from the header", async () => {
  const subscribers = spyOn(api, "getIssueSubscribers").mockResolvedValue([]);
  const agents = spyOn(api, "listAgents").mockResolvedValue([
    runningAgent({ session_id: "session-one", title: "Implementer" }),
  ]);
  const release = spyOn(api, "releaseIssueClaim").mockResolvedValue({ ...base, claim: null });
  const view = header({ ...base, claim });
  try {
    // The chip is the only place a reader is told what a claim is, and its tooltip's first
    // line names the holder whole.
    await screen.findByTestId("issue-claim");
    const said = await help(view.user);
    expect(said.first).toBe(
      `Claimed by Implementer\u00a0· since ${new Date(claim.at).toLocaleString()}.`
    );
    expect(said.rest).toContain("two agents never take the same work");
    // The holder is drawn by `AgentName`: its name links to its live conversation, and the
    // registry lists it, so it reads as running and the chip adds nothing.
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

// A claim whose session the registry no longer lists is the one any agent may take, and the
// Unclaimed filter counts it as free: the chip has to say so, or a reader sees held work.
test("a holder the registry no longer lists reads as not running", async () => {
  const subscribers = spyOn(api, "getIssueSubscribers").mockResolvedValue([]);
  const agents = spyOn(api, "listAgents").mockResolvedValue([
    runningAgent({ session_id: "session-two", title: "Someone else" }),
  ]);
  const view = header({ ...base, claim });
  try {
    expect(await screen.findByText("not running")).toBeDefined();
    expect((await help(view.user)).rest).toContain("no longer running, so anyone may claim it");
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

// Releasing can fail — an expired session, a 404, a dropped connection — and a button that
// silently returns to "Release" tells a human their click did nothing.
test("a release that fails says so and offers a retry", async () => {
  const subscribers = spyOn(api, "getIssueSubscribers").mockResolvedValue([]);
  const agents = spyOn(api, "listAgents").mockResolvedValue([
    runningAgent({ session_id: "session-one", title: "Implementer" }),
  ]);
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
  const agents = spyOn(api, "listAgents").mockResolvedValue([
    runningAgent({ session_id: "session-one", title: "Live registry title" }),
  ]);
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

// A pointer over the holder's name, most of the chip, shows the claim's own tooltip: no element
// from the name up to the chip carries a native `title` that would show the bare name instead
// (INFRA-3221's R9 moved the chip's help from its `title` into the shared tooltip), so what a
// claim is and when it was taken are not hidden behind the bare name.
test("over the holder's name the claim chip's own tooltip shows, not the name alone", async () => {
  const subscribers = spyOn(api, "getIssueSubscribers").mockResolvedValue([]);
  const agents = spyOn(api, "listAgents").mockResolvedValue([
    runningAgent({ session_id: "session-one", title: "Implementer" }),
  ]);
  const view = header({ ...base, claim });
  try {
    const chip = await screen.findByTestId("issue-claim");
    const name = within(chip).getByRole("link", { name: "Implementer" });
    expect(chip.contains(name.closest("[title]"))).toBe(false);
    await view.user.hover(name);
    const tooltipOver = [...screen.getByRole("tooltip").querySelectorAll("p")]
      .map((line) => line.textContent ?? "")
      .join(" ");
    expect(tooltipOver).toMatch(
      /^Claimed by Implementer\u00a0· since .*two agents never take the same work/
    );
  } finally {
    view.unmount();
    agents.mockRestore();
    subscribers.mockRestore();
  }
});

test("an unclaimed issue shows no holder and nothing to release", async () => {
  const subscribers = spyOn(api, "getIssueSubscribers").mockResolvedValue([]);
  const agents = spyOn(api, "listAgents").mockResolvedValue([]);
  const view = header(base);
  try {
    expect(await screen.findByRole("heading", { level: 1 })).toBeDefined();
    expect(screen.queryByTestId("issue-claim")).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /Release the claim/ })).not.toBeInTheDocument();
  } finally {
    view.unmount();
    agents.mockRestore();
    subscribers.mockRestore();
  }
});

// A holder that has missed its heartbeats has not ended: it is still working the issue, and the
// chip that called it "not running" sent the next agent to take work that was being done
// (dispatch://INFRA-392). The chip has to tell the two apart, say since when it has been quiet
// (R5), and say how long the wait is.
test("a holder that missed its heartbeats reads as unresponsive since its last heartbeat, not gone, and names when the claim comes free", async () => {
  const subscribers = spyOn(api, "getIssueSubscribers").mockResolvedValue([]);
  // Six minutes of silence: inside the claim's grace, so the server would still refuse a take.
  const lastSeen = Date.now() - 6 * 60_000;
  const agents = spyOn(api, "listAgents").mockResolvedValue([
    runningAgent({
      session_id: "session-one",
      title: "Implementer",
      last_seen: lastSeen,
      state: "unresponsive",
    }),
  ]);
  const view = header({ ...base, claim });
  try {
    const stalled = await screen.findByTestId("issue-claim-unresponsive");
    expect(screen.queryByTestId("issue-claim-lapsed")).not.toBeInTheDocument();
    expect(screen.queryByText("not running")).not.toBeInTheDocument();
    // The state and the moment it started, which is what tells a reader whether to wait.
    expect(stalled).toHaveTextContent("unresponsive since");
    expect(
      within(stalled)
        .getByTestId("issue-claim-unresponsive-since")
        .querySelector("time")
        ?.getAttribute("datetime")
    ).toBe(new Date(lastSeen).toISOString());
    const chip = screen.getByTestId("issue-claim");
    const { rest } = await help(view.user);
    expect(rest).toContain("missed its heartbeats without ending");
    expect(rest).toContain(`last seen ${new Date(lastSeen).toLocaleString()}`);
    // The wait the chip names is the sum the server refuses by, not a guess of its own, and the
    // issue is not free until then.
    const takeableAt = lastSeen + ISSUE_CLAIM_UNRESPONSIVE_GRACE_MS;
    expect(rest).toContain(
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

// Past the grace the server grants the next agent that asks the issue, so a chip that still read
// as held would hide pickable work - the fault the Unclaimed filter had too. The holder has still
// not ended, so it is drawn as unresponsive and not as gone.
test("an unresponsive holder past its takeable moment reads takeable now, still unresponsive and never not running", async () => {
  const subscribers = spyOn(api, "getIssueSubscribers").mockResolvedValue([]);
  const lastSeen = Date.now() - (ISSUE_CLAIM_UNRESPONSIVE_GRACE_MS + 60_000);
  const agents = spyOn(api, "listAgents").mockResolvedValue([
    runningAgent({
      session_id: "session-one",
      title: "Implementer",
      last_seen: lastSeen,
      state: "unresponsive",
    }),
  ]);
  const view = header({ ...base, claim });
  try {
    const stalled = await screen.findByTestId("issue-claim-unresponsive");
    expect(stalled).toHaveTextContent("unresponsive since");
    expect(within(stalled).getByTestId("issue-claim-takeable").textContent).toBe(", takeable now");
    expect(screen.queryByTestId("issue-claim-lapsed")).not.toBeInTheDocument();
    expect(screen.queryByText("not running")).not.toBeInTheDocument();
    const chip = screen.getByTestId("issue-claim");
    const { rest } = await help(view.user);
    expect(rest).toContain("another agent may take it now");
    expect(rest).toContain("It has not ended, and may yet answer.");
    expect(
      chip.querySelector('[data-agent-name="session-one"]')?.getAttribute("data-agent-state")
    ).toBe("unresponsive");
  } finally {
    view.unmount();
    agents.mockRestore();
    subscribers.mockRestore();
  }
});

// The issue read judged the holder against its own record, by id; the agent list is a cache
// that can be missing a session it still holds. When the two disagree the read wins, or the
// page would call a stalled holder gone the moment the list dropped it.
test("the issue read's own holder_state outranks an agent list that does not name the holder", async () => {
  const subscribers = spyOn(api, "getIssueSubscribers").mockResolvedValue([]);
  const agents = spyOn(api, "listAgents").mockResolvedValue([]);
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
    // Both moments on the chip are the read's own, not the registry's.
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
    expect((await help(view.user)).rest).toContain(
      `keeps this issue until ${new Date(takeableAt).toLocaleString()}`
    );
  } finally {
    view.unmount();
    agents.mockRestore();
    subscribers.mockRestore();
  }
});

/** A registry holding one unresponsive session, as `claimIsTakeable` reads one. */
function stalledRegistry(sessionID: string, lastSeen: number | undefined) {
  return {
    lastSeen: (id: string) => (id === sessionID ? lastSeen : undefined),
    state: (id: string) =>
      id === sessionID ? ("unresponsive" as const) : ("not-running" as const),
    titles: new Map([[sessionID, "Implementer"]]),
  };
}

// The rule the chip's tone and the Unclaimed filter share is the server's own
// (`claimBlockedBy`): the claim holds until the holder's last registration plus the grace, and
// is takeable after it. A holder nothing dates keeps the claim, because the server refuses that
// take as well.
test("claimIsTakeable follows the server's refusal: held inside the grace, takeable past it", () => {
  const now = Date.parse("2026-09-24T07:00:00Z");
  const inside = now - (ISSUE_CLAIM_UNRESPONSIVE_GRACE_MS - 60_000);
  const past = now - (ISSUE_CLAIM_UNRESPONSIVE_GRACE_MS + 60_000);
  expect(claimIsTakeable(claim, stalledRegistry("session-one", inside), now)).toBe(false);
  expect(claimIsTakeable(claim, stalledRegistry("session-one", past), now)).toBe(true);
  // The exact moment is still the holder's: the server grants the take after it, not at it
  // (`judgeClaim`'s `now.After(takeableAt)`), so a chip that read it free here would paint
  // "takeable now" and list the issue as unclaimed for a take the server answers 409.
  expect(
    claimIsTakeable(
      claim,
      stalledRegistry("session-one", now - ISSUE_CLAIM_UNRESPONSIVE_GRACE_MS),
      now
    )
  ).toBe(false);
  // One millisecond past it the server grants the take, and so does this.
  expect(
    claimIsTakeable(
      claim,
      stalledRegistry("session-one", now - ISSUE_CLAIM_UNRESPONSIVE_GRACE_MS - 1),
      now
    )
  ).toBe(true);
  // Nothing dates the silence, so nothing frees the claim.
  expect(claimIsTakeable(claim, stalledRegistry("session-one", undefined), now)).toBe(false);
  // A session the latest successful read does not list at all has gone, and that claim is free.
  expect(claimIsTakeable(claim, stalledRegistry("session-two", now), now)).toBe(true);
  // A person's claim has no session to miss a heartbeat, and only a person releases it.
  expect(
    claimIsTakeable(
      { actor: { id: "alice", kind: "user" }, at: claim.at },
      stalledRegistry("session-one", past),
      now
    )
  ).toBe(false);
});

/** A fetch that failed, which the write is tried again after: it goes late, for the reader to
 *  stop. */
const dropped = () => new NetworkError("/api/v1/issues/CORE-1", new TypeError("Failed to fetch"));

/** One removable subscriber of CORE-1, as `GET /api/v1/issues/{key}/subscribers` lists it. */
const planner: Subscriber = {
  last_seen: 1,
  live: true,
  removable: true,
  session_id: "session-two",
  title: "Planner",
  topics: [],
};

afterEach(() => window.localStorage.removeItem(ALICE_DETAILS_KEY));

/** Opens the header's subscriber list, in Details, and presses Planner's Unsubscribe and the
 *  dialog's Confirm, the Confirm on the held clock when `held`. */
async function unsubscribePlanner(user: UserEvent, held: boolean) {
  await openIssueDetails(user);
  await user.click(await screen.findByRole("button", { name: /^Subscribers: 1/ }));
  const subscribed = screen.getByRole("region", { name: "Subscribed agents" });
  await user.click(within(subscribed).getByRole("button", { name: "Unsubscribe" }));
  const confirm = within(screen.getByRole("dialog")).getByRole("button", { name: "Confirm" });
  if (held) jest.useFakeTimers();
  await (held ? userOnFakeClock() : user).click(confirm);
}

// A release, a pin or an unsubscribe the reader stopped may have been made: the header says so,
// and that its Retry sends the same change again - a `PUT` or a `DELETE` sends no key - rather
// than that it failed.
test("a release the reader stopped says Retry sends it again, not that it failed", async () => {
  const subscribers = spyOn(api, "getIssueSubscribers").mockResolvedValue([]);
  const agents = spyOn(api, "listAgents").mockResolvedValue([
    runningAgent({ session_id: "session-one", title: "Implementer" }),
  ]);
  const release = spyOn(api, "releaseIssueClaim").mockRejectedValue(dropped());
  const view = header({ ...base, claim });
  try {
    const button = await screen.findByRole("button", { name: "Release the claim on CORE-1" });
    jest.useFakeTimers();
    await userOnFakeClock().click(button);
    await stopTheLateWrite(view.client);
    // The alert's paragraph, without its Retry button's name.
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
  const agents = spyOn(api, "listAgents").mockResolvedValue([]);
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

// The reader can make a stopped pin again from the shell's pending writes as well as from the
// header (`PendingWritesIndicator`'s Retry, `Writes.retry`). Once that lands the pin is saved, so
// the header's line that Dispatch has not confirmed it goes.
test("a stopped pin's line goes once the shell's Retry of it lands", async () => {
  const subscribers = spyOn(api, "getIssueSubscribers").mockResolvedValue([]);
  const agents = spyOn(api, "listAgents").mockResolvedValue([]);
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
  const agents = spyOn(api, "listAgents").mockResolvedValue([]);
  const unsubscribe = spyOn(api, "unsubscribeIssueSession").mockRejectedValue(dropped());
  const view = header(base);
  try {
    await unsubscribePlanner(view.user, true);
    await stopTheLateWrite(view.client);
    expect(screen.getByRole("alert").querySelector("p")?.textContent).toBe(
      stoppedWriteNote("this agent's unsubscribe", "made", {
        method: "DELETE",
        stopped: new SendStoppedError(),
      })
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

// A `DELETE` sends no key, so one made again after an unsubscribe that landed finds the session
// unsubscribed already and is answered `404 SUBSCRIBER_NOT_FOUND`: the unsubscribe done, which
// the header takes as it takes a `204`, reading the subscribers again, not as a refusal.
test("an unsubscribe answered SUBSCRIBER_NOT_FOUND is the unsubscribe done, not a refusal", async () => {
  let listed: Subscriber[] = [planner];
  const subscribers = spyOn(api, "getIssueSubscribers").mockImplementation(async () => listed);
  const agents = spyOn(api, "listAgents").mockResolvedValue([]);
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
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  } finally {
    view.unmount();
    view.client.clear();
    unsubscribe.mockRestore();
    agents.mockRestore();
    subscribers.mockRestore();
  }
});

// INFRA-3221's R9: the chip's help moved from its native title into the shared tooltip, which a
// keyboard reaches. Its first line gives the holder's whole name, so a chip whose name is cut
// needs no native title either.
test("the chip is a Tab stop whose tooltip names the holder whole, and it carries no native title even with its name cut", async () => {
  const subscribers = spyOn(api, "getIssueSubscribers").mockResolvedValue([]);
  const holder = "Implementer whose session title runs on and on".padEnd(120, "!");
  const agents = spyOn(api, "listAgents").mockResolvedValue([
    runningAgent({ session_id: "session-one", title: holder }),
  ]);
  const long: IssueClaim = {
    actor: { kind: "session", id: "session-one", origin: { session_title: holder } },
    at: claim.at,
  };
  // The name ellipsizes: the holder's name (`AgentName`'s `data-agent-name`) holds more than its
  // box shows.
  const scrollWidth = Object.getOwnPropertyDescriptor(HTMLElement.prototype, "scrollWidth");
  Object.defineProperty(HTMLElement.prototype, "scrollWidth", {
    configurable: true,
    get(this: HTMLElement) {
      return this.dataset.agentName === "session-one" ? 900 : 0;
    },
  });
  const view = header({ ...base, claim: long });
  try {
    const chip = await screen.findByTestId("issue-claim");
    await screen.findByText(holder);
    expect(chip).toHaveAttribute("tabindex", "0");
    act(() => chip.focus());
    expect(screen.getByRole("tooltip")).toBeDefined();
    expect(screen.getByRole("tooltip").querySelector("p")?.textContent).toBe(
      `Claimed by ${holder}\u00a0· since ${new Date(claim.at).toLocaleString()}.`
    );
    expect(chip).toHaveAccessibleDescription(new RegExp(`^Claimed by ${holder}\u00a0· since`));
    await view.user.keyboard("{Escape}");
    expect(screen.queryByRole("tooltip")).toBeNull();
    expect(chip).toHaveFocus();
    expect((await help(view.user)).first).toContain(holder);
    // The relative time and the state mark inside keep their own titles; none is the chip's.
    for (const titled of chip.querySelectorAll("[title]"))
      expect(titled.getAttribute("title")).not.toContain("Claimed by");
    expect(chip).not.toHaveAttribute("title");
  } finally {
    view.unmount();
    if (scrollWidth === undefined) Reflect.deleteProperty(HTMLElement.prototype, "scrollWidth");
    else Object.defineProperty(HTMLElement.prototype, "scrollWidth", scrollWidth);
    agents.mockRestore();
    subscribers.mockRestore();
  }
});

// The Board's cards are too narrow for the chip's one line: the stacked chip writes the whole
// name, with the login its session acts for, over the claim's age and the holder's state.
test("a stacked chip writes Claimed by and the whole holder, then the age and state on a line under them", async () => {
  const agents = spyOn(api, "listAgents").mockResolvedValue([]);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const user = userEvent.setup();
  const owned: IssueClaim = {
    actor: {
      kind: "session",
      id: "session-one",
      origin: { session_title: "Implementer" },
      owner: "alice",
    },
    at: claim.at,
  };
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <ClaimChip claim={owned} stacked />
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    expect(await screen.findByText("not running")).toBeDefined();
    const chip = screen.getByTestId("issue-claim");
    expect(chip).toHaveAttribute("data-claim-stacked");
    const [name, state] = [...chip.children];
    expect(name?.textContent).toMatch(/^Claimed by Implementer.*alice/);
    // That the name wraps rather than ellipsizes is layout, which the unit DOM does not do: the
    // browser row "a claimed card's chip writes the session's whole title on lines inside the
    // card" (`e2e/issues-views-legion.e2e.ts`) measures it.
    expect(state?.querySelector("time")?.getAttribute("datetime")).toBe(claim.at);
    expect(state).toHaveTextContent("not running");
    expect(chip).toHaveAttribute("tabindex", "0");
    expect(chip).not.toHaveAttribute("title");
    await user.hover(chip);
    expect(screen.getByRole("tooltip").querySelector("p")?.textContent).toMatch(
      /^Claimed by Implementer.*alice.*\u00a0· since /
    );
  } finally {
    view.unmount();
    client.clear();
    agents.mockRestore();
  }
});

// A claim in a table that wraps its titles (`wraps`: the priorities page's fault lists, a
// priority's work table) is two parts: "Claimed by" with the holder, and the age with the state,
// whose words are text with a no-break space before each separator and a space after it, so they
// break after a separator and never before one. On one line a separator stands between the two
// parts. Once that line does not hold them, the age and the state stand under the holder with no
// separator, and stay so at the room the chip split in, so it never flips back and forth there;
// only a wider room in which both parts fit beside each other draws it on one line again. The
// unit DOM lays nothing out, so each box is given the size a browser would measure, in lines of
// 16 px; the browser row "a claim chip that wraps on a fault tab at 1440 starts no line with its
// separator..." (`e2e/priorities.e2e.ts`) reads the lines a browser draws.
test("a chip that wraps puts its age and state under its holder with no separator once one line does not hold them, and only a wider room draws it on one line again", async () => {
  const agents = spyOn(api, "listAgents").mockResolvedValue([]);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const sizes = installResizeObserver();
  // Every box 100 px wide and `lines` lines of 16 px tall.
  let lines = 1;
  const rect = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(
    () => new DOMRect(0, 0, 100, 16 * lines)
  );
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <div data-testid="host" style={{ lineHeight: "16px" }}>
          <ClaimChip claim={claim} wraps />
        </div>
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    expect(await screen.findByText("not running")).toBeDefined();
    const chip = screen.getByTestId("issue-claim");
    const parts = () => [...chip.children].map((part) => part.textContent);
    // On one line: the holder, the separator, hidden from a screen reader, then the age and state.
    const [holder, dot, state, ...more] = [...chip.children];
    expect(more).toEqual([]);
    expect(holder?.querySelector("time")).toBeNull();
    expect(dot).toHaveAttribute("aria-hidden", "true");
    const age = state?.querySelector("time");
    expect(age?.getAttribute("datetime")).toBe(claim.at);
    const ageAndState = `${age?.textContent}\u00a0· not running`;
    expect(parts()).toEqual(["Claimed by Implementer", "·", ageAndState]);
    // In a room of 400 px one line holds it no more (beside it, say, stands something else).
    const host = screen.getByTestId("host");
    const room = (width: number) =>
      Object.defineProperty(host, "clientWidth", { configurable: true, value: width });
    room(400);
    lines = 2;
    sizes.resize(chip);
    expect(parts()).toEqual(["Claimed by Implementer", ageAndState]);
    // Read again in that room, its two parts, 100 px each and on one line apiece, would fit there
    // beside each other with the separator, but the line did not: it stays split.
    lines = 1;
    sizes.resize(chip);
    expect(parts()).toEqual(["Claimed by Implementer", ageAndState]);
    // A room grown past it, which holds both parts and the separator: one line again.
    room(500);
    sizes.resize(host);
    expect(parts()).toEqual(["Claimed by Implementer", "·", ageAndState]);
    expect(chip).toHaveAttribute("tabindex", "0");
  } finally {
    view.unmount();
    client.clear();
    rect.mockRestore();
    sizes.restore();
    agents.mockRestore();
  }
});
