import { expect, test } from "bun:test";
import { once } from "node:events";
import { mkdirSync } from "node:fs";
import { connect, createServer, type Socket } from "node:net";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { socketPathRefusal, socketRoot } from "@legion/test-fixtures/socket-root";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

import { socketUrl } from "../harness-postgres";
import { rowLimit, runBounded } from "./bounded-subprocess";

/** The directory the socket row's upstream listens in, under the row's own: its space and `+`
 *  are what `socketUrl` must encode and the relay must decode back to the path. */
const socketDirectory = "socket +dir";
/** The upstream's socket file in it, which the row's URL names with its own `port`. */
const upstreamSocket = ".s.PGSQL.5433";
/** The rows' directory goes under TMPDIR when the upstream's socket path fits there and under /tmp
 *  otherwise, which says so (`socketRoot`): `socketUrl` refuses a path past the 107 bytes a socket
 *  path holds on Linux, as Postgres does (`socketPathRefusal`), and a directory holding a comma,
 *  and a TMPDIR can be long or hold one. The maker names a directory <prefix>-XXXXXX. */
const prefix = "pg-relay";
const scratch = temporaryDirectories(prefix, {
  root: socketRoot("pg-notify-relay.test.ts's upstream socket", (root) =>
    root.includes(",")
      ? `${root} holds a comma, which socketUrl refuses`
      : socketPathRefusal(join(root, `${prefix}-XXXXXX`, socketDirectory, upstreamSocket))
  ),
});
const relayScript = fileURLToPath(new URL("../pg-notify-relay.ts", import.meta.url));

type ReadBytes = (length: number) => Promise<Buffer>;

interface Relay {
  readonly port: number;
  control(path: string, method?: string): Promise<unknown>;
  stop(): Promise<void>;
}

/** Reads the stream as bytes, not chunks: neither TCP nor unix sockets keep write boundaries. */
function bytes(socket: Socket): ReadBytes {
  let pending = Buffer.alloc(0);
  let changed = Promise.withResolvers<void>();
  let failure: Error | undefined;
  socket.on("data", (chunk: Buffer) => {
    pending = Buffer.concat([pending, chunk]);
    changed.resolve();
    changed = Promise.withResolvers<void>();
  });
  socket.on("error", (error) => {
    failure = error;
    changed.resolve();
  });
  socket.on("close", () => {
    failure ??= new Error("the socket closed before the expected bytes arrived");
    changed.resolve();
  });
  return async (length: number): Promise<Buffer> => {
    while (pending.length < length) {
      if (failure !== undefined) throw failure;
      await changed.promise;
    }
    const read = pending.subarray(0, length);
    pending = pending.subarray(length);
    return read;
  };
}

/** A complete server message: type, length including itself, and its body. */
function message(type: string, body: Buffer): Buffer {
  const header = Buffer.alloc(5);
  header.write(type);
  header.writeInt32BE(body.length + 4, 1);
  return Buffer.concat([header, body]);
}

async function startRelay(database: string, home: string): Promise<Relay> {
  const child = Bun.spawn([process.execPath, relayScript], {
    env: {
      PATH: process.env.PATH ?? "",
      HOME: home,
      TMPDIR: tmpdir(),
      BUN_RUNTIME_TRANSPILER_CACHE_PATH: "0",
      DATABASE_URL: database,
    },
    stdin: "ignore",
    stderr: "inherit",
    stdout: "pipe",
  });
  try {
    const reader = child.stdout.getReader();
    let output = "";
    let match: RegExpExecArray | null = null;
    try {
      const decoder = new TextDecoder();
      while (match === null) {
        const { done, value } = await reader.read();
        if (done) throw new Error(`the relay exited before it listened: ${output}`);
        output += decoder.decode(value, { stream: true });
        match = /pg notify relay on 127\.0\.0\.1:(\d+)/.exec(output);
      }
    } finally {
      reader.releaseLock();
    }
    const port = Number(match[1]);
    return {
      port,
      async control(path: string, method = "GET") {
        const response = await fetch(`http://127.0.0.1:${port}${path}`, { method });
        expect(response.status).toBe(200);
        return response.json();
      },
      async stop() {
        child.kill();
        await child.exited;
      },
    };
  } catch (error) {
    child.kill();
    await child.exited;
    throw error;
  }
}

for (const transport of ["socket", "tcp"] as const) {
  test(
    `relays ${transport} traffic and withholds only notifications in blackout`,
    async () => {
      const work = scratch();
      const directory = join(work, socketDirectory);
      mkdirSync(directory);
      const incoming = Promise.withResolvers<{ socket: Socket; read: ReadBytes }>();
      const upstream = createServer((socket) => incoming.resolve({ socket, read: bytes(socket) }));
      if (transport === "socket") upstream.listen(join(directory, upstreamSocket));
      else upstream.listen(0, "127.0.0.1");
      await once(upstream, "listening");
      const address = upstream.address();
      const port = typeof address === "object" && address !== null ? address.port : 0;
      const database =
        transport === "socket"
          ? `${socketUrl("user:not-a-secret%40password", "test%20database", directory)}&po%72t=5433`
          : `postgres://user:not-a-secret%40password@127.0.0.1:${port}/test%20database`;
      let relay: Relay | undefined;
      let client: Socket | undefined;
      let server: Socket | undefined;
      try {
        relay = await startRelay(database, work);
        client = connect(relay.port, "127.0.0.1");
        const read = bytes(client);
        await once(client, "connect");
        // Encryption requests never go upstream. The connection continues with the same startup.
        const encryption = Buffer.alloc(8);
        encryption.writeInt32BE(8);
        encryption.writeInt32BE(80877103, 4);
        client.write(encryption);
        expect(await read(1)).toEqual(Buffer.from("N"));
        const startup = Buffer.from("0000000800030000", "hex");
        client.write(startup);
        const accepted = await incoming.promise;
        server = accepted.socket;
        expect(await accepted.read(startup.length)).toEqual(startup);

        const notification = message("A", Buffer.from("0000000174657374007061796c6f616400", "hex"));
        const ready = message("Z", Buffer.from("I"));
        const command = message("C", Buffer.from("SELECT 1\0"));
        server.write(Buffer.concat([notification, ready]));
        expect(await read(notification.length + ready.length)).toEqual(
          Buffer.concat([notification, ready])
        );
        expect(await relay.control("/stats")).toEqual({
          blackout: false,
          dropped: 0,
          forwarded: 1,
        });

        expect(await relay.control("/blackout/on", "POST")).toEqual({
          blackout: true,
          dropped: 0,
          forwarded: 1,
        });
        // Split a message across writes, then coalesce its tail with other messages: only A goes.
        server.write(notification.subarray(0, 3));
        server.write(Buffer.concat([notification.subarray(3), command, ready]));
        expect(await read(command.length + ready.length)).toEqual(Buffer.concat([command, ready]));
        expect(await relay.control("/stats")).toEqual({ blackout: true, dropped: 1, forwarded: 1 });

        // Query traffic still reaches Postgres while its notifications are withheld.
        const query = message("Q", Buffer.from("select 1\0"));
        client.write(query);
        expect(await accepted.read(query.length)).toEqual(query);
        await relay.control("/blackout/off", "POST");
        server.write(Buffer.concat([notification, ready]));
        expect(await read(notification.length + ready.length)).toEqual(
          Buffer.concat([notification, ready])
        );
        expect(await relay.control("/stats")).toEqual({
          blackout: false,
          dropped: 1,
          forwarded: 2,
        });
      } finally {
        client?.destroy();
        server?.destroy();
        await relay?.stop();
        const closed = Promise.withResolvers<void>();
        upstream.close(() => closed.resolve());
        await closed.promise;
      }
    },
    rowLimit("short")
  );
}

test(
  "the relay refuses an unusable upstream before listening, without printing credentials",
  async () => {
    const url = "postgres://user:not-a-secret-canary@/database?port=5432";
    const run = await runBounded({
      argv: [process.execPath, relayScript],
      bound: "short",
      env: { DATABASE_URL: url, BUN_RUNTIME_TRANSPILER_CACHE_PATH: "0" },
      from: import.meta.url,
    });
    expect(run.code).not.toBe(0);
    expect(run.stdout).toBe("");
    expect(run.stderr).toContain("names no host");
    expect(run.stderr).not.toContain("not-a-secret-canary");
    expect(run.stderr).not.toContain(url);
  },
  rowLimit("short")
);
