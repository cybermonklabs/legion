import { caseHookTimeout } from "../../../../bazel/bun/case-hook";
const caseHookBudget1 = caseHookTimeout({
  "//packages/envoy-client:bun_test_newer_subject_delivery": 320000
});

import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { createHmac } from "node:crypto";
import { EnvelopeSchema, legacyAgentSubject } from "@legion/contracts";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { connect, StringCodec } from "nats";
import {
  type EnvoyStack,
  envoyStackEnabled,
  startEnvoyStack,
  useEnvoyStackDirectory,
} from "../../test/envoy-stack";
import { createConsumerDelivery } from "../consumer-delivery";
import { createDeliveryLedger } from "../delivery-ledger";
import { inboundUnavailable } from "../inbound-outage";
import { registerWithRelay } from "../relay-registration";
import { createEnvoyClient } from "../transport";

/**
 * A plugin and a listener roll separately, and during a roll the notification stream holds the
 * subjects of the newer build as well as the older one's (a build's ensure adds its own subjects
 * and drops none it does not compile). A client of the older build compiles no subject capturing
 * a topic only the newer build's subjects capture. If it judged capture itself and left such a
 * topic out of its registration, the session's consumer would filter on nothing for it, and the
 * consumer would move past every message the stream stored on it.
 *
 * This row runs the real listener and the real natsd this checkout builds (test/envoy-stack.ts),
 * adds the newer build's subject to the stream as that build's start does, and drives the client's
 * own registration (`registerWithRelay`, which every host makes, over `registrationTopics`) and
 * consumer read (`createConsumerDelivery`). Nothing here fakes a listener call.
 *
 * Run it from packages/envoy-client with `LEGION_E2E_ENVOY_STACK=1 bun run test:newer-subject`,
 * the command of the target bun_test_newer_subject_delivery, which the test-arm64 leg runs after
 * its prepare step has built natsd, fixturebuckets and the listener once and set
 * `LEGION_ENVOY_STACK_BIN`; its `--timeout` is the file's one guard, so the file sets none of its
 * own. Link natsd, fixturebuckets and the listener first and set `LEGION_ENVOY_STACK_BIN` as
 * packages/envoy-client/README.md says, since a start that builds them itself can take longer
 * under load than the guard leaves it. Without the gate it is skipped.
 */

const STREAM = "ENVOY_NOTIFICATIONS";
/** The subject a newer build adds; this checkout's stream subjects capture nothing under it. */
const NEWER_SUBJECT = "notifications.x.>";
const TOPIC = "notifications.x.y";
const SESSION = "ses_newer_subject_reader";
const SENDER = "ses_newer_subject_sender";
const PLUGIN = { name: "@legion/envoy-client", version: "newer-subject-row" };
const DELIVERY_BOUND_MS = 20_000;

const codec = StringCodec();

// Reserved here, at the file's module scope: the file's own `afterAll` removes it once the
// `describe` below has stopped the stack writing into it.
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
        // A CI copy and its receipt are published with a Nats-TTL header, which the stream refuses
        // unless it allows per-message TTLs; the stream-owning listener enables that, as a
        // deployment with copies on does (packages/envoy/deploy/README.md).
        ENVOY_GITHUB_CI_COPIES: "on",
        ENVOY_NOTIFICATIONS_ALLOW_MSG_TTL: "true",
      },
    });
  }, caseHookBudget1);
  afterAll(async () => {
    await stack?.stop();
  }, caseHookBudget1);

  test("is registered by a client that compiles no subject capturing it, and is delivered", async () => {
    if (stack === undefined) throw new Error("the Envoy stack did not start");
    const nats = await connect({ servers: [stack.natsUrl], name: SESSION });
    try {
      // The newer build's start: its subject joins the stream's, which this checkout's listener
      // keeps (it drops no subject it does not compile).
      const jsm = await nats.jetstreamManager();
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
          gap: (notice) => failures.push(notice.message),
          log: (message, error) => failures.push(`${message}: ${String(error)}`),
        },
        publish: (reply, body) => nats.publish(reply, codec.encode(body)),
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
      // The row awaits the frame itself. The bound only turns a frame that never comes (the
      // topic out of the consumer's filter) into a failure that says so, since a real listener
      // and natsd run on the platform clock and no fake timer reaches them.
      const timer = setTimeout(
        () => arrived.reject(new Error(`no frame on ${TOPIC} within ${DELIVERY_BOUND_MS} ms`)),
        DELIVERY_BOUND_MS
      );
      try {
        await arrived.promise;
      } finally {
        clearTimeout(timer);
      }
      expect(delivered).toEqual(["published under the newer build's subject"]);
      // The client carried the topic, and the listener, judging on the deployed stream's
      // subjects, stored it.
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
          gap: (notice) => failures.push(notice.message),
          log: (message, error) => failures.push(`${message}: ${String(error)}`),
        },
        publish: (reply, body) => nats.publish(reply, codec.encode(body)),
        persist: () => true,
      });
      const relay = nats.subscribe(delivery.subject);
      void (async () => {
        for await (const message of relay) delivery.receive(message);
      })();
      await nats.flush();
      const client = createEnvoyClient({ baseUrl: stack.envoyUrl, fetch });
      await registerWithRelay({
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
        // A CI receipt names the run's head commit and attempt, so the listener refuses (503) a
        // workflow_run delivery that lacks either, as GitHub never sends one.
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
      // The listener and NATS run on real clocks; the timer bounds a delivery that never arrives.
      const timer = setTimeout(
        () =>
          arrived.reject(
            new Error(
              `both representations and the receipt did not arrive within ${DELIVERY_BOUND_MS} ms`
            )
          ),
        DELIVERY_BOUND_MS
      );
      try {
        await arrived.promise;
      } finally {
        clearTimeout(timer);
      }
      // After the raw copy the listener stores its body-free receipt on the repository's
      // ci.receipt subject, which the session's ci.> topic also follows.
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
});
