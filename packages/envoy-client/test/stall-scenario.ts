import { expect } from "bun:test";
import { timeLeft } from "@legion/test-fixtures/wait";
import { jetstream } from "@nats-io/jetstream";
import { type KV, Kvm } from "@nats-io/kv";
import { connect } from "@nats-io/transport-node";
import { z } from "zod";
import { deliverSubject } from "../src/consumer-delivery";
import { STORED_WHILE_AWAY_SUFFIX } from "../src/delivery-ledger";
import type { NatsTiming } from "../src/nats-timing";
import type { EnvoyStack } from "./envoy-stack";
import type { StallProxy } from "./stall-proxy";

export const RECOVERY_BOUND_MS = 60_000;

export const FREEZE_HEARTBEAT_MS = "3600000";

export const FREEZE_NATS_TIMING: NatsTiming = { pingIntervalMs: 2_000, dialTimeoutMs: 2_000 };

export const FREEZE_NATS_ENVIRONMENT = {
  ENVOY_NATS_PING_INTERVAL_MS: String(FREEZE_NATS_TIMING.pingIntervalMs),
  ENVOY_NATS_DIAL_TIMEOUT_MS: String(FREEZE_NATS_TIMING.dialTimeoutMs),
};

export interface FreezeScenarioHost {
  readonly label: string;
  readonly stack: EnvoyStack;
  readonly sessionID: string;
  readonly proxy: StallProxy;
  readonly recoveryBoundMs: number;
  shown(marker: string): readonly string[];
  waitFor(
    condition: () => boolean | Promise<boolean>,
    deadline: number | undefined,
    what: string
  ): Promise<void>;
}

const SessionEntrySchema = z.object({
  delivery: z.string().optional(),
  epoch: z.string().optional(),
});

const ConnzSchema = z.object({
  connections: z
    .array(
      z.object({
        start: z.string(),
        subscriptions_list: z.array(z.string()).optional(),
      })
    )
    .optional(),
});

async function sessionEntry(
  sessions: KV,
  sessionID: string
): Promise<z.infer<typeof SessionEntrySchema> | undefined> {
  const entry = await sessions.get(sessionID);
  if (entry === null || entry.operation !== "PUT") return undefined;
  return SessionEntrySchema.parse(entry.json());
}

async function subscribedSince(monitorUrl: string, subject: string, since: number) {
  const response = await fetch(`${monitorUrl}/connz?subs=1`);
  if (!response.ok) return false;
  const connz = ConnzSchema.parse(await response.json());
  return (connz.connections ?? []).some(
    (connection) =>
      Date.parse(connection.start) >= since &&
      (connection.subscriptions_list ?? []).includes(subject)
  );
}

export async function runFreezeScenario(host: FreezeScenarioHost): Promise<void> {
  const { label, stack, sessionID, proxy, recoveryBoundMs, shown, waitFor } = host;
  const sessionSubject = deliverSubject(sessionID);
  const send = async (marker: string) => {
    const answer = await fetch(`${stack.envoyUrl}/v1/messages/send`, {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ target_session: sessionID, source: "agent", message: marker }),
    });
    expect(answer.status).toBe(200);
  };
  const run = crypto.randomUUID();
  const observer = await connect({
    servers: [stack.natsUrl],
    name: `stall-observer-${run}`,
    timeout: timeLeft(),
  });
  try {
    const sessions = await new Kvm(jetstream(observer, { timeout: timeLeft() })).open(
      "envoy_sessions"
    );
    let firstEpoch: string | undefined;
    await waitFor(
      async () => {
        const entry = await sessionEntry(sessions, sessionID);
        if (entry === undefined) return false;
        firstEpoch = entry.delivery === "consumer" ? entry.epoch : undefined;
        if (firstEpoch === undefined) return false;
        return await subscribedSince(stack.monitorUrl, sessionSubject, 0);
      },
      undefined,
      "the session's registration answered consumer, with its relay subject subscribed"
    );

    const live = `stall-live-before-${run}`;
    await send(live);
    await waitFor(() => shown(live).length > 0, undefined, "the live message");

    const frozenAt = proxy.freeze();
    const missed = `stall-missed-${run}`;
    await send(missed);
    await waitFor(
      () => shown(missed).length > 0,
      frozenAt + recoveryBoundMs,
      "the message sent while the path was frozen"
    );
    const shownAt = Date.now();
    const resubscribed = proxy.connections.find(
      (opened) => opened.acceptedAt >= frozenAt && opened.subscribedAt !== undefined
    );
    console.log(
      `${label}: resubscribed ${(((resubscribed?.subscribedAt ?? Number.NaN) - frozenAt) / 1000).toFixed(1)} s, missed message shown ${((shownAt - frozenAt) / 1000).toFixed(1)} s after the freeze, bound ${(recoveryBoundMs / 1000).toFixed(1)} s`
    );
    expect(resubscribed?.subscribedAt).toBeDefined();
    expect((resubscribed?.subscribedAt ?? Number.POSITIVE_INFINITY) - frozenAt).toBeLessThan(
      recoveryBoundMs
    );
    expect(shownAt - frozenAt).toBeLessThan(recoveryBoundMs);
    expect(await subscribedSince(stack.monitorUrl, sessionSubject, frozenAt)).toBe(true);
    let renewed: z.infer<typeof SessionEntrySchema> | undefined;
    await waitFor(
      async () => {
        renewed = await sessionEntry(sessions, sessionID);
        return renewed?.delivery === "consumer" && renewed.epoch !== firstEpoch;
      },
      undefined,
      "the session's registration of a new epoch"
    );
    expect(renewed?.delivery).toBe("consumer");
    expect(renewed?.epoch).toBeDefined();
    expect(renewed?.epoch).not.toBe(firstEpoch);

    const after = `stall-live-after-${run}`;
    await send(after);
    await waitFor(() => shown(after).length > 0, undefined, "the message after the reconnect");

    for (const marker of [live, missed, after]) {
      const messages = shown(marker);
      expect(messages).toHaveLength(1);
      expect(messages[0]?.includes(STORED_WHILE_AWAY_SUFFIX)).toBe(false);
    }
  } finally {
    await observer.close();
  }
}
