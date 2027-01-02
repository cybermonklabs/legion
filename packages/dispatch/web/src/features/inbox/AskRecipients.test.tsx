import { expect, jest, spyOn, test } from "bun:test";
import type { Agent, AskFollower, AskRead } from "@legion/contracts";
import { onlineManager, QueryClient, QueryClientProvider, useQuery } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";
import { type HeldNotifications, holdNotifications } from "../../__tests__/commits";
import { onFakeClock, realClock, tick } from "../../__tests__/fake-clock";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { focusedName, heldNotDisabled } from "../../__tests__/held-press";
import { statesOf } from "../../__tests__/registry-states";
import { capitalClasses } from "../../__tests__/sentence-case";
import { userOnFakeClock } from "../../__tests__/user";
import {
  AGENT_LIST_REFILLING,
  ApiError,
  api,
  askFollowerRequest,
  NetworkError,
  REQUEST_DEADLINE_MS,
  type SubscriberList,
  unsubscribeIssueRequest,
  type WriteBounds,
} from "../../api/client";
import { DispatchQueryClient } from "../../api/query-client";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import { SEND_DEADLINE_MS, SendStoppedError } from "../writes/keyed-write";
import {
  AskReaches,
  AskRecipients,
  type AskRecipientsProps,
  reachLabel,
  reachRows,
} from "./AskRecipients";
import { followers, renderRecipients, subscriber } from "./ask-recipients-fixture";
import { issueAsk } from "./inbox-fixture";

const MAY_BE_MISSING =
  "An agent may be missing from this list: Envoy could not read what every agent follows.";

function agent(sessionId: string, title: string): Agent {
  return {
    capabilities: [],
    dir: "/w",
    host: "m",
    last_activity: null,
    last_seen: Date.now(),
    machine_id: "m",
    open_asks: 0,
    roles: [],
    session_id: sessionId,
    state: "live",
    title,
  };
}

test("AskRecipients names the count in its heading and lists every session at once, with no fold", async () => {
  const listAgentStates = spyOn(api, "listAgentStates").mockImplementation(statesOf([]));
  const getIssueSubscribers = spyOn(api, "getIssueSubscribers").mockResolvedValue({ rows: [] });
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  queryClient.setQueryData(["whoami"], { kind: "user", login: "alice" });
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        <AskRecipients
          askId="ask-1"
          claimant={null}
          followers={followers}
          owner={{ artifact_id: null, issue_key: "CORE-1" }}
          removeFollower={async () => {}}
          route={null}
          routeHolder={null}
          routeStatus={null}
          routeStatusReason={null}
        />
      </QueryClientProvider>
    </MemoryRouter>
  );

  try {
    expect(await screen.findByRole("heading", { name: "Reaches 2" })).toBeTruthy();
    expect(screen.queryByRole("button", { name: /^Reaches/ })).not.toBeInTheDocument();
    expect(screen.getByRole("list", { name: "Followers" })).toBeTruthy();
  } finally {
    view.unmount();
    listAgentStates.mockRestore();
    getIssueSubscribers.mockRestore();
  }
});

test("AskRecipients names followers by registry title, else by shortened id, with the registry's running state and a live link", async () => {
  const page = await renderRecipients({ agents: [agent("0123456789abcdef", "Planner")] });

  try {
    const section = screen.getByRole("region", { name: "Recipients" });
    expect(within(section).getByRole("heading", { name: /^Reaches/ }).textContent).toBe(
      "Reaches 2"
    );
    const planner = await within(section).findByText("Planner");
    expect(planner.closest("[title]")?.getAttribute("title")).toBe("0123456789abcdef");
    const items = within(section).getAllByRole("listitem");
    const running = items[0]?.querySelector('[data-agent-name="0123456789abcdef"]');
    const stopped = items[1]?.querySelector('[data-agent-name="fedcba9876543210"]');
    if (!(running instanceof HTMLElement) || !(stopped instanceof HTMLElement)) {
      throw new Error("a follower is not drawn by AgentName");
    }
    await waitFor(() => expect(running.dataset.agentState).toBe("running"));
    expect(within(running).getByRole("img", { name: "Running" })).toBeTruthy();
    expect(within(running).getByRole("link", { name: "Planner" })).toHaveAttribute(
      "href",
      "/agents/0123456789abcdef/live"
    );
    expect(stopped.dataset.agentState).toBe("not-running");
    expect(within(stopped).getByRole("img", { name: "Not running" })).toBeTruthy();
    expect(within(stopped).getByRole("link", { name: "session:fedcba98…" })).toBeTruthy();
  } finally {
    page.unmount();
  }
});

test("AskRecipients' heading shows its words as written, not in capitals", async () => {
  const page = await renderRecipients({});
  try {
    const heading = within(screen.getByRole("region", { name: "Recipients" })).getByRole(
      "heading",
      { name: /^(?:Reaches \d|Recipients)/ }
    );
    expect(capitalClasses(heading)).toEqual([]);
  } finally {
    page.unmount();
  }
});

test("AskRecipients unfollows only after the human confirms, then refreshes the ask thread", async () => {
  const removed: string[][] = [];
  const page = await renderRecipients({
    removeFollower: async (askId, sessionId) => {
      removed.push([askId, sessionId]);
    },
  });
  const invalidated: unknown[] = [];
  const original = page.queryClient.invalidateQueries.bind(page.queryClient);
  page.queryClient.invalidateQueries = (filters, ...rest) => {
    invalidated.push(filters?.queryKey);
    return original(filters, ...rest);
  };

  const { user } = page;
  try {
    const section = screen.getByRole("region", { name: "Recipients" });
    const buttons = within(section).getAllByRole("button", { name: "Unfollow" });
    await user.click(buttons[1] as HTMLElement);
    const dialog = screen.getByRole("dialog", { name: "Unfollow" });
    expect(dialog).toHaveTextContent("Unfollow session:fedcba98… from this ask?");

    await user.click(within(dialog).getByRole("button", { name: "Cancel" }));
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    expect(removed).toEqual([]);

    await user.click(buttons[1] as HTMLElement);
    await user.click(
      within(screen.getByRole("dialog", { name: "Unfollow" })).getByRole("button", {
        name: "Confirm",
      })
    );
    await waitFor(() => expect(removed).toEqual([["ask-1", "fedcba9876543210"]]));
    await waitFor(() => expect(invalidated).toContainEqual(["ask-thread", "ask-1"]));
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  } finally {
    page.unmount();
  }
});

test("AskRecipients shows a retryable error when unfollowing fails", async () => {
  let attempts = 0;
  const page = await renderRecipients({
    removeFollower: async () => {
      attempts += 1;
      if (attempts === 1) {
        throw new Error("boom");
      }
    },
  });

  const { user } = page;
  try {
    const section = screen.getByRole("region", { name: "Recipients" });
    await user.click(
      within(section).getAllByRole("button", { name: "Unfollow" })[0] as HTMLElement
    );
    await user.click(within(screen.getByRole("dialog")).getByRole("button", { name: "Confirm" }));
    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("Could not unfollow.");

    await user.click(within(alert).getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(attempts).toBe(2));
    await waitFor(() => expect(screen.queryByRole("alert")).not.toBeInTheDocument());
  } finally {
    page.unmount();
  }
});

test("AskRecipients adds the issue's subscribers once each, removes one through the issue route, and leaves a wide topic alone", async () => {
  const unsubscribed: string[][] = [];
  const unsubscribeIssueSession = spyOn(api, "unsubscribeIssueSession").mockImplementation(
    async (key, sessionId) => {
      unsubscribed.push([key, sessionId]);
    }
  );
  const removed: string[][] = [];
  const page = await renderRecipients({
    props: { followers: [followers[0] as AskFollower] },
    removeFollower: async (askId, sessionId) => {
      removed.push([askId, sessionId]);
    },
    subscribers: [
      subscriber("0123456789abcdef", "Planner"),
      subscriber("b0b0b0b0b0b0b0b0", "Platform PO"),
      subscriber("c0c0c0c0c0c0c0c0", "Everything", {
        removable: false,
        topics: ["notifications.dispatch.>"],
        via: "notifications.dispatch.>",
      }),
    ],
  });
  const invalidated: unknown[] = [];
  const original = page.queryClient.invalidateQueries.bind(page.queryClient);
  page.queryClient.invalidateQueries = (filters, ...rest) => {
    invalidated.push(filters?.queryKey);
    return original(filters, ...rest);
  };

  try {
    const section = screen.getByRole("region", { name: "Recipients" });
    await waitFor(() =>
      expect(within(section).getByRole("heading", { name: /^Reaches/ }).textContent).toBe(
        "Reaches 3"
      )
    );
    expect(page.getIssueSubscribers).toHaveBeenCalledWith("CORE-1");
    expect(page.getArtifactSubscribers).not.toHaveBeenCalled();
    expect(section.querySelectorAll('[data-agent-name="0123456789abcdef"]')).toHaveLength(1);

    const viaIssue = within(section).getByRole("list", { name: "Via issue subscription" });
    const rows = within(viaIssue).getAllByRole("listitem");
    expect(rows).toHaveLength(2);
    const po = rows[0] as HTMLElement;
    const wide = rows[1] as HTMLElement;
    expect(within(po).getByText("Platform PO").closest("[title]")?.getAttribute("title")).toBe(
      "b0b0b0b0b0b0b0b0"
    );
    expect(within(wide).getByText("via notifications.dispatch.>")).toBeTruthy();
    expect(within(wide).queryByRole("button")).not.toBeInTheDocument();

    await page.user.click(within(po).getByRole("button", { name: "Unsubscribe" }));
    const dialog = screen.getByRole("dialog", { name: "Unsubscribe" });
    expect(dialog).toHaveTextContent("Unsubscribe Platform PO from CORE-1?");
    await page.user.click(within(dialog).getByRole("button", { name: "Confirm" }));
    await waitFor(() => expect(unsubscribed).toEqual([["CORE-1", "b0b0b0b0b0b0b0b0"]]));
    expect(removed).toEqual([]);
    await waitFor(() => expect(invalidated).toContainEqual(["subscribers", "CORE-1"]));
  } finally {
    page.unmount();
    unsubscribeIssueSession.mockRestore();
  }
});

test.each([
  ["Unfollow keeps the focus once its confirm closes while the unfollow runs", "Unfollow"],
  [
    "Unsubscribe keeps the focus once its confirm closes while the unsubscription runs",
    "Unsubscribe",
  ],
] as const)("%s", async (_title, action) => {
  const answer = Promise.withResolvers<void>();
  let writes = 0;
  const remove = () => {
    writes += 1;
    return answer.promise;
  };
  const page = await renderRecipients({
    props: { followers: [followers[0] as AskFollower] },
    removeFollower: remove,
    subscribers: [subscriber("b0b0b0b0b0b0b0b0", "Platform PO")],
  });
  const unsubscribe = spyOn(api, "unsubscribeIssueSession").mockImplementation(remove);
  const stopFocusFixup = emulateChromiumFocusFixup();
  try {
    const opener = await screen.findByRole("button", { name: action });
    act(() => opener.focus());
    await page.user.keyboard("{Enter}");
    const dialog = screen.getByRole("dialog", { name: action });
    const confirm = within(dialog).getByRole("button", { name: "Confirm" });
    act(() => confirm.focus());
    await page.user.keyboard("{Enter}");
    await waitFor(() => {
      expect(writes).toBe(1);
      expect(opener.matches(':disabled, [aria-disabled="true"]')).toBe(true);
    });
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    expect(focusedName(opener, action)).toBe(action);
    expect(opener).toHaveAttribute("aria-disabled", "true");

    await page.user.keyboard("{Enter}");
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    await page.user.click(opener);
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    expect(writes).toBe(1);
    expect(opener).toHaveFocus();
  } finally {
    stopFocusFixup();
    await act(async () => answer.resolve());
    page.unmount();
    unsubscribe.mockRestore();
  }
});

const THREAD_KEY = ["ask-thread", "ask-1"];

function renderThread(
  client: QueryClient,
  readFollowers: () => Promise<AskFollower[]>,
  removeFollower: AskRecipientsProps["removeFollower"]
) {
  function Thread() {
    const thread = useQuery({ queryFn: readFollowers, queryKey: THREAD_KEY });
    return (
      <main>
        <AskRecipients
          askId="ask-1"
          claimant={null}
          followers={thread.data ?? []}
          owner={{ artifact_id: null, issue_key: "CORE-1" }}
          removeFollower={removeFollower}
          route={null}
          routeHolder={null}
          routeStatus={null}
          routeStatusReason={null}
        />
      </main>
    );
  }
  return render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <Thread />
      </QueryClientProvider>
    </MemoryRouter>
  );
}

test.each([
  ["Unfollow hands the focus on once its write lands", "Unfollow"],
  ["Unsubscribe hands the focus on once its write lands", "Unsubscribe"],
] as const)("%s", async (_title, action) => {
  const user = userEvent.setup();
  const write = Promise.withResolvers<void>();
  const reread = Promise.withResolvers<[]>();
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(["whoami"], { kind: "user", login: "alice" });
  let removed = false;
  const read = spyOn(api, "getIssueSubscribers").mockImplementation(async () => ({
    rows: action === "Unsubscribe" && removed ? await reread.promise : [subscriber("bob", "Bob")],
  }));
  const remove = async () => {
    await write.promise;
    removed = true;
  };
  const unsubscribe = spyOn(api, "unsubscribeIssueSession").mockImplementation(remove);
  const listAgents = spyOn(api, "listAgents").mockResolvedValue([]);
  const readFollowers = async () => (removed ? reread.promise : followers.slice(0, 1));
  const view = renderThread(client, readFollowers, remove);
  const stopFixup = emulateChromiumFocusFixup();
  let notifications: HeldNotifications | undefined;
  try {
    const opener = await screen.findByRole("button", { name: action });
    act(() => opener.focus());
    await user.keyboard("{Enter}");
    const confirm = within(screen.getByRole("dialog")).getByRole("button", { name: "Confirm" });
    act(() => confirm.focus());
    await user.keyboard("{Enter}");
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    expect(document.activeElement).toBe(opener);
    await waitFor(() => expect(opener).toHaveAttribute("aria-disabled", "true"));
    await act(async () => write.resolve());
    await afterFrameAndTasks();
    expect(document.activeElement).toBe(opener);

    notifications = holdNotifications();
    await act(async () => reread.resolve([]));
    notifications.tell();
    await afterFrameAndTasks();
    expect(opener).not.toBeInTheDocument();
    const stay =
      action === "Unfollow"
        ? screen.getByRole("main")
        : screen.getByRole("button", { name: "Unfollow" });
    expect(document.activeElement).toBe(stay);
  } finally {
    notifications?.tell();
    await act(async () => {
      write.resolve();
      reread.resolve([]);
    });
    view.unmount();
    stopFixup();
    unsubscribe.mockRestore();
    listAgents.mockRestore();
    read.mockRestore();
  }
});

test.each([
  [
    "Unfollow that may have been made hands the focus on once the read its ending starts takes the follower away",
    "Unfollow",
  ],
  [
    "Unsubscribe that may have been made hands the focus on once the read its ending starts takes the subscriber away",
    "Unsubscribe",
  ],
] as const)("%s", async (_title, action) => {
  const user = userEvent.setup();
  const write = Promise.withResolvers<void>();
  const reread = Promise.withResolvers<[]>();
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(["whoami"], { kind: "user", login: "alice" });
  let removed = false;
  const read = spyOn(api, "getIssueSubscribers").mockImplementation(async () => ({
    rows: action === "Unsubscribe" && removed ? await reread.promise : [subscriber("bob", "Bob")],
  }));
  const remove = async () => {
    try {
      await write.promise;
    } finally {
      removed = true;
    }
  };
  const unsubscribe = spyOn(api, "unsubscribeIssueSession").mockImplementation(remove);
  const listAgents = spyOn(api, "listAgents").mockResolvedValue([]);
  const readFollowers = async () =>
    action === "Unfollow" && removed ? reread.promise : followers.slice(0, 1);
  const view = renderThread(client, readFollowers, remove);
  const stopFixup = emulateChromiumFocusFixup();
  try {
    const opener = await screen.findByRole("button", { name: action });
    act(() => opener.focus());
    await user.keyboard("{Enter}");
    const confirm = within(screen.getByRole("dialog")).getByRole("button", { name: "Confirm" });
    act(() => confirm.focus());
    jest.useFakeTimers();
    await userOnFakeClock().keyboard("{Enter}");
    await tick(1_000);
    expect(document.activeElement).toBe(opener);
    await act(async () => write.reject(new SendStoppedError()));
    await tick(2_000);
    await act(async () => reread.resolve([]));
    await tick(2_000);
    await tick(SEND_DEADLINE_MS + REQUEST_DEADLINE_MS, 5_000);
    await act(() =>
      client.invalidateQueries({ queryKey: action === "Unfollow" ? THREAD_KEY : ["subscribers"] })
    );
    await tick(2_000);
    expect(opener).not.toBeInTheDocument();
    const stay =
      action === "Unfollow"
        ? screen.getByRole("main")
        : screen.getByRole("button", { name: "Unfollow" });
    expect(document.activeElement).toBe(stay);
  } finally {
    realClock();
    write.resolve();
    reread.resolve([]);
    view.unmount();
    stopFixup();
    unsubscribe.mockRestore();
    listAgents.mockRestore();
    read.mockRestore();
  }
});

const LATE_READS = [
  { beforeKey: false, ending: "was taken", read: "fails", seconds: 120 },
  { beforeKey: false, ending: "was taken", read: "takes 45 seconds", seconds: 45 },
  {
    beforeKey: false,
    ending: "got no answer and whose repeat was refused",
    read: "fails",
    seconds: 120,
  },
  {
    beforeKey: true,
    ending: "got no answer and whose repeat was refused before its key",
    read: "fails",
    seconds: 120,
  },
] as const;

test.each(
  (["Unfollow", "Unsubscribe"] as const).flatMap((action) =>
    LATE_READS.map((late) => ({ action, ...late }))
  )
)(
  "$action that $ending hands the focus on where the read after it $read, once a read takes the button away",
  async ({ action, beforeKey, ending, read, seconds }) => {
    const late = Promise.withResolvers<void>();
    const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
    client.setQueryData(["whoami"], { kind: "user", login: "alice" });
    let removed = false;
    let answers = true;
    const listed = async <T,>(rows: T[]): Promise<T[]> => {
      if (!removed) return rows;
      if (!answers && read === "fails") throw new NetworkError("/", new TypeError("no network"));
      if (!answers) await late.promise;
      return [];
    };
    const errors =
      ending === "was taken"
        ? []
        : [
            new NetworkError("/", new TypeError("Failed to fetch")),
            new ApiError(
              403,
              { code: "SESSION_SCOPE", error: "refused" },
              undefined,
              undefined,
              beforeKey
            ),
          ];
    const remove = async (id: string, sessionId: string, bounds: WriteBounds) => {
      const request = action === "Unfollow" ? askFollowerRequest : unsubscribeIssueRequest;
      bounds.sent?.(request(id, sessionId));
      removed = true;
      answers = false;
      const error = errors.shift();
      if (error !== undefined) throw error;
    };
    const mocks = [
      spyOn(api, "getIssueSubscribers").mockImplementation(async () => {
        const rows = [subscriber("bob", "Bob")];
        return { rows: action === "Unsubscribe" ? await listed(rows) : rows };
      }),
      spyOn(api, "listAgents").mockResolvedValue([]),
      spyOn(api, "unsubscribeIssueSession").mockImplementation(remove),
    ];
    const view = renderThread(
      client,
      () => {
        const rows = followers.slice(0, 1);
        return action === "Unfollow" ? listed(rows) : Promise.resolve(rows);
      },
      remove
    );
    const stopFixup = emulateChromiumFocusFixup();
    try {
      const opener = await screen.findByRole("button", { name: action });
      jest.useFakeTimers();
      const user = userOnFakeClock();
      act(() => opener.focus());
      await user.keyboard("{Enter}");
      const confirm = within(screen.getByRole("dialog")).getByRole("button", { name: "Confirm" });
      act(() => confirm.focus());
      await user.keyboard("{Enter}");
      await tick(seconds * 1_000, 1_000);
      expect(removed).toBe(true);
      expect(errors).toEqual([]);
      expect(document.activeElement).toBe(opener);

      answers = true;
      await act(async () => late.resolve());
      if (read === "fails") {
        const queryKey = action === "Unfollow" ? THREAD_KEY : ["subscribers"];
        await act(() => client.invalidateQueries({ queryKey }));
      }
      await tick(1_000);
      expect(opener).not.toBeInTheDocument();
      expect(document.activeElement).not.toBe(document.body);
    } finally {
      late.resolve();
      realClock();
      view.unmount();
      stopFixup();
      client.clear();
      for (const mock of mocks) mock.mockRestore();
    }
  }
);

test.each([["Unfollow"], ["Unsubscribe"]] as const)(
  "%s says it is busy once its confirm closes while its write runs",
  async (action) => {
    const answer = Promise.withResolvers<void>();
    let writes = 0;
    const remove = () => {
      writes += 1;
      return answer.promise;
    };
    const page = await renderRecipients({
      props: { followers: [followers[0] as AskFollower] },
      removeFollower: remove,
      subscribers: [subscriber("b0b0b0b0b0b0b0b0", "Platform PO")],
    });
    const unsubscribe = spyOn(api, "unsubscribeIssueSession").mockImplementation(remove);
    try {
      const opener = await screen.findByRole("button", { name: action });
      act(() => opener.focus());
      await page.user.keyboard("{Enter}");
      const dialog = screen.getByRole("dialog", { name: action });
      act(() => within(dialog).getByRole("button", { name: "Confirm" }).focus());
      await page.user.keyboard("{Enter}");
      await waitFor(() => {
        expect(writes).toBe(1);
        expect(opener).toHaveAttribute("aria-disabled", "true");
      });
      const said = [
        opener.textContent,
        opener.getAttribute("aria-label"),
        opener.getAttribute("aria-description"),
      ].join(" ");
      expect(said).toContain("…");
    } finally {
      await act(async () => answer.resolve());
      page.unmount();
      unsubscribe.mockRestore();
    }
  }
);

test("an Unfollow confirmed keeps the focus while its write is out, and a press of it then opens nothing", async () => {
  const out = Promise.withResolvers<void>();
  const removed: string[] = [];
  const page = await renderRecipients({
    removeFollower: (_askId, sessionId) => {
      removed.push(sessionId);
      return out.promise;
    },
  });
  const stopFocusFixup = emulateChromiumFocusFixup();
  try {
    const section = screen.getByRole("region", { name: "Recipients" });
    const unfollow = within(section).getAllByRole("button", {
      name: "Unfollow",
    })[1] as HTMLButtonElement;
    const where = () =>
      document.activeElement === unfollow
        ? "the Unfollow pressed"
        : (document.activeElement?.textContent ?? "nothing");
    act(() => unfollow.focus());
    await page.user.keyboard("{Enter}");
    const dialog = screen.getByRole("dialog", { name: "Unfollow" });
    act(() => within(dialog).getByRole("button", { name: "Confirm" }).focus());
    await page.user.keyboard("{Enter}");
    await waitFor(() => expect(removed).toEqual(["fedcba9876543210"]));
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    await afterFrameAndTasks();
    expect(where()).toBe("the Unfollow pressed");
    expect(heldNotDisabled(unfollow, "Unfollow")).toBe(true);

    await page.user.keyboard("{Enter}");
    await page.user.click(unfollow);
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    expect(removed).toHaveLength(1);
    expect(where()).toBe("the Unfollow pressed");
  } finally {
    stopFocusFixup();
    out.resolve();
    page.unmount();
  }
});

test("an Unfollow held by its write tells a screen reader it is busy, and stops when the write ends", async () => {
  const out = Promise.withResolvers<void>();
  const page = await renderRecipients({ removeFollower: () => out.promise });
  try {
    const section = screen.getByRole("region", { name: "Recipients" });
    const unfollow = () =>
      within(section).getAllByRole("button", { name: /^Unfollow/ })[1] as HTMLButtonElement;
    expect(unfollow().getAttribute("aria-busy")).toBeNull();
    act(() => unfollow().focus());
    await page.user.keyboard("{Enter}");
    const dialog = screen.getByRole("dialog", { name: "Unfollow" });
    act(() => within(dialog).getByRole("button", { name: "Confirm" }).focus());
    await page.user.keyboard("{Enter}");
    await waitFor(() => expect(unfollow().textContent).toBe("Unfollowing…"));
    expect(unfollow().getAttribute("aria-busy")).toBe("true");
    expect(heldNotDisabled(unfollow(), "Unfollow")).toBe(true);

    await act(async () => out.resolve());
    await waitFor(() => expect(unfollow().getAttribute("aria-busy")).toBeNull());
    expect(unfollow().textContent).toBe("Unfollow");
    expect(unfollow().getAttribute("aria-disabled")).toBeNull();
  } finally {
    out.resolve();
    page.unmount();
  }
});

test("an Unsubscribe confirmed keeps the focus through its write and the read after it, until that read takes its chip away", async () => {
  const out = Promise.withResolvers<void>();
  const unsubscribed: string[] = [];
  const unsubscribeIssueSession = spyOn(api, "unsubscribeIssueSession").mockImplementation(
    (_key, sessionId) => {
      unsubscribed.push(sessionId);
      return out.promise;
    }
  );
  const page = await renderRecipients({
    subscribers: [subscriber("b0b0b0b0b0b0b0b0", "Platform PO")],
  });
  const stopFocusFixup = emulateChromiumFocusFixup();
  try {
    const section = screen.getByRole("region", { name: "Recipients" });
    const viaIssue = await within(section).findByRole("list", { name: "Via issue subscription" });
    const unsubscribe = within(viaIssue).getByRole("button", {
      name: "Unsubscribe",
    }) as HTMLButtonElement;
    const where = () => {
      const active = document.activeElement;
      if (active === unsubscribe) return "the Unsubscribe pressed";
      return active?.textContent || (active?.tagName ?? "nothing");
    };
    act(() => unsubscribe.focus());
    await page.user.keyboard("{Enter}");
    const dialog = screen.getByRole("dialog", { name: "Unsubscribe" });
    act(() => within(dialog).getByRole("button", { name: "Confirm" }).focus());
    await page.user.keyboard("{Enter}");
    await waitFor(() => expect(unsubscribed).toEqual(["b0b0b0b0b0b0b0b0"]));
    await afterFrameAndTasks();
    expect(where()).toBe("the Unsubscribe pressed");
    expect(heldNotDisabled(unsubscribe, "Unsubscribe")).toBe(true);
    await page.user.keyboard("{Enter}");
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    expect(unsubscribed).toHaveLength(1);

    const reread = Promise.withResolvers<SubscriberList>();
    page.getIssueSubscribers.mockImplementationOnce(() => reread.promise);
    await act(async () => out.resolve());
    await afterFrameAndTasks();
    expect(where()).toBe("the Unsubscribe pressed");
    await act(async () => reread.resolve({ rows: [] }));
    await waitFor(() =>
      expect(
        within(section).queryByRole("list", { name: "Via issue subscription" })
      ).not.toBeInTheDocument()
    );
  } finally {
    stopFocusFixup();
    out.resolve();
    page.unmount();
    unsubscribeIssueSession.mockRestore();
  }
});

test("offline, an Unsubscribe's hold through the read after its write ends at the request deadline, and the card says why", async () => {
  const out = Promise.withResolvers<void>();
  const unsubscribeIssueSession = spyOn(api, "unsubscribeIssueSession").mockImplementation(
    () => out.promise
  );
  const client = new DispatchQueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  const page = await renderRecipients({
    client,
    subscribers: [subscriber("b0b0b0b0b0b0b0b0", "Platform PO")],
  });
  const online = onlineManager.isOnline();
  try {
    const section = screen.getByRole("region", { name: "Recipients" });
    const viaIssue = await within(section).findByRole("list", { name: "Via issue subscription" });
    const unsubscribe = within(viaIssue).getByRole("button", { name: "Unsubscribe" });
    await page.user.click(unsubscribe);
    const dialog = screen.getByRole("dialog", { name: "Unsubscribe" });
    await page.user.click(within(dialog).getByRole("button", { name: "Confirm" }));
    await waitFor(() => expect(unsubscribeIssueSession).toHaveBeenCalledTimes(1));
    const drawn = () => ({
      said: within(section).queryByText(/^Could not load the recipients\./)?.textContent ?? null,
      unsubscribe: unsubscribe.getAttribute("aria-disabled") === "true" ? "held" : "free",
    });
    await onFakeClock(async () => {
      onlineManager.setOnline(false);
      await act(async () => out.resolve());
      await tick(REQUEST_DEADLINE_MS - 1_000);
      expect(drawn()).toEqual({ said: null, unsubscribe: "held" });

      await tick(2_000);
      expect(drawn()).toEqual({
        said: "Could not load the recipients. Dispatch could not be reached.",
        unsubscribe: "free",
      });
    });
  } finally {
    page.unmount();
    client.clear();
    onlineManager.setOnline(online);
    out.resolve();
    unsubscribeIssueSession.mockRestore();
  }
});

test("AskRecipients draws no Reaches count while the subscriber read is out, and counts at once with none to read", async () => {
  const listAgentStates = spyOn(api, "listAgentStates").mockImplementation(statesOf([]));
  const held = Promise.withResolvers<SubscriberList>();
  const getIssueSubscribers = spyOn(api, "getIssueSubscribers").mockImplementation(
    () => held.promise
  );
  const getArtifactSubscribers = spyOn(api, "getArtifactSubscribers").mockResolvedValue({
    rows: [],
  });
  const draw = (owner: AskRecipientsProps["owner"]) => {
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    queryClient.setQueryData(["whoami"], { kind: "user", login: "alice" });
    return render(
      <MemoryRouter>
        <QueryClientProvider client={queryClient}>
          <AskRecipients
            askId="ask-1"
            claimant={null}
            followers={followers}
            owner={owner}
            route={null}
            routeHolder={null}
            routeStatus={null}
            routeStatusReason={null}
          />
        </QueryClientProvider>
      </MemoryRouter>
    );
  };

  try {
    const view = draw({ artifact_id: null, issue_key: "CORE-1" });
    try {
      const section = screen.getByRole("region", { name: "Recipients" });
      await waitFor(() => expect(getIssueSubscribers).toHaveBeenCalledWith("CORE-1"));
      expect(
        within(section).queryByRole("heading", { name: /^Reaches \d/ })
      ).not.toBeInTheDocument();
      expect(within(section).getByRole("heading", { name: "Recipients" })).toBeTruthy();

      await act(async () =>
        held.resolve({ rows: [subscriber("b0b0b0b0b0b0b0b0", "Platform PO")] })
      );
      expect(await within(section).findByRole("heading", { name: "Reaches 3" })).toBeTruthy();
    } finally {
      view.unmount();
    }

    const unowned = draw({ artifact_id: null, issue_key: null });
    try {
      const section = screen.getByRole("region", { name: "Recipients" });
      expect(within(section).getByRole("heading", { name: "Reaches 2" })).toBeTruthy();
      expect(getIssueSubscribers).toHaveBeenCalledTimes(1);
      expect(getArtifactSubscribers).not.toHaveBeenCalled();
    } finally {
      unowned.unmount();
    }
  } finally {
    held.resolve({ rows: [] });
    listAgentStates.mockRestore();
    getIssueSubscribers.mockRestore();
    getArtifactSubscribers.mockRestore();
  }
});

test("the card's closed Reaches names no number while the ask's own read is out or failed, though the subscribers are read, and counts once both are read", async () => {
  const listAgentStates = spyOn(api, "listAgentStates").mockImplementation(statesOf([]));
  const getIssueSubscribers = spyOn(api, "getIssueSubscribers").mockResolvedValue({
    rows: [subscriber("b0b0b0b0b0b0b0b0", "Platform PO")],
  });
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  queryClient.setQueryData(["whoami"], { kind: "user", login: "alice" });
  const ask = issueAsk({ id: "ask-1" });
  const read: AskRead = {
    answers: [],
    ask,
    claimant: null,
    edits: [],
    followers,
    replies: [],
    route: null,
    route_holder: null,
    route_status: null,
    route_status_reason: null,
  };
  const card = (thread: AskRead | undefined) => (
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        <AskReaches ask={ask} thread={thread} />
      </QueryClientProvider>
    </MemoryRouter>
  );
  const sizes = (control: HTMLElement) =>
    [...control.querySelectorAll("[data-strip-size]")].map((copy) =>
      copy.getAttribute("data-strip-size")
    );
  const view = render(card(undefined));
  try {
    await waitFor(() => expect(getIssueSubscribers).toHaveBeenCalledWith("CORE-1"));
    await waitFor(() => expect(queryClient.isFetching({ queryKey: ["subscribers"] })).toBe(0));
    const control = view.container.querySelector<HTMLElement>("[data-ask-reaches]");
    if (control === null) throw new Error("the card drew no closed Reaches control");
    expect(control.textContent, "the ask's read out, the subscribers read").toBe("Recipients");
    expect(sizes(control), "the hidden copies that size the closed control").toEqual([
      "Recipients",
      "Recipients",
      "",
    ]);

    view.rerender(card(read));
    expect(
      within(view.container).getByRole("button", { expanded: false, name: "Reaches 3" }),
      "both reads in"
    ).toBe(control);
    expect(sizes(control)).toEqual(["Recipients", "Reaches 3", "3"]);

    view.rerender(card(undefined));
    expect(control.textContent, "the ask's read failed, the subscribers read").toBe("Recipients");
  } finally {
    view.unmount();
    listAgentStates.mockRestore();
    getIssueSubscribers.mockRestore();
  }
});

test("on a phone the card's closed Reaches holds the room of its count while the subscribers are read, with the count known so far", async () => {
  const listAgentStates = spyOn(api, "listAgentStates").mockImplementation(statesOf([]));
  const held = Promise.withResolvers<SubscriberList>();
  const getIssueSubscribers = spyOn(api, "getIssueSubscribers").mockImplementation(
    () => held.promise
  );
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  queryClient.setQueryData(["whoami"], { kind: "user", login: "alice" });
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        <AskRecipients
          askId="ask-1"
          claimant={null}
          disclosure
          followers={followers}
          owner={{ artifact_id: null, issue_key: "CORE-1" }}
          route={null}
          routeHolder={null}
          routeStatus={null}
          routeStatusReason={null}
        />
      </QueryClientProvider>
    </MemoryRouter>
  );
  const count = () => {
    const shown = view.container.querySelector("[data-ask-reaches] [data-reach-count]");
    if (shown === null) throw new Error("the closed control draws no count");
    const copies = [...(shown.parentElement?.children ?? [])].filter(
      (copy) => copy !== shown && copy.hasAttribute("data-strip-size")
    );
    return {
      copies: copies.map((copy) => copy.getAttribute("data-strip-size")),
      shown: shown.getAttribute("data-reach-count"),
    };
  };
  try {
    await waitFor(() => expect(getIssueSubscribers).toHaveBeenCalledWith("CORE-1"));
    expect(count(), "the subscribers unread: no number, and its room held").toEqual({
      copies: ["2"],
      shown: "",
    });

    await act(async () => held.resolve({ rows: [subscriber("b0b0b0b0b0b0b0b0", "Platform PO")] }));
    await waitFor(() => expect(count().shown, "the subscribers read").toBe("3"));
    expect(count().copies).toEqual(["3"]);
  } finally {
    view.unmount();
    held.resolve({ rows: [] });
    listAgentStates.mockRestore();
    getIssueSubscribers.mockRestore();
  }
});

test("AskRecipients says when the subscribers fetch failed and retries it, instead of counting only followers", async () => {
  const page = await renderRecipients({
    subscribers: new ApiError(503, { code: "ENVOY_UNAVAILABLE", error: "listener unreachable" }),
  });

  try {
    const section = screen.getByRole("region", { name: "Recipients" });
    const alert = await within(section).findByRole("alert");
    expect(alert).toHaveTextContent("Subscribers unavailable — Envoy did not answer.");
    expect(page.getIssueSubscribers).toHaveBeenCalledTimes(1);

    page.getIssueSubscribers.mockResolvedValue({
      rows: [subscriber("b0b0b0b0b0b0b0b0", "Platform PO")],
    });
    await page.user.click(within(alert).getByRole("button", { name: "Retry" }));
    await waitFor(() =>
      expect(within(section).getByRole("heading", { name: /^Reaches/ }).textContent).toBe(
        "Reaches 3"
      )
    );
    expect(page.getIssueSubscribers).toHaveBeenCalledTimes(2);
    expect(within(section).queryByRole("alert")).not.toBeInTheDocument();
  } finally {
    page.unmount();
  }
});

test("the card's closed Reaches keeps no count of an earlier read of the subscribers once the next read is refused with a 403, as for a reader who lost access", async () => {
  const page = await renderRecipients({
    props: { disclosure: true },
    subscribers: [subscriber("b0b0b0b0b0b0b0b0", "Platform PO")],
  });
  try {
    const section = screen.getByRole("region", { name: "Recipients" });
    const control = section.querySelector<HTMLElement>("[data-ask-reaches]");
    if (control === null) throw new Error("the card drew no closed Reaches control");
    expect(within(section).getByRole("button", { expanded: false, name: "Reaches 3" })).toBe(
      control
    );

    page.getIssueSubscribers.mockRejectedValue(
      new ApiError(403, { code: "FORBIDDEN", error: "You cannot see project CORE." })
    );
    await act(async () => {
      await page.queryClient.refetchQueries({ queryKey: ["subscribers", "CORE-1"] });
    });
    expect(page.getIssueSubscribers).toHaveBeenCalledTimes(2);
    expect(
      within(section).getByRole("button", { expanded: false, name: "Recipients" }),
      "the closed control, named with no number"
    ).toBe(control);
    expect(control.textContent, "the closed control's text").toBe("Recipients");
    expect(
      [...control.querySelectorAll("[data-strip-size]")].map((copy) =>
        copy.getAttribute("data-strip-size")
      ),
      "the hidden copies that size the closed control"
    ).toEqual(["Recipients", "Recipients", ""]);
    const alert = within(section).getByRole("alert");
    expect(alert, "a refusal names no unreachable listener").toHaveTextContent(
      "Could not load the recipients."
    );
    expect(alert).not.toHaveTextContent("Envoy");
    expect(within(alert).queryByRole("button")).toBeNull();

    page.reopen();
    await afterFrameAndTasks();
    await waitFor(() => expect(page.queryClient.isFetching({ queryKey: ["subscribers"] })).toBe(0));
    const reopened = screen.getByRole("region", { name: "Recipients" });
    expect(
      within(reopened).getByRole("button", { expanded: false, name: "Recipients" }).textContent,
      "the item closed and opened again within 30 s: no number"
    ).toBe("Recipients");
    expect(
      page.getIssueSubscribers,
      "opening again reads the subscribers again: a refused read leaves no fresh answer"
    ).toHaveBeenCalledTimes(3);

    page.getIssueSubscribers.mockResolvedValue({
      rows: [subscriber("b0b0b0b0b0b0b0b0", "Platform PO")],
    });
    await act(async () => {
      await page.queryClient.refetchQueries({ queryKey: ["subscribers", "CORE-1"] });
    });
    expect(
      within(reopened).getByRole("button", { expanded: false, name: "Reaches 3" }).textContent,
      "the next read that succeeds brings the number back"
    ).toBe("Reaches 3");
  } finally {
    page.unmount();
  }
});

test.each<{ answer: Error; name: string; offers: string[]; want: string }>([
  {
    answer: new ApiError(503, { code: "ENVOY_UNAVAILABLE", error: "the listener is silent" }),
    name: "a 503 that says Envoy is unavailable",
    offers: ["Retry"],
    want: "Subscribers unavailable — Envoy did not answer.",
  },
  {
    answer: new ApiError(502, { code: "BAD_GATEWAY", error: "Bad gateway" }),
    name: "a 502",
    offers: ["Retry"],
    want: "Subscribers unavailable — Envoy did not answer.",
  },
  {
    answer: new ApiError(403, { code: "FORBIDDEN", error: "You cannot see project CORE." }),
    name: "a 403",
    offers: [],
    want: "Could not load the recipients.",
  },
  {
    answer: new ApiError(404, { code: "NOT_FOUND", error: "No issue CORE-1." }),
    name: "a 404",
    offers: [],
    want: "Could not load the recipients.",
  },
  {
    answer: new ApiError(503, { code: "OVERLOADED", error: "unavailable" }),
    name: "a 503 of another cause",
    offers: ["Retry"],
    want: "Could not load the recipients.",
  },
  {
    answer: new NetworkError("/", new TypeError("Failed to fetch")),
    name: "no answer",
    offers: ["Retry"],
    want: "Could not load the recipients.",
  },
])(
  "a failed read of the subscribers names the listener only when the answer says it cannot be reached, and offers Retry only where it can help: $name",
  async ({ answer, offers, want }) => {
    const page = await renderRecipients({ props: { disclosure: true }, subscribers: answer });
    try {
      const alert = await within(screen.getByRole("region", { name: "Recipients" })).findByRole(
        "alert"
      );
      expect(alert.querySelector("p")?.textContent).toBe(want);
      expect(
        within(alert)
          .queryAllByRole("button")
          .map((button) => button.textContent)
      ).toEqual(offers);
    } finally {
      page.unmount();
    }
  }
);

test("Escape on the open Reaches list closes it and puts the focus on Reaches before the page hears it, the next Escape is the page's, and an open Unfollow dialog keeps its own Escape", async () => {
  const page = await renderRecipients({ props: { disclosure: true } });
  const heard: boolean[] = [];
  const hear = (event: KeyboardEvent) => {
    if (event.key === "Escape") heard.push(event.defaultPrevented);
  };
  window.addEventListener("keydown", hear);
  try {
    const section = screen.getByRole("region", { name: "Recipients" });
    const reaches = within(section).getByRole("button", { name: "Reaches 2" });
    const unfollow = () => within(section).getAllByRole("button", { name: "Unfollow" })[0];
    await page.user.click(reaches);
    unfollow()?.focus();
    await page.user.keyboard("{Escape}");
    expect(reaches, "Escape from inside the list").toHaveAttribute("aria-expanded", "false");
    expect(reaches).toHaveFocus();
    expect(within(section).queryByRole("list", { name: "Followers" })).not.toBeInTheDocument();
    expect(heard, "the Escapes the page heard").toEqual([]);

    await page.user.keyboard("{Escape}");
    expect(heard, "the list closed: the next Escape is the page's").toEqual([false]);

    await page.user.click(reaches);
    await page.user.keyboard("{Escape}");
    expect(reaches, "Escape on Reaches itself").toHaveAttribute("aria-expanded", "false");
    expect(reaches).toHaveFocus();
    expect(heard).toEqual([false]);

    await page.user.click(reaches);
    const button = unfollow();
    if (button === undefined) throw new Error("the open list drew no Unfollow");
    await page.user.click(button);
    expect(screen.getByRole("dialog", { name: "Unfollow" })).toBeTruthy();
    await page.user.keyboard("{Escape}");
    expect(reaches, "Escape in the dialog").toHaveAttribute("aria-expanded", "true");
    expect(heard, "the dialog's Escape goes on to the page's keys").toEqual([false, false]);
  } finally {
    window.removeEventListener("keydown", hear);
    page.unmount();
  }
});

test("the card's closed Reaches reads the subscribers only for an ask the reader stays on: none when the card goes in the task that drew it, one when it stays", async () => {
  const listAgentStates = spyOn(api, "listAgentStates").mockImplementation(statesOf([]));
  const getIssueSubscribers = spyOn(api, "getIssueSubscribers").mockResolvedValue({
    rows: [subscriber("b0b0b0b0b0b0b0b0", "Platform PO")],
  });
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  queryClient.setQueryData(["whoami"], { kind: "user", login: "alice" });
  const card = (
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        <AskRecipients
          askId="ask-1"
          claimant={null}
          disclosure
          followers={followers}
          owner={{ artifact_id: null, issue_key: "CORE-1" }}
          route={null}
          routeHolder={null}
          routeStatus={null}
          routeStatusReason={null}
        />
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    const passed = render(card);
    const drawn = passed.container.querySelector("[data-ask-reaches]");
    passed.unmount();
    expect(drawn, "the closed Reaches of the card passed over").not.toBeNull();
    await afterFrameAndTasks();
    expect(
      getIssueSubscribers,
      "the subscribers reads of a card gone in the task that drew it"
    ).not.toHaveBeenCalled();

    const stayed = render(card);
    try {
      expect(
        await within(stayed.container).findByRole("button", {
          expanded: false,
          name: "Reaches 3",
        })
      ).toBeTruthy();
      await afterFrameAndTasks();
      expect(
        getIssueSubscribers,
        "the subscribers reads of a card the reader stays on"
      ).toHaveBeenCalledTimes(1);
      expect(getIssueSubscribers).toHaveBeenCalledWith("CORE-1");
    } finally {
      stayed.unmount();
    }
  } finally {
    listAgentStates.mockRestore();
    getIssueSubscribers.mockRestore();
  }
});

test("AskRecipients says below the issue's agents that one may be missing, and counts three or more", async () => {
  const page = await renderRecipients({
    incomplete: true,
    props: { claimant: "a1a1a1a1a1a1a1a1" },
    subscribers: [subscriber("b0b0b0b0b0b0b0b0", "Platform PO")],
  });
  try {
    const section = screen.getByRole("region", { name: "Recipients" });
    expect(within(section).getByRole("heading").textContent).toBe("Reaches 4 or more");
    const group = within(section).getByRole("list", { name: "Via issue subscription" });
    expect(within(group).getAllByRole("listitem")).toHaveLength(1);
    expect(group.nextElementSibling?.textContent).toBe(MAY_BE_MISSING);
  } finally {
    page.unmount();
  }
});

test("an ask that reaches nobody Dispatch can name still says that an agent may be missing", async () => {
  const page = await renderRecipients({
    incomplete: true,
    props: { disclosure: true, followers: [] },
  });
  try {
    const section = screen.getByRole("region", { name: "Recipients" });
    await page.user.click(
      within(section).getByRole("button", { expanded: false, name: "Reaches unknown" })
    );
    expect(within(section).queryAllByRole("listitem")).toEqual([]);
    expect(within(section).getByText(MAY_BE_MISSING)).toBeVisible();
  } finally {
    page.unmount();
  }
});

test.each([
  { listed: 4, name: "Reaches 4 or more", phone: "4+", route: "known" },
  { listed: 0, name: "Reaches unknown", phone: "?", route: "known" },
  { listed: 4, name: "Reaches 4 or more + route (unknown)", phone: "4+", route: "unknown" },
  { listed: 0, name: "Reaches unknown + route (unknown)", phone: "?", route: "unknown" },
])(
  "on a phone the card's closed Reaches with a gap, $listed listed and the route $route shows $phone and is named $name",
  async ({ listed, name, phone, route }) => {
    const page = await renderRecipients({
      incomplete: true,
      props: {
        disclosure: true,
        followers: listed === 0 ? [] : followers,
        ...(route === "unknown" ? { route: "role:reviewer", routeStatus: "unknown" } : {}),
      },
      subscribers:
        listed === 0
          ? []
          : [
              subscriber("b0b0b0b0b0b0b0b0", "Platform PO"),
              subscriber("c0c0c0c0c0c0c0c0", "Planner"),
            ],
    });
    try {
      const control = screen.getByRole("button", { expanded: false, name });
      const shown = control.querySelector("[data-reach-count]");
      expect(shown?.getAttribute("data-reach-count")).toBe(phone);
      expect(shown?.nextElementSibling?.getAttribute("data-strip-size")).toBe(phone);
    } finally {
      page.unmount();
    }
  }
);

test.each([
  {
    claimant: null,
    list: "failed",
    want: "Its answer and replies may still reach them: this page has not read who is subscribed.",
  },
  {
    claimant: null,
    list: "has no answer yet",
    want: "Its answer and replies may still reach them: this page has not read who is subscribed.",
  },
  {
    claimant: "a1a1a1a1a1a1a1a1",
    list: "failed",
    want: "A person's answer and replies still reach them through the claim.",
  },
  {
    claimant: null,
    list: "was read before it failed",
    want: "Its answer and replies still reach them through a subscription that also covers other issues and documents.",
  },
  {
    claimant: null,
    list: "was read without that agent before it failed",
    want: "Its answer and replies will no longer reach them.",
  },
  {
    claimant: null,
    list: "has a gap",
    want: "Its answer and replies may still reach them: Envoy could not read what every agent follows.",
  },
])(
  "the dialog that unfollows an agent, where the list of subscribers $list, claims no more than the page read",
  async ({ claimant, list, want }) => {
    const unread = new Error("listener unreachable");
    const gap = list === "has a gap";
    const kept =
      gap || list === "was read without that agent before it failed"
        ? []
        : [subscriber("a1a1a1a1a1a1a1a1", "Wider", { via: "notifications.dispatch.>" })];
    const page = await renderRecipients({
      incomplete: gap,
      props: {
        claimant,
        followers: [{ session_id: "a1a1a1a1a1a1a1a1", since: "2026-12-29T06:00:00Z" }],
      },
      subscribers: list === "failed" ? unread : kept,
    });
    try {
      const section = screen.getByRole("region", { name: "Recipients" });
      if (list === "has no answer yet") {
        page.getIssueSubscribers.mockReturnValue(new Promise<never>(() => undefined));
        await act(async () => void page.queryClient.resetQueries({ queryKey: ["subscribers"] }));
      } else if (list !== "failed" && !gap) {
        page.getIssueSubscribers.mockRejectedValue(unread);
        await act(() => page.queryClient.refetchQueries({ queryKey: ["subscribers"] }));
      }
      await page.user.click(within(section).getByRole("button", { name: "Unfollow" }));
      expect(screen.getByRole("dialog", { name: "Unfollow" }).querySelector("p")?.textContent).toBe(
        `Unfollow session:a1a1a1a1… from this ask? ${want} They will be told.`
      );
    } finally {
      page.unmount();
    }
  }
);

test("AskRecipients says the agent list is refilling and claims no count or offline follower", async () => {
  const refilling = new ApiError(503, { code: "ENVOY_REFILLING", error: AGENT_LIST_REFILLING });
  const page = await renderRecipients({ agents: refilling, subscribers: refilling });

  try {
    const section = screen.getByRole("region", { name: "Recipients" });
    const notice = await within(section).findByTestId("agent-list-refilling");
    expect(notice.textContent).toBe(AGENT_LIST_REFILLING);
    expect(within(section).queryByRole("alert")).not.toBeInTheDocument();
    expect(within(section).queryByRole("heading", { name: /^Reaches/ })).not.toBeInTheDocument();
    expect(within(section).getByRole("heading", { name: "Recipients" })).toBeTruthy();
    await waitFor(() =>
      expect(within(section).getAllByRole("img", { name: "Running state unknown" })).toHaveLength(2)
    );
    expect(within(section).queryByRole("img", { name: "Not running" })).not.toBeInTheDocument();
  } finally {
    page.unmount();
  }
});

test("AskRecipients tells the human an unfollowed session still hears the ask through its issue subscription", async () => {
  const page = await renderRecipients({
    subscribers: [subscriber("0123456789abcdef", "Planner")],
  });

  try {
    const section = screen.getByRole("region", { name: "Recipients" });
    await waitFor(() => expect(page.getIssueSubscribers).toHaveBeenCalledWith("CORE-1"));
    await waitFor(() =>
      expect(within(section).getByRole("heading", { name: /^Reaches/ }).textContent).toBe(
        "Reaches 2"
      )
    );
    const buttons = within(section).getAllByRole("button", { name: "Unfollow" });

    await page.user.click(buttons[0] as HTMLElement);
    const shared = screen.getByRole("dialog", { name: "Unfollow" });
    expect(shared).toHaveTextContent(
      "Unfollow session:01234567… from this ask? Its answer and replies still reach them through the issue subscription. They will be told."
    );
    await page.user.click(within(shared).getByRole("button", { name: "Cancel" }));

    await page.user.click(buttons[1] as HTMLElement);
    const only = screen.getByRole("dialog", { name: "Unfollow" });
    expect(only).toHaveTextContent(
      "Unfollow session:fedcba98… from this ask? Its answer and replies will no longer reach them. They will be told."
    );
  } finally {
    page.unmount();
  }
});

test.each([
  ["issue", { artifact_id: null, issue_key: "CORE-1" }],
  ["document", { artifact_id: "artifact-1", issue_key: null }],
] as const)(
  "AskRecipients says an unfollowed session with an open unsubscribe request on the %s can still hear the ask until it is confirmed",
  async (_noun, owner) => {
    const page = await renderRecipients({
      props: { claimant: "fedcba9876543210", owner },
      subscribers: [
        subscriber("0123456789abcdef", "Planner", { unsubscribe_requested: true }),
        subscriber("fedcba9876543210", "Tester", { unsubscribe_requested: true }),
      ],
    });
    try {
      const section = screen.getByRole("region", { name: "Recipients" });
      const [requested, claiming] = within(section).getAllByRole("button", { name: "Unfollow" });
      await page.user.click(requested as HTMLElement);
      const dialog = screen.getByRole("dialog", { name: "Unfollow" });
      expect(dialog.querySelector("p")?.textContent).toBe(
        "Unfollow session:01234567… from this ask? Its answer and replies can still reach them until the unsubscribe is confirmed. They will be told."
      );
      await page.user.click(within(dialog).getByRole("button", { name: "Cancel" }));

      await page.user.click(claiming as HTMLElement);
      expect(screen.getByRole("dialog", { name: "Unfollow" })).toHaveTextContent(
        "A person's answer and replies still reach them through the claim. They will be told."
      );
    } finally {
      page.unmount();
    }
  }
);

test.each([
  ["issue", { artifact_id: null, issue_key: "CORE-1" }],
  ["document", { artifact_id: "artifact-1", issue_key: null }],
] as const)(
  "AskRecipients says an unfollowed session still hears the ask on the %s through a wider subscription, whatever else reaches it",
  async (_noun, owner) => {
    const wider = { via: "notifications.dispatch.>" };
    const agents = [
      subscriber("a1a1a1a1a1a1a1a1", "Wider alone", { ...wider, removable: false }),
      subscriber("b2b2b2b2b2b2b2b2", "Both", wider),
      subscriber("c3c3c3c3c3c3c3c3", "Requested", { ...wider, unsubscribe_requested: true }),
      subscriber("d4d4d4d4d4d4d4d4", "Claiming", { ...wider, unsubscribe_requested: true }),
      subscriber("e5e5e5e5e5e5e5e5", "Routed", wider),
    ];
    const page = await renderRecipients({
      props: {
        claimant: "d4d4d4d4d4d4d4d4",
        followers: agents.map(({ session_id }) => ({ session_id, since: "2026-12-29T04:00:00Z" })),
        owner,
        route: "session:e5e5e5e5e5e5e5e5",
      },
      subscribers: agents,
    });
    try {
      const section = screen.getByRole("region", { name: "Recipients" });
      const said: (string | null | undefined)[] = [];
      for (const unfollow of within(section).getAllByRole("button", { name: "Unfollow" })) {
        await page.user.click(unfollow);
        const dialog = screen.getByRole("dialog", { name: "Unfollow" });
        said.push(dialog.querySelector("p")?.textContent);
        await page.user.click(within(dialog).getByRole("button", { name: "Cancel" }));
      }
      expect(said).toEqual(
        ["a1a1a1a1", "b2b2b2b2", "c3c3c3c3", "d4d4d4d4", "e5e5e5e5"].map(
          (id) =>
            `Unfollow session:${id}… from this ask? Its answer and replies still reach them through a subscription that also covers other issues and documents. They will be told.`
        )
      );
    } finally {
      page.unmount();
    }
  }
);

test("AskRecipients reads a project document's subscribers for a document-owned ask", async () => {
  const page = await renderRecipients({
    props: { owner: { artifact_id: "artifact-9", issue_key: null } },
    subscribers: [subscriber("d0d0d0d0d0d0d0d0", "Doc watcher")],
  });

  try {
    const section = screen.getByRole("region", { name: "Recipients" });
    const viaDocument = await within(section).findByRole("list", {
      name: "Via document subscription",
    });
    expect(within(viaDocument).getByText("Doc watcher")).toBeTruthy();
    expect(page.getArtifactSubscribers).toHaveBeenCalledWith("artifact-9");
    expect(page.getIssueSubscribers).not.toHaveBeenCalled();
  } finally {
    page.unmount();
  }
});

test("AskRecipients never asks for subscribers unless the signed-in principal is a user", async () => {
  const listAgentStates = spyOn(api, "listAgentStates").mockImplementation(statesOf([]));
  const getIssueSubscribers = spyOn(api, "getIssueSubscribers").mockResolvedValue({ rows: [] });
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        <AskRecipients
          askId="ask-1"
          claimant={null}
          followers={followers}
          owner={{ artifact_id: null, issue_key: "CORE-1" }}
          route={null}
          routeHolder={null}
          routeStatus={null}
          routeStatusReason={null}
        />
      </QueryClientProvider>
    </MemoryRouter>
  );

  try {
    const heading = within(screen.getByRole("region", { name: "Recipients" })).getByRole(
      "heading",
      { name: /^Reaches/ }
    );
    expect(heading.textContent).toBe("Reaches 2");
    await waitFor(() => expect(listAgentStates).toHaveBeenCalled());
    expect(getIssueSubscribers).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    listAgentStates.mockRestore();
    getIssueSubscribers.mockRestore();
  }
});

const claimant = "c1c1c1c1c1c1c1c1";
const routed = "e2e2e2e2e2e2e2e2";
const holder = "d3d3d3d3d3d3d3d3";

function reachesText(section: HTMLElement): string | null {
  return within(section).getByRole("heading", { name: /^Reaches/ }).textContent;
}

test("AskRecipients lists the issue's claimant via claim, drawn by AgentName, with no control", async () => {
  const page = await renderRecipients({
    agents: [agent(claimant, "Implementer")],
    props: { claimant },
  });

  try {
    const section = screen.getByRole("region", { name: "Recipients" });
    expect(reachesText(section)).toBe("Reaches 3");
    const issueRows = within(section).getByRole("list", { name: "Via claim or route" });
    const row = within(issueRows).getByRole("listitem");
    expect(
      (await within(row).findByText("Implementer")).closest("[title]")?.getAttribute("title")
    ).toBe(claimant);
    expect(within(row).getByText("via claim")).toBeTruthy();
    expect(await within(row).findByRole("img", { name: "Running" })).toBeTruthy();
    expect(within(row).getByRole("link", { name: "Implementer" })).toHaveAttribute(
      "href",
      `/agents/${claimant}/live`
    );
    expect(within(row).queryByRole("button")).not.toBeInTheDocument();
  } finally {
    page.unmount();
  }
});

test("AskRecipients lists a claimant that already follows once, as a follower", async () => {
  const page = await renderRecipients({ props: { claimant: "0123456789abcdef" } });

  try {
    const section = screen.getByRole("region", { name: "Recipients" });
    expect(reachesText(section)).toBe("Reaches 2");
    expect(section.querySelectorAll('[data-agent-name="0123456789abcdef"]')).toHaveLength(1);
    expect(
      within(section).queryByRole("list", { name: "Via claim or route" })
    ).not.toBeInTheDocument();
    expect(within(section).queryByText("via claim")).not.toBeInTheDocument();
  } finally {
    page.unmount();
  }
});

test("AskRecipients lists a session route's session via route", async () => {
  const page = await renderRecipients({ props: { route: `session:${routed}` } });

  try {
    const section = screen.getByRole("region", { name: "Recipients" });
    expect(reachesText(section)).toBe("Reaches 3");
    const row = within(within(section).getByRole("list", { name: "Via claim or route" })).getByRole(
      "listitem"
    );
    expect(
      within(row).getByText("session:e2e2e2e2…").closest("[title]")?.getAttribute("title")
    ).toBe(routed);
    expect(within(row).getByText("via route")).toBeTruthy();
    expect(await within(row).findByRole("img", { name: "Not running" })).toBeTruthy();
    expect(within(row).queryByRole("button")).not.toBeInTheDocument();
  } finally {
    page.unmount();
  }
});

test("AskRecipients names a role route's holder via the route, live, and counts it", async () => {
  const page = await renderRecipients({
    agents: [{ ...agent(holder, "Reviewer"), roles: ["reviewer"] }],
    props: { route: "role:reviewer", routeHolder: holder },
  });

  try {
    const section = screen.getByRole("region", { name: "Recipients" });
    expect(reachesText(section)).toBe("Reaches 3");
    const row = within(within(section).getByRole("list", { name: "Via claim or route" })).getByRole(
      "listitem"
    );
    expect(
      (await within(row).findByText("Reviewer")).closest("[title]")?.getAttribute("title")
    ).toBe(holder);
    expect(within(row).getByText("via route (role:reviewer)")).toBeTruthy();
    expect(await within(row).findByRole("img", { name: "Running" })).toBeTruthy();
    expect(within(row).queryByRole("button")).not.toBeInTheDocument();
  } finally {
    page.unmount();
  }
});

test("AskRecipients lists a role route nobody holds as the route itself, held by nobody and uncounted", async () => {
  const page = await renderRecipients({
    props: { route: "role:reviewer", routeStatus: "no_holder" },
  });

  try {
    const section = screen.getByRole("region", { name: "Recipients" });
    expect(reachesText(section)).toBe("Reaches 2");
    const row = within(within(section).getByRole("list", { name: "Via claim or route" })).getByRole(
      "listitem"
    );
    expect(within(row).getByText("role:reviewer")).toHaveAttribute("title", "role:reviewer");
    expect(within(row).getByText("via route")).toBeTruthy();
    expect(within(row).queryByRole("img")).not.toBeInTheDocument();
    expect(within(row).getByTestId("issue-route-unreachable")).toHaveTextContent(
      "Nobody holds it right now"
    );
    expect(within(row).queryByRole("button")).not.toBeInTheDocument();
  } finally {
    page.unmount();
  }
});

test("AskRecipients marks a role route the listener did not judge as reach unknown, without calling it offline or reaching nobody", async () => {
  const page = await renderRecipients({
    props: { route: "role:reviewer", routeStatus: "unknown" },
  });

  try {
    const section = screen.getByRole("region", { name: "Recipients" });
    expect(reachesText(section)).toBe("Reaches 2 + route (unknown)");
    const row = within(within(section).getByRole("list", { name: "Via claim or route" })).getByRole(
      "listitem"
    );
    expect(within(row).getByText("role:reviewer")).toHaveAttribute("title", "role:reviewer");
    expect(within(row).getByText("via route")).toBeTruthy();
    expect(within(row).getByText("Route reach unknown")).toHaveAttribute(
      "title",
      "The Envoy listener did not answer, so Dispatch cannot tell whether anyone receives this route."
    );
    expect(within(row).queryByRole("img")).not.toBeInTheDocument();
    expect(within(row).queryByTestId("issue-route-unreachable")).not.toBeInTheDocument();
  } finally {
    page.unmount();
  }
});

test("AskRecipients tells the human an unfollowed or unsubscribed session may still hear the ask through a role route whose holder is unknown", async () => {
  const maybe =
    "A person's answer and replies may still reach them through the route: Dispatch could not tell who holds it.";
  const page = await renderRecipients({
    props: { claimant: "0123456789abcdef", route: "role:reviewer", routeStatus: "unknown" },
    subscribers: [subscriber("b0b0b0b0b0b0b0b0", "Platform PO")],
  });

  try {
    const section = screen.getByRole("region", { name: "Recipients" });
    await waitFor(() => expect(reachesText(section)).toBe("Reaches 3 + route (unknown)"));
    const unfollow = within(section).getAllByRole("button", { name: "Unfollow" });

    await page.user.click(unfollow[0] as HTMLElement);
    const claimed = screen.getByRole("dialog", { name: "Unfollow" });
    expect(claimed).toHaveTextContent(
      "Unfollow session:01234567… from this ask? A person's answer and replies still reach them through the claim. They will be told."
    );
    await page.user.click(within(claimed).getByRole("button", { name: "Cancel" }));

    await page.user.click(unfollow[1] as HTMLElement);
    const follower = screen.getByRole("dialog", { name: "Unfollow" });
    expect(follower).toHaveTextContent(
      `Unfollow session:fedcba98… from this ask? ${maybe} They will be told.`
    );
    await page.user.click(within(follower).getByRole("button", { name: "Cancel" }));

    await page.user.click(within(section).getByRole("button", { name: "Unsubscribe" }));
    expect(screen.getByRole("dialog").querySelector("p")?.textContent).toBe(
      `Unsubscribe Platform PO from CORE-1? ${maybe} The agent's program ends the subscription when it gets your request, and tells the agent. A request also ends a subscription the agent makes later, however much later. You cannot take a request back.`
    );
  } finally {
    page.unmount();
  }

  for (const props of [
    { route: "role:reviewer", routeStatus: "no_holder" as const },
    { route: `session:${routed}`, routeStatus: "unknown" as const },
  ]) {
    const settled = await renderRecipients({ props });
    try {
      const section = screen.getByRole("region", { name: "Recipients" });
      await settled.user.click(
        within(section).getAllByRole("button", { name: "Unfollow" })[1] as HTMLElement
      );
      expect(screen.getByRole("dialog", { name: "Unfollow" })).toHaveTextContent(
        "Unfollow session:fedcba98… from this ask? Its answer and replies will no longer reach them. They will be told."
      );
    } finally {
      settled.unmount();
    }
  }
});

test("AskRecipients still counts a session route's session when its reach is unknown, without calling it offline", async () => {
  const page = await renderRecipients({
    agents: new Error("listener unreachable"),
    props: { route: `session:${routed}`, routeStatus: "unknown" },
  });

  try {
    const section = screen.getByRole("region", { name: "Recipients" });
    expect(reachesText(section)).toBe("Reaches 3");
    const row = within(within(section).getByRole("list", { name: "Via claim or route" })).getByRole(
      "listitem"
    );
    expect(
      within(row).getByText("session:e2e2e2e2…").closest("[title]")?.getAttribute("title")
    ).toBe(routed);
    expect(within(row).getByText("via route")).toBeTruthy();
    expect(within(row).getByText("Route reach unknown")).toBeTruthy();
    await waitFor(() =>
      expect(
        page.queryClient.getQueryCache().find({ exact: false, queryKey: ["agent-states"] })?.state
          .status
      ).toBe("error")
    );
    expect(within(row).getByRole("img", { name: "Running state unknown" })).toBeTruthy();
    expect(within(row).queryByRole("img", { name: "Not running" })).not.toBeInTheDocument();
    expect(within(row).queryByTestId("issue-route-unreachable")).not.toBeInTheDocument();
  } finally {
    page.unmount();
  }
});

test("AskRecipients counts a role route's holder once when it also holds the claim", async () => {
  const page = await renderRecipients({
    agents: [{ ...agent(claimant, "Implementer"), roles: ["reviewer"] }],
    props: { claimant, route: "role:reviewer", routeHolder: claimant },
  });

  try {
    const section = screen.getByRole("region", { name: "Recipients" });
    expect(reachesText(section)).toBe("Reaches 3");
    const rows = within(
      within(section).getByRole("list", { name: "Via claim or route" })
    ).getAllByRole("listitem");
    expect(rows).toHaveLength(1);
    expect(await within(rows[0] as HTMLElement).findByText("Implementer")).toBeTruthy();
    expect(within(rows[0] as HTMLElement).getByText("via claim")).toBeTruthy();
    expect(within(section).queryByText("role:reviewer")).not.toBeInTheDocument();
  } finally {
    page.unmount();
  }
});

test("AskRecipients tells the human an unfollowed or unsubscribed role holder still hears the ask through the route", async () => {
  const page = await renderRecipients({
    props: { route: "role:reviewer", routeHolder: "fedcba9876543210" },
    subscribers: [subscriber("b0b0b0b0b0b0b0b0", "Platform PO")],
  });

  try {
    const section = screen.getByRole("region", { name: "Recipients" });
    await waitFor(() => expect(reachesText(section)).toBe("Reaches 3"));
    expect(
      within(section).queryByRole("list", { name: "Via claim or route" })
    ).not.toBeInTheDocument();
    const unfollow = within(section).getAllByRole("button", { name: "Unfollow" });
    await page.user.click(unfollow[1] as HTMLElement);
    const routedDialog = screen.getByRole("dialog", { name: "Unfollow" });
    expect(routedDialog).toHaveTextContent(
      "Unfollow session:fedcba98… from this ask? A person's answer and replies still reach them through the route. They will be told."
    );
    await page.user.click(within(routedDialog).getByRole("button", { name: "Cancel" }));
  } finally {
    page.unmount();
  }

  const subscribed = await renderRecipients({
    props: { route: "role:reviewer", routeHolder: "b0b0b0b0b0b0b0b0" },
    subscribers: [subscriber("b0b0b0b0b0b0b0b0", "Platform PO")],
  });
  try {
    const section = screen.getByRole("region", { name: "Recipients" });
    await waitFor(() => expect(reachesText(section)).toBe("Reaches 3"));
    expect(
      within(section).queryByRole("list", { name: "Via claim or route" })
    ).not.toBeInTheDocument();
    await subscribed.user.click(within(section).getByRole("button", { name: "Unsubscribe" }));
    expect(screen.getByRole("dialog")).toHaveTextContent(
      "Unsubscribe Platform PO from CORE-1? A person's answer and replies still reach them through the route. The agent's program ends the subscription"
    );
  } finally {
    subscribed.unmount();
  }
});

test("AskRecipients lists a route session that is also the claimant once, via claim", async () => {
  const page = await renderRecipients({ props: { claimant, route: `session:${claimant}` } });

  try {
    const section = screen.getByRole("region", { name: "Recipients" });
    expect(reachesText(section)).toBe("Reaches 3");
    const rows = within(
      within(section).getByRole("list", { name: "Via claim or route" })
    ).getAllByRole("listitem");
    expect(rows).toHaveLength(1);
    expect(within(rows[0] as HTMLElement).getByText("via claim")).toBeTruthy();
    expect(within(section).queryByText("via route")).not.toBeInTheDocument();
  } finally {
    page.unmount();
  }
});

test("AskRecipients lists a subscribed claimant or route session once, as a subscriber that keeps Unsubscribe", async () => {
  const page = await renderRecipients({
    props: { claimant, route: `session:${routed}` },
    subscribers: [
      subscriber(claimant, "Implementer"),
      subscriber(routed, "Routed"),
      subscriber("b0b0b0b0b0b0b0b0", "Platform PO"),
    ],
  });

  try {
    const section = screen.getByRole("region", { name: "Recipients" });
    await waitFor(() => expect(reachesText(section)).toBe("Reaches 5"));
    expect(section.querySelectorAll(`[data-agent-name="${claimant}"]`)).toHaveLength(1);
    expect(section.querySelectorAll(`[data-agent-name="${routed}"]`)).toHaveLength(1);
    expect(
      within(section).queryByRole("list", { name: "Via claim or route" })
    ).not.toBeInTheDocument();
    const viaIssue = within(section).getByRole("list", { name: "Via issue subscription" });
    expect(within(viaIssue).getAllByRole("listitem")).toHaveLength(3);
    const buttons = within(viaIssue).getAllByRole("button", { name: "Unsubscribe" });
    expect(buttons).toHaveLength(3);

    await page.user.click(buttons[0] as HTMLElement);
    const claimed = screen.getByRole("dialog");
    expect(claimed).toHaveTextContent(
      "Unsubscribe Implementer from CORE-1? A person's answer and replies still reach them through the claim. The agent's program ends the subscription"
    );
    await page.user.click(within(claimed).getByRole("button", { name: "Cancel" }));

    await page.user.click(buttons[1] as HTMLElement);
    const routedDialog = screen.getByRole("dialog");
    expect(routedDialog).toHaveTextContent(
      "Unsubscribe Routed from CORE-1? A person's answer and replies still reach them through the route. The agent's program ends the subscription"
    );
    await page.user.click(within(routedDialog).getByRole("button", { name: "Cancel" }));

    await page.user.click(buttons[2] as HTMLElement);
    const plain = screen.getByRole("dialog");
    expect(plain.textContent).not.toContain("still reach");
  } finally {
    page.unmount();
  }
});

test("AskRecipients tells the human an unfollowed claimant or route session still hears a person's answer", async () => {
  const page = await renderRecipients({
    props: { claimant: "0123456789abcdef", route: "session:fedcba9876543210" },
  });

  try {
    const section = screen.getByRole("region", { name: "Recipients" });
    expect(reachesText(section)).toBe("Reaches 2");
    const buttons = within(section).getAllByRole("button", { name: "Unfollow" });

    await page.user.click(buttons[0] as HTMLElement);
    const claimed = screen.getByRole("dialog", { name: "Unfollow" });
    expect(claimed).toHaveTextContent(
      "Unfollow session:01234567… from this ask? A person's answer and replies still reach them through the claim. They will be told."
    );
    await page.user.click(within(claimed).getByRole("button", { name: "Cancel" }));

    await page.user.click(buttons[1] as HTMLElement);
    const routedDialog = screen.getByRole("dialog", { name: "Unfollow" });
    expect(routedDialog).toHaveTextContent(
      "Unfollow session:fedcba98… from this ask? A person's answer and replies still reach them through the route. They will be told."
    );
  } finally {
    page.unmount();
  }
});

const roleRoute = { route: "role:reviewer", routeHolder: holder };
const noReach = {
  claimant: null,
  followers: [],
  route: null,
  routeHolder: null,
  routeStatus: null,
  subscribers: [],
};

test("reachRows counts a role route held by the claimant once, under the claim", () => {
  const reach = reachRows({ ...noReach, ...roleRoute, claimant: holder });
  expect(reach.issueRows).toEqual([{ id: holder, reaches: true, via: "via claim" }]);
  expect(reach.count).toBe(1);
  expect(reach.routeSession).toBe(holder);
});

test("reachRows counts a role route held by a follower once, as the follower", () => {
  const reach = reachRows({
    ...noReach,
    ...roleRoute,
    followers: [{ session_id: holder, since: "2026-09-14T10:00:00Z" }],
  });
  expect(reach.issueRows).toEqual([]);
  expect(reach.count).toBe(1);
  expect(reach.routeSession).toBe(holder);
});

test("reachRows counts a role route held by a subscriber once, as the subscriber", () => {
  const reach = reachRows({ ...noReach, ...roleRoute, subscribers: [subscriber(holder, "R")] });
  expect(reach.issueRows).toEqual([]);
  expect(reach.subscribers.map((row) => row.session_id)).toEqual([holder]);
  expect(reach.count).toBe(1);
});

test("reachRows lists the subscribers with an open request first, and one that follows as the follower alone", () => {
  const requested = { unsubscribe_requested: true };
  const reach = reachRows({
    ...noReach,
    followers: [{ session_id: holder, since: "2026-09-14T10:00:00Z" }],
    subscribers: [
      subscriber("a0a0a0a0a0a0a0a0", "A"),
      subscriber(holder, "R", requested),
      subscriber("b0b0b0b0b0b0b0b0", "B"),
      subscriber("c0c0c0c0c0c0c0c0", "C", requested),
    ],
  });
  expect(reach.subscribers.map((row) => row.title)).toEqual(["C", "A", "B"]);
});

test("reachRows names a role route's holder beside the route when nothing else lists it", () => {
  const reach = reachRows({ ...noReach, ...roleRoute, claimant });
  expect(reach.issueRows).toEqual([
    { id: claimant, reaches: true, via: "via claim" },
    { id: holder, reaches: true, via: "via route (role:reviewer)" },
  ]);
  expect(reach.count).toBe(2);
});

test("reachRows lists a role route nobody holds as the bare route, reaching and counting nobody", () => {
  const reach = reachRows({ ...noReach, claimant, route: "role:reviewer" });
  expect(reach.issueRows).toEqual([
    { id: claimant, reaches: true, via: "via claim" },
    { id: "role:reviewer", reaches: false, via: "via route" },
  ]);
  expect(reach.count).toBe(1);
  expect(reach.routeSession).toBeUndefined();
});

test("reachRows counts an offline session route's own session, which the listener does not name", () => {
  const reach = reachRows({ ...noReach, route: `session:${routed}` });
  expect(reach.issueRows).toEqual([{ id: routed, reaches: true, via: "via route" }]);
  expect(reach.count).toBe(1);
  expect(reach.routeSession).toBe(routed);
  expect(reachRows({ ...noReach, route: `session:${routed}`, routeHolder: routed })).toEqual(reach);
});

test("reachRows lists a role route the listener did not judge as the bare route, uncounted and flagged unknown", () => {
  const reach = reachRows({ ...noReach, claimant, route: "role:reviewer", routeStatus: "unknown" });
  expect(reach.issueRows).toEqual([
    { id: claimant, reaches: true, via: "via claim" },
    { id: "role:reviewer", reaches: false, reachUnknown: true, via: "via route" },
  ]);
  expect(reach.count).toBe(1);
  expect(reach.routeSession).toBeUndefined();
  expect(reach.unknownRoute).toBe(true);
  expect(reachLabel(reach)).toBe("Reaches 1 + route (unknown)");
});

test("reachRows keeps counting a session route's session when its reach is unknown", () => {
  const reach = reachRows({ ...noReach, route: `session:${routed}`, routeStatus: "unknown" });
  expect(reach.issueRows).toEqual([
    { id: routed, reaches: true, reachUnknown: true, via: "via route" },
  ]);
  expect(reach.count).toBe(1);
  expect(reach.routeSession).toBe(routed);
  expect(reach.unknownRoute).toBe(false);
  expect(reachLabel(reach)).toBe("Reaches 1");
});

test("reachRows reads a role route nobody holds as reaching nobody, not as unknown", () => {
  const reach = reachRows({ ...noReach, route: "role:reviewer", routeStatus: "no_holder" });
  expect(reach.issueRows).toEqual([{ id: "role:reviewer", reaches: false, via: "via route" }]);
  expect(reach.unknownRoute).toBe(false);
  expect(reachLabel(reach)).toBe("Reaches 0");
});
