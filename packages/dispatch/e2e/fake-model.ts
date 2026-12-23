import { harnessPorts } from "./harness-ports";

type FakeModelProtocol = "anthropic" | "chat";

interface FakeModelReply {
  readonly text?: string;
  readonly status?: number;
  readonly delayMs?: number;
  readonly held?: boolean;
  readonly heldAfter?: number;
  readonly releaseKey?: string;
  readonly chunkMs?: number;
}

export interface FakeModelRule {
  readonly model?: string;
  readonly contains?: string;
  readonly once?: boolean;
  readonly reply: FakeModelReply;
}

export interface FakeModelRequest {
  readonly protocol: FakeModelProtocol;
  readonly path: string;
  readonly query: string;
  readonly model: string;
  readonly text: string;
  readonly stream: boolean;
  readonly body: unknown;
  readonly receivedAt: number;
  releasedAt?: number;
  answeredAt?: number;
  firstPieceAt?: number;
  status?: number;
  answer?: string;
}

export interface FakeModelRequests {
  readonly requests: readonly FakeModelRequest[];
}

interface WireRequest {
  readonly model?: string;
  readonly stream?: boolean;
  readonly system?: unknown;
  readonly messages?: readonly { readonly content?: unknown }[];
  readonly stream_options?: { readonly include_usage?: boolean };
}

const unscripted = "the stand-in model has no reply scripted for this request";

interface KeyedHold {
  readonly ready: PromiseWithResolvers<boolean>;
  readonly release: PromiseWithResolvers<void>;
  reached: boolean;
}

interface FakeModelState {
  rules: FakeModelRule[];
  requests: FakeModelRequest[];
  held: (() => void)[];
  keyed: Map<string, KeyedHold>;
}

function emptyState(): FakeModelState {
  return { held: [], keyed: new Map(), requests: [], rules: [] };
}

function releaseHeld(): number {
  const held = state.held.splice(0);
  for (const release of held) release();
  return held.length;
}

function holdReply(key?: string): Promise<void> {
  if (key !== undefined) {
    const hold = state.keyed.get(key);
    if (hold === undefined || hold.reached) throw new Error(`model hold ${key} is not armed`);
    hold.reached = true;
    hold.ready.resolve(true);
    return hold.release.promise;
  }
  const { promise, resolve } = Promise.withResolvers<void>();
  state.held.push(resolve);
  return promise;
}

function clearKeyedHolds(): void {
  for (const hold of state.keyed.values()) {
    hold.ready.resolve(false);
    hold.release.resolve();
  }
  state.keyed.clear();
}

async function releaseKeyedHold(key: string, signal: AbortSignal): Promise<Response> {
  const hold = state.keyed.get(key);
  if (hold === undefined) return new Response(`model hold ${key} is not armed`, { status: 409 });
  const cancelled = Promise.withResolvers<false>();
  const abort = () => cancelled.resolve(false);
  signal.addEventListener("abort", abort, { once: true });
  try {
    const ready = !signal.aborted && (await Promise.race([hold.ready.promise, cancelled.promise]));
    if (!ready || signal.aborted || state.keyed.get(key) !== hold) {
      return new Response(`model hold ${key} ended before release`, { status: 409 });
    }
    state.keyed.delete(key);
    hold.release.resolve();
    return Response.json({ released: 1 });
  } finally {
    signal.removeEventListener("abort", abort);
  }
}

let state = emptyState();

function textsOf(content: unknown): string[] {
  if (typeof content === "string") return [content];
  if (Array.isArray(content)) return content.flatMap(textsOf);
  if (typeof content === "object" && content !== null) {
    const part = content as { readonly text?: unknown; readonly content?: unknown };
    return typeof part.text === "string" ? [part.text] : textsOf(part.content);
  }
  return [];
}

function tokens(text: string): number {
  return Math.max(Math.floor([...text].length / 4), 1);
}

function answer(request: FakeModelRequest): FakeModelReply | undefined {
  const index = state.rules.findIndex(
    (rule) =>
      (rule.model === undefined || rule.model === request.model) &&
      (rule.contains === undefined || request.text.includes(rule.contains))
  );
  if (index === -1) return undefined;
  const rule = state.rules[index];
  if (rule.once) state.rules.splice(index, 1);
  return rule.reply;
}

function isRule(value: unknown): value is FakeModelRule {
  if (typeof value !== "object" || value === null) return false;
  const rule = value as Record<string, unknown>;
  return (
    typeof rule.reply === "object" &&
    rule.reply !== null &&
    (rule.model === undefined || typeof rule.model === "string") &&
    (rule.contains === undefined || typeof rule.contains === "string") &&
    (rule.once === undefined || typeof rule.once === "boolean")
  );
}

function event(name: string | undefined, data: unknown): string {
  return `${name === undefined ? "" : `event: ${name}\n`}data: ${JSON.stringify(data)}\n\n`;
}

function errorResponse(protocol: FakeModelProtocol, status: number, message: string): Response {
  const body =
    protocol === "anthropic"
      ? { error: { message, type: "api_error" }, type: "error" }
      : { error: { message, type: "server_error" } };
  return Response.json(body, { status });
}

const eventStream = {
  headers: { "Cache-Control": "no-cache", "Content-Type": "text/event-stream" },
};

const pieceCharacters = 20;

function piecesOf(text: string, { chunkMs, heldAfter }: FakeModelReply): string[] {
  if (heldAfter !== undefined) {
    if (heldAfter <= 0 || heldAfter >= text.length) {
      throw new Error("a held model stream must split the reply into two nonempty pieces");
    }
    return [text.slice(0, heldAfter), text.slice(heldAfter)];
  }
  if (!chunkMs) return [text];
  const characters = [...text];
  const pieces: string[] = [];
  for (let at = 0; at < characters.length || pieces.length === 0; at += pieceCharacters) {
    pieces.push(characters.slice(at, at + pieceCharacters).join(""));
  }
  return pieces;
}

function eventStreamResponse(
  request: FakeModelRequest,
  head: string,
  pieces: readonly string[],
  tail: string,
  { chunkMs, heldAfter, releaseKey }: FakeModelReply
): Response {
  if (!chunkMs && heldAfter === undefined) {
    return new Response(head + pieces.join("") + tail, eventStream);
  }
  const held = heldAfter === undefined ? undefined : holdReply(releaseKey);
  const encoder = new TextEncoder();
  let sent = 0;
  const body = new ReadableStream<Uint8Array>({
    async pull(controller) {
      if (sent === 0) request.firstPieceAt = Date.now();
      else if (held !== undefined) await held;
      else if (chunkMs) await Bun.sleep(chunkMs);
      const last = sent === pieces.length - 1;
      controller.enqueue(
        encoder.encode(`${sent === 0 ? head : ""}${pieces[sent]}${last ? tail : ""}`)
      );
      sent += 1;
      if (last) controller.close();
    },
  });
  return new Response(body, eventStream);
}

function anthropicResponse(request: FakeModelRequest, reply: FakeModelReply): Response {
  const text = reply.text ?? "";
  const usage = { input_tokens: tokens(request.text), output_tokens: tokens(text) };
  const message = {
    id: "msg_standin",
    model: request.model,
    role: "assistant",
    stop_sequence: null,
    type: "message",
  };
  if (!request.stream) {
    return Response.json({
      ...message,
      content: [{ text, type: "text" }],
      stop_reason: "end_turn",
      usage,
    });
  }
  return eventStreamResponse(
    request,
    event("message_start", {
      message: {
        ...message,
        content: [],
        stop_reason: null,
        usage: { input_tokens: usage.input_tokens, output_tokens: 0 },
      },
      type: "message_start",
    }) +
      event("content_block_start", {
        content_block: { text: "", type: "text" },
        index: 0,
        type: "content_block_start",
      }),
    piecesOf(text, reply).map((piece) =>
      event("content_block_delta", {
        delta: { text: piece, type: "text_delta" },
        index: 0,
        type: "content_block_delta",
      })
    ),
    event("content_block_stop", { index: 0, type: "content_block_stop" }) +
      event("message_delta", {
        delta: { stop_reason: "end_turn", stop_sequence: null },
        type: "message_delta",
        usage,
      }) +
      event("message_stop", { type: "message_stop" }),
    reply
  );
}

function chatResponse(
  request: FakeModelRequest,
  reply: FakeModelReply,
  includeUsage: boolean
): Response {
  const text = reply.text ?? "";
  const usage = {
    completion_tokens: tokens(text),
    prompt_tokens: tokens(request.text),
    total_tokens: tokens(request.text) + tokens(text),
  };
  if (!request.stream) {
    return Response.json({
      choices: [{ finish_reason: "stop", index: 0, message: { content: text, role: "assistant" } }],
      created: 1,
      id: "chatcmpl-standin",
      model: request.model,
      object: "chat.completion",
      usage,
    });
  }
  const chunk = (choices: unknown[], chunkUsage: unknown) =>
    event(undefined, {
      choices,
      created: 1,
      id: "chatcmpl-standin",
      model: request.model,
      object: "chat.completion.chunk",
      usage: chunkUsage,
    });
  return eventStreamResponse(
    request,
    "",
    piecesOf(text, reply).map((piece, i) =>
      chunk(
        [
          {
            delta: i === 0 ? { content: piece, role: "assistant" } : { content: piece },
            finish_reason: null,
            index: 0,
          },
        ],
        null
      )
    ),
    chunk([{ delta: {}, finish_reason: "stop", index: 0 }], null) +
      (includeUsage ? chunk([], usage) : "") +
      "data: [DONE]\n\n",
    reply
  );
}

async function serveModel(
  protocol: FakeModelProtocol,
  url: URL,
  incoming: Request
): Promise<Response> {
  let wire: WireRequest;
  try {
    wire = (await incoming.json()) as WireRequest;
  } catch (error) {
    return errorResponse(protocol, 400, `the request is no JSON object: ${String(error)}`);
  }
  const request: FakeModelRequest = {
    body: wire,
    model: wire.model ?? "",
    path: url.pathname,
    protocol,
    query: url.search.replace(/^\?/, ""),
    receivedAt: Date.now(),
    stream: wire.stream === true,
    text: [
      ...textsOf(wire.system),
      ...(wire.messages ?? []).flatMap((message) => textsOf(message.content)),
    ].join("\n"),
  };
  state.requests.push(request);
  const reply = answer(request);
  if (reply?.delayMs) await Bun.sleep(reply.delayMs);
  if (reply?.held) {
    await holdReply(reply.releaseKey);
    request.releasedAt = Date.now();
  }
  let response: Response;
  if (reply === undefined) {
    response = errorResponse(protocol, 500, unscripted);
  } else if (reply.status !== undefined && reply.status !== 200) {
    response = errorResponse(protocol, reply.status, reply.text ?? "");
  } else if (protocol === "anthropic") {
    response = anthropicResponse(request, reply);
  } else {
    response = chatResponse(request, reply, wire.stream_options?.include_usage === true);
  }
  const recorded = response.clone().text();
  if (request.stream && (reply?.chunkMs || reply?.heldAfter !== undefined)) {
    void recorded.then((text) => {
      request.answer = text;
    });
  } else {
    request.answer = await recorded;
  }
  request.answeredAt = Date.now();
  request.status = response.status;
  return response;
}

const server = Bun.serve({
  hostname: "127.0.0.1",
  port: harnessPorts().fakeModel.port,
  async fetch(request) {
    const url = new URL(request.url);
    if (request.method === "POST" && url.pathname === "/v1/messages") {
      return serveModel("anthropic", url, request);
    }
    if (request.method === "POST" && url.pathname.endsWith("/chat/completions")) {
      return serveModel("chat", url, request);
    }
    if (request.method === "GET" && url.pathname === "/__fixture/requests") {
      const body: FakeModelRequests = { requests: state.requests };
      return Response.json(body);
    }
    if (request.method === "PUT" && url.pathname === "/__fixture/rules") {
      const rules: unknown = await request.json();
      if (!Array.isArray(rules) || !rules.every(isRule)) {
        return Response.json(
          { message: "the rules are an array of {model?, contains?, once?, reply}" },
          { status: 400 }
        );
      }
      const keyed = new Map<string, KeyedHold>();
      for (const { reply } of rules) {
        const key = reply.releaseKey;
        if (key === undefined) continue;
        const headerHeld = reply.held === true;
        const tailHeld = reply.heldAfter !== undefined;
        if (typeof key !== "string" || keyed.has(key) || headerHeld === tailHeld) {
          return new Response("each model release key must name one held reply", { status: 400 });
        }
        keyed.set(key, {
          reached: false,
          ready: Promise.withResolvers<boolean>(),
          release: Promise.withResolvers<void>(),
        });
      }
      clearKeyedHolds();
      state = { ...state, keyed, rules: [...rules] };
      return Response.json({ ok: true });
    }
    if (request.method === "PUT" && url.pathname === "/__fixture/requests") {
      state = { ...state, requests: [] };
      return Response.json({ ok: true });
    }
    if (request.method === "PUT" && url.pathname === "/__fixture/release") {
      const key = url.searchParams.get("key");
      if (key !== null) return releaseKeyedHold(key, request.signal);
      return Response.json({ released: releaseHeld() });
    }
    if (request.method === "PUT" && url.pathname === "/__fixture/reset") {
      releaseHeld();
      clearKeyedHolds();
      state = emptyState();
      return Response.json({ ok: true });
    }
    if (url.pathname === "/healthz") return Response.json({ ok: true });
    return Response.json({ message: "not found" }, { status: 404 });
  },
});

console.log(`fake model listener on 127.0.0.1:${server.port}`);
