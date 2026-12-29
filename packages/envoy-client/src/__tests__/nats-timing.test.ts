import { describe, expect, test } from "bun:test";
import { nkeys } from "@nats-io/nats-core";
import { RECOVERY_BOUND_MS } from "../../test/stall-scenario";
import { natsConnectionOptions, natsRecoveryBoundMs } from "../nats-connection";
import type { NatsCredential } from "../nats-credential";

const credentials: readonly NatsCredential[] = [
  { kind: "none" },
  {
    kind: "seed",
    seed: { value: new TextDecoder().decode(nkeys.createUser().getSeed()), source: "test" },
  },
];

describe("the NATS timing a session dials with", () => {
  test("is a ping every 10 s, dropped at two unanswered pings, and a 10 s dial, unless a timing is handed", () => {
    for (const credential of credentials) {
      for (const servers of [["nats://127.0.0.1:4222"], ["wss://hub.example"]]) {
        expect(natsConnectionOptions({ servers, name: "timing", credential })).toMatchObject({
          pingInterval: 10_000,
          maxPingOut: 2,
          timeout: 10_000,
        });
        expect(
          natsConnectionOptions({
            servers,
            name: "timing",
            credential,
            timing: { pingIntervalMs: 2_000, dialTimeoutMs: 1_500 },
          })
        ).toMatchObject({ pingInterval: 2_000, maxPingOut: 2, timeout: 1_500 });
      }
    }
  });

  test("recovers within the 60 s requirement, past a hung redial of 10 s and the 2 s wait after it", () => {
    expect(natsRecoveryBoundMs()).toBeLessThan(RECOVERY_BOUND_MS);
    expect(natsRecoveryBoundMs()).toBeGreaterThanOrEqual(3 * 10_000 + 10_000 + 2_000);
    expect(natsRecoveryBoundMs({ pingIntervalMs: 2_000, dialTimeoutMs: 2_000 })).toBeLessThan(
      natsRecoveryBoundMs()
    );
  });
});
