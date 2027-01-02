import { beforeAll, expect, jest, spyOn, test } from "bun:test";
import { IDEMPOTENCY_KEY_TTL_MS } from "@legion/contracts/dispatch-api-constants";
import { IDEMPOTENCY_KEY_REUSED } from "@legion/contracts/dispatch-api-limits";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { createElement, type ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { countEngineParses, displayTree, type EngineParses } from "../../__tests__/display-trees";
import { onFakeClock, settle, tick } from "../../__tests__/fake-clock";
import {
  keptTab,
  keyMinted,
  memoryFiles,
  pressedLongAgo,
} from "../../__tests__/kept-sends-harness";
import { installRefusingCloses } from "../../__tests__/refusing-closes-storage";
import { ApiError, api } from "../../api/client";
import type {
  BroadcastCreated,
  CreateBroadcastInput,
  Message,
  MessageDelivery,
} from "../../api/types";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { FIRST_BACKOFF_MS, SEND_DEADLINE_MS, SendExpiredError } from "../writes/keyed-write";
import { replayLedgerIdle } from "../writes/replay-ledger";
import { Writes, writesOf } from "../writes/write-store";
import { EARLIER_TRY_KEPT_TEXT } from "../writes/write-words";
import { BroadcastSends, useBroadcastQueue } from "./BroadcastSends";
import {
  type BroadcastSend,
  type BroadcastSendRow,
  broadcastRows,
  enqueueBroadcast,
} from "./broadcast-queue";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

function press(body: string, key: string): BroadcastSend {
  return {
    input: { body, delivery: "btw", session_ids: ["planner-session"] },
    key,
    picked: false,
    selected: ["planner-session"],
  };
}

function recipient(input: CreateBroadcastInput, state: MessageDelivery["state"]) {
  return {
    message: {
      author: { id: "alice", kind: "user" },
      body: input.body,
      created_at: "2026-10-25T00:00:00Z",
      deliveries: [
        {
          attempt: 1,
          created_at: "2026-10-25T00:00:00Z",
          delivery: input.delivery,
          envelope_id: null,
          error: null,
          message_id: "message-1",
          reply_id: null,
          session_id: "planner-session",
          state,
        },
      ],
      id: "message-1",
      in_reply_to: null,
      issue_key: null,
      target: "session:planner-session",
    } as Message,
    replies: [],
    session_id: "planner-session",
  };
}

function created(
  input: CreateBroadcastInput,
  state: MessageDelivery["state"] = "sent"
): BroadcastCreated {
  return {
    author: { id: "alice", kind: "user" },
    body: input.body,
    created_at: "2026-10-25T00:00:00Z",
    delivery: input.delivery,
    excluded: [],
    id: `broadcast-${input.body}`,
    recipients: [recipient(input, state)],
  };
}

function signedIn(login = "alice"): QueryClient {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login });
  return client;
}

test("broadcasts go in press order, survive a reload, and a made one is kept no longer", async () => {
  const tab = keptTab();
  const first = Promise.withResolvers<BroadcastCreated>();
  const createBroadcast = spyOn(api, "createBroadcast").mockReturnValueOnce(first.promise);
  const send = spyOn(api, "send").mockImplementation(async (request) => {
    const input = request.body as CreateBroadcastInput;
    return created(input) as never;
  });
  const before = new Writes(signedIn(), tab.page(), memoryFiles());
  try {
    enqueueBroadcast(before, press("First.", "key-1"));
    enqueueBroadcast(before, press("Second.", "key-2"));
    await settle();
    expect(createBroadcast).toHaveBeenCalledTimes(1);
    expect(broadcastRows(before.rows()).map((row) => row.status)).toEqual(["queued", "sending"]);
    expect(tab.kept("key-2")).toMatchObject({ kind: "broadcast", state: { status: "queued" } });

    const after = new Writes(signedIn(), tab.page(), memoryFiles());
    after.resume("alice");
    await settle();
    expect(send.mock.calls.map(([, bounds]) => bounds?.key)).toEqual(["key-1", "key-2"]);
    expect(createBroadcast.mock.calls.slice(1).map(([, bounds]) => bounds.key)).toEqual([
      "key-1",
      "key-2",
    ]);
    await waitFor(() =>
      expect(broadcastRows(after.rows()).map((row) => row.status)).toEqual(["sent", "sent"])
    );
    expect(tab.kept("key-1")).toBeUndefined();
  } finally {
    createBroadcast.mockRestore();
    send.mockRestore();
    tab.close();
  }
});

test("a broadcast answered KEY_COMMITTED leaves the strip as made", async () => {
  const client = signedIn();
  const invalidate = spyOn(client, "invalidateQueries");
  const createBroadcast = spyOn(api, "createBroadcast").mockRejectedValueOnce(
    new ApiError(409, { code: "KEY_COMMITTED", error: "made" })
  );
  const writes = new Writes(client, keptTab().page(), memoryFiles());
  try {
    enqueueBroadcast(writes, press("First.", "key-1"));
    await waitFor(() => expect(broadcastRows(writes.rows())).toEqual([]));
    expect(invalidate).toHaveBeenCalledWith({ queryKey: ["broadcast"] });
  } finally {
    createBroadcast.mockRestore();
  }
});

test("a broadcast answered 201 with a recipient still delivering is made and delivering, then sent", async () => {
  const input = press("Ship it.", "key-1").input;
  const client = signedIn();
  const createBroadcast = spyOn(api, "createBroadcast").mockResolvedValueOnce(
    created(input, "pending")
  );
  const getBroadcast = spyOn(api, "getBroadcast").mockResolvedValue(created(input, "sent"));
  const writes = new Writes(client, keptTab().page(), memoryFiles());
  try {
    enqueueBroadcast(writes, press("Ship it.", "key-1"));
    await waitFor(() =>
      expect(broadcastRows(writes.rows()).map((row) => row.status)).toEqual(["sent"])
    );
    expect(createBroadcast).toHaveBeenCalledTimes(1);
    const view = render(
      createElement(
        QueryClientProvider,
        { client },
        createElement(
          MemoryRouter,
          null,
          createElement(BroadcastSends, {
            onDiscard: () => {},
            onRestore: () => {},
            onRetry: () => true,
            onStop: () => {},
            restoreRefusal: null,
            rows: broadcastRows(writes.rows()),
          })
        )
      )
    );
    try {
      expect(screen.getByRole("status").textContent).toContain("delivering to 1 agent");
      expect(screen.queryByRole("button", { name: "Stop trying" })).toBeNull();
      await act(async () => {
        await client.invalidateQueries({ queryKey: ["broadcast"] });
      });
      await waitFor(() => expect(screen.getByRole("status").textContent).toBe("Sent to 1 agent"));
    } finally {
      view.unmount();
    }
  } finally {
    createBroadcast.mockRestore();
    getBroadcast.mockRestore();
  }
});

test("a refused broadcast does not hold the line, and its Retry takes a new key", async () => {
  const createBroadcast = spyOn(api, "createBroadcast")
    .mockRejectedValueOnce(new ApiError(400, { code: "BROADCAST_INPUT", error: "too long" }))
    .mockImplementation(async (input) => created(input));
  const writes = new Writes(signedIn(), keptTab().page(), memoryFiles());
  try {
    enqueueBroadcast(writes, press("First.", "key-1"));
    enqueueBroadcast(writes, press("Second.", "key-2"));
    await waitFor(() =>
      expect(broadcastRows(writes.rows()).map((row) => row.status)).toEqual(["sent", "failed"])
    );
    const failed = broadcastRows(writes.rows()).find((row) => row.status === "failed");
    writes.retry(failed?.id ?? 0);
    await waitFor(() =>
      expect(broadcastRows(writes.rows()).map((row) => row.status)).toEqual(["sent", "sent"])
    );
    const keys = createBroadcast.mock.calls.map(([, bounds]) => bounds.key);
    expect(keys.slice(0, 2)).toEqual(["key-1", "key-2"]);
    expect(keys[2]).not.toBe("key-1");
    expect(broadcastRows(writes.rows()).map((row) => row.send.input.body)).toEqual([
      "Second.",
      "First.",
    ]);
  } finally {
    createBroadcast.mockRestore();
  }
});

function QueuedSends(): ReactNode {
  const queue = useBroadcastQueue(false);
  return createElement(BroadcastSends, {
    onDiscard: queue.dismiss,
    onRestore: () => {},
    onRetry: queue.retry,
    onStop: queue.stop,
    restoreRefusal: null,
    rows: queue.rows,
  });
}

test.each([
  ["recorded", false],
  ["refused", true],
] as const)(
  "a refused broadcast's Retry whose earlier key's close is %s takes a new key only once that key is closed, and otherwise says on its row that the earlier try is kept",
  async (_how, refuse) => {
    const user = userEvent.setup();
    const createBroadcast = spyOn(api, "createBroadcast")
      .mockRejectedValueOnce(new ApiError(400, { code: "BROADCAST_INPUT", error: "too long" }))
      .mockImplementation(() => Promise.withResolvers<never>().promise);
    const client = signedIn();
    const writes = writesOf(client);
    const view = render(
      createElement(
        QueryClientProvider,
        { client },
        createElement(MemoryRouter, null, createElement(QueuedSends))
      )
    );
    let restore = () => {};
    try {
      act(() => enqueueBroadcast(writes, press("First.", "key-1")));
      await screen.findByText(/^Could not send to 1 agent/);
      if (refuse) restore = installRefusingCloses();
      await user.click(screen.getByRole("button", { name: "Retry" }));
      await settle();
      expect({
        calls: createBroadcast.mock.calls.length,
        kept: screen.queryByText(EARLIER_TRY_KEPT_TEXT) !== null,
      }).toEqual(refuse ? { calls: 1, kept: true } : { calls: 2, kept: false });
      if (!refuse) return;
      restore();
      restore = () => {};
      await user.click(screen.getByRole("button", { name: "Retry" }));
      await waitFor(() => expect(createBroadcast).toHaveBeenCalledTimes(2));
      expect({
        kept: screen.queryByText(EARLIER_TRY_KEPT_TEXT) !== null,
        newKey: createBroadcast.mock.calls[1]?.[1].key !== "key-1",
      }).toEqual({ kept: false, newKey: true });
    } finally {
      restore();
      view.unmount();
      createBroadcast.mockRestore();
      writes.clear();
    }
  }
);

test("the words that a broadcast's Retry kept the earlier try give way to the refusal of a later Retry made elsewhere", async () => {
  const user = userEvent.setup();
  const createBroadcast = spyOn(api, "createBroadcast")
    .mockRejectedValueOnce(new ApiError(400, { code: "BROADCAST_INPUT", error: "too long" }))
    .mockRejectedValueOnce(new ApiError(400, { code: "BROADCAST_INPUT", error: "still too long" }));
  const client = signedIn();
  const writes = writesOf(client);
  const view = render(
    createElement(
      QueryClientProvider,
      { client },
      createElement(MemoryRouter, null, createElement(QueuedSends))
    )
  );
  let restore = () => {};
  try {
    act(() => enqueueBroadcast(writes, press("First.", "key-1")));
    await screen.findByText("Could not send to 1 agent: too long");
    restore = installRefusingCloses();
    await user.click(screen.getByRole("button", { name: "Retry" }));
    await settle();
    expect(screen.queryByText(EARLIER_TRY_KEPT_TEXT)).not.toBeNull();
    restore();
    restore = () => {};
    const [row] = writes.rows();
    act(() => {
      if (row !== undefined) writes.retry(row.id);
    });
    await screen.findByText("Could not send to 1 agent: still too long");
    expect({
      calls: createBroadcast.mock.calls.length,
      kept: screen.queryByText(EARLIER_TRY_KEPT_TEXT) !== null,
    }).toEqual({ calls: 2, kept: false });
  } finally {
    restore();
    view.unmount();
    createBroadcast.mockRestore();
    writes.clear();
  }
});

test("a broadcast held for a sign-out in another tab says so, and goes on once released", async () => {
  const first = Promise.withResolvers<BroadcastCreated>();
  const createBroadcast = spyOn(api, "createBroadcast")
    .mockReturnValueOnce(first.promise)
    .mockImplementation(async (input) => created(input));
  const client = signedIn();
  const writes = new Writes(client, keptTab().page(), memoryFiles());
  const strip = () =>
    render(
      createElement(
        QueryClientProvider,
        { client },
        createElement(
          MemoryRouter,
          null,
          createElement(BroadcastSends, {
            onDiscard: () => {},
            onRestore: () => {},
            onRetry: () => true,
            onStop: () => {},
            restoreRefusal: null,
            rows: broadcastRows(writes.rows()),
          })
        )
      )
    );
  try {
    enqueueBroadcast(writes, press("First.", "key-1"));
    enqueueBroadcast(writes, press("Second.", "key-2"));
    await settle();
    writes.holdFor("alice");
    first.reject(new ApiError(503, { code: "UNAVAILABLE", error: "down" }));
    await settle();
    expect(broadcastRows(writes.rows()).map((row) => row.signingOutElsewhere)).toEqual([
      true,
      true,
    ]);
    const held = strip();
    try {
      expect(screen.getAllByRole("status").map((status) => status.textContent)).toEqual([
        "Waiting for a sign-out in another tab: to 1 agent",
        "Waiting for a sign-out in another tab: to 1 agent",
      ]);
      expect(screen.queryByRole("button", { name: "Stop trying" })).toBeNull();
    } finally {
      held.unmount();
    }
    expect(createBroadcast).toHaveBeenCalledTimes(1);

    writes.release("alice");
    await waitFor(() =>
      expect(broadcastRows(writes.rows()).map((row) => row.status)).toEqual(["sent", "sent"])
    );
  } finally {
    createBroadcast.mockRestore();
  }
});

test("a broadcast whose key has run out says so, with Retry and Discard", async () => {
  await onFakeClock(async () => {
    const client = signedIn();
    const createBroadcast = spyOn(api, "createBroadcast").mockImplementation((input, bounds) => {
      bounds.sent?.({ body: input, method: "POST", path: "/api/v2/broadcasts" });
      return Promise.reject(
        new ApiError(503, { code: "UNAVAILABLE", error: "the server is down" })
      );
    });
    const writes = new Writes(client, keptTab().page(), memoryFiles());
    try {
      enqueueBroadcast(writes, press("Ship it.", keyMinted(Date.now() - IDEMPOTENCY_KEY_TTL_MS)));
      await settle();
      jest.advanceTimersByTime(FIRST_BACKOFF_MS);
      await settle();
      expect(broadcastRows(writes.rows()).map((row) => row.status)).toEqual(["failed"]);
      expect(createBroadcast).toHaveBeenCalledTimes(1);
      const view = render(
        createElement(
          QueryClientProvider,
          { client },
          createElement(
            MemoryRouter,
            null,
            createElement(BroadcastSends, {
              onDiscard: () => {},
              onRestore: () => {},
              onRetry: () => true,
              onStop: () => {},
              restoreRefusal: null,
              rows: broadcastRows(writes.rows()),
            })
          )
        )
      );
      try {
        expect(screen.getByRole("status").textContent).toBe(
          `Sending to 1 agent ended: ${new SendExpiredError().message}`
        );
        expect(screen.getByRole("button", { name: "Retry" })).toBeTruthy();
        expect(screen.getByRole("button", { name: "Discard" })).toBeTruthy();
      } finally {
        view.unmount();
      }
    } finally {
      createBroadcast.mockRestore();
    }
  });
});

test("unknown outcome: a broadcast a reload took up after its request went out offers Discard beside Retry and Restore draft", async () => {
  await onFakeClock(async () => {
    const tab = keptTab();
    const createBroadcast = spyOn(api, "createBroadcast").mockImplementation((input, bounds) => {
      bounds.sent?.({ body: input, method: "POST", path: "/api/v2/broadcasts" });
      return Promise.withResolvers<never>().promise;
    });
    const client = signedIn();
    try {
      enqueueBroadcast(
        new Writes(signedIn(), tab.page(), memoryFiles()),
        press("Ship it.", "key-1")
      );
      await settle();
      expect(tab.kept("key-1")).toMatchObject({ carried: "POST", sent: true });
      pressedLongAgo(tab, "key-1");

      const after = new Writes(client, tab.page(), memoryFiles());
      after.resume("alice");
      await settle();
      expect(createBroadcast).toHaveBeenCalledTimes(1);
      const view = render(
        createElement(
          QueryClientProvider,
          { client },
          createElement(
            MemoryRouter,
            null,
            createElement(BroadcastSends, {
              onDiscard: () => {},
              onRestore: () => {},
              onRetry: () => true,
              onStop: () => {},
              restoreRefusal: null,
              rows: broadcastRows(after.rows()),
            })
          )
        )
      );
      try {
        expect(screen.getByRole("status").textContent).toBe(
          "Stopped sending to 1 agent: Dispatch has not confirmed your message: it may have been " +
            "delivered. Retry sends it again. If you retry within 24 hours of the first try, " +
            "Dispatch keeps it only once. After 24 hours, a Retry is a new write, and it can be " +
            "delivered twice."
        );
        for (const name of ["Retry", "Restore draft", "Discard"]) {
          expect(screen.getByRole("button", { name })).toBeTruthy();
        }
      } finally {
        view.unmount();
      }
    } finally {
      createBroadcast.mockRestore();
      tab.close();
    }
  });
});

function shownStatus(
  client: QueryClient,
  writes: Writes
): { readonly discard: boolean; readonly status: string | null } {
  const view = render(
    createElement(
      QueryClientProvider,
      { client },
      createElement(
        MemoryRouter,
        null,
        createElement(BroadcastSends, {
          onDiscard: () => {},
          onRestore: () => {},
          onRetry: () => true,
          onStop: () => {},
          restoreRefusal: null,
          rows: broadcastRows(writes.rows()),
        })
      )
    )
  );
  try {
    expect(screen.getByText("Ship it.")).toBeTruthy();
    return {
      discard: screen.queryByRole("button", { name: "Discard" }) !== null,
      status: screen.getByRole("status").textContent,
    };
  } finally {
    view.unmount();
  }
}

test("a broadcast that an earlier build saved at /api/v1 goes to /api/v2 under its key, and says that it may be delivered when its key is used", async () => {
  await onFakeClock(async () => {
    const tab = keptTab();
    const createBroadcast = spyOn(api, "createBroadcast").mockImplementation((input, bounds) => {
      bounds.sent?.({ body: input, method: "POST", path: "/api/v1/broadcasts" });
      return Promise.withResolvers<never>().promise;
    });
    const send = spyOn(api, "send").mockRejectedValue(
      new ApiError(422, { code: IDEMPOTENCY_KEY_REUSED, error: "the key is another request's" })
    );
    const client = signedIn();
    try {
      const { input, ...pressed } = press("Ship it.", "key-1");
      enqueueBroadcast(new Writes(signedIn(), tab.page(), memoryFiles()), { input, ...pressed });
      await settle();

      const after = new Writes(client, tab.page(), memoryFiles());
      after.resume("alice");
      await settle();
      expect(send.mock.calls.map(([request, { key }]) => ({ key, request }))).toEqual([
        { key: "key-1", request: { body: input, method: "POST", path: "/api/v2/broadcasts" } },
      ]);
      expect(shownStatus(client, after)).toEqual({
        discard: true,
        status:
          "Sending to 1 agent ended: Dispatch has not confirmed your message: it may have been " +
          "delivered. Dispatch's last answer: \"the key is another request's\". With a Retry, it can be delivered twice.",
      });
    } finally {
      send.mockRestore();
      createBroadcast.mockRestore();
      tab.close();
    }
  });
});

test("a used key that an earlier build saved as a plain refusal says that the broadcast may be delivered, and its Retry keeps that", async () => {
  await onFakeClock(async () => {
    const tab = keptTab();
    const { input, key, picked, selected } = press("Ship it.", "key-1");
    tab.storage.setItem(
      `dispatch.write:${key}`,
      JSON.stringify({
        carried: "POST",
        detail: { input, picked, pressed: 1, selected },
        key,
        keyed: true,
        kind: "broadcast",
        label: "Broadcast to 1",
        login: "alice",
        made: "delivered",
        presentation: "composer",
        pressedAt: Date.now(),
        request: { body: input, method: "POST", path: "/api/v1/broadcasts" },
        sent: true,
        state: {
          refusal: {
            code: "KEY_REUSED",
            kind: "api",
            message: "the key is another request's",
            status: 422,
          },
          status: "refused",
        },
        target: "broadcast",
        version: 1,
      })
    );
    const send = spyOn(api, "send").mockReturnValue(Promise.withResolvers<never>().promise);
    const client = signedIn();
    try {
      const after = new Writes(client, tab.page(), memoryFiles());
      after.resume("alice");
      await settle();
      expect(send).not.toHaveBeenCalled();
      expect(shownStatus(client, after)).toEqual({
        discard: true,
        status:
          "Sending to 1 agent ended: Dispatch has not confirmed your message: it may have been " +
          "delivered. Dispatch's last answer: \"the key is another request's\". With a Retry, it can be delivered twice.",
      });

      after.retry(after.rows()[0]?.id ?? 0);
      await settle();
      const retried = after.rows()[0]?.key ?? "";
      expect(retried).not.toBe("key-1");
      expect(send.mock.calls.map(([{ path }, bounds]) => ({ key: bounds.key, path }))).toEqual([
        { key: retried, path: "/api/v2/broadcasts" },
      ]);
      expect(tab.kept(retried)).toMatchObject({ unseen: "elsewhere" });
    } finally {
      send.mockRestore();
      tab.close();
    }
  });
});

test("a broadcast refused because its page's build was retired goes once to /api/v2 under its key after a reload", async () => {
  await onFakeClock(async () => {
    const tab = keptTab();
    const createBroadcast = spyOn(api, "createBroadcast").mockImplementation((input, bounds) => {
      bounds.sent?.({ body: input, method: "POST", path: "/api/v2/broadcasts" });
      return Promise.reject(
        new ApiError(410, { code: "BUILD_RETIRED", error: "Reload this page" })
      );
    });
    const send = spyOn(api, "send").mockReturnValue(Promise.withResolvers<never>().promise);
    try {
      const { input, picked, selected } = press("Ship it.", "key-1");
      enqueueBroadcast(new Writes(signedIn(), tab.page(), memoryFiles()), {
        input,
        key: "key-1",
        picked,
        selected,
      });
      await settle();
      expect(tab.kept("key-1")).toMatchObject({
        request: { path: "/api/v2/broadcasts" },
        state: { refusal: { code: "BUILD_RETIRED", status: 410 }, status: "refused" },
      });
      const after = new Writes(signedIn(), tab.page(), memoryFiles());
      after.resume("alice");
      await replayLedgerIdle();
      await settle();
      expect(send.mock.calls.map(([{ path }, bounds]) => ({ key: bounds.key, path }))).toEqual([
        { key: "key-1", path: "/api/v2/broadcasts" },
      ]);
    } finally {
      send.mockRestore();
      createBroadcast.mockRestore();
      tab.close();
    }
  });
});

test("after a used key, a Retry that is late or stopped says that the broadcast can be delivered twice", async () => {
  await onFakeClock(async () => {
    let answer = new ApiError(422, {
      code: IDEMPOTENCY_KEY_REUSED,
      error: "the key is another request's",
    });
    const createBroadcast = spyOn(api, "createBroadcast").mockImplementation((input, bounds) => {
      bounds.sent?.({ body: input, method: "POST", path: "/api/v2/broadcasts" });
      return Promise.reject(answer);
    });
    const client = signedIn();
    const writes = new Writes(client, keptTab().page(), memoryFiles());
    try {
      enqueueBroadcast(writes, press("Ship it.", "key-1"));
      await settle();
      answer = new ApiError(503, { code: "UNAVAILABLE", error: "the server is down" });
      writes.retry(writes.rows()[0]?.id ?? 0);
      await tick(SEND_DEADLINE_MS);
      expect(shownStatus(client, writes)).toEqual({
        discard: false,
        status:
          "Still sending to 1 agent — Dispatch has not confirmed it yet. It keeps trying. " +
          "The broadcast can be delivered a second time if the first try was.",
      });

      writes.stop(writes.rows()[0]?.id ?? 0);
      await settle();
      expect(shownStatus(client, writes)).toEqual({
        discard: true,
        status:
          "Stopped sending to 1 agent: Dispatch has not confirmed your message: it may have been " +
          "delivered. With a Retry, it can be delivered twice.",
      });
    } finally {
      createBroadcast.mockRestore();
    }
  });
});

const nobody = () =>
  new ApiError(400, { code: "BROADCAST_EMPTY", error: "the broadcast reaches nobody" });

test.each([
  { answer: nobody, name: "refused", takenUp: 0 },
  {
    answer: () => new ApiError(429, { code: "RATE_LIMITED", error: "slow down" }, 60_000),
    name: "told to wait",
    takenUp: 1,
  },
])(
  "a broadcast that Dispatch $name in an earlier build is not said to be delivered after the update",
  async ({ answer, takenUp }) => {
    await onFakeClock(async () => {
      const tab = keptTab();
      const createBroadcast = spyOn(api, "createBroadcast").mockImplementation((input, bounds) => {
        bounds.sent?.({ body: input, method: "POST", path: "/api/v1/broadcasts" });
        return Promise.reject(answer());
      });
      const send = spyOn(api, "send").mockImplementation(() => Promise.reject(nobody()));
      const client = signedIn();
      try {
        const { input, ...pressed } = press("Ship it.", "key-1");
        enqueueBroadcast(new Writes(client, tab.page(), memoryFiles()), { input, ...pressed });
        await settle();

        const after = new Writes(client, tab.page(), memoryFiles());
        after.resume("alice");
        await settle();
        expect(send).toHaveBeenCalledTimes(takenUp);
        expect(shownStatus(client, after)).toEqual({
          discard: false,
          status: "Could not send to 1 agent: the broadcast reaches nobody",
        });

        after.retry(after.rows()[0]?.id ?? 0);
        await settle();
        expect(send.mock.calls.map(([request]) => request.path)).toEqual(
          Array(takenUp + 1).fill("/api/v2/broadcasts")
        );
      } finally {
        send.mockRestore();
        createBroadcast.mockRestore();
        tab.close();
      }
    });
  }
);

test("a restored draft whose key the address before /api/v2 took says that it may be delivered, also after a reload", async () => {
  await onFakeClock(async () => {
    const tab = keptTab();
    const createBroadcast = spyOn(api, "createBroadcast").mockImplementation((input, bounds) => {
      bounds.sent?.({ body: input, method: "POST", path: "/api/v2/broadcasts" });
      return Promise.reject(
        new ApiError(422, { code: IDEMPOTENCY_KEY_REUSED, error: "the key is another request's" })
      );
    });
    const client = signedIn();
    try {
      const before = new Writes(client, tab.page(), memoryFiles());
      enqueueBroadcast(before, press("Ship it.", "key-1"));
      await settle();
      const after = new Writes(client, tab.page(), memoryFiles());
      after.resume("alice");
      await settle();
      for (const writes of [before, after]) {
        expect(shownStatus(client, writes)).toEqual({
          discard: true,
          status:
            "Sending to 1 agent ended: Dispatch has not confirmed your message: it may have been " +
            "delivered. Dispatch's last answer: \"the key is another request's\". With a Retry, it can be delivered twice.",
        });
      }
    } finally {
      createBroadcast.mockRestore();
      tab.close();
    }
  });
});

test("a broadcast whose Retry under a new key a reload stopped says that another Retry can deliver it twice, and gives it no age", async () => {
  await onFakeClock(async () => {
    const tab = keptTab();
    const answers = [
      new ApiError(503, { code: "UNAVAILABLE", error: "the server is down" }),
      new ApiError(403, { code: "FORBIDDEN", error: "sign in" }, undefined, undefined, true),
    ];
    const createBroadcast = spyOn(api, "createBroadcast").mockImplementation((input, bounds) => {
      const answer = answers.shift();
      if (answer === undefined) return Promise.withResolvers<never>().promise;
      bounds.sent?.({ body: input, method: "POST", path: "/api/v2/broadcasts" });
      return Promise.reject(answer);
    });
    const client = signedIn();
    try {
      const before = new Writes(signedIn(), tab.page(), memoryFiles());
      enqueueBroadcast(before, press("Ship it.", keyMinted(Date.now())));
      await settle();
      jest.advanceTimersByTime(FIRST_BACKOFF_MS);
      await settle();
      const [refused] = before.rows();
      expect(refused?.status).toBe("refused");
      before.retry(refused?.id ?? 0);
      await settle();
      const key = before.rows()[0]?.key ?? "";
      expect(tab.kept(key)).toMatchObject({ carried: null, sent: false, unseen: "elsewhere" });
      pressedLongAgo(tab, key);

      const after = new Writes(client, tab.page(), memoryFiles());
      after.resume("alice");
      await settle();
      const view = render(
        createElement(
          QueryClientProvider,
          { client },
          createElement(
            MemoryRouter,
            null,
            createElement(BroadcastSends, {
              onDiscard: () => {},
              onRestore: () => {},
              onRetry: () => true,
              onStop: () => {},
              restoreRefusal: null,
              rows: broadcastRows(after.rows()),
            })
          )
        )
      );
      try {
        expect(screen.getByRole("status").textContent).toBe(
          "Stopped sending to 1 agent: Dispatch has not confirmed your message: it may have been " +
            "delivered. With a Retry, it can be delivered twice."
        );
      } finally {
        view.unmount();
      }
    } finally {
      createBroadcast.mockRestore();
      tab.close();
    }
  });
});

// If this test fails because it is brittle, delete it.
test("a made broadcast's row draws its answer's tree, and a refused one draws its draft", async () => {
  await warmMarkdownRenderer();
  const tree = displayTree("Made **one**, as stored.");
  const createBroadcast = spyOn(api, "createBroadcast")
    .mockImplementationOnce(async (input) => ({ ...created(input), body_tree: tree }))
    .mockRejectedValueOnce(new ApiError(400, { code: "BROADCAST_INPUT", error: "too long" }));
  const getBroadcast = spyOn(api, "getBroadcast").mockImplementation(async () => ({
    ...created(press("Made **one**.", "key-1").input),
    body_tree: tree,
  }));
  const client = signedIn();
  const writes = new Writes(client, keptTab().page(), memoryFiles());
  const strip = (row: BroadcastSendRow | undefined) =>
    render(
      createElement(
        QueryClientProvider,
        { client },
        createElement(
          MemoryRouter,
          null,
          createElement(BroadcastSends, {
            onDiscard: () => {},
            onRestore: () => {},
            onRetry: () => true,
            onStop: () => {},
            restoreRefusal: null,
            rows: row === undefined ? [] : [row],
          })
        )
      )
    );
  let parses: EngineParses | undefined;
  try {
    enqueueBroadcast(writes, press("Made **one**.", "key-1"));
    enqueueBroadcast(writes, press("Refused **two**.", "key-2"));
    await waitFor(() =>
      expect(broadcastRows(writes.rows()).map((row) => row.status)).toEqual(["failed", "sent"])
    );
    const [refused, made] = broadcastRows(writes.rows());
    parses = countEngineParses();
    const madeView = strip(made);
    try {
      const preview = madeView.container.querySelector("[data-markdown-preview]");
      await waitFor(() => expect(preview?.textContent).toBe("Made one, as stored."));
      expect(preview?.querySelector("strong")?.textContent).toBe("one");
      await waitFor(() => expect(preview?.getAttribute("title")).toBe("Made one, as stored."));
      expect(parses.count()).toBe(0);
    } finally {
      madeView.unmount();
    }
    const refusedView = strip(refused);
    try {
      const preview = refusedView.container.querySelector("[data-markdown-preview]");
      await waitFor(() => expect(preview?.textContent).toBe("Refused two."));
      expect(preview?.querySelector("strong")?.textContent).toBe("two");
      expect(parses.count()).toBeGreaterThan(0);
    } finally {
      refusedView.unmount();
    }
  } finally {
    parses?.restore();
    createBroadcast.mockRestore();
    getBroadcast.mockRestore();
  }
});
