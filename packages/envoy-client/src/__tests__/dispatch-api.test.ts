import { describe, expect, test } from "bun:test";
import { createHash } from "node:crypto";
import { chmodSync, existsSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { join, resolve } from "node:path";
import { SUBJECT_TOKEN_TYPE_GITHUB } from "@legion/cipher-client/wire";
import {
  IDEMPOTENCY_ANSWER_NOT_KEPT,
  IDEMPOTENCY_KEY_COMMITTED,
  IDEMPOTENCY_KEY_HEADER,
  IDEMPOTENCY_KEY_IN_FLIGHT,
  IDEMPOTENCY_REPLAYED_HEADER,
} from "@legion/contracts";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { runDispatchCli } from "../dispatch-cli";
import { type ResultEntry, readResultsSince } from "../dispatch-session-state";
import { brokerStandIns } from "./broker-stand-ins";

const { servers, tempDir, stubBroker, podEnvironment } = brokerStandIns("dispatch-api");

const SESSION = "ses-1";

const NO_IDENTITY = { code: "NO_IDENTITY", error: "unauthorized" };
const NO_ROUTE = {
  code: "NOT_FOUND",
  error: "no route for GET /api/v1/no-such-route",
  hint: "GET /api/v1 lists every route",
};
const MOVE_OF_SESSION = `/api/internal/session-moves/${SESSION}`;
const RESERVATIONS = [
  ["POST", "/api/v2/session-moves"],
  ["PUT", MOVE_OF_SESSION],
] as const;
const NO_MOVE_ROUTE = {
  title: "Not Found",
  status: 404,
  code: "NO_ROUTE",
  error: `no route for PUT ${MOVE_OF_SESSION}`,
  hint: "GET /api/internal/openapi describes every call",
};
const WHOAMI = {
  session: SESSION,
  owner: null,
  service: "system:serviceaccount:legion:legion-worker",
  project: "ACME",
};
const PROXY_PAGE = "<html><body><h1>502 Bad Gateway</h1></body></html>";
const FOREIGN_JSON = { code: "UPSTREAM_DOWN", message: "the upstream is down" };
const MARKDOWN = "# Plan\n\nShip the client first.";
const DOCUMENT = { number: 3, markdown: MARKDOWN };
const PNG = Uint8Array.of(0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a, 0xff, 0xfe);
const DATA_JSON = new TextEncoder().encode('{"id":12345678901234567890,"ratio":1.10,"name":"x"}');
const STRING_JSON = new TextEncoder().encode('"just a JSON string"');
const LIST_JSON = new TextEncoder().encode("[1, 2,   3]");
const BINARY = Uint8Array.from({ length: 30_000 }, (_, index) => 0x80 + (index % 0x80));
const JSON_FILE_TYPE = "application/json;charset=utf-8";
const DOCUMENT_VERSION = "/api/v1/artifacts/01234567-0000-4000-8000-000000000002/versions/3";
const PICTURE_VERSION = "/api/v1/artifacts/01234567-0000-4000-8000-000000000003/versions/1";
const DATA_VERSION = "/api/v1/artifacts/01234567-0000-4000-8000-000000000004/versions/1";
const STRING_VERSION = "/api/v1/artifacts/01234567-0000-4000-8000-000000000005/versions/1";
const LIST_VERSION = "/api/v1/artifacts/01234567-0000-4000-8000-000000000006/versions/2";
const BINARY_VERSION = "/api/v1/artifacts/01234567-0000-4000-8000-000000000007/versions/1";
const ACCEPTED = "accepted";
const CUT_JSON = '{"issues": [{"key": "ACME-1"';

interface Sent {
  readonly method: string;
  readonly url: URL;
  readonly headers: Headers;
  readonly body: string;
}

function stubDispatch(
  redirectTo = "http://127.0.0.1:9",
  reservationStatus?: number,
  reservationRefusal?: object
): { url: string; sent: Sent[] } {
  const sent: Sent[] = [];
  const server = Bun.serve({
    port: 0,
    hostname: "127.0.0.1",
    fetch: async (request) => {
      const url = new URL(request.url);
      sent.push({
        method: request.method,
        url,
        headers: new Headers(request.headers),
        body: await request.text(),
      });
      switch (url.pathname) {
        case "/api/v1":
          return Response.json({ routes: ["GET /api/v1/whoami"] });
        case "/api/v1/whoami":
          return Response.json(WHOAMI);
        case "/api/v2/me":
          return Response.json(WHOAMI);
        case "/api/v2/no-such-issue":
          return Response.json(
            { title: "Not Found", status: 404, code: "ISSUE_NOT_FOUND", error: "issue not found" },
            { status: 404, headers: { "Content-Type": "application/problem+json" } }
          );
        case "/api/v1/signed-out":
          return Response.json(NO_IDENTITY, { status: 401 });
        case "/api/v1/no-such-route":
          return Response.json(NO_ROUTE, { status: 404 });
        case "/api/v1/proxied":
          return new Response(PROXY_PAGE, {
            status: 502,
            headers: { "Content-Type": "text/html" },
          });
        case "/api/v2/session-moves":
        case MOVE_OF_SESSION: {
          const body = sent.at(-1)?.body;
          if (reservationStatus !== undefined) {
            return Response.json(
              reservationRefusal ?? {
                ...JSON.parse(body ?? "{}"),
                error: body,
                code: "OVERLOADED",
              },
              { status: reservationStatus }
            );
          }
          return Response.json({ session_id: "example", sandbox_uid: "example" }, { status: 201 });
        }
        // one code word, two statuses: the case a reader cannot settle from the word
        case "/api/v1/outside-its-schema":
          return Response.json(
            { code: "DOC_SCHEMA", error: "the stored tree is outside its schema" },
            { status: 409 }
          );
        case "/api/v1/schema-failed":
          return Response.json(
            { code: "DOC_SCHEMA", error: "the stored tree is outside its schema" },
            { status: 500 }
          );
        case "/api/v1/foreign":
          return Response.json(FOREIGN_JSON, { status: 503 });
        case "/api/v1/nothing":
          return new Response(null, { status: 204 });
        case "/api/v1/moved":
          return new Response(null, {
            status: 307,
            headers: { Location: `${redirectTo}/api/v1/whoami` },
          });
        case DOCUMENT_VERSION:
          return url.searchParams.get("download") === "true"
            ? fileVersion(new TextEncoder().encode(MARKDOWN), "text/markdown; charset=utf-8")
            : Response.json(DOCUMENT);
        case PICTURE_VERSION:
          return fileVersion(PNG, "image/png");
        case DATA_VERSION:
          return fileVersion(DATA_JSON, JSON_FILE_TYPE);
        case STRING_VERSION:
          return fileVersion(STRING_JSON, JSON_FILE_TYPE);
        case LIST_VERSION:
          return fileVersion(LIST_JSON, JSON_FILE_TYPE);
        case BINARY_VERSION:
          return fileVersion(BINARY, "application/octet-stream");
        case "/api/v1/cut":
          return new Response(CUT_JSON, { headers: { "Content-Type": "application/json" } });
        case "/api/v1/duplicate-top":
          return new Response('{"kind":"user","kind":"agent"}', {
            headers: { "Content-Type": "application/json" },
          });
        case "/api/v1/duplicate-nested":
          return new Response('{"actors":[{"kind":"user","k\\u0069nd":"agent"}]}', {
            headers: { "Content-Type": "application/json" },
          });
        case "/api/v1/duplicate-long":
          return new Response(`{"label":"${"x".repeat(8 * 1024 * 1024)}","kind":1,"kind":2}`, {
            headers: { "Content-Type": "application/json" },
          });
        case "/api/v1/duplicate-control":
          return new Response('{"kind":"agent"}', {
            headers: { "Content-Type": "application/json" },
          });
        case "/api/v1/duplicate-scopes":
          return new Response('{"kind":"agent","actors":[{"kind":"user"},{"kind":"agent"}]}', {
            headers: { "Content-Type": "application/json" },
          });
        case "/api/v1/duplicate-proof": {
          const key = JSON.stringify(request.headers.get("DPoP"));
          return new Response(`{${key}:1,${key}:2}`, {
            status: 400,
            headers: { "Content-Type": "application/json" },
          });
        }
        case "/api/v1/duplicate-write":
          return new Response('{"kind":"user","kind":"agent"}', {
            status: Number(url.searchParams.get("status")),
            headers: { "Content-Type": "application/json" },
          });
        case "/api/v1/duplicate-escaped-proof": {
          const proof = JSON.stringify(request.headers.get("DPoP")).replace("e", "\\u0065");
          return new Response(`{"proof":${proof},"kind":"user","kind":"agent"}`, {
            headers: { "Content-Type": "application/json" },
          });
        }
        case "/api/v1/empty":
          return new Response("", { headers: { "Content-Type": "application/json" } });
        case "/api/v1/accepted":
          return new Response(ACCEPTED, { headers: { "Content-Type": "text/plain" } });
        case "/api/v1/echo-token": {
          const token = request.headers.get("Authorization")?.split(" ")[1];
          return new Response(`echoed request token: ${token}`, {
            headers: { "Content-Type": "text/plain" },
          });
        }
        case "/api/v1/echo-proof":
          return new Response(`you sent DPoP: ${request.headers.get("DPoP")}`, {
            headers: { "Content-Type": "text/plain" },
          });
        default:
          return Response.json({ method: request.method, path: url.pathname });
      }
    },
  });
  servers.push(server);
  return { url: `http://127.0.0.1:${server.port}`, sent };
}

function fileVersion(bytes: Uint8Array<ArrayBuffer>, type: string): Response {
  return new Response(bytes, {
    headers: {
      "Content-Type": type,
      "Cache-Control": "private, max-age=31536000, immutable",
      "Content-Disposition": `attachment; filename="file"; filename*=UTF-8''file`,
      "X-Content-Type-Options": "nosniff",
    },
  });
}

interface Ran {
  readonly code: number;
  readonly stdout: string;
  readonly bytes: Uint8Array;
  readonly stderr: string;
  readonly stdinReads: number;
}

async function dispatch(
  argv: readonly string[],
  env: Record<string, string | undefined>,
  stdin = "",
  cwd = tempDir()
): Promise<Ran> {
  const written: Uint8Array[] = [];
  let stderr = "";
  let stdinReads = 0;
  const code = await runDispatchCli(argv, env, {
    stdout: (text) => {
      written.push(new TextEncoder().encode(text));
    },
    stdoutBytes: (bytes) => {
      written.push(bytes.slice());
    },
    stderr: (text) => {
      stderr += text;
    },
    readText: (path) => {
      if (path !== "-") return readFileSync(resolve(cwd, path), "utf8");
      stdinReads += 1;
      return stdin;
    },
    cwd,
  });
  const bytes = new Uint8Array(Buffer.concat(written));
  return { code, stdout: new TextDecoder().decode(bytes), bytes, stderr, stdinReads };
}

function claimsOf(jwt: string | null): Record<string, unknown> {
  return JSON.parse(Buffer.from((jwt ?? "").split(".")[1] ?? "", "base64url").toString("utf8"));
}

function sessionEnvironment(
  brokerUrl: string,
  dispatchUrl: string,
  stateDir: string
): Record<string, string | undefined> {
  return {
    ...podEnvironment(brokerUrl, dispatchUrl),
    DISPATCH_HOST: "omp",
    DISPATCH_SESSION_ID: SESSION,
    DISPATCH_STATE_DIR: stateDir,
  };
}

function jobEnvironment(
  brokerUrl: string,
  dispatchUrl: string,
  stateDir: string
): Record<string, string | undefined> {
  return { ...podEnvironment(brokerUrl, dispatchUrl), DISPATCH_STATE_DIR: stateDir };
}

const CLAUDE_SESSION = "claude-ses";

function claudeEnvironment(
  brokerUrl: string,
  dispatchUrl: string,
  stateDir: string
): Record<string, string | undefined> {
  return {
    ...jobEnvironment(brokerUrl, dispatchUrl, stateDir),
    DISPATCH_HOST: "claude",
    CLAUDE_CODE_SESSION_ID: CLAUDE_SESSION,
  };
}

function ledgerOf(stateDir: string, id: string): ResultEntry[] {
  return readResultsSince(join(stateDir, "sessions", id), 0, (problem) => {
    throw new Error(problem);
  }).entries;
}

function bodyFile(text: string): string {
  const file = join(tempDir(), "body.json");
  writeFileSync(file, text);
  return file;
}

const COMMENT = JSON.stringify({ body: "Looks good." });

const BODY_WITHOUT_METHOD =
  "body goes only with method: a call that names no method is a GET, which sends no body.";

const REWRITTEN = ['"', "<", ">", "^", "`", "{", "}"];

const QUERY_WRITTEN: Readonly<Partial<Record<string, string>>> = {
  '"': "%22",
  "<": "%3C",
  ">": "%3E",
};

describe("a request", () => {
  test.each([
    ["/api/v2/events/42?assignee=me&kind=ask", { id: 42, type: "ask.answered" }],
    [
      "/api/v2/asks/843b4aec-2804-42a5-9459-c60603000003/my-answers?limit=2",
      { answers: [{ event_id: 42, answer: "fixture answer" }] },
    ],
  ])(
    "a guarded GET checks the selected owner's identity before reading %s",
    async (path, payload) => {
      const requests: string[] = [];
      const server = Bun.serve({
        port: 0,
        hostname: "127.0.0.1",
        fetch(request) {
          const url = new URL(request.url);
          requests.push(`${request.method} ${url.pathname}${url.search}`);
          if (url.pathname === "/auth/whoami") {
            return Response.json({
              kind: "user",
              login: "owner@example.com",
              event_head: "42",
            });
          }
          return Response.json(payload);
        },
      });
      servers.push(server);
      const broker = stubBroker(300);
      const env = sessionEnvironment(broker.url, server.url.origin, tempDir());
      const mismatch = await dispatch(
        ["api", "--expect-owner", "different@example.com", "--path", path],
        env
      );
      expect(mismatch.code).toBe(1);
      expect(mismatch.stdout).toContain("Dispatch owner identity mismatch");
      expect(requests.splice(0)).toEqual(["GET /auth/whoami"]);

      const match = await dispatch(
        ["api", "--expect-owner", "owner@example.com", "--path", path],
        env
      );
      expect(match.code, match.stderr).toBe(0);
      expect(JSON.parse(match.stdout)).toEqual(payload);
      expect(requests).toEqual(["GET /auth/whoami", `GET ${path}`]);
      requests.length = 0;

      const head = await dispatch(
        ["api", "--expect-owner", "owner@example.com", "--path", "/auth/whoami"],
        env
      );
      expect(head.code, head.stderr).toBe(0);
      expect(JSON.parse(head.stdout)).toMatchObject({ event_head: "42" });
      expect(requests).toEqual(["GET /auth/whoami"]);

      requests.length = 0;
      const write = await dispatch(["api", "--method", "POST", "--path", path], env);
      expect(write.code).toBe(2);
      expect(write.stdout).toContain("requires a GET");
      expect(requests).toEqual([]);
    }
  );

  test("--path /api/v1/whoami trades a token, sends one GET with a new DPoP proof, prints the answer and exits 0", async () => {
    const broker = stubBroker(300);
    const server = stubDispatch();
    const ran = await dispatch(
      ["api", "--path", "/api/v1/whoami"],
      sessionEnvironment(broker.url, server.url, tempDir())
    );
    expect(ran.code, ran.stdout).toBe(0);
    expect(JSON.parse(ran.stdout)).toEqual(WHOAMI);
    expect(ran.stderr).toBe("");
    expect(broker.trades).toHaveLength(1);
    const [trade] = broker.trades;
    expect(trade?.form.get("session")).toBe(SESSION);
    expect(server.sent).toHaveLength(1);
    const [sent] = server.sent;
    expect(sent?.method).toBe("GET");
    expect(sent?.headers.get("Authorization")).toBe(`DPoP ${trade?.token}`);
    const proof = claimsOf(sent?.headers.get("DPoP") ?? null);
    expect(proof["htm"]).toBe("GET");
    expect(proof["htu"]).toBe(`${server.url}/api/v1/whoami`);
    expect(proof["ath"]).toBe(
      createHash("sha256")
        .update(trade?.token ?? "")
        .digest("base64url")
    );
    expect(proof["jti"]).toEqual(expect.any(String));
    expect(proof["jti"]).not.toBe(trade?.proof["jti"]);
    expect(sent?.headers.get(IDEMPOTENCY_KEY_HEADER)).toBeNull();
  });

  test.each(["top", "nested", "long"])("refuses duplicate JSON keys (%s)", async (scope) => {
    const broker = stubBroker(300);
    const server = stubDispatch();
    const ran = await dispatch(
      ["api", "--path", `/api/v1/duplicate-${scope}`],
      sessionEnvironment(broker.url, server.url, tempDir())
    );

    expect(ran.code, ran.stdout.slice(-160)).toBe(1);
    expect(ran.stdout).toContain('duplicate JSON key "kind"');
  });

  test("keeps the presented proof out of a duplicate JSON key error", async () => {
    const broker = stubBroker(300);
    const server = stubDispatch();
    const ran = await dispatch(
      ["api", "--path", "/api/v1/duplicate-proof"],
      sessionEnvironment(broker.url, server.url, tempDir())
    );
    const proof = server.sent[0]?.headers.get("DPoP") ?? "";

    expect(proof.length > 0).toBe(true);
    expect(ran.code).toBe(1);
    expect(ran.stdout.includes(proof)).toBe(false);
    expect(ran.stdout).toContain("duplicate JSON key");
  });

  test.each([200, 500, 503])(
    "warns that a write may have taken effect after HTTP %i with a duplicate JSON key",
    async (status) => {
      const broker = stubBroker(300);
      const server = stubDispatch();
      const ran = await dispatch(
        ["api", "--method", "POST", "--path", `/api/v1/duplicate-write?status=${status}`],
        sessionEnvironment(broker.url, server.url, tempDir())
      );

      expect(ran.code, ran.stdout).toBe(1);
      expect(ran.stdout).toContain('duplicate JSON key "kind"');
      expect(ran.stdout).toContain("it may or may not have taken effect");
      expect(server.sent).toHaveLength(1);
    }
  );

  test("reports an escaped credential before a duplicate JSON key in the same response", async () => {
    const broker = stubBroker(300);
    const server = stubDispatch();
    const ran = await dispatch(
      ["api", "--path", "/api/v1/duplicate-escaped-proof"],
      sessionEnvironment(broker.url, server.url, tempDir())
    );
    const proof = server.sent[0]?.headers.get("DPoP") ?? "";

    expect(proof.startsWith("e")).toBe(true);
    expect(ran.code).toBe(1);
    expect(ran.stdout.includes(proof)).toBe(false);
    expect(ran.stdout).toStartWith("CREDENTIAL_ECHOED:");
  });

  test.each([
    ["control", { kind: "agent" }],
    ["scopes", { kind: "agent", actors: [{ kind: "user" }, { kind: "agent" }] }],
  ] as const)(
    "accepts the duplicate JSON key %s with one key per object",
    async (scenario, expected) => {
      const broker = stubBroker(300);
      const server = stubDispatch();
      const ran = await dispatch(
        ["api", "--path", `/api/v1/duplicate-${scenario}`],
        sessionEnvironment(broker.url, server.url, tempDir())
      );

      expect(ran.code, ran.stdout).toBe(0);
      expect(JSON.parse(ran.stdout)).toEqual(expected);
    }
  );

  test.each(
    RESERVATIONS.flatMap(([method, path]) =>
      [400, 404, 429, 201].map((status) => [method, path, status] as const)
    )
  )("the answer of %s %s with status %d cannot disclose its body", async (method, path, status) => {
    const broker = stubBroker(300);
    const server = stubDispatch(undefined, status);
    const env = sessionEnvironment(broker.url, server.url, tempDir());
    const canary = "unprinted_reservation_proof_canary_12345678";
    const body = JSON.stringify({ sandbox_uid: "example", registration_proof: canary });
    const ran = await dispatch(
      ["api", "--method", method, "--path", path, "--body-file", "-"],
      env,
      body
    );
    expect(ran.code).toBe(status === 201 ? 0 : 1);
    expect(server.sent.map((sent) => sent.body)).toEqual([body]);
    const output = ran.stdout + ran.stderr;
    expect(output.includes(canary)).toBe(false);
    expect(output).toContain(String(status));
    expect(output).not.toContain("NO_ROUTE");
  });

  test("a reservation at an address that the server does not serve yet says NO_ROUTE", async () => {
    const broker = stubBroker(300);
    const server = stubDispatch(undefined, 404, NO_MOVE_ROUTE);
    const ran = await dispatch(
      ["api", "--method", "PUT", "--path", MOVE_OF_SESSION, "--body-file", "-"],
      sessionEnvironment(broker.url, server.url, tempDir()),
      "{}"
    );
    expect(ran.code).toBe(1);
    expect(ran.stdout.trim()).toBe(
      "Dispatch session move reservation response body omitted (HTTP 404 NO_ROUTE)"
    );
    expect(server.sent).toHaveLength(1);
  });

  test("a note of the command's own goes to standard error, so standard output holds the answer alone", async () => {
    const broker = stubBroker(300);
    const server = stubDispatch();
    const state = tempDir();
    // A session directory that cannot be written makes the command report a ledger problem,
    // which must not reach standard output: a reader there takes every byte as the answer.
    const unwritable = join(state, "sessions");
    mkdirSync(unwritable, { recursive: true, mode: 0o500 });
    const ran = await dispatch(
      ["api", "--path", "/api/v1/whoami"],
      sessionEnvironment(broker.url, server.url, state)
    );
    expect(JSON.parse(ran.stdout)).toEqual(WHOAMI);
    expect(ran.stdout.trimEnd().endsWith("}")).toBe(true);
    chmodSync(unwritable, 0o700);
  });

  test.each(RESERVATIONS)(
    "%s %s carries stdin and the caller's Dispatch credential",
    async (method, path) => {
      const broker = stubBroker(300);
      const server = stubDispatch();
      const env = sessionEnvironment(broker.url, server.url, tempDir());
      const body = '{"sandbox_uid":"019a0000-1234-7000-8000-000000000003"}';
      const ran = await dispatch(
        ["api", "--method", method, "--path", path, "--body-file", "-"],
        env,
        body
      );
      expect(ran.code, ran.stdout).toBe(0);
      expect(ran.stdinReads).toBe(1);
      expect(server.sent.map((sent) => [sent.method, sent.url.pathname, sent.body])).toEqual([
        [method, path, body],
      ]);
      const [sent] = server.sent;
      expect(sent?.headers.get("Authorization")).toStartWith("DPoP ");
      expect(sent?.headers.has("Idempotency-Key")).toBe(false);
      expect(claimsOf(sent?.headers.get("DPoP") ?? null)["htu"]).toBe(`${server.url}${path}`);
    }
  );

  test.each([
    ["POST", "/api/v2/session-moves/consume"],
    ["PATCH", MOVE_OF_SESSION],
    ["GET", "/api/internal/search-coverage"],
  ] as const)("%s %s is not sent", async (method, path) => {
    const broker = stubBroker(300);
    const server = stubDispatch();
    const ran = await dispatch(
      ["api", ...(method === "GET" ? [] : ["--method", method]), "--path", path],
      sessionEnvironment(broker.url, server.url, tempDir())
    );
    expect(ran.code).toBe(2);
    expect(server.sent).toHaveLength(0);
  });

  test("a GET with a query sends the query and signs the URL without it", async () => {
    const broker = stubBroker(300);
    const server = stubDispatch();
    const ran = await dispatch(
      ["api", "--path", "/api/v1/issues?project=ACME&status=open"],
      jobEnvironment(broker.url, server.url, tempDir())
    );
    expect(ran.code, ran.stdout).toBe(0);
    const [sent] = server.sent;
    expect(sent?.url.pathname).toBe("/api/v1/issues");
    expect(sent?.url.search).toBe("?project=ACME&status=open");
    expect(claimsOf(sent?.headers.get("DPoP") ?? null)["htu"]).toBe(`${server.url}/api/v1/issues`);
  });

  test("--method POST sends the body of --body-file <file> as application/json", async () => {
    const broker = stubBroker(300);
    const server = stubDispatch();
    const ran = await dispatch(
      [
        "api",
        "--method",
        "POST",
        "--path",
        "/api/v1/issues/ACME-1/comments",
        "--body-file",
        bodyFile(COMMENT),
      ],
      jobEnvironment(broker.url, server.url, tempDir())
    );
    expect(ran.code, ran.stdout).toBe(0);
    expect(JSON.parse(ran.stdout)).toEqual({
      method: "POST",
      path: "/api/v1/issues/ACME-1/comments",
    });
    expect(ran.stdinReads).toBe(0);
    expect(server.sent).toHaveLength(1);
    const [sent] = server.sent;
    expect(sent?.method).toBe("POST");
    expect(sent?.body).toBe(COMMENT);
    expect(sent?.headers.get("Content-Type")).toBe("application/json");
    expect(sent?.headers.get(IDEMPOTENCY_KEY_HEADER)).toBeNull();
    expect(claimsOf(sent?.headers.get("DPoP") ?? null)["htm"]).toBe("POST");
  });

  test("an explicit idempotency key is sent unchanged on each raw API POST", async () => {
    const broker = stubBroker(300);
    const server = stubDispatch();
    const env = jobEnvironment(broker.url, server.url, tempDir());
    const key = "fixture:daily-review-ask";
    const args = [
      "api",
      "--path",
      "/api/v1/issues/ACME-1/comments",
      "--method",
      "POST",
      "--idempotency-key",
      key,
      "--body-file",
      "-",
    ];
    expect((await dispatch(args, env, COMMENT)).code).toBe(0);
    expect((await dispatch(args, env, COMMENT)).code).toBe(0);
    expect(
      server.sent.map((request) => [request.headers.get(IDEMPOTENCY_KEY_HEADER), request.body])
    ).toEqual([
      [key, COMMENT],
      [key, COMMENT],
    ]);
  });

  test.each([
    ["created", "created"],
    ["replayed", "replayed"],
    ["committed", "committed_no_receipt"],
    ["answer-not-kept", "committed_no_receipt"],
    ["in-flight", "in_flight"],
    ["in-flight-then-replay", "replayed"],
    ["refused", "refused"],
    ["wrong-key", undefined],
    ["no-key", undefined],
    ["credential-echo", undefined],
  ] as const)(
    "reports the typed outcome for a keyed Inbox create: %s",
    async (scenario, status) => {
      const broker = stubBroker(300);
      const key = "fixture:inbox-create";
      const path = "/api/v1/issues/ACME-1/asks";
      const body = JSON.stringify({ question: "Can we ship?", asked_of: "tester@example.com" });
      const seen: { key: string | null; path: string; body: string }[] = [];
      const receipt = { id: "4a7d210d-29a7-43a7-aedc-e2c67edc6f9b", opened_event_id: 42 };
      let echoedCredential: string | null = null;
      const server = Bun.serve({
        hostname: "127.0.0.1",
        port: 0,
        async fetch(request) {
          seen.push({
            key: request.headers.get(IDEMPOTENCY_KEY_HEADER),
            path: new URL(request.url).pathname,
            body: await request.text(),
          });
          const headers = { [IDEMPOTENCY_KEY_HEADER]: key };
          if (
            scenario === "in-flight" ||
            (scenario === "in-flight-then-replay" && seen.length === 1)
          ) {
            const retryAfter = seen.length < 3 ? "1" : "60";
            return Response.json(
              { code: IDEMPOTENCY_KEY_IN_FLIGHT, error: "The first request is still running." },
              { status: 409, headers: { ...headers, "Retry-After": retryAfter } }
            );
          }
          if (scenario === "committed") {
            return Response.json(
              {
                code: IDEMPOTENCY_KEY_COMMITTED,
                error: "The request committed without a saved answer.",
              },
              { status: 409, headers }
            );
          }
          if (scenario === "answer-not-kept") {
            return Response.json(
              { code: IDEMPOTENCY_ANSWER_NOT_KEPT },
              { status: 201, headers: { ...headers, [IDEMPOTENCY_REPLAYED_HEADER]: "?1" } }
            );
          }
          if (scenario === "wrong-key") {
            return Response.json(
              { code: IDEMPOTENCY_KEY_COMMITTED, error: "A different key committed." },
              { status: 409, headers: { [IDEMPOTENCY_KEY_HEADER]: "fixture:other" } }
            );
          }
          if (scenario === "no-key") return Response.json(receipt, { status: 201 });
          if (scenario === "credential-echo") {
            echoedCredential = request.headers.get("authorization");
            return Response.json({ ...receipt, echoedCredential }, { status: 201, headers });
          }
          if (scenario === "refused") {
            return Response.json(
              { code: "ASSIGNEE_NOT_ALLOWED", error: "The addressee is unknown." },
              { status: 400, headers }
            );
          }
          return Response.json(receipt, {
            status: 201,
            headers:
              scenario === "created"
                ? headers
                : { ...headers, [IDEMPOTENCY_REPLAYED_HEADER]: "?1" },
          });
        },
      });
      try {
        const answer = await dispatch(
          [
            "api",
            "--method",
            "POST",
            "--path",
            path,
            "--idempotency-key",
            key,
            "--keyed-outcome",
            "--body-file",
            "-",
          ],
          jobEnvironment(broker.url, server.url.origin, tempDir()),
          body
        );
        expect(answer.code, answer.stdout).toBe(
          status === undefined || status === "refused" ? 1 : 0
        );
        if (status === undefined) {
          expect(() => JSON.parse(answer.stdout)).toThrow();
        } else {
          expect(JSON.parse(answer.stdout)).toEqual(
            status === "created" || status === "replayed"
              ? { status, receipt }
              : status === "refused"
                ? { status, code: "ASSIGNEE_NOT_ALLOWED" }
                : { status }
          );
        }
        if (scenario === "credential-echo") {
          expect(echoedCredential).toBeTruthy();
          expect(`${answer.stdout}${answer.stderr}`).not.toContain(echoedCredential ?? "");
        }
        for (const request of seen) expect(request).toEqual({ key, path, body });
        const attempts =
          scenario === "in-flight" ? 3 : scenario === "in-flight-then-replay" ? 2 : 1;
        expect(seen).toHaveLength(attempts);
      } finally {
        server.stop(true);
      }
    }
  );

  test.each([
    ["GET", "/api/v1/issues/ACME-1/comments", "fixture-key"],
    ["PUT", "/api/v1/issues/ACME-1/comments", "fixture-key"],
    ["POST", "/api/v2/session-moves", "fixture-key"],
    ["POST", "/api/v1/issues/ACME-1/comments", "contains spaces"],
  ])(
    "refuses an explicit idempotency key on %s %s with %s before opening a connection",
    async (method, path, key) => {
      const broker = stubBroker(300);
      const server = stubDispatch();
      const args = ["api", "--path", path, "--idempotency-key", key];
      if (method !== "GET") args.push("--method", method);
      const answer = await dispatch(args, jobEnvironment(broker.url, server.url, tempDir()));
      expect(answer.code).toBe(2);
      expect(server.sent).toEqual([]);
    }
  );

  test("a typed POST without an idempotency key sends nothing", async () => {
    const broker = stubBroker(300);
    const server = stubDispatch();
    const answer = await dispatch(
      ["api", "--method", "POST", "--path", "/api/v1/issues/ACME-1/asks", "--keyed-outcome"],
      jobEnvironment(broker.url, server.url, tempDir())
    );
    expect(answer.code).toBe(2);
    expect(server.sent).toEqual([]);
  });

  test("only the keyed v2 approval correction route can send a typed v2 POST", async () => {
    const broker = stubBroker(300);
    const key = "fixture:approval-correction";
    const ask = "4a7d210d-29a7-43a7-aedc-e2c67edc6f9b";
    const path = `/api/v2/asks/${ask}/approval-review-corrections?session=fixture`;
    const receipt = { ask: { id: ask }, reviews: [{ id: "correction-review" }] };
    const sent: { method: string; path: string; key: string | null; body: string }[] = [];
    const server = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      async fetch(request) {
        const { pathname, search } = new URL(request.url);
        sent.push({
          method: request.method,
          path: pathname + search,
          key: request.headers.get(IDEMPOTENCY_KEY_HEADER),
          body: await request.text(),
        });
        return Response.json(receipt, { status: 201, headers: { [IDEMPOTENCY_KEY_HEADER]: key } });
      },
    });
    const env = jobEnvironment(broker.url, server.url.origin, tempDir());
    const keyed = ["--idempotency-key", key, "--keyed-outcome"];
    try {
      const denied = [
        ["POST", path, []],
        ["POST", path, ["--idempotency-key", key]],
        ["POST", path, ["--keyed-outcome"]],
        ["POST", path.replace(ask, "not-a-uuid"), keyed],
        ["POST", `/api/v2/asks/${ask}/answer`, keyed],
        ["PATCH", path, keyed],
        ["POST", `${path}#unwanted-fragment`, keyed],
      ] as const;
      for (const [method, target, options] of denied) {
        const result = await dispatch(
          ["api", "--method", method, "--path", target, ...options],
          env
        );
        expect(result.code, result.stdout).toBe(2);
      }
      expect(sent).toEqual([]);

      const body = JSON.stringify({
        state: "changes_requested",
        reason: "Use the settled version.",
      });
      const result = await dispatch(
        ["api", "--method", "POST", "--path", path, ...keyed, "--body-file", "-"],
        env,
        body
      );
      expect(result.code, result.stdout).toBe(0);
      expect(JSON.parse(result.stdout)).toEqual({ status: "created", receipt });
      expect(sent).toEqual([{ method: "POST", path, key, body }]);
    } finally {
      server.stop(true);
    }
  });

  test("--method POST sends standard input with --body-file -, and reads none without it", async () => {
    const broker = stubBroker(300);
    const server = stubDispatch();
    const env = jobEnvironment(broker.url, server.url, tempDir());
    const piped = await dispatch(
      ["api", "--method", "POST", "--path", "/api/v1/issues/ACME-1/comments", "--body-file", "-"],
      env,
      COMMENT
    );
    expect(piped.code, piped.stdout).toBe(0);
    expect(piped.stdinReads).toBe(1);
    expect(server.sent[0]?.body).toBe(COMMENT);
    expect(server.sent[0]?.headers.get("Content-Type")).toBe("application/json");

    const bare = await dispatch(
      ["api", "--method", "POST", "--path", "/api/v1/issues/ACME-1/claim"],
      env,
      COMMENT
    );
    expect(bare.code, bare.stdout).toBe(0);
    expect(bare.stdinReads).toBe(0);
    expect(server.sent[1]?.body).toBe("");
    expect(server.sent[1]?.headers.get("Content-Type")).toBeNull();
  });

  // If this test fails because it is brittle, delete it.
  test.each([
    ["a GET's 401", ["--path", "/api/v1/signed-out"], "NO_IDENTITY: unauthorized\n"],
    [
      "a write's 401",
      ["--method", "DELETE", "--path", "/api/v1/signed-out"],
      "NO_IDENTITY: unauthorized\n",
    ],
  ])("%s exits 1, printing Dispatch's error with its code, sent once", async (_, argv, printed) => {
    const broker = stubBroker(300);
    const server = stubDispatch();
    const ran = await dispatch(["api", ...argv], jobEnvironment(broker.url, server.url, tempDir()));
    expect(ran.code).toBe(1);
    expect(ran.stdout).toBe(printed);
    expect(server.sent).toHaveLength(1);
  });

  test("a JSON answer with a code but no Dispatch error exits 1 naming the status, not its code", async () => {
    const broker = stubBroker(300);
    const server = stubDispatch();
    const ran = await dispatch(
      ["api", "--path", "/api/v1/foreign"],
      jobEnvironment(broker.url, server.url, tempDir())
    );
    expect(ran.code).toBe(1);
    expect(ran.stdout).toContain("/api/v1/foreign answered 503");
    expect(ran.stdout).not.toStartWith("UPSTREAM_DOWN");
  });

  test.each([
    ["with no host", jobEnvironment],
    ["under Claude Code", claudeEnvironment],
  ])(
    "one code word with two statuses is told apart by the line, not the word: %s",
    async (_, environment) => {
      const said: Record<number, { out: string; err: string }> = {};
      for (const [route, status] of [
        ["/api/v1/outside-its-schema", 409],
        ["/api/v1/schema-failed", 500],
      ] as const) {
        const broker = stubBroker(300);
        const server = stubDispatch();
        const ran = await dispatch(
          ["api", "--path", route],
          environment(broker.url, server.url, tempDir())
        );
        expect(ran.code, ran.stdout).toBe(1);
        said[status] = { out: ran.stdout, err: ran.stderr };
      }
      // the words are the same on both, which is why the word cannot decide
      expect(said[409]?.out).toBe(said[500]?.out);
      expect(said[409]?.out).toContain("DOC_SCHEMA");
      // and the line is not
      expect(said[409]?.err).toBe("dispatch: status: 409\n");
      expect(said[500]?.err).toBe("dispatch: status: 500\n");
    }
  );

  test("/api/v1 itself is sent", async () => {
    const broker = stubBroker(300);
    const server = stubDispatch();
    const ran = await dispatch(
      ["api", "--path", "/api/v1"],
      jobEnvironment(broker.url, server.url, tempDir())
    );
    expect(ran.code, ran.stdout).toBe(0);
    expect(server.sent.map((sent) => sent.url.pathname)).toEqual(["/api/v1"]);
  });

  test("a route of /api/v2 is sent, its answer printed, and its problem document's code and words told", async () => {
    const broker = stubBroker(300);
    const server = stubDispatch();
    const env = jobEnvironment(broker.url, server.url, tempDir());

    const read = await dispatch(["api", "--path", "/api/v2/me"], env);
    expect(read.code, read.stdout).toBe(0);
    expect(JSON.parse(read.stdout)).toEqual(WHOAMI);

    const refused = await dispatch(["api", "--path", "/api/v2/no-such-issue"], env);
    expect(refused.code).toBe(1);
    expect(refused.stdout).toContain("issue not found");
    expect(refused.stdout).toContain("ISSUE_NOT_FOUND");

    const write = ["api", "--method", "PATCH", "--path", "/api/v2/me", "--body-file", "-"];
    const written = await dispatch(write, env, COMMENT);
    expect(written.code, written.stdout).toBe(0);
    expect(server.sent.map(({ method, url, body }) => [method, url.pathname, body])).toEqual([
      ["GET", "/api/v2/me", ""],
      ["GET", "/api/v2/no-such-issue", ""],
      ["PATCH", "/api/v2/me", COMMENT],
    ]);
  });

  test("a redirect is not followed", async () => {
    const broker = stubBroker(300);
    const elsewhere = stubDispatch();
    const server = stubDispatch(elsewhere.url);
    const ran = await dispatch(
      ["api", "--path", "/api/v1/moved"],
      jobEnvironment(broker.url, server.url, tempDir())
    );
    expect(ran.code).toBe(1);
    expect(ran.stdout).toContain("/api/v1/moved answered 307");
    expect(ran.stdout).toContain("which this client does not follow");
    expect(server.sent).toHaveLength(1);
    expect(elsewhere.sent).toHaveLength(0);
  });

  test("a set DISPATCH_TOKEN is sent in place of a trade", async () => {
    const broker = stubBroker(300);
    const server = stubDispatch();
    const bearer = fixtureSecret("dsp");
    const ran = await dispatch(["api", "--path", "/api/v1/whoami"], {
      ...jobEnvironment(broker.url, server.url, tempDir()),
      DISPATCH_TOKEN: bearer,
    });
    expect(ran.code, ran.stdout).toBe(0);
    expect(broker.trades).toHaveLength(0);
    expect(server.sent[0]?.headers.get("Authorization")).toBe(`Bearer ${bearer}`);
    expect(server.sent[0]?.headers.get("DPoP")).toBeNull();
  });
});

const RUNS = [
  ["with a host", sessionEnvironment, SESSION],
  ["with no host", jobEnvironment, undefined],
  ["under Claude Code", claudeEnvironment, CLAUDE_SESSION],
] as const;

interface AnswerKind {
  readonly kind: string;
  readonly argv: readonly string[];
  readonly code: number;
  readonly stdout: string | Uint8Array | ((url: string) => string);
  readonly ledger: Readonly<Record<string, unknown>> | "refusal";
  readonly bearer?: boolean;
  /** The status `dispatch api` states on standard error for a refusal, whether the answer carried
   * it or the command refused with a status of its own. An answer it could use states none. */
  readonly status?: number;
}

function bodyDetails(
  argv: readonly string[],
  type: string | undefined,
  body: string | Uint8Array
): Record<string, unknown> {
  const method = methodOf(argv);
  return {
    path: argv[argv.indexOf("--path") + 1],
    ...(method === "GET" ? {} : { method }),
    ...(type === undefined ? {} : { content_type: type }),
    bytes: typeof body === "string" ? Buffer.byteLength(body) : body.byteLength,
  };
}

function methodOf(argv: readonly string[]): string {
  const at = argv.indexOf("--method");
  return at === -1 ? "GET" : (argv[at + 1] ?? "");
}

function asItCame(
  kind: string,
  argv: readonly string[],
  type: string | undefined,
  body: string | Uint8Array
): AnswerKind {
  return { kind, argv, code: 0, stdout: body, ledger: bodyDetails(argv, type, body) };
}

function echoed(kind: string, method: "GET" | "POST", bearer: boolean): AnswerKind {
  const path = bearer ? "/api/v1/echo-token" : "/api/v1/echo-proof";
  return {
    kind,
    argv: method === "GET" ? ["--path", path] : ["--method", method, "--path", path],
    code: 1,
    stdout:
      "CREDENTIAL_ECHOED: The answer had HTTP status 200 (2xx), so a write may have been made. The body held a credential this command presented. It is not printed. Something in Dispatch's place appears to have echoed the request. Check whether any write took effect before sending it again.\n",
    ledger: "refusal",
    bearer,
  };
}

const ANSWER_KINDS: readonly AnswerKind[] = [
  {
    kind: "Dispatch's JSON is printed indented, as every command prints it",
    argv: ["--path", DOCUMENT_VERSION],
    code: 0,
    stdout: `${JSON.stringify(DOCUMENT, null, 2)}\n`,
    ledger: { path: DOCUMENT_VERSION },
  },
  asItCame(
    "a 2xx typed JSON whose body does not parse is printed as it came",
    ["--path", "/api/v1/cut"],
    "application/json",
    CUT_JSON
  ),
  asItCame(
    "a 2xx typed JSON with an empty body prints nothing",
    ["--path", "/api/v1/empty"],
    "application/json",
    ""
  ),
  asItCame(
    "a file stored as JSON keeps its 64-bit integer, its 1.10 and its spacing",
    ["--path", DATA_VERSION],
    JSON_FILE_TYPE,
    DATA_JSON
  ),
  asItCame(
    "a file that holds one JSON string, read with download=true, keeps its quotes",
    ["--path", `${STRING_VERSION}?download=true`],
    JSON_FILE_TYPE,
    STRING_JSON
  ),
  asItCame(
    "a file that holds a JSON list keeps its spacing",
    ["--path", LIST_VERSION],
    JSON_FILE_TYPE,
    LIST_JSON
  ),
  asItCame("a picture's bytes go out unchanged", ["--path", PICTURE_VERSION], "image/png", PNG),
  asItCame(
    "a binary file longer than Claude Code shows goes out whole",
    ["--path", BINARY_VERSION],
    "application/octet-stream",
    BINARY
  ),
  asItCame(
    "a document's Markdown download is printed exactly as it came",
    ["--path", `${DOCUMENT_VERSION}?download=true`],
    "text/markdown; charset=utf-8",
    new TextEncoder().encode(MARKDOWN)
  ),
  asItCame(
    "a POST answered 200 in plain text is printed as it came",
    ["--method", "POST", "--path", "/api/v1/accepted"],
    "text/plain",
    ACCEPTED
  ),
  asItCame(
    "a bodiless 204 prints nothing",
    ["--method", "DELETE", "--path", "/api/v1/nothing"],
    undefined,
    ""
  ),
  {
    kind: "Dispatch's refusal is printed with its code",
    argv: ["--path", "/api/v1/no-such-route"],
    code: 1,
    stdout: "NOT_FOUND: no route for GET /api/v1/no-such-route; GET /api/v1 lists every route\n",
    ledger: "refusal",
    status: 404,
  },
  {
    kind: "a gateway's page is refused naming its status",
    argv: ["--path", "/api/v1/proxied"],
    code: 1,
    status: 502,
    stdout: (url) =>
      `HTTP_502: GET ${url}/api/v1/proxied answered 502 Bad Gateway with a body that is not Dispatch's error JSON ("502 Bad Gateway"), which looks like a proxy or gateway page rather than Dispatch's own answer, so a retry may succeed.\n`,
    ledger: "refusal",
  },
  echoed("a GET answered 200 with the bearer it presented", "GET", true),
  echoed("a POST answered 200 with the bearer it presented", "POST", true),
  echoed("a GET answered 200 with the DPoP proof it presented", "GET", false),
  echoed("a POST answered 200 with the DPoP proof it presented", "POST", false),
];

describe("each kind of answer", () => {
  // If this test fails because it is brittle, delete it.
  test.each(
    ANSWER_KINDS.flatMap((answer) =>
      RUNS.map(
        ([run, environment, session]) => [answer.kind, run, answer, environment, session] as const
      )
    )
  )("%s: %s", async (_, __, answer, environment, session) => {
    const broker = stubBroker(300);
    const server = stubDispatch();
    const stateDir = tempDir();
    const bearer = answer.bearer ? fixtureSecret("dsp") : undefined;
    const ran = await dispatch(["api", ...answer.argv], {
      ...environment(broker.url, server.url, stateDir),
      DISPATCH_TOKEN: bearer,
    });
    const printed = typeof answer.stdout === "function" ? answer.stdout(server.url) : answer.stdout;
    const expected = typeof printed === "string" ? new TextEncoder().encode(printed) : printed;
    expect(ran.code, ran.stdout.slice(0, 300)).toBe(answer.code);
    expect(ran.bytes).toEqual(expected);
    expect(createHash("sha256").update(ran.bytes).digest("hex")).toBe(
      createHash("sha256").update(expected).digest("hex")
    );
    // Standard error carries the status of an answer this command could not use, and nothing
    // else; standard output above is unchanged either way, which is what a reader of the answer
    // depends on.
    expect(ran.stderr).toBe(
      answer.status === undefined ? "" : `dispatch: status: ${answer.status}\n`
    );
    expect(server.sent.map((sent) => sent.method)).toEqual([methodOf(answer.argv)]);
    const headers = server.sent[0]?.headers;
    const token = bearer ?? broker.trades[0]?.token;
    expect(token).toBeTruthy();
    expect(headers?.get("Authorization")).toBe(
      `${bearer === undefined ? "DPoP" : "Bearer"} ${token}`
    );
    const proof = headers?.get("DPoP");
    if (bearer === undefined) expect(proof).toBeTruthy();
    else expect(proof).toBeNull();
    for (const credential of [token, proof]) {
      if (credential) {
        expect(ran.stdout.includes(credential) || ran.stderr.includes(credential)).toBe(false);
      }
    }
    if (session === undefined) {
      expect(existsSync(join(stateDir, "sessions"))).toBe(false);
      return;
    }
    expect(ledgerOf(stateDir, session)).toEqual([
      {
        at: expect.any(String),
        tool: "dispatch_api",
        ...(answer.ledger === "refusal"
          ? { error: ran.stdout.trimEnd() }
          : { details: answer.ledger }),
      },
    ]);
    expect(existsSync(join(stateDir, "sessions", session, "out"))).toBe(false);
  });

  test("with a host, a note of the CLI's own goes to standard error beside bytes, and before a JSON answer as for every command", async () => {
    const broker = stubBroker(300);
    const server = stubDispatch();
    const env = sessionEnvironment(broker.url, server.url, tempDir());
    const cwd = tempDir();
    mkdirSync(join(cwd, ".opencode"), { recursive: true });
    writeFileSync(join(cwd, ".opencode", "envoy.json"), "{}");

    const picture = await dispatch(["api", "--path", PICTURE_VERSION], env, "", cwd);
    expect(picture.code, picture.stdout).toBe(0);
    expect(picture.bytes).toEqual(PNG);
    expect(picture.stderr).toStartWith(
      `dispatch: warning: ${join(cwd, ".opencode", "envoy.json")} is not read`
    );

    const whoami = await dispatch(["api", "--path", "/api/v1/whoami"], env, "", cwd);
    expect(whoami.code, whoami.stdout).toBe(0);
    // `api` writes one machine-readable answer, so the warning goes to standard error and
    // standard output holds the answer alone.
    expect(whoami.stdout).toBe(`${JSON.stringify(WHOAMI, null, 2)}\n`);
    expect(whoami.stderr).toBe(picture.stderr);
  });
});

describe("the calls it refuses", () => {
  test.each([
    ["an absolute URL", ["--path", "https://other.example/api/v1/whoami"]],
    ["a URL with no scheme", ["--path", "//other.example/api/v1/whoami"]],
    ["a path outside /api/v1 and /api/v2", ["--path", "/healthz"]],
    ["a dot segment", ["--path", "/api/v1/../healthz"]],
    ["an encoded dot segment", ["--path", "/api/v1/%2e%2e/healthz"]],
    ["a path that only begins as /api/v1 does", ["--path", "/api/v1x"]],
    ["another version's path", ["--path", "/api/v3/me"]],
    ["a session-move request that only a pod sends", ["--path", "/api/v2/%73ession-moves/consume"]],
    ["a path in backslashes", ["--path", "\\\\other.example/api/v1/whoami"]],
    ["no path", ["--method", "POST"]],
    ["an unknown method", ["--method", "FETCH", "--path", "/api/v1/whoami"]],
    ["GET, which is no value of method", ["--method", "GET", "--path", "/api/v1/whoami"]],
  ])("each is a usage error and nothing is sent: %s", async (_, argv) => {
    const broker = stubBroker(300);
    const server = stubDispatch();
    const ran = await dispatch(
      ["api", ...argv],
      jobEnvironment(broker.url, server.url, tempDir()),
      COMMENT
    );
    expect(ran.code).toBe(2);
    expect(ran.stdout).toStartWith("dispatch api was not called: ");
    expect(ran.stderr).toBe("");
    expect(ran.stdinReads).toBe(0);
    expect(server.sent).toHaveLength(0);
    expect(broker.trades).toHaveLength(0);
  });

  test("the old positional form is a usage error of the contract's parser", async () => {
    const broker = stubBroker(300);
    const server = stubDispatch();
    const ran = await dispatch(
      ["api", "GET", "/api/v1/whoami"],
      jobEnvironment(broker.url, server.url, tempDir())
    );
    expect(ran.code).toBe(2);
    expect(ran.stdout).toStartWith("dispatch api was not called: 2 problems\n");
    expect(ran.stdout).toContain("unexpected argument GET: every value follows its flag");
    expect(server.sent).toHaveLength(0);
  });

  // If this test fails because it is brittle, delete it.
  test("a body with no method is refused, read from a file or from standard input, and nothing is sent", async () => {
    const broker = stubBroker(300);
    const server = stubDispatch();
    const env = jobEnvironment(broker.url, server.url, tempDir());
    for (const operand of [bodyFile(COMMENT), "-"]) {
      const ran = await dispatch(
        ["api", "--path", "/api/v1/whoami", "--body-file", operand],
        env,
        COMMENT
      );
      expect({ operand, code: ran.code }).toEqual({ operand, code: 2 });
      expect(ran.stdout).toStartWith("dispatch api was not called: 1 problem\n");
      expect(ran.stdout).toContain(BODY_WITHOUT_METHOD);
    }
    expect(server.sent).toHaveLength(0);
    expect(broker.trades).toHaveLength(0);
  });

  test.each(REWRITTEN)(
    "a route holding %s is refused naming the path, and in the query it is sent as the URL parser writes it",
    async (character) => {
      const broker = stubBroker(300);
      const server = stubDispatch();
      const env = jobEnvironment(broker.url, server.url, tempDir());
      const path = `/api/v1/issues/a${character}b`;
      const refused = await dispatch(["api", "--path", path], env);
      expect(refused.code).toBe(2);
      expect(refused.stdout).toContain(
        `path ${JSON.stringify(path)} holds before its query a character a URL parser rewrites in a path`
      );
      expect(refused.stdout).toContain("percent-encode it");
      expect(server.sent).toHaveLength(0);

      const taken = await dispatch(["api", "--path", `/api/v1/whoami?q=a${character}b`], env);
      expect(taken.code, taken.stdout).toBe(0);
      expect(server.sent.map((sent) => sent.url.pathname)).toEqual(["/api/v1/whoami"]);
      expect(server.sent[0]?.url.search).toBe(`?q=a${QUERY_WRITTEN[character] ?? character}b`);
    }
  );
});

describe("with no host", () => {
  test.each([
    [
      "the session of DISPATCH_SESSION_ID",
      { DISPATCH_SESSION_ID: "job-run-1", AGENT_SECRETS_SESSION: "job-fixed" },
      "job-run-1",
    ],
    ["the session of AGENT_SECRETS_SESSION", { AGENT_SECRETS_SESSION: "job-fixed" }, "job-fixed"],
    ["no session", {}, null],
  ])("it reads the environment, and its trade names %s", async (_, named, session) => {
    const broker = stubBroker(300);
    const server = stubDispatch();
    const config = join(tempDir(), "envoy.json");
    writeFileSync(config, JSON.stringify({ dispatch: { enabled: false } }));
    const ran = await dispatch(["api", "--path", "/api/v1/whoami"], {
      ...jobEnvironment(broker.url, server.url, tempDir()),
      ENVOY_CONFIG_FILE: config,
      ...named,
    });
    expect(ran.code, ran.stdout).toBe(0);
    expect(server.sent).toHaveLength(1);
    expect(broker.trades.map((trade) => trade.form.get("session"))).toEqual([session]);
  });

  // If this test fails because it is brittle, delete it.
  test("with no DISPATCH_URL it names DISPATCH_URL and the credential variables", async () => {
    const ran = await dispatch(["api", "--path", "/api/v1/whoami"], {
      HOME: tempDir(),
      DISPATCH_STATE_DIR: tempDir(),
    });
    expect(ran.code).toBe(2);
    expect(ran.stdout).toBe("");
    expect(ran.stderr).toBe(
      "dispatch api was not called: no Dispatch is set; set DISPATCH_URL, and a credential (DISPATCH_TOKEN, DISPATCH_TOKEN_FILE, DISPATCH_BROKER_TOKEN_FILE and DISPATCH_BROKER_DPOP_KEY_FILE, or the broker's AGENT_SECRETS_URL and AGENT_SECRETS_MACHINE_IDENTITY)\n"
    );
  });

  test("--dry-run checks the call and prints it, sending nothing", async () => {
    const broker = stubBroker(300);
    const server = stubDispatch();
    const ran = await dispatch(
      [
        "api",
        "--method",
        "POST",
        "--path",
        "/api/v1/issues/ACME-1/comments",
        "--body-file",
        bodyFile(COMMENT),
        "--dry-run",
      ],
      jobEnvironment(broker.url, server.url, tempDir())
    );
    expect(ran.code, ran.stdout).toBe(0);
    expect(JSON.parse(ran.stdout)).toEqual({
      method: "POST",
      path: "/api/v1/issues/ACME-1/comments",
      body: COMMENT,
    });
    expect(server.sent).toHaveLength(0);
    expect(broker.trades).toHaveLength(0);
  });

  test.each(
    RESERVATIONS.flatMap(([method, path]) =>
      (
        [
          ["a session", sessionEnvironment],
          ["a job", jobEnvironment],
        ] as const
      ).map(([caller, environment]) => [method, path, caller, environment] as const)
    )
  )(
    "%s %s --dry-run cannot disclose the request body of %s",
    async (method, path, _caller, environment) => {
      const broker = stubBroker(300);
      const server = stubDispatch();
      const canary = "unprinted_reservation_dry_run_canary_123456";
      const ran = await dispatch(
        ["api", "--method", method, "--path", path, "--body-file", "-", "--dry-run"],
        environment(broker.url, server.url, tempDir()),
        JSON.stringify({ sandbox_uid: "example", registration_proof: canary })
      );
      expect(ran.code).toBe(0);
      expect(ran.stdinReads).toBe(1);
      expect(server.sent).toHaveLength(0);
      expect((ran.stdout + ran.stderr).includes(canary)).toBe(false);
    }
  );

  test("a GitHub Actions run with no DISPATCH_HOST writes through dispatch api", async () => {
    const broker = stubBroker(300);
    const server = stubDispatch();
    const github = stubGitHub();
    const ran = await dispatch(
      [
        "api",
        "--method",
        "POST",
        "--path",
        "/api/v1/issues/ACME-1/comments",
        "--body-file",
        bodyFile(COMMENT),
      ],
      {
        HOME: tempDir(),
        DISPATCH_STATE_DIR: tempDir(),
        DISPATCH_URL: server.url,
        AGENT_SECRETS_URL: broker.url,
        AGENT_SECRETS_MACHINE_IDENTITY: "github-actions",
        ACTIONS_ID_TOKEN_REQUEST_URL: github.requestUrl,
        ACTIONS_ID_TOKEN_REQUEST_TOKEN: REQUEST_TOKEN,
        AGENT_SECRETS_MACHINE_AUDIENCE: ACTIONS.audience,
      }
    );
    expect(ran.code, ran.stdout).toBe(0);
    expect(github.asked).toEqual([
      { authorization: `bearer ${REQUEST_TOKEN}`, audience: ACTIONS.audience },
    ]);
    expect(broker.trades).toHaveLength(1);
    expect(broker.trades[0]?.form.get("subject_token_type")).toBe(SUBJECT_TOKEN_TYPE_GITHUB);
    expect(broker.trades[0]?.form.get("subject_token")).toBe(github.answered[0] ?? "");
    expect(server.sent).toHaveLength(1);
    expect(server.sent[0]?.body).toBe(COMMENT);
    expect(server.sent[0]?.headers.get("Authorization")).toBe(`DPoP ${broker.trades[0]?.token}`);
  });
});

describe("the host and the session", () => {
  // If this test fails because it is brittle, delete it.
  test("with a host and no session id it is the usage error the other commands give", async () => {
    const broker = stubBroker(300);
    const server = stubDispatch();
    const env = {
      ...sessionEnvironment(broker.url, server.url, tempDir()),
      DISPATCH_SESSION_ID: undefined,
    };
    const api = await dispatch(["api", "--path", "/api/v1/whoami"], env);
    const whoami = await dispatch(["whoami"], env);
    expect(whoami.code).toBe(2);
    expect(api.code).toBe(2);
    expect(api.stdout).toBe(whoami.stdout);
    expect(server.sent).toHaveLength(0);
  });

  // If this test fails because it is brittle, delete it.
  test("a CODEX_THREAD_ID sessionDirectory refuses is Codex's session, refused as the other commands refuse it", async () => {
    const broker = stubBroker(300);
    const server = stubDispatch();
    const stateDir = tempDir();
    const env = { ...jobEnvironment(broker.url, server.url, stateDir), CODEX_THREAD_ID: "../x" };
    const api = await dispatch(["api", "--path", "/api/v1/whoami"], env);
    const whoami = await dispatch(["whoami"], env);
    expect(api.code).toBe(2);
    expect(api.stdout).toBe(whoami.stdout);
    expect(server.sent).toHaveLength(0);
    expect(existsSync(join(stateDir, "sessions"))).toBe(false);
  });
});

describe("the session's ledger", () => {
  // If this test fails because it is brittle, delete it.
  test("a request that was sent is recorded as every call's outcome is", async () => {
    const broker = stubBroker(300);
    const server = stubDispatch();
    const stateDir = tempDir();
    const env = sessionEnvironment(broker.url, server.url, stateDir);
    const missing = await dispatch(["api", "--path", "/api/v1/no-such-route"], env);
    expect(missing.code).toBe(1);
    expect((await dispatch(["api", "--path", "/api/v1/whoami"], env)).code).toBe(0);
    expect(server.sent).toHaveLength(2);
    expect(ledgerOf(stateDir, SESSION)).toEqual([
      { at: expect.any(String), tool: "dispatch_api", error: missing.stdout.trimEnd() },
      { at: expect.any(String), tool: "dispatch_api", details: { path: "/api/v1/whoami" } },
    ]);
  });

  // If this test fails because it is brittle, delete it.
  test.each([
    [
      "a path refused with no host",
      ["--path", "/api/v1/../healthz"],
      { DISPATCH_SESSION_ID: "job-run-1" },
      "job-run-1",
    ],
    [
      "an unknown method under Claude Code",
      ["--method", "FETCH", "--path", "/api/v1/whoami"],
      {
        DISPATCH_HOST: "claude",
        CLAUDE_CODE_SESSION_ID: "claude-ses",
        DISPATCH_SESSION_ID: "other",
      },
      "claude-ses",
    ],
    [
      "a path refused under Codex",
      ["--path", "/healthz"],
      { CODEX_THREAD_ID: "codex-thread", DISPATCH_SESSION_ID: "other" },
      "codex-thread",
    ],
    [
      "no Dispatch with no host",
      ["--path", "/api/v1/whoami"],
      { DISPATCH_URL: undefined, DISPATCH_SESSION_ID: "job-run-1" },
      "job-run-1",
    ],
  ])(
    "a refusal before any request is recorded for the session the call knows: %s",
    async (_, argv, named, session) => {
      const broker = stubBroker(300);
      const server = stubDispatch();
      const stateDir = tempDir();
      const ran = await dispatch(["api", ...argv], {
        ...jobEnvironment(broker.url, server.url, stateDir),
        ...named,
      });
      expect(ran.code).toBe(2);
      expect(server.sent).toHaveLength(0);
      expect(ledgerOf(stateDir, session)).toEqual([
        {
          at: expect.any(String),
          tool: "dispatch_api",
          error: `${ran.stdout}${ran.stderr}`.trimEnd(),
        },
      ]);
    }
  );
});

describe("each write method", () => {
  const WRITES = [
    ["POST", "/api/v1/issues/ACME-1/comments"],
    ["PUT", `/api/v1/asks/01234567-0000-4000-8000-000000000001/followers/${SESSION}`],
    ["PATCH", "/api/v1/issues/ACME-1"],
    ["DELETE", "/api/v1/issues/ACME-1/claim"],
  ] as const;

  // If this test fails because it is brittle, delete it.
  test.each(["with a host", "with no host"] as const)(
    "is sent with its body and Dispatch's answer printed: %s",
    async (run) => {
      const broker = stubBroker(300);
      const server = stubDispatch();
      const stateDir = tempDir();
      const env =
        run === "with a host"
          ? sessionEnvironment(broker.url, server.url, stateDir)
          : { ...jobEnvironment(broker.url, server.url, stateDir), DISPATCH_SESSION_ID: SESSION };
      for (const [method, path] of WRITES) {
        const ran = await dispatch(
          ["api", "--method", method, "--path", path, "--body-file", bodyFile(COMMENT)],
          env
        );
        expect({ method, code: ran.code, stdout: ran.stdout, stderr: ran.stderr }).toEqual({
          method,
          code: 0,
          stdout: `${JSON.stringify({ method, path }, null, 2)}\n`,
          stderr: "",
        });
      }
      expect(
        server.sent.map((sent) => ({
          method: sent.method,
          path: sent.url.pathname,
          body: sent.body,
        }))
      ).toEqual(WRITES.map(([method, path]) => ({ method, path, body: COMMENT })));
    }
  );

  test.each([
    ["PUT", "/api/v1/projects/ACME/proven-sessions"],
    ["DELETE", "/api/v1/projects/ACME/proven-sessions"],
    ["PUT", "/api/v1/projects/ACME/spec-sources/acme/repo"],
    ["DELETE", "/api/v1/projects/ACME/spec-sources/acme/repo"],
    ["PUT", "/api/v1/projects/ACME/architecture-sources/acme/repo"],
    ["DELETE", "/api/v1/projects/ACME/architecture-sources/acme/repo"],
  ])("sends the settings write %s %s as written", async (method, path) => {
    const broker = stubBroker(300);
    const server = stubDispatch();
    const stateDir = tempDir();
    const ran = await dispatch(
      ["api", "--method", method, "--path", path],
      sessionEnvironment(broker.url, server.url, stateDir)
    );
    expect(ran.code, ran.stdout).toBe(0);
    expect(server.sent.map((sent) => ({ method: sent.method, path: sent.url.pathname }))).toEqual([
      { method, path },
    ]);
  });
});

// If this test fails because it is brittle, delete it.
test("dispatch --help lists dispatch api, and dispatch api --help gives its flags", async () => {
  const all = await dispatch(["--help"], {});
  expect(all.code).toBe(0);
  expect(all.stdout).toMatch(/\n {2}api +Call a Dispatch HTTP API route/);
  const api = await dispatch(["api", "--help"], {});
  expect(api.code).toBe(0);
  expect(api.stdout).toStartWith("Usage: dispatch api [flags]\n");
  for (const flag of ["--path", "--method", "--body", "--body-file"]) {
    expect(api.stdout).toContain(`\n  ${flag} `);
  }
  expect(api.stderr).toBe("");
});

interface ActionsFixture {
  readonly audience: string;
  readonly answer: { readonly status: number; readonly body: Readonly<Record<string, string>> };
}

const ACTIONS = JSON.parse(
  readFileSync(
    new URL(
      "../../../envoy/internal/cipherclient/testdata/github-actions-token.json",
      import.meta.url
    ),
    "utf8"
  )
) as ActionsFixture;

// biome-ignore lint/suspicious/noTemplateCurlyInString: the fixture writes its placeholder as `${jwt}`, and this is that file's own text rather than a template this suite writes.
const JWT_PLACEHOLDER = "${jwt}";

const REQUEST_TOKEN = fixtureSecret("request");

function stubGitHub(): {
  readonly requestUrl: string;
  readonly asked: { readonly authorization: string | null; readonly audience: string | null }[];
  readonly answered: string[];
} {
  const asked: { readonly authorization: string | null; readonly audience: string | null }[] = [];
  const answered: string[] = [];
  const server = Bun.serve({
    port: 0,
    hostname: "127.0.0.1",
    fetch: (request) => {
      asked.push({
        authorization: request.headers.get("Authorization"),
        audience: new URL(request.url).searchParams.get("audience"),
      });
      const runToken = fixtureSecret("run");
      answered.push(runToken);
      const body = Object.fromEntries(
        Object.entries(ACTIONS.answer.body).map(([member, value]) => [
          member,
          value === JWT_PLACEHOLDER ? runToken : value,
        ])
      );
      return Response.json(body, { status: ACTIONS.answer.status });
    },
  });
  servers.push(server);
  return {
    requestUrl: `http://127.0.0.1:${server.port}/idtoken?api-version=example-api-version`,
    asked,
    answered,
  };
}
