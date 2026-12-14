import { describe, expect, test } from "bun:test";
import { agentSubject } from "@legion/contracts";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { until } from "@legion/test-fixtures/wait";
import type { NatsConnection } from "@nats-io/nats-core";
import { type CatchupStandIn, catchupStandIn } from "../../test/native/catchup-stand-in";
import {
  nativeCluster,
  nativeClusterEnabled,
  useNativeClusterDirectory,
} from "../../test/native/cluster";
import { drivenClock } from "../../test/native/driven-clock";
import { hostStandIn, shown } from "../../test/native/host-stand-in";
import {
  clusterHooks,
  PROJECT,
  readPosition,
  START_MS,
  sessionUser,
  startSession,
  storeCopy,
} from "../../test/native/session-harness";
import { nativePeriods } from "../native/clock";
import type { NativeCopy, NativeHost } from "../native/host";
import type { NativeSession } from "../native/session";

// Throwaway tester probe (not for the repository): the format rule of INFRA-8634 R1 at this head.
const clusterDirectory = useNativeClusterDirectory();
const hostDirectory = temporaryDirectories("native-tester-format");
const USER = sessionUser("sess-tester-format");

describe.skipIf(!nativeClusterEnabled)("tester probe: envelope format", () => {
  const cluster = nativeCluster(clusterDirectory, { sessions: [USER] });
  const sessions: NativeSession[] = [];
  let harness: NatsConnection;
  let catchup: CatchupStandIn;
  clusterHooks(cluster, {
    async ready(store) {
      harness = await store("harness");
      catchup = await catchupStandIn({ connection: await store("catchup") });
    },
    async close() {
      await Promise.all(sessions.splice(0).map((s) => s.close()));
      await catchup?.close();
    },
  });

  test("a format-2 copy: delivered, dead-lettered, or waiting?", async () => {
    const topic = agentSubject(PROJECT, USER.sid);
    const base = {
      event_id: "evt-f2",
      source: "agent",
      source_event_id: "src-f2",
      topic,
      dedupe_key: "rig.f2",
      issued_at: START_MS,
      trace_id: "trace-f2",
    };
    const enc = (v: unknown) => new TextEncoder().encode(JSON.stringify(v));
    const first = await storeCopy(cluster, harness, USER, { label: "first" });
    // A format-2 copy whose fields a format-1 reader also takes.
    const f2valid = await storeCopy(cluster, harness, USER, {
      label: "f2-valid",
      envelope: enc({ ...base, format: 2, payload_summary: "format two, v1-readable" }),
    });
    // A format-2 copy that a format-1 reader cannot parse (no payload_summary, a new field).
    const f2new = await storeCopy(cluster, harness, USER, {
      label: "f2-new",
      envelope: enc({ ...base, event_id: "evt-f2n", format: 2, summary_v2: { text: "new shape" } }),
    });
    const last = await storeCopy(cluster, harness, USER, { label: "last" });
    const stand = hostStandIn({ directory: hostDirectory() });
    const copies: NativeCopy[] = [];
    const told: { digest: string; format: number }[] = [];
    const host: NativeHost = {
      handle: (copy) => {
        copies.push(copy);
        return stand.handle(copy);
      },
      reportGap: (gap) => stand.reportGap(gap),
      waitsForNewerReader: (copy) => {
        told.push({ digest: copy.publicationDigest, format: copy.format });
        stand.waitsForNewerReader(copy);
      },
      follows: () => stand.follows(),
    };
    const session = await startSession({
      cluster,
      user: USER,
      clock: drivenClock(START_MS),
      host,
      periods: nativePeriods(),
    });
    sessions.push(session);
    await until("the host told of the newer format", () => told.length === 1);
    await until("first copy durable", async () => {
      const read = await readPosition(harness, USER);
      return read?.position.mailbox_seq === first.seq ? true : undefined;
    });
    // Give any later copy every chance to pass the parked one.
    await Bun.sleep(3000);
    const summaries = copies.map(
      (c) => JSON.parse(new TextDecoder().decode(c.envelope)).payload_summary ?? "<none>"
    );
    const deadLetters = catchup.requestsOf("deadletter", USER).map((r) => r.request);
    const position = await readPosition(harness, USER);
    console.log(
      "PROBE",
      JSON.stringify({
        seqs: { first: first.seq, f2valid: f2valid.seq, f2new: f2new.seq, last: last.seq },
        summaries,
        told,
        deadLetters,
        newerFormat: session.counters().newerFormat,
        envelopeRefused: session.counters().envelopeRefused,
        mailbox_seq: position?.position.mailbox_seq,
      })
    );
    expect(summaries).toEqual(["first"]);
    expect(told).toEqual([{ digest: f2valid.digest, format: 2 }]);
    expect(deadLetters).toEqual([]);
    expect(session.counters().newerFormat).toBe(1);
    expect(position?.position.mailbox_seq).toBe(first.seq);
  });
});
