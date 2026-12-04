import { expect, test } from "bun:test";
import type { TradedToken } from "@legion/envoy-client/broker-credential";
import { rowGuard } from "./bounds";
import {
  ask,
  call,
  type GithubEventAnswer,
  type GithubEventSteps,
  githubEvent,
  type Relay,
  type RelayFrame,
  receive,
} from "./outside-agent-probe";

const accepted = "fixture-accepted-token";
const unauthenticated = { code: "UNAUTHENTICATED" };
const scopeRequired = { code: "OAUTH_SCOPE_REQUIRED" };
const created = { id: "fixture-created" };
type ProofRequest = Parameters<TradedToken["key"]["proof"]>[0];

function tradedToken(accessToken: string, signed: ProofRequest[]): TradedToken {
  return {
    token: {
      accessToken,
      tokenType: "DPoP",
      expiresAt: new Date(Date.now() + 60_000),
      credentialId: "",
      credentialExpiresAt: null,
      scope: "",
      approveRequest: null,
    },
    key: {
      publicJwk: { kty: "EC", crv: "P-256" },
      async proof(request) {
        signed.push(request);
        return `proof-for-${accessToken}`;
      },
      connectionProof() {
        throw new Error("the HTTP probe does not sign a NATS connection");
      },
    },
    session: "probe-test",
    identity: "probe-test",
  };
}

interface Seen {
  readonly method: string;
  readonly path: string;
  readonly authorization: string | null;
  readonly dpop: string | null;
}

async function withDispatch(run: (base: string, seen: readonly Seen[]) => Promise<void>) {
  const seen: Seen[] = [];
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch({ method, url, headers }) {
      const { pathname, search } = new URL(url);
      const authorization = headers.get("authorization");
      const dpop = headers.get("dpop");
      seen.push({ method, path: pathname + search, authorization, dpop });
      if (authorization !== `DPoP ${accepted}` || dpop !== `proof-for-${accepted}`) {
        return Response.json(unauthenticated, { status: 401 });
      }
      switch (pathname) {
        case "/api/v1/whoami":
          return Response.json({ kind: "agent" });
        case "/api/v1/me/agent-tokens":
          return Response.json(created, { status: 201 });
        case "/api/v1/credential-requests/fixture/approve":
          return Response.json(scopeRequired, { status: 403 });
        default:
          return Response.json({ code: "NOT_FOUND" }, { status: 404 });
      }
    },
  });
  try {
    await run(server.url.origin, seen);
  } finally {
    await server.stop(true);
  }
}

test(
  "call sends the DPoP token and a proof of the method and URL to a Dispatch path, as the stand-in reads them",
  () =>
    withDispatch(async (base, seen) => {
      const signed: ProofRequest[] = [];
      const path = "/api/v1/whoami?detail=yes";
      const url = `${base}${path}`;
      const answer = await call("GET", url, undefined, tradedToken(accepted, signed));
      expect(answer).toEqual({ status: 200, body: { kind: "agent" } });
      expect(signed).toEqual([{ method: "GET", url, accessToken: accepted }]);
      expect(seen).toEqual([
        { method: "GET", path, authorization: `DPoP ${accepted}`, dpop: `proof-for-${accepted}` },
      ]);
    }),
  rowGuard()
);

test(
  "call passes a 201 and a 403 with its code through as one send's status and body",
  () =>
    withDispatch(async (base, seen) => {
      const signed: ProofRequest[] = [];
      const traded = tradedToken(accepted, signed);
      const create = "/api/v1/me/agent-tokens";
      const approve = "/api/v1/credential-requests/fixture/approve";
      expect(await call("POST", `${base}${create}`, { label: "fixture" }, traded)).toEqual({
        status: 201,
        body: created,
      });
      expect(seen).toHaveLength(1);
      expect(await call("POST", `${base}${approve}`, {}, traded)).toEqual({
        status: 403,
        body: scopeRequired,
      });
      expect(seen.map(({ method, path }) => [method, path])).toEqual([
        ["POST", create],
        ["POST", approve],
      ]);
      expect(signed).toHaveLength(2);
    }),
  rowGuard()
);

test(
  "call with a token the stand-in refuses reads its 401 and its code, and the stand-in saw that token's DPoP header",
  () =>
    withDispatch(async (base, seen) => {
      const wrong = "fixture-refused-token";
      const signed: ProofRequest[] = [];
      const path = "/api/v1/whoami";
      const url = `${base}${path}`;
      expect(await call("GET", url, undefined, tradedToken(wrong, signed))).toEqual({
        status: 401,
        body: unauthenticated,
      });
      expect(signed).toEqual([{ method: "GET", url, accessToken: wrong }]);
      expect(seen).toEqual([
        { method: "GET", path, authorization: `DPoP ${wrong}`, dpop: `proof-for-${wrong}` },
      ]);
    }),
  rowGuard()
);

const githubTopic = "notifications.github.fixture.>";
const githubSubject = "notifications.github.fixture.push";
const wanted = "fixture message";
const ownSubject = "notifications.envoy.deliver.fixture";
const subscriptionAnswer: RelayFrame = { op: "err", sid: 2, code: "subject_not_granted" };
const matchingEvent: RelayFrame = { op: "msg", subject: githubSubject };

// The real loops reach a deadline in the same test process, without changing the CLI's bounds.
const waitMs = 200;
// A matching frame is available after the bound, so an old loop that drains past it fails the row.
const lateMs = 2 * waitMs;
// Allow scheduling between close and reopen, but not a fixed pause like the old one-second wait.
const reopenSlackMs = 75;

function fakeRelay(frames: AsyncGenerator<RelayFrame>, close?: () => void) {
  const closed = Promise.withResolvers<Awaited<Relay["closed"]>>();
  const settleClose = () => closed.resolve({ code: 1000, at: Date.now() });
  const relay: Relay = {
    socket: { send() {}, close: close ?? settleClose },
    frames,
    closed: closed.promise,
  };
  return { relay, settleClose };
}

async function* framesOf(...frames: RelayFrame[]): AsyncGenerator<RelayFrame> {
  yield* frames;
}

async function* noiseThen(late: RelayFrame, first?: RelayFrame): AsyncGenerator<RelayFrame> {
  const lateAt = Date.now() + lateMs;
  if (first !== undefined) yield first;
  // Every read gets another queued frame; in particular, a zero-ms timer cannot stop the stream.
  const unrelated: RelayFrame = { op: "err", code: "unrelated" };
  while (Date.now() < lateAt) yield unrelated;
  yield late;
}

const githubSteps = {
  follow: () => Promise.resolve({ status: 200, body: null }),
  trade: () => Promise.resolve(),
  ownSubject: () => ownSubject,
} satisfies Omit<GithubEventSteps, "open">;

test(
  "ask ends at its named bound when frames come that never answer it",
  async () => {
    const { relay } = fakeRelay(noiseThen(subscriptionAnswer));
    const startedAt = Date.now();
    await expect(ask(relay, ownSubject, waitMs)).rejects.toThrow(
      "the relay socket gave no answer to a sub of agentstream.outside-e2e.frames"
    );
    expect(Date.now()).toBeGreaterThanOrEqual(startedAt + waitMs);
  },
  rowGuard("short")
);

test(
  "github-event opens another socket once the last one has closed, inside its wait",
  async () => {
    const calls: string[] = [];
    const answers: GithubEventAnswer[] = [];
    let closedAt: number | undefined;
    const closeRequested = Promise.withResolvers<void>();
    const first = fakeRelay(framesOf(subscriptionAnswer), closeRequested.resolve);
    const second = fakeRelay(framesOf(subscriptionAnswer, matchingEvent));
    let opens = 0;
    const finished = githubEvent(
      githubTopic,
      waitMs,
      {
        ...githubSteps,
        follow: () => {
          calls.push("follow");
          return githubSteps.follow();
        },
        trade: () => {
          calls.push("trade");
          return githubSteps.trade();
        },
        open: () => {
          calls.push("open");
          opens += 1;
          if (opens === 1) return Promise.resolve(first.relay);
          if (closedAt === undefined)
            throw new Error("the second socket opened before the first closed");
          expect(performance.now() - closedAt).toBeLessThan(reopenSlackMs);
          return Promise.resolve(second.relay);
        },
      },
      (answer) => answers.push(answer)
    );
    // The row controls when close settles, independently of the frame stream ending.
    const closing = await Promise.race([
      closeRequested.promise.then(() => true),
      finished.then(() => false),
    ]);
    expect(closing).toBe(true);
    const callsBeforeClose = [...calls];
    first.settleClose();
    closedAt = performance.now();
    calls.push("closed");
    await finished;
    expect(callsBeforeClose).toEqual(["follow", "open"]);
    expect(calls).toEqual(["follow", "open", "closed", "trade", "follow", "open"]);
    expect(answers).toEqual([
      { status: 200, code: null, detail: null, event: githubSubject, sockets: 2 },
    ]);
  },
  rowGuard("short")
);

test(
  "github-event ends at its deadline with no event while unrelated frames keep coming through it",
  async () => {
    const { relay } = fakeRelay(noiseThen(matchingEvent, subscriptionAnswer));
    const answers: GithubEventAnswer[] = [];
    const startedAt = Date.now();
    await githubEvent(
      githubTopic,
      waitMs,
      { ...githubSteps, open: () => Promise.resolve(relay) },
      (answer) => answers.push(answer)
    );
    expect(answers).toEqual([{ status: 200, code: null, detail: null, event: null, sockets: 1 }]);
    expect(Date.now()).toBeGreaterThanOrEqual(startedAt + waitMs);
  },
  rowGuard("short")
);

test(
  "receive ends at its deadline with nothing received while unrelated frames keep coming through it",
  async () => {
    const message: RelayFrame = {
      op: "msg",
      data: Buffer.from(
        JSON.stringify({
          event_id: "fixture",
          source: "agent",
          source_event_id: "fixture",
          source_session: "sender",
          topic: "notifications.envoy.deliver.fixture",
          dedupe_key: "fixture",
          issued_at: Date.now(),
          payload_summary: wanted,
          trace_id: "fixture",
        })
      ).toString("base64"),
    };
    const { relay } = fakeRelay(noiseThen(message));
    const startedAt = Date.now();
    const answer = await receive(relay, wanted, waitMs);
    expect(answer).toEqual({ read: null, from: null, at: expect.any(Number) });
    expect(answer.at).toBeGreaterThanOrEqual(startedAt + waitMs);
  },
  rowGuard("short")
);
