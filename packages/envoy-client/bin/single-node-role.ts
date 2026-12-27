import { isUtf8 } from "node:buffer";
import { constants } from "node:fs";
import { open, readFile } from "node:fs/promises";
import { parseArgs } from "node:util";
import { SESSION_VAR } from "@legion/cipher-client/environment";
import { decodeEnvelope, type Envelope, roleSubject } from "@legion/contracts";
import {
  type CanonicalScope,
  contextId,
  decodeRoleSendAnswer,
  encodeRoleSendRequest,
  isNativeSessionId,
  ROLE_SERVICE_REQUEST_MAX_BYTES,
  type RoleSendAnswer,
  roleMailboxSubject,
  roleSendSubject,
  roleServiceReplyPrefix,
} from "@legion/contracts/envoy-native";
import { type ConnectionOptions, connect, type NatsConnection } from "nats";
import type { RequestCredential } from "../src/bearer";
import { brokerCredential, forgetBrokerSession } from "../src/broker-credential";
import { createConsumerDelivery } from "../src/consumer-delivery";
import { connectListenerRelay } from "../src/listener-relay";
import { brokerNatsCredential } from "../src/nats-credential";
import { exitProcess } from "../src/process-exit";
import { createEnvoyClient, newClientInstanceID } from "../src/transport";

const BOUND_MS = 30_000;
const HELP = `Usage:
  bun single-node-role.js send --session SID --project PROJECT --role ROLE --publication ID --envelope FILE [--scope-projects PROJECT1,PROJECT2]
  bun single-node-role.js receive --session SID --project PROJECT --role ROLE --publication ID --sender SENDER

Run each command as its real session, with that session's AGENT_SECRETS_* environment and private key.
Send uses ENVOY_NATS_URL (comma-separated NATS URLs). Receive uses ENVOY_URL (listener HTTP URL).
The request always declares public-only scope; the broker and service decide authority.
If its public grant also names projects, pass those exact names with --scope-projects; the default is no named projects.

FILE is a saved canonical envelope JSON object with source "agent", source_session and sender.session_id SID,
event_id/source_event_id/dedupe_key/trace_id ID, topic notifications.role.PROJECT.ROLE, integer issued_at,
and nonempty payload_summary. Reuse the unchanged file and ID for an exact same-publication retry.

Receive registers its own consumer relay and soft-claims PROJECT.ROLE under a fresh process id.
Use a separate real holder session, with no other plugin or receiver using that session id.
It refuses an occupied role, writes {ready:true,...} to stderr after claiming, and waits for the specified sender/event.
An unrelated frame is not acknowledged as handled. The receiver unregisters its own process on exit.

Send stdout contains the actual service answer, not proof of holder handling.
Receive stdout contains the actual event, stream and sequence after frame.done() and a relay flush.
Credential, connection, request, receive and cleanup phases each have a 30-second bound.
Exit 0: decoded delivered/stored answer, or matching handled receipt. Exit 1: failure/refusal/unavailable.
Exit 2: invalid command, settings or envelope. No session needs Docker access.
`;

class Failure extends Error {
  constructor(
    readonly code: string,
    readonly status = 1
  ) {
    super(code);
  }
}

interface Coordinates {
  readonly session: string;
  readonly project: string;
  readonly role: string;
  readonly publication: string;
}

type Command = Coordinates &
  (
    | { readonly mode: "send"; readonly envelope: string; readonly projects: readonly string[] }
    | { readonly mode: "receive"; readonly sender: string }
  );

function input(condition: boolean, code: string): asserts condition {
  if (!condition) throw new Failure(code, 2);
}

function command(): Command | undefined {
  const args = process.argv.slice(2);
  if (args.length === 1 && (args[0] === "--help" || args[0] === "-h")) return undefined;
  let parsed: { positionals: string[]; values: Record<string, unknown> };
  try {
    parsed = parseArgs({
      args,
      allowPositionals: true,
      strict: true,
      options: {
        session: { type: "string" },
        project: { type: "string" },
        role: { type: "string" },
        publication: { type: "string" },
        envelope: { type: "string" },
        sender: { type: "string" },
        "scope-projects": { type: "string" },
      },
    });
  } catch {
    throw new Failure("INVALID_ARGUMENTS", 2);
  }
  const { positionals, values } = parsed;
  const mode = positionals[0];
  input(positionals.length === 1 && (mode === "send" || mode === "receive"), "INVALID_COMMAND");
  const text = (key: string): string => {
    const value = values[key];
    input(
      typeof value === "string" && value.length > 0 && value.trim() === value,
      "MISSING_ARGUMENT"
    );
    return value;
  };
  const own = {
    session: text("session"),
    project: text("project"),
    role: text("role"),
    publication: text("publication"),
  };
  input(isNativeSessionId(own.session), "INVALID_SESSION");
  const namedSession = (process.env[SESSION_VAR] ?? "").trim();
  input(namedSession === "" || namedSession === own.session, "SESSION_MISMATCH");
  try {
    roleMailboxSubject(own.project, own.role);
    input(own.project !== "_", "INVALID_ROLE");
    input(/^[a-z0-9][a-z0-9_-]*$/.test(own.role), "INVALID_ROLE");
  } catch {
    throw new Failure("INVALID_ROLE", 2);
  }
  if (mode === "send") {
    input(values.sender === undefined, "INVALID_ARGUMENTS");
    const scopeProjects = values["scope-projects"];
    input(
      scopeProjects === undefined || typeof scopeProjects === "string",
      "INVALID_SCOPE_PROJECTS"
    );
    const projects =
      scopeProjects === undefined
        ? []
        : [...new Set(scopeProjects.split(",").map((project) => project.trim()))].sort();
    try {
      for (const project of projects) {
        input(project !== "_", "INVALID_SCOPE_PROJECTS");
        roleMailboxSubject(project, "scope");
      }
    } catch {
      throw new Failure("INVALID_SCOPE_PROJECTS", 2);
    }
    return { ...own, mode, envelope: text("envelope"), projects };
  }
  input(
    values.envelope === undefined && values["scope-projects"] === undefined,
    "INVALID_ARGUMENTS"
  );
  const sender = text("sender");
  input(isNativeSessionId(sender) && sender !== own.session, "INVALID_SENDER");
  return { ...own, mode, sender };
}

async function bounded<T>(code: string, run: (signal: AbortSignal) => Promise<T>): Promise<T> {
  const stop = new AbortController();
  const expired = Promise.withResolvers<never>();
  const timer = setTimeout(() => {
    expired.reject(new Failure(code));
    stop.abort();
  }, BOUND_MS);
  try {
    return await Promise.race([run(stop.signal), expired.promise]);
  } catch (error) {
    throw error instanceof Failure ? error : new Failure(code);
  } finally {
    clearTimeout(timer);
    stop.abort();
  }
}

async function output(value: unknown, stderr = false): Promise<void> {
  await Bun.write(stderr ? Bun.stderr : Bun.stdout, `${JSON.stringify(value)}\n`);
}

function setting(name: string): string {
  const value = (process.env[name] ?? "").trim();
  input(value !== "", "MISSING_SETTING");
  return value;
}

function serverUrl(value: string, protocols: readonly string[]): string {
  try {
    const url = new URL(value);
    input(
      protocols.includes(url.protocol) &&
        url.hostname !== "" &&
        url.username === "" &&
        url.password === "" &&
        url.search === "" &&
        url.hash === "",
      "INVALID_SERVER_URL"
    );
    return value;
  } catch {
    throw new Failure("INVALID_SERVER_URL", 2);
  }
}

async function envelopeFor(own: Coordinates, file: string): Promise<string> {
  return bounded("ENVELOPE_READ_FAILED", async (signal) => {
    const fileHandle = await open(file, constants.O_RDONLY | constants.O_NONBLOCK);
    let bytes: Buffer;
    try {
      const stat = await fileHandle.stat();
      input(stat.isFile(), "ENVELOPE_NOT_REGULAR_FILE");
      input(stat.size <= ROLE_SERVICE_REQUEST_MAX_BYTES, "ENVELOPE_TOO_LARGE");
      bytes = await readFile(fileHandle, { signal });
    } finally {
      await fileHandle.close();
    }
    input(bytes.length <= ROLE_SERVICE_REQUEST_MAX_BYTES, "ENVELOPE_TOO_LARGE");
    input(isUtf8(bytes), "INVALID_ENVELOPE");
    const body = bytes.toString("utf8");
    let event: Envelope;
    try {
      event = decodeEnvelope(body);
    } catch {
      throw new Failure("INVALID_ENVELOPE", 2);
    }
    input(
      event.source === "agent" &&
        event.source_session === own.session &&
        event.sender?.session_id === own.session,
      "ENVELOPE_IDENTITY_MISMATCH"
    );
    input(
      event.event_id === own.publication &&
        event.source_event_id === own.publication &&
        event.dedupe_key === own.publication &&
        event.trace_id === own.publication,
      "ENVELOPE_PUBLICATION_MISMATCH"
    );
    input(event.topic === roleSubject(own.project, own.role), "ENVELOPE_TOPIC_MISMATCH");
    return body;
  });
}

async function send(own: Extract<Command, { mode: "send" }>): Promise<number> {
  const envelope = await envelopeFor(own, own.envelope);
  const scope: CanonicalScope = {
    scope: "public",
    read_only: false,
    approve_only: false,
    projects: own.projects,
    owner: "",
    binding_generation: 0,
  };
  const context = contextId(
    own.session,
    scope.scope,
    scope.read_only,
    scope.projects,
    scope.owner,
    scope.binding_generation
  );
  const subject = roleSendSubject("session", own.session, context);
  const prefix = roleServiceReplyPrefix("session", own.session, context);
  const reply = `${prefix}.${crypto.randomUUID()}`;
  let body: string;
  try {
    body = encodeRoleSendRequest({
      publication_id: own.publication,
      role: own.role,
      project: own.project,
      envelope,
      delivery_mode: "ordinary",
      authority: { scope },
    });
  } catch {
    throw new Failure("INVALID_REQUEST", 2);
  }
  const servers = setting("ENVOY_NATS_URL")
    .split(",")
    .map((server) => serverUrl(server.trim(), ["nats:", "tls:"]));
  const credential = brokerNatsCredential(process.env, own.session, "NATS_AUTH", BOUND_MS);
  let connection: NatsConnection | undefined;
  try {
    await bounded("CREDENTIAL_FAILED", (signal) =>
      credential.ready({ life: signal, boundMs: BOUND_MS })
    );
    connection = await bounded("CONNECT_FAILED", async (signal) => {
      const options: ConnectionOptions & { abandonSignal: AbortSignal } = {
        servers,
        name: "single-node-role-send",
        authenticator: (nonce) => credential.authenticator(nonce),
        inboxPrefix: prefix,
        reconnect: false,
        timeout: BOUND_MS,
        ignoreClusterUpdates: true,
        abandonSignal: signal,
      };
      const dialing = connect(options);
      void dialing
        .then((late) => (signal.aborted ? late.close() : undefined))
        .catch(() => undefined);
      const opened = await dialing;
      credential.admitted();
      return opened;
    });
    const opened = connection;
    const message = await bounded("REQUEST_FAILED", () =>
      opened.request(subject, new TextEncoder().encode(body), {
        noMux: true,
        reply,
        timeout: BOUND_MS,
      })
    );
    const serviceCode = message.headers?.get("Nats-Service-Error-Code") ?? "";
    if (serviceCode !== "") throw new Failure("SERVICE_REFUSED");
    let answer: RoleSendAnswer;
    try {
      answer = decodeRoleSendAnswer(message.data);
    } catch {
      throw new Failure("INVALID_SERVICE_ANSWER");
    }
    if (answer.publication_id !== own.publication) throw new Failure("ANSWER_PUBLICATION_MISMATCH");
    await output({
      session: own.session,
      publication: own.publication,
      project: own.project,
      role: own.role,
      subject,
      reply,
      context,
      answer,
    });
    return answer.outcome === "delivered" || answer.outcome === "stored" ? 0 : 1;
  } catch (error) {
    throw error instanceof Failure ? error : new Failure("REQUEST_FAILED");
  } finally {
    const opened = connection;
    if (opened !== undefined) await bounded("CLEANUP_FAILED", () => opened.close());
  }
}

async function receive(own: Extract<Command, { mode: "receive" }>): Promise<number> {
  const url = serverUrl(setting("ENVOY_URL"), ["http:", "https:"]);
  const baseCredential = brokerCredential(process.env, own.session);
  let phase: AbortSignal | undefined;
  const credential: RequestCredential = {
    ...baseCredential,
    allowAnonymousFallback: false,
    headers: (method, target, session, signal) =>
      baseCredential.headers(
        method,
        target,
        session,
        phase === undefined
          ? signal
          : AbortSignal.any([phase, ...(signal === undefined ? [] : [signal])])
      ),
  };
  const instance = newClientInstanceID();
  const client = createEnvoyClient({
    baseUrl: url,
    fetch: (target, init) =>
      fetch(target, {
        ...init,
        signal: AbortSignal.any([
          ...(phase === undefined ? [] : [phase]),
          ...(init?.signal == null ? [] : [init.signal]),
        ]),
      }),
    credential,
    retry: false,
    timeoutMs: BOUND_MS,
  });
  const received = Promise.withResolvers<{
    event: Envelope;
    stream: string;
    sequence: number;
    subject: string;
  }>();
  void received.promise.catch(() => undefined);
  const relay = await bounded("CONNECT_FAILED", (signal) => {
    phase = signal;
    return connectListenerRelay(
      {
        url,
        session: own.session,
        credential,
        outage: { refused: () => received.reject(new Failure("RELAY_REFUSED")) },
        log: () => undefined,
      },
      signal
    );
  });
  phase = undefined;
  let registered = false;
  const delivery = createConsumerDelivery({
    sessionID: own.session,
    host: {
      deliver(frame) {
        let event: Envelope;
        try {
          event = decodeEnvelope(frame.data);
        } catch {
          frame.nak();
          received.reject(new Failure("INVALID_RECEIVED_EVENT"));
          return;
        }
        if (
          event.event_id !== own.publication ||
          event.source_event_id !== own.publication ||
          event.source !== "agent" ||
          event.source_session !== own.sender ||
          event.sender?.session_id !== own.sender ||
          event.topic !== roleSubject(own.project, own.role)
        ) {
          frame.nak();
          received.reject(new Failure("UNEXPECTED_RECEIVED_EVENT"));
          return;
        }
        frame.done();
        received.resolve({
          event,
          stream: frame.streamID,
          sequence: frame.streamSeq,
          subject: frame.subject,
        });
      },
      gap: () => received.reject(new Failure("RECEIVE_GAP")),
      log: () => received.reject(new Failure("RECEIVE_FAILED")),
    },
    publish: (reply, body) => relay.publish(reply, new TextEncoder().encode(body)),
    ledger: { delivered: () => false, liveFailed: async () => false },
    persist: () => false,
  });
  const subscription = relay.subscribe(delivery.subject);
  const consuming = (async () => {
    try {
      for await (const message of subscription) delivery.receive(message);
    } catch {
      received.reject(new Failure("RELAY_CLOSED"));
    }
  })();
  try {
    await bounded("REGISTER_FAILED", async (signal) => {
      phase = signal;
      await relay.flush();
      registered = true;
      const result = await client.subscribe({
        sessionID: own.session,
        directory: process.cwd(),
        topics: [],
        port: 0,
        title: "Single-node role receiver",
        capabilities: ["steer"],
        driving: true,
        delivery: delivery.registration(),
        clientInstanceID: instance,
        plugin: { name: "single-node-role", version: "0.0.0" },
      });
      delivery.answered(result.delivery);
    });
    const claim = await bounded("CLAIM_FAILED", (signal) => {
      phase = signal;
      return client.setRole({
        sessionID: own.session,
        role: `${own.project}.${own.role}`,
        soft: true,
        clientInstanceID: instance,
      });
    });
    phase = undefined;
    if (!claim.claimed) throw new Failure("ROLE_OCCUPIED");
    await output(
      {
        ready: true,
        session: own.session,
        publication: own.publication,
        project: own.project,
        role: own.role,
      },
      true
    );
    const receipt = await bounded("RECEIVE_TIMEOUT", () => received.promise);
    await bounded("RECEIPT_FLUSH_FAILED", () => relay.flush());
    await output({
      session: own.session,
      publication: own.publication,
      project: own.project,
      role: own.role,
      ...receipt,
    });
    return 0;
  } finally {
    delivery.close();
    subscription.unsubscribe();
    try {
      if (registered) {
        await bounded("CLEANUP_FAILED", (signal) => {
          phase = signal;
          return client.unregisterSession({
            sessionID: own.session,
            clientInstanceID: instance,
            timeoutMs: BOUND_MS,
          });
        });
      }
    } finally {
      await relay.close();
      await consuming;
    }
  }
}

async function main(): Promise<number> {
  let own: Command | undefined;
  try {
    own = command();
    if (own === undefined) {
      await Bun.write(Bun.stdout, HELP);
      return 0;
    }
    return await (own.mode === "send" ? send(own) : receive(own));
  } catch (error) {
    const failure = error instanceof Failure ? error : new Failure("OPERATION_FAILED");
    await output({ error: failure.code }, true);
    return failure.status;
  } finally {
    if (own !== undefined) forgetBrokerSession(own.session);
  }
}

await exitProcess(await main(), BOUND_MS);
