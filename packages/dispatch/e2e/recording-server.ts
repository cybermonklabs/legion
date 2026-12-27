import { createServer } from "node:http";

/** A loopback-only site serving a synthetic library and recording the requested paths. */
export async function startRecordingServer(): Promise<{
  origin: string;
  paths(): readonly string[];
  stop(): Promise<void>;
}> {
  const seen: string[] = [];
  const server = createServer((request, response) => {
    const path = request.url ?? "/";
    seen.push(path);
    response.setHeader("Access-Control-Allow-Origin", "*");
    if (path === "/lib.js") {
      response.writeHead(200, { "Content-Type": "text/javascript" });
      response.end('document.getElementById("library").textContent = "Library loaded";');
      return;
    }
    if (path === "/control/tab" || path === "/control/top") {
      response.writeHead(200, { "Content-Type": "text/html" });
      response.end("<!doctype html><h1>Loopback destination</h1>");
      return;
    }
    response.writeHead(204);
    response.end();
  });
  const started = Promise.withResolvers<void>();
  server.once("error", started.reject);
  server.listen(0, "127.0.0.1", started.resolve);
  await started.promise;
  server.off("error", started.reject);
  const address = server.address();
  if (address === null || typeof address === "string") {
    server.close();
    throw new Error("recording server has no TCP address");
  }
  return {
    origin: `http://127.0.0.1:${address.port}`,
    paths: () => seen,
    stop: () => {
      const stopped = Promise.withResolvers<void>();
      server.close((error) => (error === undefined ? stopped.resolve() : stopped.reject(error)));
      return stopped.promise;
    },
  };
}
