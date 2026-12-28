import { expect, test } from "bun:test";
import { captureEnvironment } from "@legion/test-fixtures/environment";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { type StubProxyAnswer, startStubProxy } from "../../test/stub-proxy";
import type { ApproveRoute, RequestCredential } from "../bearer";
import {
  approveRouteProxy,
  DISPATCH_WRITE_RETRY,
  DispatchClient,
  DispatchServiceError,
  type DispatchWriteRetry,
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
  test.serial(
    `a person's review goes through Cipher's proxy under ${named}`,
    async () => {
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
    },
    15_000
  );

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
    },
    15_000
  );
}

test.serial(
  "the request-key probe of a streamed review goes through Cipher's proxy under NO_PROXY=* no_proxy=*",
  async () => {
    const asked = new AbortController();
    const paths: string[] = [];
    const recording = Object.assign(
      (input: Parameters<typeof fetch>[0], init?: BunFetchRequestInit) => {
        paths.push(new URL(String(input)).pathname.replace(/[0-9a-f-]{36}/, "<key>"));
        return fetch(input, init);
      },
      { preconnect: () => {} }
    ) as typeof fetch;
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
  },
  20_000
);
