import { readFileSync } from "node:fs";
import { createServer } from "node:http";

export interface RecordedRequest {
  readonly method: string;
  readonly path: string;
  readonly time: number;
}

/** A loopback-only site serving a synthetic library and recording the requested paths. */
export async function startRecordingServer(): Promise<{
  origin: string;
  paths(): readonly string[];
  requests(): readonly RecordedRequest[];
  stop(): Promise<void>;
}> {
  const seen: RecordedRequest[] = [];
  const linkBody = readFileSync(
    new URL("./fixtures/file-kinds/link-control.html", import.meta.url)
  );
  const server = createServer((request, response) => {
    const path = request.url ?? "/";
    seen.push({ method: request.method ?? "", path, time: Date.now() });
    response.setHeader("Access-Control-Allow-Origin", "*");
    if (path === "/lib.js") {
      response.writeHead(200, { "Content-Type": "text/javascript" });
      response.end('document.getElementById("library").textContent = "Library loaded";');
      return;
    }
    if (path === "/link") {
      response.writeHead(200, { "Content-Type": "text/html; charset=utf-8" });
      response.end(linkBody);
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
    paths: () => seen.map((entry) => entry.path),
    requests: () => seen,
    stop: () => {
      const stopped = Promise.withResolvers<void>();
      server.close((error) => (error === undefined ? stopped.resolve() : stopped.reject(error)));
      return stopped.promise;
    },
  };
}
