import { createServer, type Socket } from "node:net";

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
