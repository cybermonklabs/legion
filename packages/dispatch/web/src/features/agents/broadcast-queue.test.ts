import { beforeAll, expect, jest, spyOn, test } from "bun:test";
import { IDEMPOTENCY_KEY_TTL_MS } from "@legion/contracts/dispatch-api-constants";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, renderHook, screen, waitFor } from "@testing-library/react";
import { createElement } from "react";
import { MemoryRouter } from "react-router-dom";

import { countEngineParses, displayTree, type EngineParses } from "../../__tests__/display-trees";
import { onFakeClock, settle, tick } from "../../__tests__/fake-clock";
import {
  keptTab,
  keyMinted,
  memoryFiles,
  pressedLongAgo,
} from "../../__tests__/kept-sends-harness";
import { ApiError, api } from "../../api/client";
import type {
  BroadcastCreated,
  CreateBroadcastInput,
  Message,
  MessageDelivery,
} from "../../api/types";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { FIRST_BACKOFF_MS, SEND_DEADLINE_MS, SendExpiredError } from "../writes/keyed-write";
import { Writes } from "../writes/write-store";
import { BroadcastSends } from "./BroadcastSends";
import { useBroadcastComposition } from "./broadcast-composition";
import { composedBroadcast } from "./broadcast-plan";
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

test("a broadcast answered 201 with a recipient still delivering is made and delivering, then delivered", async () => {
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
            onRetry: () => {},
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
      await waitFor(() => expect(screen.getByRole("status").textContent).toContain("delivered"));
      expect(screen.getByRole("status").textContent).not.toContain("delivering");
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
            onRetry: () => {},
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
      bounds.sent?.({ body: input, method: "POST", path: "/api/v1/broadcasts" });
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
              onRetry: () => {},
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
      bounds.sent?.({ body: input, method: "POST", path: "/api/v1/broadcasts" });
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
              onRetry: () => {},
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
      bounds.sent?.({ body: input, method: "POST", path: "/api/v1/broadcasts" });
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
              onRetry: () => {},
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

test.each(["unanswered", "refused"] as const)(
  "a broadcast replacement after an %s send keeps only the uncertainty that remains after reload",
  async (first) => {
    await onFakeClock(async () => {
      const tab = keptTab();
      const client = signedIn();
      const send = spyOn(api, "send").mockImplementation(
        async (request) => created(request.body as CreateBroadcastInput) as never
      );
      const createBroadcast = spyOn(api, "createBroadcast").mockImplementation((input, bounds) => {
        bounds.sent?.({ body: input, method: "POST", path: "/api/v1/broadcasts" });
        return Promise.reject(
          first === "unanswered"
            ? new ApiError(503, { code: "UNAVAILABLE", error: "the server is down" })
            : new ApiError(400, { code: "BROADCAST_INPUT", error: "no recipient is running" })
        );
      });
      const writes = new Writes(client, tab.page(), memoryFiles());
      const viewOf = (store: Writes) =>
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
                onRetry: () => {},
                onStop: () => {},
                restoreRefusal: null,
                rows: broadcastRows(store.rows()),
              })
            )
          )
        );
      try {
        enqueueBroadcast(writes, press("Ship it.", keyMinted(Date.now() - IDEMPOTENCY_KEY_TTL_MS)));
        await settle();
        jest.advanceTimersByTime(FIRST_BACKOFF_MS);
        await settle();
        createBroadcast.mockRejectedValue(
          new ApiError(400, {
            code: "BROADCAST_INPUT",
            error: "no recipient is running",
          })
        );
        writes.retry(writes.rows()[0]?.id ?? 0);
        await settle();
        const view = viewOf(writes);
        expect(screen.getByRole("status").textContent).toContain("no recipient is running");
        expect(
          screen.getByRole("status").textContent?.includes("An earlier send may have been posted.")
        ).toBe(first === "unanswered");
        view.unmount();

        const after = new Writes(client, tab.page(), memoryFiles());
        after.resume("alice");
        await settle();
        const restored = viewOf(after);
        expect(screen.getByRole("status").textContent).toContain("no recipient is running");
        expect(
          screen.getByRole("status").textContent?.includes("An earlier send may have been posted.")
        ).toBe(first === "unanswered");
        restored.unmount();
        createBroadcast.mockImplementation(async (input) => created(input));
        after.retry(after.rows()[0]?.id ?? 0);
        await settle();
        expect(broadcastRows(after.rows()).map((row) => row.status)).toEqual(["sent"]);
        expect(tab.kept(after.rows()[0]?.key ?? "")).toBeUndefined();
      } finally {
        createBroadcast.mockRestore();
        send.mockRestore();
        tab.close();
      }
    });
  }
);

test("restoring a stopped broadcast keeps the mark of an earlier key while reusing its own key", async () => {
  await onFakeClock(async () => {
    const tab = keptTab();
    const client = signedIn();
    const writes = new Writes(client, tab.page(), memoryFiles());
    const createBroadcast = spyOn(api, "createBroadcast").mockImplementation((input, bounds) => {
      bounds.sent?.({ body: input, method: "POST", path: "/api/v1/broadcasts" });
      return Promise.reject(new ApiError(503, { code: "UNAVAILABLE", error: "down" }));
    });
    const composition = renderHook(() => useBroadcastComposition());
    try {
      enqueueBroadcast(writes, press("Keep this.", keyMinted(Date.now() - IDEMPOTENCY_KEY_TTL_MS)));
      await settle();
      await tick(FIRST_BACKOFF_MS);
      writes.retry(writes.rows()[0]?.id ?? 0);
      await tick(SEND_DEADLINE_MS);
      writes.stop(writes.rows()[0]?.id ?? 0);
      await tick(0);
      const [stopped] = broadcastRows(writes.rows());
      if (stopped?.status !== "failed") throw new Error("No stopped broadcast is shown.");
      const key = stopped.send.key;
      act(() => composition.result.current.restore(stopped.send, stopped.error));
      writes.discard(stopped.id);
      createBroadcast.mockImplementation((input, bounds) => {
        bounds.sent?.({ body: input, method: "POST", path: "/api/v1/broadcasts" });
        return Promise.reject(
          new ApiError(400, { code: "BROADCAST_INPUT", error: "no recipient is running" })
        );
      });
      const restored = composedBroadcast(
        { ...composition.result.current, delivery: "btw" },
        { agents: [], current: true, refilling: false }
      );
      enqueueBroadcast(writes, { ...restored, picked: false, selected: ["planner-session"] });
      await tick(0);
      expect(createBroadcast.mock.calls.at(-1)?.[1].key).toBe(key);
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
              onRetry: () => {},
              onStop: () => {},
              restoreRefusal: null,
              rows: broadcastRows(writes.rows()),
            })
          )
        )
      );
      try {
        expect(screen.getByRole("status")).toHaveTextContent(
          "Could not send to 1 agent: no recipient is running. An earlier send may have been posted."
        );
        expect(writes.rows()).toHaveLength(1);
        expect(tab.kept(key)).toMatchObject({ unseen: "elsewhere" });
      } finally {
        view.unmount();
      }
    } finally {
      composition.unmount();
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
            onRetry: () => {},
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
