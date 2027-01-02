/// <reference lib="es2023" />
import { randomUUID } from "node:crypto";
import { mkdirSync, mkdtempSync, readFileSync, writeFileSync } from "node:fs";
import { cp, mkdir, readFile, rm } from "node:fs/promises";
import { createConnection, createServer, type Socket } from "node:net";
import * as path from "node:path";
import { thumbprintOf } from "@legion/cipher-client/test/sign-ins";
import {
  AGENT_STREAM_PROTOCOL,
  agentStreamControlSubject,
  agentStreamFramesSubject,
  isAgentStreamTurnFrame,
} from "@legion/contracts";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { groupLeader, groupOf, killGroupOf, runs } from "@legion/test-fixtures/process-end";
import { until } from "@legion/test-fixtures/wait";
import { type NatsConnection, nkeyAuthenticator } from "@nats-io/nats-core";
import { connect } from "@nats-io/transport-node";
import { decode } from "@toon-format/toon";
import type { Server, Subprocess } from "bun";
import { z } from "zod";
import {
  type Block,
  type Cleanup,
  messageStream,
  newestMessage,
  ompRoot,
  ownMessages,
  type Request,
  type Rpc,
  spawnRpc,
  writeStandinProfile,
} from "../../pi-shared/test/omp-harness";
import { hasErrnoCode } from "../src/errors";
import { projectRecords } from "../src/host/records";
import { SESSION_ANSWERS_MARKER } from "../src/session-answers";
import type { EnvoyStack } from "./envoy-stack";
import { pathGrant } from "./native/native-modules";

const CHECKOUT = path.resolve(import.meta.dir, "../../..");

const DISPATCH_ENTRY = path.join(CHECKOUT, "packages", "envoy-client", "bin", "dispatch.ts");

const DISPATCH_PRINCIPAL = "system:serviceaccount:dispatch:release-one-stack";
const LISTENER_AUDIENCE = "release-one-stack-listener";

export interface ListenerIdentity {
  readonly tokenFile: string;
  readonly sessionToken: string;
  readonly listenerEnv: Readonly<Record<string, string>>;
  stop(): Promise<void>;
}

function base64url(bytes: Uint8Array | string): string {
  return Buffer.from(bytes).toString("base64url");
}

export async function startListenerIdentity(directory: string): Promise<ListenerIdentity> {
  const pair = await crypto.subtle.generateKey(
    {
      name: "RSASSA-PKCS1-v1_5",
      modulusLength: 2048,
      publicExponent: new Uint8Array([1, 0, 1]),
      hash: "SHA-256",
    },
    true,
    ["sign", "verify"]
  );
  const jwk = await crypto.subtle.exportKey("jwk", pair.publicKey);
  const kid = "release-one-stack";
  const server: Server<undefined> = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch(request) {
      const { pathname } = new URL(request.url);
      if (pathname === "/.well-known/openid-configuration") {
        return Response.json({
          issuer: server.url.origin,
          jwks_uri: `${server.url.origin}/keys`,
          id_token_signing_alg_values_supported: ["RS256"],
        });
      }
      if (pathname === "/keys") {
        return Response.json({
          keys: [{ kty: "RSA", use: "sig", kid, alg: "RS256", n: jwk.n, e: jwk.e }],
        });
      }
      return new Response("not found", { status: 404 });
    },
  });
  const issuer = server.url.origin;
  const now = Math.floor(Date.now() / 1000);
  const unsigned = `${base64url(JSON.stringify({ alg: "RS256", kid, typ: "JWT" }))}.${base64url(
    JSON.stringify({
      iss: issuer,
      sub: DISPATCH_PRINCIPAL,
      aud: LISTENER_AUDIENCE,
      iat: now,
      exp: now + 3600,
    })
  )}`;
  const signature = await crypto.subtle.sign(
    "RSASSA-PKCS1-v1_5",
    pair.privateKey,
    new TextEncoder().encode(unsigned)
  );
  const tokenFile = path.join(directory, "dispatch-identity");
  writeFileSync(tokenFile, `${unsigned}.${base64url(new Uint8Array(signature))}\n`, {
    mode: 0o600,
  });
  const sessionToken = fixtureSecret("envoy");
  return {
    tokenFile,
    sessionToken,
    listenerEnv: {
      ENVOY_API_TOKEN: sessionToken,
      ENVOY_OIDC_ISSUER: issuer,
      ENVOY_OIDC_AUDIENCE: LISTENER_AUDIENCE,
      ENVOY_OIDC_ACCOUNTS: DISPATCH_PRINCIPAL,
      ENVOY_DISPATCH_PRINCIPAL: DISPATCH_PRINCIPAL,
    },
    stop: async () => {
      await server.stop(true);
    },
  };
}

export interface HostBroker {
  readonly env: Readonly<Record<string, string>>;
  readonly calls: readonly string[];
  stop(): Promise<void>;
}

export function startHostBroker(directory: string): HostBroker {
  const calls: string[] = [];
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch(request) {
      calls.push(`${request.method} ${new URL(request.url).pathname}`);
      return new Response("no process of the stack trades at the host's broker", { status: 503 });
    },
  });
  const machineTokenFile = path.join(directory, "host-machine-token");
  writeFileSync(machineTokenFile, `${fixtureSecret("host")}\n`, { mode: 0o600 });
  return {
    env: {
      AGENT_SECRETS_URL: `http://127.0.0.1:${server.port}`,
      AGENT_SECRETS_MACHINE_IDENTITY: "kubernetes",
      AGENT_SECRETS_MACHINE_TOKEN_FILE: machineTokenFile,
      DISPATCH_TOKEN_BROKER: "1",
    },
    calls,
    stop: async () => {
      await server.stop(true);
    },
  };
}

export interface SessionBroker {
  readonly introspect: string;
  readonly env: Readonly<Record<string, string>>;
  stop(): Promise<void>;
}

const SESSION_TOKEN_LASTS_MS = 900_000;
const INTROSPECTION_HOLDS_S = 6;

export function startSessionBroker(
  directory: string,
  projects: readonly [string, ...string[]]
): SessionBroker {
  const minted = new Map<string, { session: string; jkt: string; expiresAt: number }>();
  const granted = { ...pathGrant("", {}).authority, projects };
  const introspected = (token: string): object => {
    const held = minted.get(token);
    if (held === undefined) return { active: false };
    return {
      active: true,
      session: held.session,
      person: "ada@example.com",
      client_id: "dispatch-token-exchange",
      project_scope: "person",
      jkt: held.jkt,
      exp: Math.floor(held.expiresAt / 1_000),
      valid_for: INTROSPECTION_HOLDS_S,
      authority: granted,
    };
  };
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    async fetch(request) {
      const form = new URLSearchParams(await request.text());
      if (new URL(request.url).pathname === "/v1/oauth/introspect") {
        return Response.json(introspected(form.get("token") ?? ""));
      }
      const [header = ""] = (request.headers.get("DPoP") ?? "").split(".");
      const { jwk } = JSON.parse(Buffer.from(header, "base64url").toString()) as {
        readonly jwk: JsonWebKey;
      };
      const token = fixtureSecret("access");
      minted.set(token, {
        session: form.get("session") ?? "",
        jkt: await thumbprintOf(jwk),
        expiresAt: Date.now() + SESSION_TOKEN_LASTS_MS,
      });
      return Response.json(pathGrant(token, { envoy_path: "native", authority: granted }));
    },
  });
  const machineTokenFile = path.join(directory, "session-machine-token");
  writeFileSync(machineTokenFile, `${fixtureSecret("machine")}\n`, { mode: 0o600 });
  return {
    introspect: `${server.url.origin}/v1/oauth/introspect`,
    env: {
      NATS_AUTH: "broker",
      AGENT_SECRETS_URL: server.url.origin,
      AGENT_SECRETS_MACHINE_IDENTITY: "kubernetes",
      AGENT_SECRETS_MACHINE_TOKEN_FILE: machineTokenFile,
    },
    stop: async () => {
      await server.stop(true);
    },
  };
}

export interface RecordedRequest {
  readonly method: string;
  readonly path: string;
  readonly search: string;
  readonly userAgent: string;
  readonly body: string;
  readonly status: number;
}

export interface RecordingProxy {
  readonly url: string;
  readonly requests: readonly RecordedRequest[];
  settled(): Promise<void>;
  stop(): Promise<void>;
}

export interface ProxiedRequest {
  readonly method: string;
  readonly path: string;
  readonly body: string;
}

export type ProxyVerdict = "forward" | "drop" | Response;

export interface ProxyHolds {
  readonly before?: (request: ProxiedRequest) => Promise<ProxyVerdict> | undefined;
}

export function startRecordingProxy(
  upstream: (request: ProxiedRequest) => string,
  holds: ProxyHolds = {}
): RecordingProxy {
  const requests: RecordedRequest[] = [];
  const forwarding = new Set<Promise<Response>>();
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    idleTimeout: 0,
    async fetch(request) {
      const url = new URL(request.url);
      const body =
        request.method === "GET" || request.method === "HEAD" ? "" : await request.text();
      const taken: ProxiedRequest = {
        method: request.method,
        path: url.pathname,
        body,
      };
      const record = (status: number): void => {
        requests.push({
          method: request.method,
          path: url.pathname,
          search: url.search,
          userAgent: request.headers.get("user-agent") ?? "",
          body,
          status,
        });
      };
      const verdict = await holds.before?.(taken);
      if (verdict instanceof Response) {
        record(verdict.status);
        return verdict;
      }
      if (verdict === "drop") {
        record(503);
        return new Response("dropped by the test's proxy", { status: 503 });
      }
      const headers = new Headers(request.headers);
      headers.delete("host");
      headers.delete("content-length");
      const forward = async (): Promise<Response> => {
        const answer = await fetch(new URL(url.pathname + url.search, upstream(taken)), {
          method: request.method,
          headers,
          ...(body === "" ? {} : { body }),
          redirect: "manual",
          decompress: false,
        }).catch((error: unknown) => {
          if (hasErrnoCode(error, "ECONNREFUSED")) return new Response(null, { status: 502 });
          throw error;
        });
        record(answer.status);
        return answer;
      };
      const forwarded = forward();
      forwarding.add(forwarded);
      try {
        return await forwarded;
      } finally {
        forwarding.delete(forwarded);
      }
    },
  });
  return {
    url: `http://127.0.0.1:${server.port}`,
    requests,
    settled: async () => {
      await Promise.allSettled([...forwarding]);
    },
    stop: async () => {
      await server.stop(true);
    },
  };
}

export function isMessageRoute(route: string): boolean {
  return /^\/api\/v[12]\/(messages|issues\/[^/]+\/messages|agents\/[^/]+\/messages)(\/|$)/.test(
    route
  );
}

export interface ModelTurn {
  readonly label: string;
  readonly request: Request;
  readonly newest: string;
  readonly afterTool: boolean;
}

export type ModelAnswer = (
  turn: ModelTurn
) => readonly Block[] | undefined | Promise<readonly Block[] | undefined>;

export const DISPATCH_MODEL_LABEL = "dispatch";

export interface StubModel {
  baseFor(label: string): string;
  readonly root: string;
  readonly turns: readonly ModelTurn[];
  answer(answer: ModelAnswer): void;
  stop(): Promise<void>;
}

const MessagesBody = z.record(z.string(), z.unknown());

export function stringsIn(value: unknown): string[] {
  if (typeof value === "string") return [value];
  if (Array.isArray(value)) return value.flatMap(stringsIn);
  if (typeof value === "object" && value !== null) return Object.values(value).flatMap(stringsIn);
  return [];
}

export function newestText(turn: ModelTurn): string {
  return stringsIn(JSON.parse(turn.newest)).join("\n");
}

function messageText(message: unknown): string {
  if (typeof message !== "object" || message === null || !("content" in message)) return "";
  const { content } = message;
  if (typeof content === "string") return content;
  if (!Array.isArray(content)) return "";
  return content
    .map((block: unknown) =>
      typeof block === "object" &&
      block !== null &&
      "text" in block &&
      typeof block.text === "string"
        ? block.text
        : ""
    )
    .join("\n");
}

export function readsOutsideLists(turn: ModelTurn, text: string): boolean {
  return ownMessages(turn.request.body).some((message) => {
    const said = messageText(message);
    return !said.startsWith(SESSION_ANSWERS_MARKER) && said.includes(text);
  });
}

function sinceReply(turn: ModelTurn): unknown[] {
  const messages = ownMessages(turn.request.body);
  const reply = messages.findLastIndex(
    (message) =>
      typeof message === "object" &&
      message !== null &&
      "role" in message &&
      message.role === "assistant"
  );
  return messages.slice(reply + 1);
}

export function newInputText(turn: ModelTurn): string {
  return sinceReply(turn)
    .filter((message) => !messageText(message).startsWith(SESSION_ANSWERS_MARKER))
    .flatMap(stringsIn)
    .join("\n");
}

const INTERJECTION_NOTICE = /^(?:<system-notice>[\s\S]*?<\/system-notice>\s*)+/;

export function bringsAsOwnTurn(turn: ModelTurn, post: string, body: string): boolean {
  const words = body.trim();
  return sinceReply(turn).some((message) => {
    if (
      typeof message !== "object" ||
      message === null ||
      !("role" in message) ||
      message.role !== "user"
    ) {
      return false;
    }
    const text = messageText(message);
    const [, ...quoted] = text.split(
      new RegExp(`Dispatch message ${post}(?:, attempt \\d+)?, the person's own words:\\n`)
    );
    return (
      text.replace(INTERJECTION_NOTICE, "").trim() === words ||
      quoted.some((quote) => quote.startsWith(words))
    );
  });
}

export interface CommentCard {
  readonly type: string;
  readonly attempt: number | undefined;
  readonly editedAt: string | undefined;
  readonly body: string | undefined;
}

const ShownCard = z.object({
  envoy: z.object({
    dispatch: z.object({
      type: z.string(),
      attempt: z.number().optional(),
      comment: z.string().optional(),
      edited_at: z.string().optional(),
      reply: z.string().optional(),
      payload: z
        .object({
          id: z.string().optional(),
          body: z.string().optional(),
          edited_at: z.string().optional(),
        })
        .optional(),
    }),
  }),
});

export function commentCards(turn: ModelTurn, post: string): CommentCard[] {
  return ownMessages(turn.request.body).flatMap((message) => {
    const text = messageText(message);
    if (!text.startsWith("envoy:\n")) return [];
    const card = ShownCard.safeParse(decode(text));
    if (!card.success) return [];
    const { type, attempt, comment, edited_at, reply, payload } = card.data.envoy.dispatch;
    if ((comment ?? payload?.id) !== post) return [];
    return [
      {
        type,
        attempt,
        editedAt: edited_at ?? payload?.edited_at,
        body: reply ?? payload?.body,
      },
    ];
  });
}

export function timesIn(list: string, text: string): number {
  return list.split(text).length - 1;
}

export function sessionStartList(turn: ModelTurn): string | undefined {
  const holding = stringsIn([turn.request.body["system"], turn.request.body["messages"]]).findLast(
    (text) => text.includes(SESSION_ANSWERS_MARKER)
  );
  return holding?.slice(holding.lastIndexOf(SESSION_ANSWERS_MARKER));
}

const ResponsesInput = z.array(z.record(z.string(), z.unknown()));

function messagesOf(input: unknown): unknown[] {
  return ResponsesInput.parse(input).flatMap((item): unknown[] => {
    switch (item["type"]) {
      case "message":
        return [{ role: item["role"], content: [{ type: "text", text: messageText(item) }] }];
      case "function_call":
        return [
          {
            role: "assistant",
            content: [
              {
                type: "tool_use",
                id: item["call_id"],
                name: item["name"],
                input: item["arguments"],
              },
            ],
          },
        ];
      case "function_call_output":
        return [
          {
            role: "user",
            content: [
              {
                type: "tool_result",
                tool_use_id: item["call_id"],
                content: messageText({ content: item["output"] }),
              },
            ],
          },
        ];
      default:
        return [];
    }
  });
}

function responsesStream(blocks: readonly Block[], id: string): string {
  const items = blocks.map((block, index) => {
    if (block.type === "text") {
      return {
        type: "message",
        id: `${id}_${index}`,
        role: "assistant",
        status: "completed",
        content: [{ type: "output_text", text: block.text, annotations: [] }],
      };
    }
    const plugin = /^(mcp__.+?)__(.+)$/.exec(block.name);
    return {
      type: "function_call",
      id: `fc_${id}_${index}`,
      call_id: `call_${id}_${index}`,
      ...(plugin === null ? { name: block.name } : { namespace: plugin[1], name: plugin[2] }),
      arguments: JSON.stringify(block.input),
    };
  });
  const usage = {
    input_tokens: 5,
    input_tokens_details: { cached_tokens: 0 },
    output_tokens: 1,
    output_tokens_details: { reasoning_tokens: 0 },
    total_tokens: 6,
  };
  return [
    { type: "response.created", response: { id } },
    ...items.map((item) => ({ type: "response.output_item.done", item })),
    { type: "response.completed", response: { id, usage } },
  ]
    .map((event) => `event: ${event.type}\ndata: ${JSON.stringify(event)}\n\n`)
    .join("");
}

export function startStubModel(): StubModel {
  const turns: ModelTurn[] = [];
  const answers: ModelAnswer[] = [];
  let served = 0;
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    idleTimeout: 0,
    async fetch(request) {
      const url = new URL(request.url);
      const labelled =
        url.pathname === "/v1/messages"
          ? ["", DISPATCH_MODEL_LABEL, "", "/v1/messages"]
          : /^\/s\/([^/]+)(\/anthropic|\/openai)?(\/v1\/(?:messages.*|responses))$/.exec(
              url.pathname
            );
      if (labelled === null || request.method !== "POST") return Response.json({ data: [] });
      if (labelled[3] === "/v1/messages/count_tokens") return Response.json({ input_tokens: 5 });
      const sent = MessagesBody.parse(await request.json());
      const responses = labelled[3] === "/v1/responses";
      const body = responses ? { ...sent, messages: messagesOf(sent["input"]) } : sent;
      const newest = newestMessage(body);
      const turn: ModelTurn = {
        label: decodeURIComponent(labelled[1] ?? ""),
        request: { path: url.pathname, body },
        newest,
        afterTool: newest.includes('"tool_result"'),
      };
      turns.push(turn);
      let blocks: readonly Block[] | undefined;
      for (const answer of [...answers].reverse()) {
        blocks = await answer(turn);
        if (blocks !== undefined) break;
      }
      blocks ??= [{ type: "text", text: turn.afterTool ? "Done." : "Noted." }];
      served += 1;
      const id = `msg_release_one_${served}`;
      if (body["stream"] !== true) {
        return Response.json({
          id,
          type: "message",
          role: "assistant",
          model: body["model"],
          content: blocks,
          stop_reason: blocks.some((block) => block.type === "tool_use") ? "tool_use" : "end_turn",
          stop_sequence: null,
          usage: { input_tokens: 5, output_tokens: 1 },
        });
      }
      return new Response(responses ? responsesStream(blocks, id) : messageStream(blocks, id), {
        headers: { "content-type": "text/event-stream" },
      });
    },
  });
  return {
    baseFor: (label) => `http://127.0.0.1:${server.port}/s/${encodeURIComponent(label)}`,
    root: `http://127.0.0.1:${server.port}`,
    turns,
    answer: (answer) => {
      answers.push(answer);
    },
    stop: async () => {
      await server.stop(true);
    },
  };
}

export function shellStep(host: "omp" | "claude", command: string): Block {
  return host === "omp"
    ? { type: "tool_use", name: "bash", input: { i: "Answering the post", command } }
    : { type: "tool_use", name: "Bash", input: { command, description: "Answer the post" } };
}

export function dispatchCommandBin(directory: string): string {
  const bin = path.join(directory, "bin");
  mkdirSync(bin, { recursive: true });
  writeFileSync(
    path.join(bin, "dispatch"),
    `#!/bin/sh\nexec ${JSON.stringify(process.execPath)} ${JSON.stringify(DISPATCH_ENTRY)} "$@"\n`,
    { mode: 0o755 }
  );
  writeFileSync(
    path.join(bin, "bun"),
    `#!/bin/sh\nexec ${JSON.stringify(process.execPath)} "$@"\n`,
    {
      mode: 0o755,
    }
  );
  return bin;
}

export interface SessionStack {
  readonly envoyUrl: string;
  readonly envoyToken: string;
  readonly nativeEnv: Readonly<Record<string, string>>;
  readonly dispatchUrl: string;
  readonly token: string;
  readonly model: StubModel;
  readonly bin: string;
  readonly extension: string;
}

export function listenerGet(stack: SessionStack, route: string): Promise<Response> {
  return fetch(`${stack.envoyUrl}${route}`, {
    headers: { Authorization: `Bearer ${stack.envoyToken}` },
  });
}

const RegistryEntry = z.object({
  capabilities: z.array(z.string()).nullish(),
});

export async function liveEntry(
  stack: SessionStack,
  session: string
): Promise<z.infer<typeof RegistryEntry> | undefined> {
  const response = await listenerGet(stack, `/v1/registry/${encodeURIComponent(session)}`);
  if (!response.ok) return undefined;
  return RegistryEntry.parse(await response.json());
}

export interface OmpSession {
  readonly label: string;
  readonly sid: string;
  prompt(message: string): Promise<void>;
  settled(): Promise<void>;
  end(): Promise<void>;
}

const OmpState = z.object({ sessionId: z.string(), isSettled: z.boolean().optional() });
const PromptAnswer = z.object({
  success: z.boolean(),
  code: z.string().optional(),
  error: z.string().optional(),
});

export async function startOmpSession(
  binary: string,
  label: string,
  stack: SessionStack,
  cleanup: Cleanup
): Promise<OmpSession> {
  const { home, workspace, sessions } = await ompRoot(binary, `release-one-${label}-`, cleanup);
  await writeStandinProfile(home, stack.model.baseFor(label));
  const waiting = new Map<string, (frame: Record<string, unknown>) => void>();
  const rpc: Rpc = spawnRpc(
    binary,
    {
      extensions: [stack.extension],
      home,
      workspace,
      sessions,
      bin: stack.bin,
      env: {
        ENVOY_URL: stack.envoyUrl,
        ENVOY_TOKEN: stack.envoyToken,
        ...stack.nativeEnv,
        DISPATCH_URL: stack.dispatchUrl,
        DISPATCH_TOKEN: stack.token,
      },
      onFrame: (frame) => {
        if ("type" in frame && frame.type === "response" && "id" in frame) {
          waiting.get(String(frame.id))?.(frame as Record<string, unknown>);
        }
      },
    },
    cleanup
  );
  const answerTo = async (command: Record<string, unknown>): Promise<Record<string, unknown>> => {
    const id = randomUUID();
    const answered = Promise.withResolvers<Record<string, unknown>>();
    waiting.set(id, answered.resolve);
    try {
      rpc.send({ ...command, id });
      return await Promise.race([answered.promise, rpc.closed]);
    } finally {
      waiting.delete(id);
    }
  };
  const state = async (): Promise<z.infer<typeof OmpState>> =>
    OmpState.parse((await answerTo({ type: "get_state" }))["data"]);
  const { sessionId: sid } = await state();
  await until(`Oh My Pi session ${label} (${sid}) to register with the listener`, async () =>
    Promise.race([liveEntry(stack, sid), rpc.closed])
  );
  return {
    label,
    sid,
    prompt: async (message) => {
      await until(
        `Oh My Pi session ${label} (${sid}) to take the prompt "${message}"`,
        async () => {
          if ((await state()).isSettled !== true) return undefined;
          const answer = PromptAnswer.parse(await answerTo({ type: "prompt", message }));
          if (answer.success) return true;
          if (answer.code === "session_busy") return undefined;
          throw new Error(`Oh My Pi refused the prompt "${message}" of ${label}: ${answer.error}`);
        }
      );
    },
    settled: async () => {
      await until(`Oh My Pi session ${label} (${sid}) to settle`, async () =>
        (await state()).isSettled === true ? true : undefined
      );
    },
    end: () => rpc.end(),
  };
}

export async function ownPluginCopy(plugin: string, copy: string): Promise<string> {
  await cp(plugin, copy, { recursive: true, dereference: true });
  return copy;
}

export async function builtPiEnvoy(root: string): Promise<string> {
  const manifest = z
    .object({ omp: z.object({ extensions: z.tuple([z.string()]) }) })
    .parse(JSON.parse(await readFile(path.join(root, "package.json"), "utf8")));
  return path.join(root, manifest.omp.extensions[0]);
}

async function pluginComplaints(log: string): Promise<string> {
  const lines = (await readFile(log, "utf8").catch(() => ""))
    .split("\n")
    .filter((line) => line.includes("Plugin loading errors") || line.includes("Server stderr"))
    .map((line) => line.slice(line.indexOf(" ") + 1));
  return lines.length === 0
    ? `${log} holds no plugin loading error and nothing the MCP server wrote to its stderr`
    : [...new Set(lines)].join("\n");
}

export interface ClaudeSession {
  readonly label: string;
  readonly sid: string;
  readonly root: string;
  turn(message: string): void;
  hasSavedCard(post: string): Promise<boolean>;
  end(): Promise<void>;
}

export async function startClaudeSession(
  binary: string,
  plugin: string,
  label: string,
  sid: string,
  stack: SessionStack,
  cleanup: Cleanup,
  resumed?: ClaudeSession
): Promise<ClaudeSession> {
  const root = resumed?.root ?? mkdtempSync("/tmp/r1c-");
  if (resumed === undefined) cleanup.push(() => rm(root, { recursive: true, force: true }));
  const [home, config, work, state] = ["home", "claude", "work", "state"].map((name) =>
    path.join(root, name)
  ) as [string, string, string, string];
  for (const directory of [home, config, work, state]) await mkdir(directory, { recursive: true });
  const debugLog = path.join(root, `debug-${randomUUID()}.log`);
  const child: Subprocess<"pipe", "pipe", "pipe"> = Bun.spawn(
    [
      binary,
      "--plugin-dir",
      plugin,
      "--permission-mode",
      "bypassPermissions",
      "-p",
      "--input-format",
      "stream-json",
      "--output-format",
      "stream-json",
      "--verbose",
      resumed === undefined ? "--session-id" : "--resume",
      sid,
      "--debug-file",
      debugLog,
    ],
    {
      cwd: work,
      env: {
        ...bunCacheOff,
        PATH: `${stack.bin}:${process.env["PATH"] ?? "/usr/local/bin:/usr/bin:/bin"}`,
        HOME: home,
        CLAUDE_CONFIG_DIR: config,
        ANTHROPIC_BASE_URL: stack.model.baseFor(label),
        ANTHROPIC_API_KEY: `sk-ant-${fixtureSecret("api")}`,
        CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC: "1",
        DISPATCH_URL: stack.dispatchUrl,
        DISPATCH_TOKEN: stack.token,
        DISPATCH_STATE_DIR: state,
        ENVOY_URL: stack.envoyUrl,
        ENVOY_TOKEN: stack.envoyToken,
        ...stack.nativeEnv,
        CLAUDE_ENVOY_MOD_POLL_HOLD_MS: "250",
      },
      stdin: "pipe",
      stdout: "pipe",
      stderr: "pipe",
    }
  );
  cleanup.push(async () => {
    child.kill("SIGKILL");
    await child.exited;
  });
  const output: string[] = [];
  void (async () => {
    for await (const chunk of child.stdout.pipeThrough(new TextDecoderStream())) {
      output.push(chunk);
    }
  })();
  const stderr = new Response(child.stderr).text();
  const exited = child.exited.then(async (code): Promise<never> => {
    throw new Error(
      `Claude Code session ${label} exited ${code}\nstdout: ${output.join("")}\nstderr: ${await stderr}`
    );
  });
  exited.catch(() => undefined);
  const turn = (message: string): void => {
    child.stdin.write(
      `${JSON.stringify({
        type: "user",
        uuid: randomUUID(),
        message: { role: "user", content: [{ type: "text", text: message }] },
      })}\n`
    );
    child.stdin.flush();
  };
  turn("Start the session.");
  try {
    await until(
      `Claude Code session ${label} (${sid}) to register with its mod connected`,
      async () =>
        Promise.race([
          liveEntry(stack, sid).then((entry) => entry?.capabilities?.includes("btw")),
          exited,
        ])
    );
  } catch (error) {
    throw new Error(
      `${error instanceof Error ? error.message : String(error)}\nClaude Code's debug log:\n${await pluginComplaints(debugLog)}`,
      { cause: error }
    );
  }
  return {
    label,
    sid,
    root,
    turn,
    hasSavedCard: async (post) => {
      const file = path.join(config, `envoy-host-records-${sid}.ndjson`);
      const lines = (await readFile(file, "utf8")).match(/[^\n]+\n/g) ?? [];
      const view = projectRecords({ sessionId: sid, journalId: sid }, lines);
      return (
        view.kind === "found" &&
        view.value.completions.some(
          ({ identity, shown }) => shown === true && identity.person?.id === post
        )
      );
    },
    end: async () => {
      child.stdin.end();
      await child.exited;
    },
  };
}

interface CodexSession {
  readonly label: string;
  readonly sid: string;
  prompt(message: string): Promise<void>;
}

export async function startCodexSession(
  binary: string,
  plugin: string,
  label: string,
  stack: SessionStack,
  cleanup: Cleanup
): Promise<CodexSession> {
  const root = mkdtempSync("/tmp/r1x-");
  cleanup.push(() => rm(root, { recursive: true, force: true }));
  const [home, codexHome, work, state, market] = ["home", "codex", "work", "state", "market"].map(
    (name) => path.join(root, name)
  ) as [string, string, string, string, string];
  const [listing, plugins] = [
    path.join(market, ".agents", "plugins"),
    path.join(market, "plugins"),
  ];
  for (const directory of [home, codexHome, work, state, listing, plugins]) {
    await mkdir(directory, { recursive: true });
  }
  await ownPluginCopy(plugin, path.join(plugins, "codex-envoy"));
  writeFileSync(
    path.join(listing, "marketplace.json"),
    JSON.stringify({
      name: "release-one",
      plugins: [
        {
          name: "codex-envoy",
          category: "Productivity",
          policy: { authentication: "ON_INSTALL", installation: "AVAILABLE" },
          source: { source: "local", path: "./plugins/codex-envoy" },
        },
      ],
    })
  );
  writeFileSync(
    path.join(codexHome, "config.toml"),
    [
      'model = "standin-model"',
      'model_provider = "standin"',
      'approval_policy = "never"',
      'sandbox_mode = "danger-full-access"',
      "check_for_update_on_startup = false",
      "[model_providers.standin]",
      'name = "standin"',
      `base_url = "${stack.model.baseFor(label)}/openai/v1"`,
      'wire_api = "responses"',
      "requires_openai_auth = false",
      `[projects."${work}"]`,
      'trust_level = "trusted"',
      "",
    ].join("\n")
  );
  const env = {
    ...bunCacheOff,
    PATH: `${stack.bin}:${process.env["PATH"] ?? "/usr/local/bin:/usr/bin:/bin"}`,
    HOME: home,
    CODEX_HOME: codexHome,
    XDG_CONFIG_HOME: path.join(home, ".config"),
    XDG_STATE_HOME: path.join(home, ".local", "state"),
    DISPATCH_URL: stack.dispatchUrl,
    DISPATCH_TOKEN: stack.token,
    DISPATCH_STATE_DIR: state,
    ENVOY_URL: stack.envoyUrl,
    ENVOY_TOKEN: stack.envoyToken,
    ...stack.nativeEnv,
  };
  const codex = async (...args: string[]): Promise<void> => {
    const child = Bun.spawn([binary, ...args], {
      cwd: work,
      env,
      stdin: "ignore",
      stdout: "ignore",
      stderr: "pipe",
    });
    const [stderr, code] = await Promise.all([new Response(child.stderr).text(), child.exited]);
    if (code !== 0) throw new Error(`codex ${args.join(" ")} exited ${code}: ${stderr}`);
  };
  await codex("plugin", "marketplace", "add", market);
  await codex("plugin", "add", "codex-envoy@release-one");

  let screen = "";
  const terminal = new Bun.Terminal({
    cols: 110,
    rows: 32,
    data(pty, data) {
      const text = new TextDecoder().decode(data);
      screen += text;
      if (text.includes("\u001b[6n")) pty.write("\u001b[1;1R");
      if (text.includes("\u001b[c")) pty.write("\u001b[?1;2c");
    },
  });
  const child = Bun.spawn(
    [
      binary,
      "--no-daemon",
      "--dangerously-bypass-hook-trust",
      "--dangerously-bypass-approvals-and-sandbox",
      "-C",
      work,
      "Start the session.",
    ],
    { cwd: work, env: { ...env, TERM: "xterm-256color" }, terminal, detached: true }
  );
  const group = groupLeader(child.pid);
  cleanup.push(async () => {
    const members = groupOf(group);
    killGroupOf(group);
    await child.exited;
    await until(`the processes of Codex session ${label} to end`, () =>
      members.some(runs) ? undefined : true
    );
    terminal.close();
  });
  const exited = child.exited.then((code): never => {
    throw new Error(`Codex session ${label} exited ${code}\n${screen}`);
  });
  exited.catch(() => undefined);
  const firstTurnEnded = async (): Promise<string | undefined> => {
    for await (const file of new Bun.Glob("sessions/**/rollout-*.jsonl").scan(codexHome)) {
      if ((await readFile(path.join(codexHome, file), "utf8")).includes('"task_complete"')) {
        return /([0-9a-f-]{36})\.jsonl$/.exec(file)?.[1];
      }
    }
    return undefined;
  };
  try {
    const sid = await until(`Codex session ${label}'s first turn to end`, () =>
      Promise.race([firstTurnEnded(), exited])
    );
    await until(`Codex session ${label} (${sid}) to register with the listener`, () =>
      Promise.race([liveEntry(stack, sid), exited])
    );
    return {
      label,
      sid,
      prompt: async (message) => {
        terminal.write(`\u001b[200~${message}\u001b[201~\r`);
      },
    };
  } catch (error) {
    throw new Error(
      `${error instanceof Error ? error.message : String(error)}\nCodex's screen:\n${screen.slice(-4_000)}`,
      { cause: error }
    );
  }
}

export interface StoredFrame {
  readonly subject: string;
  readonly session: string;
  readonly event: { readonly type: string; readonly payload: Record<string, unknown> } | undefined;
  readonly delivery: Record<string, unknown> | undefined;
}

const Envelope = z.object({ payload: z.string() });
const DispatchEvent = z.object({ type: z.string(), payload: z.record(z.string(), z.unknown()) });
const DispatchFrame = z.object({
  event: DispatchEvent,
  delivery: z.record(z.string(), z.unknown()).nullish(),
});

export interface FrameCapture {
  readonly frames: readonly StoredFrame[];
  stop(): Promise<void>;
}

type StackHub = Pick<EnvoyStack, "natsUrl" | "seedFile">;

function connectToHub({ natsUrl, seedFile }: StackHub, name: string): Promise<NatsConnection> {
  if (seedFile === undefined) throw new Error("the Envoy stack has no user of its own");
  const seed = new TextEncoder().encode(readFileSync(seedFile, "utf8").trim());
  return connect({ servers: natsUrl, name, authenticator: nkeyAuthenticator(seed) });
}

export async function captureFrames(hub: StackHub): Promise<FrameCapture> {
  const connection = await connectToHub(hub, "release-one-frames");
  const frames: StoredFrame[] = [];
  connection.subscribe("notifications.agent.>", {
    callback: (error, message) => {
      if (error !== null) return;
      const session = message.subject.slice("notifications.agent.".length);
      let event: StoredFrame["event"];
      let delivery: StoredFrame["delivery"];
      try {
        const envelope = Envelope.parse(message.json());
        const carried: unknown = JSON.parse(envelope.payload);
        const frame = DispatchFrame.safeParse(carried);
        const alone = DispatchEvent.safeParse(carried);
        if (frame.success) {
          event = frame.data.event;
          delivery = frame.data.delivery ?? undefined;
        } else if (alone.success) {
          event = alone.data;
        }
      } catch {}
      frames.push({ subject: message.subject, session, event, delivery });
    },
  });
  await connection.flush();
  return {
    frames,
    stop: async () => {
      await connection.drain();
    },
  };
}

export function framesOf(capture: FrameCapture, session: string, post: string): StoredFrame[] {
  return capture.frames.filter(
    (frame) =>
      frame.session === session &&
      (frame.event?.payload["id"] === post || frame.delivery?.["comment_id"] === post)
  );
}

export interface SessionFrameHold {
  readonly url: string;
  stop(): Promise<void>;
}

export async function startSessionFrameHold(
  upstream: string,
  held: ReadonlySet<string>
): Promise<SessionFrameHold> {
  const separator = upstream.lastIndexOf(":");
  const host = upstream.slice(0, separator);
  const port = Number(upstream.slice(separator + 1));
  const sockets = new Set<Socket>();
  const track = (socket: Socket): Socket => {
    sockets.add(socket);
    socket.on("error", () => undefined);
    socket.on("close", () => sockets.delete(socket));
    return socket;
  };
  const server = createServer((client) => {
    track(client);
    const target = track(createConnection({ host, port }));
    client.on("data", (chunk: Buffer) => target.write(chunk));
    client.on("close", () => target.destroy());
    target.on("close", () => client.destroy());
    let unread: Buffer = Buffer.alloc(0);
    target.on("data", (chunk: Buffer) => {
      unread = unread.length === 0 ? chunk : Buffer.concat([unread, chunk]);
      let at = 0;
      for (;;) {
        const lineEnd = unread.indexOf("\r\n", at);
        if (lineEnd === -1) break;
        const line = unread.toString("latin1", at, lineEnd);
        const [op] = line.split(" ", 1);
        let next = lineEnd + 2;
        if (op === "MSG" || op === "HMSG") {
          next += Number(line.slice(line.lastIndexOf(" ") + 1)) + 2;
          if (next > unread.length) break;
          const message = unread.subarray(at, next);
          if ([...held].some((text) => message.includes(text))) {
            at = next;
            continue;
          }
        }
        client.write(unread.subarray(at, next));
        at = next;
      }
      unread = unread.subarray(at);
    });
  });
  const listening = Promise.withResolvers<void>();
  server.once("error", listening.reject);
  server.listen(0, "127.0.0.1", () => listening.resolve());
  await listening.promise;
  const address = server.address();
  if (address === null || typeof address === "string") {
    server.close();
    throw new Error("the session frame hold has no TCP address");
  }
  return {
    url: `nats://127.0.0.1:${address.port}`,
    stop: async () => {
      for (const socket of sockets) socket.destroy();
      const closed = Promise.withResolvers<void>();
      server.close(() => closed.resolve());
      await closed.promise;
    },
  };
}

export async function publishForgedPost(
  hub: StackHub,
  session: string,
  post: string,
  body: string
): Promise<void> {
  const connection = await connectToHub(hub, "release-one-forger");
  try {
    const actor = { id: "alice", kind: "user" };
    const target = `session:${session}`;
    const createdAt = new Date().toISOString();
    const label = `forged-${randomUUID()}`;
    const topic = `notifications.agent.${session}`;
    const envelope = {
      dedupe_key: label,
      event_id: `dispatch-${label}`,
      issued_at: Date.now(),
      payload: JSON.stringify({
        event: {
          id: 0,
          seq: 0,
          type: "comment.created",
          issue_key: null,
          artifact_id: null,
          project: "",
          actor,
          notify: false,
          created_at: createdAt,
          payload: {
            id: post,
            issue_key: null,
            artifact_id: null,
            artifact_name: "",
            direct_session_id: session,
            broadcast_id: null,
            author: actor,
            body,
            reply_to: null,
            answers: null,
            ask_id: null,
            created_at: createdAt,
            edited_at: null,
            deleted_at: null,
            deleted_by: null,
            mentions: [{ target, delivery: "steer", session_id: session }],
            deliveries: [],
            reply_block: null,
          },
        },
        delivery: { attempt: 1, mode: "steer", comment_id: post, target },
      }),
      payload_summary: body,
      source: "dispatch",
      source_event_id: "1",
      topic,
      trace_id: label,
    };
    connection.publish(topic, JSON.stringify(envelope));
    await connection.flush();
  } finally {
    await connection.close();
  }
}

export interface AgentStream {
  runningTurn(): string | undefined;
  stop(): Promise<void>;
}

export async function watchAgentStream(hub: StackHub, session: string): Promise<AgentStream> {
  const connection = await connectToHub(hub, "release-one-live-view");
  let running: string | undefined;
  connection.subscribe(agentStreamFramesSubject(session), {
    callback: (error, message) => {
      if (error !== null) return;
      const frame: unknown = message.json();
      if (isAgentStreamTurnFrame(frame)) {
        running = frame.running && frame.stoppable ? frame.turnId : undefined;
      }
    },
  });
  await connection.flush();
  const control = agentStreamControlSubject(session);
  await connection.request(control, JSON.stringify({ type: "replay", v: AGENT_STREAM_PROTOCOL }));
  const ping = setInterval(() => {
    connection.publish(control, JSON.stringify({ type: "watch", v: AGENT_STREAM_PROTOCOL }));
  }, 5_000);
  return {
    runningTurn: () => running,
    stop: async () => {
      clearInterval(ping);
      await connection.close();
    },
  };
}
