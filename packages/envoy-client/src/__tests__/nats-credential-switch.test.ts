import { afterEach, beforeEach, describe, expect, jest, spyOn, test } from "bun:test";
import { turn, turnsUntil } from "@legion/test-fixtures/fake-clock";
import { brokerNatsCredential, followNatsCredential, keepNatsCredential } from "../nats-credential";
import { natsBrokerStandIns } from "./broker-stand-ins";
import { ending, fakeConnection, readerAtRest } from "./nats-keeper-stand-ins";

const { podEnvironment, stubBroker } = natsBrokerStandIns("nats-credential-switch");

const RENEWAL_MS = 300_000;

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

  test("a switch whose flush is not answered leaves the reconnect to a renewal that lands a good token, which reconnects once", async () => {
    const broker = stubBroker(600);
    let session = "ses_from";
    const credential = brokerNatsCredential(podEnvironment(broker.url), () => session);
    await credential.ready();
    credential.authenticator("nonce-1");
    const fake = fakeConnection(() => {});
    const protocol = { connected: true };
    const unanswered: ((error: Error) => void)[] = [];
    const presented: (string | undefined)[] = [];
    let calls = 0;
    const connection = Object.assign(fake.connection, {
      protocol,
      flush: () => new Promise<void>((_, reject) => unanswered.push(reject)),
      reconnect: async () => {
        calls += 1;
        if (!protocol.connected) return;
        protocol.connected = false;
        for (const reject of unanswered.splice(0)) reject(new Error("disconnected"));
        setTimeout(() => {
          const auth = credential.authenticator("nonce-again") as
            | { auth_token?: string }
            | undefined;
          presented.push(auth?.auth_token);
          setTimeout(() => {
            protocol.connected = true;
            fake.push("reconnect");
          }, 40);
        }, 40);
      },
    });
    const warned: string[] = [];
    const stop = keepNatsCredential(connection, credential, (text) => warned.push(text));
    try {
      credential.admitted();
      jest.advanceTimersByTime(RENEWAL_MS - 3_000);
      session = "ses_to";
      broker.state.seconds = 5;
      const follow = ending(followNatsCredential(connection, credential, 4_000));
      await turnsUntil("the switch at its flush", () => unanswered.length === 1);
      broker.state.seconds = 600;
      jest.advanceTimersByTime(3_000);
      await turnsUntil("the keeper at its flush", () => unanswered.length === 2);
      expect(broker.state.minted.map((one) => one.session)).toEqual([
        "ses_from",
        "ses_to",
        "ses_to",
      ]);
      jest.advanceTimersByTime(1_000);
      await turnsUntil("the switch's end", () => follow.outcome() !== undefined);
      expect(String(follow.outcome())).toContain("did not come back as the new session within 4 s");
      jest.advanceTimersByTime(1_000);
      for (let turns = 0; turns < 20; turns++) await turn();
      expect(calls).toBe(0);
      jest.advanceTimersByTime(3_000);
      await turnsUntil("the keeper's reconnect", () => calls > 0);
      await turn();
      jest.advanceTimersByTime(40);
      await turnsUntil("the CONNECT", () => presented.length === 1);
      jest.advanceTimersByTime(40);
      await turnsUntil("the hub's admission", () => !credential.awaitsAdmission());
      for (let second = 0; second < 20; second++) {
        jest.advanceTimersByTime(1_000);
        await turn();
      }
      expect(presented).toEqual([broker.state.minted[2]?.value]);
      expect(warned).toEqual([]);
    } finally {
      stop();
    }
  });

  async function switchInItsFlush(seconds: number) {
    const broker = stubBroker(600);
    const host = { session: "ses_from" };
    const credential = brokerNatsCredential(podEnvironment(broker.url), () => host.session);
    await credential.ready();
    credential.authenticator("nonce-1");
    credential.admitted();
    const flushes: (() => void)[] = [];
    const fake = fakeConnection(() => credential.authenticator("nonce-again"));
    const connection = {
      ...fake.connection,
      flush: () => new Promise<void>((resolve) => flushes.push(resolve)),
    };
    host.session = "ses_to";
    broker.state.seconds = seconds;
    const first = ending(followNatsCredential(connection, credential));
    await turnsUntil("the switch at its flush", () => flushes.length === 1);
    return { broker, host, credential, fake, connection, flushes, first };
  }

  test("a switch away and one back before the other session's token lands reconnect once, after the last one's own flush", async () => {
    const { broker, host, credential, fake, connection, flushes } = await switchInItsFlush(600);
    jest.advanceTimersByTime(3_000);
    host.session = "ses_third";
    ending(followNatsCredential(connection, credential));
    host.session = "ses_to";
    const last = ending(followNatsCredential(connection, credential));
    await turnsUntil("the last switch at its flush", () => flushes.length === 2);
    const pass = async (ms: number) => {
      jest.advanceTimersByTime(ms);
      for (let turns = 0; turns < 20; turns++) await turn();
    };
    await pass(4_999);
    expect(fake.reconnects.length).toBe(0);
    await pass(1);
    expect(fake.reconnects.length).toBe(1);
    fake.push("reconnect");
    await turnsUntil("the last switch's end", () => last.outcome() !== undefined);
    expect(last.outcome()).toBe("followed");
    expect(broker.state.minted.map((one) => one.session)).toEqual(["ses_from", "ses_to"]);
  });

  for (const [does, later] of [
    ["reconnects after it where a renewal", []],
    ["leaves the reconnect to a second switch that", ["ses_third"]],
    ["leaves the reconnect to a switch away and one back that", ["ses_third", "ses_to"]],
  ] as const) {
    for (const [problem, token] of PROBLEMS)
      test(`a switch in its flush ${does} lands ${token}`, async () => {
        const { broker, host, credential, fake, connection, flushes, first } =
          await switchInItsFlush(4);
        jest.advanceTimersByTime(2_000);
        broker.state.seconds = 600;
        broker.state.pathProblem = problem;
        if (later.length === 0) await credential.renew();
        for (const [place, name] of later.entries()) {
          host.session = name;
          ending(followNatsCredential(connection, credential));
          await turnsUntil("the later switch at its flush", () => flushes.length === place + 2);
        }
        expect(credential.refusedNow()).toBe(true);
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
