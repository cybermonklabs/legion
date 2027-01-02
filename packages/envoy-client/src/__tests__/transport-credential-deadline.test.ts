import { afterEach, expect, jest, mock, setSystemTime, test } from "bun:test";
import { LISTENER_CALL_TIMEOUT_MS } from "@legion/contracts";
import { turn, turnsUntil } from "@legion/test-fixtures/fake-clock";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { holdDeadlines } from "@legion/test-fixtures/held-deadlines";
import { settled, until } from "@legion/test-fixtures/wait";
import { brokerCredential } from "../broker-credential";
import { LoggableError } from "../errors";
import { createEnvoyClient, EnvoySendUnconfirmedError } from "../transport";
import { brokerStandIns } from "./broker-stand-ins";

const { podEnvironment, servers } = brokerStandIns("transport-credential-deadline");

afterEach(() => {
  jest.useRealTimers();
  mock.restore();
  setSystemTime();
});

const POD_SESSION = "implementer-g1";

function shareOf(deadlineMs: number): number {
  return Math.ceil(deadlineMs - Math.min(1_000, deadlineMs / 2));
}

test("an Envoy call gives its credential the attempt less the request's reserve, and goes without the credential that did not come", async () => {
  const fetched: (string | null)[] = [];
  const given: (AbortSignal | undefined)[] = [];
  const client = createEnvoyClient({
    baseUrl: "http://listener.test",
    retry: false,
    timeoutMs: 200,
    fetch: async (_url, init) => {
      const authorization = new Headers(init?.headers).get("Authorization");
      fetched.push(authorization);
      return authorization === null
        ? Response.json({ error: "this listener wants a credential" }, { status: 401 })
        : Response.json({});
    },
    credential: {
      scheme: "DPoP",
      headers: (_method, _url, _session, signal) => {
        given.push(signal);
        const { promise, reject } = Promise.withResolvers<Readonly<Record<string, string>>>();
        signal?.addEventListener(
          "abort",
          () => reject(new LoggableError(`pending: ${POD_SESSION}`)),
          { once: true }
        );
        return promise;
      },
      stale: () => false,
      secret: () => "",
    },
  });
  const call = client.getRole("implementer");
  await until("the credential handed its signal", () => given.length === 1);
  expect(given[0], "the call handed its credential no deadline").toBeInstanceOf(AbortSignal);
  const waited = given[0] as AbortSignal;
  expect(waited.aborted).toBe(false);
  await expect(call).rejects.toThrow(
    `answered 401, and this machine's Envoy credential could not be minted: pending: ${POD_SESSION}`
  );
  expect(waited.aborted).toBe(true);
  expect(fetched).toEqual([null]);
});

// If this test fails because it is brittle, delete it.
test("a send the auth gate refused for want of the credential that could not be minted is refused, not unconfirmed", async () => {
  const pending = {
    scheme: "DPoP" as const,
    headers: (_method: string, _url: string, _session?: string, signal?: AbortSignal) => {
      const { promise, reject } = Promise.withResolvers<Readonly<Record<string, string>>>();
      signal?.addEventListener(
        "abort",
        () => reject(new LoggableError(`pending: ${POD_SESSION}`)),
        { once: true }
      );
      return promise;
    },
    stale: () => false,
    secret: () => "",
  };
  const answers: Response[] = [];
  const sent: string[] = [];
  const client = createEnvoyClient({
    baseUrl: "http://listener.test",
    timeoutMs: 200,
    fetch: async (_url, init) => {
      sent.push(String(JSON.parse(String(init?.body)).idempotency_key));
      return (
        answers.shift() ??
        Response.json({ error: "this listener wants a credential" }, { status: 401 })
      );
    },
    credential: pending,
  });
  const send = () =>
    client.send({ sourceSessionID: "", targetSessionID: "ses_receiver", message: "hello" });

  const refused = await send().catch((error: unknown) => error);
  expect(refused).not.toBeInstanceOf(EnvoySendUnconfirmedError);
  expect((refused as Error).message).toBe(
    `POST http://listener.test/v1/messages/send answered 401, and this machine's Envoy credential could not be minted: pending: ${POD_SESSION}`
  );
  expect(sent).toHaveLength(2);
  expect(sent[0]).toBe(sent[1] as string);

  sent.length = 0;
  answers.push(Response.json({ error: "restarting" }, { status: 503 }));
  expect(await send().catch((error: unknown) => error)).toBeInstanceOf(EnvoySendUnconfirmedError);
});

test.each([
  ["refuses connections", (): string => "http://127.0.0.1:1"],
  [
    "answers 503",
    (): string => {
      const away = Bun.serve({
        port: 0,
        hostname: "127.0.0.1",
        fetch: () => new Response("the broker is away", { status: 503 }),
      });
      servers.push(away);
      return `http://127.0.0.1:${away.port}`;
    },
  ],
])(
  "a listener that asks for no credential keeps its calls while the broker %s",
  async (_, broker) => {
    holdDeadlines(shareOf(LISTENER_CALL_TIMEOUT_MS));
    const fetched: { readonly url: string; readonly authorization: string | null }[] = [];
    const client = createEnvoyClient({
      baseUrl: "http://listener.test",
      retry: false,
      fetch: async (url, init) => {
        fetched.push({
          url: String(url),
          authorization: new Headers(init?.headers).get("Authorization"),
        });
        return Response.json({
          role: "implementer",
          holder: "ses_holder",
          last_seen: 1,
          state: "live",
        });
      },
      credential: brokerCredential(podEnvironment(broker(), "http://dispatch.test"), POD_SESSION),
    });
    await settled(
      "the call answered with the credential's share held",
      client.getRole("implementer")
    );
    expect(fetched).toHaveLength(1);
    expect(fetched[0]?.authorization).toBeNull();
  }
);

function brokerAt(answer: () => Promise<Response>): string {
  const broker = Bun.serve({ port: 0, hostname: "127.0.0.1", fetch: answer });
  servers.push(broker);
  return `http://127.0.0.1:${broker.port}`;
}

function granted(): Response {
  return Response.json({
    access_token: fixtureSecret("granted"),
    issued_token_type: "urn:ietf:params:oauth:token-type:access_token",
    token_type: "DPoP",
    expires_in: 600,
  });
}

test.each([
  ["is silent", (): string => brokerAt(() => new Promise<Response>(() => {}))],
  [
    "holds no registration for the pod's session yet",
    (): string =>
      brokerAt(async () =>
        Response.json(
          {
            error: "invalid_grant",
            error_description: `pod_session_not_registered: No registration says this pod may write under the session name '${POD_SESSION}'. A pod writes under a session name its deployment registered for it.`,
          },
          { status: 400 }
        )
      ),
  ],
])(
  "a listener that asks for no credential keeps its calls while the broker %s",
  async (_, broker) => {
    const share = holdDeadlines(shareOf(LISTENER_CALL_TIMEOUT_MS));
    const fetched: (string | null)[] = [];
    const client = createEnvoyClient({
      baseUrl: "http://listener.test",
      retry: false,
      fetch: async (_url, init) => {
        if (init?.signal?.aborted) throw init.signal.reason;
        fetched.push(new Headers(init?.headers).get("Authorization"));
        return Response.json({
          role: "implementer",
          holder: "ses_holder",
          last_seen: 1,
          state: "live",
        });
      },
      credential: brokerCredential(podEnvironment(broker(), "http://dispatch.test"), POD_SESSION),
    });
    const call = client.getRole("implementer");
    await until("the credential's share of the attempt armed", () => share.held.length > 0);
    expect(fetched, "the call went before its credential's share ended").toEqual([]);
    share.end();
    await settled("the call once its credential's share ended", call);
    expect(fetched).toEqual([null]);
  }
);

function listener(bare: "401" | "open") {
  const fetched: (string | null)[] = [];
  const fetch = async (_url: string | URL | Request, init?: RequestInit): Promise<Response> => {
    if (init?.signal?.aborted) throw init.signal.reason;
    const authorization = new Headers(init?.headers).get("Authorization");
    fetched.push(authorization);
    return authorization === null && bare === "401"
      ? Response.json({ error: "this listener wants a credential" }, { status: 401 })
      : Response.json({ role: "implementer", holder: "ses_holder", last_seen: 1, state: "live" });
  };
  return { fetched, fetch };
}

function notices() {
  const asked: string[] = [];
  const told: string[] = [];
  const withoutCredential = (why: string) => {
    asked.push(why);
    return () => {
      told.push(why);
    };
  };
  return { asked, told, withoutCredential };
}

test.each([
  ["wants a credential", "401"],
  ["asks for none", "open"],
] as const)(
  "a first trade that outlasts the first attempt's share: the attempt sends nothing, and the retry carries the token to a listener that %s",
  async (_, bare) => {
    const share = holdDeadlines(shareOf(LISTENER_CALL_TIMEOUT_MS));
    const release = Promise.withResolvers<void>();
    let trades = 0;
    const broker = brokerAt(async () => {
      trades += 1;
      await release.promise;
      return granted();
    });
    const { fetched, fetch } = listener(bare);
    const { asked, withoutCredential } = notices();
    const client = createEnvoyClient({
      baseUrl: "http://listener.test",
      fetch,
      withoutCredential,
      credential: brokerCredential(podEnvironment(broker, "http://dispatch.test"), POD_SESSION),
    });
    const call = client.getRole("implementer");
    await until(
      "the first trade under way and its share armed",
      () => trades > 0 && share.held.length > 0
    );
    share.end();
    await until(
      "the second attempt's share armed, or a request sent",
      () => share.held.length > 1 || fetched.length > 0
    );
    expect(fetched, "the first attempt went without the credential").toEqual([]);
    release.resolve();
    await settled("the call answered with the token", call);
    expect(fetched).toHaveLength(1);
    expect(fetched[0]).toStartWith("DPoP ");
    expect(asked).toEqual([]);
    expect(trades).toBe(1);
  }
);

test("a trade that never answers holds back every attempt but the call's last, which goes without the credential and says why", async () => {
  const share = holdDeadlines(shareOf(LISTENER_CALL_TIMEOUT_MS));
  let trades = 0;
  const broker = brokerAt(() => {
    trades += 1;
    return new Promise<Response>(() => {});
  });
  const { fetched, fetch } = listener("open");
  const { asked, told, withoutCredential } = notices();
  const client = createEnvoyClient({
    baseUrl: "http://listener.test",
    fetch,
    withoutCredential,
    credential: brokerCredential(podEnvironment(broker, "http://dispatch.test"), POD_SESSION),
  });
  const call = client.getRole("implementer");
  await until(
    "the first trade under way and its share armed",
    () => trades > 0 && share.held.length > 0
  );
  share.end();
  await until(
    "the last attempt's share armed, or a request sent",
    () => share.held.length > 1 || fetched.length > 0
  );
  expect(fetched, "the first attempt went without the credential").toEqual([]);
  share.end();
  await settled("the call once its last share ended", call);
  expect(fetched).toEqual([null]);
  expect(asked).toHaveLength(1);
  expect(asked[0]).toContain("this machine has received no response headers");
  expect(told).toEqual(asked);
});

function claimListener() {
  const claimed: (string | null)[] = [];
  const fetch = async (_url: string | URL | Request, init?: RequestInit): Promise<Response> => {
    if (init?.signal?.aborted) throw init.signal.reason;
    claimed.push(new Headers(init?.headers).get("Authorization"));
    return Response.json({ session_id: POD_SESSION, machine_id: "host", dir: "/work", topics: [] });
  };
  return { claimed, fetch };
}

test("a conditional role claim whose trade outlasts a round's share sends nothing in that round, and claims with the token in the next", async () => {
  const share = holdDeadlines(shareOf(LISTENER_CALL_TIMEOUT_MS));
  const release = Promise.withResolvers<void>();
  let trades = 0;
  const broker = brokerAt(async () => {
    trades += 1;
    await release.promise;
    return granted();
  });
  const { claimed, fetch } = claimListener();
  const client = createEnvoyClient({
    baseUrl: "http://listener.test",
    fetch,
    credential: brokerCredential(podEnvironment(broker, "http://dispatch.test"), POD_SESSION),
  });
  const claim = client.setRole({
    sessionID: POD_SESSION,
    role: "implementer",
    retryUnansweredConditionally: true,
  });
  await until(
    "the first round's trade under way and its share armed",
    () => trades > 0 && share.held.length > 0
  );
  share.end();
  await until(
    "the next round's share armed, or a claim sent",
    () => share.held.length > 1 || claimed.length > 0
  );
  expect(claimed, "the first round went without the credential").toEqual([]);
  release.resolve();
  const result = await settled("the claim with the token", claim);
  expect(claimed).toHaveLength(1);
  expect(claimed[0]).toStartWith("DPoP ");
  expect(result.claimed).toBe(true);
});

test("a conditional role claim against a broker that never answers holds its rounds while more than 12 s is left, then claims without the credential", async () => {
  jest.useFakeTimers();
  try {
    let trading = false;
    const broker = brokerAt(() => {
      trading = true;
      return new Promise<Response>(() => {});
    });
    const { claimed, fetch } = claimListener();
    const credential = brokerCredential(
      podEnvironment(broker, "http://dispatch.test"),
      POD_SESSION
    );
    const leftAtStart: number[] = [];
    const deadline = performance.now() + 30_000;
    const client = createEnvoyClient({
      baseUrl: "http://listener.test",
      fetch,
      credential: {
        ...credential,
        headers: (...args) => {
          leftAtStart.push(deadline - performance.now());
          return credential.headers(...args);
        },
      },
    });
    const claim = client.setRole({
      sessionID: POD_SESSION,
      role: "implementer",
      retryUnansweredConditionally: true,
    });
    let over = false;
    const markOver = () => {
      over = true;
    };
    void claim.then(markOver, markOver);
    const waitWhilePending = async (what: string, ready: () => boolean, each?: () => void) => {
      await turnsUntil(what, () => over || ready(), { each });
      if (over) {
        await claim;
        throw new Error(`the claim resolved early while waiting for ${what}`);
      }
    };
    await waitWhilePending("the broker to take the trade", () => trading);
    const shareMs = shareOf(LISTENER_CALL_TIMEOUT_MS);
    while ((leftAtStart.at(-1) ?? 0) > 12_000) {
      const round = leftAtStart.length;
      jest.advanceTimersByTime(shareMs);
      await turn();
      expect(claimed, "a round with more than 12 s left sent a claim").toEqual([]);
      await waitWhilePending(
        "the next round to start",
        () => leftAtStart.length > round,
        () => jest.advanceTimersToNextTimer()
      );
    }
    expect(leftAtStart.length - 1, "the claim's rounds were not held back").toBeGreaterThan(1);
    jest.advanceTimersByTime(shareMs - 1);
    await turn();
    expect(claimed, "the last round sent before the trade's share ended").toEqual([]);
    jest.advanceTimersByTime(1);
    await turn();
    expect(claimed).toEqual([null]);
    await turnsUntil("the claim on its last-word round", () => over);
    expect((await claim).claimed).toBe(true);
    expect(claimed).toEqual([null]);
  } finally {
    jest.useRealTimers();
  }
});

test("a conditional role claim whose trade failed sends its first round without the credential, at once", async () => {
  const share = holdDeadlines(shareOf(LISTENER_CALL_TIMEOUT_MS));
  const broker = brokerAt(async () => new Response("the broker is away", { status: 503 }));
  const { claimed, fetch } = claimListener();
  const client = createEnvoyClient({
    baseUrl: "http://listener.test",
    fetch,
    credential: brokerCredential(podEnvironment(broker, "http://dispatch.test"), POD_SESSION),
  });
  const result = await settled(
    "the claim with the credential's share held",
    client.setRole({
      sessionID: POD_SESSION,
      role: "implementer",
      retryUnansweredConditionally: true,
    })
  );
  expect(claimed).toEqual([null]);
  expect(share.held, "a round was held back and the claim made another").toHaveLength(1);
  expect(result.claimed).toBe(true);
});

test("a trade that failed still sends the call's first attempt without the credential, at once", async () => {
  holdDeadlines(shareOf(LISTENER_CALL_TIMEOUT_MS));
  const broker = brokerAt(async () => new Response("the broker is away", { status: 503 }));
  const { fetched, fetch } = listener("open");
  const { asked, withoutCredential } = notices();
  let retries = 0;
  const client = createEnvoyClient({
    baseUrl: "http://listener.test",
    fetch,
    withoutCredential,
    retryDraw: () => {
      retries += 1;
      return 0;
    },
    credential: brokerCredential(podEnvironment(broker, "http://dispatch.test"), POD_SESSION),
  });
  await settled("the call with the credential's share held", client.getRole("implementer"));
  expect(fetched).toEqual([null]);
  expect(retries, "the first attempt sent nothing and the call retried").toBe(0);
  expect(asked).toHaveLength(1);
  expect(asked[0]).toContain("and the trade is being retried in the background");
});

test("a machine with no broker route sends the call's first attempt without a credential, and says why", async () => {
  const why = "AGENT_SECRETS_URL names no secrets broker to trade it at";
  const { fetched, fetch } = listener("open");
  const { asked, told, withoutCredential } = notices();
  let retries = 0;
  const client = createEnvoyClient({
    baseUrl: "http://listener.test",
    fetch,
    noCredential: why,
    withoutCredential,
    retryDraw: () => {
      retries += 1;
      return 0;
    },
  });
  await client.getRole("implementer");
  expect(fetched).toEqual([null]);
  expect(retries, "the first attempt sent nothing and the call retried").toBe(0);
  expect(asked).toEqual([why]);
  expect(told).toEqual(asked);
});

test("inside the renewal window, a broker that hangs leaves the call its live token and the time to send it", async () => {
  let trades = 0;
  const broker = Bun.serve({
    port: 0,
    hostname: "127.0.0.1",
    fetch: async () => {
      trades += 1;
      if (trades > 1) return await new Promise<Response>(() => {});
      return Response.json({
        access_token: fixtureSecret("live"),
        issued_token_type: "urn:ietf:params:oauth:token-type:access_token",
        token_type: "DPoP",
        expires_in: 200,
      });
    },
  });
  servers.push(broker);
  const fetched: (string | null)[] = [];
  const client = createEnvoyClient({
    baseUrl: "http://listener.test",
    retry: false,
    timeoutMs: 1_000,
    fetch: async (_url, init) => {
      if (init?.signal?.aborted) throw init.signal.reason;
      fetched.push(new Headers(init?.headers).get("Authorization"));
      return Response.json({
        role: "implementer",
        holder: "ses_holder",
        last_seen: 1,
        state: "live",
      });
    },
    credential: brokerCredential(
      podEnvironment(`http://127.0.0.1:${broker.port}`, "http://dispatch.test"),
      POD_SESSION
    ),
  });
  await client.getRole("implementer");
  const live = fetched[0];
  expect(live).toStartWith("DPoP ");
  setSystemTime(new Date(Date.now() + 150_000));
  try {
    await client.getRole("implementer");
  } finally {
    setSystemTime();
  }
  expect(trades).toBe(2);
  expect(fetched).toEqual([live, live]);
});

test("an open listener's 403 to a call that went without its credential stands as the listener's answer", async () => {
  const share = holdDeadlines(shareOf(LISTENER_CALL_TIMEOUT_MS));
  let trading = false;
  const broker = brokerAt(() => {
    trading = true;
    return new Promise<Response>(() => {});
  });
  const client = createEnvoyClient({
    baseUrl: "http://listener.test",
    retry: false,
    fetch: async (_url, init) => {
      if (init?.signal?.aborted) throw init.signal.reason;
      return Response.json(
        { error: "this session may not send to that one", reason: "capability" },
        { status: 403 }
      );
    },
    credential: brokerCredential(podEnvironment(broker, "http://dispatch.test"), POD_SESSION),
  });
  const call = client.getRole("implementer").catch((error: unknown) => error);
  await until(
    "the credential's share armed with the trade under way",
    () => trading && share.held.length > 0
  );
  share.end();
  const refused = await settled("the listener's answer after the credential's share ended", call);
  expect(refused).toBeInstanceOf(Error);
  expect((refused as Error).message).toContain("this session may not send to that one");
  expect((refused as Error).message).not.toContain("could not be minted");
});

test("a deregistration given a shutdown's remaining time goes out in it, without a credential still waiting", async () => {
  const share = holdDeadlines(shareOf(750));
  const deleted: (string | null)[] = [];
  const client = createEnvoyClient({
    baseUrl: "http://listener.test",
    fetch: async (_url, init) => {
      if (init?.signal?.aborted) throw init.signal.reason;
      deleted.push(new Headers(init?.headers).get("Authorization"));
      return Response.json({ kept: false });
    },
    credential: brokerCredential(
      podEnvironment(
        brokerAt(() => new Promise<Response>(() => {})),
        "http://dispatch.test"
      ),
      POD_SESSION
    ),
  });
  const unregistering = client.unregisterSession({ sessionID: POD_SESSION, timeoutMs: 750 });
  await until("the credential's share of the 750 ms armed", () => share.held.length > 0);
  expect(deleted, "the DELETE went before the credential's share ended").toEqual([]);
  share.end();
  await settled("the DELETE once the credential's share ended", unregistering);
  expect(deleted).toEqual([null]);
});
