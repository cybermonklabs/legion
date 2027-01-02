import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { captureEnvironment } from "@legion/test-fixtures/environment";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { requireHostTools } from "@legion/test-fixtures/host-tools";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { requestLine } from "../../test/request-line";
import { startStubProxy } from "../../test/stub-proxy";
import { type ApproveRoute, bearerCredential, type RequestCredential } from "../bearer";
import {
  DISPATCH_WRITE_RETRY,
  DispatchClient,
  DispatchUnreachableError,
  type DispatchWriteRetry,
  DispatchWriteUnsettledError,
  writeOutcomeUnknown,
} from "../dispatch-http";
import { reachedNothing } from "../errors";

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
  route: Pick<ApproveRoute, "proxyUrl" | "caCertificate">
): Promise<unknown> {
  const restore = captureEnvironment(["no_proxy", "NO_PROXY"]);
  process.env["no_proxy"] = "other.example";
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

test("a review through Cipher's proxy whose TLS handshake refuses Dispatch's certificate reached nothing, and says so", async () => {
  const certificate = certificates();
  const dispatch = resettingDispatch(certificate.dispatch);
  const proxy = startStubProxy(() => ({ tunnelTo: dispatch.port }));
  try {
    const ended = await review(dispatch.port, {
      proxyUrl: proxy.url,
      caCertificate: certificate.proxyAuthority.cert,
    });
    expect(proxy.connects.length).toBeGreaterThan(0);
    expect(new Set(proxy.connects)).toEqual(new Set([`localhost:${dispatch.port}`]));
    expect(dispatch.received()).toBe(0);
    expect(ended).toBeInstanceOf(DispatchUnreachableError);
    expect(ended).toMatchObject({ reachedNothing: true, failure: "DEPTH_ZERO_SELF_SIGNED_CERT" });
    expect(writeOutcomeUnknown(ended)).toBe(false);
    const message = (ended as Error).message;
    expect(message).toContain(`through Cipher's proxy at ${proxy.url}`);
    expect(message).toContain("unreachable: DEPTH_ZERO_SELF_SIGNED_CERT");
    expect(message).toContain("Nothing reached Dispatch.");
    expect(message).not.toContain("may have reached Dispatch");
    expect(message).not.toContain("once the broker answers");
  } finally {
    proxy.stop();
    dispatch.stop();
  }
});

test("a review through Cipher's proxy reset after its request reached Dispatch may have taken effect, so it is unsettled", async () => {
  const certificate = certificates();
  const dispatch = resettingDispatch(certificate.dispatch);
  const proxy = startStubProxy(() => ({ tunnelTo: dispatch.port }));
  try {
    const ended = await review(dispatch.port, {
      proxyUrl: proxy.url,
      caCertificate: certificate.dispatch.cert,
    });
    expect(proxy.connects.length).toBeGreaterThan(0);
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

async function straightTo(
  port: number,
  method: "POST" | "PATCH" | "PUT" | "DELETE"
): Promise<unknown> {
  const client = new DispatchClient(
    `https://localhost:${port}`,
    bearerCredential("secret"),
    fetch,
    {
      writeRetry: NO_WAIT,
    }
  );
  return await client.sendRoute(method, "/api/v2/things/thing-1", "{}").then(
    () => null,
    (error: unknown) => error
  );
}

test.each(["POST", "PATCH"] as const)(
  "a %s straight to Dispatch whose TLS handshake refuses its certificate reached nothing",
  async (method) => {
    const certificate = certificates();
    const dispatch = resettingDispatch(certificate.dispatch);
    try {
      const ended = await straightTo(dispatch.port, method);
      expect(dispatch.received()).toBe(0);
      expect(ended).toBeInstanceOf(DispatchUnreachableError);
      expect(ended).toMatchObject({ reachedNothing: true, failure: "DEPTH_ZERO_SELF_SIGNED_CERT" });
      expect(writeOutcomeUnknown(ended)).toBe(false);
    } finally {
      dispatch.stop();
    }
  }
);

function answersThenChangesCertificate(
  first: Certificate,
  second: Certificate
): {
  readonly port: number;
  readonly read: string[];
  stop(): void;
} {
  const read: string[] = [];
  let changed: { stop(closeActiveConnections?: boolean): void } | undefined;
  const listener = Bun.listen({
    hostname: "127.0.0.1",
    port: 0,
    tls: { key: first.key, cert: first.cert },
    socket: {
      data(socket, chunk) {
        const line = requestLine(chunk);
        if (line === undefined) return;
        read.push(line);
        if (read.length === 1) {
          socket.write("HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\nok");
          return;
        }
        listener.stop();
        changed = Bun.listen({
          hostname: "127.0.0.1",
          port,
          tls: { key: second.key, cert: second.cert },
          socket: { data() {} },
        });
        socket.end();
      },
    },
  });
  const port = listener.port;
  return {
    port,
    read,
    stop: () => {
      listener.stop(true);
      changed?.stop(true);
    },
  };
}

test.each(["GET", "HEAD", "PUT", "DELETE", "OPTIONS"])(
  "Bun sends a %s again after its kept-alive TLS connection closed, so a refused certificate on the new connection can follow a request the server read",
  async (method) => {
    const certificate = certificates();
    const server = answersThenChangesCertificate(certificate.dispatch, certificate.proxyAuthority);
    const restore = captureEnvironment(["no_proxy", "NO_PROXY"]);
    process.env["no_proxy"] = "*";
    try {
      const url = `https://localhost:${server.port}/write`;
      const tls = { ca: certificate.dispatch.cert };
      expect(await (await fetch(url, { tls })).text()).toBe("ok");
      const error = await fetch(url, {
        method,
        tls,
        ...(method === "PUT" || method === "DELETE" ? { body: "{}" } : {}),
      }).catch((caught: unknown) => caught);
      expect(server.read).toEqual(["GET /write HTTP/1.1", `${method} /write HTTP/1.1`]);
      expect(error).toMatchObject({ code: "DEPTH_ZERO_SELF_SIGNED_CERT" });
      expect(reachedNothing(error, method)).toBe(false);
    } finally {
      restore();
      server.stop();
    }
  }
);
