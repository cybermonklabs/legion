import { afterEach, beforeEach, describe, expect, jest, test } from "bun:test";
import { BrokerTokenClient } from "@legion/cipher-client/token-client";
import { turn, turnsUntil } from "@legion/test-fixtures/fake-clock";
import { brokerCredential } from "../broker-credential";
import { brokerNatsCredential, keepNatsCredential } from "../nats-credential";
import { natsBrokerStandIns } from "./broker-stand-ins";
import { askedOf, fakeConnection, readerAtRest, VIOLATION } from "./nats-keeper-stand-ins";

const { podEnvironment, stubBroker } = natsBrokerStandIns("zz-diag-hold");

describe("diag", () => {
  beforeEach(() => {
    jest.useFakeTimers();
  });
  afterEach(() => {
    jest.useRealTimers();
  });

  test("diag: hold then release", async () => {
    const broker = stubBroker(600);
    const env = podEnvironment(broker.url);
    const { credential } = askedOf(brokerNatsCredential(env, "ses_held"));
    await credential.ready();
    const presented = (nonce: string) =>
      (credential.authenticator(nonce) as { auth_token: string } | undefined)?.auth_token;
    const first = presented("nonce-1");
    const fake = fakeConnection(() => credential.authenticator("nonce-again"));
    const warnings: string[] = [];
    const stop = keepNatsCredential(fake.connection, credential, (text) =>
      warnings.push(`${Date.now()} ${text.slice(0, 160)}`)
    );
    const calls: string[] = [];
    let tracing = false;
    const proto = BrokerTokenClient.prototype as unknown as Record<string, (...args: unknown[]) => unknown>;
    const token = proto.token;
    const drop = proto.drop;
    proto.token = function (this: BrokerTokenClient, ...args: unknown[]) {
      if (tracing && calls.length < 40) {
        const inHand = this.inHand();
        const renews = inHand === undefined ? "none" : String(this.renewalOf(inHand));
        calls.push(
          `token at ${Date.now()} minted ${broker.state.minted.length} inHand ${inHand?.accessToken.slice(-6)} renewsAt ${renews} expires ${inHand?.expiresAt.getTime()}\n${new Error().stack?.split("\n").slice(2, 9).join("\n")}`
        );
      }
      return token?.apply(this, args);
    };
    proto.drop = function (this: BrokerTokenClient, ...args: unknown[]) {
      if (tracing) calls.push(`DROP at ${Date.now()} ${new Error().stack?.split("\n").slice(2, 9).join("\n")}`);
      return drop?.apply(this, args);
    };
    try {
      broker.state.held = true;
      fake.push("error", VIOLATION);
      fake.push("error", VIOLATION);
      await readerAtRest(fake);
      jest.advanceTimersByTime(1);
      await turnsUntil("the trade that the second refusal asks for", () => broker.state.trades === 2);
      await credential.ready();
      await brokerCredential(env, "ses_held").headers("GET", "http://listener.test/");
      for (let second = 0; second < 180; second += 1) {
        jest.advanceTimersByTime(1_000);
        await turn();
        presented(`nonce-held-${second}`);
      }
      const heldTrades = broker.state.trades - 2;
      broker.state.held = false;
      tracing = true;
      calls.push(`release at ${Date.now()} held trades ${heldTrades}`);
      presented("nonce-released");
      for (let step = 0; step < 120 && broker.state.minted.length < 6; step += 1) {
        jest.advanceTimersByTime(1_000);
        for (let i = 0; i < 20; i += 1) await turn();
        if (broker.state.minted.length === 2 && fake.reconnects.length > 0) break;
      }
      const report = `minted ${broker.state.minted.length} trades ${broker.state.trades} reconnects ${fake.reconnects.length}\nWARNINGS\n${warnings.join("\n")}\nCALLS\n${calls.join("\n---\n")}`;
      console.log(`DIAG-BEGIN\n${report}\nDIAG-END`);
      expect(broker.state.minted.length, report).toBe(2);
      expect(first).toBeDefined();
    } finally {
      proto.token = token as (...args: unknown[]) => unknown;
      proto.drop = drop as (...args: unknown[]) => unknown;
      stop();
    }
  });
});
