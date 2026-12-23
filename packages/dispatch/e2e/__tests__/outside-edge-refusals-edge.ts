import { type AddressInfo, createServer, type Socket } from "node:net";
import { type Serving, serveFakeHost } from "./fake-host-server";

export interface Route {
  host: string;
  method?: string;
  path: string;
  prefix?: boolean;
  status: number;
  marker?: string;
  body: string;
}

export interface Edge {
  routes: Route[];
  notFound: string;
}

export interface Seen {
  method: string;
  host: string | null;
  path: string;
  contentLength: string | null;
}

const headEnd = Buffer.from("\r\n\r\n");

function route(
  { routes, notFound }: Edge,
  request: Seen
): Pick<Route, "status" | "marker" | "body"> {
  const taken = routes.find(
    (each) =>
      each.host === request.host &&
      (each.method === undefined || each.method === request.method) &&
      (each.prefix === true ? request.path.startsWith(each.path) : request.path === each.path)
  );
  return taken ?? { status: 404, body: notFound };
}

function answerOn(socket: Socket, edge: Edge, seen: Seen[]): void {
  let read = Buffer.alloc(0);
  let answered = false;
  socket.on("error", () => {});
  socket.on("data", (chunk: Buffer) => {
    if (answered) return;
    read = Buffer.concat([read, chunk]);
    const end = read.indexOf(headEnd);
    if (end < 0) return;
    const [requestLine = "", ...lines] = read.subarray(0, end).toString("latin1").split("\r\n");
    const headers = new Map(
      lines.map((line) => {
        const colon = line.indexOf(":");
        return [line.slice(0, colon).trim().toLowerCase(), line.slice(colon + 1).trim()] as const;
      })
    );
    const contentLength = headers.get("content-length") ?? null;
    if (read.length < end + headEnd.length + Number(contentLength ?? 0)) return;
    answered = true;
    const [method = "", target = ""] = requestLine.split(" ");
    const request: Seen = {
      method,
      host: headers.get("host") ?? null,
      path: target.split("?")[0] ?? "",
      contentLength,
    };
    seen.push(request);
    const { status, marker, body } = route(edge, request);
    const content = Buffer.from(body);
    const head = [
      `HTTP/1.1 ${status} Stand-in`,
      ...(marker === undefined ? [] : [`X-Outside-Edge-Backend: ${marker}`]),
      `Content-Length: ${content.length}`,
      "Connection: close",
      "",
      "",
    ].join("\r\n");
    socket.end(Buffer.concat([Buffer.from(head, "latin1"), content]));
  });
}

async function serveEdge(edge: Edge): Promise<Serving<Seen>> {
  const seen: Seen[] = [];
  const server = createServer((socket) => answerOn(socket, edge, seen));
  const listening = Promise.withResolvers<void>();
  server.listen(0, "127.0.0.1", listening.resolve);
  await listening.promise;
  return { port: (server.address() as AddressInfo).port, seen };
}

if (import.meta.main) await serveFakeHost(serveEdge);
