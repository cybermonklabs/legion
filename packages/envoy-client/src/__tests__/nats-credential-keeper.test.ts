import { afterEach, beforeEach, describe, expect, jest, test } from "bun:test";
import { DEVICE_LOGIN_FILE_NAMED } from "@legion/cipher-client/device-login-file";
import { newDpopKey } from "@legion/cipher-client/dpop";
import { projectedToken } from "@legion/cipher-client/projected-token";
import { BrokerTokenClient } from "@legion/cipher-client/token-client";
import {
  DEVICE_LOGIN_COMMAND,
  DeviceLoginEndedError,
  DeviceLoginReplacedError,
  TradeRetryingError,
} from "@legion/cipher-client/token-errors";
import { turn, turnsUntil } from "@legion/test-fixtures/fake-clock";
import { ProtocolHandler } from "@nats-io/nats-core/internal";
import { brokerNatsCredential, keepNatsCredential } from "../nats-credential";
import { natsBrokerStandIns } from "./broker-stand-ins";
import {
  askedOf,
  endsBeforeConnect,
  fakeConnection,
  standIn,
  tokenFunctionsOf,
  VIOLATION,
} from "./nats-keeper-stand-ins";

const { podEnvironment, stubBroker } = natsBrokerStandIns("nats-credential-keeper");

describe("keepNatsCredential", () => {
  beforeEach(() => {
    jest.useFakeTimers();
  });
  afterEach(() => {
    jest.useRealTimers();
  });

  test("keepNatsCredential renews and reconnects before expiry", async () => {
    const broker = stubBroker(2);
    const { credential, asked } = askedOf(
      brokerNatsCredential(podEnvironment(broker.url), "ses_a")
    );
    await credential.ready();
    const first = credential.authenticator("nonce-1") as { auth_token: string };
    const lapses = credential.expiresAt().getTime();
    const fake = fakeConnection(() => credential.authenticator("nonce-again"));
    const warnings: string[] = [];
    const stop = keepNatsCredential(fake.connection, credential, (text) => warnings.push(text));
    try {
      jest.advanceTimersByTime(999);
      expect(asked).toEqual([]);
      jest.advanceTimersByTime(1);
      expect(asked).toEqual([lapses - 1_000]);
      await turnsUntil("reconnected with the renewed token", () => fake.reconnects.length > 0);
      const next = credential.authenticator("nonce-3") as { auth_token: string };
      expect(next.auth_token).not.toBe(first.auth_token);
      expect(broker.state.minted.length).toBe(2);
      expect(warnings).toEqual([]);
    } finally {
      stop();
    }
    expect(fake.readerStopped()).toBe(true);
    jest.advanceTimersByTime(60_000);
    await turn();
    expect(asked.length).toBe(1);
    expect(fake.reconnects.length).toBe(1);
  });

  test("a token that lives one second is renewed before it lapses", async () => {
    const broker = stubBroker(1);
    const { credential, asked } = askedOf(
      brokerNatsCredential(podEnvironment(broker.url), "ses_a")
    );
    await credential.ready();
    credential.authenticator("nonce-1");
    const lapses = credential.expiresAt().getTime();
    const fake = fakeConnection(() => credential.authenticator("nonce-again"));
    const stop = keepNatsCredential(fake.connection, credential, () => {});
    try {
      jest.advanceTimersByTime(499);
      expect(asked).toEqual([]);
      jest.advanceTimersByTime(1);
      expect(asked).toEqual([lapses - 500]);
    } finally {
      stop();
    }
  });

  test("a keeper stopped while its flush is unanswered forces no reconnect", async () => {
    const broker = stubBroker(2);
    const credential = brokerNatsCredential(podEnvironment(broker.url), "ses_a");
    await credential.ready();
    credential.authenticator("nonce-1");
    const fake = fakeConnection(() => credential.authenticator("nonce-again"));
    const answer = Promise.withResolvers<void>();
    let flushing = false;
    fake.connection.flush = () => {
      flushing = true;
      return answer.promise;
    };
    const stop = keepNatsCredential(fake.connection, credential, () => {});
    jest.advanceTimersByTime(1_000);
    await turnsUntil("the renewal's flush asked for", () => flushing);
    stop();
    answer.resolve();
    await turn();
    expect(credential.needsReconnect()).toBe(true);
    expect(fake.reconnects).toEqual([]);
  });

  test("a renewal leaves the reconnect to a switch that lands a newer token during its flush", async () => {
    const broker = stubBroker(2);
    let session = "ses_a";
    const credential = brokerNatsCredential(podEnvironment(broker.url), () => session);
    await credential.ready();
    credential.authenticator("nonce-1");
    const fake = fakeConnection(() => credential.authenticator("nonce-again"));
    let flushing = false;
    fake.connection.flush = () => {
      flushing = true;
      return new Promise<void>(() => {});
    };
    const stop = keepNatsCredential(fake.connection, credential, () => {});
    jest.advanceTimersByTime(1_000);
    await turnsUntil("the renewal's flush asked for", () => flushing);
    session = "ses_b";
    await credential.renew(AbortSignal.timeout(1_000), true);
    jest.advanceTimersByTime(5_000);
    await turn();
    stop();
    expect(credential.needsReconnect()).toBe(true);
    expect(fake.reconnects).toEqual([]);
  });

  test("a renewal that lands no new token is warned about, never naming the token", async () => {
    const broker = stubBroker(2);
    const credential = brokerNatsCredential(podEnvironment(broker.url), "ses_a");
    await credential.ready();
    credential.authenticator("nonce-1");
    broker.state.down = true;
    const fake = fakeConnection(() => credential.authenticator("nonce-again"));
    const warnings: string[] = [];
    const stop = keepNatsCredential(fake.connection, credential, (text) => warnings.push(text));
    try {
      jest.advanceTimersByTime(1_000);
      await turnsUntil("warned of the renewal", () => warnings.length > 0);
      expect(warnings.join("\n")).toContain("landed no new token");
      for (const one of broker.state.minted) expect(warnings.join("\n")).not.toContain(one.value);
      expect(fake.reconnects).toEqual([]);
    } finally {
      stop();
    }
  });

  test("a closed connection ends the keeper, its status reader too", async () => {
    const broker = stubBroker(2);
    const { credential, asked } = askedOf(
      brokerNatsCredential(podEnvironment(broker.url), "ses_a")
    );
    await credential.ready();
    credential.authenticator("nonce-1");
    const fake = fakeConnection(() => credential.authenticator("nonce-again"));
    keepNatsCredential(fake.connection, credential, () => {});
    fake.close();
    await turnsUntil("the keeper's status reader stopped", () => fake.readerStopped());
    jest.advanceTimersByTime(60_000);
    await turn();
    expect(asked).toEqual([]);
    expect(fake.reconnects).toEqual([]);
    expect(broker.state.minted.length).toBe(1);
  });

  test("a connection marked closed before closed() ends trades nothing at the renewal due", async () => {
    const broker = stubBroker(2);
    const { credential, asked } = askedOf(
      brokerNatsCredential(podEnvironment(broker.url), "ses_a")
    );
    await credential.ready();
    credential.authenticator("nonce-1");
    const fake = fakeConnection(() => credential.authenticator("nonce-again"));
    const stop = keepNatsCredential(fake.connection, credential, () => {});
    try {
      fake.closeQuietly();
      jest.advanceTimersByTime(60_000);
      await turn();
      expect(asked).toEqual([]);
      expect(broker.state.trades).toBe(1);
      expect(fake.reconnects).toEqual([]);
    } finally {
      stop();
    }
  });

  function failingRenewal(outcomes?: readonly (Error | number)[]) {
    let lapses = Date.now() + 2_000;
    const failed = Promise.withResolvers<void>();
    let renewals = 0;
    const credential = standIn({
      ready: async () => {},
      renew: async () => {
        renewals += 1;
        if (outcomes === undefined) return await failed.promise;
        const outcome = outcomes[Math.min(renewals, outcomes.length) - 1];
        if (outcome instanceof Error) throw outcome;
        if (outcome !== undefined) lapses = Date.now() + outcome;
      },
      authenticator: () => undefined,
      expiresAt: () => new Date(lapses),
      needsReconnect: () => false,
      drop: () => {},
      tokenGeneration: () => 0,
      tokenSession: () => "ses_stand_in",
    });
    const warnings: string[] = [];
    const stop = keepNatsCredential(fakeConnection(() => {}).connection, credential, (text) =>
      warnings.push(text)
    );
    return { failed, renewals: () => renewals, warnings, stop };
  }

  test("a renewal in flight when the keeper is stopped warns nothing when it fails, and arms no retry", async () => {
    const keeper = failingRenewal();
    jest.advanceTimersByTime(2_000);
    expect(keeper.renewals()).toBe(1);
    keeper.stop();
    keeper.failed.reject(new Error("the broker is unreachable"));
    await turn();
    jest.advanceTimersByTime(60_000);
    await turn();
    expect(keeper.warnings).toEqual([]);
    expect(keeper.renewals()).toBe(1);
  });

  test("control: a renewal that fails while the keeper runs is warned of and renewed again at the retry", async () => {
    const keeper = failingRenewal();
    try {
      jest.advanceTimersByTime(2_000);
      expect(keeper.renewals()).toBe(1);
      keeper.failed.reject(new Error("the broker is unreachable"));
      await turn();
      jest.advanceTimersByTime(60_000);
      await turn();
      expect(keeper.warnings).toEqual([
        expect.stringContaining("the NATS connection's broker token could not be renewed ("),
      ]);
      expect(keeper.warnings[0]).toEndWith(
        "; it is tried again, and the connection reconnects once a token is live"
      );
      expect(keeper.renewals()).toBe(2);
    } finally {
      keeper.stop();
    }
  });

  test("while the token in hand is live, the retries after renewals that land no new token halve toward its expiry, so a token landed late is taken before it lapses", async () => {
    const start = Date.now();
    const lapses = start + 900_000;
    let expiresAt = lapses;
    const renewals: number[] = [];
    const credential = standIn({
      ready: async () => {},
      renew: async () => {
        renewals.push(Date.now() - start);
        if (Date.now() >= lapses - 7_000) expiresAt = Date.now() + 900_000;
      },
      authenticator: () => undefined,
      expiresAt: () => new Date(expiresAt),
      needsReconnect: () => false,
      drop: () => {},
      tokenGeneration: () => 0,
      tokenSession: () => "ses_stand_in",
    });
    const stop = keepNatsCredential(fakeConnection(() => {}).connection, credential, () => {});
    try {
      for (let step = 0; step < 200 && expiresAt === lapses && Date.now() < lapses; step++) {
        jest.advanceTimersToNextTimer();
        await turn();
      }
      expect(expiresAt).not.toBe(lapses);
      expect(renewals.slice(0, 6)).toEqual([450_000, 452_000, 456_000, 464_000, 480_000, 512_000]);
      expect(renewals.slice(-4)).toEqual([856_000, 878_000, 889_000, 894_500]);
    } finally {
      stop();
    }
  });

  test("a token the authenticator took meanwhile is a renewal that landed one: no warning, and the next renewal reckoned from it", async () => {
    const start = Date.now();
    let expiresAt = start + 900_000;
    let generation = 0;
    const renewals: number[] = [];
    const credential = standIn({
      ready: async () => {},
      renew: async () => {
        renewals.push(Date.now() - start);
      },
      authenticator: () => undefined,
      expiresAt: () => new Date(expiresAt),
      needsReconnect: () => false,
      drop: () => {},
      tokenGeneration: () => generation,
      tokenSession: () => "ses_stand_in",
    });
    const warnings: string[] = [];
    const stop = keepNatsCredential(fakeConnection(() => {}).connection, credential, (text) =>
      warnings.push(text)
    );
    try {
      jest.advanceTimersByTime(300_000);
      expiresAt = Date.now() + 900_000;
      generation = 1;
      jest.advanceTimersByTime(150_000);
      await turn();
      expect(renewals).toEqual([450_000]);
      expect(warnings).toEqual([]);
      jest.advanceTimersByTime(375_000 - 1);
      await turn();
      expect(renewals).toEqual([450_000]);
      jest.advanceTimersByTime(1);
      await turn();
      expect(renewals).toEqual([450_000, 825_000]);
    } finally {
      stop();
    }
  });

  test("a keeper that attaches after its token landed renews when the token client does", async () => {
    const start = Date.now();
    const renewals: number[] = [];
    const credential = standIn({
      ready: async () => {},
      renew: async () => {
        renewals.push(Date.now() - start);
      },
      authenticator: () => undefined,
      expiresAt: () => new Date(start + 700_000),
      renewsAt: () => new Date(start + 250_000),
      needsReconnect: () => false,
      drop: () => {},
      tokenGeneration: () => 0,
      tokenSession: () => "ses_stand_in",
    });
    const stop = keepNatsCredential(fakeConnection(() => {}).connection, credential, () => {});
    try {
      jest.advanceTimersByTime(250_000 - 1);
      await turn();
      expect(renewals).toEqual([]);
      jest.advanceTimersByTime(1);
      await turn();
      expect(renewals).toEqual([250_000]);
    } finally {
      stop();
    }
  });

  test("two transient failures with different words are warned of once in the half hour", async () => {
    const keeper = failingRenewal([
      new TradeRetryingError("trading again in 2 s (1 failed)"),
      new TradeRetryingError("trading again in 4 s (2 failed)"),
    ]);
    try {
      jest.advanceTimersByTime(2_000);
      await turn();
      jest.advanceTimersByTime(60_000);
      await turn();
      expect(keeper.renewals()).toBe(2);
      expect(keeper.warnings).toHaveLength(1);
      expect(keeper.warnings[0]).toContain("trading again in 2 s (1 failed)");
    } finally {
      keeper.stop();
    }
  });

  test("a renewal refused for good warns once that no renewal cures it, and keeps its schedule", async () => {
    const keeper = failingRenewal();
    try {
      jest.advanceTimersByTime(2_000);
      expect(keeper.renewals()).toBe(1);
      keeper.failed.reject(
        new DeviceLoginReplacedError(DEVICE_LOGIN_FILE_NAMED, DEVICE_LOGIN_COMMAND)
      );
      await turn();
      for (let minute = 0; minute < 3; minute += 1) {
        jest.advanceTimersByTime(60_000);
        await turn();
      }
      expect(keeper.warnings).toHaveLength(1);
      expect(keeper.warnings[0]).toContain("start a new session to trade the new one");
      expect(keeper.warnings[0]).toEndWith(
        "; no renewal cures it, so once the token in hand lapses the NATS server refuses each redial of the connection while the refusal lasts"
      );
      expect(keeper.warnings[0]).not.toContain("reconnects once a token is live");
      expect(keeper.renewals()).toBe(4);
    } finally {
      keeper.stop();
    }
  });

  test("a renewal refused for good right after a transient failure is warned of at once", async () => {
    const keeper = failingRenewal([
      new Error("the broker is unreachable"),
      new DeviceLoginReplacedError(DEVICE_LOGIN_FILE_NAMED, DEVICE_LOGIN_COMMAND),
    ]);
    try {
      jest.advanceTimersByTime(2_000);
      await turn();
      jest.advanceTimersByTime(60_000);
      await turn();
      expect(keeper.renewals()).toBe(2);
      expect(keeper.warnings).toHaveLength(2);
      expect(keeper.warnings[0]).toEndWith("the connection reconnects once a token is live");
      expect(keeper.warnings[1]).toEndWith("each redial of the connection while the refusal lasts");
    } finally {
      keeper.stop();
    }
  });

  test("a refusal for good whose words differ from the last one warned is warned of at once", async () => {
    const keeper = failingRenewal([
      new DeviceLoginEndedError(
        `this machine's device login (${DEVICE_LOGIN_FILE_NAMED})`,
        DEVICE_LOGIN_COMMAND
      ),
      new DeviceLoginReplacedError(DEVICE_LOGIN_FILE_NAMED, DEVICE_LOGIN_COMMAND),
    ]);
    try {
      jest.advanceTimersByTime(2_000);
      await turn();
      for (let minute = 0; minute < 2; minute += 1) {
        jest.advanceTimersByTime(60_000);
        await turn();
      }
      expect(keeper.renewals()).toBe(3);
      expect(keeper.warnings).toHaveLength(2);
      expect(keeper.warnings[0]).toContain(
        `it was revoked or ran out; run: ${DEVICE_LOGIN_COMMAND}`
      );
      expect(keeper.warnings[1]).toContain("start a new session to trade the new one");
    } finally {
      keeper.stop();
    }
  });

  test("the same refusal for good after a renewal that landed is warned of again", async () => {
    const replaced = new DeviceLoginReplacedError(DEVICE_LOGIN_FILE_NAMED, DEVICE_LOGIN_COMMAND);
    const keeper = failingRenewal([replaced, 4_000, replaced]);
    try {
      jest.advanceTimersByTime(2_000);
      await turn();
      for (let minute = 0; minute < 3; minute += 1) {
        jest.advanceTimersByTime(60_000);
        await turn();
      }
      expect(keeper.renewals()).toBe(4);
      expect(keeper.warnings).toHaveLength(2);
      for (const warning of keeper.warnings) {
        expect(warning).toContain("start a new session to trade the new one");
      }
    } finally {
      keeper.stop();
    }
  });
});

describe("a broker credential on a token client of the host's own", () => {
  test("trades, reads the held token and drops one with that client alone", async () => {
    const broker = stubBroker(600);
    const { AGENT_SECRETS_MACHINE_TOKEN_FILE: identityFile = "" } = podEnvironment(broker.url);
    const client = new BrokerTokenClient({
      brokerUrl: broker.url,
      key: await newDpopKey(),
      subject: projectedToken(identityFile, "identityFile"),
      session: "ses_own",
    });
    const tokens = tokenFunctionsOf(client, "ses_own");
    const dropped: string[] = [];
    const credential = brokerNatsCredential({}, "ses_own", undefined, undefined, {
      ...tokens,
      drop: (traded) => {
        dropped.push(traded.token.accessToken);
        tokens.drop(traded);
      },
    });
    try {
      const first = await client.token();
      expect(credential.authenticator("nonce-1")).toMatchObject({ auth_token: first.accessToken });
      expect(credential.renewsAt?.()).toEqual(new Date(client.renewalOf(first) ?? 0));
      credential.refused(ProtocolHandler.toError(VIOLATION));
      credential.refused(ProtocolHandler.toError(VIOLATION));
      expect(dropped).toEqual([first.accessToken]);
      expect(client.inHand()?.accessToken, "the drop kept the live token").toBe(first.accessToken);
      expect(client.renewalOf(client.inHand() ?? first), "the drop made the kept token due").toBe(
        0
      );
      await credential.ready();
      expect(broker.state.minted.map((one) => one.session)).toEqual(["ses_own", "ses_own"]);
      expect(credential.authenticator("nonce-2")).toMatchObject({
        auth_token: broker.state.minted[1]?.value,
      });
    } finally {
      client.close();
    }
  });
  test("a path-selected redial trades after admission without discarding an unpresented renewal", async () => {
    const broker = stubBroker(600);
    const { AGENT_SECRETS_MACHINE_TOKEN_FILE: identityFile = "" } = podEnvironment(broker.url);
    const client = new BrokerTokenClient({
      brokerUrl: broker.url,
      key: await newDpopKey(),
      subject: projectedToken(identityFile, "identityFile"),
      session: "ses_path",
    });
    const functions = tokenFunctionsOf(client, "ses_path");
    const stood: string[] = [];
    const credential = brokerNatsCredential({}, "ses_path", undefined, undefined, {
      ...functions,
      tradeBeforeRedial: true,
      stood: (traded) => stood.push(traded.token.accessToken),
    });
    try {
      await credential.ready();
      const first = client.inHand();
      expect(first).toBeDefined();
      expect(credential.authenticator("first")).toMatchObject({ auth_token: first?.accessToken });
      credential.admitted();
      expect(endsBeforeConnect(() => credential.authenticator("redial"))).toBe(true);
      expect(client.inHand()).toBeUndefined();
      await turnsUntil("the redial's new token", () => broker.state.minted.length === 2);
      await credential.ready();
      const second = client.inHand();
      expect(second?.accessToken).not.toBe(first?.accessToken);
      expect(credential.authenticator("redial-ready")).toMatchObject({
        auth_token: second?.accessToken,
      });
      credential.admitted();
      client.drop();
      await credential.renew();
      const renewed = client.inHand();
      expect(renewed?.accessToken).not.toBe(second?.accessToken);
      credential.admitted();
      expect(stood).toEqual([
        first?.accessToken ?? "",
        second?.accessToken ?? "",
        second?.accessToken ?? "",
      ]);
      expect(credential.authenticator("planned-reconnect")).toMatchObject({
        auth_token: renewed?.accessToken,
      });
      expect(client.inHand()).toBe(renewed);
      expect(broker.state.minted).toHaveLength(3);
    } finally {
      client.close();
    }
  });

  test("a default redial keeps its living admitted token while the broker is away", async () => {
    const broker = stubBroker(600);
    const credential = brokerNatsCredential(podEnvironment(broker.url), "ses_default");
    await credential.ready();
    const first = credential.authenticator("first");
    if (first === undefined || !("auth_token" in first)) throw new Error("no first token");
    credential.admitted();
    broker.state.down = true;
    expect(credential.authenticator("redial")).toMatchObject({
      auth_token: first.auth_token,
    });
    expect(broker.state.trades).toBe(1);
  });

  test("a path-selected token presented but not admitted survives the next dial", async () => {
    const broker = stubBroker(600);
    const { AGENT_SECRETS_MACHINE_TOKEN_FILE: identityFile = "" } = podEnvironment(broker.url);
    const client = new BrokerTokenClient({
      brokerUrl: broker.url,
      key: await newDpopKey(),
      subject: projectedToken(identityFile, "identityFile"),
      session: "ses_unadmitted",
    });
    const credential = brokerNatsCredential({}, "ses_unadmitted", undefined, undefined, {
      ...tokenFunctionsOf(client, "ses_unadmitted"),
      tradeBeforeRedial: true,
    });
    try {
      await credential.ready();
      const first = client.inHand()?.accessToken;
      expect(first).toBeDefined();
      expect(credential.authenticator("first")).toMatchObject({ auth_token: first });
      expect(credential.authenticator("second")).toMatchObject({ auth_token: first });
      expect(broker.state.minted).toHaveLength(1);
    } finally {
      client.close();
    }
  });
});
