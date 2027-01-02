import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { createInbox, headers, type Msg, type NatsConnection, nkeys } from "@nats-io/nats-core";
import { connect } from "@nats-io/transport-node";
import {
  NATS_START_HOOK_MS,
  NATS_STOP_HOOK_MS,
  natsHookDeadline,
  natsServerWithConfig,
  sessionGrantConfig,
  sessionReplySubject,
  useNatsServerDirectory,
} from "../../test/nats-server";
import { createConsumerDelivery, deliverSubject } from "../consumer-delivery";
import { natsAuthOptions } from "../nats-auth";
import { RelayHeader } from "../relay-frame";

const serverDirectory = useNatsServerDirectory();

const SESSION = "ses_reply_grant";
const AGENT = `notifications.agent.${SESSION}`;

const ROW_MS = 60_000;

async function waitFor(holds: () => boolean, deadline: number, what: string): Promise<void> {
  while (!holds()) {
    if (performance.now() > deadline) {
      throw new Error(`timed out waiting for ${what}, ${ROW_MS / 1000 - 5} s into the row`);
    }
    await Bun.sleep(20);
  }
}

async function answered<T>(step: Promise<T>, deadline: number, what: string): Promise<T> {
  const passed = Promise.withResolvers<never>();
  const timer = setTimeout(
    () =>
      passed.reject(
        new Error(`timed out waiting for ${what}, ${ROW_MS / 1000 - 5} s into the row`)
      ),
    Math.max(0, deadline - performance.now())
  );
  try {
    return await Promise.race([step, passed.promise]);
  } finally {
    clearTimeout(timer);
  }
}

const CLOSE_MS = 5_000;

describe.skipIf(process.env["LEGION_E2E"] !== "1")(
  "a session's replies under its own grant",
  () => {
    const user = nkeys.createUser();
    const seed = new TextDecoder().decode(user.getSeed());
    const requesterUser = nkeys.createUser();
    const requesterSeed = new TextDecoder().decode(requesterUser.getSeed());
    const server = natsServerWithConfig(
      serverDirectory,
      sessionGrantConfig({
        sessionID: SESSION,
        sessionKey: user.getPublicKey(),
        requesterKey: requesterUser.getPublicKey(),
      })
    );
    const open: NatsConnection[] = [];
    const STOP_HOOK_MS = CLOSE_MS + NATS_STOP_HOOK_MS;

    beforeAll(() => server.start(natsHookDeadline(NATS_START_HOOK_MS)), NATS_START_HOOK_MS);
    afterAll(async () => {
      const deadline = natsHookDeadline(STOP_HOOK_MS);
      const closesBy = performance.now() + CLOSE_MS;
      await Promise.all(
        open.map((connection) =>
          answered(connection.close(), closesBy, "a connection's close").catch(() => {})
        )
      );
      await server.stop(deadline);
    }, STOP_HOOK_MS);

    test(
      "answers a frame and a probe asked on its own reply prefix, and nothing else gets out",
      async () => {
        const deadline = performance.now() + ROW_MS - 5_000;
        const session = await connect({
          servers: [server.url],
          name: "session-reply-grant",
          ...natsAuthOptions({
            kind: "seed",
            seed: { value: seed, source: "the test's session user" },
          }),
          reconnect: false,
          timeout: Math.max(1, deadline - performance.now()),
        });
        open.push(session);
        const refusals: string[] = [];
        void (async () => {
          for await (const status of session.status()) {
            if (status.type === "error") refusals.push(status.error.name);
          }
        })();
        const requester = await connect({
          servers: [server.url],
          ...natsAuthOptions({
            kind: "seed",
            seed: { value: requesterSeed, source: "the test's requester user" },
          }),
          reconnect: false,
          timeout: Math.max(1, deadline - performance.now()),
        });
        open.push(requester);
        const heard: Array<readonly [string, string]> = [];
        requester.subscribe("_INBOX.>", {
          callback: (_error, message) => {
            heard.push([message.subject, message.string()]);
          },
        });
        await answered(requester.flush(), deadline, "the server's answer to the requester's flush");

        const delivery = createConsumerDelivery({
          sessionID: SESSION,
          ledger: { delivered: () => false, liveFailed: async () => true },
          host: {
            deliver: (frame) => frame.done(),
            gap: () => undefined,
            log: () => undefined,
          },
          publish: (reply, body) => session.publish(reply, new TextEncoder().encode(body)),
          persist: () => true,
        });
        session.subscribe(delivery.subject, {
          callback: (_error, message: Msg) => delivery.receive(message),
        });
        await answered(session.flush(), deadline, "the server's answer to the session's flush");

        const frame = (seq: number, reply: string) => {
          const h = headers();
          h.set(RelayHeader.subject, AGENT);
          h.set(RelayHeader.streamSeq, String(seq));
          h.set(RelayHeader.streamID, "stream-reply-grant");
          h.set(RelayHeader.delivered, "1");
          h.set(RelayHeader.storedAt, new Date().toISOString());
          const body = JSON.stringify({ event_id: `evt-reply-grant-${seq}`, source: "agent" });
          requester.publish(deliverSubject(SESSION), new TextEncoder().encode(body), {
            reply,
            headers: h,
          });
        };
        const probe = (reply: string) => {
          const h = headers();
          h.set(RelayHeader.probe, "1");
          requester.publish(deliverSubject(SESSION), new Uint8Array(), { reply, headers: h });
        };
        const answersOn = (subject: string) =>
          heard.filter(([to]) => to === subject).map(([, body]) => body);

        const ownFrame = sessionReplySubject(createInbox(), SESSION);
        const ownProbe = sessionReplySubject(createInbox(), SESSION);
        frame(1, ownFrame);
        probe(ownProbe);
        await waitFor(
          () => answersOn(ownFrame).length === 2 && answersOn(ownProbe).length === 1,
          deadline,
          `received and done on ${ownFrame} and done on ${ownProbe}`
        );
        expect(answersOn(ownFrame)).toEqual(["received", "done"]);
        expect(answersOn(ownProbe)).toEqual(["done"]);
        expect(refusals).toEqual([]);

        const inbox = createInbox();
        const counterFrame = `${inbox}.2`;
        const plainProbe = createInbox();
        frame(2, counterFrame);
        probe(plainProbe);
        await waitFor(() => refusals.length === 3, deadline, "the server's three refusals");
        await answered(session.flush(), deadline, "the server's answer to the session's flush");
        await answered(requester.flush(), deadline, "the server's answer to the requester's flush");
        expect(refusals).toEqual([
          "PermissionViolationError",
          "PermissionViolationError",
          "PermissionViolationError",
        ]);
        expect(answersOn(counterFrame)).toEqual([]);
        expect(answersOn(plainProbe)).toEqual([]);
        expect(heard.map(([to]) => to).sort()).toEqual([ownFrame, ownFrame, ownProbe].sort());
      },
      ROW_MS
    );
  }
);
