import { afterEach, describe, expect, jest, test } from "bun:test";
import { LISTENER_CALL_RETRY_DELAY_MS, LISTENER_CALL_TIMEOUT_MS } from "@legion/contracts";
import { turn } from "@legion/test-fixtures/fake-clock";
import { settled } from "@legion/test-fixtures/wait";
import { delivered } from "../../test/delivered";
import { consumerDelivery } from "../../test/subscribe-answer";
import { createRoleHandBacks } from "../host/removals";
import {
  createEnvoyClient,
  EnvoyApiError,
  type EnvoyClient,
  EnvoyStoppingError,
  EnvoyUnansweredError,
  type SubscribeInput,
  stopHandBack,
} from "../transport";

const SESSION = "ses_stopping";

const ENVELOPE = {
  event_id: "event-stop",
  source: "agent",
  source_session: SESSION,
  source_event_id: "agent.event-stop",
  topic: "notifications.agent.ses_peer",
  dedupe_key: "agent.ses_peer.event-stop",
  issued_at: 1,
  payload_summary: "hello",
  trace_id: "trace-stop",
};

const REGISTRATION: SubscribeInput = {
  sessionID: SESSION,
  directory: "/work",
  topics: ["notifications.dispatch.issue.DSP-1.>"],
  port: 0,
  title: "a stopping session",
  driving: false,
  selfSubscribed: true,
  plugin: { name: "@sjawhar/pi-envoy", version: "11.0.0" },
  transcriptSources: { kind: "none" },
  delivery: { consumer: true, epoch: "epoch-1" },
};

function listener() {
  const fetched: string[] = [];
  const fetch = async (input: string | URL | Request, init?: RequestInit): Promise<Response> => {
    const path = new URL(input.toString()).pathname;
    fetched.push(`${init?.method ?? "GET"} ${path}`);
    if (path === "/v1/interests/subscribe") {
      return Response.json({
        session_id: SESSION,
        machine_id: "host-a",
        dir: "/work",
        topics: REGISTRATION.topics,
        delivery: consumerDelivery(SESSION),
      });
    }
    if (path === "/v1/roles/set" || path === `/v1/interests/${SESSION}`) {
      return Response.json({
        session_id: SESSION,
        machine_id: "host-a",
        dir: "/work",
        topics: ["notifications.role.reviewer"],
      });
    }
    if (path === "/v1/roles/reviewer") {
      return Response.json({ role: "reviewer", holder: SESSION, last_seen: 1 });
    }
    if (path === "/v1/messages/send") return Response.json({ ...ENVELOPE, recipient: "ses_peer" });
    if (path === "/v1/messages/publish") return Response.json(ENVELOPE);
    return new Response("ok");
  };
  return { fetched, fetch };
}

function stoppedClient(): { readonly client: EnvoyClient; readonly fetched: string[] } {
  const { fetched, fetch } = listener();
  return {
    client: createEnvoyClient({ baseUrl: "http://listener", fetch, stopping: () => true }),
    fetched,
  };
}

async function refusal(call: Promise<unknown>): Promise<unknown> {
  return call.then(
    () => {
      throw new Error("the call was sent and answered once the stop had begun");
    },
    (error: unknown) => error
  );
}

describe("the stop gate", () => {
  test("once the stop has begun, a registration, an unsubscribe, a role set, a role get and an interest read each refuse before any fetch, naming the stop", async () => {
    const { client, fetched } = stoppedClient();

    const refused = [
      await refusal(client.subscribe(REGISTRATION)),
      await refusal(client.unsubscribe({ sessionID: SESSION, topics: ["notifications.slack.x"] })),
      await refusal(client.setRole({ sessionID: SESSION, role: "reviewer", soft: true })),
      await refusal(client.getRole("reviewer")),
      await refusal(client.getInterest(SESSION)),
    ];

    expect(fetched).toEqual([]);
    expect(refused.map((error) => (error as EnvoyStoppingError).call)).toEqual([
      "subscribe",
      "unsubscribe",
      "setRole",
      "getRole",
      "getInterest",
    ]);
    for (const error of refused) {
      expect(error).toBeInstanceOf(EnvoyStoppingError);
      expect((error as Error).message).toStartWith(
        "this session is stopping, so it sends the listener nothing:"
      );
    }
    expect((refused[0] as Error).message).toBe(
      "this session is stopping, so it sends the listener nothing: POST http://listener/v1/interests/subscribe was not sent"
    );
  });

  test("once the stop has begun, the stop's DELETE and its hand-back are sent, and so are a send and a publish", async () => {
    const { client, fetched } = stoppedClient();

    await client.unregisterSession({ sessionID: SESSION, clientInstanceID: "0f8c2b1a4d6e7f90" });
    await stopHandBack(client)({
      sessionID: SESSION,
      topics: ["notifications.role.reviewer"],
      clientInstanceID: "0f8c2b1a4d6e7f90",
    });
    const sent = await client.send({
      sourceSessionID: SESSION,
      targetSessionID: "ses_peer",
      message: "hello",
    });
    const published = await client.publish({
      sourceSessionID: SESSION,
      topic: "notifications.agent.ses_peer",
      message: "hello",
    });

    expect(fetched).toEqual([
      `DELETE /v1/sessions/${SESSION}`,
      "POST /v1/interests/unsubscribe",
      "POST /v1/messages/send",
      "POST /v1/messages/publish",
    ]);
    expect(delivered(sent).envelope.event_id).toBe(ENVELOPE.event_id);
    expect(delivered(published).envelope.event_id).toBe(ENVELOPE.event_id);
  });

  test("a registration whose fetch started before the stop is answered, and a retry after the stop is not sent and ends the call with the sent attempt's answer", async () => {
    let stopping = false;
    const fetched: string[] = [];
    const answers: (() => void)[] = [];
    const bothOnTheWire = Promise.withResolvers<void>();
    const { fetch: answer } = listener();
    let registrations = 0;
    const fetch = async (input: string | URL | Request, init?: RequestInit): Promise<Response> => {
      fetched.push(`${init?.method ?? "GET"} ${new URL(input.toString()).pathname}`);
      registrations += 1;
      const failing = registrations > 1;
      const { promise, resolve } = Promise.withResolvers<void>();
      answers.push(resolve);
      if (answers.length === 2) bothOnTheWire.resolve();
      await promise;
      return failing
        ? Response.json({ error: "the listener failed" }, { status: 503 })
        : answer(input, init);
    };
    const client = createEnvoyClient({
      baseUrl: "http://listener",
      fetch,
      stopping: () => stopping,
    });

    const accepted = client.subscribe(REGISTRATION);
    const failed = refusal(client.subscribe({ ...REGISTRATION, sessionID: "ses_stopping_too" }));
    await settled("both registration requests to reach the wire", bothOnTheWire.promise);
    stopping = true;
    for (const go of answers.splice(0)) go();

    expect((await accepted).topics).toEqual([...REGISTRATION.topics]);
    const error = await failed;
    expect(error).not.toBeInstanceOf(EnvoyStoppingError);
    expect(error).toBeInstanceOf(EnvoyApiError);
    expect((error as EnvoyApiError).details.status).toBe(503);
    expect(fetched).toEqual(["POST /v1/interests/subscribe", "POST /v1/interests/subscribe"]);
  });

  // If this test fails because it is brittle, delete it.
  test("a call whose first attempt got a 5xx or no answer, and whose retry the gate refuses, rejects with that attempt's own error; one whose first attempt the gate refuses rejects with EnvoyStoppingError", async () => {
    let stopping = false;
    const fetched: string[] = [];
    const answering = (answer: () => Response) =>
      createEnvoyClient({
        baseUrl: "http://listener",
        fetch: async (input: string | URL | Request, init?: RequestInit): Promise<Response> => {
          fetched.push(`${init?.method ?? "GET"} ${new URL(input.toString()).pathname}`);
          stopping = true;
          return answer();
        },
        stopping: () => stopping,
      });

    const busy = answering(() => Response.json({ error: "the listener failed" }, { status: 503 }));
    const afterBusy = await refusal(busy.setRole({ sessionID: SESSION, role: "reviewer" }));
    expect(afterBusy).toBeInstanceOf(EnvoyApiError);
    expect((afterBusy as EnvoyApiError).details.status).toBe(503);
    expect(fetched).toEqual(["POST /v1/roles/set"]);

    stopping = false;
    fetched.splice(0);
    const silent = answering(() => {
      throw new Error("the connection reset before an answer");
    });
    const afterSilence = await refusal(silent.getRole("reviewer"));
    expect(afterSilence).not.toBeInstanceOf(EnvoyStoppingError);
    expect((afterSilence as Error).message).toStartWith(
      "GET http://listener/v1/roles/reviewer got no answer"
    );
    expect(fetched).toEqual(["GET /v1/roles/reviewer"]);

    fetched.splice(0);
    const first = await refusal(busy.setRole({ sessionID: SESSION, role: "reviewer" }));
    expect(first).toBeInstanceOf(EnvoyStoppingError);
    expect(fetched).toEqual([]);
  });

  test("control: with no stop reading, every call is sent", async () => {
    const { fetched, fetch } = listener();
    const client = createEnvoyClient({ baseUrl: "http://listener", fetch });

    await client.subscribe(REGISTRATION);
    await client.unsubscribe({ sessionID: SESSION, topics: ["notifications.slack.x"] });
    await client.setRole({ sessionID: SESSION, role: "reviewer", soft: true });
    await client.getRole("reviewer");
    await client.getInterest(SESSION);

    expect(fetched).toEqual([
      "POST /v1/interests/subscribe",
      "POST /v1/interests/unsubscribe",
      "POST /v1/roles/set",
      "GET /v1/roles/reviewer",
      `GET /v1/interests/${SESSION}`,
    ]);
  });
});

describe("a stop while the session's first call gets no answer and a second one waits behind it", () => {
  afterEach(() => {
    jest.useRealTimers();
  });

  const silentHead = () => {
    jest.useFakeTimers();
    let isStopping = false;
    const { fetched, fetch: answer } = listener();
    const client = createEnvoyClient({
      baseUrl: "http://listener",
      stopping: () => isStopping,
      retryDraw: () => 1,
      fetch: (input, init) => {
        const answered = answer(input, init);
        if (fetched.length > 1) return answered;
        const silent = Promise.withResolvers<Response>();
        init?.signal?.addEventListener("abort", () => silent.reject(init.signal?.reason), {
          once: true,
        });
        return silent.promise;
      },
    });
    const endOf = (call: Promise<unknown>): Promise<unknown> =>
      call.then(
        () => "answered",
        (error: unknown) => error
      );
    return {
      client,
      fetched,
      head: endOf(client.subscribe(REGISTRATION)),
      waiting: endOf(client.unsubscribe({ sessionID: SESSION, topics: ["notifications.slack.x"] })),
      stop: () => {
        isStopping = true;
      },
    };
  };

  test("the stop's hand-back goes out at once", async () => {
    const { client, fetched, stop } = silentHead();
    stop();

    const handedBack = stopHandBack(client)({
      sessionID: SESSION,
      topics: ["notifications.role.reviewer"],
    });
    await turn();

    expect(fetched).toEqual(["POST /v1/interests/subscribe", "POST /v1/interests/unsubscribe"]);
    await handedBack;
  });

  test("the session's DELETE goes out at once", async () => {
    const { client, fetched, stop } = silentHead();
    stop();

    const deregistered = client.unregisterSession({ sessionID: SESSION });
    await turn();

    expect(fetched).toEqual(["POST /v1/interests/subscribe", `DELETE /v1/sessions/${SESSION}`]);
    await deregistered;
  });

  test("the call that still waits is not sent, and ends with the try that is on the wire", async () => {
    const { fetched, head, waiting, stop } = silentHead();
    await turn();
    stop();
    jest.advanceTimersByTime(LISTENER_CALL_TIMEOUT_MS);
    await turn();
    jest.advanceTimersByTime(LISTENER_CALL_RETRY_DELAY_MS);
    await turn();

    expect(fetched).toEqual(["POST /v1/interests/subscribe"]);
    expect(await head).toBeInstanceOf(EnvoyUnansweredError);
    const refused = await waiting;
    expect(refused).toBeInstanceOf(EnvoyStoppingError);
    expect((refused as EnvoyStoppingError).call).toBe("unsubscribe");
  });

  test("a call asked for after the stop began is refused at once", async () => {
    const { client, fetched, stop } = silentHead();
    stop();

    let refused: unknown;
    void refusal(
      client.unsubscribe({ sessionID: SESSION, topics: ["notifications.slack.y"] })
    ).then((error) => {
      refused = error;
    });
    await turn();

    expect(refused).toBeInstanceOf(EnvoyStoppingError);
    expect(fetched).toEqual(["POST /v1/interests/subscribe"]);
  });
});

describe("the hand-backs of one role that wait for one without an answer", () => {
  afterEach(() => {
    jest.useRealTimers();
  });

  const threeHandBacks = () => {
    jest.useFakeTimers();
    const startedAt = Date.now();
    let isStopping = false;
    let sent = 0;
    const client = createEnvoyClient({
      baseUrl: "http://listener",
      stopping: () => isStopping,
      retryDraw: () => 1,
      fetch: (_, init) => {
        sent += 1;
        const silent = Promise.withResolvers<Response>();
        init?.signal?.addEventListener("abort", () => silent.reject(init.signal?.reason), {
          once: true,
        });
        return silent.promise;
      },
    });
    const handBacks = createRoleHandBacks((release) => client.unsubscribe(release));
    const ends: (readonly [error: string, afterMs: number])[] = [];
    for (let nth = 0; nth < 3; nth += 1) {
      const handBack = { role: "reviewer", sessionID: SESSION, leftBy: "process-1", epoch: 1 };
      handBacks.send(handBack).catch((error: Error) => {
        ends.push([error.name, Date.now() - startedAt]);
      });
    }
    return {
      ends,
      sent: () => sent,
      stop: () => {
        isStopping = true;
      },
    };
  };
  const pass = async (ms: number): Promise<void> => {
    for (let passed = 0; passed < ms; passed += 50) {
      jest.advanceTimersByTime(50);
      await turn();
    }
  };
  const WHOLE_CALL_MS = 2 * LISTENER_CALL_TIMEOUT_MS + LISTENER_CALL_RETRY_DELAY_MS;

  test("each end one whole call after the one before", async () => {
    const { ends, sent } = threeHandBacks();
    await turn();
    await pass(3 * WHOLE_CALL_MS + 1_000);
    expect(ends).toEqual(
      [1, 2, 3].map((nth) => ["EnvoyUnansweredError", nth * WHOLE_CALL_MS] as const)
    );
    expect(sent()).toBe(6);
  });

  test("are refused without a call once the stop has begun, when the try on the wire ends", async () => {
    const { ends, sent, stop } = threeHandBacks();
    await turn();
    stop();
    await pass(LISTENER_CALL_TIMEOUT_MS + 1_000);
    expect(ends.map(([error]) => error)).toEqual([
      "EnvoyUnansweredError",
      "EnvoyStoppingError",
      "EnvoyStoppingError",
    ]);
    expect(sent()).toBe(1);
  });
});
