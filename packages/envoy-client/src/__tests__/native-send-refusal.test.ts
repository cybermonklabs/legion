import { afterEach, describe, expect, test } from "bun:test";
import { agentSubject, type Envelope, SUBJECT_MAX_BYTES } from "@legion/contracts";
import { ENVOY_ROLE_SERVICE_PREFIX } from "@legion/contracts/envoy-native";
import { hostGate } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { settled, until } from "@legion/test-fixtures/wait";
import type { NatsConnection } from "@nats-io/nats-core";
import { catchupRigMissing, catchupService } from "../../test/native/catchup-service";
import { nativeCluster, useNativeClusterDirectory } from "../../test/native/cluster";
import { type ConnectionGate, connectionGate } from "../../test/native/connection-gate";
import { drivenClock } from "../../test/native/driven-clock";
import { hostStandIn } from "../../test/native/host-stand-in";
import { takesServiceRows } from "../../test/native/row-kinds";
import {
  clusterHooks,
  envelopeBody,
  notificationsOn,
  PROJECT,
  START_MS,
  sessionUser,
  startSession,
} from "../../test/native/session-harness";
import { nativePeriods } from "../native/clock";
import { randomId128 } from "../native/ids";
import type { PreparedSendResult } from "../native/publish";
import type { NativeSession } from "../native/session";

// A native send that cannot be delivered: a send on no notification subject, or whose body no
// recipient can read, fails to its sender, no empty message reaches a recipient, a send above the
// source admission limit (ENVOY_NOTIFICATIONS' `max_msg_size`) gets the too-large refusal, and one
// past the server's max payload gets it before its charge. One session sends through the three-server cluster, whose
// ENVOY_NOTIFICATIONS takes at most SOURCE_LIMIT bytes, with the catch-up service, which counts
// each agent's send at SENDER_RATE; a recipient's direct mail subject is read back from the
// stream. Run it alone:
// `LEGION_NATS_SERVER_BIN=/usr/local/bin/nats-server LEGION_CATCHUP_RIG_BIN=<catchuprig> bun test --timeout 45000 --preload @legion/test-fixtures/row-deadline src/__tests__/native-send-refusal.test.ts`.

const clusterDirectory = useNativeClusterDirectory();
const hostDirectory = temporaryDirectories("native-send-refusal-host");
const catchupGate = hostGate({ reason: takesServiceRows ? catchupRigMissing() : "" });

const SENDER = sessionUser("sess-refusal-sender");

/** ENVOY_NOTIFICATIONS' `max_msg_size` in this file: the source admission limit. */
const SOURCE_LIMIT = 4_096;

/** nats-server's max payload when its configuration names none: 1 MiB. */
const SERVER_MAX_PAYLOAD = 1024 * 1024;

/** The service's sender rate: one the file's sends never empty, so each agent's send is counted. */
const SENDER_RATE = { perMinute: 600 };

/** A recipient's direct mail subject of its own, so each row reads only its own sends. */
function recipientSubject(): string {
  return agentSubject(PROJECT, `sess-refusal-to-${randomId128().slice(0, 12)}`);
}

(takesServiceRows ? catchupGate.describe : describe.skip)(
  "a native send that cannot be delivered",
  () => {
    const service = catchupService(clusterDirectory, { senderRate: SENDER_RATE });
    const cluster = nativeCluster(clusterDirectory, {
      sessions: [SENDER],
      notificationsMaxMsgSize: SOURCE_LIMIT,
      catchup: service,
    });
    let harness: NatsConnection;
    let session: NativeSession | undefined;

    clusterHooks(cluster, {
      async ready(store) {
        harness = await store("harness");
      },
      async close() {
        await session?.close();
      },
    });

    afterEach(async () => {
      await session?.close();
      session = undefined;
    });

    /** The sending session, whose agent sends each take a charge before they publish, on a
     *  connection through `gate` where one is given. */
    async function sender(gate?: ConnectionGate): Promise<NativeSession> {
      const clock = drivenClock(START_MS);
      const host = hostStandIn({ directory: hostDirectory(), now: () => clock.now() });
      session = await startSession({
        cluster,
        user: SENDER,
        clock,
        host,
        periods: nativePeriods(),
        ...(gate === undefined ? {} : { connect: gate.connect }),
      });
      return session;
    }

    function charges(): number {
      return service.requestsOf("charge", SENDER).length;
    }

    /** Publishes a deliverable send on `subject` and waits for the stream to hold it, so every
     *  message an earlier send published there is stored before it. */
    async function fence(current: NativeSession, subject: string): Promise<void> {
      const result = current.prepareSend(subject, envelopeBody(subject, SENDER.sid));
      if (result.type !== "prepared") throw new Error("the fence's body was refused");
      expect(await settled("the fence's send", result.send.publish())).toMatchObject({
        type: "stored",
      });
    }

    /** A sending session each of whose charges `gate` holds. */
    async function heldCharges() {
      const gate = connectionGate();
      const current = await sender(gate);
      gate.hold("charge");
      return { gate, current };
    }

    /** Holds that no send before now charged: the only charge at the gate, which holds them in the
     *  order they were sent, is that of a deliverable send on `subject` made now. The send is
     *  then stored, after every message an earlier one published there. */
    async function chargesFirst(
      current: NativeSession,
      gate: ConnectionGate,
      subject: string,
      body = envelopeBody(subject, SENDER.sid)
    ): Promise<void> {
      const result = current.prepareSend(subject, body);
      if (result.type !== "prepared") throw new Error("the deliverable body was refused");
      const publishing = result.send.publish();
      await until("its charge", () => gate.held("charge").length > 0);
      expect(gate.held("charge")).toHaveLength(1);
      gate.release("charge");
      expect(await settled("the deliverable send", publishing)).toMatchObject({ type: "stored" });
    }

    test("an empty send fails to its sender before anything is charged or published, and no empty message reaches a recipient", async () => {
      const { gate, current } = await heldCharges();
      const subject = recipientSubject();
      expect(current.prepareSend(subject, new Uint8Array())).toEqual({
        type: "refused",
        refusal: { reason: "empty" },
      });
      await chargesFirst(current, gate, subject);
      const stored = await notificationsOn(harness, subject);
      expect(stored).toHaveLength(1);
      expect(stored.filter((message) => message.data.length === 0)).toEqual([]);
    });

    test("a send on a subject no notification has fails to its sender before anything is charged or published: one nats.js refuses, one that is no literal subject, one of another service such as a role send's, and one a byte past the subject bound", async () => {
      const { gate, current } = await heldCharges();
      const family = `notifications.agent.${PROJECT}.`;
      const subjects = {
        "no subject": "",
        "white space": `${family}a b`,
        "an empty token": `notifications.agent..${SENDER.sid}`,
        "a wildcard token": `notifications.agent.*.${SENDER.sid}`,
        "every subject below": "notifications.agent.>",
        "the family alone": "notifications",
        "a role send's": `${ENVOY_ROLE_SERVICE_PREFIX}send.session.${SENDER.sid}.${SENDER.ctx}`,
        "a byte past the bound": family.padEnd(SUBJECT_MAX_BYTES + 1, "a"),
      };
      const refused = Object.fromEntries(
        Object.entries(subjects).map(([name, subject]) => {
          const result = current.prepareSend(subject, envelopeBody(subject, SENDER.sid));
          return [name, result.type === "refused" ? result.refusal.reason : result.type];
        })
      );
      expect(refused).toEqual(
        Object.fromEntries(Object.keys(subjects).map((name) => [name, "subject"]))
      );
      await chargesFirst(current, gate, recipientSubject());
    });

    test("a body no recipient can read fails to its sender before anything is charged or published: bytes that are no UTF-8, a leading byte-order mark, no JSON, and JSON that is no envelope", async () => {
      const { gate, current } = await heldCharges();
      const subject = recipientSubject();
      const envelope = envelopeBody(subject, SENDER.sid);
      const bodies: Record<string, Uint8Array> = {
        "an invalid byte": Uint8Array.from([...envelope.slice(0, -2), 0xff, ...envelope.slice(-2)]),
        "a leading byte-order mark": Uint8Array.from([0xef, 0xbb, 0xbf, ...envelope]),
        "no JSON": new TextEncoder().encode("hello"),
        "no envelope": new TextEncoder().encode(JSON.stringify({ payload_summary: "hello" })),
      };
      const refusals: Record<string, PreparedSendResult> = {};
      for (const [name, body] of Object.entries(bodies)) {
        refusals[name] = current.prepareSend(subject, body);
      }
      expect(refusals).toEqual({
        "an invalid byte": {
          type: "refused",
          refusal: { reason: "envelope", detail: "the body is no UTF-8" },
        },
        "a leading byte-order mark": {
          type: "refused",
          refusal: { reason: "envelope", detail: "the body is no JSON" },
        },
        "no JSON": {
          type: "refused",
          refusal: { reason: "envelope", detail: "the body is no JSON" },
        },
        "no envelope": {
          type: "refused",
          refusal: {
            reason: "envelope",
            detail: expect.stringMatching(/^the body is no envelope/),
          },
        },
      });
      await chargesFirst(current, gate, subject);
      expect(await notificationsOn(harness, subject)).toHaveLength(1);
    });

    // A one-line message has no payload: its summary is its whole text. A summary that is only white
    // space, as Go's `unicode.IsSpace` reads it, leaves such a message with no text to read, and the
    // listener's `Envelope.Validate` refuses it as a reader would.
    test("a send whose summary is only white space and that has no payload fails to its sender as `envelope` before anything is charged or published, and a one-line send with a summary is stored", async () => {
      const { gate, current } = await heldCharges();
      const subject = recipientSubject();
      const blanks: Record<string, string> = {
        spaces: "   ",
        "tabs and newlines": "\t\n\t\r\n",
        "a next line (U+0085), which Go reads as white space and trim does not": "\u0085",
        "an ideographic space (U+3000)": "\u3000",
      };
      const refusals: Record<string, PreparedSendResult> = {};
      for (const [name, summary] of Object.entries(blanks)) {
        refusals[name] = current.prepareSend(
          subject,
          envelopeBody(subject, SENDER.sid, { payload_summary: summary })
        );
      }
      const refused: PreparedSendResult = {
        type: "refused",
        refusal: { reason: "envelope", detail: "the body is no envelope at payload_summary" },
      };
      expect(refusals).toEqual(
        Object.fromEntries(Object.keys(blanks).map((name) => [name, refused]))
      );
      const line = envelopeBody(subject, SENDER.sid, { payload_summary: "a one-line message" });
      await chargesFirst(current, gate, subject, line);
      const stored = await notificationsOn(harness, subject);
      expect(stored).toHaveLength(1);
      const envelope = JSON.parse(new TextDecoder().decode(stored[0]?.data)) as Envelope;
      expect(envelope.payload_summary).toBe("a one-line message");
      expect("payload" in envelope || "payload_ref" in envelope).toBe(false);
    });

    test("a send above the source admission limit gets the too-large refusal the stream gives, nothing is stored, and its charge stays taken", async () => {
      const current = await sender();
      const subject = recipientSubject();
      const body = envelopeBody(subject, SENDER.sid, { payload: "x".repeat(2 * SOURCE_LIMIT) });
      const result = current.prepareSend(subject, body);
      if (result.type !== "prepared") throw new Error("the oversized body was refused unread");
      const before = charges();
      expect(await settled("the oversized publish", result.send.publish())).toEqual({
        type: "refused",
        refusal: { reason: "too_large", detail: expect.any(String) },
        counted: true,
      });
      // The rig's observer sees the charge beside the service, so it can lag the send.
      await until("the oversized send's charge seen", () => charges() > before);
      expect(charges()).toBe(before + 1);
      await fence(current, subject);
      expect(await notificationsOn(harness, subject)).toHaveLength(1);
    });

    // The gate holds every charge the session sends: one sent before the refusal would hold the
    // publish, so it would never answer.
    test("a send past the server's max payload gets the too-large refusal before its charge, so it takes none, and nothing is stored", async () => {
      const gate = connectionGate();
      const current = await sender(gate);
      const subject = recipientSubject();
      const body = envelopeBody(subject, SENDER.sid, { payload: "x".repeat(SERVER_MAX_PAYLOAD) });
      const result = current.prepareSend(subject, body);
      if (result.type !== "prepared") throw new Error("the oversized body was refused unread");
      gate.hold("charge");
      expect(await settled("the publish past the max payload", result.send.publish())).toEqual({
        type: "refused",
        refusal: { reason: "too_large", detail: "past the server's max payload" },
        counted: false,
      });
      expect(gate.held("charge")).toEqual([]);
      gate.release("charge");
      await fence(current, subject);
      expect(await notificationsOn(harness, subject)).toHaveLength(1);
    });
  }
);
