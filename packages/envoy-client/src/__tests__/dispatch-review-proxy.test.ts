// packages/envoy-client/src/__tests__/dispatch-review-proxy.test.ts
//
// A review sent through Cipher's proxy: when a box sign-in's token lacks approve and the broker
// serves the approve capability, the credential has an approve route
// (`RequestCredential.approveRoute`). `reviewArtifact` sends the review there - to the Dispatch
// URL's own host, through the proxy the route names, with the proxy's password in its URL and
// the placeholder as `Authorization: DPoP <placeholder>`. The connection trusts the route's
// authority and the request carries no proof of this process's key. A credential with no approve
// route sends the review directly, and a Dispatch URL the route does not reach sends nothing.
// Either way the review is a keyed write: each stand-in of Dispatch answers through its keyed
// layer (`keyedLayer`), which names the write's key back on each 2xx, and the 2xx is the route's
// declared answer (`routeAnswer`), which the client reads into the review's row.

import { expect, test } from "bun:test";
import { createServer } from "node:net";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { keyedLayer } from "../../test/keyed-layer";
import { routeAnswer } from "../../test/route-answers";
import type { ApproveRoute, RequestCredential } from "../bearer";
import {
  DISPATCH_WRITE_RETRY,
  DispatchClient,
  DispatchServiceError,
  DispatchUnreachableError,
  type DispatchWriteRetry,
  DispatchWriteUnsettledError,
} from "../dispatch-http";

const PLACEHOLDER = `agent-secrets-placeholder-approve-${"B".repeat(32)}`;
const PROXY_PASSWORD = `airlock-${"p7".repeat(16)}`;
const AUTHORITY = "-----BEGIN CERTIFICATE-----\nproxy\n-----END CERTIFICATE-----\n";
const ROUTE: ApproveRoute = {
  placeholder: PLACEHOLDER,
  proxyPassword: PROXY_PASSWORD,
  proxyUrl: "http://proxy.example:3128",
  caCertificate: AUTHORITY,
  hosts: ["dispatch.example"],
};
const REVIEW = routeAnswer("POST /api/v1/artifacts/{id}/versions/{number}/reviews", {
  artifact_id: "artifact-1",
  version: 3,
  state: "approved",
});

/** A credential whose own headers are a bearer's, with `route` as its approve route. */
function credential(
  route: ApproveRoute | undefined
): RequestCredential & { readonly asked: number[] } {
  const asked: number[] = [];
  const token = fixtureSecret("box");
  return {
    asked,
    scheme: "DPoP",
    headers: () => ({ Authorization: `DPoP ${token}`, DPoP: "a-proof-of-the-box-key" }),
    approveRoute: async () => {
      asked.push(1);
      return route;
    },
    secret: () => token,
  };
}

interface Sent {
  readonly url: string;
  readonly init: RequestInit & { readonly proxy?: string; readonly tls?: { readonly ca?: string } };
}

/** A fetch that answers `status` with `body` through Dispatch's keyed layer and keeps what it was
 *  sent. */
function recordingFetch(status: number, body: unknown): typeof fetch & { readonly sent: Sent[] } {
  const sent: Sent[] = [];
  const impl = keyedLayer(
    async (input: Parameters<typeof fetch>[0], init?: RequestInit): Promise<Response> => {
      sent.push({ url: String(input), init: (init ?? {}) as Sent["init"] });
      return Response.json(body, { status });
    }
  );
  return Object.assign(impl, { sent, preconnect: () => {} }) as typeof fetch & {
    readonly sent: Sent[];
  };
}

test("a person's review uses the proxy password in the proxy URL and the placeholder in Authorization", async () => {
  const fetchImpl = recordingFetch(201, REVIEW);
  const client = new DispatchClient("https://dispatch.example", credential(ROUTE), fetchImpl);
  const actor = { kind: "session" as const, id: "the-existing-session" };
  const review = await client.reviewArtifact("artifact-1", 3, { state: "approved", actor });
  expect(review as unknown).toEqual(REVIEW);
  expect(fetchImpl.sent).toHaveLength(1);
  const [sent] = fetchImpl.sent;
  expect(sent?.url).toBe("https://dispatch.example/api/v1/artifacts/artifact-1/versions/3/reviews");
  expect(sent?.init.method).toBe("POST");
  const proxy = new URL(sent?.init.proxy ?? "");
  expect(`${proxy.protocol}//${proxy.host}`).toBe("http://proxy.example:3128");
  expect(proxy.username).toBe("agent");
  expect(proxy.password).toBe(PROXY_PASSWORD);
  expect(sent?.init.tls?.ca).toBe(AUTHORITY);
  const headers = new Headers(sent?.init.headers);
  expect(headers.get("Authorization")).toBe(`DPoP ${PLACEHOLDER}`);
  expect(headers.get("DPoP")).toBeNull();
  expect(JSON.parse(String(sent?.init.body))).toEqual({ state: "approved", actor });
});

test("a legacy approve route uses the placeholder for both the proxy password and Authorization", async () => {
  const fetchImpl = recordingFetch(201, REVIEW);
  const client = new DispatchClient(
    "https://dispatch.example",
    credential({ ...ROUTE, proxyPassword: PLACEHOLDER }),
    fetchImpl
  );
  await client.reviewArtifact("artifact-1", 3, { state: "approved" });
  const [sent] = fetchImpl.sent;
  expect(new URL(sent?.init.proxy ?? "").password).toBe(PLACEHOLDER);
  expect(new Headers(sent?.init.headers).get("Authorization")).toBe(`DPoP ${PLACEHOLDER}`);
});

test("a credential with no approve route sends the review as before, with its own headers", async () => {
  const fetchImpl = recordingFetch(201, REVIEW);
  const box = credential(undefined);
  const client = new DispatchClient("https://dispatch.example", box, fetchImpl);
  await client.reviewArtifact("artifact-1", 3, { state: "approved" });
  expect(box.asked).toHaveLength(1);
  expect(fetchImpl.sent).toHaveLength(1);
  const [sent] = fetchImpl.sent;
  expect(sent?.init.proxy).toBeUndefined();
  expect(new Headers(sent?.init.headers).get("DPoP")).toBe("a-proof-of-the-box-key");
});

test("a Dispatch URL the approve route does not reach sends nothing", async () => {
  for (const base of [
    "https://other.example",
    "http://dispatch.example",
    "https://dispatch.example:8443",
  ]) {
    const fetchImpl = recordingFetch(201, REVIEW);
    const client = new DispatchClient(base, credential(ROUTE), fetchImpl);
    const refused = await client.reviewArtifact("artifact-1", 3, { state: "approved" }).then(
      () => null,
      (error: unknown) => error as Error
    );
    expect(refused?.message ?? "").toContain("dispatch.example");
    expect(refused?.message ?? "").not.toContain(PLACEHOLDER);
    expect(fetchImpl.sent).toHaveLength(0);
  }
});

test("Dispatch's own refusal of a review through the proxy (no proxy headers) is Dispatch's answer, without the placeholder", async () => {
  const fetchImpl = recordingFetch(403, { code: "NOT_ALLOWED", error: "not allowed by rule" });
  const client = new DispatchClient("https://dispatch.example", credential(ROUTE), fetchImpl);
  const refused = await client.reviewArtifact("artifact-1", 3, { state: "approved" }).then(
    () => null,
    (error: unknown) => error
  );
  expect(refused).toBeInstanceOf(DispatchServiceError);
  const refusal = refused as DispatchServiceError;
  expect([refusal.code, refusal.status, refusal.fromDispatch]).toEqual(["NOT_ALLOWED", 403, true]);
  expect(refusal.message).not.toContain(PLACEHOLDER);
});

/** The production pacing with no time passing: every pause returns at once and the clock stands
 *  still, so a write asks every attempt its schedule allows within the test. */
const NO_WAIT: DispatchWriteRetry = {
  ...DISPATCH_WRITE_RETRY,
  pause: async () => {},
  now: () => 0,
};

/** A fetch that rejects the first `failures` requests as a fetch that reached no server does (a
 *  TypeError), then answers 201 with the review through Dispatch's keyed layer, and keeps what
 *  each request was sent. */
function unreachableThen(failures: number): typeof fetch & { readonly sent: Sent[] } {
  const sent: Sent[] = [];
  const impl = keyedLayer(
    async (input: Parameters<typeof fetch>[0], init?: RequestInit): Promise<Response> => {
      sent.push({ url: String(input), init: (init ?? {}) as Sent["init"] });
      if (sent.length <= failures)
        throw new TypeError("Unable to connect. Is the computer able to access the url?");
      return Response.json(REVIEW, { status: 201 });
    }
  );
  return Object.assign(impl, { sent, preconnect: () => {} }) as typeof fetch & {
    readonly sent: Sent[];
  };
}

test("a review through the proxy is a keyed write: one Idempotency-Key, asked again under it", async () => {
  const fetchImpl = unreachableThen(1);
  const client = new DispatchClient("https://dispatch.example", credential(ROUTE), fetchImpl, {
    writeRetry: NO_WAIT,
  });
  const review = await client.reviewArtifact("artifact-1", 3, { state: "approved" });
  expect(review as unknown).toEqual(REVIEW);
  expect(fetchImpl.sent).toHaveLength(2);
  const keys = fetchImpl.sent.map((sent) => new Headers(sent.init.headers).get("Idempotency-Key"));
  expect(keys[0]).toMatch(/^[0-9a-f-]{36}$/);
  expect(keys[1]).toBe(keys[0]);
  for (const sent of fetchImpl.sent) {
    expect(new URL(sent.init.proxy ?? "").host).toBe("proxy.example:3128");
    expect(sent.init.tls?.ca).toBe(AUTHORITY);
    expect(new Headers(sent.init.headers).get("Authorization")).toBe(`DPoP ${PLACEHOLDER}`);
    expect(new Headers(sent.init.headers).get("DPoP")).toBeNull();
  }
});

test("a review the proxy never answers names Cipher's proxy, never this process's configuration", async () => {
  const fetchImpl = unreachableThen(Number.POSITIVE_INFINITY);
  const client = new DispatchClient("https://dispatch.example", credential(ROUTE), fetchImpl, {
    writeRetry: NO_WAIT,
  });
  const refused = await client.reviewArtifact("artifact-1", 3, { state: "approved" }).then(
    () => null,
    (error: unknown) => error as Error
  );
  expect(fetchImpl.sent.length).toBe(DISPATCH_WRITE_RETRY.pausesMs.length + 1);
  const message = refused?.message ?? "";
  expect(message).toContain("Cipher's proxy at http://proxy.example:3128");
  expect(message).not.toContain("restart this agent process");
  expect(message).not.toContain(PLACEHOLDER);
});

/** The proxy's own answer, as record.go writes it: `text/plain` "airlock: …", its code in
 *  `Cipher-Proxy-Code` and whether the request may have left it in `Cipher-Proxy-Forwarded`. */
function proxyAnswer(status: number, code: string, forwarded: "false" | "unknown"): Response {
  return new Response(`airlock: ${code.toLowerCase().replaceAll("_", " ")}\n`, {
    status,
    headers: {
      "Content-Type": "text/plain; charset=utf-8",
      "Cipher-Proxy-Code": code,
      "Cipher-Proxy-Forwarded": forwarded,
    },
  });
}

/** A fetch that answers each request with the next of `answers` (the last one from then on)
 *  through Dispatch's keyed layer, which names the key back on a 2xx alone, and keeps what it was
 *  sent. */
function scriptedFetch(answers: readonly (() => Response)[]): typeof fetch & {
  readonly sent: Sent[];
} {
  const sent: Sent[] = [];
  const impl = keyedLayer(
    async (input: Parameters<typeof fetch>[0], init?: RequestInit): Promise<Response> => {
      sent.push({ url: String(input), init: (init ?? {}) as Sent["init"] });
      const answer = answers[Math.min(sent.length, answers.length) - 1];
      if (answer === undefined) throw new Error("scriptedFetch was given no answer");
      return answer();
    }
  );
  return Object.assign(impl, { sent, preconnect: () => {} }) as typeof fetch & {
    readonly sent: Sent[];
  };
}

test("the proxy's own refusal, before anything left it, names the proxy and its code and says a new review trades a new grant", async () => {
  const fetchImpl = scriptedFetch([() => proxyAnswer(407, "GRANT_NOT_LIVE", "false")]);
  const client = new DispatchClient("https://dispatch.example", credential(ROUTE), fetchImpl, {
    writeRetry: NO_WAIT,
  });
  const refused = await client.reviewArtifact("artifact-1", 3, { state: "approved" }).then(
    () => null,
    (error: unknown) => error
  );
  expect(fetchImpl.sent).toHaveLength(1);
  expect(refused).toBeInstanceOf(DispatchServiceError);
  const refusal = refused as DispatchServiceError;
  expect([refusal.code, refusal.status, refusal.fromDispatch]).toEqual([
    "GRANT_NOT_LIVE",
    407,
    false,
  ]);
  expect(refusal.message).toContain("Cipher's proxy at http://proxy.example:3128");
  expect(refusal.message).toContain("nothing reached Dispatch");
  expect(refusal.message).toContain("a new `dispatch review` trades a new grant");
  expect(refusal.message).not.toContain("Dispatch URL");
  expect(refusal.message).not.toContain(PLACEHOLDER);
});

test("a proxy refusal redacts the placeholder, the proxy URL's password, and its Basic credential", async () => {
  const basic = btoa(`agent:${PROXY_PASSWORD}`);
  const fetchImpl = scriptedFetch([
    () =>
      new Response(
        `airlock: grant not live for ${PLACEHOLDER}; http://agent:${PROXY_PASSWORD}@proxy.example:3128 and Basic ${basic}`,
        {
          status: 407,
          headers: {
            "Content-Type": "text/plain; charset=utf-8",
            "Cipher-Proxy-Code": "GRANT_NOT_LIVE",
            "Cipher-Proxy-Forwarded": "false",
          },
        }
      ),
  ]);
  const client = new DispatchClient("https://dispatch.example", credential(ROUTE), fetchImpl, {
    writeRetry: NO_WAIT,
  });
  const refused = await client.reviewArtifact("artifact-1", 3, { state: "approved" }).then(
    () => null,
    (error: unknown) => error
  );
  expect(refused).toBeInstanceOf(DispatchServiceError);
  const refusal = refused as DispatchServiceError;
  expect(refusal.code).toBe("GRANT_NOT_LIVE");
  expect(refusal.message).toContain(
    "grant not live for [redacted]; http://agent:[redacted]@proxy.example:3128 and Basic [redacted]"
  );
  expect(refusal.message).not.toContain(PLACEHOLDER);
  expect(refusal.message).not.toContain(PROXY_PASSWORD);
  expect(refusal.message).not.toContain(basic);
});

// The proxy's own answer before anything left it is read by the one outage rule
// (`@legion/contracts/http-status`'s `outage`): a 408, a 429 or a 5xx is asked again under the key,
// and any other status is the proxy's refusal, sent once. The proxy writes a 408 or a 429 itself
// only where it passes on a token endpoint's status (`TOKEN_EXCHANGE_REFUSED`).
for (const [status, code] of [
  [408, "TOKEN_EXCHANGE_REFUSED"],
  [429, "TOKEN_EXCHANGE_REFUSED"],
  [500, "TOKEN_EXCHANGE_REFUSED"],
  [502, "UPSTREAM_UNREACHABLE"],
  [503, "TOKEN_EXCHANGE_REFUSED"],
] as const) {
  test(`the proxy's own ${status} ${code}, before anything left it, is asked again under the write's key`, async () => {
    const fetchImpl = scriptedFetch([
      () => proxyAnswer(status, code, "false"),
      () => Response.json(REVIEW, { status: 201 }),
    ]);
    const client = new DispatchClient("https://dispatch.example", credential(ROUTE), fetchImpl, {
      writeRetry: NO_WAIT,
    });
    const review = await client.reviewArtifact("artifact-1", 3, { state: "approved" });
    expect(review as unknown).toEqual(REVIEW);
    const keys = fetchImpl.sent.map((sent) =>
      new Headers(sent.init.headers).get("Idempotency-Key")
    );
    expect(keys).toHaveLength(2);
    expect(keys[1]).toBe(keys[0]);
  });
}

for (const status of [400, 403, 409]) {
  test(`the proxy's own ${status}, before anything left it, is its refusal, sent once`, async () => {
    const fetchImpl = scriptedFetch([
      () => proxyAnswer(status, "TOKEN_EXCHANGE_REFUSED", "false"),
      () => Response.json(REVIEW, { status: 201 }),
    ]);
    const client = new DispatchClient("https://dispatch.example", credential(ROUTE), fetchImpl, {
      writeRetry: NO_WAIT,
    });
    const refused = await client.reviewArtifact("artifact-1", 3, { state: "approved" }).then(
      () => null,
      (error: unknown) => error
    );
    expect(fetchImpl.sent).toHaveLength(1);
    expect(refused).toBeInstanceOf(DispatchServiceError);
    expect((refused as DispatchServiceError).status).toBe(status);
  });
}

test("the proxy's answer after the review may have reached Dispatch leaves the review unsettled, with its key", async () => {
  const fetchImpl = scriptedFetch([() => proxyAnswer(407, "GRANT_NOT_LIVE", "unknown")]);
  const client = new DispatchClient("https://dispatch.example", credential(ROUTE), fetchImpl, {
    writeRetry: NO_WAIT,
  });
  const ended = await client.reviewArtifact("artifact-1", 3, { state: "approved" }).then(
    () => null,
    (error: unknown) => error
  );
  expect(ended).toBeInstanceOf(DispatchWriteUnsettledError);
  const unsettled = ended as DispatchWriteUnsettledError;
  const keys = new Set(
    fetchImpl.sent.map((sent) => new Headers(sent.init.headers).get("Idempotency-Key"))
  );
  // A keyed write carries its key (DispatchWriteUnsettledError).
  expect(unsettled.key).toBeString();
  expect([...keys]).toEqual([unsettled.key ?? null]);
  expect(fetchImpl.sent.length).toBeGreaterThan(1);
  expect(unsettled.message).toContain("Cipher's proxy");
  expect(unsettled.message).not.toContain("Dispatch URL");
  expect(unsettled.message).not.toContain(PLACEHOLDER);
});

test("after an answer that may have reached Dispatch, the proxy's refusal on the retry leaves the review unsettled and neither says nothing reached Dispatch nor advises a new review", async () => {
  const fetchImpl = scriptedFetch([
    () => proxyAnswer(407, "GRANT_NOT_LIVE", "unknown"),
    () => proxyAnswer(407, "GRANT_NOT_LIVE", "false"),
  ]);
  const client = new DispatchClient("https://dispatch.example", credential(ROUTE), fetchImpl, {
    writeRetry: NO_WAIT,
  });
  const ended = await client.reviewArtifact("artifact-1", 3, { state: "approved" }).then(
    () => null,
    (error: unknown) => error
  );
  expect(fetchImpl.sent).toHaveLength(2);
  expect(ended).toBeInstanceOf(DispatchWriteUnsettledError);
  const message = (ended as DispatchWriteUnsettledError).message;
  expect(message).toContain("GRANT_NOT_LIVE");
  expect(message).toContain("Cipher's proxy");
  expect(message).not.toContain("nothing reached Dispatch");
  expect(message).not.toContain("a new `dispatch review` trades a new grant");
  expect(message).toContain("read the write back");
});

/** A fetch that takes each step in turn (the last one from then on): a step that answers is the
 *  answer (a 2xx behind Dispatch's keyed layer, `keyedLayer`), one that names no answer rejects as
 *  a fetch that reached no server does. */
function stepFetch(steps: readonly ((() => Response) | "unreachable")[]): typeof fetch & {
  readonly sent: Sent[];
} {
  const sent: Sent[] = [];
  const impl = keyedLayer(
    async (input: Parameters<typeof fetch>[0], init?: RequestInit): Promise<Response> => {
      sent.push({ url: String(input), init: (init ?? {}) as Sent["init"] });
      const step = steps[Math.min(sent.length, steps.length) - 1];
      if (step === undefined) throw new Error("stepFetch was given no step");
      if (step === "unreachable") {
        throw new TypeError("Unable to connect. Is the computer able to access the url?");
      }
      return step();
    }
  );
  return Object.assign(impl, { sent, preconnect: () => {} }) as typeof fetch & {
    readonly sent: Sent[];
  };
}

test("after an answer that may have reached Dispatch, an unreachable proxy on the retries leaves the review unsettled with no advice to send it again", async () => {
  const fetchImpl = stepFetch([() => proxyAnswer(407, "GRANT_NOT_LIVE", "unknown"), "unreachable"]);
  const client = new DispatchClient("https://dispatch.example", credential(ROUTE), fetchImpl, {
    writeRetry: NO_WAIT,
  });
  const ended = await client.reviewArtifact("artifact-1", 3, { state: "approved" }).then(
    () => null,
    (error: unknown) => error
  );
  expect(fetchImpl.sent).toHaveLength(DISPATCH_WRITE_RETRY.pausesMs.length + 1);
  expect(ended).toBeInstanceOf(DispatchWriteUnsettledError);
  const message = (ended as DispatchWriteUnsettledError).message;
  expect(message).toContain("Cipher's proxy at http://proxy.example:3128");
  expect(message).toContain("The proxy is the secrets broker's.");
  expect(message).not.toContain("restart this agent process");
  expect(message).not.toContain("sent again");
  expect(message).not.toContain("a new `dispatch review`");
  expect(message).toContain("read the write back");
});

test("when only the last attempt may have reached Dispatch, the proxy's refusal names that attempt, not an earlier one", async () => {
  const fetchImpl = scriptedFetch([
    () => proxyAnswer(503, "GRANT_UNREADABLE", "false"),
    () => proxyAnswer(503, "GRANT_UNREADABLE", "false"),
    () => proxyAnswer(503, "GRANT_UNREADABLE", "false"),
    () => proxyAnswer(503, "GRANT_UNREADABLE", "false"),
    () => proxyAnswer(503, "GRANT_UNREADABLE", "unknown"),
  ]);
  const client = new DispatchClient("https://dispatch.example", credential(ROUTE), fetchImpl, {
    writeRetry: NO_WAIT,
  });
  const ended = await client.reviewArtifact("artifact-1", 3, { state: "approved" }).then(
    () => null,
    (error: unknown) => error
  );
  expect(fetchImpl.sent).toHaveLength(DISPATCH_WRITE_RETRY.pausesMs.length + 1);
  expect(ended).toBeInstanceOf(DispatchWriteUnsettledError);
  const message = (ended as DispatchWriteUnsettledError).message;
  expect(message).toContain("GRANT_UNREADABLE");
  expect(message).not.toContain("earlier attempt");
  expect(message).toContain("this attempt may have reached Dispatch");
  expect(message).not.toContain("a new `dispatch review`");
});

test("when the proxy refuses every attempt and only the last refusal may have left it, the unsettled write names no earlier attempt", async () => {
  const fetchImpl = scriptedFetch([
    () => proxyAnswer(503, "GRANT_UNREADABLE", "false"),
    () => proxyAnswer(503, "GRANT_UNREADABLE", "false"),
    () => proxyAnswer(503, "GRANT_UNREADABLE", "false"),
    () => proxyAnswer(503, "GRANT_UNREADABLE", "false"),
    () => proxyAnswer(407, "GRANT_NOT_LIVE", "unknown"),
  ]);
  const client = new DispatchClient("https://dispatch.example", credential(ROUTE), fetchImpl, {
    writeRetry: NO_WAIT,
  });
  const ended = await client.reviewArtifact("artifact-1", 3, { state: "approved" }).then(
    () => null,
    (error: unknown) => error
  );
  expect(fetchImpl.sent).toHaveLength(DISPATCH_WRITE_RETRY.pausesMs.length + 1);
  expect(ended).toBeInstanceOf(DispatchWriteUnsettledError);
  const message = (ended as DispatchWriteUnsettledError).message;
  expect(message).toContain("GRANT_NOT_LIVE");
  expect(message).toContain("this attempt may have reached Dispatch");
  expect(message).not.toContain("earlier attempt");
});

test("a proxy that refuses the connection on every attempt says the review can be sent again once the broker answers", async () => {
  const sent: Sent[] = [];
  const impl = async (
    input: Parameters<typeof fetch>[0],
    init?: RequestInit
  ): Promise<Response> => {
    sent.push({ url: String(input), init: (init ?? {}) as Sent["init"] });
    // Bun rejects a refused connection with a TypeError carrying the errno code (errors.ts).
    throw Object.assign(
      new TypeError("Unable to connect. Is the computer able to access the url?"),
      {
        code: "ECONNREFUSED",
      }
    );
  };
  const fetchImpl = Object.assign(impl, { preconnect: () => {} }) as typeof fetch;
  const client = new DispatchClient("https://dispatch.example", credential(ROUTE), fetchImpl, {
    writeRetry: NO_WAIT,
  });
  const ended = await client.reviewArtifact("artifact-1", 3, { state: "approved" }).then(
    () => null,
    (error: unknown) => error
  );
  expect(sent.length).toBeGreaterThan(0);
  expect(ended).toBeInstanceOf(DispatchUnreachableError);
  const message = (ended as DispatchUnreachableError).message;
  expect(message).toContain("Cipher's proxy at http://proxy.example:3128");
  expect(message).toContain("The review can be sent again once the broker answers.");
  expect(message).not.toContain("restart this agent process");
});

/**
 * A proxy that refuses every CONNECT itself, as Cipher's proxy does when a placeholder's grant is
 * not live (`proxy.go`, `refuseCredential`, 407) or its store cannot be read (`fail`, 503): its own
 * answer with `Cipher-Proxy-Code` and `Cipher-Proxy-Forwarded: false`, before any tunnel opens.
 * Bun's fetch rejects such an answer as `ERR_PROXY_TUNNEL`, keeping its status and headers.
 */
async function refusingProxy(
  status: number,
  reason: string,
  code: string
): Promise<{ readonly url: string; readonly connects: () => number; close(): void }> {
  let connects = 0;
  const body = `airlock: ${code.toLowerCase().replaceAll("_", " ")}\n`;
  const server = createServer((socket) => {
    socket.once("data", () => {
      connects += 1;
      socket.end(
        `HTTP/1.1 ${status} ${reason}\r\n${status === 407 ? 'Proxy-Authenticate: Basic realm="airlock"\r\n' : ""}Content-Type: text/plain; charset=utf-8\r\nCipher-Proxy-Code: ${code}\r\nCipher-Proxy-Forwarded: false\r\nContent-Length: ${body.length}\r\nConnection: close\r\n\r\n${body}`
      );
    });
  });
  const listening = Promise.withResolvers<void>();
  server.listen(0, "127.0.0.1", listening.resolve);
  await listening.promise;
  const { port } = server.address() as { port: number };
  return { url: `http://127.0.0.1:${port}`, connects: () => connects, close: () => server.close() };
}

test("a CONNECT the proxy refuses (407 GRANT_NOT_LIVE) is the proxy's refusal: one CONNECT, and nothing reached Dispatch", async () => {
  const proxy = await refusingProxy(407, "Proxy Authentication Required", "GRANT_NOT_LIVE");
  try {
    const client = new DispatchClient(
      "https://dispatch.example",
      credential({ ...ROUTE, proxyUrl: proxy.url }),
      fetch,
      { writeRetry: NO_WAIT }
    );
    const refused = await client.reviewArtifact("artifact-1", 3, { state: "approved" }).then(
      () => null,
      (error: unknown) => error
    );
    expect(proxy.connects()).toBe(1);
    expect(refused).toBeInstanceOf(DispatchServiceError);
    const refusal = refused as DispatchServiceError;
    expect([refusal.code, refusal.status, refusal.fromDispatch]).toEqual([
      "GRANT_NOT_LIVE",
      407,
      false,
    ]);
    expect(refusal.message).toContain(`Cipher's proxy at ${proxy.url}`);
    expect(refusal.message).toContain("nothing reached Dispatch");
    expect(refusal.message).toContain("a new `dispatch review` trades a new grant");
    expect(refusal.message).not.toContain(PLACEHOLDER);
  } finally {
    proxy.close();
  }
});

test("a CONNECT the proxy fails (503 GRANT_UNREADABLE) is asked again, then ends as the proxy's failure, never unsettled", async () => {
  const proxy = await refusingProxy(503, "Service Unavailable", "GRANT_UNREADABLE");
  try {
    const client = new DispatchClient(
      "https://dispatch.example",
      credential({ ...ROUTE, proxyUrl: proxy.url }),
      fetch,
      { writeRetry: NO_WAIT }
    );
    const refused = await client.reviewArtifact("artifact-1", 3, { state: "approved" }).then(
      () => null,
      (error: unknown) => error
    );
    expect(proxy.connects()).toBe(DISPATCH_WRITE_RETRY.pausesMs.length + 1);
    expect(refused).not.toBeInstanceOf(DispatchWriteUnsettledError);
    expect(refused).toBeInstanceOf(DispatchServiceError);
    const refusal = refused as DispatchServiceError;
    expect([refusal.code, refusal.status]).toEqual(["GRANT_UNREADABLE", 503]);
    expect(refusal.message).toContain("nothing reached Dispatch");
    expect(refusal.message).toContain("once the broker answers");
  } finally {
    proxy.close();
  }
});
