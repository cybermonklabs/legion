import { beforeAll, expect, jest, mock, spyOn, test } from "bun:test";
import type { AskFollower } from "@legion/contracts";
import { type QueryClient, QueryClientProvider, QueryObserver } from "@tanstack/react-query";
// biome-ignore lint/style/noRestrictedImports: user-event turns React's act environment off while its press runs, so a Retry pressed through it would start its re-read outside act; each Retry below is a bare click for that reason.
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import type { UserEvent } from "@testing-library/user-event";
import { onRealTurns, realClock, tick } from "../../__tests__/fake-clock";
import { reloadKeepingWrites } from "../../__tests__/kept-sends-harness";
import { refusedNamingNoKey } from "../../__tests__/refused-before-key";
import { signedInClient } from "../../__tests__/reloaded-write";
import { stopTheLateWrite } from "../../__tests__/stop-late-write";
import { userOnFakeClock } from "../../__tests__/user";
import {
  ApiError,
  api,
  askFollowerRequest,
  NetworkError,
  type WriteBounds,
} from "../../api/client";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import {
  endingOfRequest,
  SEND_DEADLINE_MS,
  SendStoppedError,
  stoppedWriteNote,
} from "../writes/keyed-write";
import { PendingWritesIndicator } from "../writes/PendingWritesIndicator";
import { writesOf } from "../writes/useWrites";
import { followers, renderRecipients, subscriber } from "./ask-recipients-fixture";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

async function unfollowFirst(user: UserEvent, held: boolean) {
  const section = screen.getByRole("region", { name: "Recipients" });
  await user.click(within(section).getAllByRole("button", { name: "Unfollow" })[0] as HTMLElement);
  const confirm = within(screen.getByRole("dialog")).getByRole("button", { name: "Confirm" });
  if (held) jest.useFakeTimers();
  await (held ? userOnFakeClock() : user).click(confirm);
}

async function unsubscribePlatformPo(user: UserEvent) {
  const section = screen.getByRole("region", { name: "Recipients" });
  const viaIssue = await within(section).findByRole("list", { name: "Via issue subscription" });
  await user.click(within(viaIssue).getByRole("button", { name: "Unsubscribe" }));
  const dialog = screen.getByRole("dialog", { name: "Unsubscribe" });
  jest.useFakeTimers();
  await userOnFakeClock().click(within(dialog).getByRole("button", { name: "Confirm" }));
}

test("AskRecipients says an unfollow the reader stopped may have been made, not that it failed", async () => {
  const page = await renderRecipients({
    removeFollower: () =>
      Promise.reject(new NetworkError("/api/v1/asks/ask-1", new TypeError("Failed to fetch"))),
  });
  try {
    await unfollowFirst(page.user, true);
    await stopTheLateWrite(page.queryClient);
    expect(screen.getByRole("alert").querySelector("p")?.textContent).toBe(
      stoppedWriteNote("the unfollow", "made", {
        method: "DELETE",
        stopped: endingOfRequest(
          new SendStoppedError(),
          askFollowerRequest("ask-1", "0123456789abcdef")
        ),
      })
    );
  } finally {
    realClock();
    page.unmount();
    page.queryClient.clear();
  }
});

test("AskRecipients and Pending changes say that an unfollow whose repeat was refused may have been made, also once no follower is left", async () => {
  let sends = 0;
  const page = await renderRecipients({
    removeFollower: (askId, sessionId, bounds) => {
      bounds.sent?.(askFollowerRequest(askId, sessionId));
      sends += 1;
      return Promise.reject(
        sends === 1
          ? new NetworkError("/api/v1/asks/ask-1", new TypeError("Failed to fetch"))
          : refusedNamingNoKey(403, "SESSION_SCOPE", "not yours to unfollow")
      );
    },
  });
  try {
    await unfollowFirst(page.user, true);
    await tick(5_000);
    expect(sends).toBe(2);
    expect(screen.getByRole("alert").querySelector("p")?.textContent).toBe(
      'Dispatch has not confirmed the unfollow: it may have been made. Dispatch\'s last answer: "not yours to unfollow". A Retry can make this change a second time, so check first that nobody has made a newer change.'
    );
    const pending = render(
      <QueryClientProvider client={page.queryClient}>
        <PendingWritesIndicator />
      </QueryClientProvider>
    );
    expect(within(pending.container).getByRole("listitem").querySelector("span")).toHaveTextContent(
      /^Not confirmed: .* taken off this ask — it may have been saved\. Dispatch's last answer: "not yours to unfollow"\. A Retry can make this change a second time/u
    );
    pending.unmount();

    page.rerender({ followers: [] });
    expect(screen.getByRole("alert")).toHaveTextContent(
      "Dispatch has not confirmed the unfollow: it may have been made."
    );
    expect(within(screen.getByRole("alert")).getByRole("button", { name: "Retry" })).toBeVisible();
  } finally {
    realClock();
    page.unmount();
    page.queryClient.clear();
  }
});

test.each(["Unfollow", "Unsubscribe"] as const)(
  "AskRecipients stays while the Retry of a refused %s of its last agent is out, and goes once it is taken",
  async (action) => {
    const refused = Promise.withResolvers<void>();
    const retried = Promise.withResolvers<void>();
    let sends = 0;
    const send = () => {
      sends += 1;
      return (sends === 1 ? refused : retried).promise;
    };
    const unsubscribeIssueSession = spyOn(api, "unsubscribeIssueSession").mockImplementation(send);
    const page = await renderRecipients({
      removeFollower: send,
      subscribers: action === "Unfollow" ? [] : [subscriber("b0b0b0b0b0b0b0b0", "Platform PO")],
    });
    const recipients = () => screen.queryByRole("region", { name: "Recipients" });
    try {
      if (action === "Unfollow") await unfollowFirst(page.user, true);
      else await unsubscribePlatformPo(page.user);
      await act(async () =>
        refused.reject(new ApiError(409, { code: "NOT_REMOVABLE", error: "refused" }))
      );
      page.getIssueSubscribers.mockResolvedValue({ rows: [] });
      page.rerender({ followers: [] });
      await act(() => page.queryClient.invalidateQueries({ queryKey: ["subscribers"] }));
      fireEvent.click(within(screen.getByRole("alert")).getByRole("button", { name: "Retry" }));
      await tick(1_000);
      expect(sends).toBe(2);
      expect(recipients()).toBeInTheDocument();

      await act(async () => retried.resolve());
      await tick(1_000);
      expect(recipients()).not.toBeInTheDocument();
    } finally {
      realClock();
      page.unmount();
      page.queryClient.clear();
      unsubscribeIssueSession.mockRestore();
    }
  }
);

test("AskRecipients goes with its last agent though an older unfollow was refused, since it draws the newest press alone", async () => {
  const [first, second] = followers;
  if (first === undefined || second === undefined) throw new Error("the fixture has two followers");
  const refused = Promise.withResolvers<void>();
  const page = await renderRecipients({
    removeFollower: (_askId, sessionId) =>
      sessionId === first.session_id ? refused.promise : Promise.resolve(),
  });
  const recipients = () => screen.queryByRole("region", { name: "Recipients" });
  try {
    await unfollowFirst(page.user, true);
    await act(async () =>
      refused.reject(new ApiError(409, { code: "NOT_REMOVABLE", error: "refused" }))
    );
    page.rerender({ followers: [second] });
    expect(screen.getByRole("alert")).toHaveTextContent("Could not unfollow.");
    realClock();

    await unfollowFirst(page.user, true);
    await tick(1_000);
    page.rerender({ followers: [] });
    expect(recipients()).not.toBeInTheDocument();
  } finally {
    realClock();
    page.unmount();
    page.queryClient.clear();
  }
});

test("AskRecipients says that it unfollows the pressed follower alone, and takes no press on another meanwhile", async () => {
  const held = Promise.withResolvers<void>();
  const page = await renderRecipients({ removeFollower: () => held.promise });
  try {
    await unfollowFirst(page.user, false);
    const followers = within(screen.getByRole("list", { name: "Followers" }));
    expect(await followers.findByRole("button", { name: "Unfollowing…" })).toHaveAttribute(
      "aria-disabled",
      "true"
    );
    for (const other of followers.getAllByRole("button", { name: "Unfollow" })) {
      expect(other).toHaveAttribute("aria-disabled", "true");
    }
  } finally {
    await act(async () => held.resolve());
    page.unmount();
  }
});

test("AskRecipients takes an unfollow answered FOLLOWER_NOT_FOUND as the unfollow done", async () => {
  const page = await renderRecipients({
    removeFollower: () =>
      Promise.reject(new ApiError(404, { code: "FOLLOWER_NOT_FOUND", error: "not a follower" })),
  });
  const invalidated: unknown[] = [];
  const original = page.queryClient.invalidateQueries.bind(page.queryClient);
  page.queryClient.invalidateQueries = (filters, ...rest) => {
    invalidated.push(filters?.queryKey);
    return original(filters, ...rest);
  };
  try {
    await unfollowFirst(page.user, false);
    await waitFor(() => expect(invalidated).toContainEqual(["ask-thread", "ask-1"]));
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  } finally {
    page.unmount();
  }
});

test("AskRecipients says that an unfollow of a question that is gone was refused", async () => {
  const page = await renderRecipients({
    removeFollower: () =>
      Promise.reject(new ApiError(404, { code: "ASK_NOT_FOUND", error: "ask not found" })),
  });
  try {
    await unfollowFirst(page.user, false);
    const alert = await screen.findByRole("alert");
    expect(alert.querySelector("p")?.textContent).toBe("Could not unfollow.");
    expect(within(alert).getByRole("button", { name: "Retry" })).toBeInTheDocument();
  } finally {
    page.unmount();
  }
});

test("AskRecipients and Pending changes take a Retry answered FOLLOWER_NOT_FOUND as the unfollow done, also after a reload", async () => {
  const refusedWith = (code: string, status: number) => async () =>
    Response.json({ code, error: "refused" }, { status });
  const network = globalThis.fetch;
  let answer = refusedWith("SESSION_SCOPE", 403);
  const answered = (input: string | URL | Request, init?: RequestInit): Promise<Response> =>
    init?.method === "DELETE" ? answer() : network(input, init);
  const fetched = spyOn(globalThis, "fetch").mockImplementation(answered as typeof fetch);
  const open = () =>
    renderRecipients({
      client: signedInClient(),
      removeFollower: (askId, sessionId, bounds) => api.removeAskFollower(askId, sessionId, bounds),
    });
  let page = await open();
  try {
    await unfollowFirst(page.user, false);
    expect(await screen.findByRole("alert")).toHaveTextContent("Could not unfollow.");

    reloadKeepingWrites(() => page.unmount());
    page = await open();
    act(() => writesOf(page.queryClient).resume("alice"));
    expect(screen.getByRole("alert")).toHaveTextContent("Could not unfollow.");

    answer = refusedWith("FOLLOWER_NOT_FOUND", 404);
    act(() => within(screen.getByRole("alert")).getByRole("button", { name: "Retry" }).click());
    await waitFor(() => expect(screen.queryByRole("alert")).not.toBeInTheDocument());
    expect(writesOf(page.queryClient).rows()).toEqual([]);
  } finally {
    page.unmount();
    fetched.mockRestore();
  }
});

test("AskRecipients and Pending changes keep an unfollow that got no answer when its repeat says the question is gone, also after a reload", async () => {
  let sends = 0;
  const open = () =>
    renderRecipients({
      client: signedInClient(),
      removeFollower: (askId, sessionId, bounds) => {
        bounds.sent?.(askFollowerRequest(askId, sessionId));
        sends += 1;
        return Promise.reject(
          sends === 1
            ? new NetworkError("/api/v1/asks/ask-1", new TypeError("Failed to fetch"))
            : refusedNamingNoKey(404, "ASK_NOT_FOUND", "ask not found")
        );
      },
    });
  const network = globalThis.fetch;
  let code = "ASK_NOT_FOUND";
  let retries = 0;
  const answered = async (input: string | URL | Request, init?: RequestInit): Promise<Response> => {
    if (init?.method !== "DELETE") return network(input, init);
    retries += 1;
    return Response.json({ code, error: "not found" }, { status: 404 });
  };
  const fetched = spyOn(globalThis, "fetch").mockImplementation(answered as typeof fetch);
  const unconfirmed = () =>
    expect(screen.getByRole("alert")).toHaveTextContent(
      "Dispatch has not confirmed the unfollow: it may have been made."
    );
  const retry = () =>
    act(() => within(screen.getByRole("alert")).getByRole("button", { name: "Retry" }).click());
  let page = await open();
  try {
    await unfollowFirst(page.user, true);
    try {
      await tick(5_000);
      expect(sends).toBe(2);
      unconfirmed();
    } finally {
      realClock();
    }

    reloadKeepingWrites(() => page.unmount());
    page = await open();
    act(() => writesOf(page.queryClient).resume("alice"));
    unconfirmed();
    retry();
    await waitFor(() => {
      expect(retries).toBe(1);
      expect(writesOf(page.queryClient).rows()).toMatchObject([{ status: "refused" }]);
    });
    unconfirmed();

    code = "FOLLOWER_NOT_FOUND";
    retry();
    await waitFor(() => expect(screen.queryByRole("alert")).not.toBeInTheDocument());
    expect(writesOf(page.queryClient).rows()).toEqual([]);
  } finally {
    page.unmount();
    fetched.mockRestore();
  }
});

test("AskRecipients holds no button of another ask while an unfollow of the ask before it is out", async () => {
  const held = Promise.withResolvers<void>();
  const page = await renderRecipients({ removeFollower: () => held.promise });
  const buttons = () =>
    within(screen.getByRole("list", { name: "Followers" })).getAllByRole("button");
  try {
    await unfollowFirst(page.user, false);
    await waitFor(() => expect(buttons()[1]).toHaveAttribute("aria-disabled", "true"));
    page.rerender({ askId: "ask-2" });
    await waitFor(() => {
      for (const button of buttons()) {
        expect(button).toHaveTextContent("Unfollow");
        expect(button).not.toHaveAttribute("aria-disabled", "true");
      }
    });
    page.rerender({ askId: "ask-1" });
    await waitFor(() => expect(buttons()[0]).toHaveTextContent("Unfollowing…"));
  } finally {
    await act(async () => held.resolve());
    page.unmount();
  }
});

test("AskRecipients closes an open dialog when it draws another ask or its ask moves, so a Confirm reaches only what it was read on", async () => {
  const page = await renderRecipients({
    subscribers: [subscriber("b0b0b0b0b0b0b0b0", "Platform PO")],
  });
  try {
    for (const [list, press] of [
      ["Followers", "Unfollow"],
      ["Via issue subscription", "Unsubscribe"],
    ] as const) {
      const rows = await screen.findByRole("list", { name: list });
      await page.user.click(within(rows).getAllByRole("button", { name: press })[0] as HTMLElement);
      expect(screen.getByRole("dialog", { name: press })).toBeInTheDocument();
      page.rerender({ askId: "ask-2", owner: { artifact_id: null, issue_key: "CORE-2" } });
      expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
      page.rerender({ askId: "ask-1", owner: { artifact_id: null, issue_key: "CORE-1" } });
      expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    }
    const rows = await screen.findByRole("list", { name: "Via issue subscription" });
    await page.user.click(within(rows).getByRole("button", { name: "Unsubscribe" }));
    page.rerender({ owner: { artifact_id: null, issue_key: "CORE-2" } });
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
  } finally {
    page.unmount();
    page.queryClient.clear();
  }
});

async function retryTheRefusal(queryClient: QueryClient) {
  fireEvent.click(within(screen.getByRole("alert")).getByRole("button", { name: "Retry" }));
  await tick(1_000);
  await onRealTurns(() => queryClient.isMutating() === 0, "the Retry's read");
}

test("AskRecipients says what became of an unfollow only on the ask it was pressed on, and retries it there", async () => {
  const removeFollower = mock((_askId: string, _sessionId: string, _bounds: WriteBounds) =>
    Promise.reject<void>(new NetworkError("/api/v1/asks/ask-1", new TypeError("Failed to fetch")))
  );
  const page = await renderRecipients({ removeFollower });
  try {
    await unfollowFirst(page.user, true);
    await stopTheLateWrite(page.queryClient);
    const stoppedKey = removeFollower.mock.calls[0]?.[2].key;
    const stopped = removeFollower.mock.calls.length;

    page.rerender({ askId: "ask-2" });
    expect(screen.queryByRole("alert")).toBeNull();
    page.rerender({ askId: "ask-1" });
    removeFollower.mockImplementation(async () => {});
    await retryTheRefusal(page.queryClient);

    expect(removeFollower).toHaveBeenCalledTimes(stopped + 1);
    const again = removeFollower.mock.calls.at(-1);
    expect(again?.[0]).toBe("ask-1");
    expect(again?.[1]).toBe("0123456789abcdef");
    expect(again?.[2].key).toBe(stoppedKey);
  } finally {
    realClock();
    page.unmount();
    page.queryClient.clear();
  }
});

test("AskRecipients says what became of an unsubscribe only on an ask of the issue it was pressed on, and retries it there", async () => {
  const unsubscribeIssueSession = spyOn(api, "unsubscribeIssueSession").mockRejectedValue(
    new NetworkError("/api/v1/issues/CORE-1/subscribers", new TypeError("Failed to fetch"))
  );
  const page = await renderRecipients({
    subscribers: [subscriber("b0b0b0b0b0b0b0b0", "Platform PO")],
  });
  try {
    await unsubscribePlatformPo(page.user);
    await stopTheLateWrite(page.queryClient);
    const stoppedKey = unsubscribeIssueSession.mock.calls[0]?.[2].key;
    const stopped = unsubscribeIssueSession.mock.calls.length;

    page.rerender({ askId: "ask-2", owner: { artifact_id: null, issue_key: "CORE-2" } });
    expect(screen.queryByRole("alert")).toBeNull();
    page.rerender({ askId: "ask-1", owner: { artifact_id: null, issue_key: "CORE-1" } });
    unsubscribeIssueSession.mockResolvedValue(undefined);
    await retryTheRefusal(page.queryClient);

    expect(unsubscribeIssueSession).toHaveBeenCalledTimes(stopped + 1);
    const again = unsubscribeIssueSession.mock.calls.at(-1);
    expect(again?.[0]).toBe("CORE-1");
    expect(again?.[1]).toBe("b0b0b0b0b0b0b0b0");
    expect(again?.[2].key).toBe(stoppedKey);
  } finally {
    realClock();
    page.unmount();
    page.queryClient.clear();
    unsubscribeIssueSession.mockRestore();
  }
});

test("Stop trying pressed by key on an unfollow that then lands keeps the focus on its Unfollow while the ask is read, and hands it to the page when that follower goes", async () => {
  const [, second] = followers;
  if (second === undefined) throw new Error("the fixture has two followers");
  const removed = Promise.withResolvers<void>();
  const readAgain = Promise.withResolvers<readonly AskFollower[]>();
  const page = await renderRecipients({ removeFollower: () => removed.promise });
  const thread = new QueryObserver(page.queryClient, {
    initialData: followers as readonly AskFollower[],
    queryFn: () => readAgain.promise,
    queryKey: ["ask-thread", "ask-1"],
    staleTime: Number.POSITIVE_INFINITY,
  });
  const stopReading = thread.subscribe(() => undefined);
  const pending = render(
    <QueryClientProvider client={page.queryClient}>
      <main id="main-content" tabIndex={-1} />
      <PendingWritesIndicator />
    </QueryClientProvider>
  );
  const recipients = within(screen.getByRole("region", { name: "Recipients" }));
  try {
    const [unfollow] = recipients.getAllByRole("button", { name: "Unfollow" });
    act(() => unfollow?.focus());
    await page.user.keyboard("{Enter}");
    const confirm = within(screen.getByRole("dialog")).getByRole("button", { name: "Confirm" });
    jest.useFakeTimers();
    const user = userOnFakeClock();
    act(() => confirm.focus());
    await user.keyboard("{Enter}");
    await tick(SEND_DEADLINE_MS);
    act(() => within(pending.container).getByRole("button", { name: "Stop trying" }).focus());
    await user.keyboard("{Enter}");
    await act(async () => removed.resolve());
    await tick(1_000);
    expect(screen.queryByTestId("pending-writes")).not.toBeInTheDocument();
    expect(unfollow).toHaveFocus();

    await act(async () => readAgain.resolve([second]));
    page.rerender({ followers: [second] });
    await tick(1_000);
    expect(unfollow).not.toBeInTheDocument();
    expect(screen.getByRole("main")).toHaveFocus();
  } finally {
    realClock();
    stopReading();
    pending.unmount();
    page.unmount();
    page.queryClient.clear();
  }
});
