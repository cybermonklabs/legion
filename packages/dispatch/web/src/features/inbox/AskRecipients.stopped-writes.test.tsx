import { beforeAll, expect, jest, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";

import { agentsPage } from "../../__tests__/fake-answers/agents";
import { whoami } from "../../__tests__/fake-answers/auth";
import { onRealTurns, realClock, tick } from "../../__tests__/fake-clock";
import { failTransport, received, serve } from "../../__tests__/fake-server";
import { emptyPage } from "../../__tests__/network";
import { stopTheLateWrite } from "../../__tests__/stop-late-write";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, api } from "../../api/client";
import type { Subscriber } from "../../api/types";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { AskRecipients, type AskRecipientsProps } from "./AskRecipients";
import { followers, renderRecipients, subscriber } from "./ask-recipients-fixture";

// The rows draw through the shared renderer, whose Markdown engine loads lazily, and they run in
// random order, so the file loads the engine before its first row, whichever row that is.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

// An unfollow or an unsubscribe the reader stopped, and one made again that Dispatch answers
// `404`: what the recipients say of each, and what a stopped one's Retry is of once the card
// moves to another ask.

/** Presses the first follower's Unfollow and the dialog's Confirm, the Confirm on the held clock
 *  when `held`. */
async function unfollowFirst(user: UserEvent, held: boolean) {
  const section = screen.getByRole("region", { name: "Recipients" });
  await user.click(within(section).getAllByRole("button", { name: "Unfollow" })[0] as HTMLElement);
  const confirm = within(screen.getByRole("dialog")).getByRole("button", { name: "Confirm" });
  if (held) jest.useFakeTimers();
  await (held ? userOnFakeClock() : user).click(confirm);
}

/** Presses Platform PO's Unsubscribe and the dialog's Confirm, the Confirm on the held clock
 *  when `held`. */
async function unsubscribePlatformPo(user: UserEvent, held: boolean) {
  const section = screen.getByRole("region", { name: "Recipients" });
  const viaIssue = await within(section).findByRole("list", { name: "Via issue subscription" });
  await user.click(within(viaIssue).getByRole("button", { name: "Unsubscribe" }));
  const dialog = screen.getByRole("dialog", { name: "Unsubscribe" });
  if (held) jest.useFakeTimers();
  await (held ? userOnFakeClock() : user).click(
    within(dialog).getByRole("button", { name: "Confirm" })
  );
}

/** Renders `<AskRecipients>` with every read and write served by the fake server. */
async function renderServedRecipients({
  props = {},
  subscribers = [],
}: {
  props?: Partial<AskRecipientsProps>;
  subscribers?: Subscriber[];
} = {}) {
  serve("get", "/auth/whoami", whoami({ login: "alice" }));
  serve("get", "/api/v2/agents", agentsPage());
  serve("get", "/api/v2/issues/{key}/subscribers", {
    ...emptyPage,
    items: subscribers,
    total: subscribers.length,
  });
  serve("get", "/api/v2/artifacts/{id}/subscribers", {
    ...emptyPage,
    items: subscribers,
    total: subscribers.length,
  });
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  queryClient.setQueryData(["whoami"], { kind: "user", login: "alice" });
  const recipients = (drawn: Partial<AskRecipientsProps>) => (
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
          {...drawn}
        />
      </QueryClientProvider>
    </MemoryRouter>
  );
  const view = render(recipients(props));
  const user = userEvent.setup();
  await user.click(screen.getByRole("button", { name: /^Reaches/ }));
  return {
    queryClient,
    rerender: (next: Partial<AskRecipientsProps>) =>
      view.rerender(recipients({ ...props, ...next })),
    unmount: () => view.unmount(),
    user,
  };
}

// An unfollow or an unsubscribe the reader stopped may have been made: the card says so, and
// that its Retry asks again under the same key, which the `DELETE` goes under as every write does.
test("AskRecipients says an unfollow the reader stopped may have been made, not that it failed", async () => {
  failTransport("delete", "/api/v2/asks/{id}/followers/{session_id}", "failed fetch");
  const page = await renderServedRecipients();
  try {
    await unfollowFirst(page.user, true);
    await stopTheLateWrite(page.queryClient);
    // The alert's paragraph, without its Retry button's name.
    expect(screen.getByRole("alert").querySelector("p")?.textContent).toBe(
      "Dispatch has not confirmed the unfollow: it may have been made. Retry asks again under the same key, so it is made at most once if you retry within 24 hours of the first try. After that Dispatch no longer knows the key: a Retry is a new write and may be made twice."
    );
  } finally {
    realClock();
    page.unmount();
    page.queryClient.clear();
  }
});

test("AskRecipients says an unsubscribe the reader stopped may have been made, not that it failed", async () => {
  failTransport("delete", "/api/v2/issues/{key}/subscribers/{session_id}", "failed fetch");
  const page = await renderServedRecipients({
    subscribers: [subscriber("b0b0b0b0b0b0b0b0", "Platform PO")],
  });
  try {
    await unsubscribePlatformPo(page.user, true);
    await stopTheLateWrite(page.queryClient);
    expect(screen.getByRole("alert").querySelector("p")?.textContent).toBe(
      "Dispatch has not confirmed the unsubscribe: it may have been made. Retry asks again under the same key, so it is made at most once if you retry within 24 hours of the first try. After that Dispatch no longer knows the key: a Retry is a new write and may be made twice."
    );
  } finally {
    realClock();
    page.unmount();
    page.queryClient.clear();
  }
});

// A `DELETE` sends no key, so one made again after an unfollow or an unsubscribe that landed
// finds the session off the ask already and is answered `404`: the change done, which the card
// takes as it takes a `204`, reading again what it changed, not as a refusal.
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

test("AskRecipients takes an unsubscribe answered SUBSCRIBER_NOT_FOUND as the unsubscribe done", async () => {
  const unsubscribeIssueSession = spyOn(api, "unsubscribeIssueSession").mockRejectedValue(
    new ApiError(404, { code: "SUBSCRIBER_NOT_FOUND", error: "session is not subscribed" })
  );
  const page = await renderRecipients({
    subscribers: [subscriber("b0b0b0b0b0b0b0b0", "Platform PO")],
  });
  const invalidated: unknown[] = [];
  const original = page.queryClient.invalidateQueries.bind(page.queryClient);
  page.queryClient.invalidateQueries = (filters, ...rest) => {
    invalidated.push(filters?.queryKey);
    return original(filters, ...rest);
  };
  try {
    await unsubscribePlatformPo(page.user, false);
    await waitFor(() => expect(invalidated).toContainEqual(["subscribers", "CORE-1"]));
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  } finally {
    page.unmount();
    unsubscribeIssueSession.mockRestore();
  }
});

/** Presses the Retry of the card's one refusal, on the clock the case holds. */
async function retryTheRefusal() {
  await userOnFakeClock().click(
    within(screen.getByRole("alert")).getByRole("button", { name: "Retry" })
  );
  await tick(1_000);
}

// A host draws one card for one ask after another, and a stopped unfollow's refusal stays on the
// card as it moves. Its Retry is still that unfollow, so it takes the session off the ask it was
// pressed on, not off the one the card shows by then.
test("AskRecipients retries a stopped unfollow on the ask it was pressed on after the card moves to another ask", async () => {
  failTransport("delete", "/api/v2/asks/{id}/followers/{session_id}", "failed fetch");
  const page = await renderServedRecipients();
  try {
    await unfollowFirst(page.user, true);
    await stopTheLateWrite(page.queryClient);
    const before = received({
      method: "delete",
      route: "/api/v2/asks/{id}/followers/{session_id}",
    });
    const stoppedKey = before[0]?.idempotencyKey;
    expect(stoppedKey).toEqual(expect.any(String));
    const stopped = before.length;

    page.rerender({ askId: "ask-2" });
    serve("delete", "/api/v2/asks/{id}/followers/{session_id}", undefined);
    await retryTheRefusal();
    await onRealTurns(
      () =>
        received({ method: "delete", route: "/api/v2/asks/{id}/followers/{session_id}" }).length ===
          stopped + 1 && screen.queryByRole("alert") === null,
      "retried unfollow settled"
    );

    expect(screen.queryByRole("alert")).toBeNull();
    const after = received({ method: "delete", route: "/api/v2/asks/{id}/followers/{session_id}" });
    expect(after).toHaveLength(stopped + 1);
    expect(after.at(-1)).toEqual(
      expect.objectContaining({
        idempotencyKey: stoppedKey,
        params: { id: "ask-1", session_id: "0123456789abcdef" },
      })
    );
  } finally {
    realClock();
    page.unmount();
    page.queryClient.clear();
  }
});

// So does an unsubscribe: its Retry takes the session off the subscription of the ask it was
// pressed on, the first issue's, not off that of the issue whose ask the card shows by then.
test("AskRecipients retries a stopped unsubscribe on the issue it was pressed on after the card moves to another issue's ask", async () => {
  failTransport("delete", "/api/v2/issues/{key}/subscribers/{session_id}", "failed fetch");
  const page = await renderServedRecipients({
    subscribers: [subscriber("b0b0b0b0b0b0b0b0", "Platform PO")],
  });
  try {
    await unsubscribePlatformPo(page.user, true);
    await stopTheLateWrite(page.queryClient);
    const before = received({
      method: "delete",
      route: "/api/v2/issues/{key}/subscribers/{session_id}",
    });
    const stoppedKey = before[0]?.idempotencyKey;
    expect(stoppedKey).toEqual(expect.any(String));
    const stopped = before.length;

    page.rerender({ askId: "ask-2", owner: { artifact_id: null, issue_key: "CORE-2" } });
    serve("delete", "/api/v2/issues/{key}/subscribers/{session_id}", undefined);
    await retryTheRefusal();
    await onRealTurns(
      () =>
        received({
          method: "delete",
          route: "/api/v2/issues/{key}/subscribers/{session_id}",
        }).length ===
          stopped + 1 && screen.queryByRole("alert") === null,
      "retried unsubscribe settled"
    );

    expect(screen.queryByRole("alert")).toBeNull();
    const after = received({
      method: "delete",
      route: "/api/v2/issues/{key}/subscribers/{session_id}",
    });
    expect(after).toHaveLength(stopped + 1);
    expect(after.at(-1)).toEqual(
      expect.objectContaining({
        idempotencyKey: stoppedKey,
        params: { key: "CORE-1", session_id: "b0b0b0b0b0b0b0b0" },
      })
    );
  } finally {
    realClock();
    page.unmount();
    page.queryClient.clear();
  }
});
