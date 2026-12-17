/** The Identity-Aware Proxy of the isolated signed-IAP pair (e2e/iap-pair.ts): the one listener on
 *  `DISPATCH_E2E_PORT` in front of the pair's two Dispatch processes on `DISPATCH_E2E_PORT_A` and
 *  `DISPATCH_E2E_PORT_B`, as Google's IAP stands in front of a deployment's load balancer.
 *
 *  - It holds a throwaway ES256 key made at its start, publishes it as a JWK set at
 *    `GET /_iap/keys` (the address both processes take as `bootConfig.IAPKeySetURL`), and signs a
 *    fresh assertion for each request it forwards, in IAP's own shape
 *    (testdata/identity/iap-assertion.google-account.runtime-verified.json): issuer
 *    `https://cloud.google.com/iap`, the pair's audience (`IAP_E2E_AUDIENCE`), the person's `sub`,
 *    `email` and `hd`, issued now and expiring ten minutes on. The person is the one the browser's
 *    `iap_e2e_person` cookie names among those `PUT /_iap/people` registered; a request with no
 *    such person goes on with no assertion, as IAP lets no such request through.
 *  - It strips every `X-Goog-*` header a request arrives with before it forwards it, the signed
 *    assertion and the unsigned identity headers alike, as IAP does: only what it signs reaches the
 *    pair through it. A row that sends a forged or wrong assertion sends it to a process directly,
 *    around this proxy, as a request that reached the app around IAP would (`POST /_iap/mint`
 *    makes such an assertion: wrong issuer, wrong audience, expired, or signed by another key that
 *    claims IAP's key id).
 *  - Each request goes to the other process from the last, starting with A; one carrying
 *    `X-Dispatch-E2E-Process: a|b` goes to that process. `GET /_iap/requests` lists what it
 *    forwarded, `[{path, method, upstream}]`.
 *
 *  It is a Bun program the pair's harness starts (e2e/harness-start.ts): it prints
 *  `iap fixture proxy on http://127.0.0.1:<port>` once it serves. */
import { generateKeyPairSync, type KeyObject, sign } from "node:crypto";

import { type DispatchProcess, processPinHeader } from "./harness-processes";
import {
  forwardedHeaders,
  isWebSocketUpgrade,
  type RelaySocket,
  relayHttp,
  relayWebSocket,
  requestBody,
  upstreamUrl,
} from "./http-relay";

/** The issuer every assertion IAP signs names (idtoken.IAPIssuer). */
const iapIssuer = "https://cloud.google.com/iap";
const keyId = "iap-e2e-key";

const audience = process.env.IAP_E2E_AUDIENCE ?? "";
if (!/^\/projects\/\d+\/(global|apps)\//.test(audience)) {
  throw new Error(
    `IAP_E2E_AUDIENCE must be an audience IAP signs, not ${JSON.stringify(audience)}`
  );
}
const upstreams: Record<DispatchProcess, string> = {
  a: `http://127.0.0.1:${Number(process.env.DISPATCH_E2E_PORT_A)}`,
  b: `http://127.0.0.1:${Number(process.env.DISPATCH_E2E_PORT_B)}`,
};

/** The key the pair trusts, and another that claims its key id, for a forged signature. */
const trusted = generateKeyPairSync("ec", { namedCurve: "P-256" });
const forger = generateKeyPairSync("ec", { namedCurve: "P-256" });

/** One person IAP signs in: an account's subject, its email, and its Workspace domain. */
interface IapPerson {
  readonly sub: string;
  readonly email: string;
  readonly hd: string;
}

let people = new Map<string, IapPerson>();
let forwarded: { path: string; method: string; upstream: DispatchProcess }[] = [];
let turn = 0;

/** How an assertion `POST /_iap/mint` makes is wrong, if it is: each one case IAP's verifier
 *  refuses (testdata/identity/iap-refusals.runtime-verified.json). */
type Forgery = "issuer" | "audience" | "expired" | "signature";

function base64url(value: string | Buffer): string {
  return Buffer.from(value).toString("base64url");
}

/** A compact ES256 JWS of `claims`, signed with `key` under IAP's key id. */
function signAssertion(claims: Record<string, unknown>, key: KeyObject): string {
  const input = `${base64url(JSON.stringify({ alg: "ES256", kid: keyId, typ: "JWT" }))}.${base64url(JSON.stringify(claims))}`;
  const signature = sign("sha256", Buffer.from(input), { dsaEncoding: "ieee-p1363", key });
  return `${input}.${base64url(signature)}`;
}

/** The assertion IAP signs for `person` now, or one made wrong by `forgery`. */
function assertionFor(person: IapPerson, forgery?: Forgery): string {
  const now = Math.floor(Date.now() / 1000);
  const expired = forgery === "expired";
  const claims = {
    aud: forgery === "audience" ? "/projects/123456789012/global/backendServices/1" : audience,
    email: person.email,
    exp: expired ? now - 120 : now + 600,
    hd: person.hd,
    iat: expired ? now - 720 : now,
    iss: forgery === "issuer" ? "https://accounts.google.com" : iapIssuer,
    sub: person.sub,
  };
  return signAssertion(claims, forgery === "signature" ? forger.privateKey : trusted.privateKey);
}

/** The person the browser's `iap_e2e_person` cookie names, if any. */
function personOf(request: Request): IapPerson | undefined {
  const id = /(?:^|;\s*)iap_e2e_person=([^;]+)/.exec(request.headers.get("cookie") ?? "")?.[1];
  return id === undefined ? undefined : people.get(decodeURIComponent(id));
}

/** `headers` as the pair receives them: every `X-Goog-*` header removed, and the assertion IAP
 *  signs for the request's person added. */
function iapHeaders(request: Request, websocket: boolean): Headers {
  const headers = forwardedHeaders(request.headers, websocket);
  for (const name of [...headers.keys()]) {
    if (name.toLowerCase().startsWith("x-goog-")) headers.delete(name);
  }
  headers.delete(processPinHeader);
  const host = request.headers.get("host");
  if (host !== null) headers.set("host", host);
  const person = personOf(request);
  if (person !== undefined) headers.set("X-Goog-IAP-JWT-Assertion", assertionFor(person));
  return headers;
}

function upstreamOf(request: Request): DispatchProcess {
  const pin = request.headers.get(processPinHeader);
  if (pin === "a" || pin === "b") return pin;
  return turn++ % 2 === 0 ? "a" : "b";
}

async function answerOwn(request: Request, pathname: string): Promise<Response> {
  if (pathname === "/_iap/keys" && request.method === "GET") {
    const jwk = trusted.publicKey.export({ format: "jwk" });
    return Response.json(
      { keys: [{ ...jwk, alg: "ES256", kid: keyId, use: "sig" }] },
      { headers: { "Cache-Control": "public, max-age=60" } }
    );
  }
  if (pathname === "/_iap/people" && request.method === "PUT") {
    people = new Map(Object.entries((await request.json()) as Record<string, IapPerson>));
    return new Response(null, { status: 204 });
  }
  if (pathname === "/_iap/mint" && request.method === "POST") {
    const asked = (await request.json()) as { person: string; forgery?: Forgery };
    const person = people.get(asked.person);
    if (person === undefined)
      return Response.json({ error: `no person ${asked.person}` }, { status: 400 });
    return Response.json({ assertion: assertionFor(person, asked.forgery) });
  }
  if (pathname === "/_iap/requests" && request.method === "GET") return Response.json(forwarded);
  if (pathname === "/_iap/reset" && request.method === "POST") {
    forwarded = [];
    turn = 0;
    return new Response(null, { status: 204 });
  }
  return Response.json(
    { error: `the IAP fixture proxy has no route ${request.method} ${pathname}` },
    { status: 404 }
  );
}

const listener = Bun.serve<RelaySocket>({
  hostname: "127.0.0.1",
  idleTimeout: 0,
  port: Number(process.env.DISPATCH_E2E_PORT ?? 0),
  async fetch(request, server) {
    const { pathname } = new URL(request.url);
    if (pathname.startsWith("/_iap/")) return answerOwn(request, pathname);
    const websocket = isWebSocketUpgrade(request);
    const headers = iapHeaders(request, websocket);
    const target = upstreamOf(request);
    if (websocket) {
      const url = upstreamUrl(request, upstreams[target], true);
      return server.upgrade(request, {
        data: { headers: Object.fromEntries(headers), pending: [], url: url.href },
      })
        ? undefined
        : new Response("WebSocket upgrade failed", { status: 400 });
    }
    const url = upstreamUrl(request, upstreams[target], false);
    forwarded.push({
      method: request.method,
      path: `${url.pathname}${url.search}`,
      upstream: target,
    });
    return relayHttp(request, url, headers, await requestBody(request));
  },
  websocket: relayWebSocket<RelaySocket>(),
});

console.log(`iap fixture proxy on ${listener.url.origin}`);
