import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { createHash } from "node:crypto";
import { closeSync, mkdirSync, openSync, readFileSync } from "node:fs";
import * as path from "node:path";
import { thumbprintOf } from "@legion/cipher-client/test/sign-ins";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { settled, timeLeft, until } from "@legion/test-fixtures/wait";
import { jetstreamManager } from "@nats-io/jetstream";
import { type NatsConnection, nkeyAuthenticator } from "@nats-io/nats-core";
import { connect } from "@nats-io/transport-node";
import type { Subprocess } from "bun";
import { dispatchCliEnvironment } from "../../test/dispatch-child-environment";
import { DISPATCH_SOURCE_ENTRY } from "../../test/dispatch-entry";
import {
  awaitReady,
  checkoutBinaries,
  envoyStackEnabled,
  natsdAddresses,
  stopProcess,
  useEnvoyStackDirectory,
} from "../../test/envoy-stack";
import { rightsTo } from "../../test/native/rights";
import { SessionHubService } from "../../test/native/session-hub-service";
import { MAILBOX_STREAM } from "../../test/native/session-hub-sources";

const SESSION = "ses_outside";
const RIGHTS = rightsTo("ACME");
const TOKEN_LIFE_S = 6;
const directory = useEnvoyStackDirectory();

/** Stands in for Dispatch's token route and for the broker's answer about the tokens that it gave. */
class TokenServer {
  readonly agentToken = fixtureSecret("dsp");
  readonly given: { readonly value: string; readonly jkt: string; readonly endsAt: number }[] = [];
  readonly proofs: string[] = [];
  isRevoked = false;
  readonly #server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch: async (request) => {
      const { pathname } = new URL(request.url);
      if (pathname === "/v1/oauth/introspect") return this.#introspect(await request.text());
      if (request.method === "POST" && pathname === `/api/v2/agents/${SESSION}/envoy-tokens`)
        return await this.#give(request.headers);
      return Response.json({ code: "NOT_FOUND", error: pathname }, { status: 404 });
    },
  });

  get url(): string {
    return `http://127.0.0.1:${this.#server.port}`;
  }

  stop(): Promise<void> {
    return this.#server.stop(true);
  }

  async #give(headers: Headers): Promise<Response> {
    const refused = (code: string) => Response.json({ code, error: code }, { status: 401 });
    if (headers.get("Authorization") !== `Bearer ${this.agentToken}`)
      return refused("UNAUTHORIZED");
    if (this.isRevoked) return refused("TOKEN_REVOKED");
    const proof = headers.get("DPoP") ?? "";
    const [header, claims] = proof
      .split(".", 2)
      .map((part) => JSON.parse(Buffer.from(part, "base64url").toString("utf8")));
    if (claims.ath !== createHash("sha256").update(this.agentToken).digest("base64url"))
      return refused("SESSION_PROOF_INVALID");
    this.proofs.push(proof);
    const value = fixtureSecret("hub");
    const endsAt = Date.now() + TOKEN_LIFE_S * 1_000;
    this.given.push({ value, jkt: await thumbprintOf(header.jwk), endsAt });
    return Response.json(
      {
        access_token: value,
        token_type: "DPoP",
        expires_in: TOKEN_LIFE_S,
        envoy_path: "native",
        authority: RIGHTS,
      },
      { status: 201 }
    );
  }

  #introspect(form: string): Response {
    const held = this.given.find(({ value }) => value === new URLSearchParams(form).get("token"));
    const leftMs = (held?.endsAt ?? 0) - Date.now();
    if (held === undefined || leftMs <= 0 || this.isRevoked)
      return Response.json({ active: false });
    return Response.json({
      active: true,
      session: SESSION,
      person: "ada@example.com",
      client_id: "dispatch-token-exchange",
      project_scope: "person",
      jkt: held.jkt,
      exp: Math.floor(held.endsAt / 1_000),
      valid_for: Math.floor(leftMs / 1_000),
      authority: RIGHTS,
    });
  }
}

interface Listening {
  readonly child: Subprocess;
  readonly printed: { out: string; err: string };
}

describe.skipIf(!envoyStackEnabled)("dispatch listen at real message servers", () => {
  const work = path.join(directory, "listen");
  const keys = path.join(work, "callout-keys");
  const processes: Subprocess[] = [];
  const connections: NatsConnection[] = [];
  const tokens = new TokenServer();
  let service: SessionHubService;
  let server = "";
  const printedByAll: Listening["printed"][] = [];

  const launch = (name: string, command: readonly string[]) => {
    const log = path.join(work, `${name}.log`);
    const out = openSync(log, "a");
    const child = Bun.spawn([...command], {
      env: { PATH: process.env["PATH"] ?? "", HOME: work },
      stdout: out,
      stderr: out,
    });
    closeSync(out);
    processes.push(child);
    return { child, log };
  };

  const start = (flags: readonly string[], token: string): Listening => {
    const child = Bun.spawn([process.execPath, DISPATCH_SOURCE_ENTRY, "listen", ...flags], {
      cwd: work,
      env: {
        ...dispatchCliEnvironment({
          path: process.env["PATH"],
          state: path.join(work, "state"),
          session: SESSION,
          url: tokens.url,
          token,
        }),
        NODE_EXTRA_CA_CERTS: path.join(keys, "wss-cert.pem"),
      },
      stdin: "ignore",
      stdout: "pipe",
      stderr: "pipe",
    });
    processes.push(child);
    const printed = { out: "", err: "" };
    printedByAll.push(printed);
    const collect = async (from: ReadableStream<Uint8Array>, to: "out" | "err") => {
      const decoder = new TextDecoder();
      for await (const chunk of from) printed[to] += decoder.decode(chunk, { stream: true });
    };
    void collect(child.stdout, "out");
    void collect(child.stderr, "err");
    return { child, printed };
  };

  const listen = (token = tokens.agentToken): Listening => {
    service.admit("dispatch-listen", RIGHTS);
    return start(["--server", server], token);
  };

  const nextMessage = async (): Promise<string> => {
    const { child, printed } = start(["--next"], tokens.agentToken);
    const code = await settled("the end of --next", child.exited);
    if (code !== 0) throw new Error(`--next exited ${code}: ${printed.err}`);
    await until("what --next printed", () => printed.out !== "");
    return printed.out;
  };

  const ready = ({ child, printed }: Listening) =>
    until("the command to receive", () => {
      if (child.exitCode !== null) throw new Error(`it exited ${child.exitCode}: ${printed.err}`);
      return printed.err.includes("receives its messages from Envoy now");
    });

  const ended = async ({ child, printed }: Listening): Promise<number> => {
    const code = await settled("the command's end", child.exited);
    await until("the last words of the command", () => printed.err !== "");
    return code;
  };

  beforeAll(async () => {
    mkdirSync(keys, { recursive: true });
    const budget = () => ({ timeoutMs: timeLeft(), tailLines: 20 });
    const bin = await checkoutBinaries({
      bin: path.join(directory, "bin"),
      packages: ["./internal/testnats/cmd/natsd", "./internal/testnats/cmd/calloutd"],
      stack: "dispatch listen",
      binaries: "natsd and calloutd",
    });
    const seed = path.join(keys, "operator.seed");
    const natsd = launch("natsd", [
      path.join(bin, "natsd"),
      ...["-p", "-1", "-m", "-1", "-store_dir", path.join(work, "nats-store")],
      ...["-callout-keys", keys, "-callout-wss-port", "-1", "-callout-static-seed", seed],
    ]);
    const webSocket = () =>
      /Listening for websocket clients on (wss:\/\/\S+)/.exec(readFileSync(natsd.log, "utf8"))?.[1];
    await awaitReady("natsd", natsd.child, natsd.log, budget(), async () => {
      return natsdAddresses(natsd.log) !== undefined && webSocket() !== undefined;
    });
    server = webSocket() ?? "";
    const natsUrl = `nats://${natsdAddresses(natsd.log)?.client}`;
    const calloutd = launch("calloutd", [
      path.join(bin, "calloutd"),
      ...["-keys", keys, "-nats", natsUrl, "-sessions-native"],
      ...["-introspect", `${tokens.url}/v1/oauth/introspect`],
    ]);
    await awaitReady("calloutd", calloutd.child, calloutd.log, budget(), async () =>
      readFileSync(calloutd.log, "utf8").includes("calloutd: ready")
    );
    const operator = await connect({
      servers: [natsUrl],
      authenticator: nkeyAuthenticator(new TextEncoder().encode(readFileSync(seed, "utf8").trim())),
    });
    connections.push(operator);
    const manager = await jetstreamManager(operator);
    await manager.streams.add({ name: "ENVOY_MAILBOXES", num_replicas: 1, ...MAILBOX_STREAM });
    service = new SessionHubService(SESSION, operator, operator);
    await service.flush();
  });

  afterAll(async () => {
    for (const child of processes.reverse())
      if (child.exitCode === null) await stopProcess(child, "SIGTERM");
    await Promise.all(connections.map((connection) => connection.close()));
    await tokens.stop();
  });

  test("a message comes once over the WebSocket, and a new start brings what came in between", async () => {
    const first = listen();
    await ready(first);
    const one = nextMessage();
    service.store("one");
    expect(await one).toContain("one");
    await until("its receipt", () => service.isAllConfirmed());
    first.child.kill("SIGTERM");
    expect(await ended(first)).toBe(143);

    service.store("two");
    const second = listen();
    const two = await nextMessage();
    expect(two).toContain("two");
    expect(two).not.toContain("one");
    second.child.kill("SIGTERM");
    expect(await ended(second)).toBe(143);
  });

  test("the command gets its next token before the end of each, and messages go on", async () => {
    const before = tokens.given.length;
    const running = listen();
    await ready(running);
    const first = tokens.given[before];
    await until("the end of the first token", () => Date.now() > (first?.endsAt ?? 0) + 500);
    service.store("three");
    expect(await nextMessage()).toContain("three");
    expect(tokens.given.length - before).toBeGreaterThan(1);
    expect(new Set(tokens.given.map(({ jkt }) => jkt)).size).toBe(1);
    expect(new Set(tokens.proofs).size).toBe(tokens.proofs.length);
    expect(running.child.exitCode).toBeNull();

    tokens.isRevoked = true;
    expect(await ended(running)).toBe(1);
    expect(running.printed.err).toContain("This agent token was revoked.");
    tokens.isRevoked = false;
  });

  test("a wrong agent token ends the command with its reason, and nobody connects", async () => {
    const before = tokens.given.length;
    const refused = listen(fixtureSecret("dsp"));
    expect(await ended(refused)).toBe(1);
    expect(refused.printed.err).toContain("Dispatch does not know this agent token.");
    expect(refused.printed.out).toBe("");
    expect(tokens.given).toHaveLength(before);
  });

  test("no token is in anything that the commands printed", () => {
    expect(printedByAll).toHaveLength(7);
    for (const { out, err } of printedByAll)
      for (const { value } of [{ value: tokens.agentToken }, ...tokens.given])
        expect(`${out}${err}`).not.toContain(value);
    expect(service.faults).toEqual([]);
  });
});
