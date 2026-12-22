// packages/envoy-client/src/__tests__/task-order-worker.ts
//
// A worker for the rows of dispatch-proxy.test.ts that pin the order of Bun's tasks that
// `HeldWhileQueued` (dispatch-proxy.ts) rests on. The parent sends it a role and a
// SharedArrayBuffer of two cells, and holds its own thread in `Atomics.wait` on the second cell
// while this thread acts, so the parent's event loop runs nothing until the worker's part is done.
//
// "post": it posts the parent "ready", then, once the parent stores 1 in cell 0, posts the parent
// "posted" and stores 1 in cell 1. A worker's messages reach the parent through one task per worker
// that runs every message waiting, those that arrive while it runs among them, up to 1024
// (`drainInbox` in Bun 1.4.4's src/jsc/bindings/webcore/WorkerMessagingProxy.cpp), so a row that
// needs a task posted at a known point uses a worker of its own for each; once cell 1 holds 1, that
// worker's task is posted.
//
// "serve": it answers the parent's fetches of `/a` and `/b` from a server on loopback and posts
// the parent the server's port. `/a` is 9 bytes, of which it writes the first 3; `/b` is 100, of
// which it writes the first 10. At the parent's next message it writes 3 more bytes of `/a`, ends
// `/b`, and once the fetch has closed `/b` in turn, writes the last 3 bytes of `/a` and ends it.
// Once the fetch has closed `/a` too, it fetches `/c` from its own server, and stores 1 in cell 1
// when that request arrives: Bun's HTTP thread, which every fetch of the process shares, starts a
// request only between two whole passes of its loop (`drain_events` in src/http/HTTPThread.rs), so
// by then the pass that closed `/a` has also handed on `/a`'s end.

import { createServer, type Socket } from "node:net";

/** What the parent sends to start the worker. */
interface Start {
  readonly role: "post" | "serve";
  readonly cells: SharedArrayBuffer;
}

const ASKED = 0;
const DONE = 1;

function post(cells: Int32Array): void {
  self.postMessage("ready");
  Atomics.wait(cells, ASKED, 0);
  self.postMessage("posted");
  Atomics.store(cells, DONE, 1);
  Atomics.notify(cells, DONE);
}

/** Resolves once `socket` has read the other side's end of the connection, or has closed. */
function endRead(socket: Socket): Promise<void> {
  const { promise, resolve } = Promise.withResolvers<void>();
  socket.once("end", () => resolve());
  socket.once("close", () => resolve());
  return promise;
}

function serve(cells: Int32Array): void {
  const head = (length: number): string =>
    `HTTP/1.1 200 OK\r\nContent-Type: text/plain\r\nContent-Length: ${length}\r\nConnection: close\r\n\r\n`;
  const asked = new Map<string, { readonly socket: Socket; readonly ended: Promise<void> }>();
  const bothAsked = Promise.withResolvers<void>();
  const go = Promise.withResolvers<void>();
  self.onmessage = () => go.resolve();
  const server = createServer((socket) => {
    socket.on("error", () => undefined);
    const ended = endRead(socket);
    let request = "";
    let answered = false;
    socket.on("data", (chunk: Buffer) => {
      request += chunk.toString("latin1");
      if (answered || !request.includes("\r\n\r\n")) return;
      answered = true;
      const target = request.split(" ")[1] ?? "";
      if (target === "/c") {
        socket.end("HTTP/1.1 204 No Content\r\nConnection: close\r\n\r\n");
        Atomics.store(cells, DONE, 1);
        Atomics.notify(cells, DONE);
        return;
      }
      socket.write(target === "/a" ? `${head(9)}aaa` : `${head(100)}[{"key":"D`);
      asked.set(target, { socket, ended });
      if (asked.has("/a") && asked.has("/b")) bothAsked.resolve();
    });
  });
  server.listen(0, "127.0.0.1", () => {
    const address = server.address();
    const port = address !== null && typeof address === "object" ? address.port : 0;
    self.postMessage({ port });
    void (async () => {
      await bothAsked.promise;
      await go.promise;
      const a = asked.get("/a");
      const b = asked.get("/b");
      if (a === undefined || b === undefined) return;
      a.socket.write("bbb");
      b.socket.end();
      await b.ended;
      a.socket.end("ccc");
      await a.ended;
      await fetch(`http://127.0.0.1:${port}/c`).then(
        (answer) => answer.arrayBuffer(),
        () => undefined
      );
      server.close();
    })().catch(() => server.close());
  });
}

self.onmessage = (event: MessageEvent<Start>) => {
  const cells = new Int32Array(event.data.cells);
  if (event.data.role === "post") post(cells);
  else serve(cells);
};
