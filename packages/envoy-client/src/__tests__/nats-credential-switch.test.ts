import { afterEach, beforeEach, describe, expect, jest, spyOn, test } from "bun:test";
import { turn, turnsUntil } from "@legion/test-fixtures/fake-clock";
import { brokerNatsCredential, followNatsCredential } from "../nats-credential";
import { natsBrokerStandIns } from "./broker-stand-ins";
import { ending, fakeConnection, readerAtRest } from "./nats-keeper-stand-ins";

const { podEnvironment, stubBroker } = natsBrokerStandIns("nats-credential-switch");

const PROBLEMS = [
  ["try_again", "a token to try again"],
  ["another_list", "a token of another list"],
] as const;

describe("followNatsCredential within a bound", () => {
  beforeEach(() => {
    jest.useFakeTimers();
  });
  afterEach(() => {
    jest.useRealTimers();
  });

  // If this test fails because it is brittle, delete it.
  test("a new session's token that never comes fails at the trade's share of the bound", async () => {
    const broker = stubBroker(600);
    let session = "ses_from";
    const credential = brokerNatsCredential(podEnvironment(broker.url), () => session);
    await credential.ready();
    credential.authenticator("nonce-1");
    broker.state.down = true;
    session = "ses_to";
    const fake = fakeConnection(() => credential.authenticator("nonce-again"));
    let refused = false;
    const warn = spyOn(console, "warn").mockImplementation((line: unknown) => {
      if (String(line).includes("trading again")) refused = true;
    });
    try {
      const follow = ending(followNatsCredential(fake.connection, credential, 4_000));
      await turnsUntil("the new session's first trade answered", () => refused);
      jest.advanceTimersByTime(1_999);
      await turn();
      expect(follow.outcome()).toBeUndefined();
      jest.advanceTimersByTime(1);
      await turnsUntil("the follow's end at 2 s", () => follow.outcome() !== undefined);
      expect(String(follow.outcome())).toContain(
        "the NATS connection could not take the new session's token: "
      );
      expect(String(follow.outcome())).toContain("HTTP 503");
      expect(fake.reconnects).toEqual([]);
    } finally {
      warn.mockRestore();
    }
  });

  // If this test fails because it is brittle, delete it.
  test("a connection that never comes back fails at what is left of the bound", async () => {
    const broker = stubBroker(600);
    let session = "ses_from";
    const credential = brokerNatsCredential(podEnvironment(broker.url), () => session);
    await credential.ready();
    credential.authenticator("nonce-1");
    session = "ses_to";
    const fake = fakeConnection(() => {});
    const follow = ending(followNatsCredential(fake.connection, credential, 4_000));
    await turnsUntil("asked to reconnect", () => fake.reconnects.length === 1);
    jest.advanceTimersByTime(3_999);
    await turn();
    expect(follow.outcome()).toBeUndefined();
    expect(fake.readerStopped()).toBe(false);
    jest.advanceTimersByTime(1);
    await turnsUntil("the follow's end at 4 s", () => follow.outcome() !== undefined);
    expect(String(follow.outcome())).toContain(
      "the NATS connection did not come back as the new session within 4 s"
    );
    expect(fake.reconnects.length).toBe(1);
    expect(fake.readerStopped()).toBe(true);
  });

  async function switching() {
    const broker = stubBroker(600);
    const host = { session: "ses_from" };
    const credential = brokerNatsCredential(podEnvironment(broker.url), () => host.session);
    await credential.ready();
    credential.authenticator("nonce-1");
    credential.admitted();
    const fake = fakeConnection(() => {
      credential.authenticator("nonce-again");
    });
    const following = async () => {
      const follow = ending(followNatsCredential(fake.connection, credential, 4_000));
      await turnsUntil(
        "the follow at its wait for the connection, or its end",
        () => !fake.readerStopped() || follow.outcome() !== undefined
      );
      return follow;
    };
    return { broker, host, credential, fake, following };
  }

  async function failedSwitch(problem = "") {
    const { broker, host, credential, fake, following } = await switching();
    const failing = async () => {
      const follow = await following();
      jest.advanceTimersByTime(4_000);
      await turnsUntil("the follow's end", () => follow.outcome() !== undefined);
      expect(String(follow.outcome())).toContain(
        "the NATS connection did not come back as the new session within 4 s"
      );
    };
    host.session = "ses_to";
    broker.state.pathProblem = problem;
    await failing();
    return { broker, host, credential, fake, following, failing };
  }

  for (const [problem, token] of [
    ["", "a token without a problem"],
    ["try_again", "a token to try again"],
    ["another_list", "a token of another list"],
  ] as const) {
    test(`a follow after one that failed waits for an admission of ${token} too`, async () => {
      const { broker, fake, following, failing } = await failedSwitch(problem);
      await failing();
      const before = fake.reconnects.length;
      const admitted = await following();
      expect(admitted.outcome()).toBeUndefined();
      expect(fake.reconnects.length).toBe(before + 1);
      fake.push("reconnect");
      await turnsUntil("the follow's end", () => admitted.outcome() !== undefined);
      expect(admitted.outcome()).toBe("followed");
      const asked = fake.reconnects.length;
      expect((await following()).outcome()).toBe("followed");
      expect(fake.reconnects.length).toBe(asked);
      expect(broker.state.minted.map((one) => one.session)).toEqual(["ses_from", "ses_to"]);
    });
  }

  async function landedDuringTheFollow(problem: string) {
    const { broker, host, credential, fake, following } = await switching();
    host.session = "ses_to";
    broker.state.seconds = 2;
    const follow = await following();
    expect(fake.reconnects.length).toBe(1);
    broker.state.pathProblem = problem;
    broker.state.seconds = 600;
    jest.advanceTimersByTime(1_000);
    await credential.renew();
    expect(credential.needsReconnect()).toBe(true);
    fake.push("reconnect");
    await readerAtRest(fake);
    await turn();
    expect(broker.state.minted.map((one) => one.session)).toEqual(["ses_from", "ses_to", "ses_to"]);
    return { fake, follow, following };
  }

  for (const [problem, token] of PROBLEMS) {
    test(`a follow ends on its own session's admitted connection where ${token} landed since`, async () => {
      const { fake, follow, following } = await landedDuringTheFollow(problem);
      expect(follow.outcome()).toBe("followed");
      expect((await following()).outcome()).toBe("followed");
      expect(fake.reconnects.length).toBe(1);
    });
  }

  test("a follow reconnects once more where a token without a problem landed since, and ends at its admission", async () => {
    const { fake, follow } = await landedDuringTheFollow("");
    expect(follow.outcome()).toBeUndefined();
    expect(fake.reconnects.length).toBe(2);
    fake.push("reconnect");
    await turnsUntil("the follow's end", () => follow.outcome() !== undefined);
    expect(follow.outcome()).toBe("followed");
    expect(fake.reconnects.length).toBe(2);
  });

  test("a follow after one that failed returns at once where the hub admitted the token meanwhile", async () => {
    const { credential, fake, following } = await failedSwitch();
    credential.admitted();
    const asked = fake.reconnects.length;
    expect((await following()).outcome()).toBe("followed");
    expect(fake.reconnects.length).toBe(asked);
  });

  test("a switch back to a session admitted before the failed one waits for a new admission of its token", async () => {
    const { broker, host, failing } = await failedSwitch();
    host.session = "ses_from";
    await failing();
    await failing();
    expect(broker.state.minted.map((one) => one.session)).toEqual(["ses_from", "ses_to"]);
  });

  for (const [does, later] of [
    ["reconnects after it where a renewal", []],
    ["leaves the reconnect to a second switch that", ["ses_third"]],
    ["leaves the reconnect to a switch away and one back that", ["ses_third", "ses_to"]],
  ] as const) {
    for (const [problem, token] of PROBLEMS)
      test(`a switch in its flush ${does} lands ${token}`, async () => {
        const broker = stubBroker(600);
        let session = "ses_from";
        const credential = brokerNatsCredential(podEnvironment(broker.url), () => session);
        await credential.ready();
        credential.authenticator("nonce-1");
        credential.admitted();
        const flushes: (() => void)[] = [];
        const fake = fakeConnection(() => credential.authenticator("nonce-again"));
        const connection = {
          ...fake.connection,
          flush: () => new Promise<void>((resolve) => flushes.push(resolve)),
        };
        session = "ses_to";
        broker.state.seconds = 4;
        const first = ending(followNatsCredential(connection, credential));
        await turnsUntil("the switch at its flush", () => flushes.length === 1);
        jest.advanceTimersByTime(2_000);
        broker.state.seconds = 600;
        broker.state.pathProblem = problem;
        if (later.length === 0) await credential.renew();
        for (const [place, name] of later.entries()) {
          session = name;
          ending(followNatsCredential(connection, credential));
          await turnsUntil("the later switch at its flush", () => flushes.length === place + 2);
        }
        expect(credential.asksAgain() || credential.listDiffers() !== undefined).toBe(true);
        flushes[0]?.();
        for (let turns = 0; turns < 20; turns++) await turn();
        expect(fake.reconnects.length).toBe(later.length === 0 ? 1 : 0);
        for (const answer of flushes.slice(1)) answer();
        await turnsUntil("the one reconnect", () => fake.reconnects.length === 1);
        expect(credential.needsReconnect()).toBe(false);
        fake.push("reconnect");
        await turnsUntil("the first switch's end", () => first.outcome() !== undefined);
        expect(first.outcome()).toBe("followed");
        expect(broker.state.minted.map((one) => one.session)).toEqual([
          "ses_from",
          "ses_to",
          ...(later.length === 0 ? ["ses_to"] : later),
        ]);
      });
  }
});
