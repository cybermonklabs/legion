import { afterEach, describe, expect, test } from "bun:test";
import { agentSubject, type Envelope } from "@legion/contracts";
import { decodeCatchup } from "@legion/contracts/envoy-native";
import { hostGate } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { settled, until } from "@legion/test-fixtures/wait";
import type { NatsConnection } from "@nats-io/nats-core";
import { catchupRigMissing, catchupService } from "../../test/native/catchup-service";
import { nativeCluster, useNativeClusterDirectory } from "../../test/native/cluster";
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

// A native send that cannot be delivered: a send whose body no recipient can read fails to its
// sender, no empty message reaches a recipient, and a send above the source admission limit
// (ENVOY_NOTIFICATIONS' `max_msg_size`) gets the too-large refusal. One rated session sends
// through the three-server cluster, whose ENVOY_NOTIFICATIONS takes at most SOURCE_LIMIT bytes,
// with the catch-up service, which counts each agent's send at SENDER_RATE; a recipient's direct
// mail subject is read back from the stream. Run it alone:
// `LEGION_NATS_SERVER_BIN=/usr/local/bin/nats-server LEGION_CATCHUP_RIG_BIN=<catchuprig> bun test --timeout 45000 --preload @legion/test-fixtures/row-deadline src/__tests__/native-send-refusal.test.ts`.

const clusterDirectory = useNativeClusterDirectory();
const hostDirectory = temporaryDirectories("native-send-refusal-host");
const catchupGate = hostGate({ reason: takesServiceRows ? catchupRigMissing() : "" });

const SENDER = sessionUser("sess-refusal-sender");

/** ENVOY_NOTIFICATIONS' `max_msg_size` in this file: the source admission limit. */
const SOURCE_LIMIT = 4_096;

/** nats-server's max payload when its configuration names none: 1 MiB. */
const SERVER_MAX_PAYLOAD = 1024 * 1024;

/** The service's sender rate: one the file's sends never empty, so each send is counted and its
 *  settle can give its charge back. */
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

    /** The sending session, rated, so a send that reaches its publish reserves first. */
    async function sender(): Promise<NativeSession> {
      const clock = drivenClock(START_MS);
      const host = hostStandIn({ directory: hostDirectory(), now: () => clock.now() });
      session = await startSession({
        cluster,
        user: SENDER,
        clock,
        host,
        periods: nativePeriods(),
        senderBudget: "rated",
      });
      return session;
    }

    function reserves(): number {
      return service.requestsOf("reserve", SENDER).length;
    }

    /** The reservation of `publicationId` as the service served it: each reserve and settle the
     *  sender sent for it, with the instance each reserve answered and whether a settle gave the
     *  charge back; undefined while a request of it waits for its answer. */
    function reservationOf(publicationId: string) {
      const requests = [
        ...service.requestsOf("reserve", SENDER),
        ...service.requestsOf("settle", SENDER),
      ];
      if (requests.some((request) => request.answer === undefined)) return;
      const reserved = service.requestsOf("reserve", SENDER).flatMap((request) => {
        const body = decodeCatchup("CatchupReserveRequest", JSON.stringify(request.body));
        const answer = decodeCatchup("CatchupReserveAnswer", request.answer ?? "");
        return body.publication_id === publicationId ? [{ body, answer }] : [];
      });
      const settles = service.requestsOf("settle", SENDER).flatMap((request) => {
        const body = decodeCatchup("CatchupSettleRequest", JSON.stringify(request.body));
        const answer = decodeCatchup("CatchupSettleAnswer", request.answer ?? "");
        return body.publication_id === publicationId ? [{ body, answer }] : [];
      });
      return {
        sid: SENDER.sid,
        publicationId,
        source: reserved[0]?.body.source,
        reserves: reserved.length,
        instances: reserved.flatMap(({ answer }) =>
          "result" in answer && answer.result.instance !== undefined ? [answer.result.instance] : []
        ),
        settles: settles.map(({ body }) => ({ outcome: body.outcome, instance: body.instance })),
        refunded: settles.some(({ answer }) => "result" in answer && answer.result.refunded),
      };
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

    test("an empty send fails to its sender before anything is reserved or published, and no empty message reaches a recipient", async () => {
      const current = await sender();
      const subject = recipientSubject();
      const before = reserves();
      expect(current.prepareSend(subject, new Uint8Array())).toEqual({
        type: "refused",
        refusal: { reason: "empty" },
      });
      expect(reserves()).toBe(before);
      await fence(current, subject);
      const stored = await notificationsOn(harness, subject);
      expect(stored).toHaveLength(1);
      expect(stored.filter((message) => message.data.length === 0)).toEqual([]);
    });

    test("a body no recipient can read fails to its sender before anything is reserved or published: bytes that are no UTF-8, a leading byte-order mark, no JSON, and JSON that is no envelope", async () => {
      const current = await sender();
      const subject = recipientSubject();
      const envelope = envelopeBody(subject, SENDER.sid);
      const bodies: Record<string, Uint8Array> = {
        "an invalid byte": Uint8Array.from([...envelope.slice(0, -2), 0xff, ...envelope.slice(-2)]),
        "a leading byte-order mark": Uint8Array.from([0xef, 0xbb, 0xbf, ...envelope]),
        "no JSON": new TextEncoder().encode("hello"),
        "no envelope": new TextEncoder().encode(JSON.stringify({ payload_summary: "hello" })),
      };
      const before = reserves();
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
      expect(reserves()).toBe(before);
      await fence(current, subject);
      expect(await notificationsOn(harness, subject)).toHaveLength(1);
    });

    // A one-line message has no payload: its summary is its whole text. A summary that is only white
    // space, as Go's `unicode.IsSpace` reads it, leaves such a message with no text to read, and the
    // listener's `Envelope.Validate` refuses it as a reader would.
    test("a send whose summary is only white space and that has no payload fails to its sender as `envelope` before anything is reserved or published, and a one-line send with a summary is stored", async () => {
      const current = await sender();
      const subject = recipientSubject();
      const blanks: Record<string, string> = {
        spaces: "   ",
        "tabs and newlines": "\t\n\t\r\n",
        "a next line (U+0085), which Go reads as white space and trim does not": "\u0085",
        "an ideographic space (U+3000)": "\u3000",
      };
      const before = reserves();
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
      expect(reserves()).toBe(before);

      const line = current.prepareSend(
        subject,
        envelopeBody(subject, SENDER.sid, { payload_summary: "a one-line message" })
      );
      if (line.type !== "prepared") throw new Error("the one-line send was refused");
      expect(await settled("the one-line send", line.send.publish())).toMatchObject({
        type: "stored",
      });
      // The rig's observer sees the reservation beside the service, so it can lag the send.
      await until("the one-line send's reservation seen", () => reserves() > before);
      expect(reserves()).toBe(before + 1);
      const stored = await notificationsOn(harness, subject);
      expect(stored).toHaveLength(1);
      const envelope = JSON.parse(new TextDecoder().decode(stored[0]?.data)) as Envelope;
      expect(envelope.payload_summary).toBe("a one-line message");
      expect("payload" in envelope || "payload_ref" in envelope).toBe(false);
    });

    test("a send above the source admission limit gets the too-large refusal the stream gives, nothing is stored, and its reservation settles `refused` naming its instance and is given back", async () => {
      const current = await sender();
      const subject = recipientSubject();
      const body = envelopeBody(subject, SENDER.sid, { payload: "x".repeat(2 * SOURCE_LIMIT) });
      const result = current.prepareSend(subject, body);
      if (result.type !== "prepared") throw new Error("the oversized body was refused unread");
      expect(await settled("the oversized publish", result.send.publish())).toEqual({
        type: "refused",
        refusal: { reason: "too_large", detail: expect.any(String) },
        budget: { type: "settled", outcome: "refused", refunded: true },
      });
      const reservation = await until("the reservation's settle seen", () => {
        const served = reservationOf(result.send.publicationId);
        return served !== undefined && served.settles.length > 0 && served;
      });
      expect(reservation).toEqual({
        sid: SENDER.sid,
        publicationId: result.send.publicationId,
        source: "agent",
        reserves: 1,
        instances: [expect.stringMatching(/^[0-9a-f]{32}$/)],
        settles: [{ outcome: "refused", instance: expect.stringMatching(/^[0-9a-f]{32}$/) }],
        refunded: true,
      });
      expect(reservation?.settles[0]?.instance).toBe(reservation?.instances[0]);
      await fence(current, subject);
      expect(await notificationsOn(harness, subject)).toHaveLength(1);
    });

    test("a send past the server's max payload gets the too-large refusal before it is sent, and nothing is stored", async () => {
      const current = await sender();
      const subject = recipientSubject();
      const body = envelopeBody(subject, SENDER.sid, { payload: "x".repeat(SERVER_MAX_PAYLOAD) });
      const result = current.prepareSend(subject, body);
      if (result.type !== "prepared") throw new Error("the oversized body was refused unread");
      expect(await settled("the publish past the max payload", result.send.publish())).toEqual({
        type: "refused",
        refusal: { reason: "too_large", detail: "past the server's max payload" },
        budget: { type: "settled", outcome: "refused", refunded: true },
      });
      await fence(current, subject);
      expect(await notificationsOn(harness, subject)).toHaveLength(1);
    });
  }
);
