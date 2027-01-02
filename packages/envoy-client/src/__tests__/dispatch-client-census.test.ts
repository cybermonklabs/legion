import { expect, spyOn, test } from "bun:test";
import { IDEMPOTENCY_KEY_HEADER, IDEMPOTENCY_KEY_PATTERN } from "@legion/contracts";
import { keyedLayer } from "../../test/keyed-layer";
import {
  answersOf,
  instance,
  leastAnswerFor,
  milestonePatchBody,
  requestErrors,
  routeAnswer,
  routeOf,
} from "../../test/route-answers";
import { bearerCredential } from "../bearer";
import { DISPATCH_WRITE_RETRY, DispatchClient } from "../dispatch-http";
import { CALLS, type ClientMethod, clientMethodNames } from "./dispatch-client-calls";

const NO_REQUEST_KEY_REASON =
  "its read-only route declares NoRequestKey, so Dispatch neither stores nor replays its answer";
const UNKEYED: Readonly<Partial<Record<ClientMethod, string>>> = {
  deliveryRankAcross: NO_REQUEST_KEY_REASON,
  deliveryRank: NO_REQUEST_KEY_REASON,
  compareAsk: "it opens nothing, and the command sends no second one",
  sendRoute:
    "dispatch api's write of the route its caller names, sent through one #send as written, so the caller decides whether to send it again",
  closeIssue:
    "its route declares NoRequestKey and replays a repeat of the body's request_id, so the body carries the key and the header none",
};
const BODY_KEYED: readonly string[] = ["closeIssue"] satisfies ClientMethod[];
const REQUEST_ID = /^[0-9a-f]{8}-[0-9a-f]{4}-[1-8][0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/;
const ANSWERED_PUTS: readonly string[] = [
  "acceptSuggestion",
  "answerAsk",
  "claimIssue",
  "rejectSuggestion",
  "reopenComment",
  "resolveAsk",
  "resolveComment",
] satisfies ClientMethod[];
const KEYED_PUTS_AND_DELETES: readonly string[] = [
  "acceptCommentDelivery",
  "acceptSuggestion",
  "answerAsk",
  "claimIssue",
  "deleteArtifact",
  "deleteComment",
  "deleteMessage",
  "followAsk",
  "followCommentThread",
  "rejectSuggestion",
  "releaseIssueClaim",
  "reopenComment",
  "reportHeldMessages",
  "reportUnsubscribeRequest",
  "reportWorkflowRun",
  "resolveAsk",
  "resolveComment",
  "retractResult",
  "unfollowAsk",
  "unfollowCommentThread",
  "writePersonWait",
] satisfies ClientMethod[];
const PATCH_ISSUE = "PATCH /api/v2/issues/{key}";
const REPORT_RUN = "POST /api/internal/issues/{key}/runs/{run}/reports";

function issuePatchResponse(path: string, body: RequestInit["body"]): Response {
  if (typeof body !== "string") throw new Error(`${PATCH_ISSUE} needs a JSON body`);
  const input = JSON.parse(body) as {
    readonly milestones?: Readonly<Record<string, { readonly name?: string } | null>>;
    readonly include_children?: boolean;
    readonly unlink_children?: boolean;
    readonly include_parent?: boolean;
    readonly dry_run?: boolean;
  };
  const statusChange =
    input.include_children || input.unlink_children || input.include_parent || input.dry_run;
  const component =
    input.milestones !== undefined
      ? "IssueMilestoneAnswer"
      : statusChange
        ? "StatusChangeAnswer"
        : "IssuePatchAnswerWithWriteAdvice";
  const [answer] = answersOf(PATCH_ISSUE, component);
  if (answer === undefined) throw new Error(`${PATCH_ISSUE} declares no ${component} answer`);
  if (input.milestones === undefined) {
    return Response.json(instance(answer.schema, "least", 0, answer.held), {
      status: answer.status,
    });
  }
  const entries = Object.entries(input.milestones);
  const [entry] = entries;
  if (entry === undefined || entries.length !== 1) {
    throw new Error("A milestone client call must change one milestone");
  }
  const [id, fields] = entry;
  const key = decodeURIComponent(path.slice(path.lastIndexOf("/") + 1));
  return Response.json(milestonePatchBody(answer, "least", key, id, fields), {
    status: answer.status,
  });
}

// If this test fails because it is brittle, delete it.
test("every DispatchClient method reaches Dispatch through its one request function, every POST and PATCH and each PUT and DELETE that Dispatch keys under a key, every POST, PATCH, ask state, comment state and claim answered, every call to a route that Dispatch's documents hold", async () => {
  expect(clientMethodNames().sort()).toEqual(Object.keys(CALLS).sort());
  const global = spyOn(globalThis, "fetch");
  const keys: string[] = [];
  const unanswered: { readonly name: string; readonly error: string }[] = [];
  const undocumented: string[] = [];
  try {
    for (const [name, call] of Object.entries(CALLS)) {
      const requests: {
        readonly method: string;
        readonly path: string;
        readonly key: string | null;
        readonly body: unknown;
      }[] = [];
      const isAnswered = (method: string) =>
        method === "POST" ||
        method === "PATCH" ||
        (method === "PUT" && ANSWERED_PUTS.includes(name));
      const recording = keyedLayer(async (url: RequestInfo | URL, init?: RequestInit) => {
        const method = init?.method ?? "GET";
        const { pathname: path, searchParams } = new URL(String(url));
        const body = typeof init?.body === "string" ? JSON.parse(init.body) : undefined;
        requests.push({
          method,
          path,
          key: new Headers(init?.headers).get(IDEMPOTENCY_KEY_HEADER),
          body: BODY_KEYED.includes(name) ? body : undefined,
        });
        const route = routeOf(method, path);
        if (route === undefined) undocumented.push(`${name}: ${method} ${path}`);
        else if (path.startsWith("/api/internal/")) {
          const errors = requestErrors(route, searchParams.keys(), body);
          undocumented.push(...errors.map((error) => `${name}: ${route}: ${error}`));
        }
        if (!isAnswered(method)) return Response.json({});
        if (route === PATCH_ISSUE) return issuePatchResponse(path, init?.body);
        if (route === REPORT_RUN) {
          const [, , , , issue, , run] = path.split("/");
          return Response.json(routeAnswer(route, { id: run, issue, run, launch: 1 }));
        }
        const written = leastAnswerFor(method, path);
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
      if (name === "recordCheckInReminder") {
        expect(requests.map(({ method, path }) => `${method} ${path}`)).toEqual([
          "POST /api/v2/issues/DSP-1/check-in/reminders",
        ]);
      }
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
    expect(undocumented).toEqual([]);
  } finally {
    global.mockRestore();
  }
  expect(new Set(keys).size).toBe(keys.length);
  expect(keys.length).toBeGreaterThan(20);
});
