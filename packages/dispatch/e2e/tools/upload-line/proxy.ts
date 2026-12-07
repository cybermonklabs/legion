/** `bun e2e/tools/upload-line/proxy.ts --to=<host>:<port> --rate=<bytes/s> [--stop-after=<bytes>]
 *  [--host=<address>]`: the slow line of the upload line, a TCP proxy in front of a real Dispatch,
 *  which INFRA-5478's check `k-e2e` puts each upload through.
 *
 *  For each connection it takes, it opens one to `--to` and forwards the client's bytes there at
 *  `--rate`, a step of `kit.ts` at a time, reading no more of the client's bytes than it has
 *  forwarded, so what a client hands its connection ahead of the line waits in the connection's
 *  buffers. What comes back is forwarded as it comes: the line is slow one way, as an upload's is.
 *  `--stop-after=<bytes>` is a line that stops: once a connection has forwarded that many of its
 *  client's bytes it forwards no more and reads no more of them, and holds both ends open. A held
 *  connection hears no close from its client, since it reads nothing more from it; both ends close
 *  when the proxy stops. A caller of `startProxy` moves the stop of the connections the proxy
 *  takes from then on with `stopEach` (`run-e2e.ts` stops the line between its two rounds).
 *
 *  It listens on `--host` (127.0.0.1 by default) at a port the kernel chooses, and prints
 *  `upload-line proxy: listening <host>:<port> -> <to>`, then one JSON line for each connection
 *  when it stops forwarding and when it closes (`ConnectionRecord`), until it is stopped with
 *  SIGINT or SIGTERM. Its unit rows are e2e/__tests__/upload-line-proxy.test.ts. */
import { connect, createServer, type Socket } from "node:net";
import { parseArgs } from "node:util";

import { Line, type Mutable, stepBytes, wholeArgument } from "./kit";

export interface ProxyOptions {
  readonly to: { readonly host: string; readonly port: number };
  /** Bytes a second it forwards each connection's client bytes at. */
  readonly rate: number;
  /** Client bytes of each connection after which it forwards no more of them. */
  readonly stopAfter?: number | undefined;
  readonly host?: string | undefined;
  /** Called with a connection when it stops forwarding, and when it closes. */
  readonly onRecord?: ((connection: ConnectionRecord) => void) | undefined;
}

/** The count of a connection's forwarded client bytes at which `megabyteAt` is taken: no request
 *  but an upload's carries as much (`run-e2e.ts` reads a connection past it as an upload's). */
export const MEGABYTE = 1 << 20;

/** One connection the proxy took: its number, when it opened, how many of its client's bytes it
 *  forwarded, when the `MEGABYTE`th of them went and when the last of them went, when it stopped
 *  forwarding at `stopAfter`, how many bytes went back, and when it closed. Times are epoch
 *  milliseconds. */
export interface ConnectionRecord {
  readonly connection: number;
  readonly openedAt: number;
  readonly forwarded: number;
  readonly megabyteAt: number | null;
  readonly lastForwardAt: number | null;
  readonly stoppedAt: number | null;
  readonly returned: number;
  readonly closedAt: number | null;
}

export interface LineProxy {
  readonly host: string;
  readonly port: number;
  /** Every connection it took, in the order they opened. */
  readonly connections: readonly ConnectionRecord[];
  /** Stops each connection the proxy takes from now on after `bytes` of its client's bytes, or
   *  none of them where `bytes` is undefined; a connection it holds already keeps its own stop. */
  stopEach(bytes: number | undefined): void;
  /** Stops it: every connection it still holds is closed. */
  close(): Promise<void>;
}

/** Resolves once `socket` can take more, at once where it can now. */
function drained(socket: Socket, wrote: boolean): Promise<void> {
  if (wrote || socket.destroyed) return Promise.resolve();
  const { promise, resolve } = Promise.withResolvers<void>();
  const done = () => {
    socket.off("drain", done);
    socket.off("close", done);
    resolve();
  };
  socket.once("drain", done);
  socket.once("close", done);
  return promise;
}

export async function startProxy(options: ProxyOptions): Promise<LineProxy> {
  const { rate, to, onRecord } = options;
  let stopEach = options.stopAfter;
  const step = stepBytes(rate);
  const connections: Mutable<ConnectionRecord>[] = [];
  const sockets = new Set<Socket>();

  const server = createServer((client) => {
    const stopAfter = stopEach;
    const record: Mutable<ConnectionRecord> = {
      connection: connections.length + 1,
      openedAt: Date.now(),
      forwarded: 0,
      megabyteAt: null,
      lastForwardAt: null,
      stoppedAt: null,
      returned: 0,
      closedAt: null,
    };
    connections.push(record);
    const upstream = connect(to.port, to.host);
    sockets.add(client);
    sockets.add(upstream);
    const closed = (): void => {
      client.destroy();
      upstream.destroy();
      sockets.delete(client);
      sockets.delete(upstream);
      if (record.closedAt !== null) return;
      record.closedAt = Date.now();
      onRecord?.({ ...record });
    };
    for (const socket of [client, upstream]) {
      socket.on("error", closed);
      socket.on("close", closed);
    }
    upstream.on("data", (chunk: Buffer) => {
      record.returned += chunk.length;
      client.write(chunk);
    });
    upstream.on("end", () => client.end());

    // The client's bytes, one chunk at a time: the client is paused while a chunk goes out at the
    // line's pace, so the next is read only once this one has been forwarded.
    const line = new Line(rate);
    let carried = Promise.resolve();
    const forward = async (chunk: Buffer): Promise<void> => {
      for (let at = 0; at < chunk.length; ) {
        const left =
          stopAfter === undefined ? Number.POSITIVE_INFINITY : stopAfter - record.forwarded;
        if (left <= 0) {
          record.stoppedAt = Date.now();
          onRecord?.({ ...record });
          return;
        }
        const bytes = Math.min(step, chunk.length - at, left);
        await line.take(bytes);
        if (upstream.destroyed) return;
        const wrote = upstream.write(chunk.subarray(at, at + bytes));
        record.forwarded += bytes;
        record.lastForwardAt = Date.now();
        if (record.megabyteAt === null && record.forwarded >= MEGABYTE) {
          record.megabyteAt = record.lastForwardAt;
        }
        at += bytes;
        await drained(upstream, wrote);
      }
      if (stopAfter !== undefined && record.forwarded >= stopAfter) {
        record.stoppedAt = Date.now();
        onRecord?.({ ...record });
        return;
      }
      client.resume();
    };
    client.on("data", (chunk: Buffer) => {
      client.pause();
      carried = carried.then(() => forward(chunk));
    });
    client.on("end", () => {
      carried = carried.then(() => {
        upstream.end();
      });
    });
  });

  const { promise: listening, resolve: listened, reject: refused } = Promise.withResolvers<void>();
  server.once("error", refused);
  server.listen(0, options.host ?? "127.0.0.1", () => listened());
  await listening;
  const address = server.address();
  if (address === null || typeof address === "string") throw new Error("the proxy has no port");

  return {
    host: address.address,
    port: address.port,
    connections,
    stopEach(bytes) {
      stopEach = bytes;
    },
    async close() {
      const { promise, resolve } = Promise.withResolvers<void>();
      server.close(() => resolve());
      for (const socket of sockets) socket.destroy();
      await promise;
    },
  };
}

const usage =
  "usage: bun e2e/tools/upload-line/proxy.ts --to=<host>:<port> --rate=<bytes/s> " +
  "[--stop-after=<bytes>] [--host=<address>]";

/** The command line's options, or the usage and exit 2. */
function readArguments(): ProxyOptions {
  try {
    const { values } = parseArgs({
      options: {
        to: { type: "string" },
        rate: { type: "string" },
        "stop-after": { type: "string" },
        host: { type: "string" },
      },
      strict: true,
    });
    const to = /^(.+):(\d+)$/.exec(values.to ?? "");
    if (to === null) throw new Error(`--to takes <host>:<port>, not ${values.to ?? "nothing"}`);
    const stopAfter = values["stop-after"];
    return {
      to: { host: to[1], port: wholeArgument("to", to[2]) },
      rate: wholeArgument("rate", values.rate),
      stopAfter: stopAfter === undefined ? undefined : wholeArgument("stop-after", stopAfter),
      host: values.host,
    };
  } catch (error) {
    console.error(`${error instanceof Error ? error.message : error}\n${usage}`);
    process.exit(2);
  }
}

if (import.meta.main) {
  const options = readArguments();
  const proxy = await startProxy({
    ...options,
    onRecord: (connection) => console.log(JSON.stringify(connection)),
  });
  console.log(
    `upload-line proxy: listening ${proxy.host}:${proxy.port} -> ${options.to.host}:${options.to.port}`
  );
  for (const signal of ["SIGINT", "SIGTERM"] as const) {
    process.once(signal, () => void proxy.close().then(() => process.exit(0)));
  }
}
