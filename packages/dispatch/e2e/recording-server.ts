import { readFileSync } from "node:fs";
import { createServer } from "node:http";

export interface RecordedRequest {
  readonly method: string;
  readonly path: string;
  readonly time: number;
}

/** A loopback-only site serving synthetic fixtures and recording request metadata. */
export async function startRecordingServer(
  { expectedMarker }: { expectedMarker?: string } = {}
): Promise<{
  origin: string;
  paths(): readonly string[];
  requests(): readonly RecordedRequest[];
  markerWasWritten(): boolean;
  stop(): Promise<void>;
}> {
  const seen: RecordedRequest[] = [];
  let markerWritten = false;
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
    if (path === "/form" && request.method === "POST") {
      let body = "";
      let tooLong = false;
      request.setEncoding("utf8");
      request.on("data", (chunk: string) => {
        if (body.length + chunk.length > 1_024) tooLong = true;
        else body += chunk;
      });
      request.on("end", () => {
        if (!tooLong && expectedMarker !== undefined) {
          markerWritten ||= new URLSearchParams(body).get("marker") === expectedMarker;
        }
        response.writeHead(204);
        response.end();
      });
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
    markerWasWritten: () => markerWritten,
    stop: () => {
      const stopped = Promise.withResolvers<void>();
      server.close((error) => (error === undefined ? stopped.resolve() : stopped.reject(error)));
      return stopped.promise;
    },
  };
}
