import { expect, spyOn, test } from "bun:test";
import { IDEMPOTENCY_KEY_REUSED } from "@legion/contracts/dispatch-api-limits";
import { QueryClient } from "@tanstack/react-query";

import { onFakeClock, settle } from "../../__tests__/fake-clock";
import { keptTab, memoryFiles } from "../../__tests__/kept-sends-harness";
import { ApiError, api } from "../../api/client";
import "../writes/kinds";
import { writeDraft } from "../writes/write-kind";
import { Writes } from "../writes/write-store";
import { threadMessageWrite } from "./thread-message-write";

function signedIn(): QueryClient {
  const client = new QueryClient({ defaultOptions: { mutations: { retry: false } } });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  return client;
}

test("a message of a box of Threads a reload interrupted is made again once, under its key, on its route", async () => {
  await onFakeClock(async () => {
    const tab = keptTab();
    const hang = Promise.withResolvers<never>();
    const send = spyOn(api, "send")
      .mockImplementationOnce((request, bounds) => {
        bounds?.sent?.(request);
        return hang.promise;
      })
      .mockResolvedValue({ id: "message-1" } as never);
    const before = new Writes(signedIn(), tab.page(), memoryFiles());
    try {
      void before
        .run({
          detail: { body: "Under the root.", issueKey: "ACME-1" },
          kind: threadMessageWrite,
          label: "Reply",
          method: "POST",
          presentation: "indicator",
          write: (bounds) =>
            api.send(
              {
                body: { body: "Under the root.", in_reply_to: "m-0" },
                method: "POST",
                path: "/api/v2/issues/ACME-1/messages",
              },
              bounds
            ),
        })
        .catch(() => {});
      await settle();
      const [key = ""] = before.rows().map((write) => write.key);
      expect(tab.kept(key)).toMatchObject({
        detail: { body: "Under the root.", issueKey: "ACME-1" },
        kind: "threads-message",
      });

      const after = new Writes(signedIn(), tab.page(), memoryFiles());
      after.resume("alice");
      await settle();
      expect(send.mock.calls.slice(1).map((call) => [call[0], call[1]?.key])).toEqual([
        [
          {
            body: { body: "Under the root.", in_reply_to: "m-0" },
            method: "POST",
            path: "/api/v2/issues/ACME-1/messages",
          },
          key,
        ],
      ]);
    } finally {
      hang.reject(new Error("the page ended"));
      send.mockRestore();
      tab.close();
    }
  });
});

test("a message of a box of Threads that an earlier address may have stored is not sent again, and its words can be read and copied", async () => {
  await onFakeClock(async () => {
    const tab = keptTab();
    const key = "press-1";
    const body = "A question for the builder.";
    const send = spyOn(api, "send").mockRejectedValue(
      new ApiError(422, { code: IDEMPOTENCY_KEY_REUSED, error: "the key is another request's" })
    );
    tab.storage.setItem(
      `dispatch.write:${key}`,
      JSON.stringify({
        carried: "POST",
        detail: { body, issueKey: "ACME-1" },
        key,
        keyed: true,
        kind: threadMessageWrite.name,
        label: "New thread",
        login: "alice",
        made: "Sent",
        presentation: "indicator",
        pressedAt: Date.now(),
        request: { body: { body }, method: "POST", path: "/api/v1/issues/ACME-1/messages" },
        sent: true,
        state: { status: "sending" },
        target: null,
        version: 1,
      })
    );
    const writes = new Writes(signedIn(), tab.page(), memoryFiles());
    try {
      writes.resume("alice");
      await settle();
      expect(send.mock.calls.map(([request]) => request.path)).toEqual([
        "/api/v2/issues/ACME-1/messages",
      ]);
      expect(writes.rows().map((write) => [write.status, writeDraft(write)])).toEqual([
        ["refused", body],
      ]);
    } finally {
      send.mockRestore();
      tab.close();
    }
  });
});
