import { readFileSync } from "node:fs";
import { createServer } from "node:http";

export interface RecordedRequest {
  readonly method: string;
  readonly path: string;
  readonly time: number;
}

/** A loopback-only site serving synthetic fixtures and recording request metadata. */
export async function startRecordingServer(): Promise<{
  origin: string;
  paths(): readonly string[];
  requests(): readonly RecordedRequest[];
  markerWasWritten(): boolean;
  setVersion(path: string, body: Uint8Array, headers: Record<string, string>): void;
  setVersionDisposition(disposition: "attachment" | "inline"): void;
  stop(): Promise<void>;
}> {
  const seen: RecordedRequest[] = [];
  let markerWritten = false;
  let version:
    | { path: string; body: Uint8Array; headers: Record<string, string>; disposition: string }
    | undefined;
  const linkBody = readFileSync(
    new URL("./fixtures/file-kinds/link-control.html", import.meta.url)
  );
  const server = createServer((request, response) => {
    const path = request.url ?? "/";
    seen.push({ method: request.method ?? "", path, time: Date.now() });
    response.setHeader("Access-Control-Allow-Origin", "*");
    response.setHeader("Cache-Control", "no-store");
    if (version !== undefined && path === version.path && request.method === "GET") {
      response.sendDate = false;
      for (const [name, value] of Object.entries(version.headers)) response.setHeader(name, value);
      response.setHeader("Content-Disposition", version.disposition);
      response.writeHead(200);
      response.end(version.body);
      return;
    }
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
      markerWritten = true;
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
    setVersion: (path, body, headers) => {
      version = {
        path,
        body,
        headers,
        disposition: headers["content-disposition"] ?? "attachment",
      };
    },
    setVersionDisposition: (disposition) => {
      if (version === undefined) throw new Error("the synthetic version is not configured");
      version.disposition = disposition;
    },
    stop: () => {
      const stopped = Promise.withResolvers<void>();
      server.close((error) => (error === undefined ? stopped.resolve() : stopped.reject(error)));
      return stopped.promise;
    },
  };
}
