import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { captureEnvironment } from "@legion/test-fixtures/environment";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { requireHostTools } from "@legion/test-fixtures/host-tools";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { startStubProxy } from "../../test/stub-proxy";
import { type ApproveRoute, bearerCredential, type RequestCredential } from "../bearer";
import {
  AirlockTunnelRefusedError,
  DISPATCH_WRITE_RETRY,
  DispatchClient,
  DispatchUnreachableError,
  type DispatchWriteRetry,
  DispatchWriteUnsettledError,
  writeOutcomeUnknown,
} from "../dispatch-http";

interface Certificate {
  readonly key: string;
  readonly cert: string;
}

interface Certificates {
  readonly dispatch: Certificate;
  readonly proxyAuthority: Certificate;
}

const CERTIFICATES = temporaryDirectory("dispatch-review-tls");
let generated: Certificates | undefined;

function selfSigned(name: string): Certificate {
  const key = join(CERTIFICATES, `${name}.key.pem`);
  const cert = join(CERTIFICATES, `${name}.cert.pem`);
  const made = Bun.spawnSync(
    [
      "openssl",
      "req",
      "-x509",
      "-newkey",
      "ec",
      "-pkeyopt",
      "ec_paramgen_curve:prime256v1",
      "-nodes",
      "-days",
      "1",
      "-subj",
      `/CN=${name}`,
      "-addext",
      `subjectAltName=DNS:${name}`,
      "-keyout",
      key,
      "-out",
      cert,
    ],
    { stdout: "pipe", stderr: "pipe" }
  );
  if (made.exitCode !== 0) throw new Error(`openssl: ${made.stderr.toString()}`);
  return { key: readFileSync(key, "utf8"), cert: readFileSync(cert, "utf8") };
}

function certificates(): Certificates {
  requireHostTools("openssl");
  generated ??= {
    dispatch: selfSigned("localhost"),
    proxyAuthority: selfSigned("proxy-authority.example"),
  };
  return generated;
}

const NO_WAIT: DispatchWriteRetry = {
  ...DISPATCH_WRITE_RETRY,
  pause: async () => {},
  now: () => 0,
};
const ATTEMPTS = DISPATCH_WRITE_RETRY.pausesMs.length + 1;

function resettingDispatch(certificate: Certificate): {
  readonly port: number;
  readonly received: () => number;
  stop(): void;
} {
  let received = 0;
  const listener = Bun.listen({
    hostname: "127.0.0.1",
    port: 0,
    tls: { key: certificate.key, cert: certificate.cert },
    socket: {
      data(socket, chunk) {
        received += chunk.length;
        socket.terminate();
      },
    },
  });
  return { port: listener.port, received: () => received, stop: () => listener.stop(true) };
}

function credential(route: ApproveRoute): RequestCredential {
  const token = fixtureSecret("box");
  return {
    scheme: "DPoP",
    headers: () => ({ Authorization: `DPoP ${token}` }),
    approveRoute: async () => route,
    secret: () => token,
  };
}

async function review(
  port: number,
  route: Pick<ApproveRoute, "proxyUrl" | "caCertificate">,
  noProxy: string
): Promise<unknown> {
  const restore = captureEnvironment(["no_proxy", "NO_PROXY"]);
  process.env.no_proxy = noProxy;
  try {
    const atPort = Object.assign(
      (input: Parameters<typeof fetch>[0], init?: RequestInit) =>
        fetch(String(input).replace("https://localhost/", `https://localhost:${port}/`), init),
      { preconnect: fetch.preconnect }
    );
    const client = new DispatchClient(
      "https://localhost",
      credential({
        placeholder: `agent-secrets-placeholder-approve-${"B".repeat(32)}`,
        proxyPassword: fixtureSecret("airlock"),
        hosts: ["localhost"],
        ...route,
      }),
      atPort,
      { writeRetry: NO_WAIT }
    );
    return await client.reviewArtifact("artifact-1", 3, { state: "approved" }).then(
      () => null,
      (error: unknown) => error
    );
  } finally {
    restore();
  }
}

test("a review whose TLS handshake refused Dispatch's certificate sent nothing, so it is never unsettled", async () => {
  const certificate = certificates();
  const dispatch = resettingDispatch(certificate.dispatch);
  const proxy = startStubProxy(() => ({ status: 403, reason: "Forbidden", code: "NOT_ASKED" }));
  try {
    const ended = await review(
      dispatch.port,
      { proxyUrl: proxy.url, caCertificate: certificate.proxyAuthority.cert },
      "localhost"
    );
    expect(proxy.connects).toEqual([]);
    expect(dispatch.received()).toBe(0);
    expect(ended).not.toBeInstanceOf(DispatchWriteUnsettledError);
    expect(ended).toBeInstanceOf(DispatchUnreachableError);
    expect(ended).toMatchObject({ reachedNothing: true, failure: "DEPTH_ZERO_SELF_SIGNED_CERT" });
    expect(writeOutcomeUnknown(ended)).toBe(false);
    expect((ended as Error).message).not.toContain("may have reached Dispatch");
    expect((ended as Error).message).toContain("Nothing reached Dispatch");
  } finally {
    proxy.stop();
    dispatch.stop();
  }
});

test("a review that skipped Cipher's proxy names the no_proxy entry that sent it to Dispatch directly, and blames no proxy", async () => {
  const certificate = certificates();
  const dispatch = resettingDispatch(certificate.dispatch);
  const proxy = startStubProxy(() => ({ status: 403, reason: "Forbidden", code: "NOT_ASKED" }));
  try {
    const ended = await review(
      dispatch.port,
      { proxyUrl: proxy.url, caCertificate: certificate.proxyAuthority.cert },
      "example.com, .LOCALHOST"
    );
    expect(proxy.connects).toEqual([]);
    const message = (ended as Error).message;
    expect(message).not.toContain(", through Cipher's proxy at");
    expect(message).not.toContain("broker");
    expect(message).toContain(
      `Bun sends nothing to localhost through Cipher's proxy at ${proxy.url}`
    );
    expect(message).toContain('since no_proxy holds ".LOCALHOST"');
    expect(message).toContain("Nothing reached Dispatch");
    expect(message).toContain(
      "change no_proxy and NO_PROXY so that no entry of either covers localhost"
    );
    expect(message).toContain("send the review again");
  } finally {
    proxy.stop();
    dispatch.stop();
  }
});

test("a review through Cipher's proxy whose TLS handshake refused the certificate sent nothing, and names the proxy", async () => {
  const certificate = certificates();
  const dispatch = resettingDispatch(certificate.dispatch);
  const proxy = startStubProxy(() => ({ tunnelTo: dispatch.port }));
  try {
    const ended = await review(
      dispatch.port,
      { proxyUrl: proxy.url, caCertificate: certificate.proxyAuthority.cert },
      "other.example"
    );
    expect(proxy.connects).toEqual(Array(ATTEMPTS).fill(`localhost:${dispatch.port}`));
    expect(dispatch.received()).toBe(0);
    expect(ended).toBeInstanceOf(DispatchUnreachableError);
    expect(ended).toMatchObject({ reachedNothing: true });
    const message = (ended as Error).message;
    expect(message).toContain(`through Cipher's proxy at ${proxy.url}`);
    expect(message).toContain("unreachable: DEPTH_ZERO_SELF_SIGNED_CERT");
    expect(message).toContain("Nothing reached Dispatch.");
    expect(message).not.toContain("once the broker answers");
    expect(message).not.toContain("no_proxy");
  } finally {
    proxy.stop();
    dispatch.stop();
  }
});

test("a review reset after its request went out may have reached Dispatch, so it is unsettled", async () => {
  const certificate = certificates();
  const dispatch = resettingDispatch(certificate.dispatch);
  const proxy = startStubProxy(() => ({ status: 403, reason: "Forbidden", code: "NOT_ASKED" }));
  try {
    const ended = await review(
      dispatch.port,
      { proxyUrl: proxy.url, caCertificate: certificate.dispatch.cert },
      "localhost"
    );
    expect(proxy.connects).toEqual([]);
    expect(dispatch.received()).toBeGreaterThan(0);
    expect(ended).toBeInstanceOf(DispatchWriteUnsettledError);
    expect(writeOutcomeUnknown(ended)).toBe(true);
    expect((ended as Error).message).toContain("ECONNRESET");
    expect((ended as Error).message).toContain("may or may not have taken effect");
  } finally {
    proxy.stop();
    dispatch.stop();
  }
});

test("a review that skipped Cipher's proxy and reset after its request went out says one thing: it went to Dispatch directly and may have reached it", async () => {
  const certificate = certificates();
  const dispatch = resettingDispatch(certificate.dispatch);
  const proxy = startStubProxy(() => ({ status: 403, reason: "Forbidden", code: "NOT_ASKED" }));
  try {
    const ended = await review(
      dispatch.port,
      { proxyUrl: proxy.url, caCertificate: certificate.dispatch.cert },
      "localhost"
    );
    expect(proxy.connects).toEqual([]);
    expect(dispatch.received()).toBeGreaterThan(0);
    expect(ended).toBeInstanceOf(DispatchWriteUnsettledError);
    expect((ended as Error).message).toBe(
      `POST https://localhost/api/v1/artifacts/artifact-1/versions/3/reviews failed on its last attempt (Dispatch at https://localhost is unreachable: ECONNRESET. Bun sends nothing to localhost through Cipher's proxy at ${proxy.url}, since no_proxy holds "localhost", so the review went to Dispatch directly. Change no_proxy and NO_PROXY so that no entry of either covers localhost.) (the last of ${ATTEMPTS} attempts), and an attempt of the write may have reached Dispatch, so it may or may not have taken effect. Dispatch finishes an attempt it received whatever this command does, so read the write back before you send it again: a new command sends it under a new key.`
    );
  } finally {
    proxy.stop();
    dispatch.stop();
  }
});

function answersThenDrops(
  certificate: Certificate,
  drop: "reset" | "orderly close"
): {
  readonly port: number;
  readonly read: string[];
  stop(): void;
} {
  const read: string[] = [];
  const listener = Bun.listen({
    hostname: "127.0.0.1",
    port: 0,
    tls: { key: certificate.key, cert: certificate.cert },
    socket: {
      data(socket, chunk) {
        const head = chunk.toString("latin1");
        if (!/^[A-Z]+ \//.test(head)) return;
        read.push(head.split("\r\n")[0] ?? "");
        if (read.length === 1) {
          socket.write(
            "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: 2\r\n\r\n{}"
          );
          return;
        }
        if (drop === "reset") socket.terminate();
        else socket.end();
      },
    },
  });
  return { port: listener.port, read, stop: () => listener.stop(true) };
}

test.each([
  ["reset", 2],
  ["orderly close", 1],
] as const)(
  "a PUT on a pooled tunnel whose Dispatch end took it and then dropped it (%s) is unsettled, and Bun opened %i tunnels",
  async (drop, tunnels) => {
    const certificate = certificates();
    const dispatch = answersThenDrops(certificate.dispatch, drop);
    const proxy = startStubProxy((connect) =>
      connect === 1
        ? { tunnelTo: dispatch.port }
        : { status: 407, reason: "Proxy Authentication Required", code: "GRANT_NOT_LIVE" }
    );
    const restore = captureEnvironment(["no_proxy", "NO_PROXY"]);
    process.env.no_proxy = "other.example";
    try {
      const throughProxy = Object.assign(
        (input: Parameters<typeof fetch>[0], init?: RequestInit) =>
          fetch(input, { ...init, proxy: proxy.url, tls: { ca: certificate.dispatch.cert } }),
        { preconnect: fetch.preconnect }
      );
      const client = new DispatchClient(
        `https://localhost:${dispatch.port}`,
        bearerCredential("secret"),
        throughProxy,
        { writeRetry: NO_WAIT }
      );
      expect((await client.readRoute("/api/v1/projects")).status).toBe(200);
      const ended = await client
        .sendRoute("PUT", "/api/v1/things/thing-1", "{}")
        .catch((caught: unknown) => caught);
      expect(dispatch.read).toEqual([
        "GET /api/v1/projects HTTP/1.1",
        "PUT /api/v1/things/thing-1 HTTP/1.1",
      ]);
      expect(proxy.connects).toHaveLength(tunnels);
      expect(ended).toBeInstanceOf(DispatchWriteUnsettledError);
      expect(writeOutcomeUnknown(ended)).toBe(true);
      const message = (ended as Error).message;
      expect(message).toContain("check whether it did before retrying it.");
      expect(message).not.toContain("nothing was sent");
      if (drop === "reset") {
        expect((ended as DispatchWriteUnsettledError).last).toBeInstanceOf(
          AirlockTunnelRefusedError
        );
        expect(message).toContain(
          "the airlock proxy refused the connection for it (407 Proxy Authentication Required)"
        );
      } else {
        expect((ended as DispatchWriteUnsettledError).last).toBeInstanceOf(
          DispatchUnreachableError
        );
        expect(message).toContain("ECONNRESET");
      }
    } finally {
      restore();
      proxy.stop();
      dispatch.stop();
    }
  }
);
