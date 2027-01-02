import { expect, jest, type Mock, spyOn, test } from "bun:test";
import {
  type ClaimHolderLiveness,
  ISSUE_CLAIM_UNRESPONSIVE_GRACE_MS,
  type Issue,
  type IssueClaim,
  type IssueDetails,
} from "@legion/contracts";
import { QueryClient, QueryClientProvider, useQuery } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";
import { emulateChromiumFocusFixup } from "../../__tests__/chromium-focus-fixup";
import { realClock, tick } from "../../__tests__/fake-clock";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { refusedBeforeKey } from "../../__tests__/refused-before-key";
import { statesOf } from "../../__tests__/registry-states";
import { stopTheLateWrite } from "../../__tests__/stop-late-write";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, api, NetworkError } from "../../api/client";
import { issueQuery } from "../../api/queries";
import { ACTION_BOUND_MS } from "../../components/focus-place";
import { runningAgent } from "../credentials/agent-fixture";
import { stateForIssue } from "../issue/pins";
import { MarginProvider } from "../margin/margin-context";
import { knownSessionQuery } from "../refs/known-sessions";
import { SEND_DEADLINE_MS, SendStoppedError, stoppedWriteNote } from "../writes/keyed-write";
import { writesOf } from "../writes/useWrites";
import { IssueClaimControl, RELEASE_FAILED } from "./IssueClaimControl";
import {
  claimIssue as base,
  sessionClaim as claim,
  reviewerClaim,
  settleFocus,
} from "./issue-fixtures";
import { NoTooltips } from "./NoTooltips";
import { ANSWER_LINES, CONTROL_LABELS } from "./page-words";
import { useIssueHeaderWrites } from "./useIssueHeaderWrites";

function ClaimRow({ issueKey }: { issueKey: string }): ReactNode {
  const issue = useQuery({ ...issueQuery(issueKey), enabled: false }).data;
  return issue === undefined ? null : <ClaimWrites issue={issue} />;
}

function ClaimWrites({ issue }: { issue: IssueDetails }): ReactNode {
  const writes = useIssueHeaderWrites(issue, stateForIssue(undefined, issue.key));
  return <IssueClaimControl issue={issue} writes={writes} />;
}

interface ClaimRowView {
  client: QueryClient;
  drawClaim: (next: IssueClaim | null) => void;
  unmount: () => void;
  user: UserEvent;
}

function claimRow(
  issue: Issue,
  liveness: ClaimHolderLiveness = {},
  { tooltips = false }: { tooltips?: boolean } = {}
): ClaimRowView {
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
  client.setQueryData(issueQuery(details.key).queryKey, details);
  const wrapper = ({ children }: { children: ReactNode }) => (
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <MarginProvider>{tooltips ? children : <NoTooltips>{children}</NoTooltips>}</MarginProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  const user = userEvent.setup();
  const view = render(<ClaimRow issueKey={details.key} />, { wrapper });
  return {
    client,
    drawClaim: (next) => {
      const read = client.getQueryData<IssueDetails>(issueQuery(details.key).queryKey);
      if (read === undefined) throw new Error("the row reads no cached issue");
      act(() => client.setQueryData(issueQuery(details.key).queryKey, { ...read, claim: next }));
    },
    unmount: () => view.unmount(),
    user,
  };
}

test("a claimed issue names its holder and releases the claim from Details", async () => {
  const subscribers = spyOn(api, "getIssueSubscribers").mockResolvedValue({ rows: [] });
  const agents = spyOn(api, "listAgentStates").mockImplementation(
    statesOf([runningAgent({ session_id: "session-one", title: "Implementer" })])
  );
  const release = spyOn(api, "releaseIssueClaim").mockResolvedValue({ ...base, claim: null });
  const view = claimRow({ ...base, claim });
  try {
    const claimed = await screen.findByTestId("issue-claim");
    expect(claimed.textContent).not.toContain("Claimed by");
    expect(claimed.textContent).toContain("Implementer");
    expect(claimed.querySelector("time")?.textContent ?? "").toMatch(/\(.+\)/);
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

test("a holder omitted from the agent list has unknown liveness and is not marked free", async () => {
  const subscribers = spyOn(api, "getIssueSubscribers").mockResolvedValue({ rows: [] });
  const agents = spyOn(api, "listAgentStates").mockImplementation(
    statesOf([runningAgent({ session_id: "session-two", title: "Someone else" })])
  );
  const view = claimRow({ ...base, claim });
  try {
    act(() => {
      view.client.setQueryData(knownSessionQuery(claim.actor.id).queryKey, {
        known: true,
        title: "Stored metadata title",
      });
    });
    const chip = await screen.findByTestId("issue-claim");
    await waitFor(() => {
      expect(chip).toHaveTextContent("running state unknown");
      expect(chip.querySelector('[data-agent-name="session-one"]')).toHaveAttribute(
        "data-agent-state",
        "unknown"
      );
    });
    expect(chip).toHaveTextContent("Implementer");
    expect(chip).not.toHaveTextContent("Stored metadata title");
    expect(chip).not.toHaveTextContent(/not running|takeable|free for/);
    expect(within(chip).queryByRole("img", { name: "Not running" })).toBeNull();
  } finally {
    view.unmount();
    agents.mockRestore();
    subscribers.mockRestore();
  }
});

test("a release that fails says so and offers a retry", async () => {
  const subscribers = spyOn(api, "getIssueSubscribers").mockResolvedValue({ rows: [] });
  const agents = spyOn(api, "listAgentStates").mockImplementation(
    statesOf([runningAgent({ session_id: "session-one", title: "Implementer" })])
  );
  const release = spyOn(api, "releaseIssueClaim").mockRejectedValue(new Error("network error"));
  const view = claimRow({ ...base, claim });
  try {
    await view.user.click(
      await screen.findByRole("button", { name: "Release the claim on CORE-1" })
    );
    const alert = await screen.findByRole("alert");
    expect(alert.textContent).toBe(RELEASE_FAILED);
    await view.user.click(screen.getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(release).toHaveBeenCalledTimes(2));
  } finally {
    view.unmount();
    release.mockRestore();
    agents.mockRestore();
    subscribers.mockRestore();
  }
});

test("a release Dispatch refuses says Dispatch's reason beside its words", async () => {
  const subscribers = spyOn(api, "getIssueSubscribers").mockResolvedValue({ rows: [] });
  const agents = spyOn(api, "listAgentStates").mockImplementation(
    statesOf([runningAgent({ session_id: "session-one", title: "Implementer" })])
  );
  const reason = "bob claimed this issue at 2026-09-24T06:00:00Z; ask bob to release it";
  const release = spyOn(api, "releaseIssueClaim").mockRejectedValue(
    new ApiError(409, { code: "ISSUE_CLAIMED", error: reason })
  );
  const view = claimRow({ ...base, claim });
  try {
    await view.user.click(
      await screen.findByRole("button", { name: "Release the claim on CORE-1" })
    );
    const alert = await screen.findByRole("alert");
    expect(alert, "the refusal does not say the release failed").toHaveTextContent(RELEASE_FAILED);
    expect(alert, "the refusal does not say Dispatch's reason").toHaveTextContent(reason);
  } finally {
    view.unmount();
    release.mockRestore();
    agents.mockRestore();
    subscribers.mockRestore();
  }
});

test("a release the reader stopped says in Details that it may have been made, not that it failed", async () => {
  const subscribers = spyOn(api, "getIssueSubscribers").mockResolvedValue({ rows: [] });
  const agents = spyOn(api, "listAgentStates").mockImplementation(
    statesOf([runningAgent({ session_id: "session-one", title: "Implementer" })])
  );
  const release = spyOn(api, "releaseIssueClaim").mockRejectedValue(
    new NetworkError("/api/v1/issues/CORE-1/claim", new TypeError("Failed to fetch"))
  );
  const view = claimRow({ ...base, claim });
  const stopped = stoppedWriteNote("the release of this claim", "made", {
    method: "DELETE",
    repeatActsAgain: true,
    stopped: new SendStoppedError(),
  });
  try {
    const control = await screen.findByRole("button", { name: "Release the claim on CORE-1" });
    jest.useFakeTimers();
    const user = userOnFakeClock();
    await user.click(control);
    await stopTheLateWrite(view.client);
    expect(screen.getByRole("alert").textContent).toBe(stopped);

    const retried = Promise.withResolvers<Issue>();
    release.mockImplementationOnce(() => retried.promise);
    const made = release.mock.calls.length;
    await user.click(screen.getByRole("button", { name: CONTROL_LABELS.retry }));
    await waitFor(() => expect(release).toHaveBeenCalledTimes(made + 1));
    await waitFor(() => expect(control).toHaveTextContent(ANSWER_LINES.saving_release));
    expect(
      screen.getByRole("alert").textContent,
      "the line turned to a failure while the release its Retry sent is out"
    ).toBe(stopped);

    await act(async () => retried.resolve({ ...base, claim: null }));
    expect(await screen.findByText(CONTROL_LABELS.none)).toBeDefined();
  } finally {
    realClock();
    view.unmount();
    view.client.clear();
    release.mockRestore();
    agents.mockRestore();
    subscribers.mockRestore();
  }
});

test("a release the reader stopped still says that it may have been made when its Retries are refused before Dispatch read their key", async () => {
  const subscribers = spyOn(api, "getIssueSubscribers").mockResolvedValue({ rows: [] });
  const agents = spyOn(api, "listAgentStates").mockImplementation(
    statesOf([runningAgent({ session_id: "session-one", title: "Implementer" })])
  );
  const path = "/api/v1/issues/CORE-1/claim";
  const release = spyOn(api, "releaseIssueClaim").mockImplementation((_key, bounds) => {
    bounds.sent?.({ method: "DELETE", path });
    return Promise.reject(new NetworkError(path, new TypeError("Failed to fetch")));
  });
  const view = claimRow({ ...base, claim });
  try {
    const control = await screen.findByRole("button", { name: "Release the claim on CORE-1" });
    jest.useFakeTimers();
    const user = userOnFakeClock();
    await user.click(control);
    await stopTheLateWrite(view.client);
    const keys = () => release.mock.calls.map(([, bounds]) => bounds.key);
    const made = keys().length;
    release.mockImplementation(() => Promise.reject(refusedBeforeKey()));
    for (const retries of [1, 2]) {
      await user.click(screen.getByRole("button", { name: CONTROL_LABELS.retry }));
      await tick(0);
      expect(keys()).toHaveLength(made + retries);
      expect(screen.getByRole("alert").textContent).toStartWith(
        "Dispatch has not confirmed the release of this claim: it may have been made. " +
          'Dispatch\'s last answer: "This attempt was forbidden".'
      );
    }
    expect(keys()[made]).toBe(keys()[0]);
  } finally {
    realClock();
    view.unmount();
    view.client.clear();
    release.mockRestore();
    agents.mockRestore();
    subscribers.mockRestore();
  }
});

test("a release the reader stopped, read made after it, hands Release's focus to the row's None", async () => {
  const subscribers = spyOn(api, "getIssueSubscribers").mockResolvedValue({ rows: [] });
  const agents = spyOn(api, "listAgentStates").mockImplementation(
    statesOf([runningAgent({ session_id: "session-one", title: "Implementer" })])
  );
  const release = spyOn(api, "releaseIssueClaim").mockRejectedValue(
    new NetworkError("/api/v1/issues/CORE-1/claim", new TypeError("Failed to fetch"))
  );
  const view = claimRow({ ...base, claim });
  const stopBlurring = emulateChromiumFocusFixup();
  try {
    const control = await screen.findByRole("button", { name: "Release the claim on CORE-1" });
    jest.useFakeTimers();
    const user = userOnFakeClock();
    act(() => control.focus());
    await user.keyboard("{Enter}");
    await tick(SEND_DEADLINE_MS + 1_000);
    const [late] = writesOf(view.client).rows();
    expect(late?.status).toBe("late");
    act(() => {
      writesOf(view.client).stop(late?.id ?? 0);
    });
    await tick(2_000);
    expect(screen.getByRole("alert")).toBeDefined();
    expect(document.activeElement).toBe(control);

    view.drawClaim(null);
    const none = screen.getByText(CONTROL_LABELS.none);
    await tick(100);
    expect(document.activeElement === none, `Focus was ${document.activeElement?.tagName}`).toBe(
      true
    );
  } finally {
    realClock();
    stopBlurring();
    view.unmount();
    view.client.clear();
    release.mockRestore();
    agents.mockRestore();
    subscribers.mockRestore();
  }
});

test("guard: a release the reader stopped, read made past the bound after it, leaves Release's focus on the page's body", async () => {
  const subscribers = spyOn(api, "getIssueSubscribers").mockResolvedValue({ rows: [] });
  const agents = spyOn(api, "listAgentStates").mockImplementation(
    statesOf([runningAgent({ session_id: "session-one", title: "Implementer" })])
  );
  const release = spyOn(api, "releaseIssueClaim").mockRejectedValue(
    new NetworkError("/api/v1/issues/CORE-1/claim", new TypeError("Failed to fetch"))
  );
  const view = claimRow({ ...base, claim });
  const stopBlurring = emulateChromiumFocusFixup();
  try {
    const control = await screen.findByRole("button", { name: "Release the claim on CORE-1" });
    jest.useFakeTimers();
    const user = userOnFakeClock();
    act(() => control.focus());
    await user.keyboard("{Enter}");
    await tick(SEND_DEADLINE_MS + 1_000);
    const [late] = writesOf(view.client).rows();
    expect(late?.status).toBe("late");
    act(() => {
      writesOf(view.client).stop(late?.id ?? 0);
    });
    await tick(ACTION_BOUND_MS + 1_000);
    expect(screen.getByRole("alert")).toBeDefined();
    expect(document.activeElement).toBe(control);

    view.drawClaim(null);
    expect(screen.getByText(CONTROL_LABELS.none)).toBeDefined();
    await tick(100);
    expect(
      document.activeElement === document.body,
      `Focus was ${document.activeElement?.tagName}`
    ).toBe(true);
  } finally {
    realClock();
    stopBlurring();
    view.unmount();
    view.client.clear();
    release.mockRestore();
    agents.mockRestore();
    subscribers.mockRestore();
  }
});

test("Release keeps the focus while its release is out, refuses a press, and a second press sends none", async () => {
  const subscribers = spyOn(api, "getIssueSubscribers").mockResolvedValue({ rows: [] });
  const agents = spyOn(api, "listAgentStates").mockImplementation(
    statesOf([runningAgent({ session_id: "session-one", title: "Implementer" })])
  );
  const released = Promise.withResolvers<Issue>();
  const release = spyOn(api, "releaseIssueClaim").mockImplementation(() => released.promise);
  const view = claimRow({ ...base, claim });
  const stopBlurring = emulateChromiumFocusFixup();
  try {
    const button = await screen.findByRole("button", { name: "Release the claim on CORE-1" });
    act(() => button.focus());
    await view.user.keyboard("{Enter}");
    await waitFor(() => expect(release).toHaveBeenCalledTimes(1));
    await waitFor(() =>
      expect(button, "Release does not say the release is out").toHaveTextContent(
        ANSWER_LINES.saving_release
      )
    );
    expect(document.activeElement, "Release lost the focus while its release is out").toBe(button);
    expect(button, "Release does not refuse a press while its release is out").toHaveAttribute(
      "aria-disabled",
      "true"
    );
    expect(button, "Release does not read busy while its release is out").toHaveAttribute(
      "aria-busy",
      "true"
    );
    await view.user.keyboard("{Enter}");
    expect(
      release,
      "a press of Release while its release is out sent another"
    ).toHaveBeenCalledTimes(1);

    await act(async () => released.resolve({ ...base, claim: null }));
    expect(await screen.findByText(CONTROL_LABELS.none)).toBeDefined();
  } finally {
    stopBlurring();
    view.unmount();
    release.mockRestore();
    agents.mockRestore();
    subscribers.mockRestore();
  }
});

test("the failed release's Retry keeps the focus while the release is out and fails again, and hands it to None once the release lands", async () => {
  const subscribers = spyOn(api, "getIssueSubscribers").mockResolvedValue({ rows: [] });
  const agents = spyOn(api, "listAgentStates").mockImplementation(
    statesOf([runningAgent({ session_id: "session-one", title: "Implementer" })])
  );
  const release = spyOn(api, "releaseIssueClaim").mockRejectedValueOnce(new Error("network error"));
  const view = claimRow({ ...base, claim });
  const stopBlurring = emulateChromiumFocusFixup();
  const retryOfRelease = () => screen.queryByRole("button", { name: CONTROL_LABELS.retry });
  const releaseControl = () => screen.getByRole("button", { name: "Release the claim on CORE-1" });
  try {
    await view.user.click(
      await screen.findByRole("button", { name: "Release the claim on CORE-1" })
    );
    const failed = await screen.findByRole("alert");
    const retry = retryOfRelease();
    if (retry === null) throw new Error("the failed release offers no Retry");

    const retried = Promise.withResolvers<Issue>();
    release.mockImplementationOnce(() => retried.promise);
    act(() => retry.focus());
    await view.user.keyboard("{Enter}");
    await waitFor(() => expect(release).toHaveBeenCalledTimes(2));
    await waitFor(() => expect(releaseControl()).toHaveTextContent(ANSWER_LINES.saving_release));
    expect(
      retryOfRelease(),
      "the line and its Retry went while the release they sent again is out"
    ).toBe(retry);
    expect(
      document.activeElement,
      "Retry lost the focus while the release it sent again is out"
    ).toBe(retry);
    expect(
      retry,
      "Retry does not refuse a press while the release it sent again is out"
    ).toHaveAttribute("aria-disabled", "true");
    expect(retry, "Retry does not say why it takes no press").toHaveAccessibleDescription(
      ANSWER_LINES.saving_release
    );
    await view.user.keyboard("{Enter}");
    expect(release, "a press of Retry while its release is out sent another").toHaveBeenCalledTimes(
      2
    );

    await act(async () => retried.reject(new Error("network error again")));
    await waitFor(() => expect(releaseControl()).toHaveTextContent(CONTROL_LABELS.release_claim));
    const failedAgain = screen.getByRole("alert");
    expect(failedAgain).toHaveTextContent(RELEASE_FAILED);
    expect(
      failedAgain,
      "the second failure was not drawn afresh, so a screen reader would not say it"
    ).not.toBe(failed);
    expect(retryOfRelease(), "the line came back with another Retry").toBe(retry);
    expect(document.activeElement, "Retry lost the focus when the release failed again").toBe(
      retry
    );
    expect(retry, "Retry still refuses a press after the release failed again").not.toHaveAttribute(
      "aria-disabled",
      "true"
    );

    const landed = Promise.withResolvers<Issue>();
    release.mockImplementationOnce(() => landed.promise);
    await view.user.keyboard("{Enter}");
    await waitFor(() => expect(release).toHaveBeenCalledTimes(3));
    await act(async () => landed.resolve({ ...base, claim: null }));
    const none = await screen.findByText(CONTROL_LABELS.none);
    expect(
      document.activeElement,
      "the release landed, and the focus fell to the page rather than to the row's None"
    ).toBe(none);
  } finally {
    stopBlurring();
    view.unmount();
    release.mockRestore();
    agents.mockRestore();
    subscribers.mockRestore();
  }
});

test("a release that lands with no answer hands Retry's focus to Release, and Release's to None once the claim is read gone", async () => {
  const subscribers = spyOn(api, "getIssueSubscribers").mockResolvedValue({ rows: [] });
  const agents = spyOn(api, "listAgentStates").mockImplementation(
    statesOf([runningAgent({ session_id: "session-one", title: "Implementer" })])
  );
  const release = spyOn(api, "releaseIssueClaim").mockRejectedValueOnce(new Error("network error"));
  const view = claimRow({ ...base, claim });
  const stopBlurring = emulateChromiumFocusFixup();
  try {
    const control = await screen.findByRole("button", { name: "Release the claim on CORE-1" });
    await view.user.click(control);
    await screen.findByRole("alert");
    const retry = screen.getByRole("button", { name: CONTROL_LABELS.retry });

    release.mockRejectedValueOnce(
      new ApiError(409, { code: "KEY_COMMITTED", error: "already made" })
    );
    act(() => retry.focus());
    await view.user.keyboard("{Enter}");
    await waitFor(() =>
      expect(
        screen.queryByRole("alert"),
        "the line is still drawn after the release landed"
      ).toBeNull()
    );
    expect(
      document.activeElement,
      "the release landed with no answer, and the focus fell to the page rather than to Release"
    ).toBe(control);

    view.drawClaim(null);
    const none = await screen.findByText(CONTROL_LABELS.none);
    expect(
      document.activeElement,
      "the claim was read gone, and the focus fell to the page rather than to the row's None"
    ).toBe(none);
  } finally {
    stopBlurring();
    view.unmount();
    release.mockRestore();
    agents.mockRestore();
    subscribers.mockRestore();
  }
});

function twoSessionClaimRow(): {
  release: Mock<typeof api.releaseIssueClaim>;
  restore: () => void;
  view: ClaimRowView;
} {
  const subscribers = spyOn(api, "getIssueSubscribers").mockResolvedValue({ rows: [] });
  const agents = spyOn(api, "listAgentStates").mockImplementation(
    statesOf([
      runningAgent({ session_id: "session-one", title: "Implementer" }),
      runningAgent({ session_id: "session-two", title: "Reviewer" }),
    ])
  );
  const release = spyOn(api, "releaseIssueClaim").mockRejectedValueOnce(new Error("network error"));
  const view = claimRow({ ...base, claim });
  return {
    release,
    restore: () => {
      view.unmount();
      release.mockRestore();
      agents.mockRestore();
      subscribers.mockRestore();
    },
    view,
  };
}

test("a failed release is forgotten once its claim is gone, so a new claim reads no failure and offers no Retry", async () => {
  const { release, restore, view } = twoSessionClaimRow();
  try {
    await view.user.click(
      await screen.findByRole("button", { name: "Release the claim on CORE-1" })
    );
    await screen.findByRole("alert");

    view.drawClaim(null);
    await screen.findByText(CONTROL_LABELS.none);
    view.drawClaim(reviewerClaim);
    const releaseNew = await screen.findByRole("button", { name: "Release the claim on CORE-1" });
    expect(
      screen.queryByRole("alert"),
      "the new claim reads the failure of the release of the claim before it"
    ).toBeNull();
    expect(
      screen.queryByRole("button", { name: CONTROL_LABELS.retry }),
      "the new claim offers a Retry that would release it"
    ).toBeNull();

    const out = Promise.withResolvers<Issue>();
    release.mockImplementationOnce(() => out.promise);
    await view.user.click(releaseNew);
    await waitFor(() => expect(releaseNew).toHaveTextContent(ANSWER_LINES.saving_release));
    expect(
      screen.queryByRole("alert"),
      "a Release of the new claim drew the old failure while it is out"
    ).toBeNull();
    await act(async () => out.resolve({ ...base, claim: null }));
    expect(await screen.findByText(CONTROL_LABELS.none)).toBeDefined();
  } finally {
    restore();
  }
});

test("a failed release whose Retry is out draws no failure beside a new claim", async () => {
  const { release, restore, view } = twoSessionClaimRow();
  try {
    await view.user.click(
      await screen.findByRole("button", { name: "Release the claim on CORE-1" })
    );
    await screen.findByRole("alert");
    const retried = Promise.withResolvers<Issue>();
    release.mockImplementationOnce(() => retried.promise);
    await view.user.click(screen.getByRole("button", { name: CONTROL_LABELS.retry }));
    await waitFor(() => expect(release).toHaveBeenCalledTimes(2));

    view.drawClaim(null);
    await screen.findByText(CONTROL_LABELS.none);
    view.drawClaim(reviewerClaim);
    const releaseNew = await screen.findByRole("button", { name: "Release the claim on CORE-1" });
    expect(
      screen.queryByRole("alert"),
      "the new claim reads the failure of the release of the claim before it while its Retry is out"
    ).toBeNull();
    expect(
      screen.queryByRole("button", { name: CONTROL_LABELS.retry }),
      "the new claim offers a Retry that would release it"
    ).toBeNull();

    await act(async () => retried.reject(new Error("network error again")));
    await waitFor(() => expect(releaseNew).toHaveTextContent(CONTROL_LABELS.release_claim));
    expect(
      screen.queryByRole("alert"),
      "the failure of the Retry of the claim before it is said beside the new claim"
    ).toBeNull();
  } finally {
    restore();
  }
});

test("a release that fails on a claim drawn after the row was says so beside it", async () => {
  const { restore, view } = twoSessionClaimRow();
  try {
    await screen.findByRole("button", { name: "Release the claim on CORE-1" });
    view.drawClaim(reviewerClaim);
    await waitFor(() => expect(screen.getByTestId("issue-claim")).toHaveTextContent("Reviewer"));
    await view.user.click(screen.getByRole("button", { name: "Release the claim on CORE-1" }));
    await waitFor(() =>
      expect(
        screen.queryByRole("alert"),
        "a failed release of the claim drawn after the row was says nothing"
      ).not.toBeNull()
    );
    expect(screen.getByRole("alert")).toHaveTextContent(RELEASE_FAILED);
    expect(screen.getByRole("button", { name: CONTROL_LABELS.retry })).toBeDefined();
  } finally {
    restore();
  }
});

test("a claim made elsewhere while the focus is on the row's None leaves the focus on the page's body", async () => {
  const { release, restore, view } = twoSessionClaimRow();
  const stopBlurring = emulateChromiumFocusFixup();
  try {
    release.mockReset();
    release.mockResolvedValueOnce({ ...base, claim: null });
    const control = await screen.findByRole("button", { name: "Release the claim on CORE-1" });
    act(() => control.focus());
    await view.user.keyboard("{Enter}");
    const none = await screen.findByText(CONTROL_LABELS.none);
    await waitFor(() =>
      expect(document.activeElement, "the release landed, and the focus is not on None").toBe(none)
    );

    view.drawClaim(reviewerClaim);
    const releaseNew = await screen.findByRole("button", { name: "Release the claim on CORE-1" });
    await settleFocus();
    expect(
      document.activeElement,
      "another session claimed the issue while the focus was on the row's None, and the focus did not stay on the page's body"
    ).toBe(document.body);
    expect(releaseNew, "the new claim's Release took the focus").not.toHaveFocus();
  } finally {
    stopBlurring();
    restore();
  }
});

test("a release made elsewhere while the focus is on Release leaves the focus on the page's body", async () => {
  const { restore, view } = twoSessionClaimRow();
  const stopBlurring = emulateChromiumFocusFixup();
  try {
    const control = await screen.findByRole("button", { name: "Release the claim on CORE-1" });
    act(() => control.focus());

    view.drawClaim(null);
    const none = await screen.findByText(CONTROL_LABELS.none);
    await settleFocus();
    expect(
      document.activeElement,
      "another session released the claim while the focus was on Release, and the focus did not stay on the page's body"
    ).toBe(document.body);
    expect(none, "the row's None took the focus").not.toHaveFocus();
  } finally {
    stopBlurring();
    restore();
  }
});

test("a release of the reader's that failed hands nothing on once the claim is released elsewhere", async () => {
  const { restore, view } = twoSessionClaimRow();
  const stopBlurring = emulateChromiumFocusFixup();
  try {
    const control = await screen.findByRole("button", { name: "Release the claim on CORE-1" });
    act(() => control.focus());
    await view.user.keyboard("{Enter}");
    await screen.findByRole("alert");
    await waitFor(() => expect(control).toHaveTextContent(CONTROL_LABELS.release_claim));
    expect(document.activeElement, "Release lost the focus as its release failed").toBe(control);

    view.drawClaim(null);
    const none = await screen.findByText(CONTROL_LABELS.none);
    await settleFocus();
    expect(
      document.activeElement,
      "another session released the claim after the reader's release failed, and the focus did not stay on the page's body"
    ).toBe(document.body);
    expect(none, "the row's None took the focus").not.toHaveFocus();
  } finally {
    stopBlurring();
    restore();
  }
});

test("a release whose claim went without the focus answers no later release made elsewhere", async () => {
  const { release, restore, view } = twoSessionClaimRow();
  const stopBlurring = emulateChromiumFocusFixup();
  try {
    const out = Promise.withResolvers<Issue>();
    release.mockReset();
    release.mockImplementationOnce(() => out.promise);
    const control = await screen.findByRole("button", { name: "Release the claim on CORE-1" });
    await view.user.click(control);
    await waitFor(() => expect(control).toHaveTextContent(ANSWER_LINES.saving_release));
    act(() => control.blur());
    await act(async () => out.resolve({ ...base, claim: null }));
    await screen.findByText(CONTROL_LABELS.none);

    view.drawClaim(claim);
    const again = await screen.findByRole("button", { name: "Release the claim on CORE-1" });
    act(() => again.focus());
    view.drawClaim(null);
    const none = await screen.findByText(CONTROL_LABELS.none);
    await settleFocus();
    expect(
      document.activeElement,
      "another session released the claim drawn again, and the focus did not stay on the page's body"
    ).toBe(document.body);
    expect(none, "the row's None took the focus").not.toHaveFocus();
  } finally {
    stopBlurring();
    restore();
  }
});

test("the failed release's Retry, the claim taken again elsewhere while its release is out, hands nothing on then or once it lands", async () => {
  const { release, restore, view } = twoSessionClaimRow();
  const stopBlurring = emulateChromiumFocusFixup();
  try {
    await view.user.click(
      await screen.findByRole("button", { name: "Release the claim on CORE-1" })
    );
    await screen.findByRole("alert");
    const retry = screen.getByRole("button", { name: CONTROL_LABELS.retry });
    const out = Promise.withResolvers<Issue>();
    release.mockImplementationOnce(() => out.promise);
    act(() => retry.focus());
    await view.user.keyboard("{Enter}");
    await waitFor(() => expect(release).toHaveBeenCalledTimes(2));

    view.drawClaim(reviewerClaim);
    await waitFor(() =>
      expect(retry.isConnected, "Retry is still drawn beside the new claim").toBe(false)
    );
    const releaseNew = screen.getByRole("button", { name: "Release the claim on CORE-1" });
    await settleFocus();
    expect(
      document.activeElement,
      "another session claimed the issue again while the focus was on Retry, and the focus did not stay on the page's body"
    ).toBe(document.body);
    expect(releaseNew, "the new claim's Release took the focus").not.toHaveFocus();

    act(() => releaseNew.focus());
    await act(async () => out.resolve({ ...base, claim: null }));
    const none = await screen.findByText(CONTROL_LABELS.none);
    await settleFocus();
    expect(
      document.activeElement,
      "the Retry's release took the new claim away, and the focus did not stay on the page's body"
    ).toBe(document.body);
    expect(none, "the row's None took the focus").not.toHaveFocus();
  } finally {
    stopBlurring();
    restore();
  }
});

test("a release whose claim was taken again elsewhere before it landed moves no focus once it lands", async () => {
  const { release, restore, view } = twoSessionClaimRow();
  const stopBlurring = emulateChromiumFocusFixup();
  try {
    const out = Promise.withResolvers<Issue>();
    release.mockReset();
    release.mockImplementationOnce(() => out.promise);
    const control = await screen.findByRole("button", { name: "Release the claim on CORE-1" });
    act(() => control.focus());
    await view.user.keyboard("{Enter}");
    await waitFor(() => expect(control).toHaveTextContent(ANSWER_LINES.saving_release));

    view.drawClaim(reviewerClaim);
    await waitFor(() => expect(screen.getByTestId("issue-claim")).toHaveTextContent("Reviewer"));
    expect(document.activeElement, "Release lost the focus as the new claim was drawn").toBe(
      control
    );

    await act(async () => out.resolve({ ...base, claim: null }));
    const none = await screen.findByText(CONTROL_LABELS.none);
    await settleFocus();
    expect(
      document.activeElement,
      "the reader's release took away the claim made after they pressed it, and the focus did not stay on the page's body"
    ).toBe(document.body);
    expect(none, "the row's None took the focus").not.toHaveFocus();
  } finally {
    stopBlurring();
    restore();
  }
});

test("a claim read gone while the reader's release is out hands Release's focus to the row's None", async () => {
  const { release, restore, view } = twoSessionClaimRow();
  const stopBlurring = emulateChromiumFocusFixup();
  try {
    release.mockReset();
    release.mockImplementationOnce(() => new Promise(() => undefined));
    const control = await screen.findByRole("button", { name: "Release the claim on CORE-1" });
    act(() => control.focus());
    await view.user.keyboard("{Enter}");
    await waitFor(() => expect(control).toHaveTextContent(ANSWER_LINES.saving_release));

    view.drawClaim(null);
    const none = await screen.findByText(CONTROL_LABELS.none);
    await waitFor(() =>
      expect(
        document.activeElement,
        "the claim was read gone while the reader's release was out, and the focus did not go to the row's None"
      ).toBe(none)
    );
  } finally {
    stopBlurring();
    restore();
  }
});

test("the claim shows the holder's live title, not the one stamped on the claim", async () => {
  const subscribers = spyOn(api, "getIssueSubscribers").mockResolvedValue({ rows: [] });
  const agents = spyOn(api, "listAgentStates").mockImplementation(
    statesOf([runningAgent({ session_id: "session-one", title: "Live registry title" })])
  );
  const view = claimRow({ ...base, claim });
  try {
    expect(await screen.findByText("Live registry title")).toBeDefined();
    expect(screen.queryByText("Implementer")).not.toBeInTheDocument();
  } finally {
    view.unmount();
    agents.mockRestore();
    subscribers.mockRestore();
  }
});

test("an unclaimed issue reads None and offers nothing to release", async () => {
  const subscribers = spyOn(api, "getIssueSubscribers").mockResolvedValue({ rows: [] });
  const agents = spyOn(api, "listAgentStates").mockImplementation(statesOf([]));
  const view = claimRow(base);
  try {
    expect(await screen.findByText(CONTROL_LABELS.none)).toBeDefined();
    expect(screen.queryByTitle(/Claimed by/)).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /Release the claim/ })).not.toBeInTheDocument();
  } finally {
    view.unmount();
    agents.mockRestore();
    subscribers.mockRestore();
  }
});

test("a holder that missed its heartbeats reads as unresponsive since its last heartbeat, not gone, and names when the claim comes free", async () => {
  const subscribers = spyOn(api, "getIssueSubscribers").mockResolvedValue({ rows: [] });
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
  const view = claimRow({ ...base, claim });
  try {
    const stalled = await screen.findByTestId("issue-claim-unresponsive");
    expect(screen.queryByTestId("issue-claim-lapsed")).not.toBeInTheDocument();
    expect(screen.queryByText("not running")).not.toBeInTheDocument();
    expect(stalled).toHaveTextContent(
      `${CONTROL_LABELS.unresponsive} ${CONTROL_LABELS.unresponsive_since}`
    );
    expect(
      within(stalled)
        .getByTestId("issue-claim-unresponsive-since")
        .querySelector("time")
        ?.getAttribute("datetime")
    ).toBe(new Date(lastSeen).toISOString());
    const takeableAt = lastSeen + ISSUE_CLAIM_UNRESPONSIVE_GRACE_MS;
    const free = within(stalled).getByTestId("issue-claim-takeable");
    expect(free.textContent).toBe(
      `, ${CONTROL_LABELS.takeable} ${new Date(takeableAt).toLocaleString(undefined, {
        dateStyle: "short",
        timeStyle: "short",
      })}`
    );
    expect(free.querySelector("time")?.getAttribute("datetime")).toBe(
      new Date(takeableAt).toISOString()
    );
    const chip = screen.getByTestId("issue-claim");
    expect(
      chip.querySelector('[data-agent-name="session-one"]')?.getAttribute("data-agent-state")
    ).toBe("unresponsive");
    expect(
      within(chip).getByRole("img", {
        name: /^Unresponsive · .*missed its heartbeats without ending/u,
      })
    ).toBeDefined();
    expect(chip.getAttribute("title"), "the chip in Details carries a tooltip").toBeNull();
  } finally {
    view.unmount();
    agents.mockRestore();
    subscribers.mockRestore();
  }
});

test("a holder confirmed gone by the issue read has a takeable claim", async () => {
  const subscribers = spyOn(api, "getIssueSubscribers").mockResolvedValue({ rows: [] });
  const agents = spyOn(api, "listAgentStates").mockImplementation(
    statesOf([runningAgent({ session_id: "session-two", title: "Someone else" })])
  );
  const view = claimRow({ ...base, claim }, { holder_state: "gone" }, { tooltips: true });
  try {
    expect(await screen.findByText("not running")).toBeInTheDocument();
    expect(screen.getByTitle(/no longer running, so anyone may claim it/)).toBeInTheDocument();
    const chip = screen.getByTestId("issue-claim");
    expect(
      chip.querySelector('[data-agent-name="session-one"]')?.getAttribute("data-agent-state")
    ).toBe("not-running");
    expect(within(chip).getByRole("img", { name: "Not running" })).toBeInTheDocument();
  } finally {
    view.unmount();
    agents.mockRestore();
    subscribers.mockRestore();
  }
});

test("an unresponsive holder past its takeable moment reads takeable now, still unresponsive and never not running", async () => {
  const subscribers = spyOn(api, "getIssueSubscribers").mockResolvedValue({ rows: [] });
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
  const view = claimRow({ ...base, claim });
  try {
    const stalled = await screen.findByTestId("issue-claim-unresponsive");
    expect(stalled).toHaveTextContent("unresponsive since");
    expect(within(stalled).getByTestId("issue-claim-takeable").textContent).toBe(
      `, ${CONTROL_LABELS.takeable_now}`
    );
    expect(screen.queryByTestId("issue-claim-lapsed")).not.toBeInTheDocument();
    expect(screen.queryByText("not running")).not.toBeInTheDocument();
    const chip = screen.getByTestId("issue-claim");
    expect(chip.getAttribute("title")).toBeNull();
    expect(
      chip.querySelector('[data-agent-name="session-one"]')?.getAttribute("data-agent-state")
    ).toBe("unresponsive");
  } finally {
    view.unmount();
    agents.mockRestore();
    subscribers.mockRestore();
  }
});

test("the moment the issue comes free is drawn as a date and a time, so the chip reads as a sentence", async () => {
  const subscribers = spyOn(api, "getIssueSubscribers").mockResolvedValue({ rows: [] });
  const lastSeen = Date.now() - ISSUE_CLAIM_UNRESPONSIVE_GRACE_MS + 30_000;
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
  const view = claimRow({ ...base, claim });
  try {
    const stalled = await screen.findByTestId("issue-claim-unresponsive");
    const free = within(stalled).getByTestId("issue-claim-takeable");
    const takeableAt = lastSeen + ISSUE_CLAIM_UNRESPONSIVE_GRACE_MS;
    expect(free.textContent).toBe(
      `, ${CONTROL_LABELS.takeable} ${new Date(takeableAt).toLocaleString(undefined, {
        dateStyle: "short",
        timeStyle: "short",
      })}`
    );
    expect(free.querySelector("time")?.getAttribute("datetime")).toBe(
      new Date(takeableAt).toISOString()
    );
  } finally {
    view.unmount();
    agents.mockRestore();
    subscribers.mockRestore();
  }
});

test("the issue read's own holder_state outranks an agent list that does not name the holder", async () => {
  const subscribers = spyOn(api, "getIssueSubscribers").mockResolvedValue({ rows: [] });
  const agents = spyOn(api, "listAgentStates").mockImplementation(statesOf([]));
  const lastSeen = new Date(Date.now() - 6 * 60_000).toISOString();
  const takeableAt = new Date(Date.now() + 14 * 60_000).toISOString();
  const liveness: ClaimHolderLiveness = {
    holder_state: "unresponsive",
    last_seen: lastSeen,
    takeable_at: takeableAt,
  };
  const view = claimRow({ ...base, claim }, liveness);
  try {
    const stalled = await screen.findByTestId("issue-claim-unresponsive");
    expect(screen.queryByTestId("issue-claim-lapsed")).not.toBeInTheDocument();
    expect(
      within(stalled)
        .getByTestId("issue-claim-unresponsive-since")
        .querySelector("time")
        ?.getAttribute("datetime")
    ).toBe(lastSeen);
    const free = within(stalled).getByTestId("issue-claim-takeable");
    expect(free.querySelector("time")?.getAttribute("datetime")).toBe(takeableAt);
    expect(free.textContent).toBe(
      `, ${CONTROL_LABELS.takeable} ${new Date(takeableAt).toLocaleString(undefined, {
        dateStyle: "short",
        timeStyle: "short",
      })}`
    );
    expect(
      screen.getByTestId("issue-claim").getAttribute("title"),
      "the chip in Details carries a tooltip"
    ).toBeNull();
  } finally {
    view.unmount();
    agents.mockRestore();
    subscribers.mockRestore();
  }
});

test("a claim whose registry could not be read says the running state is unknown", async () => {
  const subscribers = spyOn(api, "getIssueSubscribers").mockResolvedValue({ rows: [] });
  const agents = spyOn(api, "listAgentStates").mockRejectedValue(new Error("Envoy unavailable"));
  const view = claimRow({ ...base, claim });
  try {
    const unjudged = await screen.findByTestId("issue-claim-unchecked");
    expect(unjudged.textContent).toBe("running state unknown");
    expect(screen.queryByTestId("issue-claim-lapsed")).toBeNull();
    expect(screen.queryByText("not running")).toBeNull();
    expect(screen.getByTestId("issue-claim").getAttribute("title")).toBeNull();
  } finally {
    view.unmount();
    agents.mockRestore();
    subscribers.mockRestore();
  }
});

test("a host that raises a tooltip keeps the unread registry in the title and draws no word", async () => {
  const subscribers = spyOn(api, "getIssueSubscribers").mockResolvedValue({ rows: [] });
  const agents = spyOn(api, "listAgentStates").mockRejectedValue(new Error("Envoy unavailable"));
  const view = claimRow({ ...base, claim }, {}, { tooltips: true });
  try {
    await waitFor(() =>
      expect(screen.getByTestId("issue-claim").getAttribute("title")).toContain(
        "Couldn't check whether that session is still running"
      )
    );
    expect(screen.queryByTestId("issue-claim-unchecked")).toBeNull();
  } finally {
    view.unmount();
    agents.mockRestore();
    subscribers.mockRestore();
  }
});
