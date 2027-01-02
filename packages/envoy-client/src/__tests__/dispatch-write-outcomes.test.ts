import { expect, test } from "bun:test";
import {
  BrokerRefusedError,
  RegistrationPendingError,
  SignInEndedError,
  TradeRetryingError,
  TradeUnansweredError,
} from "@legion/cipher-client/token-errors";
import {
  CHECK_STATES_UNSETTLED,
  type CommentWriteResponse,
  IDEMPOTENCY_KEY_COMMITTED,
  IDEMPOTENCY_KEY_IN_FLIGHT,
  IDEMPOTENCY_KEY_REUSED,
  MERGE_BOT_STOP_UNCONFIRMED,
  TEXT_REFUSAL_HEADER,
} from "@legion/contracts";
import { TEST_LONG_GUARD_MS } from "../../test/command-guards";
import { hang } from "../../test/keyed-layer";
import { routeAnswer } from "../../test/route-answers";
import { bearerCredential, type RequestCredential } from "../bearer";
import {
  DispatchClient,
  DispatchServiceError,
  DispatchWriteLandedError,
  type DispatchWriteRetry,
  DispatchWriteUnsettledError,
  tokenNotChecked,
  writeOutcomeUnknown,
} from "../dispatch-http";

const BASE = "http://dispatch.test";
const ELSEWHERE = "http://elsewhere.test/api/v1/issues/DSP-1/comments";

const actor = { kind: "session" as const, id: "session-1" };
const comment = { body: "Shipped.", actor };
const posted = routeAnswer("POST /api/v1/issues/{key}/comments", {}) as CommentWriteResponse;

const duplicates = [
  {
    href: "/issues/DSP-9",
    key: "DSP-9",
    shared_terms: 1,
    snippet: "<mark>Shipped</mark>.",
    status: "todo",
    title: "Shipped.",
  },
];

type Role =
  | "applied"
  | "refusal"
  | "committed"
  | "redirect"
  | "repeatable"
  | "dead-token"
  | "no-route"
  | "credential-final"
  | "stop-in-flight"
  | "stop-wait";

type Ending =
  | { readonly as: "resolved" }
  | { readonly as: "refusal"; readonly status: number }
  | { readonly as: "landed" }
  | { readonly as: "unsettled" }
  | { readonly as: "credential" }
  | { readonly as: "credential-final"; readonly name: string }
  | { readonly as: "unreachable" }
  | { readonly as: "deadline" }
  | { readonly as: "cancelled" };

interface Kind {
  readonly name: string;
  readonly role: Role;
  readonly at: "attempt" | "credential" | "wait";
  readonly keyEcho?: "exact" | "different";
  readonly notJson?: boolean;
  readonly followsCommit?: boolean;
  readonly running?: boolean;
  readonly status?: number;
  readonly code?: string;
  readonly writer?: "before-claim" | "keyed-layer" | "handler" | "other";
  readonly replayed?: boolean;
  readonly own?: Ending;
  readonly fails?: () => Error;
  readonly respond?: (key: string, init: RequestInit, run: Run) => Response | Promise<Response>;
}

interface Run {
  readonly script: readonly Kind[];
  cursor: number;
  readonly consumed: Kind[];
  wantedMore: boolean;
  followed: number;
  readonly keys: (string | undefined)[];
  clock: number;
  readonly controller: AbortController;
  misplaced?: string;
}

function json(body: unknown, status: number, key?: string, headers: Record<string, string> = {}) {
  return new Response(JSON.stringify(body), {
    status,
    headers: {
      "Content-Type": "application/json",
      ...(key === undefined ? {} : { "Idempotency-Key": key }),
      ...headers,
    },
  });
}

const refused = (
  status: number,
  code: string,
  error: string,
  key?: string,
  headers: Record<string, string> = {}
) => json({ code, error }, status, key, headers);

function page(status: number, statusText: string): Response {
  return new Response(`<html><body><h1>${status} ${statusText}</h1></body></html>`, {
    status,
    statusText,
    headers: { "Content-Type": "text/html" },
  });
}

const timedOut = () => new DOMException("The operation timed out.", "TimeoutError");
const stopped = () => new DOMException("The operation was aborted.", "AbortError");

function partBody(
  key: string,
  init: RequestInit,
  run: Run,
  then: "deadline" | "stop" | "broken"
): Response {
  const whole = JSON.stringify(posted);
  const body = new ReadableStream<Uint8Array>({
    start(controller) {
      init.signal?.addEventListener("abort", () => controller.error(init.signal?.reason), {
        once: true,
      });
      controller.enqueue(new TextEncoder().encode(whole.slice(0, 11)));
    },
    pull(controller) {
      if (then === "broken") {
        controller.error(
          Object.assign(new TypeError("The socket connection was closed"), { code: "ECONNRESET" })
        );
      } else {
        run.controller.abort(then === "deadline" ? timedOut() : stopped());
      }
    },
  });
  return new Response(body, {
    status: 201,
    headers: { "Content-Type": "application/json", "Idempotency-Key": key },
  });
}

function redirect(status: number, init: RequestInit, run: Run): Response {
  if (init.redirect === "manual") {
    return new Response("moved", { status, headers: { Location: ELSEWHERE } });
  }
  run.followed += 1;
  return json(posted, status === 307 || status === 308 ? 201 : 200);
}

const KINDS: readonly Kind[] = [
  {
    name: "201",
    role: "applied",
    at: "attempt",
    keyEcho: "exact",
    respond: (key) => json(posted, 201, key),
  },
  {
    name: "201 un-echoed",
    role: "applied",
    at: "attempt",
    respond: () => json(posted, 201),
  },
  {
    name: "200 portal page",
    role: "applied",
    at: "attempt",
    notJson: true,
    respond: () => page(200, "OK"),
  },
  {
    name: "200 empty",
    role: "applied",
    at: "attempt",
    notJson: true,
    respond: () =>
      new Response("", { status: 200, headers: { "Content-Type": "application/json" } }),
  },
  {
    name: "204",
    role: "applied",
    at: "attempt",
    keyEcho: "exact",
    respond: (key) => new Response(null, { status: 204, headers: { "Idempotency-Key": key } }),
  },
  {
    name: "205",
    role: "applied",
    at: "attempt",
    keyEcho: "exact",
    respond: (key) => new Response(null, { status: 205, headers: { "Idempotency-Key": key } }),
  },
  {
    name: "201 body outlives deadline",
    role: "stop-in-flight",
    at: "attempt",
    respond: (key, init, run) => partBody(key, init, run, "deadline"),
  },
  {
    name: "201 body stopped",
    role: "stop-in-flight",
    at: "attempt",
    respond: (key, init, run) => partBody(key, init, run, "stop"),
  },
  {
    name: "201 body broken",
    role: "repeatable",
    at: "attempt",
    followsCommit: true,
    keyEcho: "exact",
    respond: (key, init, run) => partBody(key, init, run, "broken"),
  },
  {
    name: "201 body malformed",
    role: "repeatable",
    at: "attempt",
    followsCommit: true,
    keyEcho: "exact",
    respond: (key) =>
      new Response(JSON.stringify(posted).slice(0, 11), {
        status: 201,
        headers: { "Content-Type": "application/json", "Idempotency-Key": key },
      }),
  },
  {
    name: "422 KEY_REUSED exact echo",
    role: "refusal",
    at: "attempt",
    status: 422,
    code: IDEMPOTENCY_KEY_REUSED,
    writer: "keyed-layer",
    keyEcho: "exact",
    respond: (key) =>
      refused(422, IDEMPOTENCY_KEY_REUSED, "this key was used for another request", key),
  },
  {
    name: "422 KEY_REUSED with a different key echo",
    role: "refusal",
    at: "attempt",
    status: 422,
    code: IDEMPOTENCY_KEY_REUSED,
    writer: "keyed-layer",
    keyEcho: "different",
    respond: (key) =>
      refused(422, IDEMPOTENCY_KEY_REUSED, "this key was used for another request", `${key}-other`),
  },
  {
    name: "400 KEY_INVALID before claim",
    role: "refusal",
    at: "attempt",
    status: 400,
    code: "KEY_INVALID",
    writer: "before-claim",
    respond: () => refused(400, "KEY_INVALID", "the idempotency key is invalid"),
  },
  {
    name: "400 page",
    role: "refusal",
    at: "attempt",
    status: 400,
    writer: "other",
    respond: () => page(400, "Bad Request"),
  },
  {
    name: "409 KEY_COMMITTED",
    role: "committed",
    at: "attempt",
    status: 409,
    code: IDEMPOTENCY_KEY_COMMITTED,
    writer: "keyed-layer",
    keyEcho: "exact",
    respond: (key) => refused(409, IDEMPOTENCY_KEY_COMMITTED, "this key's write landed", key),
  },
  {
    name: "401 auth",
    role: "refusal",
    at: "attempt",
    status: 401,
    code: "UNAUTHORIZED",
    writer: "before-claim",
    respond: () => refused(401, "UNAUTHORIZED", "a token is required"),
  },
  {
    name: "413 REQUEST_TOO_LARGE before claim",
    role: "refusal",
    at: "attempt",
    status: 413,
    code: "REQUEST_TOO_LARGE",
    writer: "before-claim",
    respond: () => refused(413, "REQUEST_TOO_LARGE", "request body exceeds the limit"),
  },
  {
    name: "400 REQUEST_BODY_UNREADABLE before claim",
    role: "refusal",
    at: "attempt",
    status: 400,
    code: "REQUEST_BODY_UNREADABLE",
    writer: "before-claim",
    respond: () => refused(400, "REQUEST_BODY_UNREADABLE", "could not read the request body"),
  },
  ...[
    "APPROVE_ONLY_TOKEN",
    "OAUTH_SCOPE_REQUIRED",
    "PROJECT_SCOPE",
    "PROJECT_SCOPE_DEPLOYMENT",
    "READ_ONLY_TOKEN",
    "SESSION_SCOPE",
    "SIGN_IN_REQUIRED",
  ].map(
    (code): Kind => ({
      name: `403 ${code} before claim`,
      role: "refusal",
      at: "attempt",
      status: 403,
      code,
      writer: "before-claim",
      respond: () => refused(403, code, "the outer layer refused this write"),
    })
  ),
  {
    name: "403 handler OAUTH_SCOPE_REQUIRED replay",
    role: "refusal",
    at: "attempt",
    status: 403,
    code: "OAUTH_SCOPE_REQUIRED",
    writer: "handler",
    replayed: true,
    keyEcho: "exact",
    respond: (key) =>
      refused(403, "OAUTH_SCOPE_REQUIRED", "the handler requires the approve scope", key, {
        "Idempotency-Replayed": "?1",
      }),
  },
  {
    name: "403 handler PROJECT_SCOPE replay",
    role: "refusal",
    at: "attempt",
    status: 403,
    code: "PROJECT_SCOPE",
    writer: "handler",
    replayed: true,
    keyEcho: "exact",
    respond: (key) =>
      refused(403, "PROJECT_SCOPE", "the handler refused another project", key, {
        "Idempotency-Replayed": "?1",
      }),
  },
  {
    name: "403 replay mark naming no key back",
    role: "refusal",
    at: "attempt",
    status: 403,
    code: "OAUTH_SCOPE_REQUIRED",
    writer: "other",
    replayed: true,
    respond: () =>
      refused(403, "OAUTH_SCOPE_REQUIRED", "the handler requires the approve scope", undefined, {
        "Idempotency-Replayed": "?1",
      }),
  },
  {
    name: "403 handler PROJECT_SCOPE fresh exact echo",
    role: "refusal",
    at: "attempt",
    status: 403,
    code: "PROJECT_SCOPE",
    writer: "handler",
    keyEcho: "exact",
    respond: (key) => refused(403, "PROJECT_SCOPE", "the handler refused another project", key),
  },
  {
    name: "400 handler CAP_EXCEEDED fresh exact echo for the typed-input fallback reply",
    role: "refusal",
    at: "attempt",
    status: 400,
    code: "CAP_EXCEEDED",
    writer: "handler",
    keyEcho: "exact",
    respond: (key) => refused(400, "CAP_EXCEEDED", "a block is longer than a comment takes", key),
  },
  {
    name: "503 handler CHECK_STATES_UNSETTLED fresh exact echo",
    role: "refusal",
    at: "attempt",
    status: 503,
    code: CHECK_STATES_UNSETTLED,
    writer: "handler",
    keyEcho: "exact",
    respond: (key) =>
      refused(503, CHECK_STATES_UNSETTLED, "the check states are not all published yet", key),
  },
  {
    name: "503 handler CHECK_STATES_UNSETTLED replay",
    role: "refusal",
    at: "attempt",
    status: 503,
    code: CHECK_STATES_UNSETTLED,
    writer: "handler",
    replayed: true,
    keyEcho: "exact",
    respond: (key) =>
      refused(503, CHECK_STATES_UNSETTLED, "the check states are not all published yet", key, {
        "Idempotency-Replayed": "?1",
      }),
  },
  {
    name: "503 handler MERGE_BOT_STOP_UNCONFIRMED fresh exact echo",
    role: "refusal",
    at: "attempt",
    status: 503,
    code: MERGE_BOT_STOP_UNCONFIRMED,
    writer: "handler",
    keyEcho: "exact",
    respond: (key) =>
      refused(503, MERGE_BOT_STOP_UNCONFIRMED, "Dispatch saved the stop of acme/widgets", key),
  },
  {
    name: "503 handler MERGE_BOT_STOP_UNCONFIRMED replay",
    role: "refusal",
    at: "attempt",
    status: 503,
    code: MERGE_BOT_STOP_UNCONFIRMED,
    writer: "handler",
    replayed: true,
    keyEcho: "exact",
    respond: (key) =>
      refused(503, MERGE_BOT_STOP_UNCONFIRMED, "Dispatch saved the stop of acme/widgets", key, {
        "Idempotency-Replayed": "?1",
      }),
  },
  {
    name: "409 handler POSSIBLE_DUPLICATE fresh exact echo for the issue candidate list",
    role: "refusal",
    at: "attempt",
    status: 409,
    code: "POSSIBLE_DUPLICATE",
    writer: "handler",
    keyEcho: "exact",
    respond: (key) =>
      json(
        {
          code: "POSSIBLE_DUPLICATE",
          error: "possible duplicate of DSP-9",
          candidates: duplicates,
        },
        409,
        key
      ),
  },
  {
    name: "409 handler TARGET_AMBIGUOUS fresh exact echo for docEdit candidates",
    role: "refusal",
    at: "attempt",
    status: 409,
    code: "TARGET_AMBIGUOUS",
    writer: "handler",
    keyEcho: "exact",
    respond: (key) =>
      json(
        {
          code: "TARGET_AMBIGUOUS",
          error: "the target is ambiguous",
          candidates: [{ from: 1, to: 2, context: "same" }],
        },
        409,
        key
      ),
  },
  {
    name: "401 handler fresh exact echo",
    role: "refusal",
    at: "attempt",
    status: 401,
    code: "UNAUTHORIZED",
    writer: "handler",
    keyEcho: "exact",
    respond: (key) => refused(401, "UNAUTHORIZED", "the session lapsed mid-write", key),
  },
  {
    name: "409 handler TARGET_AMBIGUOUS with a different key echo",
    role: "refusal",
    at: "attempt",
    status: 409,
    code: "TARGET_AMBIGUOUS",
    writer: "handler",
    keyEcho: "different",
    respond: (key) =>
      json(
        {
          code: "TARGET_AMBIGUOUS",
          error: "the target is ambiguous",
          candidates: [{ from: 1, to: 2, context: "same" }],
        },
        409,
        `${key}-other`
      ),
  },
  {
    name: "403 page",
    role: "refusal",
    at: "attempt",
    status: 403,
    writer: "other",
    respond: () => page(403, "Forbidden"),
  },
  {
    name: "409 ID_AMBIGUOUS before claim",
    role: "refusal",
    at: "attempt",
    status: 409,
    code: "ID_AMBIGUOUS",
    writer: "before-claim",
    respond: () => refused(409, "ID_AMBIGUOUS", "the path prefix is ambiguous"),
  },
  {
    name: "404 page",
    role: "refusal",
    at: "attempt",
    status: 404,
    writer: "other",
    respond: () => page(404, "Not Found"),
  },
  ...[301, 302, 303, 307, 308].map(
    (status): Kind => ({
      name: `${status} redirect`,
      role: "redirect",
      at: "attempt",
      status,
      respond: (_key, init, run) => redirect(status, init, run),
    })
  ),
  {
    name: "304",
    role: "redirect",
    at: "attempt",
    status: 304,
    respond: () => new Response(null, { status: 304 }),
  },
  {
    name: "503 BROKER_UNAVAILABLE",
    role: "repeatable",
    at: "attempt",
    own: { as: "refusal", status: 503 },
    respond: () =>
      refused(
        503,
        "BROKER_UNAVAILABLE",
        "the secrets broker cannot be reached; try again in a minute"
      ),
  },
  {
    name: "503 PROOF_STORE_UNAVAILABLE",
    role: "repeatable",
    at: "attempt",
    own: { as: "refusal", status: 503 },
    respond: () =>
      refused(
        503,
        "PROOF_STORE_UNAVAILABLE",
        "Dispatch's DPoP proof store could not record this request's proof, so the request did nothing; try again in a second"
      ),
  },
  {
    name: "503 echoed",
    role: "repeatable",
    at: "attempt",
    keyEcho: "exact",
    followsCommit: true,
    respond: (key) => refused(503, "UNAVAILABLE", "the database is restarting", key),
  },
  {
    name: "502 page",
    role: "repeatable",
    at: "attempt",
    followsCommit: true,
    respond: () => page(502, "Bad Gateway"),
  },
  {
    name: "409 KEY_IN_FLIGHT",
    role: "repeatable",
    at: "attempt",
    writer: "keyed-layer",
    keyEcho: "exact",
    followsCommit: true,
    running: true,
    respond: (key) =>
      refused(
        409,
        IDEMPOTENCY_KEY_IN_FLIGHT,
        "an earlier request with this key is still running",
        key
      ),
  },
  {
    name: "silence",
    role: "repeatable",
    at: "attempt",
    followsCommit: true,
    running: true,
    respond: (_key, init) => hang(init.signal),
  },
  {
    name: "reset",
    role: "repeatable",
    at: "attempt",
    followsCommit: true,
    respond: () => {
      throw Object.assign(new TypeError("The socket connection was closed"), {
        code: "ECONNRESET",
      });
    },
  },
  {
    name: "429 echoed",
    role: "repeatable",
    at: "attempt",
    keyEcho: "exact",
    own: { as: "refusal", status: 429 },
    respond: (key) => refused(429, "RATE_LIMITED", "too many requests", key),
  },
  {
    name: "408 page",
    role: "repeatable",
    at: "attempt",
    followsCommit: true,
    respond: () => page(408, "Request Timeout"),
  },
  {
    name: "429 un-echoed",
    role: "repeatable",
    at: "attempt",
    own: { as: "refusal", status: 429 },
    respond: () => refused(429, "RATE_LIMITED", "too many requests"),
  },
  {
    name: "refused",
    role: "repeatable",
    at: "attempt",
    own: { as: "unreachable" },
    respond: () => {
      throw Object.assign(new TypeError("Unable to connect"), { code: "ECONNREFUSED" });
    },
  },
  {
    name: "dead token",
    role: "dead-token",
    at: "attempt",
    status: 401,
    respond: () =>
      refused(
        401,
        "BROKER_TOKEN_NOT_ACTIVE",
        "the secrets broker does not hold this token as live"
      ),
  },
  {
    name: "no route",
    role: "no-route",
    at: "attempt",
    status: 404,
    respond: () => refused(404, "NOT_FOUND", "no route for POST /api/v1/issues/DSP-1/comments"),
  },
  {
    name: "deadline in flight",
    role: "stop-in-flight",
    at: "attempt",
    respond: (_key, init, run) => {
      run.controller.abort(timedOut());
      return hang(init.signal);
    },
  },
  {
    name: "stop in flight",
    role: "stop-in-flight",
    at: "attempt",
    respond: (_key, init, run) => {
      run.controller.abort(stopped());
      return hang(init.signal);
    },
  },
  {
    name: "no credential",
    role: "repeatable",
    at: "credential",
    own: { as: "credential" },
    fails: () => new TradeRetryingError("the secrets broker answered 503 temporarily_unavailable"),
  },
  {
    name: "no credential final",
    role: "credential-final",
    at: "credential",
    fails: () => new SignInEndedError("https://issuer.test", "person@example.test"),
  },
  {
    name: "registration pending",
    role: "credential-final",
    at: "credential",
    fails: () =>
      new RegistrationPendingError(
        "ses_pod",
        new BrokerRefusedError(
          400,
          "pod_session_not_registered",
          "pod_session_not_registered: No registration says this pod may write as ses_pod",
          "this pod"
        )
      ),
  },
  {
    name: "trade unanswered",
    role: "credential-final",
    at: "credential",
    fails: () =>
      new TradeUnansweredError(
        "the trade of this machine's pool identity has had no answer yet: this machine has received no response headers since its runtime began reading the body of its request to the secrets broker 1.0 s ago"
      ),
  },
  { name: "deadline", role: "stop-wait", at: "wait", own: { as: "deadline" } },
  { name: "stop", role: "stop-wait", at: "wait", own: { as: "cancelled" } },
];

const kind = (name: string): Kind => {
  const found = KINDS.find((one) => one.name === name);
  if (found === undefined) throw new Error(`no kind ${name}`);
  return found;
};

function waitStep(run: Run): unknown {
  const next = run.script[run.cursor];
  if (next?.at !== "wait") return undefined;
  run.cursor += 1;
  run.consumed.push(next);
  const reason = next.name === "deadline" ? timedOut() : stopped();
  run.controller.abort(reason);
  return reason;
}

const LIMITS = { pauses: 2, routeWaits: 3, deadTokens: 1 } as const;

type Decision = { readonly asks: true } | { readonly asks: false; readonly ending: Ending };

const UNSETTLED: Ending = { as: "unsettled" };

const KEYED_LAYER_OWN_CODES = new Set([
  IDEMPOTENCY_KEY_IN_FLIGHT,
  IDEMPOTENCY_KEY_COMMITTED,
  IDEMPOTENCY_KEY_REUSED,
]);

const STORED_503 = new Set([CHECK_STATES_UNSETTLED, MERGE_BOT_STOP_UNCONFIRMED]);

function storedFourXX(status: number | undefined): boolean {
  return (
    status !== undefined &&
    status >= 400 &&
    status < 500 &&
    status !== 401 &&
    status !== 408 &&
    status !== 429
  );
}

function finalAfterLanding(event: Kind): boolean {
  if (event.replayed === true) return event.writer === "handler" || event.writer === "keyed-layer";
  switch (event.writer) {
    case "keyed-layer":
      return event.keyEcho === "exact" && event.code === IDEMPOTENCY_KEY_REUSED;
    case "handler":
      return (
        event.keyEcho === "exact" &&
        (storedFourXX(event.status) ||
          (event.status === 503 && STORED_503.has(event.code ?? ""))) &&
        !KEYED_LAYER_OWN_CODES.has(event.code ?? "")
      );
    default:
      return false;
  }
}

function oracle(events: readonly Kind[]): Decision[] {
  let landed = false;
  let lastOwn: Ending | undefined;
  let running = false;
  let pauses = 0;
  let roundPauses = 0;
  let routeWaits = 0;
  let deadTokens = 0;
  let credentialFailed = false;
  const end = (ending: Ending): Decision => ({ asks: false, ending });
  const endAfter = (own: Ending): Decision => end(landed ? UNSETTLED : own);
  return events.map((event): Decision => {
    const refusal: Ending = { as: "refusal", status: event.status ?? 0 };
    if (event.at === "attempt") {
      credentialFailed = false;
      lastOwn =
        event.role === "dead-token" || event.own?.as === "unreachable"
          ? undefined
          : (event.own ?? (event.status === undefined ? undefined : refusal));
    }
    if (event.at === "credential") credentialFailed = event.role === "repeatable";
    switch (event.role) {
      case "applied":
        if (event.notJson || event.keyEcho !== "exact") return end(UNSETTLED);
        if (event.name === "204" || event.name === "205") return end({ as: "landed" });
        return end({ as: "resolved" });
      case "refusal":
        if (event.status === 401 && event.keyEcho === "exact") return end(UNSETTLED);
        return finalAfterLanding(event) ? end(refusal) : endAfter(refusal);
      case "committed":
        return end({ as: "landed" });
      case "redirect":
        return endAfter(refusal);
      case "credential-final":
        return endAfter({
          as: "credential-final",
          name: (event.fails as () => Error)().constructor.name,
        });
      case "stop-in-flight":
        return end(UNSETTLED);
      case "stop-wait":
        return endAfter(
          credentialFailed
            ? { as: "credential" }
            : event.name === "deadline" && lastOwn !== undefined
              ? lastOwn
              : (event.own as Ending)
        );
      case "dead-token":
        if (deadTokens < LIMITS.deadTokens) {
          deadTokens += 1;
          return { asks: true };
        }
        return endAfter(refusal);
      case "no-route":
        if (routeWaits < LIMITS.routeWaits) {
          routeWaits += 1;
          roundPauses = 0;
          return { asks: true };
        }
        return endAfter(refusal);
      case "repeatable": {
        if (event.followsCommit) landed = true;
        if (event.running) running = true;
        const allowed = pauses < LIMITS.pauses && (running || roundPauses === 0);
        if (!allowed) return endAfter(event.own ?? UNSETTLED);
        pauses += 1;
        roundPauses += 1;
        return { asks: true };
      }
      default:
        throw new Error(`the oracle has no rule for ${String(event.role satisfies never)}`);
    }
  });
}

async function drive(script: readonly Kind[]): Promise<{ run: Run; error?: unknown }> {
  const run: Run = {
    script,
    cursor: 0,
    consumed: [],
    wantedMore: false,
    followed: 0,
    keys: [],
    clock: 0,
    controller: new AbortController(),
  };
  const credential: RequestCredential = {
    scheme: "DPoP",
    headers: async () => {
      const waited = waitStep(run);
      if (waited !== undefined) throw waited;
      const next = run.script[run.cursor];
      if (next?.at === "credential") {
        run.cursor += 1;
        run.consumed.push(next);
        throw (next.fails as () => Error)();
      }
      return { Authorization: "DPoP live" };
    },
    stale: () => {},
    secret: () => "live",
  };
  const fetchImpl = async (_input: RequestInfo | URL, init: RequestInit = {}) => {
    const headers = (init.headers ?? {}) as Record<string, string>;
    const key = headers["Idempotency-Key"];
    run.keys.push(key);
    const next = run.script[run.cursor];
    if (next === undefined) {
      run.wantedMore = true;
      return json(posted, 201, key);
    }
    if (next.at !== "attempt") {
      run.misplaced = `${next.name} reached an attempt`;
      throw new Error(run.misplaced);
    }
    run.cursor += 1;
    run.consumed.push(next);
    return await (next.respond as NonNullable<Kind["respond"]>)(key ?? "", init, run);
  };
  const writeRetry: DispatchWriteRetry = {
    pausesMs: [1],
    withinMs: 1,
    queueFullWithinMs: 1,
    silenceMs: 1,
    inFlightPauseMs: 1,
    inFlightWithinMs: 2,
    runPauseMs: 1,
    runWithinMs: 0,
    pause: async (ms) => {
      const waited = waitStep(run);
      if (waited !== undefined) throw waited;
      run.clock += ms;
    },
    now: () => run.clock,
  };
  const client = new DispatchClient(BASE, credential, fetchImpl as typeof fetch, {
    writeRetry,
    signal: run.controller.signal,
    sleep: async () => {
      const waited = waitStep(run);
      if (waited !== undefined) throw waited;
    },
  });
  try {
    await client.comment("DSP-1", comment);
    return { run };
  } catch (error) {
    return { run, error };
  }
}

function mismatch(
  ending: Ending,
  error: unknown,
  keys: readonly (string | undefined)[]
): string | undefined {
  const got =
    error === undefined
      ? "resolved"
      : `${(error as Error).name ?? typeof error}: ${String((error as Error).message ?? error).slice(0, 140)}`;
  const unsettled = error instanceof DispatchWriteUnsettledError;
  switch (ending.as) {
    case "resolved":
      return error === undefined ? undefined : `want resolved, got ${got}`;
    case "unsettled":
      if (!unsettled) return `want DispatchWriteUnsettledError, got ${got}`;
      return error.key === keys[0]
        ? undefined
        : `the unsettled error carries key ${error.key}, not ${keys[0]}`;
    case "refusal":
      return !unsettled && error instanceof DispatchServiceError && error.status === ending.status
        ? undefined
        : `want a ${ending.status} refusal, got ${got}`;
    case "landed":
      return error instanceof DispatchWriteLandedError
        ? undefined
        : `want DispatchWriteLandedError, got ${got}`;
    case "credential":
      return error instanceof TradeRetryingError
        ? undefined
        : `want the credential's error, got ${got}`;
    case "credential-final":
      return (error as Error | undefined)?.constructor.name === ending.name
        ? undefined
        : `want the credential's ${ending.name}, got ${got}`;
    case "unreachable":
      return !unsettled && String((error as Error)?.message).includes("is unreachable")
        ? undefined
        : `want "unreachable", got ${got}`;
    case "deadline":
      return (error as Error)?.name === "TimeoutError"
        ? undefined
        : `want the deadline's TimeoutError, got ${got}`;
    case "cancelled":
      return (error as Error)?.name === "AbortError"
        ? undefined
        : `want the stop's AbortError, got ${got}`;
  }
}

async function judge(script: readonly Kind[]): Promise<{ run: Run; findings: string[] }> {
  const { run, error } = await drive(script);
  const path = run.consumed.map((one) => one.name).join(" > ");
  const findings: string[] = [];
  if (run.misplaced !== undefined) findings.push(`[${path}] harness: ${run.misplaced}`);
  if (run.followed > 0) findings.push(`[${path}] followed a redirect`);
  if (new Set(run.keys).size > 1) {
    findings.push(`[${path}] the attempts carried ${new Set(run.keys).size} keys`);
  }
  const decisions = oracle(run.consumed);
  const last = decisions.length - 1;
  for (const [index, decision] of decisions.entries()) {
    if (index < last && !decision.asks) {
      findings.push(`[${path}] asked again after ${run.consumed[index]?.name}`);
      return { run, findings };
    }
  }
  const final = decisions[last];
  if (final === undefined) {
    if (!run.wantedMore) findings.push(`[${path}] sent nothing and stopped`);
  } else if (final.asks) {
    if (!run.wantedMore) {
      findings.push(
        `[${path}] stopped after ${run.consumed[last]?.name} with its limits unspent: ${mismatch(UNSETTLED, error, run.keys) ?? "unsettled"}`
      );
    }
  } else if (run.wantedMore) {
    findings.push(`[${path}] asked again after ${run.consumed[last]?.name}`);
  } else {
    const wrong = mismatch(final.ending, error, run.keys);
    if (wrong !== undefined) findings.push(`[${path}] ${wrong}`);
  }
  return { run, findings };
}

const STATE_PREFIXES: readonly (readonly Kind[])[] = [
  [],
  ...KINDS.filter(
    (one) =>
      (one.role === "repeatable" && one.followsCommit !== true) ||
      one.role === "dead-token" ||
      one.role === "no-route"
  ).map((one) => [one]),
  ...KINDS.filter((one) => one.role === "repeatable" && one.followsCommit === true).map((one) => [
    one,
  ]),
];

const STATE_PROBES: readonly Kind[] = [kind("401 auth"), kind("302 redirect"), kind("deadline")];

test("every (state, event) pair goes as the rule says", async () => {
  const findings = new Set<string>();
  let runs = 0;
  for (const prefix of STATE_PREFIXES) {
    for (const event of KINDS) {
      for (const probe of [undefined, ...STATE_PROBES]) {
        const script = probe === undefined ? [...prefix, event] : [...prefix, event, probe];
        const { findings: found } = await judge(script);
        runs += 1;
        for (const one of found) findings.add(one);
      }
    }
  }
  expect(runs).toBeGreaterThan(1_500);
  expect([...findings].slice(0, 40)).toEqual([]);
});

test.each([kind("503 BROKER_UNAVAILABLE"), kind("503 PROOF_STORE_UNAVAILABLE")])(
  "a write turned away $name judged no token and stored nothing",
  async (answer) => {
    const { run, error } = await drive([answer, kind("deadline")]);

    expect(run.keys).toHaveLength(1);
    expect({
      code: (error as DispatchServiceError | undefined)?.code,
      checked: tokenNotChecked(error),
      unknown: writeOutcomeUnknown(error),
    }).toEqual({ code: answer.name.slice("503 ".length), checked: true, unknown: false });
  }
);

test.each([CHECK_STATES_UNSETTLED, MERGE_BOT_STOP_UNCONFIRMED])(
  "503 %s settles as Dispatch refusal without retry",
  async (code) => {
    const fresh = kind(`503 handler ${code} fresh exact echo`);
    const replay = kind(`503 handler ${code} replay`);
    for (const script of [
      [fresh],
      [replay],
      [kind("502 page"), fresh],
      [kind("silence"), kind("409 KEY_IN_FLIGHT"), replay],
    ]) {
      const path = script.map((one) => one.name).join(" > ");
      const { run, error } = await drive(script);
      expect(
        { attempts: run.keys.length, keys: new Set(run.keys).size, more: run.wantedMore },
        path
      ).toEqual({ attempts: script.length, keys: 1, more: false });
      expect(error, path).toBeInstanceOf(DispatchServiceError);
      expect(error, path).not.toBeInstanceOf(DispatchWriteUnsettledError);
      expect(error, path).toEqual(
        expect.objectContaining({ status: 503, code, fromDispatch: true })
      );
      expect(writeOutcomeUnknown(error), path).toBe(false);
    }
  }
);

test.each([
  kind("403 handler PROJECT_SCOPE fresh exact echo"),
  kind("400 handler CAP_EXCEEDED fresh exact echo for the typed-input fallback reply"),
  kind("409 handler POSSIBLE_DUPLICATE fresh exact echo for the issue candidate list"),
  kind("409 handler TARGET_AMBIGUOUS fresh exact echo for docEdit candidates"),
  kind("422 KEY_REUSED exact echo"),
])("after a gateway page, $name settles as Dispatch's own refusal", async (answer) => {
  const { run, error } = await drive([kind("502 page"), answer]);

  expect(run.keys).toHaveLength(2);
  expect(new Set(run.keys).size).toBe(1);
  expect(error).toBeInstanceOf(DispatchServiceError);
  expect(error).not.toBeInstanceOf(DispatchWriteUnsettledError);
  expect(error).toEqual(
    expect.objectContaining({ code: answer.code, status: answer.status, fromDispatch: true })
  );
});

test("after a gateway page, the callers' stored refusals keep what their callers read", async () => {
  const duplicate = await drive([
    kind("502 page"),
    kind("409 handler POSSIBLE_DUPLICATE fresh exact echo for the issue candidate list"),
  ]);
  expect((duplicate.error as DispatchServiceError).candidates).toEqual(duplicates);
  const ambiguous = await drive([
    kind("502 page"),
    kind("409 handler TARGET_AMBIGUOUS fresh exact echo for docEdit candidates"),
  ]);
  expect((ambiguous.error as DispatchServiceError).candidates).toEqual([
    { from: 1, to: 2, context: "same" },
  ]);
  const reply = await drive([
    kind("502 page"),
    kind("400 handler CAP_EXCEEDED fresh exact echo for the typed-input fallback reply"),
  ]);
  expect(reply.error).toEqual(
    expect.objectContaining({
      fromDispatch: true,
      message: "a block is longer than a comment takes",
    })
  );
});

const textRefusal = (status: number, code: string): Kind => ({
  name: `${status} handler ${code} text refusal fresh exact echo`,
  role: "refusal",
  at: "attempt",
  status,
  code,
  writer: "handler",
  keyEcho: "exact",
  respond: (key) =>
    refused(status, code, "the text is refused", key, { [TEXT_REFUSAL_HEADER]: "text" }),
});

test.each([textRefusal(408, "REQUEST_TIMEOUT"), textRefusal(429, "EDIT_QUEUE_FULL")])(
  "after a gateway page, $name leaves the write unsettled",
  async (answer) => {
    const { run, error } = await drive([kind("502 page"), answer]);

    expect(run.keys).toHaveLength(2);
    expect(error).toBeInstanceOf(DispatchWriteUnsettledError);
    expect((error as DispatchWriteUnsettledError).key).toBe(run.keys[0] as string);
  }
);

test("after a gateway page, a 400 text refusal echoing the key settles as Dispatch's refusal", async () => {
  const { run, error } = await drive([kind("502 page"), textRefusal(400, "INVALID_MARKDOWN")]);

  expect(run.keys).toHaveLength(2);
  expect(error).not.toBeInstanceOf(DispatchWriteUnsettledError);
  expect(error).toEqual(
    expect.objectContaining({ code: "INVALID_MARKDOWN", status: 400, fromDispatch: true })
  );
});

// If this test fails because it is brittle, delete it.
test("a /api/v2 NO_ROUTE answer is retried after 1, 2 and 4 s", async () => {
  const keys: (string | undefined)[] = [];
  const waits: number[] = [];
  const fetchImpl = async (_input: RequestInfo | URL, init: RequestInit = {}) => {
    const key = (init.headers as Record<string, string> | undefined)?.["Idempotency-Key"];
    keys.push(key);
    return keys.length <= 3
      ? refused(404, "NO_ROUTE", "no route for POST /api/v2/issues/DSP-1/comments")
      : json(posted, 201, key);
  };
  const client = new DispatchClient(BASE, bearerCredential("live"), fetchImpl as typeof fetch, {
    sleep: async (ms) => {
      waits.push(ms);
    },
  });

  expect(await client.comment("DSP-1", comment)).toMatchObject({ id: posted.id });
  expect(keys).toHaveLength(4);
  expect(new Set(keys).size).toBe(1);
  expect(waits).toHaveLength(3);
  for (const [index, base] of [1_000, 2_000, 4_000].entries()) {
    expect(waits[index]).toBeGreaterThanOrEqual(base * 0.75);
    expect(waits[index]).toBeLessThanOrEqual(base * 1.25);
  }
});

const ASKING_AGAIN: readonly (readonly Kind[])[] = [
  KINDS.filter((one) => one.role === "repeatable" && one.followsCommit === true),
  KINDS.filter(
    (one) => one.role === "repeatable" && one.followsCommit !== true && one.at === "attempt"
  ),
  [kind("no credential")],
  [kind("dead token")],
  [kind("no route")],
];

const ENDINGS: readonly Kind[] = [
  kind("201"),
  kind("201 un-echoed"),
  kind("200 portal page"),
  kind("200 empty"),
  kind("204"),
  kind("205"),
  kind("201 body outlives deadline"),
  kind("201 body stopped"),
  kind("422 KEY_REUSED exact echo"),
  kind("409 handler POSSIBLE_DUPLICATE fresh exact echo for the issue candidate list"),
  kind("503 handler CHECK_STATES_UNSETTLED fresh exact echo"),
  kind("503 handler CHECK_STATES_UNSETTLED replay"),
  kind("503 handler MERGE_BOT_STOP_UNCONFIRMED fresh exact echo"),
  kind("503 handler MERGE_BOT_STOP_UNCONFIRMED replay"),
  kind("409 KEY_COMMITTED"),
  kind("401 auth"),
  kind("403 page"),
  kind("308 redirect"),
  kind("304"),
  kind("no credential final"),
  kind("registration pending"),
  kind("trade unanswered"),
  kind("deadline in flight"),
  kind("stop in flight"),
  kind("deadline"),
  kind("stop"),
];

test(
  "every sequence of events up to the client's limits goes as the rule says",
  async () => {
    const findings = new Set<string>();
    let runs = 0;
    let longest = 0;
    const explore = async (prefix: readonly Kind[]): Promise<void> => {
      const { run, findings: found } = await judge(prefix);
      runs += 1;
      longest = Math.max(longest, run.consumed.length);
      for (const one of found) findings.add(one);
      if (!run.wantedMore || found.length > 0) return;
      for (const [index, choices] of ASKING_AGAIN.entries()) {
        const pick = choices[(prefix.length + index) % choices.length] as Kind;
        await explore([...prefix, pick]);
      }
      for (const ending of ENDINGS) {
        const { findings: endFound } = await judge([...prefix, ending]);
        runs += 1;
        for (const one of endFound) findings.add(one);
      }
    };
    await explore([]);
    expect(runs).toBeGreaterThan(1_000);
    expect(longest).toBeGreaterThan(5);
    expect([...findings].slice(0, 40)).toEqual([]);
  },
  TEST_LONG_GUARD_MS
);
