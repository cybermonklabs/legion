import { expect, spyOn, test } from "bun:test";
import {
  FORCE_START_REQUEST_WINDOW_MS,
  IDEMPOTENCY_KEY_HEADER,
} from "@legion/contracts/dispatch-api-constants";
import { QueryClient } from "@tanstack/react-query";
import { onFakeClock, settle, tick } from "../../__tests__/fake-clock";
import { keptTab, memoryFiles } from "../../__tests__/kept-sends-harness";
import {
  api,
  createApiClient,
  forceStartRequest,
  NetworkError,
  type WriteBounds,
  type WriteRequest,
} from "../../api/client";
import { KEYED_SEND_ATTEMPT_MS } from "./keyed-write";
import { plainWrite, Writes } from "./write-store";

const ID = "01234567-0000-4000-8000-000000000001";
function signedIn() {
  const client = new QueryClient();
  client.setQueryData(["whoami"], { kind: "user", login: "operator@example.com" });
  return client;
}

test("Force start waits silently through the server window and sends the keyed wire request", async () => {
  await onFakeClock(async () => {
    const answer = Promise.withResolvers<Response>();
    const sent: { path: string; init: RequestInit | undefined }[] = [];
    const client = createApiClient(async (path, init) => {
      sent.push({ path: path.toString(), init });
      return answer.promise;
    });
    const send = spyOn(api, "send").mockImplementation((request, bounds) =>
      client.send(request, bounds)
    );
    const tab = keptTab();
    const writes = new Writes(signedIn(), tab.page(), memoryFiles());
    try {
      const result = writes.run({
        detail: null,
        kind: plainWrite,
        label: "Force start CORE-1",
        presentation: "indicator",
        request: forceStartRequest("CORE-1"),
        target: "force-start:CORE-1",
      });
      await settle();
      expect(sent).toHaveLength(1);
      expect(sent[0]?.path).toEndWith("/api/v2/issues/CORE-1/force-start-requests");
      expect(sent[0]?.init?.method).toBe("POST");
      expect(JSON.parse(String(sent[0]?.init?.body))).toEqual({});
      const key = new Headers(sent[0]?.init?.headers).get(IDEMPOTENCY_KEY_HEADER);
      expect(key).toBeTruthy();
      await tick(FORCE_START_REQUEST_WINDOW_MS + 1);
      expect(sent).toHaveLength(1);
      expect(sent[0]?.init?.signal?.aborted).toBe(false);
      answer.resolve(
        Response.json({ issue: "CORE-1", request_id: ID, state: "pending" }, { status: 201 })
      );
      await expect(result).resolves.toMatchObject({ request_id: ID, state: "pending" });
    } finally {
      send.mockRestore();
      tab.close();
    }
  });
});

test("a retry and a reload retain the Force start key and long per-attempt deadline", async () => {
  await onFakeClock(async () => {
    const tab = keptTab();
    const attempts: { request: WriteRequest; bounds: WriteBounds }[] = [];
    let first = true;
    let finish = false;
    const send = spyOn(api, "send").mockImplementation((request, bounds) => {
      attempts.push({ request, bounds });
      bounds.sent?.(request);
      if (first) {
        first = false;
        return Promise.reject(new NetworkError(request.path, new TypeError("connection reset")));
      }
      return finish
        ? (Promise.resolve({ issue: "CORE-1", request_id: ID, state: "started" }) as never)
        : Promise.withResolvers<never>().promise;
    });
    const before = new Writes(signedIn(), tab.page(), memoryFiles());
    try {
      void before
        .run({
          detail: null,
          kind: plainWrite,
          label: "Force start CORE-1",
          presentation: "indicator",
          request: forceStartRequest("CORE-1"),
          target: "force-start:CORE-1",
        })
        .catch(() => {});
      await settle();
      await tick(1_000);
      expect(attempts).toHaveLength(2);
      const key = attempts[0]?.bounds.key ?? "";
      expect(attempts[1]?.bounds.key).toBe(key);
      expect(attempts[0]?.bounds.deadlineMs).toBeGreaterThan(FORCE_START_REQUEST_WINDOW_MS);
      expect(attempts[1]?.bounds.deadlineMs).toBe(attempts[0]?.bounds.deadlineMs);
      expect(tab.kept(key)).toMatchObject({
        request: { deadlineMs: attempts[0]?.bounds.deadlineMs },
      });
      finish = true;
      const after = new Writes(signedIn(), tab.page(), memoryFiles());
      after.resume("operator@example.com");
      await settle();
      expect(attempts).toHaveLength(3);
      expect(attempts[2]?.bounds).toMatchObject({
        key,
        deadlineMs: attempts[0]?.bounds.deadlineMs,
      });
      expect(attempts[2]?.request).toEqual(attempts[0]?.request);
      expect(after.rows()).toEqual([]);
    } finally {
      send.mockRestore();
      tab.close();
    }
  });
});

test("ordinary writes keep their existing short per-attempt deadline", async () => {
  await onFakeClock(async () => {
    const send = spyOn(api, "send").mockResolvedValue({} as never);
    const tab = keptTab();
    const writes = new Writes(signedIn(), tab.page(), memoryFiles());
    try {
      await writes.run({
        detail: null,
        kind: plainWrite,
        label: "ordinary write",
        presentation: "indicator",
        request: { method: "POST", path: "/api/v1/issues/CORE-1/comments", body: { body: "text" } },
      });
      expect(send.mock.calls[0]?.[1]?.deadlineMs).toBe(KEYED_SEND_ATTEMPT_MS);
    } finally {
      send.mockRestore();
      tab.close();
    }
  });
});
