import { describe, expect, test } from "bun:test";
import { createConnection } from "node:net";
import { captureEnvironment } from "@legion/test-fixtures/environment";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { type StubProxyAnswer, startStubProxy } from "../../test/stub-proxy";
import type { ApproveRoute, RequestCredential } from "../bearer";
import {
  approveRouteProxy,
  DISPATCH_WRITE_RETRY,
  DispatchClient,
  DispatchServiceError,
  DispatchUnreachableError,
  type DispatchWriteRetry,
  reviewProxyFor,
  unreachableThroughProxy,
} from "../dispatch-http";

const PROXY_VARIABLES = [
  "NO_PROXY",
  "no_proxy",
  "HTTP_PROXY",
  "http_proxy",
  "HTTPS_PROXY",
  "https_proxy",
  "ALL_PROXY",
  "all_proxy",
] as const;

const ENVIRONMENTS: readonly (readonly [string, Readonly<Record<string, string>>])[] = [
  ["NO_PROXY=* no_proxy=*", { NO_PROXY: "*", no_proxy: "*" }],
  ["NO_PROXY=* alone", { NO_PROXY: "*" }],
  ["no_proxy=localhost,.example, a suffix of Dispatch's host", { no_proxy: "localhost,.example" }],
  ["no proxy variable set", {}],
];

const AUTHORITY = "-----BEGIN CERTIFICATE-----\nproxy\n-----END CERTIFICATE-----\n";

const NO_WAIT: DispatchWriteRetry = {
  ...DISPATCH_WRITE_RETRY,
  pause: async () => {},
  now: () => 0,
};

async function withProxyVariables<T>(
  set: Readonly<Record<string, string>>,
  run: () => Promise<T>
): Promise<T> {
  const restore = captureEnvironment(PROXY_VARIABLES);
  for (const name of PROXY_VARIABLES) delete process.env[name];
  Object.assign(process.env, set);
  try {
    return await run();
  } finally {
    restore();
  }
}

const REFUSED: StubProxyAnswer = {
  status: 407,
  reason: "Proxy Authentication Required",
  code: "GRANT_NOT_LIVE",
};

async function throughStubProxy<T>(
  set: Readonly<Record<string, string>>,
  send: (route: ApproveRoute) => Promise<T>,
  answer: (connect: number) => StubProxyAnswer = () => REFUSED
): Promise<{ readonly connects: readonly string[]; readonly ended: T }> {
  const proxy = startStubProxy(answer);
  try {
    const route: ApproveRoute = {
      placeholder: `agent-secrets-placeholder-approve-${"B".repeat(32)}`,
      proxyPassword: fixtureSecret("airlock"),
      proxyUrl: proxy.url,
      caCertificate: AUTHORITY,
      hosts: ["dispatch.example"],
    };
    const ended = await withProxyVariables(set, () => send(route));
    return { connects: [...proxy.connects], ended };
  } finally {
    proxy.stop();
  }
}

function credential(route: ApproveRoute): RequestCredential {
  const token = fixtureSecret("box");
  return {
    scheme: "DPoP",
    headers: () => ({ Authorization: `DPoP ${token}`, DPoP: "a-proof-of-the-box-key" }),
    approveRoute: async () => route,
    secret: () => token,
  };
}

for (const [named, set] of ENVIRONMENTS) {
  test.serial(`a person's review goes through Cipher's proxy under ${named}`, async () => {
    const { connects, ended } = await throughStubProxy(set, (route) =>
      new DispatchClient("https://dispatch.example", credential(route), fetch, {
        writeRetry: NO_WAIT,
      })
        .reviewArtifact("artifact-1", 3, { state: "approved" })
        .then(
          () => "recorded",
          (error: unknown) =>
            error instanceof DispatchServiceError
              ? [error.code, error.status, error.fromDispatch]
              : String(error)
        )
    );
    expect({ connects, ended }).toEqual({
      connects: ["dispatch.example:443"],
      ended: ["GRANT_NOT_LIVE", 407, false],
    });
  });

  test.serial(
    `a fetch with the approve route's proxy option goes through Cipher's proxy under ${named}`,
    async () => {
      const { connects } = await throughStubProxy(set, (route) =>
        fetch("https://dispatch.example/api/v1/me/agent-tokens", {
          proxy: approveRouteProxy(route),
          tls: { ca: AUTHORITY },
        }).then(
          (response) => response.status,
          (error: unknown) => String(error)
        )
      );
      expect(connects).toEqual(["dispatch.example:443"]);
    }
  );
}

test.serial(
  "the request-key probe of a streamed review goes through Cipher's proxy under NO_PROXY=* no_proxy=*",
  async () => {
    const asked = new AbortController();
    const paths: string[] = [];
    const recording: typeof fetch = Object.assign(
      (input: Parameters<typeof fetch>[0], init?: BunFetchRequestInit) => {
        paths.push(new URL(String(input)).pathname.replace(/[0-9a-f-]{36}/, "<key>"));
        return fetch(input, init);
      },
      { preconnect: () => {} }
    );
    const { connects } = await throughStubProxy(
      { NO_PROXY: "*", no_proxy: "*" },
      (route) =>
        new DispatchClient("https://dispatch.example", credential(route), recording, {
          signal: asked.signal,
          writeRetry: { ...DISPATCH_WRITE_RETRY, pausesMs: [], silenceMs: 4_000 },
        })
          .reviewArtifact("artifact-1", 3, { state: "approved", reason: "r".repeat(1 << 20) })
          .catch(() => undefined),
      (connect) => {
        if (connect === 1) return "hold";
        asked.abort();
        return REFUSED;
      }
    );
    expect({ paths, connects }).toEqual({
      paths: [
        "/api/v1/artifacts/artifact-1/versions/3/reviews",
        "/api/v1/request-keys/<key>/received",
      ],
      connects: ["dispatch.example:443", "dispatch.example:443"],
    });
  }
);

test.serial(
  "under NO_PROXY=* no_proxy=*, a review whose broker proxy refuses the connection names that refusal, and the connection it tried was the proxy's",
  async () => {
    const closed = Bun.listen({ hostname: "127.0.0.1", port: 0, socket: { data() {} } });
    const proxyUrl = `http://127.0.0.1:${closed.port}`;
    closed.stop(true);
    const route: ApproveRoute = {
      placeholder: `agent-secrets-placeholder-approve-${"B".repeat(32)}`,
      proxyPassword: fixtureSecret("airlock"),
      proxyUrl,
      caCertificate: AUTHORITY,
      hosts: ["dispatch.example"],
    };
    const ended = await withProxyVariables({ NO_PROXY: "*", no_proxy: "*" }, () =>
      new DispatchClient("https://dispatch.example", credential(route), fetch, {
        writeRetry: NO_WAIT,
      })
        .reviewArtifact("artifact-1", 3, { state: "approved" })
        .then(
          () => null,
          (error: unknown) => error
        )
    );
    expect(ended).toBeInstanceOf(DispatchUnreachableError);
    expect(ended).toMatchObject({ reachedNothing: true, failure: "ECONNREFUSED" });
    const message = (ended as Error).message;
    expect(message).toContain("https://dispatch.example");
    expect(message).toContain(proxyUrl);
    expect(message).toContain("ECONNREFUSED");
    expect(message).toMatch(/\breview can be sent again\b.*\bbroker\b/i);
    expect(message).not.toContain(route.proxyPassword);
  }
);

describe("the proxy option of a review on the Bun that runs it", () => {
  const route: ApproveRoute = {
    placeholder: `agent-secrets-placeholder-approve-${"B".repeat(32)}`,
    proxyPassword: "proxy-password",
    proxyUrl: "http://127.0.0.1:3128",
    caCertificate: AUTHORITY,
    hosts: ["dispatch.example"],
  };
  const named = "http://agent:proxy-password@127.0.0.1:3128/";

  test.each([
    ["1.3.3", { NO_PROXY: "*", no_proxy: "*" }, { proxy: named }],
    ["1.3.8", { NO_PROXY: "*", no_proxy: "*" }, { proxy: named }],
    ["1.4.2", {}, { proxy: named }],
    ["1.4.2", { NO_PROXY: "*" }, { proxy: named, bypass: { variable: "NO_PROXY", value: "*" } }],
    [
      "1.4.2",
      { no_proxy: "localhost", NO_PROXY: "*" },
      { proxy: named, bypass: { variable: "no_proxy", value: "localhost" } },
    ],
    [
      "1.4.2",
      { no_proxy: "", NO_PROXY: ".example" },
      { proxy: named, bypass: { variable: "NO_PROXY", value: ".example" } },
    ],
    ["1.4.3", { NO_PROXY: "*", no_proxy: "*" }, { proxy: { url: named, respectNoProxy: false } }],
    ["1.4.4", { NO_PROXY: "*", no_proxy: "*" }, { proxy: { url: named, respectNoProxy: false } }],
  ] as const)("Bun %s with %o", (bun, env, chosen) => {
    expect(reviewProxyFor(route, bun, env)).toEqual(chosen);
  });

  test("an unreachable review that this Bun may have sent around the proxy does not claim the proxy's route or the broker", () => {
    const failure = new DispatchUnreachableError(
      "unreachable",
      true,
      "UNABLE_TO_VERIFY_LEAF_SIGNATURE"
    );
    const said = unreachableThroughProxy(
      "https://dispatch.example",
      { proxy: named, bypass: { variable: "NO_PROXY", value: "*" } },
      "1.4.2",
      failure,
      "nothing-sent"
    );
    expect(said).toMatchObject({
      reachedNothing: true,
      failure: "UNABLE_TO_VERIFY_LEAF_SIGNATURE",
    });
    expect(said.message).toContain("1.4.2");
    expect(said.message).toContain("NO_PROXY");
    expect(said.message).toContain('"*"');
    expect(said.message).toContain("http://127.0.0.1:3128");
    expect(said.message).toMatch(/\bmay not have gone through\b.*\bproxy\b/i);
    expect(said.message).toMatch(/\bnothing reached Dispatch\b/i);
    expect(said.message).not.toMatch(/\bonce the broker answers\b/i);
    expect(said.message).not.toContain(route.proxyPassword);
  });
});

test("later data on a held socket does not count the same CONNECT twice", async () => {
  const held = Promise.withResolvers<void>();
  const proxy = startStubProxy((connect) => {
    if (connect === 1) {
      held.resolve();
      return "hold";
    }
    return { status: 407, reason: "Proxy Authentication Required", code: "GRANT_NOT_LIVE" };
  });
  const address = new URL(proxy.url);
  const socket = createConnection({ host: address.hostname, port: Number(address.port) });
  const reply = (async () => {
    let response = "";
    for await (const chunk of socket) response += String(chunk);
    return response.split("\r\n")[0];
  })();
  const send = (async () => {
    socket.write("CONNECT dispatch.example:443 HTTP/1.1\r\n\r\n");
    await held.promise;
    socket.write("GET / HTTP/1.1\r\n\r\n");
  })();
  try {
    const [status] = await Promise.all([reply, send]);
    expect({ status, connects: proxy.connects }).toEqual({
      status: "HTTP/1.1 405 Method Not Allowed",
      connects: ["dispatch.example:443"],
    });
  } finally {
    socket.destroy();
    proxy.stop();
  }
});
