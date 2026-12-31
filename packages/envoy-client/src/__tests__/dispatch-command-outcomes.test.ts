import { afterEach, describe, expect, test } from "bun:test";
import { writeFileSync } from "node:fs";
import { type AddressInfo, createServer, type Socket } from "node:net";
import * as path from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { bearerCredential } from "../bearer";
import { executeDispatchTool } from "../dispatch-execute";
import {
  DispatchServiceError,
  DispatchUnreachableError,
  type DispatchWriteRetry,
  DispatchWriteUnsettledError,
  writeOutcomeUnknown,
} from "../dispatch-http";

const makeDirectory = temporaryDirectories("dispatch-command-outcomes");

type Reply =
  | { readonly status: number; readonly json: unknown }
  | { readonly status: number; readonly html: string }
  | { readonly status: number; readonly cut: string }
  | "drop";

async function stubDispatch(options: {
  readonly keyed: boolean;
  readonly reply: (request: string) => Reply;
}) {
  const requests: string[] = [];
  const keys: string[] = [];
  const sockets = new Set<Socket>();
  const server = createServer((socket) => {
    sockets.add(socket);
    socket.on("error", () => {});
    socket.on("close", () => sockets.delete(socket));
    let received = Buffer.alloc(0);
    let read = false;
    socket.on("data", (data: Buffer) => {
      if (read) return;
      received = Buffer.concat([received, data]);
      const end = received.indexOf("\r\n\r\n");
      if (end === -1) return;
      const lines = received.subarray(0, end).toString("latin1").split("\r\n");
      const header = (name: string): string | undefined =>
        lines
          .find((line) => line.toLowerCase().startsWith(`${name}:`))
          ?.slice(name.length + 1)
          .trim();
      if (received.length - (end + 4) < Number(header("content-length") ?? 0)) return;
      read = true;
      const [method, target] = (lines[0] ?? "").split(" ");
      const pathname = (target ?? "").split("?")[0];
      const request = `${method} ${pathname}`;
      requests.push(request);
      keys.push(header("idempotency-key") ?? "");
      const reply = options.reply(request);
      if (reply === "drop") {
        socket.destroy();
        return;
      }
      if ("cut" in reply) {
        answerCut(socket, reply.status, reply.cut);
        return;
      }
      const key = options.keyed ? header("idempotency-key") : undefined;
      if ("json" in reply) answer(socket, reply.status, reply.json, key);
      else answer(socket, reply.status, reply.html, key, "text/html");
    });
  });
  const { promise: listening, resolve } = Promise.withResolvers<void>();
  server.listen(0, "127.0.0.1", resolve);
  await listening;
  const { port } = server.address() as AddressInfo;
  return {
    url: `http://127.0.0.1:${port}`,
    requests,
    keys,
    close(): void {
      for (const socket of sockets) socket.destroy();
      server.close();
    },
  };
}

const REASONS: Readonly<Record<number, string>> = {
  200: "OK",
  201: "Created",
  409: "Conflict",
  500: "Internal Server Error",
  502: "Bad Gateway",
};

function answer(
  socket: Socket,
  status: number,
  body: unknown,
  key?: string,
  type = "application/json"
): void {
  const text = typeof body === "string" ? body : JSON.stringify(body);
  socket.end(
    `HTTP/1.1 ${status} ${REASONS[status] ?? "Status"}\r\n` +
      `Content-Type: ${type}\r\n` +
      (key === undefined ? "" : `Idempotency-Key: ${key}\r\n`) +
      `Content-Length: ${Buffer.byteLength(text)}\r\nConnection: close\r\n\r\n${text}`
  );
}

function answerCut(socket: Socket, status: number, part: string): void {
  socket.write(
    `HTTP/1.1 ${status} ${REASONS[status] ?? "Status"}\r\n` +
      "Content-Type: application/json\r\n" +
      `Content-Length: ${Buffer.byteLength(part) + 64}\r\nConnection: close\r\n\r\n${part}`,
    () => socket.destroy()
  );
}

const writeRetry: DispatchWriteRetry = {
  pausesMs: [10, 10],
  withinMs: 10_000,
  queueFullWithinMs: 10_000,
  silenceMs: 10_000,
  inFlightPauseMs: 10,
  inFlightWithinMs: 10_000,
  runPauseMs: 10,
  runWithinMs: 0,
};

async function failed(
  url: string,
  tool: string,
  args: Record<string, unknown>,
  cwd = "/workspace"
): Promise<Error> {
  return executeDispatchTool({
    tool,
    args,
    cwd,
    host: "omp",
    sessionId: "session-1",
    config: { url, credential: bearerCredential("secret") },
    env: {},
    exec: async (file, argv) => {
      throw new Error(`unexpected command: ${file} ${argv.join(" ")}`);
    },
    writeRetry,
  }).then(
    () => {
      throw new Error("expected the command to fail");
    },
    (error: unknown) => {
      if (!(error instanceof Error)) throw error;
      return error;
    }
  );
}

const UPLOAD = "POST /api/v2/issues/DSP-1/artifacts";
const ROUND_TRIP = "POST /api/v2/markdown-round-trips";
const ASK = "5a660655-04ad-4ce0-8a9b-93dd03c412b7";
const ASK_READ = `GET /api/v1/asks/${ASK}`;
const FOLLOW = `PUT /api/v2/asks/${ASK}/followers/session-1`;
const COMMENT = "2f0c7c1e-6f0b-4b8e-9b55-0d4e7f1a2b3c";
const FOLLOW_THREAD = `PUT /api/v2/comments/${COMMENT}/followers/session-1`;
const RELEASE = "DELETE /api/v1/issues/DSP-1/claim";
const API_ROUTE = "/api/v1/issues/DSP-1/comments";
const internal: Reply = { status: 500, json: { code: "INTERNAL", error: "the write failed" } };
const closed: Reply = { status: 409, json: { code: "ISSUE_CLOSED", error: "DSP-1 is closed" } };
const cutSuccess: Reply = { status: 201, cut: '{"id":"5a66' };
const cutFailure: Reply = { status: 500, cut: '{"code":"INTERNAL","er' };

describe("Dispatch command outcomes on a real connection", () => {
  const opened: { close(): void }[] = [];
  const dispatchOn = async (keyed: boolean, reply: (request: string) => Reply) => {
    const made = await stubDispatch({ keyed, reply });
    opened.push(made);
    return made;
  };
  afterEach(() => {
    for (const made of opened.splice(0)) made.close();
  });

  const upload = (url: string) => {
    const cwd = makeDirectory();
    writeFileSync(path.join(cwd, "notes.txt"), "the notes\n");
    return failed(
      url,
      "dispatch_artifact",
      { issue: "DSP-1", name: "notes.txt", path: "notes.txt", force: true },
      cwd
    );
  };
  const follow = (url: string) => failed(url, "dispatch_follow", { ask: ASK });
  const followThread = (url: string) => failed(url, "dispatch_follow", { comment: COMMENT });
  const release = (url: string) => failed(url, "dispatch_claim", { issue: "DSP-1", release: true });
  const askRead: Reply = {
    status: 200,
    json: { ask: { id: ASK, issue_key: "DSP-1" }, replies: [], edits: [], followers: [] },
  };
  const api = (url: string, method: string) =>
    failed(url, "dispatch_api", {
      path: API_ROUTE,
      method,
      ...(method === "DELETE" ? {} : { body: '{"body":"Shipped."}' }),
    });

  test.each([
    { cause: "a dropped connection", keyed: true, reply: "drop" as Reply },
    { cause: "a 500", keyed: true, reply: internal },
    { cause: "a 500 with no key carried back", keyed: false, reply: internal },
  ])("a keyed upload retries $cause under its one key and ends unsettled", async (row) => {
    const dispatch = await dispatchOn(row.keyed, () => row.reply);

    const error = await upload(dispatch.url);

    expect(dispatch.requests.length).toBeGreaterThan(1);
    expect(new Set(dispatch.requests)).toEqual(new Set([UPLOAD]));
    expect(dispatch.keys[0]).not.toBe("");
    expect(new Set(dispatch.keys)).toEqual(new Set([dispatch.keys[0] as string]));
    expect(error).toBeInstanceOf(DispatchWriteUnsettledError);
    expect(error).toMatchObject({ key: dispatch.keys[0] });
    if (row.reply !== "drop") {
      expect((error as DispatchWriteUnsettledError).last).toMatchObject({
        code: "INTERNAL",
        status: 500,
      });
    }
  });

  test("a refused upload is not retried", async () => {
    const dispatch = await dispatchOn(true, () => closed);

    const error = await upload(dispatch.url);

    expect(dispatch.requests).toEqual([UPLOAD]);
    expect(error).toBeInstanceOf(DispatchServiceError);
    expect(error).toMatchObject({ code: "ISSUE_CLOSED", status: 409 });
    expect(writeOutcomeUnknown(error)).toBe(false);
  });

  test.each([
    { cause: "a dropped connection", reply: "drop" as Reply },
    { cause: "a 500", reply: internal },
    { cause: "a gateway's 502", reply: { status: 502, html: "<html>Bad Gateway</html>" } as Reply },
  ])("a round trip failed by $cause prevents the upload", async (row) => {
    const dispatch = await dispatchOn(true, () => row.reply);

    const error = await failed(dispatch.url, "dispatch_artifact", {
      issue: "DSP-1",
      name: "notes.md",
      content: "# Notes\n",
      force: true,
    });

    expect(dispatch.requests.length).toBeGreaterThan(1);
    expect(new Set(dispatch.requests)).toEqual(new Set([ROUND_TRIP]));
    expect(writeOutcomeUnknown(error)).toBe(false);
  });

  test.each([
    { cause: "a dropped connection", reply: "drop" as Reply },
    { cause: "a 500", reply: internal },
  ])("a keyed PUT is retried after $cause under its one key", async (row) => {
    const dispatch = await dispatchOn(true, (request) =>
      request === ASK_READ ? askRead : row.reply
    );

    const error = await follow(dispatch.url);

    const [read, ...sends] = dispatch.requests;
    const [noKey, key, ...repeats] = dispatch.keys;
    expect([read, noKey]).toEqual([ASK_READ, ""]);
    expect(new Set(sends)).toEqual(new Set([FOLLOW]));
    expect(key).not.toBe("");
    expect(repeats.length).toBeGreaterThan(0);
    expect(new Set(repeats)).toEqual(new Set([key as string]));
    expect(error).toBeInstanceOf(DispatchWriteUnsettledError);
    expect(error).toMatchObject({ key });
  });

  test.each([
    { cause: "a dropped connection", reply: "drop" as Reply },
    { cause: "a 500", reply: internal },
  ])("a follow of a thread after $cause is sent again under its key", async (row) => {
    const dispatch = await dispatchOn(true, () => row.reply);

    const error = await followThread(dispatch.url);

    expect(dispatch.requests.length).toBeGreaterThan(1);
    expect(new Set(dispatch.requests)).toEqual(new Set([FOLLOW_THREAD]));
    const [key] = dispatch.keys;
    expect(key).not.toBe("");
    expect(new Set(dispatch.keys)).toEqual(new Set([key as string]));
    expect(error).toBeInstanceOf(DispatchWriteUnsettledError);
    expect(error).toMatchObject({ key });
  });

  test.each([
    { cause: "a dropped connection", reply: "drop" as Reply },
    { cause: "a 500", reply: internal },
  ])("an uncertain unkeyed DELETE after $cause is not retried", async (row) => {
    const dispatch = await dispatchOn(true, () => row.reply);

    const error = await release(dispatch.url);

    expect(dispatch.requests).toEqual([RELEASE]);
    expect(dispatch.keys).toEqual([""]);
    expect(error).toBeInstanceOf(DispatchWriteUnsettledError);
    expect(error).toMatchObject({ key: undefined });
  });

  test("a refused PUT is not retried", async () => {
    const dispatch = await dispatchOn(true, (request) => (request === ASK_READ ? askRead : closed));

    const error = await follow(dispatch.url);

    expect(dispatch.requests).toEqual([ASK_READ, FOLLOW]);
    expect(error).toBeInstanceOf(DispatchServiceError);
    expect(error).toMatchObject({ code: "ISSUE_CLOSED", status: 409 });
    expect(writeOutcomeUnknown(error)).toBe(false);
  });

  for (const method of ["POST", "PATCH", "PUT", "DELETE"]) {
    test.each([
      { cause: "a dropped connection", reply: "drop" as Reply },
      { cause: "a 500", reply: internal },
    ])(`dispatch api's ${method} after $cause ends unsettled without retry`, async (row) => {
      const dispatch = await dispatchOn(false, () => row.reply);

      const error = await api(dispatch.url, method);

      expect(dispatch.requests).toEqual([`${method} ${API_ROUTE}`]);
      expect(dispatch.keys).toEqual([""]);
      expect(error).toBeInstanceOf(DispatchWriteUnsettledError);
      expect(error).toMatchObject({ key: undefined });
    });
  }

  test("dispatch api's refused write is not retried", async () => {
    const dispatch = await dispatchOn(false, () => closed);

    const error = await api(dispatch.url, "POST");

    expect(dispatch.requests).toEqual([`POST ${API_ROUTE}`]);
    expect(error).toBeInstanceOf(DispatchServiceError);
    expect(error).toMatchObject({ code: "ISSUE_CLOSED", status: 409 });
    expect(writeOutcomeUnknown(error)).toBe(false);
  });

  test("dispatch api's failed GET is not an uncertain write", async () => {
    const dispatch = await dispatchOn(false, () => internal);

    const error = await failed(dispatch.url, "dispatch_api", { path: API_ROUTE });

    expect(dispatch.requests).toEqual([`GET ${API_ROUTE}`]);
    expect(error).toBeInstanceOf(DispatchServiceError);
    expect(error).toMatchObject({ code: "INTERNAL", status: 500 });
  });

  test("a dropped prerequisite read prevents the PUT", async () => {
    const dispatch = await dispatchOn(true, () => "drop");

    const error = await follow(dispatch.url);

    expect(dispatch.requests).toEqual([ASK_READ, ASK_READ]);
    expect(error).toBeInstanceOf(DispatchUnreachableError);
    expect(writeOutcomeUnknown(error)).toBe(false);
  });

  test.each([
    { status: 201, reply: cutSuccess },
    { status: 500, reply: cutFailure },
  ])("dispatch api's POST with a broken $status body ends unsettled without retry", async (row) => {
    const dispatch = await dispatchOn(false, () => row.reply);

    const error = await api(dispatch.url, "POST");

    expect(dispatch.requests).toEqual([`POST ${API_ROUTE}`]);
    expect(error).toBeInstanceOf(DispatchWriteUnsettledError);
    expect(error).toMatchObject({ key: undefined });
  });

  test.each([200, 500])(
    "dispatch api's GET with a broken %i body is not an uncertain write",
    async (status) => {
      const dispatch = await dispatchOn(false, () => ({ status, cut: '{"id":"5a66' }));

      const error = await failed(dispatch.url, "dispatch_api", { path: API_ROUTE });

      expect(dispatch.requests).toEqual([`GET ${API_ROUTE}`, `GET ${API_ROUTE}`]);
      expect(error).not.toBeInstanceOf(DispatchWriteUnsettledError);
    }
  );

  test("an unkeyed DELETE with a broken success body ends unsettled without retry", async () => {
    const dispatch = await dispatchOn(true, () => ({ status: 200, cut: '{"key":"DS' }));

    const error = await release(dispatch.url);

    expect(dispatch.requests).toEqual([RELEASE]);
    expect(error).toBeInstanceOf(DispatchWriteUnsettledError);
    expect(error).toMatchObject({ key: undefined });
  });

  test("a broken prerequisite read prevents the PUT", async () => {
    const dispatch = await dispatchOn(true, (request) =>
      request === ASK_READ ? { status: 200, cut: '{"ask":{"id":"5a66' } : closed
    );

    const error = await follow(dispatch.url);

    expect(dispatch.requests).toEqual([ASK_READ, ASK_READ]);
    expect(error).not.toBeInstanceOf(DispatchWriteUnsettledError);
  });
});
