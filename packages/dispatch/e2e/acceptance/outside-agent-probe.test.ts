import { expect, test } from "bun:test";
import type { TradedToken } from "@legion/envoy-client/broker-credential";
import { rowGuard } from "./bounds";
import { call } from "./outside-agent-probe";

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
