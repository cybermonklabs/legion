import { randomUUID } from "node:crypto";
import { mkdirSync, mkdtempSync, writeFileSync } from "node:fs";
import { cp, mkdir, readFile, rm } from "node:fs/promises";
import { createConnection, createServer, type Socket } from "node:net";
import * as path from "node:path";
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
import { decode } from "@toon-format/toon";
import type { Server, Subprocess } from "bun";
import { connect, type NatsConnection, StringCodec } from "nats";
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
import { DELIVER_SUBJECT_PREFIX } from "../src/consumer-delivery";
import { hasErrnoCode } from "../src/errors";
import { SESSION_ANSWERS_MARKER } from "../src/session-answers";

const CHECKOUT = path.resolve(import.meta.dir, "../../..");

/** The `dispatch` command's source entry, which the sessions' shells run. */
const DISPATCH_ENTRY = path.join(CHECKOUT, "packages", "envoy-client", "bin", "dispatch.ts");

/** Dispatch's principal at the listener: the subject of the token it presents there. */
const DISPATCH_PRINCIPAL = "system:serviceaccount:dispatch:release-one-stack";
const LISTENER_AUDIENCE = "release-one-stack-listener";

/** The identity Dispatch presents to the listener, and the settings the listener trusts it by. */
export interface ListenerIdentity {
  /** The file of Dispatch's token, as `ENVOY_ACCOUNT_TOKEN_FILE` takes it. */
  readonly tokenFile: string;
  /** The bearer every other caller presents (`ENVOY_API_TOKEN`): a listener that takes any
   *  credential refuses a request that carries none, so a session needs one to register. */
  readonly sessionToken: string;
  /** The listener's settings that admit Dispatch's token as its own principal and the session
   *  bearer as every other caller's credential. */
  readonly listenerEnv: Readonly<Record<string, string>>;
  stop(): Promise<void>;
}

function base64url(bytes: Uint8Array | string): string {
  return Buffer.from(bytes).toString("base64url");
}

/**
 * An OIDC issuer of the test's own on loopback, and a token it signed for Dispatch's principal,
 * written to a file under `directory`. A listener given `listenerEnv` takes that principal's sends
 * with the source `dispatch`, which every send of a Dispatch post carries and which a listener
 * with no `ENVOY_DISPATCH_PRINCIPAL` refuses from any caller.
 */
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
  // fixture-secret-next-line: a token this file's issuer signs for the listener to check against its keys, which only the Dispatch server reads; no client holds it, and its signature is made with a key drawn for this run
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

/** A stand-in for the secrets broker of the host the test runs on. */
export interface HostBroker {
  /** The settings a pod gives its own processes to trade credentials at its broker
   *  (`AGENT_SECRETS_*`, `DISPATCH_TOKEN_BROKER`), naming this stand-in. */
  readonly env: Readonly<Record<string, string>>;
  /** Every request it took, as `<method> <path>`. */
  readonly calls: readonly string[];
  stop(): Promise<void>;
}

/**
 * Starts a stand-in for the host's secrets broker on loopback, which records each request and
 * answers 503. With the test's own environment naming it, a process the stack started from the
 * host's environment rather than its own trades there, and the stand-in records the call.
 */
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
  // fixture-secret-next-line: a made-up machine token the stand-in broker never checks, so a call that presents it is only recorded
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

/** One request a recording proxy forwarded, and what its upstream answered. */
export interface RecordedRequest {
  readonly method: string;
  readonly path: string;
  readonly search: string;
  readonly userAgent: string;
  readonly body: string;
  readonly status: number;
}

/** A proxy in front of one Dispatch server that records every request it forwards. */
export interface RecordingProxy {
  /** `http://127.0.0.1:<port>`, the URL a client reaches the server at through the proxy. */
  readonly url: string;
  /** Every request so far, oldest first. */
  readonly requests: readonly RecordedRequest[];
  /** Resolves once each request it is forwarding now is recorded with its upstream's answer: a
   *  server commits a write before its answer reaches the proxy. */
  settled(): Promise<void>;
  stop(): Promise<void>;
}

/** A request the proxy took, as its holds and its upstream choice read it. */
export interface ProxiedRequest {
  readonly method: string;
  readonly path: string;
  readonly body: string;
}

/** Where a proxy keeps a request back. Each answers undefined to let the request pass. */
export interface ProxyHolds {
  /** Holds a request before it is forwarded until the promise settles: `drop` then answers 503
   *  and forwards nothing. */
  readonly before?: (request: ProxiedRequest) => Promise<"forward" | "drop"> | undefined;
}

/**
 * Starts a proxy on loopback that forwards each request to `upstream(request)`, a server's own
 * `http://127.0.0.1:<port>`, and records it with the status the server answered. The forwarded
 * request names the server's own address as its `Host`, which a cookie stack requires of every
 * request, and carries no forwarding header. An answer passes back as the server sent it, gzip and
 * all, so the client decodes it once. While that server does not run, the proxy answers 502, as the
 * proxy in front of a stopped Dispatch does. `holds` keeps a request back.
 */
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
      if ((await holds.before?.(taken)) === "drop") {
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

/** Whether `route`, a request's path, is one of Dispatch's message routes, at either version. */
export function isMessageRoute(route: string): boolean {
  return /^\/api\/v[12]\/(messages|issues\/[^/]+\/messages|agents\/[^/]+\/messages)(\/|$)/.test(
    route
  );
}

/** One Messages request a session or its host sent the stand-in model. */
export interface ModelTurn {
  /** The session the request came from, by the label its base URL names. */
  readonly label: string;
  readonly request: Request;
  /** The newest message the turn was started on, as JSON (`newestMessage`). */
  readonly newest: string;
  /** Whether that message is a tool's result, which ends a step the model asked for. */
  readonly afterTool: boolean;
}

/** What the stand-in answers a turn with, or undefined to leave it to the next answerer. */
export type ModelAnswer = (
  turn: ModelTurn
) => readonly Block[] | undefined | Promise<readonly Block[] | undefined>;

/** The label of the stand-in's turns Dispatch itself asks, for Rewrite and Define. */
export const DISPATCH_MODEL_LABEL = "dispatch";

/** The stand-in model every session of the stack reads its turns from. */
export interface StubModel {
  /** The base URL a session labelled `label` reads its model at: Oh My Pi's provider takes it
   *  with `/anthropic` after it, Codex's with `/openai/v1`, and Claude Code's `ANTHROPIC_BASE_URL`
   *  takes it as it is. */
  baseFor(label: string): string;
  /** The base URL Dispatch's own model calls go to (`DISPATCH_TEST_MODEL_URL`), whose turns are
   *  labelled {@link DISPATCH_MODEL_LABEL}. */
  readonly root: string;
  /** Every model request so far, oldest first; one of Codex's Responses API holds its items as
   *  `messages` too, in the shape of the Messages API. */
  readonly turns: readonly ModelTurn[];
  /** Adds an answerer, asked before every earlier one. */
  answer(answer: ModelAnswer): void;
  stop(): Promise<void>;
}

const MessagesBody = z.record(z.string(), z.unknown());

/** Every string `value` holds, in order, its JSON escapes undone. */
export function stringsIn(value: unknown): string[] {
  if (typeof value === "string") return [value];
  if (Array.isArray(value)) return value.flatMap(stringsIn);
  if (typeof value === "object" && value !== null) return Object.values(value).flatMap(stringsIn);
  return [];
}

/** The text a turn's newest message holds, its JSON escapes undone. */
export function newestText(turn: ModelTurn): string {
  return stringsIn(JSON.parse(turn.newest)).join("\n");
}

/** A message's text: its string, or its text blocks one per line, as pi-envoy places a list. */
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

/** Whether a message of `turn`'s request other than a list of people's answers holds `text`: the
 *  newest message, or an earlier one, such as a card the session showed with no turn of its own
 *  and read in its next. */
export function readsOutsideLists(turn: ModelTurn, text: string): boolean {
  return ownMessages(turn.request.body).some((message) => {
    const said = messageText(message);
    return !said.startsWith(SESSION_ANSWERS_MARKER) && said.includes(text);
  });
}

/** The messages of `turn`'s request after the model's last reply. */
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

/** What `turn`'s request brings the model since its last reply, its JSON escapes undone: each
 *  message after that reply but the lists of people's answers. Inputs that reach a session at one
 *  step, such as cards folded in beside a tool's result, are messages of their own there, and the
 *  newest message can be one that holds no text. */
export function newInputText(turn: ModelTurn): string {
  return sinceReply(turn)
    .filter((message) => !messageText(message).startsWith(SESSION_ANSWERS_MARKER))
    .flatMap(stringsIn)
    .join("\n");
}

/** Oh My Pi's notice before a person's input that reaches a turn already running. */
const INTERJECTION_NOTICE = /^(?:<system-notice>[\s\S]*?<\/system-notice>\s*)+/;

/**
 * Whether `turn`'s request brings post `post`, whose stored body is `body`, after the model's last
 * reply as the person's own words, as a session injects a post it took: Oh My Pi's user message is
 * the body itself, behind its notice of an interjection where a turn was running, and Claude Code's
 * is claude-envoy's quote of a Dispatch message as the person's own words (`quotedUnread`,
 * claude-envoy hooks/mod-protocol.ts). A card of the post is neither.
 */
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

/** What one card of a comment shows an agent of it. */
export interface CommentCard {
  readonly type: string;
  /** The attempt of the mention it delivers; undefined in the comment's ordinary copy. */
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

/** The cards in `turn`'s request that name comment `post` as the comment they carry, oldest first:
 *  a reply on an ask names it as `comment`, any other comment as its payload's `id`. Oh My Pi's
 *  request holds each card as a message of its own, the card's text alone. */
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

/** How many times `text` stands in `list`. */
export function timesIn(list: string, text: string): number {
  return list.split(text).length - 1;
}

/** The list of people's answers a Claude Code session's start hook added to `turn`'s request
 *  (`hookSpecificOutput.additionalContext`): the newest text of the request from the list's
 *  marker on, or undefined where the request holds none. */
export function sessionStartList(turn: ModelTurn): string | undefined {
  const holding = stringsIn([turn.request.body.system, turn.request.body.messages]).findLast(
    (text) => text.includes(SESSION_ANSWERS_MARKER)
  );
  return holding?.slice(holding.lastIndexOf(SESSION_ANSWERS_MARKER));
}

const ResponsesInput = z.array(z.record(z.string(), z.unknown()));

function messagesOf(input: unknown): unknown[] {
  return ResponsesInput.parse(input).flatMap((item): unknown[] => {
    switch (item.type) {
      case "message":
        return [{ role: item.role, content: [{ type: "text", text: messageText(item) }] }];
      case "function_call":
        return [
          {
            role: "assistant",
            content: [
              { type: "tool_use", id: item.call_id, name: item.name, input: item.arguments },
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
                tool_use_id: item.call_id,
                content: messageText({ content: item.output }),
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

/**
 * Starts the stand-in model on loopback. A turn is answered by the newest answerer that answers
 * it; a turn none answers gets `Done.` after a tool's result and `Noted.` otherwise, so every
 * session's turn ends and no turn reaches a real model. A request whose body asks no stream is
 * answered whole, as Claude Code's side calls and Dispatch's own ask.
 */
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
      const body = responses ? { ...sent, messages: messagesOf(sent.input) } : sent;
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
      if (body.stream !== true) {
        return Response.json({
          id,
          type: "message",
          role: "assistant",
          model: body.model,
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

/** A shell command step, in the tool shape each host runs it: Oh My Pi's `bash` with the intent
 *  every tool of its takes, and Claude Code's `Bash`. */
export function shellStep(host: "omp" | "claude", command: string): Block {
  return host === "omp"
    ? { type: "tool_use", name: "bash", input: { i: "Answering the post", command } }
    : { type: "tool_use", name: "Bash", input: { command, description: "Answer the post" } };
}

/**
 * A directory holding the `dispatch` command a session's shell runs where its plugin ships none
 * (this checkout's source entry on the Bun that runs the test), and `bun`, which the `dispatch` an
 * Oh My Pi session's pi-envoy ships runs its CLI with.
 */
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

/** What every session of the stack is started against. */
export interface SessionStack {
  /** The Envoy listener's URL. */
  readonly envoyUrl: string;
  /** The bearer the session presents to the listener (`ListenerIdentity.sessionToken`). */
  readonly envoyToken: string;
  /** The NATS the listener and the sessions share. */
  readonly natsUrl: string;
  /** The Dispatch the session reaches: a recording proxy's URL. */
  readonly dispatchUrl: string;
  /** The bearer the session presents to Dispatch. */
  readonly token: string;
  readonly model: StubModel;
  /** The directory holding the `dispatch` command (`dispatchCommandBin`). */
  readonly bin: string;
  /** The pi-envoy bundle every Oh My Pi session loads (`builtPiEnvoy`). */
  readonly extension: string;
}

/** GETs `route` from the stack's listener with the bearer a session presents there. */
export function listenerGet(stack: SessionStack, route: string): Promise<Response> {
  return fetch(`${stack.envoyUrl}${route}`, {
    headers: { Authorization: `Bearer ${stack.envoyToken}` },
  });
}

const RegistryEntry = z.object({
  capabilities: z.array(z.string()).nullish(),
});

/** The listener's entry for `session` while it is live, or undefined before it registers. */
export async function liveEntry(
  stack: SessionStack,
  session: string
): Promise<z.infer<typeof RegistryEntry> | undefined> {
  const response = await listenerGet(stack, `/v1/registry/${encodeURIComponent(session)}`);
  if (!response.ok) return undefined;
  return RegistryEntry.parse(await response.json());
}

/** A real Oh My Pi session with this checkout's pi-envoy. */
export interface OmpSession {
  readonly label: string;
  /** Its session id, as it registered with the listener. */
  readonly sid: string;
  /** Sends one RPC command. */
  send(command: Record<string, unknown>): void;
  /** Resolves once omp says its session is settled: no turn runs and none is queued, so a prompt
   *  sent next starts a turn of its own. */
  settled(): Promise<void>;
  /** Ends it, as a session that closes does. */
  end(): Promise<void>;
}

const OmpState = z.object({ sessionId: z.string(), isSettled: z.boolean().optional() });

/**
 * Starts the real Oh My Pi (`binary`) in RPC mode with the stack's pi-envoy build alone loaded,
 * its model the stand-in under `label`, on the stack's listener and NATS, reaching Dispatch through
 * the stack's proxy, and resolves once the listener lists the session live.
 */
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
        ENVOY_NATS_URL: stack.natsUrl,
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
  const state = async (): Promise<z.infer<typeof OmpState>> => {
    const id = randomUUID();
    const answered = Promise.withResolvers<Record<string, unknown>>();
    waiting.set(id, answered.resolve);
    try {
      rpc.send({ type: "get_state", id });
      return OmpState.parse((await Promise.race([answered.promise, rpc.closed])).data);
    } finally {
      waiting.delete(id);
    }
  };
  const { sessionId: sid } = await state();
  await until(`Oh My Pi session ${label} (${sid}) to register with the listener`, async () =>
    Promise.race([liveEntry(stack, sid), rpc.closed])
  );
  return {
    label,
    sid,
    send: (command) => rpc.send(command),
    settled: async () => {
      await until(`Oh My Pi session ${label} (${sid}) to settle`, async () =>
        (await state()).isSettled === true ? true : undefined
      );
    },
    end: () => rpc.end(),
  };
}

/**
 * A copy of the plugin at `plugin` at `copy`, each file its own. Every file of a Bazel test's
 * runfiles is a link into the output tree: Claude Code loads no hooks module that resolves outside
 * the plugin's directory ("Path escapes plugin directory"), so a session given the runfile itself
 * runs without the mod and never takes BTW; and pi-envoy runs the `dispatch` beside its bundle.
 */
export async function ownPluginCopy(plugin: string, copy: string): Promise<string> {
  await cp(plugin, copy, { recursive: true, dereference: true });
  return copy;
}

/** The directory `directory` with the packed plugin `pack` (`bun pm pack`'s tarball) unpacked in
 *  it, under `package/`. */
export async function unpackedPlugin(pack: string, directory: string): Promise<string> {
  await mkdir(directory, { recursive: true });
  const child = Bun.spawn(["tar", "-xzf", pack, "-C", directory], {
    stdout: "ignore",
    stderr: "pipe",
  });
  const [stderr, code] = await Promise.all([new Response(child.stderr).text(), child.exited]);
  if (code !== 0) throw new Error(`tar exited ${code} on ${pack}: ${stderr}`);
  return directory;
}

/** The bundle Oh My Pi loads of the pi-envoy package unpacked at `plugin` (under `package/`), as
 *  its manifest names it (`omp.extensions`). */
export async function builtPiEnvoy(plugin: string): Promise<string> {
  const root = path.join(plugin, "package");
  const manifest = z
    .object({ omp: z.object({ extensions: z.tuple([z.string()]) }) })
    .parse(JSON.parse(await readFile(path.join(root, "package.json"), "utf8")));
  return path.join(root, manifest.omp.extensions[0]);
}

/** The lines of Claude Code's debug log at `log` that say why a part of a plugin did not run: a
 *  module it refused to load, and what the plugin's MCP server wrote to its standard error. Each
 *  is told once, without the time Claude Code wrote it at. */
async function pluginComplaints(log: string): Promise<string> {
  const lines = (await readFile(log, "utf8").catch(() => ""))
    .split("\n")
    .filter((line) => line.includes("Plugin loading errors") || line.includes("Server stderr"))
    .map((line) => line.slice(line.indexOf(" ") + 1));
  return lines.length === 0
    ? `${log} holds no plugin loading error and nothing the MCP server wrote to its stderr`
    : [...new Set(lines)].join("\n");
}

/** A real Claude Code session with this checkout's claude-envoy, driven in stream-json. */
export interface ClaudeSession {
  readonly label: string;
  readonly sid: string;
  /** The directory holding its home, its configuration (and the plugin's data in it), its work
   *  directory and its state, which a resumed session takes over. */
  readonly root: string;
  /** Sends one user turn on its input. */
  turn(message: string): void;
  end(): Promise<void>;
}

/**
 * Starts the real Claude Code (`binary`) under session id `sid` with the plugin `plugin`, its
 * model the stand-in under `label`, on the stack's listener and NATS, reaching Dispatch through
 * `stack.dispatchUrl`, and resolves once the listener lists it live with its mod connected (it
 * takes BTW only then). Its root is under /tmp, where the mod's socket path fits. Given `resumed`,
 * an ended session of `sid`, it resumes that conversation in its root, so the plugin's records of
 * it are the ones that session kept and its start hook runs again. Claude Code writes its debug
 * log in the root, and a session that never registers so names what Claude Code and the plugin's
 * channel server refused.
 */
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
        PATH: `${stack.bin}:${process.env.PATH ?? "/usr/local/bin:/usr/bin:/bin"}`,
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
        ENVOY_NATS_URL: stack.natsUrl,
        // The mod's shortest poll pass (`POLL_FLOOR_MS`, claude-envoy hooks/mod.ts), so a turn
        // queued behind another starts without waiting out the default hold.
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
    end: async () => {
      child.stdin.end();
      await child.exited;
    },
  };
}

interface CodexSession {
  readonly label: string;
  readonly sid: string;
  /** Pastes `message` into Codex's terminal and presses Enter, as a person does: Codex reads what
   *  `codex queue` hands an idle session only every ten seconds. */
  prompt(message: string): void;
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
    PATH: `${stack.bin}:${process.env.PATH ?? "/usr/local/bin:/usr/bin:/bin"}`,
    HOME: home,
    CODEX_HOME: codexHome,
    XDG_CONFIG_HOME: path.join(home, ".config"),
    XDG_STATE_HOME: path.join(home, ".local", "state"),
    DISPATCH_URL: stack.dispatchUrl,
    DISPATCH_TOKEN: stack.token,
    DISPATCH_STATE_DIR: state,
    ENVOY_URL: stack.envoyUrl,
    ENVOY_TOKEN: stack.envoyToken,
    ENVOY_NATS_URL: stack.natsUrl,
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
      prompt: (message) => {
        terminal.write(`\u001b[200~${message}\u001b[201~`);
        terminal.write("\r");
      },
    };
  } catch (error) {
    throw new Error(
      `${error instanceof Error ? error.message : String(error)}\nCodex's screen:\n${screen.slice(-4_000)}`,
      { cause: error }
    );
  }
}

/** One frame stored on a session's own subject. */
export interface StoredFrame {
  readonly subject: string;
  /** The session whose subject it is. */
  readonly session: string;
  /** The Dispatch event the frame carries, read from its envelope; undefined for a frame that
   *  carries no Dispatch event. */
  readonly event: { readonly type: string; readonly payload: Record<string, unknown> } | undefined;
  readonly delivery: Record<string, unknown> | undefined;
}

const Envelope = z.object({ payload: z.string() });
const DispatchEvent = z.object({ type: z.string(), payload: z.record(z.string(), z.unknown()) });
const DispatchFrame = z.object({
  event: DispatchEvent,
  delivery: z.record(z.string(), z.unknown()).nullish(),
});

/** Every frame stored on a session's subject since the capture began. */
export interface FrameCapture {
  readonly frames: readonly StoredFrame[];
  stop(): Promise<void>;
}

/**
 * Subscribes `notifications.agent.>` on `natsUrl`, the subjects the listener stores each session's
 * frames on, and keeps every frame, with the Dispatch event and delivery its envelope carries: a
 * delivery's frame carries `{event, delivery}`, and a copy Dispatch's outbox publishes itself
 * carries the event alone (`envelope`, internal/dispatch/outbox/publisher.go).
 */
export async function captureFrames(natsUrl: string): Promise<FrameCapture> {
  const connection: NatsConnection = await connect({
    servers: natsUrl,
    name: "release-one-frames",
  });
  const frames: StoredFrame[] = [];
  const codec = StringCodec();
  connection.subscribe("notifications.agent.>", {
    callback: (error, message) => {
      if (error !== null) return;
      const session = message.subject.slice("notifications.agent.".length);
      let event: StoredFrame["event"];
      let delivery: StoredFrame["delivery"];
      try {
        const envelope = Envelope.parse(JSON.parse(codec.decode(message.data)));
        const carried: unknown = JSON.parse(envelope.payload);
        const frame = DispatchFrame.safeParse(carried);
        const alone = DispatchEvent.safeParse(carried);
        if (frame.success) {
          event = frame.data.event;
          delivery = frame.data.delivery ?? undefined;
        } else if (alone.success) {
          event = alone.data;
        }
      } catch {
        // A frame that is no Dispatch envelope is kept with no event.
      }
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

/** The frames of `capture` stored for `session` that carry post `post`. */
export function framesOf(capture: FrameCapture, session: string, post: string): StoredFrame[] {
  return capture.frames.filter(
    (frame) =>
      frame.session === session &&
      (frame.event?.payload.id === post || frame.delivery?.comment_id === post)
  );
}

/** A proxy in front of the stack's NATS that keeps some relay frames from the sessions behind it. */
export interface RelayFrameHold {
  /** `nats://127.0.0.1:<port>`, the URL a session reaches the stack's NATS at through the proxy. */
  readonly url: string;
  stop(): Promise<void>;
}

/**
 * Starts a proxy on loopback in front of the NATS at `upstream` (`host:port`) that passes every
 * byte on but a message on a session's relay subject (`DELIVER_SUBJECT_PREFIX`) whose bytes hold a
 * text of `held`: a session behind the proxy is not sent that frame. The proxy drops such a frame
 * rather than keeping it back, since a connection's messages are one ordered stream and a frame
 * kept in it would keep every later one too. The listener sends again each frame the session did
 * not answer (after its receipt wait and the relay's pause, and at the session's next
 * registration), so the session is sent it once its text has left `held`.
 */
export async function startRelayFrameHold(
  upstream: string,
  held: ReadonlySet<string>
): Promise<RelayFrameHold> {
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
        const [op, subject = ""] = line.split(" ", 2);
        let next = lineEnd + 2;
        if (op === "MSG" || op === "HMSG") {
          // The line's last field is the size of what follows it: the payload, or the headers and
          // the payload.
          next += Number(line.slice(line.lastIndexOf(" ") + 1)) + 2;
          if (next > unread.length) break;
          const message = unread.subarray(at, next);
          if (
            subject.startsWith(DELIVER_SUBJECT_PREFIX) &&
            [...held].some((text) => message.includes(text))
          ) {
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
    throw new Error("the relay frame hold has no TCP address");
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

/**
 * Publishes, on `session`'s own subject of the stack's NATS, a frame forged to look like a direct
 * post's: a targeted `comment.created` that names `post`'s real attempt 1 to the session, carrying
 * `body` in place of the words Dispatch stored, as any publisher on the subject could write it. The
 * stream stores it, and the listener relays it to the session as it relays any frame there.
 */
export async function publishForgedPost(
  natsUrl: string,
  session: string,
  post: string,
  body: string
): Promise<void> {
  const connection = await connect({ servers: natsUrl, name: "release-one-forger" });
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
    connection.publish(topic, StringCodec().encode(JSON.stringify(envelope)));
    await connection.flush();
  } finally {
    await connection.close();
  }
}

/** A session's live view, read as Dispatch's relay reads it. */
export interface AgentStream {
  /** The id of the turn the session's newest turn frame says runs and can be stopped. */
  runningTurn(): string | undefined;
  stop(): Promise<void>;
}

/**
 * Arms `session`'s live view as a viewer does: a `replay` on its control subject, then a `watch`
 * inside each watch window, and keeps its turn frames, so a row can name the turn a Stop is for.
 */
export async function watchAgentStream(natsUrl: string, session: string): Promise<AgentStream> {
  const connection = await connect({ servers: natsUrl, name: "release-one-live-view" });
  const codec = StringCodec();
  let running: string | undefined;
  connection.subscribe(agentStreamFramesSubject(session), {
    callback: (error, message) => {
      if (error !== null) return;
      const frame: unknown = JSON.parse(codec.decode(message.data));
      if (isAgentStreamTurnFrame(frame)) {
        running = frame.running && frame.stoppable ? frame.turnId : undefined;
      }
    },
  });
  await connection.flush();
  const control = agentStreamControlSubject(session);
  await connection.request(
    control,
    codec.encode(JSON.stringify({ type: "replay", v: AGENT_STREAM_PROTOCOL }))
  );
  const ping = setInterval(() => {
    connection.publish(
      control,
      codec.encode(JSON.stringify({ type: "watch", v: AGENT_STREAM_PROTOCOL }))
    );
  }, 5_000);
  return {
    runningTurn: () => running,
    stop: async () => {
      clearInterval(ping);
      await connection.close();
    },
  };
}
