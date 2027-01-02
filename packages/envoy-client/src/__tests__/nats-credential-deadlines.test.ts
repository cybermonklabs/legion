import { afterEach, describe, expect, jest, mock, setSystemTime, spyOn, test } from "bun:test";
import { RETRY_FIRST_WAIT_MS } from "@legion/cipher-client/token-client";
import { turn, turnsUntil } from "@legion/test-fixtures/fake-clock";
import { until } from "@legion/test-fixtures/wait";
import { brokerTokenFor } from "../broker-credential";
import {
  type BrokerNatsCredential,
  brokerNatsCredential,
  followNatsCredential,
  TRADE_DEADLINE_MS,
} from "../nats-credential";
import { natsBrokerStandIns } from "./broker-stand-ins";

const { podEnvironment, servers, stubBroker } = natsBrokerStandIns("nats-credential-deadlines");

afterEach(() => {
  mock.restore();
  jest.useRealTimers();
});

describe("ready", () => {
  function readying(
    credential: BrokerNatsCredential,
    options?: Parameters<BrokerNatsCredential["ready"]>[0]
  ): () => string | undefined {
    let outcome: string | undefined;
    void credential.ready(options).then(
      () => {
        outcome = "ready";
      },
      (error: unknown) => {
        outcome = error instanceof Error ? error.message : String(error);
      }
    );
    return () => outcome;
  }

  async function atDeadline(
    outcome: () => string | undefined,
    deadlineMs: number
  ): Promise<string | undefined> {
    jest.advanceTimersByTime(deadlineMs - 1);
    await turn();
    expect(outcome()).toBeUndefined();
    jest.advanceTimersByTime(1);
    await turnsUntil(
      `ready's failure at its ${deadlineMs} ms deadline`,
      () => outcome() !== undefined
    );
    return outcome();
  }

  function silentBroker(): { readonly url: string; asked(): boolean } {
    let asked = false;
    const server = Bun.serve({
      port: 0,
      hostname: "127.0.0.1",
      fetch: async (request) => {
        await request.arrayBuffer();
        asked = true;
        return await new Promise<Response>(() => undefined);
      },
    });
    servers.push(server);
    return { url: `http://127.0.0.1:${server.port}`, asked: () => asked };
  }

  function unansweredAt(outcome: string | undefined, seconds: number): void {
    expect(outcome).toStartWith(
      `NATS_AUTH is broker, but no token for the session came within ${seconds} s: the trade of `
    );
    expect(outcome).toEndWith(
      ` has had no answer yet: this machine has received no response headers since its runtime began reading the body of its request to the secrets broker ${seconds.toFixed(1)} s ago, and the trade goes on in the background`
    );
  }

  test("a trade whose request never leaves this machine fails it at the deadline, saying so", async () => {
    let accepted = false;
    const listener = Bun.listen({
      hostname: "127.0.0.1",
      port: 0,
      socket: {
        open() {
          accepted = true;
        },
        data() {},
      },
    });
    try {
      const credential = brokerNatsCredential(
        podEnvironment(`https://127.0.0.1:${listener.port}`),
        "ses_unsent",
        "NATS_AUTH",
        300
      );
      jest.useFakeTimers();
      const outcome = readying(credential);
      await turnsUntil("the broker's connection accepted", () => accepted);
      const said = await atDeadline(outcome, 300);
      expect(said).toStartWith(
        "NATS_AUTH is broker, but no token for the session came within 0.3 s: the trade of "
      );
      expect(said).toEndWith(
        " has not got its request's body out yet: this machine is still signing its request to the secrets broker, resolving the broker's name, connecting or writing the request's headers, and the trade goes on in the background"
      );
    } finally {
      listener.stop(true);
    }
  });

  // If this test fails because it is brittle, delete it.
  test("a broker that never answers the trade fails it, named, at the deadline", async () => {
    const broker = silentBroker();
    const credential = brokerNatsCredential(
      podEnvironment(broker.url),
      "ses_hung",
      "NATS_AUTH",
      300
    );
    jest.useFakeTimers();
    const outcome = readying(credential);
    await turnsUntil("the broker taking the trade", broker.asked);
    unansweredAt(await atDeadline(outcome, 300), 0.3);
  });

  test("a startup's bound shorter than the trade deadline ends its wait first, naming where the trade stands", async () => {
    const broker = silentBroker();
    const credential = brokerNatsCredential(
      podEnvironment(broker.url),
      "ses_short_pass",
      "NATS_AUTH",
      10_000
    );
    jest.useFakeTimers();
    const outcome = readying(credential, { waitForReady: true, boundMs: 400 });
    await turnsUntil("the broker taking the trade", broker.asked);
    unansweredAt(await atDeadline(outcome, 400), 0.4);
  });

  // If this test fails because it is brittle, delete it.
  test("a pod session the broker holds no registration for fails it at the deadline, naming the session", async () => {
    const broker = stubBroker(600);
    broker.state.unregistered = true;
    const credential = brokerNatsCredential(
      podEnvironment(broker.url),
      "ses_pending",
      "NATS_AUTH",
      300
    );
    jest.useFakeTimers();
    let refused = false;
    const warn = spyOn(console, "warn").mockImplementation((line: unknown) => {
      if (String(line).includes("session ses_pending yet")) refused = true;
    });
    try {
      const outcome = readying(credential);
      await turnsUntil("the broker refusing the trade", () => refused);
      expect(await atDeadline(outcome, 300)).toBe(
        "NATS_AUTH is broker, and the session's token waits on its registration: the secrets broker has no registration for this pod's session ses_pending yet, and the trade is being retried in the background until it lands (pod_session_not_registered: No registration says this pod may write under the session name 'ses_pending'. A pod writes under a session name its deployment registered for it.)"
      );
    } finally {
      warn.mockRestore();
    }
  });
});

describe("renew", () => {
  test("a switch while a renewal is in flight takes the new session's token", async () => {
    const broker = stubBroker(2);
    let session = "ses_before";
    const credential = brokerNatsCredential(podEnvironment(broker.url), () => session);
    await credential.ready();
    credential.authenticator("nonce-1");
    const keeperRenewal = credential.renew().then(
      () => "renewed",
      (error: unknown) => (error instanceof Error ? error.message : String(error))
    );
    session = "ses_after";
    await credential.renew();
    expect(await keeperRenewal).toBe(
      "the host moved from the session ses_before to ses_after while ses_before's token was traded"
    );
    expect(credential.needsReconnect()).toBe(true);
    const auth = credential.authenticator("nonce-2") as { auth_token: string };
    const presented = broker.state.minted.find((one) => one.value === auth.auth_token);
    expect(presented?.session).toBe("ses_after");
  });

  test("CONNECTs with no live token while the registration is missing keep the broker's back-off", async () => {
    jest.useFakeTimers();
    let refused = false;
    const warn = spyOn(console, "warn").mockImplementation((line: unknown) => {
      if (String(line).includes("session ses_unregistered yet")) refused = true;
    });
    try {
      const broker = stubBroker(600);
      broker.state.unregistered = true;
      const credential = brokerNatsCredential(podEnvironment(broker.url), "ses_unregistered");
      expect(credential.authenticator("nonce")).toBeUndefined();
      await turnsUntil("the first trade refused", () => refused);
      for (let connect = 2; connect <= 18; connect++) {
        jest.advanceTimersByTime(50);
        expect(credential.authenticator("nonce")).toBeUndefined();
        await fetch(`${broker.url}/v1/oauth/introspect`, {
          method: "POST",
          body: new URLSearchParams({ token: "none" }),
        });
      }
      expect(broker.state.trades).toBe(1);
    } finally {
      warn.mockRestore();
    }
  });

  test("a CONNECT with no live token presents nothing, trades, and presents the token next", async () => {
    const broker = stubBroker(600);
    const credential = brokerNatsCredential(podEnvironment(broker.url), "ses_self");
    expect(credential.authenticator("nonce-1")).toBeUndefined();
    await until("the authenticator's own trade landed", () => broker.state.minted.length > 0);
    const auth = await until(
      "the authenticator presenting the traded token",
      () => credential.authenticator("nonce-2") as { auth_token?: string } | undefined
    );
    expect(auth?.auth_token).toBe(broker.state.minted[0]?.value ?? "no token minted");
    expect(broker.state.minted.map((one) => one.session)).toEqual(["ses_self"]);
  });

  test("a CONNECT after the token in hand lapsed presents the token the token client renewed meanwhile", async () => {
    const broker = stubBroker(600);
    const env = podEnvironment(broker.url);
    jest.useFakeTimers();
    spyOn(Math, "random").mockImplementation(() => 1);
    const credential = brokerNatsCredential(env, "ses_renewed_elsewhere");
    await credential.ready();
    const first = credential.authenticator("nonce-1") as { auth_token?: string } | undefined;
    expect(first?.auth_token).toBe(broker.state.minted[0]?.value ?? "no token minted");
    expect(credential.renewsAt?.()?.getTime()).toBe(Date.now() + 300_000);
    jest.advanceTimersByTime(300_000);
    const renewed = await brokerTokenFor(env, "ses_renewed_elsewhere")();
    expect(renewed.token.accessToken).toBe(broker.state.minted[1]?.value ?? "no second token");
    expect(credential.authenticator("nonce-held")).toMatchObject({ auth_token: first?.auth_token });
    const heldGeneration = credential.tokenGeneration();
    jest.advanceTimersByTime(300_000);
    const next = credential.authenticator("nonce-2") as { auth_token?: string } | undefined;
    expect(next?.auth_token).toBe(renewed.token.accessToken);
    expect(credential.tokenGeneration()).not.toBe(heldGeneration);
    expect(broker.state.minted).toHaveLength(2);
  });
});

describe("followNatsCredential", () => {
  function controlledConnection(credential: BrokerNatsCredential) {
    const pushed: { type: string }[] = [];
    let wake = () => {};
    let stopped = false;
    let waiting = false;
    let reconnects = 0;
    let isClosed = false;
    const ended = Promise.withResolvers<void>();
    const statuses = {
      stop: () => {
        stopped = true;
        wake();
      },
      async *[Symbol.asyncIterator]() {
        while (!stopped) {
          const next = pushed.shift();
          if (next !== undefined) {
            yield next;
            continue;
          }
          waiting = true;
          await new Promise<void>((resolve) => {
            wake = resolve;
          });
          waiting = false;
        }
      },
    };
    return {
      push: (type: string) => {
        pushed.push({ type });
        wake();
      },
      close: () => {
        isClosed = true;
        ended.resolve();
      },
      stoppedReader: () => stopped,
      drained: () => waiting && pushed.length === 0,
      reconnects: () => reconnects,
      connection: {
        reconnect: async () => {
          reconnects += 1;
          credential.authenticator("nonce-again");
        },
        status: () => statuses,
        isClosed: () => isClosed,
        closed: () => ended.promise,
        flush: async () => {},
        stats: () => ({ inBytes: 0, outBytes: 0, inMsgs: 0, outMsgs: 0 }),
      } as unknown as Parameters<typeof followNatsCredential>[0],
    };
  }

  async function switched(): Promise<BrokerNatsCredential> {
    const broker = stubBroker(600);
    let session = "ses_from";
    const credential = brokerNatsCredential(podEnvironment(broker.url), () => session);
    await credential.ready();
    credential.authenticator("nonce-1");
    session = "ses_to";
    return credential;
  }

  test("a connection that closes before it is back rejects at once, and stops its reader", async () => {
    const credential = await switched();
    const rig = controlledConnection(credential);
    const following = followNatsCredential(rig.connection, credential);
    rig.push("disconnect");
    await until("the follow's reader at rest after the disconnect", rig.drained);
    rig.close();
    await expect(following).rejects.toThrow(
      "the NATS connection closed before it came back as the new session"
    );
    expect(rig.stoppedReader()).toBe(true);
  });

  test("a connection that closes while its flush is unanswered rejects at once, and is not reconnected", async () => {
    const credential = await switched();
    const rig = controlledConnection(credential);
    const flushing = Promise.withResolvers<void>();
    const answer = Promise.withResolvers<void>();
    (rig.connection as { flush: () => Promise<void> }).flush = () => {
      flushing.resolve();
      return answer.promise;
    };
    const following = followNatsCredential(rig.connection, credential);
    await flushing.promise;
    rig.close();
    await expect(following).rejects.toThrow(
      "the NATS connection closed before it came back as the new session"
    );
    answer.resolve();
    await turn();
    expect(rig.reconnects()).toBe(0);
  });

  test("a connection that comes back by itself during the flush is not reconnected again", async () => {
    const credential = await switched();
    const rig = controlledConnection(credential);
    const flushing = Promise.withResolvers<void>();
    const answer = Promise.withResolvers<void>();
    (rig.connection as { flush: () => Promise<void> }).flush = () => {
      flushing.resolve();
      return answer.promise;
    };
    const following = followNatsCredential(rig.connection, credential);
    await flushing.promise;
    credential.authenticator("nonce-again");
    rig.push("reconnect");
    await following;
    answer.resolve();
    await turn();
    expect(rig.reconnects()).toBe(0);
  });

  test("a connection that never comes back rejects 8 s after the token lands, and stops its reader", async () => {
    const credential = await switched();
    const rig = controlledConnection(credential);
    jest.useFakeTimers();
    let reconnecting = false;
    (rig.connection as { reconnect: () => Promise<void> }).reconnect = async () => {
      reconnecting = true;
      credential.authenticator("nonce-again");
    };
    let outcome: unknown;
    void followNatsCredential(rig.connection, credential).then(
      () => {
        outcome = "followed";
      },
      (error: unknown) => {
        outcome = error;
      }
    );
    await turnsUntil("asked to reconnect with the new session's token", () => reconnecting);
    jest.advanceTimersByTime(7_999);
    await turn();
    expect(outcome).toBeUndefined();
    expect(rig.stoppedReader()).toBe(false);
    jest.advanceTimersByTime(1);
    await turnsUntil("the follow's end at 8 s", () => outcome !== undefined);
    expect(String(outcome)).toContain(
      "the NATS connection did not come back as the new session within 8 s"
    );
    expect(rig.stoppedReader()).toBe(true);
  });

  test("a switch to a session with no registration yet stops waiting for its token at 20 s, naming why", async () => {
    const broker = stubBroker(600);
    let session = "ses_from";
    const credential = brokerNatsCredential(podEnvironment(broker.url), () => session);
    await credential.ready();
    credential.authenticator("nonce-1");
    broker.state.unregistered = true;
    session = "ses_to";
    const rig = controlledConnection(credential);
    jest.useFakeTimers();
    let refused = false;
    const warn = spyOn(console, "warn").mockImplementation((line: unknown) => {
      if (String(line).includes("session ses_to yet")) refused = true;
    });
    try {
      let ended: string | undefined;
      void followNatsCredential(rig.connection, credential).then(
        () => {
          ended = "followed";
        },
        (error: unknown) => {
          ended = error instanceof Error ? error.message : String(error);
        }
      );
      await turnsUntil("the first trade for ses_to refused", () => refused);
      jest.advanceTimersByTime(TRADE_DEADLINE_MS - 1);
      await turn();
      expect(ended).toBeUndefined();
      jest.advanceTimersByTime(1);
      await turn();
      expect(ended ?? "the follow had not ended").toContain(
        "the secrets broker has no registration for this pod's session ses_to yet"
      );
    } finally {
      warn.mockRestore();
    }
  });

  test("a switch whose first trade answers 503 waits for ready and takes the token the next trade grants", async () => {
    const broker = stubBroker(600);
    let session = "ses_from";
    const credential = brokerNatsCredential(podEnvironment(broker.url), () => session);
    await credential.ready();
    credential.authenticator("nonce-1");
    broker.state.down = true;
    session = "ses_to";
    const rig = controlledConnection(credential);
    jest.useFakeTimers();
    let retrying = false;
    const warn = spyOn(console, "warn").mockImplementation((line: unknown) => {
      if (String(line).includes("trading again in")) retrying = true;
    });
    try {
      const before = broker.state.trades;
      const following = followNatsCredential(rig.connection, credential);
      await turnsUntil("the first trade for the new session answered 503", () => retrying);
      expect(broker.state.trades).toBe(before + 1);
      broker.state.down = false;
      jest.advanceTimersByTime(RETRY_FIRST_WAIT_MS);
      await turnsUntil(
        "the follow asking the connection back with the token the next trade granted",
        () => broker.state.minted.length >= 2 && rig.reconnects() > 0 && rig.drained()
      );
      rig.push("reconnect");
      await following;
      expect(credential.needsReconnect()).toBe(false);
      expect(broker.state.minted.at(-1)?.session).toBe("ses_to");
    } finally {
      warn.mockRestore();
    }
  });

  test("a reconnect returns once its CONNECT presented the new session's token", async () => {
    const credential = await switched();
    const rig = controlledConnection(credential);
    const following = followNatsCredential(rig.connection, credential);
    await until(
      "the follow asking the connection back with the new session's token",
      () => rig.reconnects() > 0 && rig.drained()
    );
    rig.push("reconnect");
    await following;
    expect(credential.needsReconnect()).toBe(false);
    expect(rig.stoppedReader()).toBe(true);
  });

  test("a redial already in flight with the old token is followed by another reconnect", async () => {
    const credential = await switched();
    const rig = controlledConnection(credential);
    const asked: string[] = [];
    let redialling = false;
    (rig.connection as { reconnect: () => Promise<void> }).reconnect = async () => {
      if (asked.push("reconnect") === 1) {
        redialling = true;
        return;
      }
      credential.authenticator("nonce-again");
      rig.push("reconnect");
    };
    jest.useFakeTimers();
    const following = followNatsCredential(rig.connection, credential);
    await turnsUntil("the follow's first reconnect, met by a redial in flight", () => redialling);
    rig.push("reconnect");
    await turn();
    expect(asked).toEqual(["reconnect", "reconnect"]);
    await following;
    expect(credential.needsReconnect()).toBe(false);
    expect(rig.stoppedReader()).toBe(true);
  });

  for (const early of [1_000, 1]) {
    test(`a connection that is back with the old token ${early} ms before the follow ends reconnects once what it published is out`, async () => {
      const credential = await switched();
      const rig = controlledConnection(credential);
      const answer = Promise.withResolvers<void>();
      let asked = 0;
      let flushing = 0;
      Object.assign(rig.connection, {
        reconnect: async () => {
          asked += 1;
        },
        flush: () => {
          flushing += 1;
          return flushing === 1 ? Promise.resolve() : answer.promise;
        },
      });
      jest.useFakeTimers();
      const outcome = followNatsCredential(rig.connection, credential).catch(String);
      await turnsUntil("the follow's first reconnect", () => asked === 1);
      jest.advanceTimersByTime(8_000 - early);
      rig.push("reconnect");
      await turnsUntil("the flush of what waits in the connection", () => flushing === 2);
      jest.advanceTimersByTime(early);
      expect(await outcome).toContain("did not come back as the new session within 8 s");
      expect(asked).toBe(1);
      answer.resolve();
      await turnsUntil("the reconnect after the follow's end", () => asked === 2);
    });
  }

  test("a redial that ends with the old token is followed by a reconnect, also where a newer token than the switch landed is in hand by then", async () => {
    const broker = stubBroker(600);
    let session = "ses_from";
    const credential = brokerNatsCredential(podEnvironment(broker.url), () => session);
    await credential.ready();
    credential.authenticator("nonce-1");
    session = "ses_to";
    const rig = controlledConnection(credential);
    let asked = 0;
    Object.assign(rig.connection, {
      reconnect: async () => {
        asked += 1;
        if (asked === 1) return;
        credential.authenticator("nonce-again");
        rig.push("reconnect");
      },
    });
    const following = followNatsCredential(rig.connection, credential);
    await until("the switch's reconnect, met by a redial in flight", () => asked === 1);
    const landed = credential.tokenGeneration();
    session = "ses_third";
    await credential.renew(AbortSignal.timeout(1_000), true);
    expect(credential.tokenGeneration()).toBeGreaterThan(landed);
    rig.push("reconnect");
    await following;
    expect(asked).toBe(2);
    expect(credential.needsReconnect()).toBe(false);
  });

  test("a reconnect waits 5 s for a path that answers nothing, and a later switch starts them again", async () => {
    const broker = stubBroker(600);
    let session = "ses_from";
    const credential = brokerNatsCredential(podEnvironment(broker.url), () => session);
    await credential.ready();
    credential.authenticator("nonce-1");
    const rig = controlledConnection(credential);
    let asked = 0;
    let flushing = 0;
    Object.assign(rig.connection, {
      reconnect: async () => {
        asked += 1;
      },
      flush: () => {
        flushing += 1;
        return new Promise<void>(() => {});
      },
    });
    jest.useFakeTimers();
    for (const next of ["ses_to", "ses_third"]) {
      session = next;
      void followNatsCredential(rig.connection, credential).catch(() => {});
      const before = flushing;
      await turnsUntil(`the flush of the switch to ${next}`, () => flushing > before);
      jest.advanceTimersByTime(4_000);
      await turn();
    }
    expect(asked).toBe(0);
    jest.advanceTimersByTime(999);
    await turn();
    expect(asked).toBe(0);
    jest.advanceTimersByTime(1);
    await turnsUntil("the reconnect of the later switch", () => asked === 1);
  });

  test("a clock that is set forward during the trade takes no time from the reconnect", async () => {
    const credential = await switched();
    const rig = controlledConnection(credential);
    const following = followNatsCredential(rig.connection, {
      ...credential,
      renew: async (...given) => {
        await credential.renew(...given);
        setSystemTime(new Date(Date.now() + 60_000));
      },
    });
    try {
      await until("the follow's reconnect", () => rig.reconnects() === 1);
      rig.push("reconnect");
      await following;
    } finally {
      setSystemTime();
    }
  });
});
