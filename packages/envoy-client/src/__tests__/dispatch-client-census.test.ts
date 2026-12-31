import { expect, spyOn, test } from "bun:test";
import { IDEMPOTENCY_KEY_HEADER, IDEMPOTENCY_KEY_PATTERN } from "@legion/contracts";
import { keyedLayer } from "../../test/keyed-layer";
import { leastAnswerFor } from "../../test/route-answers";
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
};
const ASK_STATE_PUTS: readonly string[] = ["answerAsk", "resolveAsk"] satisfies ClientMethod[];
const COMMENT_STATE_PUTS: readonly string[] = [
  "resolveComment",
  "reopenComment",
  "acceptSuggestion",
  "rejectSuggestion",
] satisfies ClientMethod[];
const KEYED_PUTS_AND_DELETES: readonly string[] = [
  "acceptCommentDelivery",
  "acceptSuggestion",
  "answerAsk",
  "deleteArtifact",
  "deleteComment",
  "deleteMessage",
  "followAsk",
  "followCommentThread",
  "rejectSuggestion",
  "reopenComment",
  "reportUnsubscribeRequest",
  "reportWorkflowRun",
  "resolveAsk",
  "resolveComment",
  "retractResult",
  "unfollowAsk",
  "unfollowCommentThread",
  "writePersonWait",
] satisfies ClientMethod[];

// If this test fails because it is brittle, delete it.
test("every DispatchClient method reaches Dispatch through its one request function, every POST and PATCH and each PUT and DELETE that Dispatch keys under a key, every POST, PATCH, ask state and comment state answered", async () => {
  expect(clientMethodNames().sort()).toEqual(Object.keys(CALLS).sort());
  const global = spyOn(globalThis, "fetch");
  const keys: string[] = [];
  const unanswered: { readonly name: string; readonly error: string }[] = [];
  try {
    for (const [name, call] of Object.entries(CALLS)) {
      const requests: { readonly method: string; readonly key: string | null }[] = [];
      const isAnswered = (method: string) =>
        method === "POST" ||
        method === "PATCH" ||
        (method === "PUT" && [...ASK_STATE_PUTS, ...COMMENT_STATE_PUTS].includes(name));
      const recording = keyedLayer(async (url: RequestInfo | URL, init?: RequestInit) => {
        const method = init?.method ?? "GET";
        requests.push({ method, key: new Headers(init?.headers).get(IDEMPOTENCY_KEY_HEADER) });
        const written = isAnswered(method)
          ? leastAnswerFor(method, new URL(String(url)).pathname)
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
      for (const { method, key } of requests) {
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
