import { afterEach, describe, expect, jest, spyOn, test } from "bun:test";
import { turn, turnsUntil } from "@legion/test-fixtures/fake-clock";
import { until } from "@legion/test-fixtures/wait";
import { brokerTokenFor } from "../broker-credential";
import { type BrokerNatsCredential, brokerNatsCredential } from "../nats-credential";
import { natsBrokerStandIns } from "./broker-stand-ins";

const { podEnvironment, servers, stubBroker } = natsBrokerStandIns("nats-credential-deadlines");

afterEach(() => {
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
