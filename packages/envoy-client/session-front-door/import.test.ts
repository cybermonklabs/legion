import { describe, expect, test } from "bun:test";
import { createHash } from "node:crypto";
import { writeFileSync } from "node:fs";
import { join } from "node:path";
import { signedIn, stubIssuer, writeSignIn } from "@legion/cipher-client/test/sign-ins";
import { SUBJECT_TOKEN_TYPE_PERSON } from "@legion/cipher-client/wire";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import { natsBrokerStandIns } from "../src/__tests__/broker-stand-ins";
import { frontDoor } from "./front-door-fixture";

const { podEnvironment, servers, stubBroker, tempDir } = natsBrokerStandIns("session-import");
const entry = join(import.meta.dir, "import.ts");

type ImportFile = {
  path: string;
  file: string;
  mtimeMs: number;
  title?: string;
  titleSource?: "auto" | "user";
  titleUpdatedAt?: string;
};

type Manifest = { url: string; files: ImportFile[] };

/** Run the real entry with its manifest on stdin, while the broker and front door serve this process. */
async function runImport(
  manifest: Manifest,
  brokerUrl: string,
  overrides: Readonly<Record<string, string>> = {}
) {
  const command = process.env.LEGION_TEST_OMP_SESSION_IMPORT;
  const child = Bun.spawn(command ? [command] : [process.execPath, entry], {
    env: {
      PATH: process.env.PATH ?? "",
      ...podEnvironment(brokerUrl),
      ...bunCacheOff,
      AGENT_SECRETS_SESSION: "ses-import-test",
      ...overrides,
    },
    stdin: "pipe",
    stdout: "pipe",
    stderr: "pipe",
    // A real child must be stopped if it hangs; a fake clock cannot stop an OS process.
    signal: AbortSignal.timeout(45_000),
  });
  child.stdin.write(JSON.stringify(manifest));
  child.stdin.end();
  const [stdout, stderr, code] = await Promise.all([
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
    child.exited,
  ]);
  return { stdout, stderr, code };
}

const sha256 = (text: string) => createHash("sha256").update(text, "utf8").digest("hex");

describe("omp-session-import", () => {
  test("sends the manifest and exact file bytes, then prints the front door's answer", async () => {
    const broker = stubBroker(600);
    const directory = tempDir();
    const firstText = "雪 A\nβ";
    const secondText = "🙂end";
    const files: ImportFile[] = [
      {
        path: "/sessions/first.jsonl",
        file: join(directory, "first 雪.jsonl"),
        mtimeMs: 1717171717000,
        title: "Renamed 雪",
        titleSource: "user",
        titleUpdatedAt: "2026-01-02T03:04:05.000Z",
      },
      {
        path: "/sessions/second.jsonl",
        file: join(directory, "second.jsonl"),
        mtimeMs: 1717171718000,
      },
      {
        path: "/sessions/empty.jsonl",
        file: join(directory, "empty.jsonl"),
        mtimeMs: 1717171719000,
      },
    ];
    writeFileSync(files[0].file, firstText, "utf8");
    writeFileSync(files[1].file, secondText, "utf8");
    writeFileSync(files[2].file, "", "utf8");

    const answer = {
      files: [
        { path: "/sessions/first.jsonl", storedBytes: 8, sha256: sha256(firstText) },
        { path: "/sessions/second.jsonl", storedBytes: 7, sha256: sha256(secondText) },
        { path: "/sessions/empty.jsonl", storedBytes: 0, sha256: sha256("") },
      ],
    };
    const requests: { method: string; path: string; contentType: string | null; body: Buffer }[] =
      [];
    const door = frontDoor(broker, servers, async (request) => {
      requests.push({
        method: request.method,
        path: new URL(request.url).pathname,
        contentType: request.headers.get("Content-Type"),
        body: Buffer.from(await request.arrayBuffer()),
      });
      return Response.json(answer);
    });

    const result = await runImport({ url: door.url, files }, broker.url);

    expect(result.code).toBe(0);
    expect(result.stderr).toBe("");
    expect(JSON.parse(result.stdout)).toEqual(answer);
    expect(requests).toHaveLength(1);
    const request = requests[0];
    expect(request.method).toBe("POST");
    expect(request.path).toBe("/v1/import");
    expect(request.contentType).toBe("application/x-ndjson");
    const newline = request.body.indexOf(0x0a);
    expect(newline).toBeGreaterThan(0);
    expect(JSON.parse(request.body.subarray(0, newline).toString("utf8"))).toEqual({
      files: [
        {
          path: "/sessions/first.jsonl",
          size: 8,
          mtimeMs: 1717171717000,
          title: "Renamed 雪",
          titleSource: "user",
          titleUpdatedAt: "2026-01-02T03:04:05.000Z",
        },
        { path: "/sessions/second.jsonl", size: 7, mtimeMs: 1717171718000 },
        { path: "/sessions/empty.jsonl", size: 0, mtimeMs: 1717171719000 },
      ],
    });
    // The first file does not end in a newline: an inserted separator or final byte is observable.
    expect(request.body.subarray(newline + 1)).toEqual(Buffer.from("雪 A\nβ🙂end", "utf8"));
  }, 60_000);

  test("reports the front door's EEXIST refusal and exits nonzero", async () => {
    const broker = stubBroker(600);
    const file = join(tempDir(), "existing.jsonl");
    writeFileSync(file, "existing content", "utf8");
    let requests = 0;
    const door = frontDoor(broker, servers, async (request) => {
      requests++;
      await request.arrayBuffer();
      return Response.json({ code: "EEXIST", message: "path already exists" }, { status: 409 });
    });

    const result = await runImport(
      { url: door.url, files: [{ path: "/sessions/existing.jsonl", file, mtimeMs: 42 }] },
      broker.url
    );

    expect(requests).toBe(1);
    expect(result.code).not.toBe(0);
    expect(result.stderr).toContain("EEXIST");
    expect(result.stdout).toBe("");
  }, 60_000);

  test("reports an unknown outcome when the connection drops after the upload", async () => {
    const broker = stubBroker(600);
    const file = join(tempDir(), "uncertain.jsonl");
    writeFileSync(file, "upload already received", "utf8");
    const requests: Buffer[] = [];
    let doorServer: (typeof servers)[number];
    const door = frontDoor(broker, servers, async (request) => {
      requests.push(Buffer.from(await request.arrayBuffer()));
      // Drop the active connection after receiving the body, before sending any response.
      doorServer.stop(true);
      servers.splice(servers.indexOf(doorServer), 1);
      return new Response();
    });
    doorServer = servers[servers.length - 1];

    const result = await runImport(
      { url: door.url, files: [{ path: "/sessions/uncertain.jsonl", file, mtimeMs: 42 }] },
      broker.url
    );

    expect(requests).toHaveLength(1);
    const newline = requests[0].indexOf(0x0a);

    expect(newline).toBeGreaterThan(0);
    expect(requests[0].subarray(newline + 1)).toEqual(Buffer.from("upload already received"));
    expect(result.code).not.toBe(0);
    expect(result.stderr).toContain("TRANSPORT_ERROR");
    expect(result.stderr).toMatch(/outcome.*unknown|unknown.*outcome/is);
    expect(result.stdout).toBe("");
  }, 60_000);

  test("trades the signed-in person's identity and uses their box key", async () => {
    const broker = stubBroker(600);
    const trades: URLSearchParams[] = [];
    // Record the exchange before forwarding it to the broker used by the proof-checking door.
    const proxy = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      async fetch(request) {
        const body = await request.text();
        const path = new URL(request.url).pathname;
        if (path === "/v1/oauth/token") trades.push(new URLSearchParams(body));
        return fetch(`${broker.url}${path}`, {
          method: request.method,
          headers: request.headers,
          ...(request.method === "GET" || request.method === "HEAD" ? {} : { body }),
        });
      },
    });
    servers.push(proxy);
    const person = "ada@example.com";
    const clientId = "example-device-client";
    const issuer = await stubIssuer({ clientId, person });
    servers.push(issuer);
    const signIn = await signedIn(person, { client_id: clientId });
    const directory = tempDir();
    const signins = join(directory, "signins");
    await writeSignIn(signins, signIn);
    const secret = join(directory, "client-secret");
    writeFileSync(secret, `secret-${crypto.randomUUID()}\n`, { mode: 0o600 });
    const file = join(directory, "person.jsonl");
    writeFileSync(file, "person's session", "utf8");
    const answer = {
      files: [
        { path: "/sessions/person.jsonl", storedBytes: 16, sha256: sha256("person's session") },
      ],
    };
    let requests = 0;
    const door = frontDoor(broker, servers, async (request) => {
      requests++;
      await request.arrayBuffer();
      return Response.json(answer);
    });

    const result = await runImport(
      { url: door.url, files: [{ path: "/sessions/person.jsonl", file, mtimeMs: 42 }] },
      `http://127.0.0.1:${proxy.port}`,
      {
        AGENT_SECRETS_SIGNIN_DIR: signins,
        AGENT_SECRETS_SIGNIN_ISSUER: issuer.url,
        AGENT_SECRETS_SIGNIN_CLIENT_ID: clientId,
        AGENT_SECRETS_SIGNIN_CLIENT_SECRET_FILE: secret,
      }
    );

    expect(result.code).toBe(0);
    expect(JSON.parse(result.stdout)).toEqual(answer);
    expect(requests).toBe(1);
    expect(trades).toHaveLength(1);
    expect(trades[0].get("subject_token_type")).toBe(SUBJECT_TOKEN_TYPE_PERSON);
    expect(trades[0].get("subject_token")).toBe(issuer.idTokens[0]);
    expect(broker.state.minted.map((token) => token.jkt)).toEqual([signIn.thumbprint]);
  }, 60_000);
});
