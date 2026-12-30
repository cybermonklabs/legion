import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { createHmac } from "node:crypto";
import { EnvelopeSchema, legacyAgentSubject } from "@legion/contracts";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { settled, until } from "@legion/test-fixtures/wait";
import { jetstreamManager } from "@nats-io/jetstream";
import { connect } from "@nats-io/transport-node";
import {
  type EnvoyStack,
  envoyStackEnabled,
  startEnvoyStack,
  useEnvoyStackDirectory,
} from "../../test/envoy-stack";
import { type ConsumerFrame, createConsumerDelivery } from "../consumer-delivery";
import { createDeliveryLedger } from "../delivery-ledger";
import { inboundUnavailable } from "../inbound-outage";
import { decodeRelayFrame, RelayHeader } from "../relay-frame";
import { registerWithRelay } from "../relay-registration";
import { createEnvoyClient } from "../transport";

const STREAM = "ENVOY_NOTIFICATIONS";
const NEWER_SUBJECT = "notifications.x.>";
const TOPIC = "notifications.x.y";
const SESSION = "ses_newer_subject_reader";
const SENDER = "ses_newer_subject_sender";
const PLUGIN = { name: "@legion/envoy-client", version: "newer-subject-row" };

const stackDirectory = useEnvoyStackDirectory();

describe.skipIf(!envoyStackEnabled)("a topic only a newer build's stream subject captures", () => {
  let stack: EnvoyStack | undefined;
  const webhookSecret = fixtureSecret("whsec");

  beforeAll(async () => {
    stack = await startEnvoyStack({
      work: stackDirectory,
      listenerEnv: {
        ENVOY_WEBHOOKS: "github",
        ENVOY_GITHUB_WEBHOOK_SECRET: webhookSecret,
        ENVOY_REVIEWER_APP_ID: "1",
        ENVOY_GITHUB_CI_COPIES: "on",
      },
    });
  });
  afterAll(async () => {
    await stack?.stop();
  });

  test("is registered by a client that compiles no subject capturing it, and is delivered", async () => {
    if (stack === undefined) throw new Error("the Envoy stack did not start");
    const nats = await connect({ servers: [stack.natsUrl], name: SESSION });
    try {
      const jsm = await jetstreamManager(nats);
      const { config } = await jsm.streams.info(STREAM);
      expect(config.subjects).not.toContain(NEWER_SUBJECT);
      await jsm.streams.update(STREAM, { subjects: [...(config.subjects ?? []), NEWER_SUBJECT] });

      const own = legacyAgentSubject(SESSION);
      const delivered: string[] = [];
      const arrived = Promise.withResolvers<void>();
      const failures: string[] = [];
      const ledger = createDeliveryLedger({
        host: {
          sessionID: () => SESSION,
          followedSubjects: () => [own, TOPIC],
          showFailureNotice: async () => undefined,
          failureNoticeFailed: (_notice, error) => failures.push(String(error)),
          log: (message, error) => failures.push(`${message}: ${String(error)}`),
          write: () => undefined,
        },
      });
      const delivery = createConsumerDelivery({
        sessionID: SESSION,
        ledger,
        host: {
          deliver: (frame) => {
            const envelope = EnvelopeSchema.parse(JSON.parse(frame.data));
            if (envelope.topic === TOPIC) {
              delivered.push(envelope.payload_summary);
              arrived.resolve();
            }
            frame.done();
          },
          gap: (notice) => {
            failures.push(notice.message);
          },
          log: (message, error) => failures.push(`${message}: ${String(error)}`),
        },
        publish: (reply, body) => nats.publish(reply, body),
        persist: () => true,
      });
      const relay = nats.subscribe(delivery.subject);
      void (async () => {
        for await (const message of relay) delivery.receive(message);
      })();
      await nats.flush();

      const client = createEnvoyClient({ baseUrl: stack.envoyUrl, fetch });
      const sent: string[][] = [];
      const answer = await registerWithRelay({
        counts: () => true,
        relay: delivery,
        ownAgentSubject: own,
        followed: () => [TOPIC],
        outage: inboundUnavailable(({ why }) => failures.push(why)),
        send: (topics, request) => {
          sent.push([...topics]);
          return client.subscribe({
            sessionID: SESSION,
            directory: "/tmp",
            topics,
            port: 0,
            title: "newer subject reader",
            driving: false,
            selfSubscribed: true,
            plugin: PLUGIN,
            transcriptSources: { kind: "none" },
            delivery: request,
          });
        },
        answered: (result) => delivery.answered(result.delivery),
        drop: (topics, reason) => failures.push(`dropped ${topics.join(", ")} (${reason})`),
        log: (line) => failures.push(line),
      });

      await client.publish({
        sourceSessionID: SENDER,
        topic: TOPIC,
        message: "published under the newer build's subject",
      });
      await settled(`frame on ${TOPIC}`, arrived.promise);
      expect(delivered).toEqual(["published under the newer build's subject"]);
      expect(sent).toEqual([[own, TOPIC]]);
      expect(answer.topics).toContain(TOPIC);
      expect(failures).toEqual([]);
    } finally {
      await nats.close();
    }
  });

  test("a session following the repository and CI receives both copies of one delivery", async () => {
    if (stack === undefined) throw new Error("the Envoy stack did not start");
    const session = "ses_ci_copy_reader";
    const own = legacyAgentSubject(session);
    const topics = [
      "notifications.github.acme.widgets.>",
      "notifications.github.acme.widgets.ci.>",
    ];
    const nats = await connect({ servers: [stack.natsUrl], name: session });
    try {
      const delivered: Array<{ topic: string; key: string; source: string }> = [];
      const arrived = Promise.withResolvers<void>();
      const failures: string[] = [];
      const ledger = createDeliveryLedger({
        host: {
          sessionID: () => session,
          followedSubjects: () => [own, ...topics],
          showFailureNotice: async () => undefined,
          failureNoticeFailed: (_notice, error) => failures.push(String(error)),
          log: (message, error) => failures.push(`${message}: ${String(error)}`),
          write: () => undefined,
        },
      });
      const delivery = createConsumerDelivery({
        sessionID: session,
        ledger,
        host: {
          deliver: async (frame) => {
            const envelope = EnvelopeSchema.parse(JSON.parse(frame.data));
            await ledger.recordDelivered(envelope);
            delivered.push({
              topic: envelope.topic,
              key: envelope.dedupe_key,
              source: envelope.source_event_id,
            });
            frame.done();
            if (delivered.length === 3) arrived.resolve();
          },
          gap: (notice) => {
            failures.push(notice.message);
          },
          log: (message, error) => failures.push(`${message}: ${String(error)}`),
        },
        publish: (reply, body) => nats.publish(reply, body),
        persist: () => true,
      });
      const relay = nats.subscribe(delivery.subject);
      void (async () => {
        for await (const message of relay) delivery.receive(message);
      })();
      await nats.flush();
      const client = createEnvoyClient({ baseUrl: stack.envoyUrl, fetch });
      await registerWithRelay({
        counts: () => true,
        relay: delivery,
        ownAgentSubject: own,
        followed: () => topics,
        outage: inboundUnavailable(({ why }) => failures.push(why)),
        send: (followed, request) =>
          client.subscribe({
            sessionID: session,
            directory: "/tmp",
            topics: followed,
            port: 0,
            title: "CI copy reader",
            driving: false,
            selfSubscribed: true,
            plugin: PLUGIN,
            transcriptSources: { kind: "none" },
            delivery: request,
          }),
        answered: (result) => delivery.answered(result.delivery),
        drop: (dropped, reason) => failures.push(`dropped ${dropped.join(", ")} (${reason})`),
        log: (line) => failures.push(line),
      });
      const guid = "10000000-0000-4000-8000-000000000001";
      const body = JSON.stringify({
        action: "completed",
        repository: { full_name: "acme/widgets" },
        workflow_run: {
          id: 1,
          run_attempt: 1,
          head_sha: "0123456789abcdef0123456789abcdef01234567",
          path: ".github/workflows/check.yml",
          status: "completed",
          pull_requests: [],
        },
      });
      const signature = createHmac("sha256", webhookSecret).update(body).digest("hex");
      const response = await fetch(`${stack.envoyUrl}/webhook/github`, {
        method: "POST",
        headers: {
          "X-GitHub-Delivery": guid,
          "X-GitHub-Event": "workflow_run",
          "X-Hub-Signature-256": `sha256=${signature}`,
        },
        body,
      });
      expect(response.status).toBe(200);
      await settled("both representations and the receipt", arrived.promise);
      expect(delivered.map((item) => [item.topic, item.key, item.source])).toEqual([
        [expect.any(String), `github.${guid}`, guid],
        [expect.any(String), `github-ci.${guid}`, guid],
        ["notifications.github.acme.widgets.ci.receipt", `ci-receipt.${guid}`, guid],
      ]);
      expect(failures).toEqual([]);
    } finally {
      await nats.close();
    }
  });

  test.each([
    { state: "still holds", session: "ses_repeat_held", written: false },
    { state: "has written", session: "ses_repeat_written", written: true },
  ])(
    "a repeat the listener sends of a frame the client $state is answered and not handed over again",
    async ({ session, written }) => {
      if (stack === undefined) throw new Error("the Envoy stack did not start");
      const own = legacyAgentSubject(session);
      const topic = `notifications.team.${session.replaceAll("_", "-")}`;
      const nats = await connect({ servers: [stack.natsUrl], name: session });
      try {
        const handed: ConsumerFrame[] = [];
        const copies: number[] = [];
        const answered: string[] = [];
        const failures: string[] = [];
        const arrived = Promise.withResolvers<ConsumerFrame>();
        const repeated = Promise.withResolvers<void>();
        let losingAnswers = true;
        const ledger = createDeliveryLedger({
          host: {
            sessionID: () => session,
            followedSubjects: () => [own, topic],
            showFailureNotice: async () => undefined,
            failureNoticeFailed: (_notice, error) => failures.push(String(error)),
            log: (message, error) => failures.push(`${message}: ${String(error)}`),
            write: () => undefined,
          },
        });
        const delivery = createConsumerDelivery({
          sessionID: session,
          ledger,
          host: {
            deliver: async (frame) => {
              handed.push(frame);
              if (written) {
                await ledger.recordDelivered(EnvelopeSchema.parse(JSON.parse(frame.data)));
                frame.done();
              }
              arrived.resolve(frame);
            },
            gap: (notice) => {
              failures.push(notice.message);
            },
            log: (message, error) => failures.push(`${message}: ${String(error)}`),
          },
          publish: (reply, body) => {
            if (losingAnswers) return;
            answered.push(body);
            nats.publish(reply, body);
          },
          persist: () => true,
        });
        const relay = nats.subscribe(delivery.subject);
        try {
          void (async () => {
            for await (const message of relay) {
              if (message.headers?.get(RelayHeader.probe) === "1") {
                if (message.reply) nats.publish(message.reply, "done");
                continue;
              }
              const decoded = decodeRelayFrame(message);
              if ("error" in decoded) failures.push(decoded.error);
              else copies.push(decoded.frame.streamSeq);
              if (copies.length === 2) losingAnswers = false;
              delivery.receive(message);
              if (copies.length === 2) repeated.resolve();
            }
          })();
          await nats.flush();
          const client = createEnvoyClient({ baseUrl: stack.envoyUrl, fetch });
          await registerWithRelay({
            counts: () => true,
            relay: delivery,
            ownAgentSubject: own,
            followed: () => [topic],
            outage: inboundUnavailable(({ why }) => failures.push(why)),
            send: (topics, request) =>
              client.subscribe({
                sessionID: session,
                directory: "/tmp",
                topics,
                port: 0,
                title: "repeat reader",
                driving: false,
                selfSubscribed: true,
                plugin: PLUGIN,
                transcriptSources: { kind: "none" },
                delivery: request,
              }),
            answered: (result) => delivery.answered(result.delivery),
            drop: (topics, reason) => failures.push(`dropped ${topics.join(", ")} (${reason})`),
            log: (line) => failures.push(line),
          });
          await client.publish({ sourceSessionID: SENDER, topic, message: "sent twice" });
          const original = await settled("the original host handoff", arrived.promise);
          await settled("the listener's repeat", repeated.promise);
          if (!written) {
            expect(answered).not.toContain("done");
            await ledger.recordDelivered(EnvelopeSchema.parse(JSON.parse(original.data)));
            original.done();
          }

          expect(answered).toContain("received");
          expect(answered).toContain("done");
          const jsm = await jetstreamManager(nats);
          await until("the listener to hold no message of the session as unanswered", async () => {
            const consumer = await jsm.consumers.info(STREAM, `s-${session}`);
            expect(handed.map((frame) => frame.streamSeq)).toEqual([original.streamSeq]);
            return consumer.num_ack_pending === 0 && consumer.num_pending === 0;
          });
          expect(handed.map((frame) => frame.streamSeq)).toEqual([original.streamSeq]);
          expect(copies.length).toBeGreaterThanOrEqual(2);
          expect(copies.every((seq) => seq === original.streamSeq)).toBe(true);
          expect(failures).toEqual([]);
        } finally {
          relay.unsubscribe();
          delivery.close("shutdown");
          for (const frame of handed) frame.nak("shutdown");
        }
      } finally {
        await nats.close();
      }
    }
  );
});
