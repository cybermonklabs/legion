import { afterEach, beforeEach, expect, jest, spyOn, test } from "bun:test";

import { realClock, tick } from "../../__tests__/fake-clock";
import { keyMinted } from "../../__tests__/kept-sends-harness";
import { ApiError, api, commentStateRequest } from "../../api/client";
import { DispatchQueryClient } from "../../api/query-client";
import "../writes/kinds";
import { writesOf } from "../writes/write-store";

beforeEach(() => {
  jest.useFakeTimers();
});

afterEach(() => {
  realClock();
});

const words = "suggestion has already been actioned";

test.each([
  { action: "resolve", ending: "ends without a failure", left: [], state: "resolved" },
  {
    action: "accept",
    ending: "keeps its refusal",
    left: [{ refusal: { message: words }, status: "refused" }],
    state: "accepted",
  },
] as const)(
  "$action that a reload repeats after somebody else decided the suggestion $ending",
  async ({ action, left, state }) => {
    const key = keyMinted(Date.now());
    const request = commentStateRequest("thread", state);
    sessionStorage.setItem(
      `dispatch.write:${key}`,
      JSON.stringify({
        carried: "PUT",
        detail: action,
        issue: "CORE-1",
        key,
        keyed: true,
        kind: "comment-action",
        label: "Comment action",
        login: "alice",
        made: "saved",
        presentation: "indicator",
        pressedAt: Date.now(),
        request,
        sent: true,
        state: { status: "sending" },
        target: null,
        version: 1,
      })
    );
    const client = new DispatchQueryClient();
    client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
    client.setQueryData(["comments", "CORE-1"], []);
    const send = spyOn(api, "send").mockRejectedValue(
      new ApiError(409, { code: "ALREADY_ACTIONED", error: words })
    );
    try {
      writesOf(client).resume("alice");
      await tick(1_000, 100);
      expect(send.mock.calls.map(([sent, bounds]) => [sent, bounds.key])).toEqual([[request, key]]);
      expect(writesOf(client).rows()).toMatchObject([...left]);
      expect(writesOf(client).rows()).toHaveLength(left.length);
      expect(client.getQueryState(["comments", "CORE-1"])?.isInvalidated).toBe(
        action === "resolve"
      );
    } finally {
      client.clear();
      send.mockRestore();
    }
  }
);
