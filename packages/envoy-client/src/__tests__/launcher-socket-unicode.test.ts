import { afterEach, expect, test } from "bun:test";
import { createServer, type Socket } from "node:net";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { LauncherSocket } from "../launcher-client";

const makeDirectory = temporaryDirectories("launcher-socket-unicode");

let server: ReturnType<typeof createServer> | undefined;
let socket: LauncherSocket | undefined;

afterEach(() => {
  socket?.destroy();
  socket = undefined;
  server?.close();
  server = undefined;
});

test("invalid JSON with a surrogate pair at the 200-unit boundary is clipped without splitting the pair", async () => {
  const dir = makeDirectory();
  const socketPath = join(dir, "test.sock");
  const connections: Socket[] = [];
  const received = Promise.withResolvers<string>();

  server = createServer((conn) => {
    connections.push(conn);
    let buf = "";
    conn.setEncoding("utf8");
    conn.on("data", (chunk: string) => {
      buf += chunk;
      const end = buf.indexOf("\n");
      if (end >= 0) received.resolve(buf.slice(0, end));
    });
    conn.on("close", () => {
      const idx = connections.indexOf(conn);
      if (idx >= 0) connections.splice(idx, 1);
    });
  });
  server.listen(socketPath);

  const errorSeen = Promise.withResolvers<Error>();
  socket = new LauncherSocket(socketPath, {
    onError: (e) => errorSeen.resolve(e),
  });
  socket.connect();

  const p = socket.send({ v: 1, id: "bad", kind: "agent" });
  await received.promise;

  const body = `${"x".repeat(199)}${String.fromCodePoint(0x1f600)}z`;
  connections[0]?.write(`${body}\n`);

  await expect(p).rejects.toThrow();
  const err = await errorSeen.promise;
  expect(err.message).toContain("invalid JSON");
  expect(err.message).not.toMatch(/[\uD800-\uDFFF]/u);
  expect(err.message).toContain("x".repeat(199));
  expect(err.message).not.toContain(String.fromCodePoint(0x1f600));
});
