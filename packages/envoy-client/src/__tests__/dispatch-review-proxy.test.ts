import { expect, test } from "bun:test";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { keyedLayer } from "../../test/keyed-layer";
import { routeAnswer } from "../../test/route-answers";
import { startStubProxy } from "../../test/stub-proxy";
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
const PROXY_PASSWORD = fixtureSecret("airlock");
const AUTHORITY = "-----BEGIN CERTIFICATE-----\nproxy\n-----END CERTIFICATE-----\n";
const ROUTE: ApproveRoute = {
  placeholder: PLACEHOLDER,
  proxyPassword: PROXY_PASSWORD,
  proxyUrl: "http://proxy.example:3128",
  caCertificate: AUTHORITY,
  hosts: ["dispatch.example"],
};
const REVIEW = routeAnswer("POST /api/v2/answers", { outcome: "approved", type: "review" }, 201);
const RECORDED = { ...REVIEW, recorded: true };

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
  expect(review as unknown).toEqual(RECORDED);
  expect(fetchImpl.sent).toHaveLength(1);
  const [sent] = fetchImpl.sent;
  expect(sent?.url).toBe("https://dispatch.example/api/v2/answers");
  expect(sent?.init.method).toBe("POST");
  const proxy = new URL(sent?.init.proxy ?? "");
  expect(`${proxy.protocol}//${proxy.host}`).toBe("http://proxy.example:3128");
  expect(proxy.username).toBe("agent");
  expect(proxy.password).toBe(PROXY_PASSWORD);
  expect(sent?.init.tls?.ca).toBe(AUTHORITY);
  const headers = new Headers(sent?.init.headers);
  expect(headers.get("Authorization")).toBe(`DPoP ${PLACEHOLDER}`);
  expect(headers.get("DPoP")).toBeNull();
  expect(JSON.parse(String(sent?.init.body))).toEqual({
    outcome: "approved",
    actor,
    artifacts: [{ id: "artifact-1", version: 3 }],
  });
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

const NO_WAIT: DispatchWriteRetry = {
  ...DISPATCH_WRITE_RETRY,
  pause: async () => {},
  now: () => 0,
};

const WRITE_ATTEMPTS = 5;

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
  expect(review as unknown).toEqual(RECORDED);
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

// If this test fails because it is brittle, delete it.
test("a review the proxy never answers names Cipher's proxy, never this process's configuration", async () => {
  const fetchImpl = unreachableThen(Number.POSITIVE_INFINITY);
  const client = new DispatchClient("https://dispatch.example", credential(ROUTE), fetchImpl, {
    writeRetry: NO_WAIT,
  });
  const refused = await client.reviewArtifact("artifact-1", 3, { state: "approved" }).then(
    () => null,
    (error: unknown) => error as Error
  );
  expect(fetchImpl.sent.length).toBe(WRITE_ATTEMPTS);
  const message = refused?.message ?? "";
  expect(message).toContain("Cipher's proxy at http://proxy.example:3128");
  expect(message).not.toContain("restart this agent process");
  expect(message).not.toContain(PLACEHOLDER);
});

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

test("a refusal by the broker's approve rule names the address that the rule must hold, and no new try", async () => {
  const fetchImpl = scriptedFetch([() => proxyAnswer(403, "REQUEST_NOT_ALLOWED", "false")]);
  const client = new DispatchClient("https://dispatch.example", credential(ROUTE), fetchImpl, {
    writeRetry: NO_WAIT,
  });

  const refused = await client.reviewArtifact("artifact-1", 3, { state: "approved" }).then(
    () => null,
    (error: unknown) => error
  );

  expect(fetchImpl.sent).toHaveLength(1);
  const { message } = refused as DispatchServiceError;
  expect(message).toContain("nothing reached Dispatch");
  expect(message).toContain("`approve` rule must hold POST /api/v2/answers,");
  expect(message).toContain("a new `dispatch review` is refused in the same way");
  expect(message).not.toContain("trades a new grant");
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
    expect(review as unknown).toEqual(RECORDED);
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

// If this test fails because it is brittle, delete it.
test("after an answer that may have reached Dispatch, an unreachable proxy on the retries leaves the review unsettled with no advice to send it again", async () => {
  const fetchImpl = stepFetch([() => proxyAnswer(407, "GRANT_NOT_LIVE", "unknown"), "unreachable"]);
  const client = new DispatchClient("https://dispatch.example", credential(ROUTE), fetchImpl, {
    writeRetry: NO_WAIT,
  });
  const ended = await client.reviewArtifact("artifact-1", 3, { state: "approved" }).then(
    () => null,
    (error: unknown) => error
  );
  expect(fetchImpl.sent).toHaveLength(WRITE_ATTEMPTS);
  expect(ended).toBeInstanceOf(DispatchWriteUnsettledError);
  const message = (ended as DispatchWriteUnsettledError).message;
  expect(message).toContain("Cipher's proxy at http://proxy.example:3128");
  expect(message).toContain("The proxy is the secrets broker's.");
  expect(message).not.toContain("restart this agent process");
  expect(message).not.toContain("sent again");
  expect(message).not.toContain("a new `dispatch review`");
  expect(message).toContain("read the write back");
});

// If this test fails because it is brittle, delete it.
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
  expect(fetchImpl.sent).toHaveLength(WRITE_ATTEMPTS);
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
  expect(fetchImpl.sent).toHaveLength(WRITE_ATTEMPTS);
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

const throughNamedProxy = Object.assign(
  (input: Parameters<typeof fetch>[0], init?: BunFetchRequestInit) => {
    const proxy = init?.proxy;
    return fetch(
      input,
      typeof proxy === "string" ? { ...init, proxy: { url: proxy, respectNoProxy: false } } : init
    );
  },
  { preconnect: fetch.preconnect }
);

test("a CONNECT the proxy refuses (407 GRANT_NOT_LIVE) is the proxy's refusal: one CONNECT, and nothing reached Dispatch", async () => {
  const proxy = startStubProxy(() => ({
    status: 407,
    reason: "Proxy Authentication Required",
    code: "GRANT_NOT_LIVE",
  }));
  try {
    const challenges: (string | null)[] = [];
    const client = new DispatchClient(
      "https://dispatch.example",
      credential({ ...ROUTE, proxyUrl: proxy.url }),
      Object.assign(
        (input: Parameters<typeof fetch>[0], init?: BunFetchRequestInit) =>
          throughNamedProxy(input, init).catch((error: unknown) => {
            const headers = error instanceof Error ? Reflect.get(error, "headers") : undefined;
            challenges.push(headers instanceof Headers ? headers.get("proxy-authenticate") : null);
            throw error;
          }),
        { preconnect: fetch.preconnect }
      ),
      { writeRetry: NO_WAIT }
    );
    const refused = await client.reviewArtifact("artifact-1", 3, { state: "approved" }).then(
      () => null,
      (error: unknown) => error
    );
    expect(proxy.connects).toEqual(["dispatch.example:443"]);
    expect(challenges).toEqual(['Basic realm="airlock"']);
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
    proxy.stop();
  }
});

// If this test fails because it is brittle, delete it.
test("a CONNECT the proxy fails (503 GRANT_UNREADABLE) is asked again, then ends as the proxy's failure, never unsettled", async () => {
  const proxy = startStubProxy(() => ({
    status: 503,
    reason: "Service Unavailable",
    code: "GRANT_UNREADABLE",
  }));
  try {
    const client = new DispatchClient(
      "https://dispatch.example",
      credential({ ...ROUTE, proxyUrl: proxy.url }),
      throughNamedProxy,
      { writeRetry: NO_WAIT }
    );
    const refused = await client.reviewArtifact("artifact-1", 3, { state: "approved" }).then(
      () => null,
      (error: unknown) => error
    );
    expect(proxy.connects).toEqual(
      Array.from({ length: WRITE_ATTEMPTS }, () => "dispatch.example:443")
    );
    expect(refused).not.toBeInstanceOf(DispatchWriteUnsettledError);
    expect(refused).toBeInstanceOf(DispatchServiceError);
    const refusal = refused as DispatchServiceError;
    expect([refusal.code, refusal.status, refusal.fromDispatch]).toEqual([
      "GRANT_UNREADABLE",
      503,
      false,
    ]);
    expect(refusal.message).toContain("nothing reached Dispatch");
    expect(refusal.message).toContain("once the broker answers");
  } finally {
    proxy.stop();
  }
});
