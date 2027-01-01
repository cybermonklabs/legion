import { expect, spyOn, test } from "bun:test";
import { IDEMPOTENCY_KEY_HEADER, IDEMPOTENCY_KEY_PATTERN } from "@legion/contracts";
import { keyedLayer } from "../../test/keyed-layer";
import { leastAnswerFor, routeAnswer, routeOf } from "../../test/route-answers";
import { bearerCredential } from "../bearer";
import { DISPATCH_WRITE_RETRY, DispatchClient } from "../dispatch-http";
import { CALLS, type ClientMethod, clientMethodNames } from "./dispatch-client-calls";

const NO_REQUEST_KEY_REASON =
  "its read-only route declares NoRequestKey, so Dispatch neither stores nor replays its answer";
const UNKEYED: Readonly<Partial<Record<ClientMethod, string>>> = {
  deliveryRankAcross: NO_REQUEST_KEY_REASON,
  deliveryRank: NO_REQUEST_KEY_REASON,
  sendRoute:
    "dispatch api's write of the route its caller names, sent through one #send as written, so the caller decides whether to send it again",
  closeIssue:
    "its route declares NoRequestKey and replays a repeat of the body's request_id, so the body carries the key and the header none",
};
const BODY_KEYED: readonly string[] = ["closeIssue"] satisfies ClientMethod[];
const REQUEST_ID = /^[0-9a-f]{8}-[0-9a-f]{4}-[1-8][0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/;
const ANSWERED_PUTS: readonly string[] = [
  "answerAsk",
  "claimIssue",
  "resolveAsk",
] satisfies ClientMethod[];
const KEYED_PUTS_AND_DELETES: readonly string[] = [
  "acceptCommentDelivery",
  "answerAsk",
  "claimIssue",
  "deleteArtifact",
  "deleteMessage",
  "followAsk",
  "releaseIssueClaim",
  "reportHeldMessages",
  "reportUnsubscribeRequest",
  "reportWorkflowRun",
  "resolveAsk",
  "retractResult",
  "unfollowAsk",
  "writePersonWait",
] satisfies ClientMethod[];
const STATUS_CHANGES: readonly string[] = [
  "changeIssueStatus",
  "dryRunStatusChange",
] satisfies ClientMethod[];

// If this test fails because it is brittle, delete it.
test("every DispatchClient method reaches Dispatch through its one request function, every POST and PATCH and each PUT and DELETE that Dispatch keys under a key, every POST, PATCH, ask state and claim answered", async () => {
  expect(clientMethodNames().sort()).toEqual(Object.keys(CALLS).sort());
  const global = spyOn(globalThis, "fetch");
  const keys: string[] = [];
  const unanswered: { readonly name: string; readonly error: string }[] = [];
  try {
    for (const [name, call] of Object.entries(CALLS)) {
      const requests: {
        readonly method: string;
        readonly key: string | null;
        readonly body: unknown;
      }[] = [];
      const isAnswered = (method: string) =>
        method === "POST" ||
        method === "PATCH" ||
        (method === "PUT" && ANSWERED_PUTS.includes(name));
      const recording = keyedLayer(async (url: RequestInfo | URL, init?: RequestInit) => {
        const method = init?.method ?? "GET";
        requests.push({
          method,
          key: new Headers(init?.headers).get(IDEMPOTENCY_KEY_HEADER),
          body:
            BODY_KEYED.includes(name) && typeof init?.body === "string"
              ? JSON.parse(init.body)
              : undefined,
        });
        const path = new URL(String(url)).pathname;
        if (name === "recordCheckInReminder") {
          const route = routeOf(method, path);
          if (route !== undefined) {
            return Response.json(
              routeAnswer(route, {
                check_in: { id: "check-in-1", session_id: "session-1" },
                check_in_reminder: { repeated: false },
              })
            );
          }
        }
        const written = isAnswered(method)
          ? leastAnswerFor(method, path, STATUS_CHANGES.includes(name) ? 1 : 0)
          : undefined;
        return written === undefined
          ? Response.json({})
          : Response.json(written.body, { status: written.status });
      }) as typeof fetch;
      const client = new DispatchClient(
        "http://dispatch.test",
        bearerCredential("secret"),
        recording,
        { writeRetry: DISPATCH_WRITE_RETRY }
      );

      const error = await call(client).then(
        () => undefined,
        (thrown: unknown) => (thrown instanceof Error ? thrown.message : String(thrown))
      );
      const wrote = requests.some(({ method }) => isAnswered(method));
      if (wrote && error !== undefined) unanswered.push({ name, error });

      expect({ name, requested: requests.length > 0 }).toEqual({ name, requested: true });
      for (const { method, key, body } of requests) {
        if (BODY_KEYED.includes(name) && method === "POST") {
          expect({ name, request_id: (body as { request_id?: unknown })?.request_id }).toEqual({
            name,
            request_id: expect.stringMatching(REQUEST_ID),
          });
        }
        if (
          ((method === "PUT" || method === "DELETE") && KEYED_PUTS_AND_DELETES.includes(name)) ||
          ((method === "POST" || method === "PATCH") && UNKEYED[name as ClientMethod] === undefined)
        ) {
          expect({ name, method, key }).toEqual({
            name,
            method,
            key:
              name === "reportWorkflowRun"
                ? "bound-report-attempt"
                : expect.stringMatching(IDEMPOTENCY_KEY_PATTERN),
          });
          keys.push(key as string);
        } else {
          expect({ name, method, key }).toEqual({ name, method, key: null });
        }
      }
    }
    expect(global).not.toHaveBeenCalled();
    expect(unanswered).toEqual([]);
  } finally {
    global.mockRestore();
  }
  expect(new Set(keys).size).toBe(keys.length);
  expect(keys.length).toBeGreaterThan(20);
});
