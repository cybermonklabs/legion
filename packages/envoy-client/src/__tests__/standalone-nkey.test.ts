import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { EnvelopeSchema, legacyAgentSubject } from "@legion/contracts";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { settled } from "@legion/test-fixtures/wait";
import { connect, ErrorCode, type NatsConnection, nkeys, StringCodec } from "nats";
import {
  type EnvoyStack,
  envoyStackEnabled,
  startStoppableEnvoyStack,
  useEnvoyStackDirectory,
} from "../../test/envoy-stack";
import { unscheduledRetry } from "../../test/unscheduled-retry";
import { createConsumerDelivery } from "../consumer-delivery";
import { createDeliveryLedger } from "../delivery-ledger";
import { readEnvoyConfig } from "../envoy-config";
import { envoySettings } from "../envoy-settings";
import { inboundUnavailable } from "../inbound-outage";
import { natsConnectionOptions } from "../nats-connection";
import { registerWithRelay } from "../relay-registration";
import { createEnvoyClient } from "../transport";

// nats.js types its nkeys export as any.
const keys: { createUser(): { getSeed(): Uint8Array; getPublicKey(): string } } = nkeys;
const work = useEnvoyStackDirectory();
const token = fixtureSecret("listener");
const codec = StringCodec();

function user() {
  const key = keys.createUser();
  return { seed: codec.decode(key.getSeed()), publicKey: key.getPublicKey() };
}

async function dial(stack: EnvoyStack, sessionID: string, seed: string | undefined) {
  const path = join(work, `${sessionID}.json`);
  // The file and environment both leave natsAuth unset; only the file can supply a NATS seed.
  writeFileSync(
    path,
    JSON.stringify({
      envoy: { url: stack.envoyUrl, token, natsUrls: [stack.natsUrl], natsSeed: seed },
    }),
    { mode: 0o600 }
  );
  const settings = await envoySettings({}, await readEnvoyConfig(path, {}, { cwd: work }), {
    session: sessionID,
  });
  if (!settings.enabled || !("natsCredential" in settings.inbound)) {
    throw new Error(`session ${sessionID} did not resolve NATS inbound settings`);
  }
  const conn = await connect({
    ...natsConnectionOptions({
      servers: settings.inbound.natsUrls,
      credential: settings.inbound.natsCredential,
      name: sessionID,
    }),
    reconnect: false,
  });
  return {
    conn,
    client: createEnvoyClient({ baseUrl: settings.url, credential: settings.credential, fetch }),
  };
}

async function session(
  stack: EnvoyStack,
  sessionID: string,
  seed: string,
  connections: NatsConnection[]
) {
  const { conn, client } = await dial(stack, sessionID, seed);
  connections.push(conn);
  const own = legacyAgentSubject(sessionID);
  const errors: string[] = [];
  const log = (message: string, error?: unknown) => errors.push(`${message}: ${String(error)}`);
  const delivered = Promise.withResolvers<unknown>();
  const ledger = createDeliveryLedger({
    host: {
      sessionID: () => sessionID,
      followedSubjects: () => [own],
      showFailureNotice: async () => undefined,
      failureNoticeFailed: (_notice, error) => log("failure notice", error),
      log,
      write: () => undefined,
    },
  });
  const delivery = createConsumerDelivery({
    sessionID,
    ledger,
    host: {
      deliver: (frame) => {
        const envelope = EnvelopeSchema.parse(JSON.parse(frame.data));
        frame.done();
        delivered.resolve(envelope);
      },
      gap: (notice) => log(notice.message),
      log,
    },
    publish: (reply, body) => conn.publish(reply, codec.encode(body)),
    persist: () => true,
  });
  conn.subscribe(delivery.subject, {
    callback: (error, message) => {
      if (error) log("relay subscription", error);
      else delivery.receive(message);
    },
  });
  await settled(`${sessionID}'s relay subscription to reach NATS`, conn.flush());
  const answer = await registerWithRelay({
    retry: unscheduledRetry(),
    relay: delivery,
    ownAgentSubject: own,
    followed: () => [],
    outage: inboundUnavailable(({ why }) => log(why)),
    send: (topics, request) =>
      client.subscribe({
        sessionID,
        directory: work,
        topics,
        port: 0,
        title: sessionID,
        driving: false,
        selfSubscribed: true,
        delivery: request,
        plugin: { name: "@legion/envoy-client", version: "standalone-nkey" },
      }),
    answered: (result) => delivery.answered(result.delivery),
    drop: (topics, reason) => log(`dropped ${topics.join(", ")}`, reason),
    log,
  });
  expect(answer.delivery?.mode).toBe("consumer");
  return { conn, client, delivered: delivered.promise, errors, subject: delivery.subject };
}

// Catch a listener that needs a service token, a client that stops presenting a configured seed,
// or a session grant that can no longer receive the listener's relay or answer its probe.
describe.skipIf(!envoyStackEnabled)("Envoy on stock NATS with per-session keys", () => {
  const listener = user();
  const aKey = user();
  const bKey = user();
  let stop: (() => Promise<void>) | undefined;
  let stack: EnvoyStack;
  const connections: NatsConnection[] = [];

  beforeAll(async () => {
    const natsConfig = join(work, "nats.conf");
    const seedFile = join(work, "listener.seed");
    const example = readFileSync(
      new URL("../../test/fixtures/standalone-nkey.conf", import.meta.url),
      "utf8"
    );
    writeFileSync(
      natsConfig,
      example
        .replace("LISTENER_PUBLIC_KEY", listener.publicKey)
        .replace("SESSION_A_PUBLIC_KEY", aKey.publicKey)
        .replace("SESSION_B_PUBLIC_KEY", bKey.publicKey)
    );
    writeFileSync(seedFile, listener.seed, { mode: 0o600 });
    const start = startStoppableEnvoyStack({
      work,
      natsConfig,
      listenerEnv: { NATS_NKEY_SEED_FILE: seedFile, ENVOY_API_TOKEN: token },
    });
    stop = start.stop;
    stack = await settled("the standalone Envoy stack's start", start.started);
  });

  afterAll(async () => {
    try {
      await settled(
        "the NATS connections to close",
        Promise.all(connections.map((conn) => conn.close()))
      );
    } finally {
      if (stop !== undefined) await settled("the standalone Envoy stack's stop", stop());
    }
  });

  test("refuses unknown and missing credentials and delivers only to the intended session", async () => {
    for (const [name, seed] of [
      ["unknown_nkey", user().seed],
      ["no_credential", undefined],
    ] as const) {
      await expect(
        dial(stack, name, seed).then(async ({ conn }) => conn.close())
      ).rejects.toMatchObject({ code: ErrorCode.AuthorizationViolation });
      console.log(`${name}: ${ErrorCode.AuthorizationViolation}`);
    }

    const a = await session(stack, "ses_a", aKey.seed, connections);
    const b = await session(stack, "ses_b", bKey.seed, connections);
    const crossed = Promise.withResolvers<string>();
    const crossSubscription = b.conn.subscribe(a.subject, {
      callback: (error) => crossed.resolve(error?.code ?? "read another session's frame"),
    });
    await settled("B's subscription to A's relay to reach NATS", b.conn.flush());
    // A really receives a message on that same subject. If B is permitted, it sees a frame
    // instead of an explicit subscription refusal; silence is not a pass.
    await b.client.send({ sourceSessionID: "ses_b", targetSessionID: "ses_a", message: "to A" });
    expect(await settled("A's message", a.delivered)).toMatchObject({
      source_session: "ses_b",
      topic: "notifications.agent.ses_a",
      payload_summary: "to A",
    });
    expect(await settled("NATS's answer to B's subscription to A's relay", crossed.promise)).toBe(
      ErrorCode.PermissionsViolation
    );
    crossSubscription.unsubscribe();
    console.log(`ses_b subscribing to ${a.subject}: ${ErrorCode.PermissionsViolation}`);

    await a.client.send({ sourceSessionID: "ses_a", targetSessionID: "ses_b", message: "to B" });
    expect(await settled("B's message", b.delivered)).toMatchObject({
      source_session: "ses_a",
      topic: "notifications.agent.ses_b",
      payload_summary: "to B",
    });
    expect([...a.errors, ...b.errors]).toEqual([]);
    console.log("ses_a sent an Envoy message and ses_b received it");
  });
});
