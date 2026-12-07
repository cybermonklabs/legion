/** `bun e2e/tools/upload-line/stand-in.ts --rate=<bytes/s> [--stop-after=<bytes>] [--route=404]
 *  [--web-dist=<dir> --reads=<har>] [--host=<address>]`: the stand-in Dispatch of the upload line,
 *  which INFRA-5478's check `k-forced` runs both clients against (`run-matrix.ts` starts it for
 *  each case, through `startStandIn`).
 *
 *  It reads the body of each keyed upload (`POST /api/v{1,2}/issues/{key}/artifacts` under an
 *  `Idempotency-Key`) at `--rate` and at no other pace, a step of `kit.ts` at a time, so what a
 *  client hands its connection ahead of that waits in the connection's buffers, as it does ahead
 *  of a slow line; once it has the whole body it answers 201 with the route's own answer
 *  (`routeAnswer`), naming the key back. `GET /api/v{1,2}/request-keys/{key}/received` answers as
 *  Dispatch's route does (`getRequestKeyReceived`, packages/envoy/internal/dispatch/api/
 *  request_key_received.go): `{received, length}`, how much of the newest body under the key it
 *  has read and that body's `Content-Length` (-1 for none), while it reads one, and
 *  `404 KEY_NOT_RECEIVING` before, after and under any other key. It has no logins, so it answers
 *  every caller, where Dispatch answers only the key's own login.
 *
 *  `--stop-after=<bytes>` is a line that stops: it reads no more of each body once it has read
 *  that many bytes of it, and holds the request unanswered until the client cuts it. `--route=404`
 *  is a Dispatch without the route: the route answers the router's `404 NOT_FOUND`.
 *
 *  `--web-dist` serves that built web app (`packages/dispatch/web/dist` of the tree under test) as
 *  the Go router serves it, every path that names no file of it answered with `index.html`, and
 *  `--reads` a recording of the stubbed layer (`e2e/__recordings__/`, packages/dispatch/e2e/stub/
 *  README.md): each request the recording holds is answered as it was recorded, by method, path
 *  and query, so the page of the issue the recording read loads. It answers the build poll
 *  (`GET /api/v1/dashboard/builds`) with the build it serves and the live socket (`/ws/live`)
 *  from the contract fixtures, as the stubbed layer does (`e2e/stub/stub-test.ts`); any other
 *  request under `/api` or `/auth` is answered 404.
 *
 *  It listens on `--host` (127.0.0.1 by default) at a port the kernel chooses, and prints
 *  `upload-line stand-in: listening <url>`, then one JSON line for each body once it has ended
 *  (`BodyRecord`), until it is stopped with SIGINT or SIGTERM. Its unit rows are
 *  e2e/__tests__/upload-line-stand-in.test.ts. */
import { readFileSync, statSync } from "node:fs";
import { join, resolve } from "node:path";
import { parseArgs } from "node:util";

import { IDEMPOTENCY_KEY_HEADER } from "@legion/contracts/dispatch-api-constants";
import { IDEMPOTENCY_KEY_PATTERN } from "@legion/contracts/dispatch-api-limits";
import { routeAnswer } from "@legion/envoy-client/test/route-answers";

import { isLiveSocketUrl } from "../../live-socket-watch";
import { answerTo, type LiveClientFrame } from "../../stub/live-frames";
import type { Har } from "../../stub/recording";
import { Line, type Mutable, RECEIVED_PATH, stepBytes, UPLOAD_NAME, wholeArgument } from "./kit";

const UPLOAD_PATH = /^\/api\/v[12]\/issues\/([^/]+)\/artifacts$/;
const BUILDS_PATH = "/api/v1/dashboard/builds";
const API_PATH = /^\/(api|auth)(\/|$)/;

/** What the route does: count as Dispatch does, or answer as a Dispatch without it. */
export type ReceivedRoute = "count" | "404";

export interface StandInOptions {
  /** Bytes a second it reads each keyed body at. */
  readonly rate: number;
  /** Bytes of each body after which it reads no more of it. */
  readonly stopAfter?: number | undefined;
  readonly route?: ReceivedRoute | undefined;
  /** The built web app it serves. */
  readonly webDist?: string | undefined;
  /** The recording of the stubbed layer whose answers it serves. */
  readonly reads?: string | undefined;
  readonly host?: string | undefined;
  /** Called with each body once it has ended. */
  readonly onEnded?: ((body: BodyRecord) => void) | undefined;
}

/** One keyed body the stand-in read: its key and path, its `Content-Length` (-1 for none), when it
 *  began, how much of it was read and when the last of that was, and when and how it ended. Times
 *  are epoch milliseconds, so a driver in another process on the machine reads them on its own
 *  clock. */
export interface BodyRecord {
  readonly key: string;
  readonly path: string;
  readonly length: number;
  readonly startedAt: number;
  readonly read: number;
  readonly lastReadAt: number | null;
  readonly endedAt: number | null;
  readonly ended: "answered" | "cut by the client" | "the stand-in stopped" | null;
}

/** One ask of the route: its key, when it came, the status it was answered and the count it was
 *  told, null for a refusal. */
export interface AskRecord {
  readonly key: string;
  readonly at: number;
  readonly status: number;
  readonly received: number | null;
}

export interface StandIn {
  readonly url: string;
  /** Every body it took, in the order they began. */
  readonly bodies: readonly BodyRecord[];
  readonly asks: readonly AskRecord[];
  /** Stops it: each body it still holds ends as stopped. */
  stop(): Promise<void>;
}

/** What one recorded request is answered with. */
interface Recorded {
  readonly status: number;
  readonly type: string;
  readonly body: string | Uint8Array<ArrayBuffer>;
}

function refusal(status: number, code: string, error: string): Response {
  return Response.json({ code, error }, { status });
}

/** The answers of the recording at `path`, by `<METHOD> <path><query>`. */
function recordedAnswers(path: string): Map<string, Recorded> {
  const har: Har = JSON.parse(readFileSync(path, "utf8"));
  if (!Array.isArray(har?.log?.entries)) throw new Error(`${path} is no HAR: it holds no entries`);
  const answers = new Map<string, Recorded>();
  for (const { request, response } of har.log.entries) {
    const url = new URL(request.url);
    const text = response.content.text ?? "";
    answers.set(`${request.method} ${url.pathname}${url.search}`, {
      status: response.status,
      type: response.content.mimeType ?? "application/json",
      body:
        response.content.encoding === "base64" ? new Uint8Array(Buffer.from(text, "base64")) : text,
    });
  }
  return answers;
}

/** The entry chunk `index.html` of `webDist` loads, which the build poll names. */
function entryChunk(webDist: string): string {
  const index = readFileSync(join(webDist, "index.html"), "utf8");
  const entry = /<script[^>]*\ssrc="(\/assets\/[^"]+)"/.exec(index)?.[1];
  if (entry === undefined) throw new Error(`${webDist}/index.html loads no /assets/ script`);
  return entry;
}

/** Resolves once `signal` aborts. */
function aborted(signal: AbortSignal): Promise<void> {
  const { promise, resolve: done } = Promise.withResolvers<void>();
  if (signal.aborted) done();
  else signal.addEventListener("abort", () => done(), { once: true });
  return promise;
}

export function startStandIn(options: StandInOptions): StandIn {
  const { rate, stopAfter, route = "count", webDist, onEnded } = options;
  const step = stepBytes(rate);
  const recorded =
    options.reads === undefined ? new Map<string, Recorded>() : recordedAnswers(options.reads);
  const entry = webDist === undefined ? undefined : entryChunk(webDist);
  const builds = entry === undefined ? undefined : { live: [entry], serving: entry };
  const bodies: Mutable<BodyRecord>[] = [];
  const asks: AskRecord[] = [];
  let stopping = false;

  const end = (body: Mutable<BodyRecord>, how: NonNullable<BodyRecord["ended"]>): void => {
    if (body.ended !== null) return;
    body.ended = stopping ? "the stand-in stopped" : how;
    body.endedAt = Date.now();
    onEnded?.({ ...body });
  };

  /** Reads `body`'s bytes off `request` at the line's rate; true once it holds all of them, false
   *  when the client cut the request first. A stop holds the request until the client cuts it. */
  const readPaced = async (request: Request, body: Mutable<BodyRecord>): Promise<boolean> => {
    const line = new Line(rate);
    const reader = request.body?.getReader();
    if (reader === undefined) return true;
    for (;;) {
      if (stopAfter !== undefined && body.read >= stopAfter) {
        await aborted(request.signal);
        return false;
      }
      // A read the client's cut ends with an error is a body that did not arrive whole.
      const chunk = await reader.read().catch(() => undefined);
      if (chunk === undefined) return false;
      if (chunk.done) {
        return !request.signal.aborted && (body.length < 0 || body.read === body.length);
      }
      for (let at = 0; at < chunk.value.length; ) {
        const left = stopAfter === undefined ? Number.POSITIVE_INFINITY : stopAfter - body.read;
        if (left <= 0) break;
        const bytes = Math.min(step, chunk.value.length - at, left);
        await line.take(bytes);
        if (request.signal.aborted) return false;
        body.read += bytes;
        body.lastReadAt = Date.now();
        at += bytes;
      }
    }
  };

  const upload = async (request: Request, path: string, issue: string): Promise<Response> => {
    const key = request.headers.get(IDEMPOTENCY_KEY_HEADER);
    if (key === null) return refusal(400, "KEY_REQUIRED", "an upload carries an Idempotency-Key");
    const declared = request.headers.get("content-length");
    const body: Mutable<BodyRecord> = {
      key,
      path,
      length: declared === null ? -1 : Number(declared),
      startedAt: Date.now(),
      read: 0,
      lastReadAt: null,
      endedAt: null,
      ended: null,
    };
    bodies.push(body);
    const cut = () => end(body, "cut by the client");
    request.signal.addEventListener("abort", cut, { once: true });
    try {
      if (!(await readPaced(request, body))) {
        cut();
        return refusal(400, "BODY_INCOMPLETE", "the upload's body ended before its length");
      }
      end(body, "answered");
      const answer = routeAnswer("POST /api/v1/issues/{key}/artifacts", {
        artifact: {
          id: crypto.randomUUID(),
          issue_key: issue,
          name: UPLOAD_NAME,
          slug: UPLOAD_NAME.replaceAll(".", "-"),
        },
        version: { number: 1 },
      });
      return Response.json(answer, { status: 201, headers: { [IDEMPOTENCY_KEY_HEADER]: key } });
    } finally {
      request.signal.removeEventListener("abort", cut);
    }
  };

  const received = (path: string, key: string): Response => {
    const ask = (answer: Response, count: number | null): Response => {
      asks.push({ key, at: Date.now(), status: answer.status, received: count });
      return answer;
    };
    if (route === "404") {
      return ask(refusal(404, "NOT_FOUND", `no route for GET ${path}`), null);
    }
    if (!IDEMPOTENCY_KEY_PATTERN.test(key)) {
      return ask(refusal(400, "KEY_INVALID", "the key is no Idempotency-Key"), null);
    }
    for (let index = bodies.length - 1; index >= 0; index--) {
      const body = bodies[index];
      if (body.key !== key || body.ended !== null) continue;
      return ask(Response.json({ received: body.read, length: body.length }), body.read);
    }
    return ask(
      refusal(
        404,
        "KEY_NOT_RECEIVING",
        "this Dispatch process is reading no body of yours under that key"
      ),
      null
    );
  };

  /** A file of the web app, or its `index.html` for a path that names none outside `/assets`. */
  const page = (path: string): Response => {
    if (webDist === undefined) return new Response("no web app is served here\n", { status: 404 });
    const file = resolve(webDist, `.${path}`);
    const found =
      file.startsWith(`${resolve(webDist)}/`) &&
      statSync(file, { throwIfNoEntry: false })?.isFile();
    if (found) return new Response(Bun.file(file));
    if (path.startsWith("/assets/")) return new Response("not found\n", { status: 404 });
    return new Response(Bun.file(join(webDist, "index.html")), {
      headers: { "cache-control": "no-cache" },
    });
  };

  const server = Bun.serve<undefined>({
    hostname: options.host ?? "127.0.0.1",
    port: 0,
    // A body this stand-in has stopped reading sends nothing until its client cuts it, and Bun's
    // default 10 s idle timeout would cut it first; the clients keep their own bounds.
    idleTimeout: 0,
    async fetch(request, served) {
      const url = new URL(request.url);
      const { pathname } = url;
      const uploading = UPLOAD_PATH.exec(pathname);
      if (uploading !== null && request.method === "POST") {
        return upload(request, pathname, decodeURIComponent(uploading[1]));
      }
      const asking = RECEIVED_PATH.exec(pathname);
      if (asking !== null && request.method === "GET") {
        return received(pathname, decodeURIComponent(asking[1]));
      }
      if (builds !== undefined && pathname === BUILDS_PATH) return Response.json(builds);
      if (webDist !== undefined && isLiveSocketUrl(url)) {
        return served.upgrade(request, { data: undefined })
          ? undefined
          : new Response("WebSocket upgrade failed", { status: 400 });
      }
      const answer = recorded.get(`${request.method} ${pathname}${url.search}`);
      if (answer !== undefined) {
        return new Response(answer.body, {
          status: answer.status,
          headers: { "content-type": answer.type },
        });
      }
      if (API_PATH.test(pathname)) {
        return refusal(
          404,
          "NOT_FOUND",
          `the stand-in holds no answer for ${request.method} ${pathname}`
        );
      }
      return page(pathname);
    },
    websocket: {
      message(socket, sent) {
        if (typeof sent !== "string") return;
        let frame: LiveClientFrame;
        try {
          frame = JSON.parse(sent);
        } catch {
          return;
        }
        const answer = answerTo(frame);
        if (answer !== undefined) socket.send(JSON.stringify(answer));
      },
    },
  });

  return {
    url: server.url.href,
    bodies,
    asks,
    async stop() {
      stopping = true;
      for (const body of bodies) end(body, "the stand-in stopped");
      await server.stop(true);
    },
  };
}

const usage =
  "usage: bun e2e/tools/upload-line/stand-in.ts --rate=<bytes/s> [--stop-after=<bytes>] " +
  "[--route=404] [--web-dist=<dir> --reads=<har>] [--host=<address>]";

/** The command line's options, or the usage and exit 2. */
function readArguments(): StandInOptions {
  try {
    const { values } = parseArgs({
      options: {
        rate: { type: "string" },
        "stop-after": { type: "string" },
        route: { type: "string" },
        "web-dist": { type: "string" },
        reads: { type: "string" },
        host: { type: "string" },
      },
      strict: true,
    });
    const route = values.route ?? "count";
    if (route !== "count" && route !== "404") throw new Error(`--route takes 404, not ${route}`);
    const stopAfter = values["stop-after"];
    return {
      rate: wholeArgument("rate", values.rate),
      stopAfter: stopAfter === undefined ? undefined : wholeArgument("stop-after", stopAfter),
      route,
      webDist: values["web-dist"],
      reads: values.reads,
      host: values.host,
    };
  } catch (error) {
    console.error(`${error instanceof Error ? error.message : error}\n${usage}`);
    process.exit(2);
  }
}

if (import.meta.main) {
  const standIn = startStandIn({
    ...readArguments(),
    onEnded: (body) => console.log(JSON.stringify(body)),
  });
  console.log(`upload-line stand-in: listening ${standIn.url}`);
  for (const signal of ["SIGINT", "SIGTERM"] as const) {
    process.once(signal, () => void standIn.stop().then(() => process.exit(0)));
  }
}
