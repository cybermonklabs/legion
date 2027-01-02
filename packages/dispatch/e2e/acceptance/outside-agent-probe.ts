import { randomUUID } from "node:crypto";
import { hostname } from "node:os";
import { ENVOY_PRESENCE_PROTOCOL } from "@legion/contracts/envoy-native";
import { brokerTokenFor, type TradedToken } from "@legion/envoy-client/broker-credential";
import {
  brokerSignIn,
  openSessionMail,
  type RoleGiven,
  type SessionGiven,
  type SessionMail,
} from "@legion/envoy-client/session-mail";

const callMs = 15_000;
const listedWithinMs = 30_000;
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

async function token(): Promise<TradedToken> {
  if (held !== undefined && held.token.expiresAt.getTime() - Date.now() > 10_000) {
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

function openMail(
  id: string,
  trade: typeof env,
  give: (item: RoleGiven | SessionGiven) => void
): SessionMail {
  const instance = randomUUID();
  return openSessionMail({
    session: id,
    process: instance,
    signIn: brokerSignIn({
      env: trade,
      session: id,
      servers: {
        urls: required("OUTSIDE_NATS_SERVERS").split(","),
        setting: "OUTSIDE_NATS_SERVERS",
      },
      connectionName: "outside-e2e probe",
      warn: (text) => console.error(text),
    }),
    presence: () => ({
      protocol: ENVOY_PRESENCE_PROTOCOL,
      session_id: id,
      client_instance_id: instance,
      instance_missing: false,
      plugin: "outside-e2e-probe",
      plugin_version: "0",
      machine_id: "outside-e2e",
      host: hostname(),
      dir: process.cwd(),
      title: "outside-e2e probe",
      capabilities: ["steer"],
    }),
    log: (level, text) => console.error(`${level}: ${text}`),
    host: {
      give,
      tell: () => {},
      tellSession: () => {},
      save: async () => {},
      wholeList: async () => [],
    },
    start: { changes: [], listConfirmedAt: 0, projectRecord: "none", isNew: true },
  });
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

function sessionsOf(answer: Answer): { readonly id: string; readonly dir: unknown }[] {
  const entries: unknown[] = Array.isArray(answer.body) ? answer.body : [];
  return entries.flatMap((entry) => {
    if (typeof entry !== "object" || entry === null) return [];
    const id: unknown = Reflect.get(entry, "session_id");
    return typeof id === "string" ? [{ id, dir: Reflect.get(entry, "dir") }] : [];
  });
}

async function foreignSession(): Promise<never> {
  const foreign = `${session()}-foreign`;
  const trade = { ...env, AGENT_SECRETS_PROJECTS: required("OUTSIDE_FOREIGN_PROJECT") };
  await openMail(foreign, trade, (item) => item.answer("handled")).ready;
  const traded = await brokerTokenFor(trade, foreign)(AbortSignal.timeout(callMs));
  const whoami = await call("GET", dispatch("/api/v1/whoami"), undefined, traded);
  const project: unknown =
    typeof whoami.body === "object" && whoami.body !== null
      ? Reflect.get(whoami.body, "project")
      : undefined;
  const until = Date.now() + listedWithinMs;
  let listed = false;
  while (!listed && Date.now() < until) {
    const path = `/v1/sessions?ids=${encodeURIComponent(foreign)}`;
    const answer = await call("GET", listener(path), undefined, traded);
    listed = sessionsOf(answer).some(({ id }) => id === foreign);
    if (!listed) await Bun.sleep(1000);
  }
  print({ foreign, listed, project: project ?? null });
  return Promise.withResolvers<never>().promise;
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
    case "sessions": {
      const dir = args[0];
      const answer = await call("GET", listener("/v1/sessions"));
      const listed = sessionsOf(answer);
      print({
        ...flat(answer),
        sessions: Array.isArray(answer.body) ? listed.map(({ id }) => id) : null,
        at_dir: listed.findLast((each) => dir !== undefined && each.dir === dir)?.id ?? null,
      });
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
      await foreignSession();
      return;
    case "issue": {
      const [project = "", ...words] = args;
      const title = words.join(" ");
      if (project === "" || title === "") throw new Unreadable("issue needs a project and a title");
      const query = new URLSearchParams({ project, limit: "250", offset: "0" });
      const answer = await call("GET", dispatch(`/api/v1/issues?${query}`));
      const issues: unknown =
        typeof answer.body === "object" && answer.body !== null
          ? Reflect.get(answer.body, "issues")
          : undefined;
      let key: string | null = null;
      for (const issue of Array.isArray(issues) ? issues : []) {
        if (typeof issue !== "object" || issue === null) continue;
        const named: unknown = Reflect.get(issue, "key");
        if (Reflect.get(issue, "title") === title && typeof named === "string") key = named;
      }
      print({ ...flat(answer), key });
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
      const found = Promise.withResolvers<{ readonly from: string; readonly at: number }>();
      const mail = openMail(session(), env, (item) => {
        item.answer("handled");
        if (item.kind !== "message") return;
        const { envelope } = item;
        if (!(envelope.payload ?? envelope.payload_summary).includes(wanted)) return;
        const from = envelope.source_session ?? envelope.sender?.session_id ?? "";
        found.resolve({ from, at: Date.now() });
      });
      await mail.ready;
      print({ ready: true });
      const read = await Promise.race([found.promise, Bun.sleep(waitMs).then(() => undefined)]);
      await mail.end(5_000);
      print(
        read === undefined
          ? { read: null, from: null, at: Date.now() }
          : { read: wanted, ...read }
      );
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
