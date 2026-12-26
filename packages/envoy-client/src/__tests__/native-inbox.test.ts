import { describe, expect, test } from "bun:test";
import {
  decodeCatchup,
  ENVOY_NATIVE_REPLY_SUFFIX_MAX_BYTES,
  ENVOY_NATIVE_SESSION_ID_MAX_BYTES,
  encodeCatchup,
  sessionReplyPrefix,
  sessionServiceSubject,
} from "@legion/contracts/envoy-native";
import { hostGate } from "@legion/test-fixtures/host-tools";
import { settled } from "@legion/test-fixtures/wait";
import type { NatsConnection } from "@nats-io/nats-core";
import { catchupRigMissing, catchupService } from "../../test/native/catchup-service";
import { nativeCluster, useNativeClusterDirectory } from "../../test/native/cluster";
import { drivenClock } from "../../test/native/driven-clock";
import { CTX } from "../../test/native/frame-builders";
import { otherTest, takesServiceRows } from "../../test/native/row-kinds";
import { clusterHooks, sessionUser } from "../../test/native/session-harness";
import { randomId128 } from "../native/ids";
import { ContextInbox } from "../native/inbox";

// The reply-subject bound of the context inbox: its longest reply subject, for a session id at
// the native bound, goes through the three-server cluster under the session context's exact grant
// to the catch-up service (test/native/catchup-service.ts) and gets the service's answer; a
// session id one byte past the bound is refused before anything is sent, on a connection that
// records what would be. Run it alone:
// `LEGION_NATS_SERVER_BIN=/usr/local/bin/nats-server LEGION_CATCHUP_RIG_BIN=<catchuprig> bun test --timeout 45000 --preload @legion/test-fixtures/row-deadline src/__tests__/native-inbox.test.ts`.

const clusterDirectory = useNativeClusterDirectory();
const catchupGate = hostGate({ reason: takesServiceRows ? catchupRigMissing() : "" });

/** A session context whose session id is at the native bound. */
const AT_BOUND = sessionUser("s".repeat(ENVOY_NATIVE_SESSION_ID_MAX_BYTES));

(takesServiceRows ? catchupGate.describe : describe.skip)(
  "the context inbox on the cluster",
  () => {
    const service = catchupService(clusterDirectory);
    const cluster = nativeCluster(clusterDirectory, { sessions: [AT_BOUND], catchup: service });
    const open = clusterHooks(cluster, {
      async ready() {},
      async close() {},
    });

    // The inbox's tail check of a context no session registered: the service answers it with the
    // challenge of a context it holds no head of, and the service import carries the answer back to
    // the reply subject the inbox built.
    test("ContextInbox's longest reply subject, at the native session id bound, goes through the cluster within the shared suffix bound and gets its answer", async () => {
      const subject = sessionServiceSubject("tail", AT_BOUND.sid, AT_BOUND.ctx);
      const connection = await cluster.connectSession(AT_BOUND.sid, AT_BOUND.ctx);
      open.push(connection);
      const inbox = new ContextInbox({
        connection,
        session: AT_BOUND.sid,
        context: AT_BOUND.ctx,
        clock: drivenClock(),
        random: (into) => into.fill(0xff),
      });
      const requestId = randomId128();
      try {
        await connection.flush();
        const outcome = await settled(
          "the answer on the longest reply subject",
          inbox.request(
            subject,
            encodeCatchup("CatchupTailRequest", { request_id: requestId }),
            1_000,
            (message) => ({
              value: {
                subject: message.subject,
                answer: decodeCatchup("CatchupTailAnswer", message.string()),
              },
            })
          )
        );
        if (outcome.type !== "answer") throw new Error(`the request ended ${outcome.type}`);
        expect(outcome.value.answer).toMatchObject({
          request_id: requestId,
          challenge: { challenge: { reason: "unknown" } },
        });
        expect(service.requestsOf("tail", AT_BOUND).map((request) => request.requestId)).toEqual([
          requestId,
        ]);
        const reply = outcome.value.subject;
        const prefix = sessionReplyPrefix(AT_BOUND.sid, AT_BOUND.ctx);
        expect(reply.startsWith(prefix)).toBe(true);
        const suffix = reply.slice(prefix.length);
        const bytes = new TextEncoder().encode(suffix).byteLength;
        expect(bytes).toBeLessThanOrEqual(ENVOY_NATIVE_REPLY_SUFFIX_MAX_BYTES);
        expect(bytes).toBe(ENVOY_NATIVE_REPLY_SUFFIX_MAX_BYTES);
        expect(suffix).toMatch(/^\.[0-9a-f]{32}\.[0-9a-f]{32}$/);
      } finally {
        inbox.close();
      }
    });
  }
);

function transport() {
  const subscriptions: string[] = [];
  const sent: { readonly subject: string; readonly reply: string | undefined }[] = [];
  const connection = {
    subscribe(subject: string) {
      subscriptions.push(subject);
      return { unsubscribe() {} };
    },
    publish(subject: string, _payload: string | Uint8Array, options?: { readonly reply?: string }) {
      sent.push({ subject, reply: options?.reply });
    },
  } as unknown as NatsConnection;
  return { connection, subscriptions, sent };
}

otherTest(
  "ContextInbox refuses a session id one byte above the native bound before subscribing or sending a request",
  () => {
    const wire = transport();
    expect(() => {
      const inbox = new ContextInbox({
        connection: wire.connection,
        session: "s".repeat(ENVOY_NATIVE_SESSION_ID_MAX_BYTES + 1),
        context: CTX,
        clock: drivenClock(),
        random: (into) => into.fill(0xff),
      });
      try {
        void inbox.request("native-inbox-request", new Uint8Array(), 1_000, () => ({
          value: "answer",
        }));
      } finally {
        inbox.close();
      }
    }).toThrow();
    expect(wire.subscriptions).toEqual([]);
    expect(wire.sent).toEqual([]);
  }
);
