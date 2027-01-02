import { randomUUID } from "node:crypto";
import { type Envelope, EnvelopeSchema } from "@legion/contracts";
import { brokerTokenFor, type TradedToken } from "@legion/envoy-client/broker-credential";

const BunWebSocket = WebSocket as unknown as new (
  url: string,
  options: { readonly headers: Record<string, string>; readonly protocols: string }
) => WebSocket;

const relaySubprotocol = "envoy-relay.v1";
const deliverPrefix = "notifications.envoy.deliver.";
const neverCarried = "agentstream.outside-e2e.frames";
const callMs = 15_000;
const maxSockets = 30;
const modelBodyLimit = 4 * 2 ** 20;

class Unreadable extends Error {}

const env: Parameters<typeof brokerTokenFor>[0] & Record<string, string | undefined> = process.env;

function required(name: string): string {
  const value = (env[name] ?? "").trim();
  if (value === "") throw new Unreadable(`${name} is unset`);
  return value;
}

const session = (): string => required("OUTSIDE_PROBE_SESSION");

let held: TradedToken | undefined;

async function token(fresh = false): Promise<TradedToken> {
  if (held !== undefined && !fresh && held.token.expiresAt.getTime() - Date.now() > 10_000) {
    return held;
  }
  try {
    held = await brokerTokenFor(env, session())(AbortSignal.timeout(callMs));
  } catch (error) {
    throw new Unreadable(
      `no broker token for session ${session()}: ${error instanceof Error ? error.message : String(error)}`
    );
  }
  return held;
}

async function headersFor(
  method: string,
  url: string,
  traded?: TradedToken
): Promise<Record<string, string>> {
  const { token: broker, key } = traded ?? (await token());
  return {
    Authorization: `DPoP ${broker.accessToken}`,
    DPoP: await key.proof({ method, url, accessToken: broker.accessToken }),
  };
}

interface Answer {
  readonly status: number;
  readonly body: unknown;
}

async function call(
  method: string,
  url: string,
  body?: unknown,
  traded?: TradedToken
): Promise<Answer> {
  const headers = await headersFor(method, url, traded);
  let response: Response;
  try {
    response = await fetch(url, {
      method,
      headers: body === undefined ? headers : { ...headers, "Content-Type": "application/json" },
      body: body === undefined ? undefined : JSON.stringify(body),
      signal: AbortSignal.timeout(callMs),
    });
  } catch (error) {
    throw new Unreadable(
      `${method} ${url} got no answer: ${error instanceof Error ? error.message : String(error)}`
    );
  }
  const text = await response.text();
  let parsed: unknown = text;
  try {
    parsed = JSON.parse(text);
  } catch {}
  return { status: response.status, body: parsed };
}

function flat(answer: Answer): { status: number; code: string | null; detail: string | null } {
  const at = (value: unknown, name: string): unknown =>
    typeof value === "object" && value !== null ? Reflect.get(value, name) : undefined;
  const error = at(answer.body, "error");
  const code = at(answer.body, "code") ?? at(error, "code") ?? at(answer.body, "reason");
  const words = at(error, "message") ?? error ?? at(answer.body, "message") ?? answer.body;
  return {
    status: answer.status,
    code: typeof code === "string" ? code : null,
    detail: typeof words === "string" ? words.slice(0, 300) : null,
  };
}

const listener = (path: string): string =>
  `${required("OUTSIDE_LISTENER_URL").replace(/\/+$/, "")}${path}`;
const dispatch = (path: string): string =>
  `${required("OUTSIDE_DISPATCH_URL").replace(/\/+$/, "")}${path}`;

const delivery = { consumer: true, epoch: randomUUID() } as const;

function subscribe(extra: readonly string[]): Promise<Answer> {
  return call("POST", listener("/v1/interests/subscribe"), {
    session_id: session(),
    dir: process.cwd(),
    title: "outside-e2e probe",
    topics: [`notifications.agent.${session()}`, ...extra],
    delivery,
  });
}

interface RelayFrame {
  readonly op: string;
  readonly sid?: number;
  readonly subject?: string;
  readonly reply?: string;
  readonly data?: string;
  readonly code?: string;
}

function frameOf(text: string): RelayFrame {
  let value: unknown;
  try {
    value = JSON.parse(text);
  } catch {
    return { op: "unreadable" };
  }
  if (typeof value !== "object" || value === null) return { op: "unreadable" };
  const stringField = (name: string): string | undefined => {
    const read: unknown = Reflect.get(value, name);
    return typeof read === "string" ? read : undefined;
  };
  const sid: unknown = Reflect.get(value, "sid");
  return {
    op: stringField("op") ?? "unreadable",
    sid: typeof sid === "number" ? sid : undefined,
    subject: stringField("subject"),
    reply: stringField("reply"),
    data: stringField("data"),
    code: stringField("code"),
  };
}

interface Relay {
  readonly socket: WebSocket;
  readonly frames: AsyncGenerator<RelayFrame>;
  readonly closed: Promise<{ readonly code: number; readonly at: number }>;
}

async function openRelay(traded?: TradedToken): Promise<Relay | { readonly status: number }> {
  const url = listener(`/v1/sessions/${encodeURIComponent(session())}/relay`);
  const plain = await fetch(url, {
    headers: await headersFor("GET", url, traded),
    signal: AbortSignal.timeout(callMs),
  }).catch((error: unknown) => {
    throw new Unreadable(
      `GET ${url} got no answer: ${error instanceof Error ? error.message : String(error)}`
    );
  });
  if (plain.status !== 400 && plain.status !== 426) return { status: plain.status };
  const socket = new BunWebSocket(url.replace(/^http/, "ws"), {
    headers: await headersFor("GET", url, traded),
    protocols: relaySubprotocol,
  });
  const queue: RelayFrame[] = [];
  let wake: (() => void) | undefined;
  const closed = Promise.withResolvers<{ readonly code: number; readonly at: number }>();
  socket.addEventListener("message", (event) => {
    queue.push(frameOf(String(event.data)));
    wake?.();
  });
  socket.addEventListener("close", (event) => {
    closed.resolve({ code: event.code, at: Date.now() });
    wake?.();
  });
  const opened = Promise.withResolvers<void>();
  socket.addEventListener("open", () => opened.resolve());
  socket.addEventListener("error", () =>
    opened.reject(new Unreadable(`the relay socket ${url} did not open`))
  );
  const timer = setTimeout(
    () => opened.reject(new Unreadable(`the relay socket ${url} did not open within ${callMs} ms`)),
    callMs
  );
  await Promise.race([opened.promise, closed.promise.then(() => opened.promise)]).finally(() =>
    clearTimeout(timer)
  );
  let ended = false;
  void closed.promise.then(() => {
    ended = true;
  });
  async function* frames(): AsyncGenerator<RelayFrame> {
    for (;;) {
      const next = queue.shift();
      if (next !== undefined) {
        yield next;
        continue;
      }
      if (ended) return;
      const { promise, resolve } = Promise.withResolvers<void>();
      wake = resolve;
      await promise;
    }
  }
  return { socket, frames: frames(), closed: closed.promise };
}

function send(relay: Relay, frame: RelayFrame): void {
  relay.socket.send(JSON.stringify(frame));
}

function receipt(relay: Relay, frame: RelayFrame): void {
  if (frame.reply !== undefined && frame.reply !== "") {
    send(relay, { op: "pub", subject: frame.reply, data: Buffer.from("done").toString("base64") });
  }
}

async function nextFrame(relay: Relay, ms: number): Promise<RelayFrame | undefined> {
  const timer = Promise.withResolvers<undefined>();
  const handle = setTimeout(() => timer.resolve(undefined), ms);
  const frame = await Promise.race([relay.frames.next().then((next) => next.value), timer.promise]);
  clearTimeout(handle);
  return frame ?? undefined;
}

async function ask(relay: Relay, subject: string): Promise<{ granted: boolean; code?: string }> {
  send(relay, { op: "sub", sid: 1, subject });
  send(relay, { op: "sub", sid: 2, subject: neverCarried });
  let first: string | undefined;
  for (;;) {
    const frame = await nextFrame(relay, callMs);
    if (frame === undefined) {
      throw new Unreadable(`the relay socket gave no answer to a sub of ${neverCarried}`);
    }
    if (frame.op === "err" && frame.sid === 1) first = frame.code ?? "";
    if (frame.op === "err" && frame.sid === 2) {
      return first === undefined ? { granted: true } : { granted: false, code: first };
    }
  }
}

function envelopeOf(frame: RelayFrame): Envelope | undefined {
  let value: unknown;
  try {
    value = JSON.parse(Buffer.from(frame.data ?? "", "base64").toString("utf8"));
  } catch {
    return undefined;
  }
  const parsed = EnvelopeSchema.safeParse(value);
  return parsed.success ? parsed.data : undefined;
}

function sendMessage(target: string, text: string): Promise<Answer> {
  return call("POST", listener("/v1/messages/send"), {
    source: "agent",
    source_session: session(),
    target_session: target,
    message: text,
    idempotency_key: randomUUID(),
  });
}

function print(value: unknown): void {
  process.stdout.write(`${JSON.stringify(value)}\n`);
}

async function foreignSession(): Promise<void> {
  const listenerUrl = (env.OUTSIDE_FOREIGN_LISTENER_URL ?? "").trim().replace(/\/+$/, "");
  if (listenerUrl === "") return;
  const project = (env.OUTSIDE_FOREIGN_PROJECT ?? "").trim();
  if (project === "") {
    throw new Unreadable(
      "OUTSIDE_FOREIGN_PROJECT is unset: the session outside the project needs a project of its own"
    );
  }
  const foreign = `${session()}-foreign`;
  const trade = brokerTokenFor({ ...env, AGENT_SECRETS_PROJECTS: project }, foreign);
  const signed = async (method: string, url: string, body?: unknown): Promise<Answer> => {
    const traded = await trade(AbortSignal.timeout(callMs));
    return call(method, url, body, traded);
  };
  const register = (): Promise<Answer> =>
    signed("POST", `${listenerUrl}/v1/interests/subscribe`, {
      session_id: foreign,
      dir: process.cwd(),
      title: "outside-e2e foreign",
      topics: [`notifications.agent.${foreign}`],
      delivery,
    });
  const registered = await register().catch((error: unknown) => ({
    status: 0,
    body: String(error),
  }));
  const listed = await signed("GET", `${listenerUrl}/v1/sessions`).catch(() => ({
    status: 0,
    body: [],
  }));
  const named =
    Array.isArray(listed.body) &&
    listed.body.some(
      (entry: unknown) =>
        typeof entry === "object" && entry !== null && Reflect.get(entry, "session_id") === foreign
    );
  const edgeUrl = (env.OUTSIDE_FOREIGN_EDGE_URL ?? "").trim().replace(/\/+$/, "");
  const atEdge =
    edgeUrl === ""
      ? undefined
      : flat(
          await signed("GET", `${edgeUrl}/v1/sessions`).catch((error: unknown) => ({
            status: 0,
            body: String(error),
          }))
        );
  const edgeAdmits =
    atEdge === undefined
      ? undefined
      : atEdge.status === 403 && atEdge.code === "token_not_admitted"
        ? false
        : atEdge.status >= 200 && atEdge.status < 300
          ? true
          : null;
  print({
    foreign,
    registered: registered.status,
    listed: named,
    ...(atEdge === undefined
      ? {}
      : { edge_admits: edgeAdmits, edge_status: atEdge.status, edge_detail: atEdge.detail }),
  });
  setInterval(() => void register().catch(() => undefined), 30_000);
}

async function peer(): Promise<void> {
  await foreignSession();
  const registered = await subscribe([]);
  if (registered.status >= 300) {
    throw new Unreadable(`the peer's registration answered ${registered.status}`);
  }
  const relay = await openRelay();
  if (!("socket" in relay))
    throw new Unreadable(`the listener serves no relay socket (${relay.status})`);
  const granted = await ask(relay, `${deliverPrefix}${session()}`);
  if (!granted.granted)
    throw new Unreadable(`the relay socket refused the peer's own subject (${granted.code})`);
  print({ peer: session(), ready: true });
  const heartbeat = setInterval(() => void subscribe([]).catch(() => {}), 30_000);
  const answered = new Set<string>();
  for await (const frame of relay.frames) {
    if (frame.op !== "msg") continue;
    receipt(relay, frame);
    const envelope = envelopeOf(frame);
    const text = (envelope?.payload ?? envelope?.payload_summary ?? "").trim();
    const from = envelope?.source_session ?? envelope?.sender?.session_id ?? "";
    print({ read: text, from, at: Date.now() });
    const asked = /^outside-e2e (ping|reply) ([A-Za-z0-9-]{1,64}) at [0-9]+$/.exec(text);
    if (asked === null || from === "") continue;
    const [, kind, nonce] = asked;
    if (answered.has(`${kind} ${nonce}`)) continue;
    answered.add(`${kind} ${nonce}`);
    for (const word of kind === "ping" ? ["pong", "hello"] : ["done"]) {
      const answer = `outside-e2e ${word} ${nonce} at ${Date.now()}`;
      const sent = await sendMessage(from, answer).catch((error: unknown) => ({
        status: 0,
        body: String(error),
      }));
      print({ sent: answer, to: from, status: sent.status });
    }
  }
  clearInterval(heartbeat);
  throw new Unreadable("the peer's relay socket closed");
}

async function boundedJson(request: Request): Promise<unknown> {
  if (Number(request.headers.get("content-length") ?? "0") > modelBodyLimit) return undefined;
  const reader = request.body?.getReader();
  if (reader === undefined) return {};
  const chunks: Uint8Array[] = [];
  let size = 0;
  for (;;) {
    const { done, value } = await reader.read();
    if (done) break;
    size += value.byteLength;
    if (size > modelBodyLimit) {
      await reader.cancel();
      return undefined;
    }
    chunks.push(value);
  }
  try {
    return JSON.parse(Buffer.concat(chunks).toString("utf8"));
  } catch {
    return {};
  }
}

async function scriptedModel(): Promise<never> {
  const reply = "outside-e2e: the scripted model answers no message of its own.";
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    async fetch(request) {
      const url = new URL(request.url);
      if (request.method === "GET" && url.pathname === "/v1/models") {
        return Response.json({ object: "list", data: [{ id: "scripted", object: "model" }] });
      }
      if (request.method !== "POST" || url.pathname !== "/v1/chat/completions") {
        return Response.json({ error: { message: `no route ${url.pathname}` } }, { status: 404 });
      }
      const body = await boundedJson(request);
      if (body === undefined) {
        return Response.json(
          { error: { message: "the request body is too large" } },
          { status: 413 }
        );
      }
      const id = `chatcmpl-${randomUUID()}`;
      const created = Math.floor(Date.now() / 1000);
      const usage = { prompt_tokens: 1, completion_tokens: 1, total_tokens: 2 };
      const base = { id, created, model: "scripted" };
      if (typeof body !== "object" || body === null || Reflect.get(body, "stream") !== true) {
        return Response.json({
          ...base,
          object: "chat.completion",
          choices: [
            { index: 0, message: { role: "assistant", content: reply }, finish_reason: "stop" },
          ],
          usage,
        });
      }
      const chunks = [
        { index: 0, delta: { role: "assistant", content: reply }, finish_reason: null },
        { index: 0, delta: {}, finish_reason: "stop" },
      ].map((choice) => ({ ...base, object: "chat.completion.chunk", choices: [choice] }));
      const events = [...chunks, { ...base, object: "chat.completion.chunk", choices: [], usage }]
        .map((event) => `data: ${JSON.stringify(event)}\n\n`)
        .join("");
      return new Response(`${events}data: [DONE]\n\n`, {
        headers: { "Content-Type": "text/event-stream", "Cache-Control": "no-cache" },
      });
    },
  });
  print({ port: server.port });
  return Promise.withResolvers<never>().promise;
}

function commentAuthor(comments: unknown, wanted: string): Record<string, string | boolean | null> {
  const read = (value: unknown, name: string): unknown =>
    typeof value === "object" && value !== null ? Reflect.get(value, name) : undefined;
  const text = (value: unknown): string | null => (typeof value === "string" ? value : null);
  const found = (Array.isArray(comments) ? comments : []).find((each) =>
    String(read(each, "body") ?? "").includes(wanted)
  );
  const author = read(found, "author");
  return {
    found: found !== undefined,
    id: text(read(found, "id")),
    author_kind: text(read(author, "kind")),
    author_id: text(read(author, "id")),
    proven: read(author, "proven") === true,
    owner: text(read(author, "owner")),
    project: text(read(author, "project")),
  };
}

export async function mintAndRevoke(
  ask: (method: string, path: string, body?: unknown) => Promise<Answer>
): Promise<Record<string, string | number | null>> {
  const minted = await ask("POST", "/api/v2/me/agent-tokens", {
    name: `outside-e2e-probe-${randomUUID().slice(0, 8)}`,
  });
  if (minted.status >= 300) return flat(minted);
  const id: unknown =
    typeof minted.body === "object" && minted.body !== null
      ? Reflect.get(minted.body, "id")
      : undefined;
  const revoke =
    typeof id === "string"
      ? await ask("DELETE", `/api/v2/tokens/${encodeURIComponent(id)}`).catch(() => undefined)
      : undefined;
  return { status: minted.status, code: null, detail: null, revoked: revoke?.status ?? null };
}

async function main(): Promise<void> {
  const [command, ...args] = Bun.argv.slice(2);
  switch (command) {
    case "whoami": {
      const answer = await call("GET", dispatch("/api/v1/whoami"));
      const read = (name: string): unknown =>
        typeof answer.body === "object" && answer.body !== null
          ? Reflect.get(answer.body, name)
          : undefined;
      print({
        ...flat(answer),
        kind: read("kind") ?? null,
        owner: read("owner") ?? null,
        project: read("project") ?? null,
        scopes: read("scopes") ?? null,
      });
      return;
    }
    case "interest": {
      const topic = args[0] ?? "";
      if (topic === "") throw new Unreadable("interest needs a topic");
      const answer = await subscribe([topic]);
      if (answer.status < 300) {
        await call("POST", listener("/v1/interests/unsubscribe"), {
          session_id: session(),
          topics: [topic],
        }).catch(() => undefined);
      }
      print(flat(answer));
      return;
    }
    case "publish": {
      const topic = args[0] ?? "";
      if (topic === "") throw new Unreadable("publish needs a topic");
      print(
        flat(
          await call("POST", listener("/v1/messages/publish"), {
            source: "agent",
            source_session: session(),
            topic,
            message: "outside-e2e: a publish the edge must refuse",
          })
        )
      );
      return;
    }
    case "sessions": {
      const dir = args[0];
      const answer = await call("GET", listener("/v1/sessions"));
      const entries = Array.isArray(answer.body) ? answer.body : [];
      const sessions: string[] = [];
      let atDir: string | null = null;
      for (const entry of entries) {
        if (typeof entry !== "object" || entry === null) continue;
        const id: unknown = Reflect.get(entry, "session_id");
        const where: unknown = Reflect.get(entry, "dir");
        if (typeof id !== "string") continue;
        sessions.push(id);
        if (dir !== undefined && where === dir) atDir = id;
      }
      print({
        ...flat(answer),
        sessions: Array.isArray(answer.body) ? sessions : null,
        at_dir: atDir,
      });
      return;
    }
    case "relay-sub": {
      const subject = args[0] ?? "";
      if (subject === "") throw new Unreadable("relay-sub needs a subject");
      await subscribe([]);
      const relay = await openRelay();
      if (!("socket" in relay)) {
        print(relay);
        return;
      }
      print(await ask(relay, subject));
      relay.socket.close(1000, "the probe is done");
      return;
    }
    case "github-event": {
      const [topic = "", seconds = ""] = args;
      const waitMs = Number(seconds) * 1000;
      if (topic === "" || !(waitMs > 0))
        throw new Unreadable("github-event needs a topic and seconds");
      const followed = await subscribe([topic]);
      if (followed.status >= 300) {
        print({ ...flat(followed), event: null, sockets: 0 });
        return;
      }
      const prefix = topic.replace(/\.>$/, ".");
      const until = Date.now() + waitMs;
      let sockets = 0;
      while (Date.now() < until) {
        if (sockets > 0) {
          if (sockets >= maxSockets) {
            throw new Unreadable(`the relay socket closed ${sockets} times before the wait ended`);
          }
          await Bun.sleep(1000);
          await token(true);
          const again = await subscribe([topic]);
          if (again.status >= 300) {
            print({ ...flat(again), event: null, sockets });
            return;
          }
        }
        const relay = await openRelay();
        if (!("socket" in relay))
          throw new Unreadable(`the listener serves no relay socket (${relay.status})`);
        sockets += 1;
        const own = await ask(relay, `${deliverPrefix}${session()}`);
        if (!own.granted)
          throw new Unreadable(`the relay socket refused the session's own subject (${own.code})`);
        for (;;) {
          const frame = await nextFrame(relay, Math.max(0, until - Date.now()));
          if (frame === undefined) break;
          if (frame.op !== "msg") continue;
          receipt(relay, frame);
          const subject = envelopeOf(frame)?.topic ?? frame.subject ?? "";
          if (subject.startsWith(prefix)) {
            print({ ...flat(followed), event: subject, sockets });
            relay.socket.close(1000, "the probe is done");
            return;
          }
        }
        relay.socket.close(1000, "the probe is done");
      }
      print({ ...flat(followed), event: null, sockets });
      return;
    }
    case "expiry": {
      const graceMs = Number(args[0] ?? "") * 1000;
      const longestMs = Number(args[1] ?? "") * 1000;
      if (!(graceMs > 0) || !(longestMs > 0)) {
        throw new Unreadable(
          "expiry needs the seconds to wait past the token's expiry and the longest a token may last"
        );
      }
      const tradedAt = Date.now();
      const traded = await token(true);
      const expiresAt = traded.token.expiresAt.getTime();
      if (expiresAt - tradedAt > longestMs + 1000) {
        print({ traded_at: tradedAt, expires_at: expiresAt, closed_at: null, code: null });
        return;
      }
      await subscribe([]);
      const relay = await openRelay(traded);
      if (!("socket" in relay))
        throw new Unreadable(`the listener serves no relay socket (${relay.status})`);
      const timer = Promise.withResolvers<undefined>();
      const handle = setTimeout(
        () => timer.resolve(undefined),
        Math.max(0, expiresAt + graceMs - Date.now())
      );
      const closed = await Promise.race([relay.closed, timer.promise]);
      clearTimeout(handle);
      print({
        traded_at: tradedAt,
        expires_at: expiresAt,
        closed_at: closed?.at ?? null,
        code: closed?.code ?? null,
      });
      relay.socket.close(1000, "the probe is done");
      return;
    }
    case "send": {
      const [target = "", ...words] = args;
      if (target === "" || words.length === 0)
        throw new Unreadable("send needs a session and a text");
      print(flat(await sendMessage(target, words.join(" "))));
      return;
    }
    case "agent-token":
      print(await mintAndRevoke((method, path, body) => call(method, dispatch(path), body)));
      return;
    case "trade": {
      try {
        const traded = await brokerTokenFor(env, session())(AbortSignal.timeout(callMs));
        print({ traded: true, expires_at: traded.token.expiresAt.getTime() });
      } catch (error) {
        let status: unknown;
        for (let at: unknown = error; at instanceof Error && status === undefined; ) {
          const read: unknown = Reflect.get(at, "status");
          if (typeof read === "number") status = read;
          at = at.cause;
        }
        const detail = (error instanceof Error ? error.message : String(error)).slice(0, 300);
        if (typeof status !== "number") throw new Unreadable(`the trade got no answer: ${detail}`);
        print({ traded: false, status, detail });
      }
      return;
    }
    case "hold": {
      const holdMs = Number(args[0] ?? "") * 1000;
      if (!(holdMs > 0)) throw new Unreadable("hold needs the seconds to hold the socket");
      await subscribe([]);
      const relay = await openRelay();
      if (!("socket" in relay)) {
        throw new Unreadable(`the listener serves no relay socket (${relay.status})`);
      }
      print({ opened_at: Date.now() });
      const timer = Promise.withResolvers<undefined>();
      const handle = setTimeout(() => timer.resolve(undefined), holdMs);
      const closed = await Promise.race([relay.closed, timer.promise]);
      clearTimeout(handle);
      print({ closed_at: closed?.at ?? null, code: closed?.code ?? null });
      relay.socket.close(1000, "the probe is done");
      return;
    }
    case "approve":
      print(
        flat(
          await call("POST", dispatch(`/api/v1/credential-requests/${"0".repeat(64)}/approve`), {
            code: "ABCD-EFGH",
          })
        )
      );
      return;
    case "foreign":
      if ((env.OUTSIDE_FOREIGN_LISTENER_URL ?? "").trim() === "") {
        throw new Unreadable("OUTSIDE_FOREIGN_LISTENER_URL is unset");
      }
      await foreignSession();
      await Promise.withResolvers<never>().promise;
      return;
    case "peer":
      try {
        await peer();
      } catch (error) {
        if ((env.OUTSIDE_FOREIGN_LISTENER_URL ?? "").trim() === "") throw error;
        print({ unknown: error instanceof Error ? error.message : String(error) });
        await Promise.withResolvers<never>().promise;
      }
      return;
    case "issue": {
      const [project = "", ...words] = args;
      const title = words.join(" ");
      if (project === "" || title === "") throw new Unreadable("issue needs a project and a title");
      const query = new URLSearchParams({ project, limit: "250", sort: "-created" });
      let address: unknown = `/api/v2/issues?${query}`;
      let answer: Answer;
      let key: unknown;
      do {
        answer = await call("GET", dispatch(String(address)));
        const page: object =
          typeof answer.body === "object" && answer.body !== null ? answer.body : {};
        const issues: unknown = Reflect.get(page, "items");
        const named = (Array.isArray(issues) ? issues : []).find(
          (issue) =>
            typeof issue === "object" && issue !== null && Reflect.get(issue, "title") === title
        );
        key = named === undefined ? undefined : Reflect.get(named, "key");
        address = Reflect.get(page, "next");
        if (typeof address === "string" && !address.startsWith("/")) {
          throw new Unreadable(`the list of issues names ${address} as its next page`);
        }
      } while (typeof key !== "string" && typeof address === "string");
      print({ ...flat(answer), key: typeof key === "string" ? key : null });
      return;
    }
    case "comment-find": {
      const [issue = "", ...words] = args;
      const wanted = words.join(" ");
      if (issue === "" || wanted === "")
        throw new Unreadable("comment-find needs an issue and a text");
      const answer = await call(
        "GET",
        dispatch(`/api/v1/issues/${encodeURIComponent(issue)}/comments`)
      );
      print({ ...flat(answer), ...commentAuthor(answer.body, wanted) });
      return;
    }
    case "receive": {
      const [seconds = "", ...words] = args;
      const waitMs = Number(seconds) * 1000;
      const wanted = words.join(" ");
      if (!(waitMs > 0) || wanted === "") throw new Unreadable("receive needs seconds and a text");
      const registered = await subscribe([]);
      if (registered.status >= 300) {
        throw new Unreadable(`the receiver's registration answered ${registered.status}`);
      }
      const relay = await openRelay();
      if (!("socket" in relay))
        throw new Unreadable(`the listener serves no relay socket (${relay.status})`);
      const own = await ask(relay, `${deliverPrefix}${session()}`);
      if (!own.granted)
        throw new Unreadable(`the relay socket refused the receiver's own subject (${own.code})`);
      print({ ready: true });
      const heartbeat = setInterval(() => void subscribe([]).catch(() => {}), 30_000);
      const until = Date.now() + waitMs;
      for (;;) {
        const frame = await nextFrame(relay, Math.max(0, until - Date.now()));
        if (frame === undefined) break;
        if (frame.op !== "msg") continue;
        receipt(relay, frame);
        const envelope = envelopeOf(frame);
        const read = (envelope?.payload ?? envelope?.payload_summary ?? "").trim();
        if (!read.includes(wanted)) continue;
        const from = envelope?.source_session ?? envelope?.sender?.session_id ?? "";
        print({ read: wanted, from, at: Date.now() });
        clearInterval(heartbeat);
        relay.socket.close(1000, "the probe is done");
        return;
      }
      clearInterval(heartbeat);
      print({ read: null, from: null, at: Date.now() });
      relay.socket.close(1000, "the probe is done");
      return;
    }
    case "model":
      await scriptedModel();
      return;
    default:
      throw new Unreadable(`unknown command ${JSON.stringify(command ?? "")}`);
  }
}

if (import.meta.main) {
  try {
    await main();
    process.exit(0);
  } catch (error) {
    print({ unknown: error instanceof Error ? error.message : String(error) });
    process.exit(2);
  }
}
