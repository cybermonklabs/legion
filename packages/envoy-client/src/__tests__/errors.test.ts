import { describe, expect, test } from "bun:test";
import { createHash, createPublicKey, generateKeyPairSync, verify } from "node:crypto";
import { writeFileSync } from "node:fs";
import { join } from "node:path";
import { captureEnvironment } from "@legion/test-fixtures/environment";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { requestLine } from "../../test/request-line";
import { bearerCredential } from "../bearer";
import { brokerCredential } from "../broker-credential";
import {
  DISPATCH_WRITE_RETRY,
  DispatchClient,
  DispatchGatewayError,
  DispatchServiceError,
  DispatchUnreachableError,
  DispatchWriteUnsettledError,
  isNoRoute,
  writeOutcomeUnknown,
} from "../dispatch-http";
import { fetchFailed, messageFor, reachedNothing } from "../errors";

describe("messageFor", () => {
  test("returns the message from Error values", () => {
    expect(messageFor(new Error("network unavailable"))).toBe("network unavailable");
  });

  // If this test fails because it is brittle, delete it.
  test("coerces non-Error thrown values for diagnostic output", () => {
    expect(messageFor("plain failure")).toBe("plain failure");
    expect(messageFor(401)).toBe("401");
    expect(messageFor(null)).toBe("null");
  });

  test("a refusal Dispatch decided prints its code before its message", () => {
    expect(
      messageFor(new DispatchServiceError("NOT_AUTHOR", 403, "only the author may edit"))
    ).toBe("NOT_AUTHOR: only the author may edit");
    expect(messageFor(new DispatchGatewayError(502, "answered 502", "ask again"))).toBe(
      "HTTP_502: answered 502, so ask again."
    );
  });

  test("an error carrying no Dispatch code prints as it always did", () => {
    const errno = Object.assign(new Error("no such file"), { code: "ENOENT" });
    expect(messageFor(errno)).toBe("no such file");
  });

  test("a message that already opens with its code is not prefixed twice", () => {
    const refusal = new DispatchServiceError(
      "ISSUE_CLOSED",
      409,
      "ISSUE_CLOSED: the issue is closed"
    );
    expect(messageFor(refusal)).toBe("ISSUE_CLOSED: the issue is closed");
  });
});

const bun14 = (code: string) => Object.assign(new TypeError("Unable to connect"), { code });
const bun13 = (code: string) => Object.assign(new Error("Unable to connect"), { code });

// These socket cases exercise the client's outcome when an injected transport
// reuses a connection. The default Dispatch transport disables reuse.
const pooledFetch = Object.assign(
  (input: Parameters<typeof fetch>[0], init?: RequestInit) =>
    fetch(input, { ...init, keepalive: true }),
  { preconnect: fetch.preconnect }
);

describe("fetchFailed", () => {
  test.each([
    ["Bun 1.4, refused", bun14("ECONNREFUSED")],
    ["Bun 1.3, refused", bun13("ConnectionRefused")],
    ["Bun 1.3, a name that did not resolve, looked up again", bun13("FailedToOpenSocket")],
    ["Bun 1.3, reset", bun13("ECONNRESET")],
  ])("a request that got no answer (%s) is a fetch failure", (_, error) => {
    expect(fetchFailed(error)).toBe(true);
  });

  test("a deadline, and an error that carries no code, are not", () => {
    expect(fetchFailed(new DOMException("The operation timed out.", "TimeoutError"))).toBe(false);
    expect(fetchFailed(new Error("a bug of this client"))).toBe(false);
  });
});

describe("reachedNothing", () => {
  test.each([
    ["Bun 1.4, refused", bun14("ECONNREFUSED")],
    ["Bun 1.3, refused", bun13("ConnectionRefused")],
    ["Bun 1.3, a name that did not resolve, looked up again", bun13("FailedToOpenSocket")],
    ["Bun 1.4, no local address to connect from", bun14("EADDRNOTAVAIL")],
    ["Bun 1.4, a self-signed certificate", bun14("DEPTH_ZERO_SELF_SIGNED_CERT")],
    ["Bun 1.4, an unknown authority", bun14("UNABLE_TO_GET_ISSUER_CERT_LOCALLY")],
    ["Bun 1.4, a certificate for another name", bun14("ERR_TLS_CERT_ALTNAME_INVALID")],
    ["Bun 1.4, an expired certificate", bun14("CERT_HAS_EXPIRED")],
  ])(
    "a POST or a PATCH whose connection or handshake failed (%s) reached no server",
    (_, error) => {
      expect(reachedNothing(error, "POST")).toBe(true);
      expect(reachedNothing(error, "patch")).toBe(true);
    }
  );

  test.each([
    ["Bun 1.4, a reset", bun14("ECONNRESET")],
    ["Bun 1.3, a reset", bun13("ECONNRESET")],
    ["Bun 1.4, a TLS session that failed after its handshake", bun14("EPROTO")],
  ])(
    "a failure that can follow the request on its connection (%s) may have reached the server",
    (_, error) => {
      expect(reachedNothing(error, "POST")).toBe(false);
    }
  );

  test.each(["GET", "HEAD", "PUT", "DELETE", "OPTIONS"])(
    "Bun sends a request of method %s again after its kept-alive connection closed, so a failure on the new connection can follow a request the server read",
    async (method) => {
      const server = keptAliveThen("refused");
      try {
        expect(await (await fetch(server.url)).text()).toBe("ok");
        const error = await fetch(server.url, {
          method,
          ...(method === "PUT" || method === "DELETE" ? { body: "{}" } : {}),
        }).catch((caught: unknown) => caught);
        expect(server.read).toEqual(["GET /write HTTP/1.1", `${method} /write HTTP/1.1`]);
        expect(error).toMatchObject({ code: "ECONNREFUSED" });
        expect(reachedNothing(error, method)).toBe(false);
      } finally {
        server.stop();
      }
    }
  );

  test.each(["POST", "PATCH"])(
    "Bun does not send a request of method %s again after its kept-alive connection closed: it reports the reset",
    async (method) => {
      const server = keptAliveThen("refused");
      try {
        expect(await (await fetch(server.url)).text()).toBe("ok");
        const error = await fetch(server.url, { method, body: "{}" }).catch(
          (caught: unknown) => caught
        );
        expect(server.read).toEqual(["GET /write HTTP/1.1", `${method} /write HTTP/1.1`]);
        expect(error).toMatchObject({ code: "ECONNRESET" });
        expect(reachedNothing(error, method)).toBe(false);
      } finally {
        server.stop();
      }
    }
  );

  test("a delete Dispatch read on a kept-alive connection, then refused on a new one, is unsettled and says to check it", async () => {
    const server = keptAliveThen("refused");
    try {
      expect(await (await fetch(server.url)).text()).toBe("ok");
      const client = new DispatchClient(server.origin, bearerCredential("secret"), pooledFetch);
      const error = await client
        .deleteComment("comment-1", { kind: "session", id: "session-1" })
        .catch((caught: unknown) => caught);
      expect(server.read).toEqual([
        "GET /write HTTP/1.1",
        "DELETE /api/v1/comments/comment-1 HTTP/1.1",
      ]);
      expect(error).toBeInstanceOf(DispatchWriteUnsettledError);
      expect(writeOutcomeUnknown(error)).toBe(true);
      expect((error as Error).message).toContain("ECONNREFUSED");
      expect((error as Error).message).toMatch(/\bcheck\b.*\bbefore retrying\b/i);
    } finally {
      server.stop();
    }
  });

  test("a POST to a port nothing listens on reached no server", async () => {
    const server = keptAliveThen("refused");
    try {
      server.close();
      const error = await fetch(server.url, { method: "POST", body: "{}" }).catch(
        (caught: unknown) => caught
      );
      expect(server.read).toEqual([]);
      expect(error).toMatchObject({ code: "ECONNREFUSED" });
      expect(reachedNothing(error, "POST")).toBe(true);
    } finally {
      server.stop();
    }
  });

  test("a session move reservation to a port nothing listens on says nothing reached Dispatch, not that it may have taken effect", async () => {
    const server = keptAliveThen("refused");
    try {
      server.close();
      const client = new DispatchClient(server.origin, bearerCredential("secret"));
      const error = await client
        .sendRoute("POST", "/api/v2/session-moves", '{"sandbox_uid":"sandbox-1"}')
        .catch((caught: unknown) => caught);
      expect(server.read).toEqual([]);
      const message = (error as Error).message;
      expect(message).toContain("ECONNREFUSED");
      expect(writeOutcomeUnknown(error)).toBe(false);
      expect(message).not.toContain("sandbox-1");
    } finally {
      server.stop();
    }
  });

  test("a session move reservation stays unsettled when a fetch override reports a tunnel refusal", async () => {
    const token = fixtureSecret("dsp");
    const tunnelRefused = Object.assign(
      new Error(`Proxy refused to open a tunnel: 407 Proxy Authentication Required (${token})`),
      { code: "ERR_PROXY_TUNNEL" }
    );
    const requests: string[] = [];
    const fetchImpl = (async (input: Parameters<typeof fetch>[0], init?: RequestInit) => {
      requests.push(`${init?.method} ${new URL(String(input)).pathname}`);
      throw tunnelRefused;
    }) as unknown as typeof fetch;
    const client = new DispatchClient("http://dispatch.test", bearerCredential(token), fetchImpl);
    const error = await client
      .sendRoute("POST", "/api/v2/session-moves", '{"sandbox_uid":"sandbox-1"}')
      .catch((caught: unknown) => caught);
    expect(requests).toEqual(["POST /api/v2/session-moves"]);
    expect(error).toBeInstanceOf(DispatchWriteUnsettledError);
    expect(error).toMatchObject({ attempts: 1, status: undefined });
    expect(writeOutcomeUnknown(error)).toBe(true);
    const message = (error as Error).message;
    expect(message).toMatch(/\breservation\b/i);
    expect(message).toMatch(/\bmay (?:or may not )?have taken effect\b/i);
    expect(message).toMatch(/\b(?:check|read)\b.*\bbefore retrying\b/i);
    expect(message).not.toMatch(/\b(?:not made|nothing reached Dispatch|nothing was sent)\b/i);
    expect(message).not.toContain("sandbox-1");
    expect(message).not.toContain(token);
  });
});

async function runGatewayCommand(
  origin: string,
  args: readonly string[],
  token: string,
  body?: string
) {
  const state = makeDirectory();
  const entry = join(import.meta.dir, "..", "..", "bin", "dispatch.ts");
  const child = Bun.spawn([process.execPath, entry, ...args], {
    cwd: state,
    env: {
      PATH: process.env.PATH,
      NO_PROXY: process.env.NO_PROXY,
      no_proxy: process.env.no_proxy,
      HOME: state,
      DISPATCH_STATE_DIR: state,
      DISPATCH_URL: origin,
      DISPATCH_TOKEN: token,
    },
    stdin: body === undefined ? "ignore" : Buffer.from(body),
    stdout: "pipe",
    stderr: "pipe",
  });
  const [exit, stdout, stderr] = await Promise.all([
    child.exited,
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
  ]);
  return { exit, stdout, stderr };
}

function runRawPost(origin: string, path: string, body: string, token = fixtureSecret("cli")) {
  return runGatewayCommand(
    origin,
    ["api", "--method", "POST", "--path", path, "--body-file", "-"],
    token,
    body
  );
}

const rawEditId = "e72d9034-c74d-44c5-88ba-4008903034ac";
const rawCreationBody = '{"project":"EXAMPLE","title":"Receipt check"}';

test.each([
  ["/api/v1/issues", "/api/v1/issues?project=EXAMPLE", 201],
  ["/api/v1/%69ssues?query=%2f%2F%23", "/api/v1/issues?project=EXAMPLE", 201],
  [`/api/v1/artifacts/${rawEditId}/edits`, `/api/v1/artifacts/${rawEditId}/text`, 200],
  [
    "/api/v1/art%69facts/e72d9034%2dc74d%2D44c5-88ba-4008903034ac/%65dits",
    `/api/v1/artifacts/${rawEditId}/text`,
    200,
  ],
  [
    "/api/v1/issues/EXAMPLE-1/artifacts/doc/edits",
    "/api/v1/issues/EXAMPLE-1/artifacts/doc/text",
    200,
  ],
  [
    "/api/v1/%69ssues/EXAMPLE-1/art%69facts/a%2Fb/%65dits",
    "/api/v1/%69ssues/EXAMPLE-1/art%69facts/a%2Fb/text",
    200,
  ],
  [
    "/api/v1/issues/EXAMPLE-1/artifacts/a%7Cb/%65dits?query=a|b",
    "/api/v1/issues/EXAMPLE-1/artifacts/a%7Cb/text",
    200,
  ],
  [
    "/api/v1/projects/EXAMPLE/artifacts/doc/edits",
    "/api/v1/projects/EXAMPLE/artifacts/doc/text",
    200,
  ],
  [
    "/api/v1/pr%6f%6Aects/EXAMPLE/artifacts/%252F/%65dits?query=%2f%2F",
    "/api/v1/pr%6f%6Aects/EXAMPLE/artifacts/%252F/text",
    200,
  ],
] as const)(
  "the raw route %s requires a receipt after one exact send",
  async (path, read, status) => {
    const sent: Array<{ path: string; nonce: string | null; key: string | null; body: string }> =
      [];
    const server = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      async fetch(request) {
        const target = new URL(request.url);
        sent.push({
          path: target.pathname + target.search,
          nonce: request.headers.get("X-Dispatch-Write-Request"),
          key: request.headers.get("Idempotency-Key"),
          body: await request.text(),
        });
        return Response.json({}, { status });
      },
    });
    try {
      const body = status === 201 ? rawCreationBody : '{"ops":[]}';
      const shown = await runRawPost(server.url.origin, path, body);
      expect(sent).toEqual([
        { path, nonce: expect.stringMatching(/^[a-f0-9-]{36}$/), key: null, body },
      ]);
      expect(shown.exit).toBe(1);
      expect(shown.stdout).toContain("ANSWER_INVALID");
      expect(shown.stdout).toContain(`dispatch api --path "${read}"`);
      if (path.includes("/%69ssues/")) {
        expect(shown.stdout).toContain(
          'dispatch api --path "/api/v1/%69ssues/EXAMPLE-1/art%69facts"'
        );
      }
    } finally {
      server.stop(true);
    }
  }
);

test.each([
  "/api/v1/%6Zssues",
  "/api/v1/issues/EXAMPLE-1/artifacts/%E2%82/edits",
  "/api/v1/artifacts/example/edits%",
  "/api/v1/artifacts/%FF/edits",
  "/api/v1/issues/EXAMPLE-1/artifacts/%C0/edits",
  "/api/v1/artifacts%2Fabc|/edits",
  "/api/v1/issues%2FEXAMPLE-1/artifacts/abc|/edits",
  "/api/v1/projects%2FEXAMPLE/artifacts/abc|/edits",
  "/api/v1/artifacts/abc|/edits",
  "/api/v1/issues#fragment",
  "/api/v2/%73ession-moves",
])("the raw command refuses %s before it reaches the socket", async (path) => {
  let requests = 0;
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch() {
      requests++;
      return Response.json({}, { status: 201 });
    },
  });
  try {
    const shown = await runRawPost(server.url.origin, path, rawCreationBody);
    expect(requests).toBe(0);
    expect(shown.exit).not.toBe(0);
    expect(shown.stdout).toMatch(/path|route/i);
  } finally {
    server.stop(true);
  }
});

test("the raw command validates the whole write path before presenting credentials", async () => {
  let presentations = 0;
  const paths: string[] = [];
  const credential = bearerCredential(fixtureSecret("route"));
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch(request) {
      paths.push(new URL(request.url).pathname);
      return Response.json({});
    },
  });
  const makeClient = (base: string) =>
    new DispatchClient(`${server.url.origin}${base}`, {
      ...credential,
      headers(method, url, session, signal) {
        presentations++;
        return credential.headers(method, url, session, signal);
      },
    });
  try {
    const path = "/api/v1/recipients";
    await makeClient("/edge%7C").sendRoute("POST", path, "{}");
    expect(presentations).toBe(1);
    expect(paths).toEqual([`/edge%7C${path}`]);
    for (const [base, route] of [
      ["/edge|", path],
      ["", "/api/v1/artifacts/%FF/edits"],
      ["", "/api/v1/issues/EXAMPLE-1/artifacts/%C0/edits"],
    ] as const) {
      await expect(makeClient(base).sendRoute("POST", route, "{}")).rejects.toThrow("write path");
    }
    expect(presentations).toBe(1);
    expect(paths).toEqual([`/edge%7C${path}`]);
  } finally {
    server.stop(true);
  }
});

test.each([
  "/api/v1/issues/EXAMPLE-1/artifacts/%2f/edits",
  "/api/v1/projects/%2F/artifacts/doc/edits",
  "/api/v1/issues/EXAMPLE-1/claim",
])("the raw command sends %s without a receipt request", async (path) => {
  const nonces: Array<string | null> = [];
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch(request) {
      nonces.push(request.headers.get("X-Dispatch-Write-Request"));
      return Response.json({ ordinary: true });
    },
  });
  try {
    const shown = await runRawPost(server.url.origin, path, "{}");
    expect(nonces).toEqual([null]);
    expect(shown.exit).toBe(0);
    expect(JSON.parse(shown.stdout)).toEqual({ ordinary: true });
  } finally {
    server.stop(true);
  }
});

test.each([
  ["ordinary HTTPS", "https", "/sign-in", ""],
  ["an apostrophe in the HTTPS path", "https", "/team's/sign-in", ""],
  ["a quoted HTTPS address", "https", "/team's/sign-in", "'"],
  ["a non-HTTP absolute URL", "postgresql", "/database", ""],
])(
  "the raw CLI hides URL credentials in server error text for %s",
  async (_, scheme, path, quote) => {
    const token = fixtureSecret("present");
    const suffix = token.slice(-12);
    const bearer = fixtureSecret("bearer");
    const user = fixtureSecret("user");
    const password = `${fixtureSecret("pass")}%40key`;
    const queryValue = fixtureSecret("query");
    let requests = 0;
    const server = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      fetch() {
        requests++;
        return Response.json(
          {
            code: "ISSUE_INPUT",
            error:
              `Sign in at ${quote}${scheme}://${user}:${password}@login.example.invalid${path}?code=${queryValue}${quote}. ` +
              `Previous token suffix ${suffix}. Authorization: Bearer ${bearer}`,
          },
          { status: 400 }
        );
      },
    });
    try {
      const shown = await runRawPost(server.url.origin, "/api/v1/issues", rawCreationBody, token);
      expect(requests).toBe(1);
      expect(shown.exit).toBe(1);
      const diagnostic = shown.stdout + shown.stderr;
      for (const value of [suffix, bearer, user, password, queryValue]) {
        expect(diagnostic).not.toContain(value.slice(-10));
      }
      expect(diagnostic).toContain(`${quote}${scheme}://login.example.invalid${path}?code=`);
      if (quote) expect(diagnostic).toContain("'. Previous token suffix");
      expect(diagnostic).toContain("Authorization: Bearer [redacted]");
    } finally {
      server.stop(true);
    }
  }
);

test.each([
  ["/accounts;mode=member/sign-in", ""],
  ["/accounts!private/team's/sign-in", "'"],
  ["./sign-in", ""],
  ["../accounts/sign-in", ""],
  ["accounts/sign-in", ""],
])("the raw CLI hides query values in a relative sign-in path %s", async (path, quote) => {
  const token = fixtureSecret("sent");
  const query = `${fixtureSecret("query")},;).;`;
  let requests = 0;
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch() {
      requests++;
      return Response.json(
        {
          code: "ISSUE_INPUT",
          error: `Sign in at ${quote}${path}?code=${query}${quote}. Contact support for help.`,
        },
        { status: 400 }
      );
    },
  });
  try {
    const shown = await runRawPost(server.url.origin, "/api/v1/issues", rawCreationBody, token);
    expect(requests).toBe(1);
    expect(shown.exit).toBe(1);
    const diagnostic = shown.stdout + shown.stderr;
    expect(diagnostic).not.toContain(query.slice(-10));
    expect(diagnostic).not.toContain(",;).;");
    expect(diagnostic).toContain(`${quote}${path}?code=`);
    expect(diagnostic).toContain("Contact support for help.");
    if (quote) expect(diagnostic).toContain("'. Contact support for help.");
  } finally {
    server.stop(true);
  }
});

test("the raw CLI masks punctuation at the end of an absolute URL query value", async () => {
  const token = fixtureSecret("sent");
  const querySuffix = ",;).;";
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch: () =>
      Response.json(
        {
          code: "ISSUE_INPUT",
          error:
            `Sign in at https://login.example.invalid/welcome?code=${fixtureSecret("query")}${querySuffix} ` +
            "then contact support.",
        },
        { status: 400 }
      ),
  });
  try {
    const shown = await runRawPost(server.url.origin, "/api/v1/issues", rawCreationBody, token);
    const diagnostic = shown.stdout + shown.stderr;
    expect(shown.exit).toBe(1);
    expect(diagnostic).toContain("login.example.invalid/welcome?code=");
    expect(diagnostic).toContain("then contact support.");
    expect(diagnostic).not.toContain(querySuffix);
  } finally {
    server.stop(true);
  }
});

test.each([
  [404, "NOT_FOUND"],
  [429, "OVERLOADED"],
] as const)(
  "a GET %s hides server credentials in CLI and structured failure details",
  async (status, code) => {
    const token = fixtureSecret("present");
    const suffix = token.slice(-12);
    const bearer = fixtureSecret("bearer");
    const addressUser = fixtureSecret("user");
    const query = fixtureSecret("signin");
    const fragment = fixtureSecret("fragment");
    const relative = fixtureSecret("relative");
    const schemeRelative = fixtureSecret("schemer");
    const noScheme = fixtureSecret("barehost");
    const hintValue = fixtureSecret("hint");
    const paths: string[] = [];
    const server = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      fetch(request) {
        paths.push(new URL(request.url).pathname);
        return Response.json(
          {
            code,
            error:
              `Sign in at HTTPS://${addressUser}@login.example.invalid/welcome?code=${query}&code=${query}#access_token=${fragment}. ` +
              `Alternate locations /?code=${relative}, //login.example.invalid/session?code=${schemeRelative} ` +
              `and accounts.example.invalid/sign-in?code=${noScheme}. Previous token suffix ${suffix}. Bearer ${bearer}`,
            hint: `Use https://hints.example.invalid/help?code=${hintValue} for instructions.`,
          },
          { status, headers: { "Retry-After": "86400" } }
        );
      },
    });
    try {
      const path = "/api/v1/issues/EXAMPLE-1";
      const cli = await runGatewayCommand(server.url.origin, ["api", "--path", path], token);
      const client = new DispatchClient(server.url.origin, bearerCredential(token));
      const error = await client.readRoute(path).catch((caught: unknown) => caught);
      expect(paths).toEqual([path, path]);
      expect(cli.exit).toBe(1);
      expect(error).toBeInstanceOf(DispatchServiceError);
      const observations = {
        cli: cli.stdout + cli.stderr,
        rendered: messageFor(error),
        structured: JSON.stringify(error),
      };
      expect(error).toMatchObject({
        status,
        code,
        hint: expect.stringContaining("hints.example.invalid/help"),
      });
      for (const [surface, diagnostic] of Object.entries(observations)) {
        expect(diagnostic, surface).toContain("hints.example.invalid/help");
        for (const secret of [
          suffix,
          bearer,
          addressUser,
          query,
          fragment,
          relative,
          schemeRelative,
          noScheme,
          hintValue,
        ]) {
          expect(diagnostic, surface).not.toContain(secret.slice(-10));
        }
      }
      for (const diagnostic of [observations.cli, observations.rendered]) {
        expect(diagnostic).toContain("login.example.invalid/welcome?code=");
        expect(diagnostic).toContain("accounts.example.invalid/sign-in?code=");
        expect(diagnostic).toContain(status === 429 ? "Retry-After" : "Alternate locations");
      }
    } finally {
      server.stop(true);
    }
  }
);

test("an opaque GET error redacts the request target and the upstream diagnostic", async () => {
  const token = fixtureSecret("sent");
  const targetSecret = fixtureSecret("target");
  const user = fixtureSecret("upuser");
  const bodySecret = fixtureSecret("upsecret");
  const statusSecret = fixtureSecret("status");
  const body = `Upstream login at https://${user}@login.example.invalid/help?code=${bodySecret}`;
  const sent: string[] = [];
  const server = Bun.listen<{ head: string }>({
    hostname: "127.0.0.1",
    port: 0,
    socket: {
      open(socket) {
        socket.data = { head: "" };
      },
      data(socket, chunk) {
        socket.data.head += chunk.toString("ascii");
        if (!socket.data.head.includes("\r\n\r\n")) return;
        const target = socket.data.head.split(" ", 2)[1] ?? "";
        sent.push(
          new URL(target, "https://dispatch.example.invalid").searchParams.get("code") ?? ""
        );
        socket.end(
          `HTTP/1.1 502 See https://proxy.example.invalid/status?code=${statusSecret}\r\n` +
            `Content-Type: text/plain\r\nContent-Length: ${Buffer.byteLength(body)}\r\n` +
            `Connection: close\r\n\r\n${body}`
        );
      },
    },
  });
  try {
    const cli = await runGatewayCommand(
      `http://127.0.0.1:${server.port}`,
      ["api", "--path", `/api/v1/issues?code=${targetSecret}`],
      token
    );
    expect(sent).toEqual([targetSecret]);
    expect(cli.exit).toBe(1);
    const diagnostic = cli.stdout + cli.stderr;
    expect(diagnostic).toContain("/api/v1/issues?code=");
    expect(diagnostic).toContain("login.example.invalid/help");
    expect(diagnostic).toContain("proxy.example.invalid/status");
    for (const secret of [targetSecret, user, bodySecret, statusSecret]) {
      expect(diagnostic).not.toContain(secret.slice(-10));
    }
  } finally {
    server.stop(true);
  }
});

test.each([
  ["plain-text", "forwarded", true, false, false],
  ["plain-text", "blocked without proof", false, false, false],
  ["plain-text", "blocked with an unverified forwarding header", false, true, false],
  ["plain-text", "forwarded with a false forwarding header", true, true, false],
  ["JSON", "forwarded", true, false, false],
  ["JSON", "blocked without proof", false, false, false],
  ["UPSTREAM_QUOTA", "forwarded", true, false, false],
  ["UPSTREAM_QUOTA", "blocked with an unverified forwarding header", false, true, false],
  ["UPSTREAM_QUOTA", "forwarded with a code-only JSON body", true, false, true],
  ["GOING_RUN_QUEUE_FULL", "forwarded", true, false, false],
  ["GOING_RUN_QUEUE_FULL", "forwarded with a false forwarding header", true, true, false],
  ["EDIT_QUEUE_FULL", "forwarded", true, false, false],
  ["OVERLOADED", "forwarded", true, false, false],
  ["BROKER_TOKEN_RATE_LIMITED", "forwarded", true, false, false],
] as const)(
  "a %s gateway 429 after an unkeyed POST that was %s",
  async (format, _, forward, marked, codeOnly) => {
    const path = "/api/v1/issues";
    const saved: string[] = [];
    const originStatuses: number[] = [];
    const requests: { method: string; path: string; key: string | null }[] = [];
    const origin = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      async fetch(request) {
        if (new URL(request.url).pathname !== path) return new Response(null, { status: 404 });
        if (request.method === "GET") return Response.json(saved);
        saved.push(await request.text());
        return Response.json({ created: true }, { status: 201 });
      },
    });
    const gateway = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      async fetch(request) {
        const pathname = new URL(request.url).pathname;
        requests.push({
          method: request.method,
          path: pathname,
          key: request.headers.get("Idempotency-Key"),
        });
        if (forward) {
          const answer = await fetch(new URL(pathname, origin.url), {
            method: request.method,
            body: await request.text(),
            headers: { "Content-Type": "application/json" },
          });
          originStatuses.push(answer.status);
          await answer.text();
        }
        const headers: HeadersInit = marked
          ? { "Cipher-Proxy-Forwarded": "false", "Cipher-Proxy-Code": "GRANT_NOT_LIVE" }
          : {};
        if (format !== "plain-text") {
          return Response.json(
            codeOnly
              ? { code: format }
              : { ...(format === "JSON" ? {} : { code: format }), error: "slow down" },
            { status: 429, headers: { ...headers, "Retry-After": "0" } }
          );
        }
        return new Response("slow down", {
          status: 429,
          headers: { "Content-Type": "text/plain", ...headers },
        });
      },
    });
    try {
      const libraryBody = JSON.stringify({ project: "EXAMPLE", title: "Library request" });
      const cliBody = JSON.stringify({ project: "EXAMPLE", title: "CLI request" });
      const client = new DispatchClient(
        gateway.url.origin,
        bearerCredential(fixtureSecret("post"))
      );
      const error = await client
        .sendRoute("POST", path, libraryBody)
        .catch((caught: unknown) => caught);
      const { exit, stdout, stderr } = await runRawPost(gateway.url.origin, path, cliBody);
      expect(requests).toEqual([
        { method: "POST", path, key: null },
        { method: "POST", path, key: null },
      ]);
      expect(originStatuses).toEqual(forward ? [201, 201] : []);
      const read = await fetch(new URL(path, origin.url));
      expect(read.status).toBe(200);
      expect(await read.json()).toEqual(forward ? [libraryBody, cliBody] : []);
      expect(exit).toBe(1);
      expect(stderr.trim().split("\n")).toContain("dispatch: status: 429");
      for (const message of [stdout, (error as Error).message]) {
        expect(message).toMatch(/\bmay (?:or may not )?have reached Dispatch\b/i);
        expect(message).toMatch(/\bcheck\b.*\bbefore retrying\b/i);
        expect(message).not.toMatch(/did not (?:reach|forward the write to) Dispatch/i);
      }
      const code = format === "plain-text" || format === "JSON" ? "HTTP_429" : format;
      expect(error).toBeInstanceOf(DispatchWriteUnsettledError);
      expect(error).toMatchObject({ status: 429, code });
      expect(stdout).toContain(`${code}:`);
      expect(stdout).toContain('dispatch api --path "/api/v1/issues?project=EXAMPLE"');
      expect(writeOutcomeUnknown(error)).toBe(true);
    } finally {
      gateway.stop(true);
      origin.stop(true);
    }
  }
);

const wholeDocumentToken = `sha256:${"17".repeat(32)}`;

test("a guarded edit retains the first 429 if the caller changes before retry", async () => {
  let caller = "first";
  const sent: Array<string | null> = [];
  const fetchEdit = (async (_url, init) => {
    sent.push(new Headers(init?.headers).get("Authorization"));
    return Response.json({ code: "UPSTREAM_QUOTA", error: "Wait." }, { status: 429 });
  }) as typeof fetch;
  const client = new DispatchClient(
    "http://dispatch.test",
    {
      ...bearerCredential("fixture-token"),
      headers: () => ({ Authorization: `Bearer ${caller}` }),
      identity: (headers) => new Headers(headers).get("Authorization") ?? undefined,
    },
    fetchEdit,
    {
      writeRetry: {
        ...DISPATCH_WRITE_RETRY,
        pause: async () => {
          caller = "changed";
        },
      },
    }
  );
  const error = await client
    .sendRoute(
      "POST",
      "/api/v1/artifacts/example-doc/edits",
      JSON.stringify({ ops: [], precondition: { document: wholeDocumentToken } })
    )
    .catch((cause: unknown) => cause);
  expect(error).toMatchObject({ status: 429, code: "UPSTREAM_QUOTA" });
  expect(writeOutcomeUnknown(error)).toBe(true);
  expect(sent).toEqual(["Bearer first"]);
});

test.each([
  { name: "guarded before storage", guarded: true, forwardFirst: false },
  { name: "guarded after storage", guarded: true, forwardFirst: true },
  {
    name: "guarded after storage even with a credential refresh available",
    guarded: true,
    forwardFirst: true,
    refreshFailure: true,
  },
  {
    name: "unconditional after storage",
    guarded: false,
    forwardFirst: true,
  },
  ...["text/html", "application/json"].map((substitute) => ({
    name: `guarded with a substituted ${substitute} response`,
    guarded: true,
    forwardFirst: true,
    substitute,
  })),
  ...["lost_ops", "version"].map((missing) => ({
    name: `guarded with a response missing ${missing}`,
    guarded: true,
    forwardFirst: true,
    missing,
  })),
  ...[
    ["malformed token", '"precondition":{"document":"initial-document-token"}'],
    ["block condition", '"precondition":{"blocks":[{"id":"example","token":"block-token"}]}'],
    [
      "duplicate root condition",
      `"precondition":null,"precondition":{"document":"${wholeDocumentToken}"}`,
    ],
    [
      "duplicate document token",
      `"precondition":{"document":null,"document":"${wholeDocumentToken}"}`,
    ],
    [
      "case alias of root condition",
      `"precondition":{"document":"${wholeDocumentToken}"},"Precondition":null`,
    ],
    [
      "case alias of document token",
      `"precondition":{"document":"${wholeDocumentToken}","Document":null}`,
    ],
    [
      "mixed document and block conditions",
      `"precondition":{"document":"${wholeDocumentToken}","blocks":[{"id":"example","token":"block-token"}]}`,
    ],
  ].map(([name, condition]) => ({
    name,
    condition,
    guarded: false,
    forwardFirst: true,
  })),
])("raw document edit sends once when $name", async (row) => {
  const path = "/api/v1/artifacts/example-doc/edits";
  const operations = JSON.stringify([
    { op: "insert", into: "last", markdown: "A fixture paragraph." },
  ]);
  const condition =
    "condition" in row
      ? row.condition
      : row.guarded
        ? `"precondition":{"document":"${wholeDocumentToken}"}`
        : undefined;
  const body = `{"ops":${operations}${condition === undefined ? "" : `,${condition}`}}`;
  const sent: string[] = [];
  const edited = {
    applied: 1,
    changed: true,
    token: `sha256:${"8a".repeat(32)}`,
    lost_ops: [],
    unchanged_ops: [],
    version: {
      number: 2,
      named: false,
      summary: null,
      authors: [{ kind: "user", id: "fixture-author", proven: true }],
      created_at: "2026-12-29T15:36:37.720442Z",
      size: 17,
    },
    written: "A fixture paragraph.",
  };
  const saved: string[] = [];
  const replies: number[] = [];
  const origin = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    async fetch(request) {
      if (request.method === "GET") return Response.json(saved);
      const bytes = await request.text();
      const hasBase = JSON.parse(bytes).precondition?.document === wholeDocumentToken;
      if (saved.length !== 0 && hasBase) {
        return Response.json(
          { code: "PRECONDITION_FAILED", error: "document changed" },
          { status: 409 }
        );
      }
      saved.push(bytes);
      return Response.json(edited);
    },
  });
  const gateway = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    async fetch(request) {
      expect(request.method).toBe("POST");
      expect(request.headers.get("Idempotency-Key")).toBeNull();
      sent.push(await request.text());
      if ("refreshFailure" in row && row.refreshFailure && sent.length === 2) {
        return Response.json({ code: "BROKER_TOKEN_NOT_ACTIVE" }, { status: 401 });
      }
      if (sent.length === 1 && !row.forwardFirst) return new Response("slow down", { status: 429 });
      const response = await fetch(new URL(path, origin.url), {
        method: "POST",
        body: sent.at(-1),
      });
      replies.push(response.status);
      if ("substitute" in row) {
        await response.body?.cancel();
        return new Response(row.substitute === "text/html" ? "<p>OK</p>" : "{}", {
          headers: { "Content-Type": row.substitute },
        });
      }
      if ("missing" in row) {
        const captured = (await response.json()) as Record<string, unknown>;
        return Response.json({ ...captured, [row.missing]: undefined });
      }
      if (sent.length !== 1) return response;
      await response.body?.cancel();
      return new Response("slow down", { status: 429 });
    },
  });
  try {
    if ("refreshFailure" in row && row.refreshFailure) {
      let stale = false;
      let refreshes = 0;
      const token = fixtureSecret("edit");
      const client = new DispatchClient(
        gateway.url.origin,
        {
          ...bearerCredential(token),
          stale() {
            stale = true;
          },
          headers() {
            if (stale) {
              refreshes++;
              throw new Error("fixture broker refused refresh");
            }
            return { Authorization: `Bearer ${token}` };
          },
        },
        fetch,
        { writeRetry: { ...DISPATCH_WRITE_RETRY, pause: async () => {} } }
      );
      const error = await client.sendRoute("POST", path, body).catch((caught: unknown) => caught);
      expect(refreshes).toBe(0);
      const readBack = await fetch(new URL(path, origin.url));
      expect(readBack.status).toBe(200);
      expect(await readBack.json()).toEqual([body]);
      expect(sent).toEqual([body]);
      expect(replies).toEqual([200]);
      expect(error).toBeInstanceOf(DispatchWriteUnsettledError);
      expect(error).toMatchObject({ status: 429, code: "HTTP_429" });
      expect(writeOutcomeUnknown(error)).toBe(true);
      return;
    }
    const result = await runRawPost(gateway.url.origin, path, body);
    const readBack = await fetch(new URL(path, origin.url));
    expect(readBack.status).toBe(200);
    expect(await readBack.json()).toEqual(row.forwardFirst ? [body] : []);
    expect(sent).toEqual([body]);
    expect(replies).toEqual(row.forwardFirst ? [200] : []);
    const status = "substitute" in row || "missing" in row ? 200 : 429;
    expect(result.exit).toBe(1);
    expect(result.stderr.trim().split("\n")).toContain(`dispatch: status: ${status}`);
    expect(result.stdout).toMatch(/may .*have reached Dispatch.*before retrying/i);
    expect(result.stdout).toContain('dispatch api --path "/api/v1/artifacts/example-doc/text"');
  } finally {
    gateway.stop(true);
    origin.stop(true);
  }
});

test.each([
  [429, "forwarding", true, false],
  [302, "forwarding", true, false],
  [429, "refusal with an unverified forwarding header", false, true],
  [429, "forwarding with a false forwarding header", true, true],
] as const)(
  "raw session move reservation gets %i after gateway %s",
  async (status, _, forwarded, marked) => {
    const path = "/api/v2/session-moves";
    const redirectPath = "/redirect-target";
    const sandboxUid = "00000000-0000-4000-8000-000000000001";
    const registrationProof = "fixture-registration-proof";
    const responseMarker = "fixture-gateway-reservation-response-body";
    const reservations: { session_id: string; sandbox_uid: string }[] = [];
    const originStatuses: number[] = [];
    const gatewayRequests: string[] = [];
    const origin = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      async fetch(request) {
        if (new URL(request.url).pathname !== path) return new Response(null, { status: 404 });
        if (request.method === "GET") return Response.json(reservations);
        if (request.method !== "POST") return new Response(null, { status: 405 });
        const input = (await request.json()) as {
          sandbox_uid?: string;
          registration_proof?: string;
        };
        if (input.sandbox_uid !== sandboxUid || input.registration_proof !== registrationProof) {
          return new Response(null, { status: 400 });
        }
        const reservation = { session_id: "fixture-session", sandbox_uid: input.sandbox_uid };
        reservations.push(reservation);
        return Response.json(reservation, { status: 201 });
      },
    });
    const gateway = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      async fetch(request) {
        const pathname = new URL(request.url).pathname;
        gatewayRequests.push(`${request.method} ${pathname}`);
        if (pathname === redirectPath) return new Response("redirect target");
        if (request.method !== "POST" || pathname !== path) {
          return new Response(null, { status: 404 });
        }
        if (forwarded) {
          const answer = await fetch(new URL(path, origin.url), {
            method: "POST",
            body: await request.text(),
            headers: { "Content-Type": "application/json" },
          });
          originStatuses.push(answer.status);
          await answer.text();
        }
        const headers = new Headers();
        if (status === 302) headers.set("Location", redirectPath);
        if (marked) {
          headers.set("Cipher-Proxy-Forwarded", "false");
          headers.set("Cipher-Proxy-Code", "GRANT_NOT_LIVE");
        }
        return Response.json({ error: responseMarker }, { status, headers });
      },
    });
    try {
      if (status === 302) {
        const target = await fetch(new URL(redirectPath, gateway.url));
        expect(await target.text()).toBe("redirect target");
        expect(gatewayRequests.splice(0)).toEqual([`GET ${redirectPath}`]);
      }
      const body = JSON.stringify({
        sandbox_uid: sandboxUid,
        registration_proof: registrationProof,
      });
      const { exit, stdout, stderr } = await runRawPost(gateway.url.origin, path, body);
      expect(gatewayRequests).toEqual([`POST ${path}`]);
      expect(originStatuses).toEqual(forwarded ? [201] : []);
      const readBack = await fetch(new URL(path, origin.url));
      expect(readBack.status).toBe(200);
      expect(await readBack.json()).toEqual(
        forwarded ? [{ session_id: "fixture-session", sandbox_uid: sandboxUid }] : []
      );
      expect(exit).toBe(1);
      expect(stdout + stderr).not.toContain(responseMarker);
      const uncertain = /\bmay (?:or may not )?have (?:reached Dispatch|taken effect|been made)\b/i;
      const notSent =
        /\b(?:did not forward|did not reach Dispatch|nothing reached Dispatch|reservation was not made)\b/i;
      const checkBeforeRetrying = /\b(?:check|read)\b.*\bbefore retrying\b/i;
      expect(stdout).toMatch(uncertain);
      expect(stdout).toMatch(checkBeforeRetrying);
      expect(stdout).not.toMatch(notSent);
      if (status === 429) {
        expect(stderr.trim().split("\n")).toContain("dispatch: status: 429");
      } else {
        expect(stdout).toMatch(/\b302\b/);
      }
    } finally {
      gateway.stop(true);
      origin.stop(true);
    }
  }
);

test.each([
  ["uncoded JSON alone", false, undefined, false],
  ["uncoded JSON and false forwarding headers", true, undefined, false],
  ["coded JSON alone", false, "UPSTREAM_QUOTA", false],
  ["coded JSON and false forwarding headers", true, "UPSTREAM_QUOTA", false],
  ["code-only JSON", false, "UPSTREAM_QUOTA", true],
  ["a going-run queue code", false, "GOING_RUN_QUEUE_FULL", false],
  ["a going-run queue code and false forwarding headers", true, "GOING_RUN_QUEUE_FULL", false],
  ["a document edit queue code", false, "EDIT_QUEUE_FULL", false],
  ["an overload code", false, "OVERLOADED", false],
  ["a broker token limit code", false, "BROKER_TOKEN_RATE_LIMITED", false],
] as const)(
  "a keyed default write stays uncertain after a gateway 429 with %s",
  async (_, marked, code, codeOnly) => {
    const path = "/api/v1/issues/EXAMPLE-1/comments";
    const requests: { key: string | null; body: string }[] = [];
    const stored: typeof requests = [];
    const originStatuses: number[] = [];
    const origin = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      async fetch(request) {
        if (new URL(request.url).pathname !== path) return new Response(null, { status: 404 });
        if (request.method === "GET") return Response.json(stored);
        if (request.method !== "POST") return new Response(null, { status: 405 });
        stored.push({ key: request.headers.get("Idempotency-Key"), body: await request.text() });
        return Response.json({ id: "comment-1" }, { status: 201 });
      },
    });
    const gateway = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      async fetch(request) {
        if (request.method !== "POST" || new URL(request.url).pathname !== path) {
          return new Response(null, { status: 404 });
        }
        const key = request.headers.get("Idempotency-Key");
        const body = await request.text();
        requests.push({ key, body });
        if (requests.length === 1) {
          const answer = await fetch(new URL(path, origin.url), {
            method: "POST",
            body,
            headers: { "Idempotency-Key": key ?? "" },
          });
          originStatuses.push(answer.status);
          await answer.text();
        }
        const headers: HeadersInit = marked
          ? { "Cipher-Proxy-Forwarded": "false", "Cipher-Proxy-Code": "GRANT_NOT_LIVE" }
          : {};
        return Response.json(codeOnly ? { code } : { code, error: "slow down" }, {
          status: 429,
          headers,
        });
      },
    });
    try {
      const client = new DispatchClient(
        gateway.url.origin,
        bearerCredential(fixtureSecret("post")),
        fetch,
        {
          writeRetry: { ...DISPATCH_WRITE_RETRY, pause: async () => {}, now: () => 0 },
        }
      );
      const error: unknown = await client
        .comment("EXAMPLE-1", { body: "A fixture comment." })
        .catch((caught: unknown) => caught);
      const sends = code === "BROKER_TOKEN_RATE_LIMITED" ? 1 : 5;
      expect(requests).toHaveLength(sends);
      const first = requests[0];
      if (!first?.key) throw new Error("first request was received without a key");
      expect(JSON.parse(first.body)).toEqual({ body: "A fixture comment." });
      expect(requests).toEqual(Array(sends).fill(first));
      expect(originStatuses).toEqual([201]);
      const read = await fetch(new URL(path, origin.url));
      expect(read.status).toBe(200);
      expect(await read.json()).toEqual([first]);
      expect(error).toBeInstanceOf(DispatchWriteUnsettledError);
      const unsettled = error as DispatchWriteUnsettledError;
      expect(unsettled.key).toBe(first.key);
      expect(unsettled.last).toMatchObject({ status: 429, code: code ?? "HTTP_429" });
      expect(unsettled.message).toMatch(/\bread the write back before you send it again\b/i);
      expect(writeOutcomeUnknown(error)).toBe(true);
    } finally {
      gateway.stop(true);
      origin.stop(true);
    }
  }
);

describe("an answer to the copy Bun sent again after its kept-alive connection closed", () => {
  const DELETE = "DELETE /api/v1/comments/comment-1 HTTP/1.1";
  const actor = { kind: "session", id: "session-1" } as const;

  async function afterResend(
    answer: string,
    send: (client: DispatchClient) => Promise<unknown> = (client) =>
      client.deleteComment("comment-1", actor)
  ): Promise<{
    readonly read: readonly string[];
    readonly error: unknown;
  }> {
    const server = keptAliveThen({ answer });
    try {
      expect(await (await fetch(server.url)).text()).toBe("ok");
      const client = new DispatchClient(server.origin, bearerCredential("secret"), pooledFetch, {
        retryNoRoute: false,
      });
      const error = await send(client).then(
        () => undefined,
        (caught: unknown) => caught
      );
      return { read: [...server.read], error };
    } finally {
      server.stop();
    }
  }

  const refusalAnswer = (status: string, code: string, error: string): string =>
    rawAnswer(status, { "Content-Type": "application/json" }, JSON.stringify({ code, error }));

  function expectUnsettledResend(error: unknown, code: string, status: number): void {
    expect(error).toBeInstanceOf(DispatchWriteUnsettledError);
    expect(error).toMatchObject({ attempts: 1, last: { code, status } });
    expect(writeOutcomeUnknown(error)).toBe(true);
    expect((error as Error).message).toMatch(/\bcheck\b.*\bbefore retrying\b/i);
  }

  test("a plain-text 429 to a delete leaves it unsettled, never that it did not reach Dispatch", async () => {
    const { read, error } = await afterResend(
      rawAnswer("429 Too Many Requests", { "Content-Type": "text/plain" }, "slow down")
    );
    expect(read).toEqual(["GET /write HTTP/1.1", DELETE, DELETE]);
    expect(writeOutcomeUnknown(error)).toBe(true);
    expect((error as Error).message).toContain("429");
    expect((error as Error).message).not.toContain("did not reach Dispatch");
  });

  test.each(["ARTIFACT_NOT_FOUND", "NOT_FOUND"])(
    "Dispatch's 404 %s to an artifact's removal may follow the first copy's removal, which leaves no row, so the removal may have taken effect",
    async (code) => {
      const removal = "DELETE /api/v1/artifacts/artifact-1 HTTP/1.1";
      const { read, error } = await afterResend(
        refusalAnswer("404 Not Found", code, "artifact not found"),
        (client) => client.deleteArtifact("artifact-1", actor)
      );
      expect(read).toEqual(["GET /write HTTP/1.1", removal, removal]);
      expect(error).toBeInstanceOf(DispatchWriteUnsettledError);
      expect(writeOutcomeUnknown(error)).toBe(true);
      expect((error as Error).message).toContain(`${code}: artifact not found`);
      expect((error as Error).message).toContain("may or may not have taken effect");
    }
  );

  test.each([
    [
      "comment",
      "DELETE /api/v1/comments/comment-1 HTTP/1.1",
      (client: DispatchClient) => client.deleteComment("comment-1", actor),
    ],
    [
      "message",
      "DELETE /api/v1/messages/message-1 HTTP/1.1",
      (client: DispatchClient) => client.deleteMessage("message-1", actor),
    ],
  ] as const)(
    "a 404 NOT_FOUND answering the resent %s delete leaves the earlier copy unsettled",
    async (kind, line, send) => {
      const { read, error } = await afterResend(
        refusalAnswer("404 Not Found", "NOT_FOUND", `${kind} not found`),
        send
      );
      expect(read).toEqual(["GET /write HTTP/1.1", line, line]);
      expectUnsettledResend(error, "NOT_FOUND", 404);
    }
  );

  test("Dispatch's 403 to a delete may follow an earlier copy's effect, so it leaves the delete unsettled", async () => {
    const { read, error } = await afterResend(
      rawAnswer(
        "403 Forbidden",
        { "Content-Type": "application/json" },
        JSON.stringify({ code: "NOT_AUTHOR", error: "only the author may delete this comment" })
      )
    );
    expect(read).toEqual(["GET /write HTTP/1.1", DELETE, DELETE]);
    expect(error).toBeInstanceOf(DispatchWriteUnsettledError);
    expect((error as DispatchWriteUnsettledError).last).toMatchObject({
      code: "NOT_AUTHOR",
      status: 403,
    });
    expect(writeOutcomeUnknown(error)).toBe(true);
  });

  test("a 400 ACTOR_KIND answering a resent delete leaves the earlier copy unsettled", async () => {
    const { read, error } = await afterResend(
      refusalAnswer("400 Bad Request", "ACTOR_KIND", "bearer callers require actor.kind session")
    );
    expect(read).toEqual(["GET /write HTTP/1.1", DELETE, DELETE]);
    expectUnsettledResend(error, "ACTOR_KIND", 400);
  });

  test.each([
    [
      "SOURCE_ACCESS",
      "409 Conflict",
      "PUT /api/v1/projects/CORE/architecture-sources/acme/infra HTTP/1.1",
      (client: DispatchClient) =>
        client.sendRoute(
          "PUT",
          "/api/v1/projects/CORE/architecture-sources/acme/infra",
          JSON.stringify({ branch: "main", actor })
        ),
    ],
    [
      "PROJECT_NOT_FOUND",
      "404 Not Found",
      "PUT /api/v1/projects/NOPE/default-repository HTTP/1.1",
      (client: DispatchClient) =>
        client.sendRoute(
          "PUT",
          "/api/v1/projects/NOPE/default-repository",
          JSON.stringify({ repo: "acme/infra", actor })
        ),
    ],
    [
      "ASK_THREAD",
      "409 Conflict",
      "PUT /api/v1/comments/comment-1/followers/session-1 HTTP/1.1",
      (client: DispatchClient) => client.followCommentThread("comment-1", "session-1", actor),
    ],
    [
      "NOT_AN_ISSUE_MESSAGE",
      "409 Conflict",
      "DELETE /api/v1/messages/message-1 HTTP/1.1",
      (client: DispatchClient) => client.deleteMessage("message-1", actor),
    ],
    [
      "ARTIFACT_NOT_UNTOUCHED",
      "409 Conflict",
      "DELETE /api/v1/artifacts/artifact-1 HTTP/1.1",
      (client: DispatchClient) => client.deleteArtifact("artifact-1", actor),
    ],
    [
      "COMMENT_NOT_FOUND",
      "404 Not Found",
      "DELETE /api/v2/comments/comment-1 HTTP/1.1",
      (client: DispatchClient) =>
        client.sendRoute("DELETE", "/api/v2/comments/comment-1", JSON.stringify({ actor })),
    ],
    [
      "MESSAGE_NOT_FOUND",
      "404 Not Found",
      "DELETE /api/v2/messages/message-1 HTTP/1.1",
      (client: DispatchClient) =>
        client.sendRoute("DELETE", "/api/v2/messages/message-1", JSON.stringify({ actor })),
    ],
  ] as const)(
    "a %s answer on the new socket leaves the earlier copy unsettled",
    async (code, status, line, send) => {
      const { read, error } = await afterResend(
        refusalAnswer(status, code, "refused for every copy"),
        send
      );
      expect(read).toEqual(["GET /write HTTP/1.1", line, line]);
      expectUnsettledResend(error, code, Number(status.slice(0, 3)));
    }
  );

  test("Dispatch's 409 with a code no list names leaves a delete unsettled", async () => {
    const { read, error } = await afterResend(
      refusalAnswer("409 Conflict", "POST_DELETED", "the comment is deleted")
    );
    expect(read).toEqual(["GET /write HTTP/1.1", DELETE, DELETE]);
    expect(error).toBeInstanceOf(DispatchWriteUnsettledError);
    expect((error as DispatchWriteUnsettledError).last).toMatchObject({
      code: "POST_DELETED",
      status: 409,
    });
    expect(writeOutcomeUnknown(error)).toBe(true);
  });

  test("a 200 page in Dispatch's place says the delete may have reached Dispatch, since an earlier copy may have", async () => {
    const { read, error } = await afterResend(
      rawAnswer("200 OK", { "Content-Type": "text/html" }, "<html>portal</html>")
    );
    expect(read).toEqual(["GET /write HTTP/1.1", DELETE, DELETE]);
    expect(error).toBeInstanceOf(DispatchGatewayError);
    expect(error).toMatchObject({ mayHaveReachedDispatch: true });
    expect(writeOutcomeUnknown(error)).toBe(true);
    expect((error as DispatchGatewayError).advice).toMatch(/\bcheck\b.*\bbefore retrying\b/i);
  });

  test.each(["NOT_FOUND", "NO_ROUTE"])(
    "a delete can take effect before its resend meets a server answering %s",
    async (code) => {
      const path = "/api/v1/comments/comment-1";
      const comments = new Set(["comment-1"]);
      let onNewReplica = true;
      const server = firstAnswerLost(() => {
        if (onNewReplica) {
          onNewReplica = false;
          comments.delete("comment-1");
          return rawAnswer("204 No Content", {}, "");
        }
        return refusalAnswer("404 Not Found", code, `no route for DELETE ${path}`);
      });
      try {
        expect(await (await fetch(server.origin)).text()).toBe("ok");
        const client = new DispatchClient(server.origin, bearerCredential("secret"), pooledFetch, {
          retryNoRoute: false,
        });
        const error = await client
          .deleteComment("comment-1", actor)
          .catch((caught: unknown) => caught);
        expect(wire(server.copies)).toEqual([
          [1, DELETE, "HTTP/1.1 204 No Content", false],
          [2, DELETE, "HTTP/1.1 404 Not Found", true],
        ]);
        expect(comments.has("comment-1")).toBe(false);
        expect(error).toBeInstanceOf(DispatchWriteUnsettledError);
        expect(isNoRoute((error as DispatchWriteUnsettledError).last)).toBe(true);
        expect(writeOutcomeUnknown(error)).toBe(true);
      } finally {
        server.stop();
      }
    }
  );

  test("an ask follow can take effect before its resend meets a server without the route", async () => {
    const path = "/api/v1/asks/ask-1/followers/session-1";
    const follow = `PUT ${path} HTTP/1.1`;
    const { read, error } = await afterResend(
      refusalAnswer("404 Not Found", "NOT_FOUND", `no route for PUT ${path}`),
      (client) => client.followAsk("ask-1", "session-1", actor)
    );
    expect(read).toEqual(["GET /write HTTP/1.1", follow, follow]);
    expect(error).toBeInstanceOf(DispatchWriteUnsettledError);
    expect(isNoRoute((error as DispatchWriteUnsettledError).last)).toBe(true);
    expect(writeOutcomeUnknown(error)).toBe(true);
  });

  test("a conditional edit can take effect before its resend names a removed block", async () => {
    const path = "/api/v2/comments/comment-1/body";
    const edit = `PUT ${path} HTTP/1.1`;
    const liveBlocks = new Set(["first", "second"]);
    const server = firstAnswerLost(() => {
      if (liveBlocks.delete("second")) {
        return rawAnswer("200 OK", { "Content-Type": "application/json", ETag: '"2"' }, "{}");
      }
      return refusalAnswer("400 Bad Request", "INVALID_COMMENT", "second is no longer live");
    });
    try {
      expect(await (await fetch(server.origin)).text()).toBe("ok");
      const credential = bearerCredential("secret");
      const client = new DispatchClient(
        server.origin,
        {
          ...credential,
          headers: async (...args) => ({
            ...(await credential.headers(...args)),
            "If-Match": '"1", "2"',
          }),
        },
        pooledFetch
      );
      const replacement = JSON.stringify({
        body: "One paragraph",
        blocks: [
          { id: "first", from: 0 },
          { id: "second", from: 4 },
        ],
      });
      const error = await client
        .sendRoute("PUT", path, replacement)
        .catch((caught: unknown) => caught);
      expect(wire(server.copies)).toEqual([
        [1, edit, "HTTP/1.1 200 OK", false],
        [2, edit, "HTTP/1.1 400 Bad Request", true],
      ]);
      expect(server.copies.map((copy) => [copy.headers["if-match"], copy.body])).toEqual([
        ['"1", "2"', replacement],
        ['"1", "2"', replacement],
      ]);
      expect([...liveBlocks]).toEqual(["first"]);
      expect(error).toBeInstanceOf(DispatchWriteUnsettledError);
      expect((error as DispatchWriteUnsettledError).last).toMatchObject({
        code: "INVALID_COMMENT",
      });
      expect(writeOutcomeUnknown(error)).toBe(true);
    } finally {
      server.stop();
    }
  });

  test("a 400 PRECONDITION_REQUIRED on the new socket leaves the earlier edit unsettled", async () => {
    const path = "/api/v2/comments/comment-1/body";
    const edit = `PUT ${path} HTTP/1.1`;
    const { read, error } = await afterResend(
      refusalAnswer("400 Bad Request", "PRECONDITION_REQUIRED", "Give the body ETag"),
      (client) => client.sendRoute("PUT", path, '{"body":"Replacement"}')
    );
    expect(read).toEqual(["GET /write HTTP/1.1", edit, edit]);
    expectUnsettledResend(error, "PRECONDITION_REQUIRED", 400);
  });

  test("a keyed write retries the downlevel route with its original key and leaves the outcome uncertain", async () => {
    const path = "/api/v2/comments/comment-1/deliveries/1/state";
    const take = `PUT ${path} HTTP/1.1`;
    const committed: string[] = [];
    const server = firstAnswerLost((request) => {
      if (committed.length === 0) {
        committed.push(request.headers["idempotency-key"] ?? "");
        return rawAnswer("200 OK", { "Content-Type": "application/json" }, "{}");
      }
      return refusalAnswer("404 Not Found", "NO_ROUTE", `no route for PUT ${path}`);
    });
    try {
      expect(await (await fetch(server.origin)).text()).toBe("ok");
      const waits: number[] = [];
      const client = new DispatchClient(server.origin, bearerCredential("secret"), pooledFetch, {
        sleep: async (ms) => {
          waits.push(ms);
        },
      });
      const error = await client
        .acceptCommentDelivery("comment-1", 1, { actor })
        .catch((caught: unknown) => caught);
      expect(committed).toHaveLength(1);
      expect(committed[0]).toMatch(/^[0-9a-f-]+$/i);
      expect(waits).toHaveLength(3);
      expect(
        server.copies.map((copy) => [copy.line, copy.headers["idempotency-key"], copy.delivered])
      ).toEqual([
        [take, committed[0], false],
        [take, committed[0], true],
        [take, committed[0], true],
        [take, committed[0], true],
        [take, committed[0], true],
      ]);
      expect(error).toBeInstanceOf(DispatchWriteUnsettledError);
      expect(error).toMatchObject({ attempts: 4, key: committed[0] });
      expect(writeOutcomeUnknown(error)).toBe(true);
    } finally {
      server.stop();
    }
  });

  test("an ordinary 407 with a forwarding header leaves a resent keyed PUT unsettled", async () => {
    const server = keptAliveThen({
      answer: rawAnswer(
        "407 Proxy Authentication Required",
        {
          "Content-Type": "text/plain",
          "Cipher-Proxy-Forwarded": "false",
          "Cipher-Proxy-Code": "GRANT_NOT_LIVE",
        },
        "the grant is not live"
      ),
    });
    try {
      expect(await (await fetch(server.url)).text()).toBe("ok");
      const client = new DispatchClient(server.origin, bearerCredential("secret"), pooledFetch);
      const error = await client.acceptCommentDelivery("comment-1", 1, { actor }).then(
        () => undefined,
        (caught: unknown) => caught
      );
      const put = "PUT /api/v2/comments/comment-1/deliveries/1/state HTTP/1.1";
      expect(server.read).toEqual(["GET /write HTTP/1.1", put, put]);
      expect(error).toBeInstanceOf(DispatchWriteUnsettledError);
      expect(writeOutcomeUnknown(error)).toBe(true);
      expect(error).toMatchObject({ last: { status: 407, code: "HTTP_407" } });
      expect((error as Error).message).not.toMatch(/GRANT_NOT_LIVE|sent nothing on/);
    } finally {
      server.stop();
    }
  });

  test("an unfollow whose first copy took effect is unsettled when Dispatch refuses the copy Bun sent again 401 BROKER_TOKEN_PROOF_INVALID, since both copies carry one single-use DPoP proof", async () => {
    const directory = makeDirectory();
    const { privateKey, publicKey } = generateKeyPairSync("ec", { namedCurve: "P-256" });
    writeFileSync(
      join(directory, "key.pem"),
      privateKey.export({ type: "pkcs8", format: "pem" }).toString()
    );
    const accessToken = fixtureSecret("brk");
    writeFileSync(
      join(directory, "token"),
      JSON.stringify({
        access_token: accessToken,
        token_type: "DPoP",
        expires_at: new Date(Date.now() + 3_600_000).toISOString(),
        session: "session-1",
      })
    );
    const bound = publicKey.export({ format: "jwk" });
    const followers = new Set(["session-1"]);
    const spent = new Set<string>();
    const checks: string[] = [];
    const server = firstAnswerLost((request) => {
      const proof = provenProof(request, server.origin, accessToken, bound);
      if (proof === undefined || spent.has(proof)) {
        checks.push(proof === undefined ? "unproven" : "spent");
        return refusalAnswer(
          "401 Unauthorized",
          "BROKER_TOKEN_PROOF_INVALID",
          "the DPoP proof did not verify"
        );
      }
      spent.add(proof);
      checks.push("proven");
      followers.delete("session-1");
      return rawAnswer("204 No Content", {}, "");
    });
    try {
      expect(await (await fetch(`${server.origin}/warm`)).text()).toBe("ok");
      const client = new DispatchClient(
        server.origin,
        brokerCredential(
          {
            AGENT_SECRETS_MACHINE_IDENTITY: "token-file",
            AGENT_SECRETS_KEY_DIR: directory,
            AGENT_SECRETS_SESSION: "session-1",
            CIPHER_TOKEN_FILE: join(directory, "token"),
          },
          "session-1"
        ),
        pooledFetch
      );
      const error = await client.unfollowAsk("ask-1", "session-1", actor).then(
        () => undefined,
        (caught: unknown) => caught
      );
      const unfollow = "DELETE /api/v1/asks/ask-1/followers/session-1 HTTP/1.1";
      expect(wire(server.copies)).toEqual([
        [1, unfollow, "HTTP/1.1 204 No Content", false],
        [2, unfollow, "HTTP/1.1 401 Unauthorized", true],
      ]);
      expect(server.copies[1]?.headers.dpop).toBe(server.copies[0]?.headers.dpop);
      expect(checks).toEqual(["proven", "spent"]);
      expect([...followers]).toEqual([]);
      expect(error).toBeInstanceOf(DispatchWriteUnsettledError);
      expect((error as DispatchWriteUnsettledError).last).toMatchObject({
        code: "BROKER_TOKEN_PROOF_INVALID",
        status: 401,
      });
      expect(writeOutcomeUnknown(error)).toBe(true);
    } finally {
      server.stop();
    }
  });

  test("a token's revoke of itself whose first copy took effect is unsettled when Dispatch refuses the copy Bun sent again 401 TOKEN_REVOKED", async () => {
    const id = "3f0c6d1e-8a4b-4c2d-9e7f-1a2b3c4d5e6f";
    const presented = fixtureSecret("dsp");
    const held = { id, revoked: false };
    const checks: string[] = [];
    const server = firstAnswerLost((request) => {
      if (request.headers.authorization !== `Bearer ${presented}`) {
        checks.push("unknown");
        return refusalAnswer("401 Unauthorized", "NO_IDENTITY", "unauthorized");
      }
      if (held.revoked) {
        checks.push("revoked");
        return refusalAnswer("401 Unauthorized", "TOKEN_REVOKED", "agent token has been revoked");
      }
      checks.push("live");
      if (request.line !== `DELETE /api/v1/me/agent-tokens/${held.id} HTTP/1.1`) {
        return refusalAnswer("404 Not Found", "NOT_FOUND", "not found");
      }
      held.revoked = true;
      return rawAnswer("204 No Content", {}, "");
    });
    try {
      expect(await (await fetch(`${server.origin}/warm`)).text()).toBe("ok");
      const client = new DispatchClient(server.origin, bearerCredential(presented), pooledFetch);
      const error = await client.sendRoute("DELETE", `/api/v1/me/agent-tokens/${id}`).then(
        () => undefined,
        (caught: unknown) => caught
      );
      const revoke = `DELETE /api/v1/me/agent-tokens/${id} HTTP/1.1`;
      expect(wire(server.copies)).toEqual([
        [1, revoke, "HTTP/1.1 204 No Content", false],
        [2, revoke, "HTTP/1.1 401 Unauthorized", true],
      ]);
      expect(checks).toEqual(["live", "revoked"]);
      expect(held.revoked).toBe(true);
      expect(error).toBeInstanceOf(DispatchWriteUnsettledError);
      expect((error as DispatchWriteUnsettledError).last).toMatchObject({
        code: "TOKEN_REVOKED",
        status: 401,
      });
      expect(writeOutcomeUnknown(error)).toBe(true);
    } finally {
      server.stop();
    }
  });

  test.each([
    ["public", "403 Forbidden", "PROJECT_OWNER_REQUIRED", "not the owner"],
    ["private", "404 Not Found", "PROJECT_NOT_FOUND", "unseen"],
  ] as const)(
    "an ownership move of a %s project whose first copy took effect is unsettled when Dispatch refuses the copy Bun sent again %s %s",
    async (visibility, status, code, check) => {
      const presented = fixtureSecret("dsp");
      const project = { owner: "alice@example.com", visibility };
      const checks: string[] = [];
      const server = firstAnswerLost((request) => {
        const caller =
          request.headers.authorization === `Bearer ${presented}` ? "alice@example.com" : "";
        if (project.owner !== caller && project.visibility !== "public") {
          checks.push("unseen");
          return refusalAnswer("404 Not Found", "PROJECT_NOT_FOUND", "project not found");
        }
        if (project.owner !== caller) {
          checks.push("not the owner");
          return refusalAnswer(
            "403 Forbidden",
            "PROJECT_OWNER_REQUIRED",
            "only the project's owner or an administrator of this Dispatch changes who may see it"
          );
        }
        checks.push("the owner");
        const moved: unknown = JSON.parse(request.body);
        if (
          typeof moved !== "object" ||
          moved === null ||
          !("owner" in moved) ||
          typeof moved.owner !== "string"
        ) {
          return refusalAnswer(
            "400 Bad Request",
            "PROJECT_ACCESS_INPUT",
            "name the owner, the visibility, or both"
          );
        }
        project.owner = moved.owner;
        return rawAnswer("200 OK", { "Content-Type": "application/json" }, JSON.stringify(project));
      });
      try {
        expect(await (await fetch(`${server.origin}/warm`)).text()).toBe("ok");
        const client = new DispatchClient(server.origin, bearerCredential(presented), pooledFetch);
        const error = await client
          .sendRoute(
            "PUT",
            "/api/v2/projects/CORE/access",
            JSON.stringify({ owner: "bob@example.com" })
          )
          .then(
            () => undefined,
            (caught: unknown) => caught
          );
        const move = "PUT /api/v2/projects/CORE/access HTTP/1.1";
        expect(wire(server.copies)).toEqual([
          [1, move, "HTTP/1.1 200 OK", false],
          [2, move, `HTTP/1.1 ${status}`, true],
        ]);
        expect(checks).toEqual(["the owner", check]);
        expect(project.owner).toBe("bob@example.com");
        expect(error).toBeInstanceOf(DispatchWriteUnsettledError);
        expect((error as DispatchWriteUnsettledError).last).toMatchObject({
          code,
          status: Number(status.slice(0, 3)),
        });
        expect(writeOutcomeUnknown(error)).toBe(true);
      } finally {
        server.stop();
      }
    }
  );
});

const makeDirectory = temporaryDirectories("resent-write-answers");

function wire(copies: readonly Copy[]): readonly (string | number | boolean)[][] {
  return copies.map(({ socket, line, answered, delivered }) => [socket, line, answered, delivered]);
}

interface HeardRequest {
  readonly line: string;
  readonly headers: Readonly<Record<string, string>>;
  readonly body: string;
}

interface Copy extends HeardRequest {
  readonly socket: number;
  readonly answered: string;
  readonly delivered: boolean;
}

function wholeRequest(bytes: Buffer): HeardRequest | undefined {
  const end = bytes.indexOf("\r\n\r\n");
  if (end < 0) return undefined;
  const [line = "", ...fields] = bytes.subarray(0, end).toString("latin1").split("\r\n");
  const headers: Record<string, string> = {};
  for (const field of fields) {
    const colon = field.indexOf(":");
    headers[field.slice(0, colon).trim().toLowerCase()] = field.slice(colon + 1).trim();
  }
  const length = Number(headers["content-length"] ?? "0");
  if (bytes.length < end + 4 + length) return undefined;
  return { line, headers, body: bytes.subarray(end + 4, end + 4 + length).toString("utf8") };
}

function firstAnswerLost(serve: (request: HeardRequest) => string): {
  readonly origin: string;
  readonly copies: Copy[];
  stop(): void;
} {
  const restore = captureEnvironment(["no_proxy", "NO_PROXY"]);
  process.env.no_proxy = "*";
  const copies: Copy[] = [];
  let opened = 0;
  let warmed = false;
  const listener = Bun.listen<{ readonly socket: number; pending: Buffer }>({
    hostname: "127.0.0.1",
    port: 0,
    socket: {
      open(socket) {
        opened += 1;
        socket.data = { socket: opened, pending: Buffer.alloc(0) };
      },
      data(socket, chunk) {
        socket.data.pending = Buffer.concat([socket.data.pending, chunk]);
        const request = wholeRequest(socket.data.pending);
        if (request === undefined) return;
        socket.data.pending = Buffer.alloc(0);
        if (!warmed) {
          warmed = true;
          socket.write("HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\nok");
          return;
        }
        const answer = serve(request);
        const delivered = socket.data.socket !== 1 || copies.length > 0;
        copies.push({
          ...request,
          socket: socket.data.socket,
          answered: answer.split("\r\n")[0] ?? "",
          delivered,
        });
        if (delivered) socket.write(answer);
        else socket.end();
      },
    },
  });
  return {
    origin: `http://127.0.0.1:${listener.port}`,
    copies,
    stop: () => {
      listener.stop(true);
      restore();
    },
  };
}

function provenProof(
  request: HeardRequest,
  origin: string,
  accessToken: string,
  bound: JsonWebKey
): string | undefined {
  if (request.headers.authorization !== `DPoP ${accessToken}`) return undefined;
  const [head = "", body = "", signature = ""] = (request.headers.dpop ?? "").split(".");
  const header = JSON.parse(Buffer.from(head, "base64url").toString("utf8")) as {
    readonly jwk: JsonWebKey;
  };
  const claims = JSON.parse(Buffer.from(body, "base64url").toString("utf8")) as Readonly<
    Record<string, string>
  >;
  const [method, target] = request.line.split(" ");
  const signed = verify(
    "sha256",
    Buffer.from(`${head}.${body}`),
    { key: createPublicKey({ key: header.jwk, format: "jwk" }), dsaEncoding: "ieee-p1363" },
    Buffer.from(signature, "base64url")
  );
  const proven =
    signed &&
    header.jwk.x === bound.x &&
    header.jwk.y === bound.y &&
    claims.htm === method &&
    claims.htu === `${origin}${target}` &&
    claims.ath === createHash("sha256").update(accessToken).digest("base64url");
  return proven ? `${claims.jti} ${claims.htu}` : undefined;
}

function rawAnswer(
  status: string,
  headers: Readonly<Record<string, string>>,
  body: string
): string {
  const lines = Object.entries({ ...headers, "Content-Length": String(Buffer.byteLength(body)) });
  return `HTTP/1.1 ${status}\r\n${lines.map(([name, value]) => `${name}: ${value}\r\n`).join("")}\r\n${body}`;
}

function keptAliveThen(newConnection: "refused" | { readonly answer: string }): {
  readonly origin: string;
  readonly url: string;
  readonly read: string[];
  close(): void;
  stop(): void;
} {
  const restore = captureEnvironment(["no_proxy", "NO_PROXY"]);
  process.env.no_proxy = "*";
  const read: string[] = [];
  const listener = Bun.listen<{ readonly first: boolean }>({
    hostname: "127.0.0.1",
    port: 0,
    socket: {
      open(socket) {
        socket.data = { first: read.length === 0 };
      },
      data(socket, chunk) {
        const line = requestLine(chunk);
        if (line === undefined) return;
        read.push(line);
        if (read.length === 1) {
          socket.write("HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\nok");
          return;
        }
        if (socket.data.first) {
          if (newConnection === "refused") listener.stop();
          socket.end();
          return;
        }
        if (newConnection !== "refused") socket.write(newConnection.answer);
      },
    },
  });
  const origin = `http://127.0.0.1:${listener.port}`;
  return {
    origin,
    url: `${origin}/write`,
    read,
    close: () => listener.stop(true),
    stop: () => {
      listener.stop(true);
      restore();
    },
  };
}

test("a read its caller stopped with a coded reason is not told Dispatch is unreachable", async () => {
  const stop = new AbortController();
  const reason = Object.assign(new Error("the session is ending"), { code: "SESSION_ENDING" });
  const fetchImpl = (async (_input: unknown, init?: RequestInit) => {
    stop.abort(reason);
    throw init?.signal?.reason;
  }) as unknown as typeof fetch;
  const client = new DispatchClient("http://dispatch.test", bearerCredential("secret"), fetchImpl, {
    signal: stop.signal,
  });
  const error = await client.getIssue("DSP-1").catch((caught: unknown) => caught);
  expect(error).not.toBeInstanceOf(DispatchUnreachableError);
  expect(String((error as Error).message)).not.toContain("unreachable");
});
