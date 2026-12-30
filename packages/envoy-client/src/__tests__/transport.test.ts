import { afterEach, describe, expect, jest, test } from "bun:test";
import { readFileSync } from "node:fs";
import {
  BUS_UNANSWERED_PREFIX,
  type Envelope,
  EnvelopeSchema,
  ISSUE_CLAIM_UNRESPONSIVE_GRACE_MS,
  LISTENER_CALL_RETRY_DELAY_MS,
  MESSAGE_NOT_SENT_PREFIX,
  MINTED_DEDUPE_KEY_PATTERN,
} from "@legion/contracts";
import { URL_NOT_PRINTED } from "@legion/contracts/log-text";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { turn, turnsUntil } from "@legion/test-fixtures/fake-clock";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { settled } from "@legion/test-fixtures/wait";
import envelopeWithoutRole from "../../../contracts/fixtures/envelope-without-role.json";
import noInterestsFixture from "../../../contracts/fixtures/envoy-session-no-interests.json";
import { delivered } from "../../test/delivered";
import { newProofEachTime, spendsEachProof } from "../../test/spent-proofs";
import { consumerDelivery } from "../../test/subscribe-answer";
import { bearerCredential, type RequestCredential } from "../bearer";
import { type ConsumerDeliveryOptions, createConsumerDelivery } from "../consumer-delivery";
import { DedupeIdentitySchema, renderInbound } from "../delivery";
import { createDeliveryLedger, type FailureNotice } from "../delivery-ledger";
import { subscriptionRemovedTopics } from "../dispatch-subscribe";
import { LoggableError } from "../errors";
import {
  type InboundOutageKind,
  inboundUnavailable,
  inboundUnavailableNoticeText,
} from "../inbound-outage";
import { machineID, machineLabel } from "../machine";
import { RelayHeader } from "../relay-frame";
import { registerWithRelay } from "../relay-registration";
import type { TmuxPlace } from "../tmux-place";
import {
  publishConfirmationText,
  publishResultDetails,
  sendConfirmationText,
} from "../tool-contract";
import {
  createEnvoyClient,
  createInterestScope,
  type DeliveryAnswer,
  type DeliveryRequest,
  EnvoyApiError,
  EnvoySendUnconfirmedError,
  EnvoyUnansweredError,
  EnvoyUnreachedError,
  isBusUnanswered,
  type KeyTakenResult,
  lastAnswerOf,
  mayActOnRoleRecord,
  mayHaveReachedListener,
  newClientInstanceID,
  parseSubscribeAnswer,
  type RoleInfo,
  roleHeldBy,
  type SubscribeInput,
  stopHandBack,
  type UnsubscribeInput,
} from "../transport";

const REDIRECT_TOKEN = fixtureSecret("listener");

const GRACE_MINUTES = ISSUE_CLAIM_UNRESPONSIVE_GRACE_MS / 60_000;

afterEach(() => {
  jest.useRealTimers();
});

type RecordedFetch = {
  readonly fetch: (input: RequestInfo | URL, init?: RequestInit) => Promise<Response>;
  readonly requests: Request[];
};

function recordFetch(responses: readonly Response[]): RecordedFetch {
  const requests: Request[] = [];
  let nextResponse = 0;

  return {
    fetch: async (input, init) => {
      requests.push(new Request(input, init));
      const response = responses[nextResponse];
      nextResponse += 1;
      if (!response) throw new Error("test fetch received an unexpected request");
      return response;
    },
    requests,
  };
}

const PLUGIN = { name: "@sjawhar/pi-envoy", version: "11.0.0" };

function jsonResponse(body: unknown): Response {
  return Response.json(body);
}

describe("EnvoyClient", () => {
  const CONSUMER: DeliveryAnswer = consumerDelivery("ses_sender");
  const DELIVERY_REQUEST = {
    consumer: true,
    epoch: "epoch-1",
    resume: { stream_id: "stream-1", seq: 41 },
  } as const;

  test("posts a subscription using the listener request shape", async () => {
    const recorded = recordFetch([
      jsonResponse({
        session_id: "ses_sender",
        machine_id: "host-a",
        dir: "/work",
        topics: ["notifications.agent.ses_sender"],
        delivery: CONSUMER,
      }),
    ]);
    const client = createEnvoyClient({ baseUrl: "http://127.0.0.1:39121/", fetch: recorded.fetch });

    const interest = await client.subscribe({
      sessionID: "ses_sender",
      directory: "/work",
      topics: ["notifications.agent.ses_sender"],
      port: 13381,
      title: "Envoy QA",
      driving: true,
      delivery: DELIVERY_REQUEST,
      clientInstanceID: "0f8c2b1a4d6e7f90",
      plugin: PLUGIN,
      transcriptSources: { kind: "sessions", sessions: ["ses_parent", "ses_root"] },
    });

    expect(interest).toEqual({
      session_id: "ses_sender",
      machine_id: "host-a",
      dir: "/work",
      topics: ["notifications.agent.ses_sender"],
      updated_at: undefined,
      delivery: CONSUMER,
    });
    expect(recorded.requests).toHaveLength(1);
    expect(recorded.requests[0]?.method).toBe("POST");
    expect(recorded.requests[0]?.url).toBe("http://127.0.0.1:39121/v1/interests/subscribe");
    expect(await recorded.requests[0]?.json()).toEqual({
      session_id: "ses_sender",
      dir: "/work",
      topics: ["notifications.agent.ses_sender"],
      port: 13381,
      title: "Envoy QA",
      driving: true,
      delivery: DELIVERY_REQUEST,
      client_instance_id: "0f8c2b1a4d6e7f90",
      host: machineID(),
      machine_label: machineLabel(),
      plugin: "@sjawhar/pi-envoy",
      plugin_version: "11.0.0",
      interest_order: expect.any(Number),
      transcript_sources: { kind: "sessions", sessions: ["ses_parent", "ses_root"] },
    });
  });

  test("posts both wire subjects for a configured short team wildcard", async () => {
    const recorded = recordFetch([
      jsonResponse({
        session_id: "ses_sender",
        machine_id: "host-a",
        dir: "/work",
        topics: ["notifications.team.bridge", "notifications.team.bridge.>"],
        delivery: CONSUMER,
      }),
    ]);
    const client = createEnvoyClient({ baseUrl: "http://listener", fetch: recorded.fetch });

    await client.subscribe({
      sessionID: "ses_sender",
      directory: "/work",
      topics: ["team.bridge.>"],
      port: 0,
      title: "Envoy QA",
      driving: true,
      delivery: DELIVERY_REQUEST,
      plugin: PLUGIN,
      transcriptSources: { kind: "none" },
    });

    expect(recorded.requests).toHaveLength(1);
    expect(await recorded.requests[0]?.json()).toHaveProperty("topics", [
      "notifications.team.bridge",
      "notifications.team.bridge.>",
    ]);
  });

  test("a subscription without a client instance id carries no client_instance_id", async () => {
    const recorded = recordFetch([
      jsonResponse({
        session_id: "ses_sender",
        machine_id: "host-a",
        dir: "/work",
        topics: ["notifications.agent.ses_sender"],
        delivery: CONSUMER,
      }),
    ]);
    const client = createEnvoyClient({ baseUrl: "http://listener", fetch: recorded.fetch });

    await client.subscribe({
      sessionID: "ses_sender",
      directory: "/work",
      topics: ["notifications.agent.ses_sender"],
      port: 13381,
      title: "Envoy QA",
      driving: true,
      delivery: DELIVERY_REQUEST,
      plugin: PLUGIN,
      transcriptSources: { kind: "none" },
    });

    const body = (await recorded.requests[0]?.json()) as Record<string, unknown>;
    expect(Object.hasOwn(body, "client_instance_id")).toBe(false);
    expect(body).toEqual({
      session_id: "ses_sender",
      dir: "/work",
      topics: ["notifications.agent.ses_sender"],
      port: 13381,
      title: "Envoy QA",
      driving: true,
      delivery: DELIVERY_REQUEST,
      host: machineID(),
      machine_label: machineLabel(),
      plugin: "@sjawhar/pi-envoy",
      plugin_version: "11.0.0",
      interest_order: expect.any(Number),
      transcript_sources: { kind: "none" },
    });
  });

  test("a subscription carries the launch's machine label beside its host, and no key without one", async () => {
    const interest = {
      session_id: "ses_sender",
      machine_id: "host-a",
      dir: "/work",
      topics: ["notifications.agent.ses_sender"],
      delivery: CONSUMER,
    };
    const recorded = recordFetch([jsonResponse(interest), jsonResponse(interest)]);
    const client = createEnvoyClient({ baseUrl: "http://listener", fetch: recorded.fetch });
    const register = () =>
      client.subscribe({
        sessionID: "ses_sender",
        directory: "/work",
        topics: ["notifications.agent.ses_sender"],
        port: 0,
        title: "Envoy QA",
        driving: true,
        delivery: DELIVERY_REQUEST,
        plugin: PLUGIN,
        transcriptSources: { kind: "none" },
      });
    const saved = process.env.ENVOY_MACHINE_LABEL;
    try {
      process.env.ENVOY_MACHINE_LABEL = "example-devpods";
      await register();
      delete process.env.ENVOY_MACHINE_LABEL;
      await register();
    } finally {
      if (saved === undefined) delete process.env.ENVOY_MACHINE_LABEL;
      else process.env.ENVOY_MACHINE_LABEL = saved;
    }

    expect(recorded.requests).toHaveLength(2);
    const [labelled, unlabelled] = (await Promise.all(
      recorded.requests.map((request) => request.json())
    )) as Record<string, unknown>[];
    expect(labelled?.machine_label).toBe("example-devpods");
    expect(labelled?.host).toBe(machineID());
    expect(Object.hasOwn(unlabelled ?? {}, "machine_label")).toBe(false);
  });

  test("a subscription carries the session's tmux place, and no key when it has none", async () => {
    const interest = {
      session_id: "ses_sender",
      machine_id: "host-a",
      dir: "/work",
      topics: ["notifications.agent.ses_sender"],
      delivery: CONSUMER,
    };
    const recorded = recordFetch([jsonResponse(interest), jsonResponse(interest)]);
    const client = createEnvoyClient({ baseUrl: "http://listener", fetch: recorded.fetch });
    const register = (place?: TmuxPlace) =>
      client.subscribe({
        sessionID: "ses_sender",
        directory: "/work",
        topics: ["notifications.agent.ses_sender"],
        port: 0,
        title: "Envoy QA",
        driving: true,
        delivery: DELIVERY_REQUEST,
        plugin: PLUGIN,
        transcriptSources: { kind: "none" },
        ...(place === undefined ? {} : { place }),
      });

    const place: TmuxPlace = {
      socket: "/tmp/tmux-1000/default",
      server_pid: "4242",
      session_name: "legion",
      window_id: "@7",
      window_index: 3,
      window_name: "worker",
      pane_id: "%3",
      pane_index: 1,
      layout: "b2f1,208x52,0,0,5",
      zoomed: false,
    };
    await register(place);
    await register();

    expect(await recorded.requests[0]?.json()).toMatchObject({ tmux_place: place });
    const outside = (await recorded.requests[1]?.json()) as Record<string, unknown>;
    expect(Object.hasOwn(outside, "tmux_place")).toBe(false);
  });

  test("asks for consumer delivery and reads the consumer answer", async () => {
    const interest = {
      session_id: "ses_sender",
      machine_id: "host-a",
      dir: "/work",
      topics: ["notifications.agent.ses_sender"],
    };
    const recorded = recordFetch([jsonResponse({ ...interest, delivery: CONSUMER })]);
    const client = createEnvoyClient({ baseUrl: "http://listener", fetch: recorded.fetch });

    const result = await client.subscribe({
      sessionID: "ses_sender",
      directory: "/work",
      topics: ["notifications.agent.ses_sender"],
      port: 0,
      title: "",
      driving: false,
      selfSubscribed: true,
      delivery: DELIVERY_REQUEST,
      plugin: PLUGIN,
      transcriptSources: { kind: "none" },
    });

    expect(result.delivery).toEqual(CONSUMER);
    expect(await recorded.requests[0]?.json()).toMatchObject({
      self_subscribed: true,
      delivery: DELIVERY_REQUEST,
      plugin: "@sjawhar/pi-envoy",
      plugin_version: "11.0.0",
    });
  });

  // If this test fails because it is brittle, delete it.
  test("fails a registration whose answer names no consumer, with the listener's reason", async () => {
    const interest = {
      session_id: "ses_sender",
      machine_id: "host-a",
      dir: "/work",
      topics: ["notifications.agent.ses_sender"],
    };
    const recorded = recordFetch([
      jsonResponse(interest),
      jsonResponse({ ...interest, delivery: { mode: "core", reason: "no_grant" } }),
      jsonResponse({ ...interest, delivery: { mode: "push" } }),
      jsonResponse({ ...interest, delivery: 7 }),
    ]);
    const client = createEnvoyClient({ baseUrl: "http://listener", fetch: recorded.fetch });
    const register = () =>
      client.subscribe({
        sessionID: "ses_sender",
        directory: "/work",
        topics: ["notifications.agent.ses_sender"],
        port: 0,
        title: "",
        driving: false,
        selfSubscribed: true,
        delivery: DELIVERY_REQUEST,
        plugin: PLUGIN,
        transcriptSources: { kind: "none" },
      });

    await expect(register()).rejects.toThrow(/answered no delivery for ses_sender/);
    await expect(register()).rejects.toThrow(/answered delivery mode core \(no_grant\)/);
    await expect(register()).rejects.toThrow(/answered delivery mode push/);
    await expect(register()).rejects.toThrow(/cannot read/);
  });

  test("parseSubscribeAnswer throws on an absent, core or unreadable delivery answer", () => {
    const interest = {
      session_id: "ses_sender",
      machine_id: "host-a",
      dir: "/work",
      topics: ["notifications.agent.ses_sender"],
    };

    expect(parseSubscribeAnswer({ ...interest, delivery: CONSUMER })).toEqual({
      ...interest,
      updated_at: undefined,
      delivery: CONSUMER,
    });
    expect(
      parseSubscribeAnswer({ ...interest, delivery: { ...CONSUMER, consumer_start: 42 } })
    ).toEqual({
      ...interest,
      updated_at: undefined,
      delivery: { ...CONSUMER, consumer_start: 42 },
    });
    expect(() => parseSubscribeAnswer(interest)).toThrow(
      "the listener answered no delivery for ses_sender: it predates session consumers, and a session receives only what its own consumer holds"
    );
    expect(() => parseSubscribeAnswer({ ...interest, delivery: null })).toThrow(
      /answered no delivery/
    );
    expect(() =>
      parseSubscribeAnswer({ ...interest, delivery: { mode: "core", reason: "not_requested" } })
    ).toThrow(
      "the listener gave ses_sender no consumer: it answered delivery mode core (not_requested), and a session receives only what its own consumer holds"
    );
    expect(() => parseSubscribeAnswer({ ...interest, delivery: "consumer" })).toThrow(
      "the listener gave ses_sender no consumer: it answered a delivery field this build cannot read, and a session receives only what its own consumer holds"
    );
    expect(() =>
      parseSubscribeAnswer({
        ...interest,
        delivery: { mode: "consumer", stream_id: "s", gap: false },
      })
    ).toThrow(/answered delivery mode consumer/);
  });

  test("a keyed loss in a registration answer cannot be dropped or malformed", () => {
    const interest = {
      session_id: "ses_sender",
      machine_id: "host-a",
      dir: "/work",
      topics: ["notifications.agent.ses_sender"],
    };
    const key = { stream_id: "lost-stream", sequence: 12 };
    expect(
      parseSubscribeAnswer({
        ...interest,
        delivery: { ...CONSUMER, gap: true, gap_key: key },
      }).delivery
    ).toMatchObject({ gap: true, gap_key: key });
    for (const gap_key of [
      { sequence: 12 },
      { stream_id: "", sequence: 12 },
      { stream_id: "s", sequence: 0 },
      { stream_id: "s", sequence: -1 },
      { stream_id: "s", sequence: 1.5 },
      { stream_id: "s", sequence: Number.MAX_SAFE_INTEGER + 1 },
    ]) {
      expect(() =>
        parseSubscribeAnswer({
          ...interest,
          delivery: { ...CONSUMER, gap: true, gap_key },
        })
      ).toThrow();
    }
    expect(() =>
      parseSubscribeAnswer({
        ...interest,
        delivery: { ...CONSUMER, gap: false, gap_key: key },
      })
    ).toThrow();
  });

  test("registration proof ordering requires a bucket and revision even when the proof is absent", () => {
    const answer = {
      session_id: "ses_sender",
      machine_id: "host-a",
      dir: "/work",
      topics: ["notifications.agent.ses_sender"],
      delivery: CONSUMER,
    };
    const bucket = "2026-01-01T00:00:00.000000001Z";
    const revision = "9007199254740993";
    for (const order of [
      {},
      { registration_proof_revision: revision },
      { registration_proof_bucket: bucket },
      { registration_proof_revision: "x", registration_proof_bucket: bucket },
      { registration_proof_revision: revision, registration_proof_bucket: "" },
    ]) {
      const result = parseSubscribeAnswer({ ...answer, ...order });
      expect(Object.hasOwn(result, "registrationProofRevision")).toBe(false);
      expect(Object.hasOwn(result, "registrationProofBucket")).toBe(false);
      expect(Object.hasOwn(result, "registrationProofOrder")).toBe(false);
    }
    const result = parseSubscribeAnswer({
      ...answer,
      registration_proof_revision: revision,
      registration_proof_bucket: bucket,
    });
    const order = Object.getOwnPropertyDescriptor(result, "registrationProofOrder");
    expect(order?.value).toEqual({ revision: 9007199254740993n, bucket });
    expect(order?.enumerable).toBe(false);
    expect(result.registrationProof).toBeUndefined();
  });

  test("a registration sends its current proof without exposing an echoed refusal", async () => {
    const proof = "P".repeat(43);
    const recorded = recordFetch([
      Response.json({ error: `invalid proof ${proof}` }, { status: 403 }),
    ]);
    const client = createEnvoyClient({ baseUrl: "http://listener", fetch: recorded.fetch });
    const error = await client
      .subscribe({
        sessionID: "ses_sender",
        directory: "/work",
        topics: [],
        port: 0,
        title: "",
        driving: true,
        delivery: DELIVERY_REQUEST,
        plugin: PLUGIN,
        transcriptSources: { kind: "none" },
        registrationProof: proof,
      })
      .catch((thrown: unknown) => thrown);
    expect(await recorded.requests[0]?.json()).toMatchObject({ registration_proof: proof });
    expect(error).toBeInstanceOf(EnvoyApiError);
    if (error instanceof EnvoyApiError) {
      expect(error.message).not.toContain(proof);
      expect(error.details.responseBody).not.toContain(proof);
    }
  });

  test("expands a concrete trailing wildcard for subscribe and unsubscribe", async () => {
    const wildcard = "notifications.github.example-org.example-repo.pr.42.>";
    const base = "notifications.github.example-org.example-repo.pr.42";
    const recorded = recordFetch([
      jsonResponse({
        session_id: "ses_sender",
        machine_id: "host-a",
        dir: "/work",
        topics: [base, wildcard],
        delivery: CONSUMER,
      }),
      new Response("ok"),
    ]);
    const client = createEnvoyClient({ baseUrl: "http://listener", fetch: recorded.fetch });

    await client.subscribe({
      sessionID: "ses_sender",
      directory: "/work",
      topics: [wildcard],
      port: 0,
      title: "",
      driving: true,
      delivery: DELIVERY_REQUEST,
      plugin: PLUGIN,
      transcriptSources: { kind: "none" },
    });
    await client.unsubscribe({ sessionID: "ses_sender", topics: [wildcard] });

    expect(await recorded.requests[0]?.json()).toMatchObject({ topics: [base, wildcard] });
    expect(await recorded.requests[1]?.json()).toEqual({
      session_id: "ses_sender",
      topics: [base, wildcard],
      interest_order: expect.any(Number),
    });
  });

  test("sends a short GitHub topic in its registered form for subscribe and unsubscribe", async () => {
    const short = "github.acme.widgets.pr.7.>";
    const wildcard = "notifications.github.acme.widgets.pr.7.>";
    const base = "notifications.github.acme.widgets.pr.7";
    const recorded = recordFetch([
      jsonResponse({
        session_id: "ses_sender",
        machine_id: "host-a",
        dir: "/work",
        topics: [base, wildcard],
        delivery: CONSUMER,
      }),
      new Response("ok"),
    ]);
    const client = createEnvoyClient({ baseUrl: "http://listener", fetch: recorded.fetch });

    const interest = await client.subscribe({
      sessionID: "ses_sender",
      directory: "/work",
      topics: [short],
      port: 0,
      title: "",
      driving: true,
      delivery: DELIVERY_REQUEST,
      plugin: PLUGIN,
      transcriptSources: { kind: "none" },
    });
    await client.unsubscribe({ sessionID: "ses_sender", topics: [short] });

    expect(interest.topics).toEqual([base, wildcard]);
    expect(await recorded.requests[0]?.json()).toMatchObject({ topics: [base, wildcard] });
    expect(await recorded.requests[1]?.json()).toEqual({
      session_id: "ses_sender",
      topics: [base, wildcard],
      interest_order: expect.any(Number),
    });
  });

  test("expands a wildcard to its base whatever the stream subjects this build compiles capture", async () => {
    const newer = "notifications.x.y.>";
    const team = "notifications.team.>";
    const recorded = recordFetch([
      jsonResponse({
        session_id: "ses_sender",
        machine_id: "host-a",
        dir: "/work",
        topics: ["notifications.x.y", newer, "notifications.team", team],
        delivery: CONSUMER,
      }),
    ]);
    const client = createEnvoyClient({ baseUrl: "http://listener", fetch: recorded.fetch });

    await client.subscribe({
      sessionID: "ses_sender",
      directory: "/work",
      topics: [newer, team],
      port: 0,
      title: "",
      driving: true,
      delivery: DELIVERY_REQUEST,
      plugin: PLUGIN,
      transcriptSources: { kind: "none" },
    });

    expect(await recorded.requests[0]?.json()).toMatchObject({
      topics: ["notifications.x.y", newer, "notifications.team", team],
    });
  });

  test("does not expand a trailing wildcard whose base contains a wildcard", async () => {
    const wildcard = "notifications.github.example-org.example-repo.pr.*.>";
    const recorded = recordFetch([
      jsonResponse({
        session_id: "ses_sender",
        machine_id: "host-a",
        dir: "/work",
        topics: [wildcard],
        delivery: CONSUMER,
      }),
    ]);
    const client = createEnvoyClient({ baseUrl: "http://listener", fetch: recorded.fetch });

    await client.subscribe({
      sessionID: "ses_sender",
      directory: "/work",
      topics: [wildcard],
      port: 0,
      title: "",
      driving: true,
      delivery: DELIVERY_REQUEST,
      plugin: PLUGIN,
      transcriptSources: { kind: "none" },
    });

    expect(await recorded.requests[0]?.json()).toMatchObject({ topics: [wildcard] });
  });
  test("rejects a wildcard whose concrete base has empty segments", async () => {
    const recorded = recordFetch([]);
    const client = createEnvoyClient({ baseUrl: "http://listener", fetch: recorded.fetch });

    for (const topic of ["a..b.>", "a.>"]) {
      await expect(
        client.subscribe({
          sessionID: "ses_sender",
          directory: "/work",
          topics: [topic],
          port: 0,
          title: "",
          driving: true,
          delivery: DELIVERY_REQUEST,
          plugin: PLUGIN,
          transcriptSources: { kind: "none" },
        })
      ).rejects.toThrow("concrete base");
    }

    expect(recorded.requests).toEqual([]);
  });

  test("posts an unsubscribe request with an empty topic list", async () => {
    const recorded = recordFetch([new Response("ok")]);
    const client = createEnvoyClient({ baseUrl: "http://listener", fetch: recorded.fetch });

    await client.unsubscribe({ sessionID: "ses_sender", topics: [] });

    expect(recorded.requests[0]?.url).toBe("http://listener/v1/interests/unsubscribe");
    expect(await recorded.requests[0]?.json()).toEqual({
      session_id: "ses_sender",
      topics: [],
      interest_order: expect.any(Number),
    });
  });

  test("an unsubscribe names the releasing process, and omits the key without one", async () => {
    const recorded = recordFetch([new Response("ok"), new Response("ok")]);
    const client = createEnvoyClient({ baseUrl: "http://listener", fetch: recorded.fetch });

    await client.unsubscribe({
      sessionID: "ses_sender",
      topics: ["notifications.agent.ses_sender"],
      clientInstanceID: "0f8c2b1a4d6e7f90",
    });
    await client.unsubscribe({
      sessionID: "ses_sender",
      topics: ["notifications.agent.ses_sender"],
    });

    expect(await recorded.requests[0]?.json()).toEqual({
      session_id: "ses_sender",
      topics: ["notifications.agent.ses_sender"],
      client_instance_id: "0f8c2b1a4d6e7f90",
      interest_order: expect.any(Number),
    });
    const unnamed = (await recorded.requests[1]?.json()) as Record<string, unknown>;
    expect(Object.hasOwn(unnamed, "client_instance_id")).toBe(false);
    expect(unnamed).toEqual({
      session_id: "ses_sender",
      topics: ["notifications.agent.ses_sender"],
      interest_order: expect.any(Number),
    });
  });

  describe("the interest order of a subscribe and an unsubscribe", () => {
    const TOPIC = "notifications.team.ordered";
    const SUBSCRIBED = {
      session_id: "ses_sender",
      machine_id: "host-a",
      dir: "/work",
      topics: ["notifications.agent.ses_sender", TOPIC],
      delivery: CONSUMER,
    };
    const SUBSCRIPTION = {
      sessionID: "ses_sender",
      directory: "/work",
      topics: [TOPIC],
      port: 0,
      title: "",
      driving: false,
      delivery: DELIVERY_REQUEST,
      plugin: PLUGIN,
      transcriptSources: { kind: "none" } as const,
    };
    const REMOVAL = { sessionID: "ses_sender", topics: [TOPIC] };
    const superseded = (storedOrder: number | undefined) =>
      Response.json(
        {
          error: `envoy: this session's interest record stores interest order ${storedOrder}`,
          reason: "interest_order_superseded",
          stored_order: storedOrder,
        },
        { status: 409 }
      );
    const orderIn = (body: unknown): number | undefined =>
      typeof body === "object" &&
      body !== null &&
      "interest_order" in body &&
      typeof body.interest_order === "number"
        ? body.interest_order
        : undefined;

    test("each body carries interest_order from the clock, rising across calls, and a retried attempt resends its number", async () => {
      const down = () => new Response("down", { status: 503 });
      const recorded = recordFetch([
        jsonResponse(SUBSCRIBED),
        new Response("ok"),
        down(),
        jsonResponse(SUBSCRIBED),
        down(),
        new Response("ok"),
      ]);
      const client = createEnvoyClient({
        baseUrl: "http://listener",
        fetch: recorded.fetch,
        retryDelayMs: 0,
      });
      const clockBefore = Date.now() * 1000;

      await client.subscribe(SUBSCRIPTION);
      await client.unsubscribe(REMOVAL);
      await client.subscribe(SUBSCRIPTION);
      await client.unsubscribe(REMOVAL);

      const orders = await Promise.all(
        recorded.requests.map(async (request) => orderIn(await request.json()))
      );
      expect(recorded.requests.map((request) => new URL(request.url).pathname)).toEqual([
        "/v1/interests/subscribe",
        "/v1/interests/unsubscribe",
        "/v1/interests/subscribe",
        "/v1/interests/subscribe",
        "/v1/interests/unsubscribe",
        "/v1/interests/unsubscribe",
      ]);
      const [first, second, third, thirdRetried, fourth, fourthRetried] = orders;
      expect(orders.every((order) => Number.isSafeInteger(order))).toBe(true);
      expect([thirdRetried, fourthRetried]).toEqual([third, fourth]);
      const calls = [first, second, third, fourth];
      expect(
        calls.every(
          (order, index) =>
            order !== undefined && (index === 0 || order > (calls[index - 1] ?? Infinity))
        )
      ).toBe(true);
      expect(first).toBeGreaterThanOrEqual(clockBefore);
    });

    test("a listener before the fence, which answers 200 with no fence field, answers both calls as before", async () => {
      const recorded = recordFetch([jsonResponse(SUBSCRIBED), new Response("ok")]);
      const client = createEnvoyClient({ baseUrl: "http://listener", fetch: recorded.fetch });

      await expect(client.subscribe(SUBSCRIPTION)).resolves.toMatchObject({
        session_id: "ses_sender",
        topics: SUBSCRIBED.topics,
      });
      await expect(client.unsubscribe(REMOVAL)).resolves.toBeUndefined();
      expect(recorded.requests).toHaveLength(2);
    });

    const SUBSCRIBE_PATH = "/v1/interests/subscribe";
    const UNSUBSCRIBE_PATH = "/v1/interests/unsubscribe";
    const answering = (
      refuse?: (order: number | undefined, index: number) => number | undefined
    ) => {
      const sent: { path: string; session: string; order: number | undefined }[] = [];
      const fetch = async (
        input: string | URL | Request,
        init?: RequestInit
      ): Promise<Response> => {
        const body = JSON.parse(String(init?.body)) as { session_id: string };
        const path = new URL(input instanceof Request ? input.url : String(input)).pathname;
        const order = orderIn(body);
        sent.push({ path, session: body.session_id, order });
        const stored = refuse?.(order, sent.length - 1);
        if (stored !== undefined) return superseded(stored);
        return path === SUBSCRIBE_PATH
          ? jsonResponse({ ...SUBSCRIBED, session_id: body.session_id })
          : new Response("ok");
      };
      return { sent, client: createEnvoyClient({ baseUrl: "http://listener", fetch }) };
    };
    const subscribeOrders = (
      sent: { path: string; session: string; order: number | undefined }[]
    ) =>
      sent
        .filter((call) => call.path === SUBSCRIBE_PATH && call.session === "ses_sender")
        .map((call) => call.order);
    const rising = (orders: (number | undefined)[]) =>
      orders.every(
        (order, index) =>
          order !== undefined && (index === 0 || order > (orders[index - 1] ?? Infinity))
      );

    test("a repeated unchanged subscribe of a session sends the same interest_order", async () => {
      const { sent, client } = answering();

      await client.subscribe(SUBSCRIPTION);
      await client.subscribe(SUBSCRIPTION);
      await client.subscribe(SUBSCRIPTION);

      const [first, second, third] = subscribeOrders(sent);
      expect(Number.isSafeInteger(first)).toBe(true);
      expect([second, third]).toEqual([first, first]);
    });

    test("a subscribe after an unsubscribe or a hand-back of its session draws a new number", async () => {
      const { sent, client } = answering();

      await client.subscribe(SUBSCRIPTION);
      await client.unsubscribe(REMOVAL);
      await client.subscribe(SUBSCRIPTION);
      await stopHandBack(client)(REMOVAL);
      await client.subscribe(SUBSCRIPTION);

      expect(sent.map((call) => call.path)).toEqual([
        SUBSCRIBE_PATH,
        UNSUBSCRIBE_PATH,
        SUBSCRIBE_PATH,
        UNSUBSCRIBE_PATH,
        SUBSCRIBE_PATH,
      ]);
      expect(rising(sent.map((call) => call.order))).toBe(true);
    });

    test("a subscribe whose body changed draws a new number", async () => {
      const { sent, client } = answering();
      const wider = { ...SUBSCRIPTION, topics: [TOPIC, `${TOPIC}-more`] };

      await client.subscribe(SUBSCRIPTION);
      await client.subscribe(wider);
      await client.subscribe({ ...wider, title: "renamed" });
      await client.subscribe(SUBSCRIPTION);

      expect(rising(subscribeOrders(sent))).toBe(true);
    });

    test("another session's calls leave a session's reused number as it is", async () => {
      const { sent, client } = answering();
      const other = { ...REMOVAL, sessionID: "ses_other" };

      await client.subscribe(SUBSCRIPTION);
      await client.subscribe({ ...SUBSCRIPTION, sessionID: "ses_other" });
      await client.unsubscribe(other);
      await stopHandBack(client)(other);
      await client.subscribe(SUBSCRIPTION);

      const [first, again] = subscribeOrders(sent);
      expect(sent).toHaveLength(5);
      expect(again).toBe(first);
    });

    test("a subscribe after its reused number was refused 409 draws a new number", async () => {
      const { sent, client } = answering((order, index) => (index === 1 ? order : undefined));

      await client.subscribe(SUBSCRIPTION);
      const refused = await client.subscribe(SUBSCRIPTION).catch((error: unknown) => error);
      await client.subscribe(SUBSCRIPTION);

      expect(refused instanceof EnvoyApiError ? refused.reason : refused).toBe(
        "interest_order_superseded"
      );
      const [first, reused, next] = subscribeOrders(sent);
      expect(reused).toBe(first);
      expect(next).toBeGreaterThan(first ?? Infinity);
    });

    test("a heartbeat after mail, whose delivery names a later resume point and nothing else changed, sends the same interest_order", async () => {
      const { sent, client } = answering();

      await client.subscribe(SUBSCRIPTION);
      await client.subscribe({
        ...SUBSCRIPTION,
        delivery: { ...DELIVERY_REQUEST, resume: { stream_id: "stream-1", seq: 57 } },
      });

      const [first, again] = subscribeOrders(sent);
      expect(Number.isSafeInteger(first)).toBe(true);
      expect(again).toBe(first);
    });

    test("a heartbeat of a key-bound session, whose registration proof is all that changed, sends the same interest_order", async () => {
      const { sent, client } = answering();

      await client.subscribe({ ...SUBSCRIPTION, registrationProof: "P".repeat(43) });
      await client.subscribe({ ...SUBSCRIPTION, registrationProof: "Q".repeat(43) });

      const [first, again] = subscribeOrders(sent);
      expect(Number.isSafeInteger(first)).toBe(true);
      expect(again).toBe(first);
    });

    test("a heartbeat whose only change is another field the listener takes no full path for sends the same interest_order", async () => {
      const place: TmuxPlace = {
        socket: "/tmp/tmux-1000/default",
        server_pid: "4242",
        session_name: "legion",
        window_id: "@7",
        window_index: 3,
        window_name: "worker",
        pane_id: "%3",
        pane_index: 1,
        layout: "b2f1,208x52,0,0,5",
        zoomed: false,
      };
      const changes: readonly (readonly [string, SubscribeInput])[] = [
        ["port", { ...SUBSCRIPTION, port: 13381 }],
        ["driving", { ...SUBSCRIPTION, driving: true }],
        ["self_subscribed", { ...SUBSCRIPTION, selfSubscribed: true }],
        ["tmux_place", { ...SUBSCRIPTION, place }],
        ["plugin", { ...SUBSCRIPTION, plugin: { ...PLUGIN, name: "@sjawhar/claude-envoy" } }],
        ["plugin_version", { ...SUBSCRIPTION, plugin: { ...PLUGIN, version: "11.0.1" } }],
        [
          "transcript_sources",
          { ...SUBSCRIPTION, transcriptSources: { kind: "sessions", sessions: ["ses_parent"] } },
        ],
      ];
      for (const [field, changed] of changes) {
        const { sent, client } = answering();
        await client.subscribe(SUBSCRIPTION);
        await client.subscribe(changed);
        const [first, again] = subscribeOrders(sent);
        expect([field, again]).toEqual([field, first]);
      }
    });

    test("a subscribe that changes a field the listener takes its full path for draws a new number", async () => {
      const base: SubscribeInput = {
        ...SUBSCRIPTION,
        capabilities: ["aside"],
        clientInstanceID: "instance-a",
      };
      const notConsumer = { ...DELIVERY_REQUEST, consumer: false } as unknown as DeliveryRequest;
      const changes: readonly (readonly [string, SubscribeInput])[] = [
        ["dir", { ...base, directory: "/work/elsewhere" }],
        ["topics", { ...base, topics: [TOPIC, `${TOPIC}-more`] }],
        ["title", { ...base, title: "renamed" }],
        ["capabilities", { ...base, capabilities: ["steer"] }],
        ["client_instance_id", { ...base, clientInstanceID: "instance-b" }],
        ["delivery.consumer", { ...base, delivery: notConsumer }],
        ["delivery.epoch", { ...base, delivery: { ...DELIVERY_REQUEST, epoch: "epoch-2" } }],
      ];
      for (const [field, changed] of changes) {
        const { sent, client } = answering();
        await client.subscribe(base);
        await client.subscribe(changed);
        const [first, next] = subscribeOrders(sent);
        expect([field, (next ?? 0) > (first ?? Infinity)]).toEqual([field, true]);
      }
    });

    const SESSION = "ses_sender";
    const OTHER = "notifications.team.other";
    const THIRD = "notifications.team.third";
    const LANE = "notifications.role.lane-a";
    const OTHER_LANE = "notifications.role.lane-b";
    const PROCESS = "process-a";
    const HOUR = 3_600_000_000;
    const naming = (topics: readonly string[], more: Partial<SubscribeInput> = {}) => ({
      ...SUBSCRIPTION,
      topics: [...topics],
      ...more,
    });
    const removing = (topics: readonly string[], more: Partial<UnsubscribeInput> = {}) => ({
      ...REMOVAL,
      topics: [...topics],
      ...more,
    });
    const outcomeOf = (call: Promise<unknown>) =>
      call.then(
        () => "resolved",
        (error: unknown) => `threw ${String(error)}`
      );
    type Judged = {
      readonly path: string;
      readonly topics: readonly string[];
      readonly order: number;
      readonly status: number;
    };
    const shown = (judged: readonly Judged[]) =>
      judged.map(({ path, topics, status }) => [path, topics, status]);
    const fencedListener = (
      start: {
        readonly topics?: readonly string[];
        readonly claimed?: readonly string[];
        readonly ahead?: number;
      } = {}
    ) => {
      const rows = new Map<
        string,
        { order: number; topics: Set<string>; claims: Map<string, string> }
      >();
      const row = (session: string) => {
        let held = rows.get(session);
        if (held === undefined) {
          held = {
            order: 0,
            topics: new Set(start.topics),
            claims: new Map((start.claimed ?? []).map((lane) => [lane, PROCESS] as const)),
          };
          rows.set(session, held);
        }
        return held;
      };
      const judged: Judged[] = [];
      const holds = new Map<number, Promise<void>>();
      const arrivals = new Map<number, { promise: Promise<void>; resolve: () => void }>();
      const arrival = (index: number) => {
        let arrived = arrivals.get(index);
        if (arrived === undefined) {
          arrived = Promise.withResolvers<void>();
          arrivals.set(index, arrived);
        }
        return arrived;
      };
      const flying = new Map<string, number>();
      const mostFlying = new Map<string, number>();
      let arrived = 0;
      let unavailable = 0;
      const fetch = async (
        input: string | URL | Request,
        init?: RequestInit
      ): Promise<Response> => {
        const path = new URL(input instanceof Request ? input.url : String(input)).pathname;
        const index = arrived;
        arrived += 1;
        arrival(index).resolve();
        if (path !== SUBSCRIBE_PATH && path !== UNSUBSCRIBE_PATH) {
          const session = decodeURIComponent(path.slice("/v1/interests/".length));
          return jsonResponse({
            ...SUBSCRIBED,
            session_id: session,
            topics: [...row(session).topics],
          });
        }
        const body = JSON.parse(String(init?.body)) as {
          session_id: string;
          topics: string[];
          interest_order: number;
          client_instance_id?: string;
        };
        const session = body.session_id;
        const held = row(session);
        if (start.ahead !== undefined && held.order === 0) {
          held.order = body.interest_order + start.ahead;
        }
        const now = (flying.get(session) ?? 0) + 1;
        flying.set(session, now);
        mostFlying.set(session, Math.max(now, mostFlying.get(session) ?? 0));
        try {
          await holds.get(index);
          const judge = (status: number) =>
            judged.push({ path, topics: body.topics, order: body.interest_order, status });
          if (unavailable > 0) {
            unavailable -= 1;
            judge(503);
            return Response.json({ error: "envoy: the store did not answer" }, { status: 503 });
          }
          if (body.interest_order < held.order) {
            judge(409);
            return superseded(held.order);
          }
          held.order = body.interest_order;
          if (path === SUBSCRIBE_PATH) {
            for (const topic of body.topics) held.topics.add(topic);
          } else {
            for (const topic of held.topics) {
              if (body.topics.length === 0 || body.topics.includes(topic)) {
                held.topics.delete(topic);
              }
            }
            for (const [lane, holder] of held.claims) {
              if (body.topics.includes(lane) && holder === body.client_instance_id) {
                held.claims.delete(lane);
              }
            }
          }
          judge(200);
          return path === SUBSCRIBE_PATH
            ? jsonResponse({ ...SUBSCRIBED, session_id: session, topics: [...held.topics] })
            : new Response("ok");
        } finally {
          flying.set(session, (flying.get(session) ?? 1) - 1);
        }
      };
      return {
        fetch,
        row,
        judged,
        arrived: () => arrived,
        reached: (index: number) => arrival(index).promise,
        hold: (index: number) => {
          const gate = Promise.withResolvers<void>();
          holds.set(index, gate.promise);
          return () => gate.resolve();
        },
        unavailable: (times: number) => {
          unavailable = times;
        },
        mostFlying: (session: string) => mostFlying.get(session) ?? 0,
      };
    };

    for (const call of ["subscribe", "unsubscribe", "handBack"] as const) {
      test(`a call (${call}) refused 409 by a stored order above every number this process issued is thrown on its one send, and the session's next call goes above that order`, async () => {
        const listener = fencedListener();
        const client = createEnvoyClient({ baseUrl: "http://listener", fetch: listener.fetch });
        await client.subscribe(naming([TOPIC, LANE], { clientInstanceID: PROCESS }));
        const stored = (listener.judged[0]?.order ?? 0) + HOUR;
        listener.row(SESSION).order = stored;

        const thrown = await (call === "subscribe"
          ? client.subscribe(naming([TOPIC, LANE, OTHER], { clientInstanceID: PROCESS }))
          : call === "unsubscribe"
            ? client.unsubscribe(removing([TOPIC]))
            : stopHandBack(client)(removing([LANE], { clientInstanceID: PROCESS }))
        ).catch((error: unknown) => error);
        await client.subscribe(naming([TOPIC, LANE, OTHER, THIRD], { clientInstanceID: PROCESS }));

        if (!(thrown instanceof EnvoyApiError)) throw new Error(`${call} threw ${String(thrown)}`);
        expect([thrown.details.status, thrown.reason, thrown.storedOrder]).toEqual([
          409,
          "interest_order_superseded",
          stored,
        ]);
        expect(listener.judged.slice(1).map(({ status }) => status)).toEqual([409, 200]);
        expect((listener.judged[2]?.order ?? 0) > stored).toBe(true);
      });
    }

    test("one session's subscribes and unsubscribes go out one at a time, in call order, each under a number above the one before", async () => {
      const listener = fencedListener();
      const client = createEnvoyClient({ baseUrl: "http://listener", fetch: listener.fetch });
      await client.subscribe(naming([TOPIC, OTHER]));
      const release = listener.hold(1);

      const first = outcomeOf(client.unsubscribe(removing([TOPIC])));
      await settled("the first removal reaches the listener", listener.reached(1));
      const second = outcomeOf(client.subscribe(naming([OTHER, TOPIC])));
      const third = outcomeOf(client.unsubscribe(removing([OTHER])));
      await turn();
      const arrivedWhileHeld = listener.arrived();
      release();
      const outcomes = [
        await settled("the first removal ends", first),
        await settled("the subscribe ends", second),
        await settled("the second removal ends", third),
      ];

      expect({
        arrivedWhileHeld,
        outcomes,
        mostFlying: listener.mostFlying(SESSION),
        judged: shown(listener.judged),
        row: [...listener.row(SESSION).topics],
      }).toEqual({
        arrivedWhileHeld: 2,
        outcomes: ["resolved", "resolved", "resolved"],
        mostFlying: 1,
        judged: [
          [SUBSCRIBE_PATH, [TOPIC, OTHER], 200],
          [UNSUBSCRIBE_PATH, [TOPIC], 200],
          [SUBSCRIBE_PATH, [OTHER, TOPIC], 200],
          [UNSUBSCRIBE_PATH, [OTHER], 200],
        ],
        row: [TOPIC],
      });
      expect(rising(listener.judged.map(({ order }) => order))).toBe(true);
    });

    test("two clients of one process share a session's queue", async () => {
      const listener = fencedListener();
      const one = createEnvoyClient({ baseUrl: "http://listener", fetch: listener.fetch });
      const another = createEnvoyClient({ baseUrl: "http://listener", fetch: listener.fetch });
      const release = listener.hold(0);

      const held = outcomeOf(one.subscribe(naming([TOPIC, OTHER])));
      await settled("the subscribe reaches the listener", listener.reached(0));
      const queued = outcomeOf(another.unsubscribe(removing([OTHER])));
      await turn();
      const arrivedWhileHeld = listener.arrived();
      release();

      expect({
        arrivedWhileHeld,
        held: await settled("the subscribe ends", held),
        queued: await settled("the removal ends", queued),
        judged: shown(listener.judged),
      }).toEqual({
        arrivedWhileHeld: 1,
        held: "resolved",
        queued: "resolved",
        judged: [
          [SUBSCRIBE_PATH, [TOPIC, OTHER], 200],
          [UNSUBSCRIBE_PATH, [OTHER], 200],
        ],
      });
    });

    test("two clients with interest scopes of their own send one session's calls in queues of their own, each under a number its own scope draws", async () => {
      const listener = fencedListener();
      const ahead = createEnvoyClient({
        baseUrl: "http://listener",
        fetch: listener.fetch,
        interestScope: createInterestScope(() => 5_000),
      });
      const behind = createEnvoyClient({
        baseUrl: "http://listener",
        fetch: listener.fetch,
        interestScope: createInterestScope(() => 1_000),
      });
      const release = listener.hold(0);

      const held = outcomeOf(ahead.subscribe(naming([TOPIC, OTHER])));
      await settled("the subscribe reaches the listener", listener.reached(0));
      const apart = outcomeOf(behind.subscribe(naming([TOPIC, OTHER])));
      await turn();
      const arrivedWhileHeld = listener.arrived();
      release();

      expect({
        arrivedWhileHeld,
        held: await settled("the held subscribe ends", held),
        apart: await settled("the other scope's subscribe ends", apart),
        judged: listener.judged.map(({ path, order, status }) => [path, order, status]),
      }).toEqual({
        arrivedWhileHeld: 2,
        held: "resolved",
        apart: "resolved",
        judged: [
          [SUBSCRIBE_PATH, 1_000_000, 200],
          [SUBSCRIBE_PATH, 5_000_000, 200],
        ],
      });
    });

    test("clients with no interest scope keep sharing the process's queue and numbers, which a client of its own scope does not raise", async () => {
      const listener = fencedListener();
      const own = createEnvoyClient({
        baseUrl: "http://listener",
        fetch: listener.fetch,
        interestScope: createInterestScope(() => 9_000_000_000_000),
      });
      const one = createEnvoyClient({ baseUrl: "http://listener", fetch: listener.fetch });
      const another = createEnvoyClient({ baseUrl: "http://listener", fetch: listener.fetch });
      await own.subscribe(naming([TOPIC], { sessionID: "ses_other" }));
      const clockBefore = Date.now() * 1000;
      const release = listener.hold(1);

      const held = outcomeOf(one.subscribe(naming([TOPIC, OTHER])));
      await settled("the subscribe reaches the listener", listener.reached(1));
      const queued = outcomeOf(another.unsubscribe(removing([OTHER])));
      await turn();
      const arrivedWhileHeld = listener.arrived();
      release();
      const outcomes = [
        await settled("the subscribe ends", held),
        await settled("the removal ends", queued),
      ];
      const [scoped, first = 0, second = 0] = listener.judged.map(({ order }) => order);

      expect({ arrivedWhileHeld, outcomes, scoped, judged: shown(listener.judged) }).toEqual({
        arrivedWhileHeld: 2,
        outcomes: ["resolved", "resolved"],
        scoped: 9_000_000_000_000_000,
        judged: [
          [SUBSCRIBE_PATH, [TOPIC], 200],
          [SUBSCRIBE_PATH, [TOPIC, OTHER], 200],
          [UNSUBSCRIBE_PATH, [OTHER], 200],
        ],
      });
      expect({
        fromTheClock: first >= clockBefore,
        belowTheOtherScope: first < 9_000_000_000_000_000,
        rising: second > first,
      }).toEqual({ fromTheClock: true, belowTheOtherScope: true, rising: true });
    });

    test("a refusal raises the next number of the refused client's own scope and of no other", async () => {
      const listener = fencedListener();
      listener.row(SESSION).order = 2_000_000;
      const lagging = createEnvoyClient({
        baseUrl: "http://listener",
        fetch: listener.fetch,
        interestScope: createInterestScope(() => 1_000),
      });
      const bystander = createEnvoyClient({
        baseUrl: "http://listener",
        fetch: listener.fetch,
        interestScope: createInterestScope(() => 1_000),
      });

      const refused = await outcomeOf(lagging.unsubscribe(removing([TOPIC])));
      const next = await outcomeOf(lagging.unsubscribe(removing([TOPIC])));
      const elsewhere = await outcomeOf(
        bystander.subscribe(naming([TOPIC], { sessionID: "ses_other" }))
      );

      expect({
        refused,
        next,
        elsewhere,
        judged: listener.judged.map(({ path, order, status }) => [path, order, status]),
      }).toEqual({
        refused: expect.stringMatching(/^threw EnvoyApiError/),
        next: "resolved",
        elsewhere: "resolved",
        judged: [
          [UNSUBSCRIBE_PATH, 1_000_000, 409],
          [UNSUBSCRIBE_PATH, 2_000_001, 200],
          [SUBSCRIBE_PATH, 1_000_000, 200],
        ],
      });
    });

    test("a heartbeat of one client after another client of the process unsubscribed in its session draws a new number, and lands", async () => {
      const listener = fencedListener();
      const one = createEnvoyClient({ baseUrl: "http://listener", fetch: listener.fetch });
      const another = createEnvoyClient({ baseUrl: "http://listener", fetch: listener.fetch });

      await one.subscribe(naming([TOPIC, OTHER]));
      await another.unsubscribe(removing([OTHER]));
      const heartbeat = await outcomeOf(one.subscribe(naming([TOPIC, OTHER])));

      expect({
        heartbeat,
        judged: shown(listener.judged),
        row: [...listener.row(SESSION).topics],
      }).toEqual({
        heartbeat: "resolved",
        judged: [
          [SUBSCRIBE_PATH, [TOPIC, OTHER], 200],
          [UNSUBSCRIBE_PATH, [OTHER], 200],
          [SUBSCRIBE_PATH, [TOPIC, OTHER], 200],
        ],
        row: [TOPIC, OTHER],
      });
    });

    test("a call of another session does not wait for this session's call in flight", async () => {
      const listener = fencedListener();
      const client = createEnvoyClient({ baseUrl: "http://listener", fetch: listener.fetch });
      const release = listener.hold(0);

      const held = outcomeOf(client.subscribe(naming([TOPIC])));
      await settled("the subscribe reaches the listener", listener.reached(0));
      const other = await settled(
        "the other session's subscribe ends while this session's is unanswered",
        outcomeOf(client.subscribe(naming([TOPIC], { sessionID: "ses_other" })))
      );
      release();

      expect({ other, held: await settled("the subscribe ends", held) }).toEqual({
        other: "resolved",
        held: "resolved",
      });
    });

    test("a read of the session's interest takes no queue", async () => {
      const listener = fencedListener();
      const client = createEnvoyClient({ baseUrl: "http://listener", fetch: listener.fetch });
      const release = listener.hold(0);

      const held = outcomeOf(client.subscribe(naming([TOPIC])));
      await settled("the subscribe reaches the listener", listener.reached(0));
      const read = await settled(
        "the read ends while the subscribe is unanswered",
        client.getInterest(SESSION)
      );
      release();

      expect({ read: read.session_id, held: await settled("the subscribe ends", held) }).toEqual({
        read: SESSION,
        held: "resolved",
      });
    });

    test("a call still queued when the stop begins leaves the queue unsent", async () => {
      let stopping = false;
      const listener = fencedListener();
      const client = createEnvoyClient({
        baseUrl: "http://listener",
        fetch: listener.fetch,
        stopping: () => stopping,
      });
      await client.subscribe(naming([TOPIC]));
      const release = listener.hold(1);

      const head = outcomeOf(client.subscribe(naming([TOPIC, OTHER])));
      await settled("the heartbeat reaches the listener", listener.reached(1));
      const queued = outcomeOf(client.unsubscribe(removing([TOPIC])));
      await turn();
      stopping = true;
      release();

      expect({
        head: await settled("the heartbeat ends", head),
        queued: await settled("the removal ends", queued),
        arrived: listener.arrived(),
      }).toEqual({
        head: "resolved",
        queued: expect.stringMatching(/^threw EnvoyStoppingError/),
        arrived: 2,
      });
    });

    test("a call fenced by the time it reaches the head of the queue leaves it unsent, and the call behind it goes", async () => {
      let fenced = false;
      const listener = fencedListener();
      const client = createEnvoyClient({ baseUrl: "http://listener", fetch: listener.fetch });
      await client.subscribe(naming([TOPIC]));
      const release = listener.hold(1);

      const head = outcomeOf(client.subscribe(naming([TOPIC, OTHER])));
      await settled("the heartbeat reaches the listener", listener.reached(1));
      const queued = outcomeOf(
        client.subscribe(naming([TOPIC, OTHER, THIRD], { fenced: () => fenced }))
      );
      const behind = outcomeOf(client.unsubscribe(removing([OTHER])));
      await turn();
      fenced = true;
      release();

      expect({
        head: await settled("the heartbeat ends", head),
        queued: await settled("the fenced subscribe ends", queued),
        behind: await settled("the removal ends", behind),
        judged: shown(listener.judged),
        row: [...listener.row(SESSION).topics],
      }).toEqual({
        head: "resolved",
        queued: expect.stringMatching(/^threw EnvoyStoppingError/),
        behind: "resolved",
        judged: [
          [SUBSCRIBE_PATH, [TOPIC], 200],
          [SUBSCRIBE_PATH, [TOPIC, OTHER], 200],
          [UNSUBSCRIBE_PATH, [OTHER], 200],
        ],
        row: [TOPIC],
      });
    });

    test("a call that waits in the queue past its deadline leaves it unsent, and the wait counts toward the deadline of a call that leaves it in time", async () => {
      jest.useFakeTimers();
      const sent: { readonly topics: readonly string[]; readonly signal: AbortSignal }[] = [];
      const headAnswer = Promise.withResolvers<Response>();
      const client = createEnvoyClient({
        baseUrl: "http://listener",
        timeoutMs: 1_000,
        retry: false,
        fetch: async (_input, init) => {
          const signal = init?.signal;
          if (signal === undefined || signal === null) throw new Error("no deadline was set");
          const { topics } = JSON.parse(String(init?.body)) as { topics: string[] };
          sent.push({ topics, signal });
          if (sent.length === 1) return headAnswer.promise;
          const aborted = Promise.withResolvers<never>();
          signal.addEventListener("abort", () => aborted.reject(signal.reason), { once: true });
          return aborted.promise;
        },
      });
      const ends: Record<string, string> = {};
      const end = (name: string, call: Promise<unknown>) =>
        void outcomeOf(call).then((outcome) => {
          ends[name] = outcome;
        });

      end("head", client.subscribe(naming([TOPIC, OTHER])));
      await turnsUntil("the subscribe reaches the listener", () => sent.length === 1);
      end("late", client.unsubscribe(removing([TOPIC])));
      jest.advanceTimersByTime(999);
      await turn();
      expect({ sent: sent.length, ends }).toEqual({ sent: 1, ends: {} });
      jest.advanceTimersByTime(1);
      await turnsUntil("the removal still queued at its deadline ends", () => "late" in ends);
      expect({ sent: sent.length, late: ends.late }).toEqual({
        sent: 1,
        late: expect.stringMatching(/^threw EnvoyUnreachedError/),
      });

      end("inTime", client.unsubscribe(removing([OTHER])));
      jest.advanceTimersByTime(600);
      headAnswer.resolve(jsonResponse(SUBSCRIBED));
      await turnsUntil("the removal behind the subscribe is sent", () => sent.length === 2);
      jest.advanceTimersByTime(399);
      await turn();
      expect(sent[1]?.signal.aborted).toBe(false);
      jest.advanceTimersByTime(1);
      await turnsUntil(
        "the removal sent with what was left of its deadline ends",
        () => "inTime" in ends
      );

      expect({ topics: sent[1]?.topics, aborted: sent[1]?.signal.aborted, ends }).toEqual({
        topics: [OTHER],
        aborted: true,
        ends: {
          head: "resolved",
          late: expect.stringMatching(/^threw EnvoyUnreachedError/),
          inTime: expect.stringMatching(/^threw EnvoyUnansweredError/),
        },
      });
    });

    test("a call let out of the queue only after its deadline has passed is not sent, and throws EnvoyUnreachedError", async () => {
      const monotonicNow = performance.now();
      const clock = jest.spyOn(performance, "now").mockReturnValue(monotonicNow);
      try {
        const listener = fencedListener();
        const client = createEnvoyClient({
          baseUrl: "http://listener",
          fetch: listener.fetch,
          timeoutMs: 20,
          retry: false,
        });
        const release = listener.hold(0);

        const head = outcomeOf(client.subscribe(naming([TOPIC, OTHER])));
        await settled("the subscribe reaches the listener", listener.reached(0));
        const late = outcomeOf(client.unsubscribe(removing([OTHER])));
        await turn();
        clock.mockReturnValue(monotonicNow + 40);
        release();

        expect({
          head: await settled("the subscribe ends", head),
          late: await settled("the removal ends", late),
          arrived: listener.arrived(),
        }).toEqual({
          head: "resolved",
          late: expect.stringMatching(/^threw EnvoyUnreachedError/),
          arrived: 1,
        });
      } finally {
        clock.mockRestore();
      }
    });

    for (const first of ["subscribe", "unsubscribe"] as const) {
      test(`after a restart on a host whose clock is behind, a first call (${first}) refused 409 is thrown, the call queued behind it lands above the stored order, and that newer call's intent ends in the row`, async () => {
        const listener = fencedListener({ topics: [TOPIC], ahead: HOUR });
        const client = createEnvoyClient({ baseUrl: "http://listener", fetch: listener.fetch });
        const release = listener.hold(0);

        const refused = outcomeOf(
          first === "subscribe"
            ? client.subscribe(naming([TOPIC]))
            : client.unsubscribe(removing([TOPIC]))
        );
        await settled("the first call reaches the listener", listener.reached(0));
        const queued = outcomeOf(
          first === "subscribe"
            ? client.unsubscribe(removing([TOPIC]))
            : client.subscribe(naming([TOPIC]))
        );
        await turn();
        release();

        expect({
          refused: await settled("the first call ends", refused),
          queued: await settled("the queued call ends", queued),
          judged: shown(listener.judged),
          row: [...listener.row(SESSION).topics],
        }).toEqual({
          refused: expect.stringMatching(/^threw EnvoyApiError/),
          queued: "resolved",
          judged:
            first === "subscribe"
              ? [
                  [SUBSCRIBE_PATH, [TOPIC], 409],
                  [UNSUBSCRIBE_PATH, [TOPIC], 200],
                ]
              : [
                  [UNSUBSCRIBE_PATH, [TOPIC], 409],
                  [SUBSCRIBE_PATH, [TOPIC], 200],
                ],
          row: first === "subscribe" ? [] : [TOPIC],
        });
      });
    }

    test("at the stop, one hand-back naming both lanes skips a busy queue: it lands while the heartbeat is unanswered and frees both claims, and the heartbeat landing after it is refused", async () => {
      let stopping = false;
      const listener = fencedListener({ claimed: [LANE, OTHER_LANE] });
      const client = createEnvoyClient({
        baseUrl: "http://listener",
        fetch: listener.fetch,
        stopping: () => stopping,
      });
      const holding = naming([TOPIC, LANE, OTHER_LANE], { clientInstanceID: PROCESS });
      await client.subscribe(holding);
      const releaseHeartbeat = listener.hold(1);

      const heartbeat = outcomeOf(client.subscribe(holding));
      await settled("the heartbeat reaches the listener", listener.reached(1));
      stopping = true;
      const handBack = await settled(
        "the hand-back ends while the heartbeat is unanswered",
        outcomeOf(stopHandBack(client)(removing([LANE, OTHER_LANE], { clientInstanceID: PROCESS })))
      );
      const atHandBack = {
        row: [...listener.row(SESSION).topics],
        claims: [...listener.row(SESSION).claims.keys()],
      };
      releaseHeartbeat();

      expect({
        handBack,
        atHandBack,
        heartbeat: await settled("the heartbeat ends", heartbeat),
        judged: shown(listener.judged.slice(1)),
        row: [...listener.row(SESSION).topics],
      }).toEqual({
        handBack: "resolved",
        atHandBack: { row: [TOPIC], claims: [] },
        heartbeat: expect.stringMatching(/^threw EnvoyApiError/),
        judged: [
          [UNSUBSCRIBE_PATH, [LANE, OTHER_LANE], 200],
          [SUBSCRIBE_PATH, [TOPIC, LANE, OTHER_LANE], 409],
        ],
        row: [TOPIC],
      });
    });

    test("a call queued behind one the listener answers 503 twice goes after that call's retry gives up, under a higher number", async () => {
      const listener = fencedListener();
      const client = createEnvoyClient({
        baseUrl: "http://listener",
        fetch: listener.fetch,
        retryDelayMs: 0,
      });
      await client.subscribe(naming([TOPIC, OTHER]));
      listener.unavailable(2);

      const head = outcomeOf(client.subscribe(naming([TOPIC, OTHER, LANE])));
      await settled("the subscribe reaches the listener", listener.reached(1));
      const queued = outcomeOf(client.unsubscribe(removing([OTHER])));

      expect({
        head: await settled("the subscribe ends", head),
        queued: await settled("the removal ends", queued),
        judged: shown(listener.judged.slice(1)),
      }).toEqual({
        head: expect.stringMatching(/^threw EnvoyApiError/),
        queued: "resolved",
        judged: [
          [SUBSCRIBE_PATH, [TOPIC, OTHER, LANE], 503],
          [SUBSCRIBE_PATH, [TOPIC, OTHER, LANE], 503],
          [UNSUBSCRIBE_PATH, [OTHER], 200],
        ],
      });
      expect((listener.judged[3]?.order ?? 0) > (listener.judged[2]?.order ?? Infinity)).toBe(true);
    });

    test("a 409 naming the number below 2^53-1 lets the next call draw 2^53-1, and once a 409 names 2^53-1 the next call is not sent", async () => {
      const transport = new URL("../transport.ts", import.meta.url).pathname;
      const probe = `
        import { createEnvoyClient } from ${JSON.stringify(transport)};
        const orders = [];
        const client = createEnvoyClient({
          baseUrl: "http://listener",
          fetch: async (_input, init) => {
            orders.push(JSON.parse(String(init?.body)).interest_order);
            return Response.json(
              { error: "stored", reason: "interest_order_superseded", stored_order: Math.min(9007199254740989 + orders.length, 9007199254740991) },
              { status: 409 }
            );
          },
        });
        const removal = { sessionID: "ses_bound", topics: ["notifications.team.bound"] };
        const outcomes = [];
        for (let call = 0; call < 3; call += 1) {
          outcomes.push(
            await client.unsubscribe(removal).then(
              () => "resolved",
              (error) => error.name + ": " + error.message
            )
          );
        }
        console.log(JSON.stringify({ orders: orders.slice(1), last: outcomes[2] }));
      `;
      const child = Bun.spawn([process.execPath, "-e", probe], {
        env: { ...process.env, ...bunCacheOff },
        stdout: "pipe",
        stderr: "pipe",
      });
      const [stdout, stderr, code] = await settled(
        "the probe process's exit and its whole output",
        Promise.all([
          new Response(child.stdout).text(),
          new Response(child.stderr).text(),
          child.exited,
        ])
      );

      expect({ code, stderr, sent: JSON.parse(stdout) }).toEqual({
        code: 0,
        stderr: "",
        sent: {
          orders: [9007199254740991],
          last: expect.stringMatching(/^Error: POST \S+\/v1\/interests\/unsubscribe was not sent/),
        },
      });
    });

    test("registerWithRelay drops no followed topic and tells no outage for a superseded registration", async () => {
      const dropped: (readonly string[])[] = [];
      const unfollowed: string[][] = [];
      const told: InboundOutageKind[] = [];
      const client = createEnvoyClient({
        baseUrl: "http://listener",
        fetch: async (_input, init) => superseded(orderIn(JSON.parse(String(init?.body)))),
      });

      const registered = registerWithRelay({
        counts: () => true,
        relay: {
          setFollowed: () => undefined,
          unfollow: (topics) => {
            unfollowed.push([...topics]);
          },
          registration: () => DELIVERY_REQUEST,
        },
        ownAgentSubject: "notifications.agent.ses_sender",
        followed: () => [TOPIC],
        outage: inboundUnavailable(({ kind }) => told.push(kind), {
          now: () => 0,
          firstOpenBoundMs: 0,
        }),
        send: (topics, delivery) => client.subscribe({ ...SUBSCRIPTION, topics, delivery }),
        answered: () => undefined,
        drop: (topics) => {
          dropped.push(topics);
        },
        log: () => undefined,
      });

      await expect(registered).rejects.toBeInstanceOf(EnvoyApiError);
      expect({ dropped, unfollowed, told }).toEqual({ dropped: [], unfollowed: [], told: [] });
    });
  });

  test("gets one session interest using the listener response shape", async () => {
    const recorded = recordFetch([
      jsonResponse({
        session_id: "ses_sender",
        machine_id: "host-a",
        dir: "/work",
        topics: ["notifications.agent.ses_sender"],
        updated_at: 42,
      }),
    ]);
    const client = createEnvoyClient({ baseUrl: "http://listener", fetch: recorded.fetch });

    const interest = await client.getInterest("ses_sender");

    expect(interest).toEqual({
      session_id: "ses_sender",
      machine_id: "host-a",
      dir: "/work",
      topics: ["notifications.agent.ses_sender"],
      updated_at: 42,
    });
    expect(recorded.requests[0]?.url).toBe("http://listener/v1/interests/ses_sender");
  });

  test("sends a failed request once more by default, and only once with retry false", async () => {
    const down = () => new Response("down", { status: 503 });
    for (const [retry, sent] of [
      [undefined, 2],
      [false, 1],
    ] as const) {
      const recorded = recordFetch([down(), down()]);
      const client = createEnvoyClient({
        baseUrl: "http://listener",
        fetch: recorded.fetch,
        ...(retry === undefined ? {} : { retry }),
      });
      await expect(client.getInterest("ses_sender")).rejects.toThrow("failed with 503");
      expect([retry, recorded.requests.length]).toEqual([retry, sent]);
    }
  });

  test("a listener call answered with an outage is sent once more, but a 429 is one request", async () => {
    const sent: Record<number, number> = {};
    for (const status of [408, 429, 500, 501, 503]) {
      const recorded = recordFetch(
        Array.from({ length: 2 }, () => Response.json({ error: `answered ${status}` }, { status }))
      );
      const client = createEnvoyClient({ baseUrl: "http://listener", fetch: recorded.fetch });
      await expect(client.getInterest("ses_sender")).rejects.toThrow(`answered ${status}`);
      sent[status] = recorded.requests.length;
    }
    expect(sent).toEqual({ 408: 2, 429: 1, 500: 2, 501: 2, 503: 2 });
  });

  test("sends a direct message and parses the listener envelope", async () => {
    const recorded = recordFetch([
      jsonResponse({
        event_id: "event-1",
        source: "agent",
        source_event_id: "agent.ses_sender.event-1",
        source_session: "ses_sender",
        topic: "notifications.agent.ses_target",
        dedupe_key: "agent.ses_target.event-1",
        issued_at: 1,
        payload_summary: "hello",
        trace_id: "trace-1",
        recipient: "ses_target",
      }),
    ]);
    const client = createEnvoyClient({ baseUrl: "http://listener", fetch: recorded.fetch });

    const result = delivered(
      await client.send({
        sourceSessionID: "ses_sender",
        targetSessionID: "ses_target",
        message: "hello",
      })
    );

    expect(result.envelope.topic).toBe("notifications.agent.ses_target");
    expect(result.recipient).toBe("ses_target");
    expect(result.confirmed).toBe(true);

    expect(await recorded.requests[0]?.json()).toMatchObject({
      source: "agent",
      source_session: "ses_sender",
      target_session: "ses_target",
      message: "hello",
      idempotency_key: expect.any(String),
    });
  });

  test("returns the requested recipient when a legacy listener omits it", async () => {
    const recorded = recordFetch([
      jsonResponse({
        event_id: "event-legacy",
        source: "agent",
        source_event_id: "agent.ses_sender.event-legacy",
        source_session: "ses_sender",
        topic: "notifications.agent.ses_target",
        dedupe_key: "agent.ses_target.event-legacy",
        issued_at: 1,
        payload_summary: "hello",
        trace_id: "trace-legacy",
      }),
    ]);
    const client = createEnvoyClient({ baseUrl: "http://listener", fetch: recorded.fetch });

    const result = await client.send({
      sourceSessionID: "ses_sender",
      targetSessionID: "ses_target",
      message: "hello",
    });

    expect(result).toMatchObject({
      envelope: { event_id: "event-legacy" },
      recipient: "ses_target",
      confirmed: false,
    });
  });

  test("a send or a publish whose key another sender's message holds reads as key taken, not as a delivery", async () => {
    const taken = {
      event_id: "event-alice",
      source: "",
      source_event_id: "",
      topic: "notifications.agent.ses_target",
      dedupe_key: "agent.ses_target.key",
      issued_at: 7,
      payload_summary: "",
      trace_id: "",
      duplicate: true,
    };
    expect(() => EnvelopeSchema.parse(taken)).toThrow();
    const whole = {
      ...taken,
      source: "agent",
      source_event_id: "agent.ses_sender.event-alice",
      payload_summary: "hello",
      trace_id: "trace-alice",
    };
    const recorded = recordFetch([
      jsonResponse({
        ...taken,
        recipient: "ses_target",
        recipient_state: "live",
        state: "connected",
      }),
      jsonResponse(taken),
      new Response(
        JSON.stringify({ ...taken, kept: true, kept_reason: "unclaimed", kept_until: 9 }),
        { status: 202, headers: { "Content-Type": "application/json" } }
      ),
      jsonResponse({ ...whole, recipient: "ses_target" }),
    ]);
    const client = createEnvoyClient({ baseUrl: "http://listener", fetch: recorded.fetch });
    const keyTaken: KeyTakenResult = {
      keyTaken: { eventId: "event-alice", topic: "notifications.agent.ses_target", issuedAt: 7 },
      delivered: false,
    };

    expect(
      await client.send({
        sourceSessionID: "ses_bob",
        targetSessionID: "ses_target",
        message: "hi",
      })
    ).toEqual(keyTaken);
    expect(
      await client.publish({
        sourceSessionID: "ses_bob",
        topic: "notifications.team.x",
        message: "hi",
      })
    ).toEqual(keyTaken);
    expect(
      await client.publish({
        sourceSessionID: "ses_bob",
        topic: "notifications.role.r",
        message: "hi",
      })
    ).toEqual(keyTaken);
    const repeat = delivered(
      await client.send({
        sourceSessionID: "ses_sender",
        targetSessionID: "ses_target",
        message: "hi",
      })
    );
    expect(repeat).toMatchObject({ duplicate: true, envelope: { event_id: "event-alice" } });
  });

  test("a send or a publish that names its session says it reads the key-taken answer, and one that names none does not", async () => {
    const whole = {
      event_id: "event-own",
      source: "agent",
      source_event_id: "agent.ses_sender.event-own",
      topic: "notifications.agent.ses_target",
      dedupe_key: "agent.ses_target.key",
      issued_at: 7,
      payload_summary: "hello",
      trace_id: "trace-own",
      recipient: "ses_target",
    };
    const recorded = recordFetch([
      jsonResponse(whole),
      jsonResponse(whole),
      jsonResponse(whole),
      jsonResponse(whole),
    ]);
    const client = createEnvoyClient({ baseUrl: "http://listener", fetch: recorded.fetch });

    await client.send({
      sourceSessionID: "ses_sender",
      targetSessionID: "ses_target",
      message: "hi",
    });
    await client.publish({
      sourceSessionID: "ses_sender",
      topic: "notifications.team.x",
      message: "hi",
    });
    await client.send({ sourceSessionID: "", targetSessionID: "ses_target", message: "hi" });
    await client.publish({ sourceSessionID: "", topic: "notifications.team.x", message: "hi" });

    expect(recorded.requests.map((request) => request.headers.get("Envoy-Reads"))).toEqual([
      "key-taken",
      "key-taken",
      null,
      null,
    ]);
  });

  test("a send reads the target's state", async () => {
    const envelope = {
      event_id: "event-stopped",
      source: "agent",
      source_event_id: "agent.ses_sender.event-stopped",
      source_session: "ses_sender",
      topic: "notifications.agent.ses_target",
      dedupe_key: "agent.ses_target.event-stopped",
      issued_at: 1,
      payload_summary: "hello",
      trace_id: "trace-stopped",
      recipient: "ses_target",
    };
    const recorded = recordFetch([
      jsonResponse({
        ...envelope,
        recipient_state: "gone",
        state: "stopped",
        last_seen: 1_762_075_200_000,
      }),
      jsonResponse({ ...envelope, recipient_state: "live", state: "connected" }),
    ]);
    const client = createEnvoyClient({ baseUrl: "http://listener", fetch: recorded.fetch });

    const stopped = delivered(
      await client.send({
        sourceSessionID: "ses_sender",
        targetSessionID: "ses_target",
        message: "hello",
      })
    );
    const connected = delivered(
      await client.send({
        sourceSessionID: "ses_sender",
        targetSessionID: "ses_target",
        message: "hello",
      })
    );

    expect(stopped).toMatchObject({
      recipientState: "gone",
      state: "stopped",
      lastSeen: 1_762_075_200_000,
    });
    expect(connected.recipientState).toBe("live");
    expect(connected.state).toBe("connected");
    expect(connected.lastSeen).toBeUndefined();
  });

  test("a send to a target with no conversation receiver reads no_receiver and no registry state", async () => {
    const recorded = recordFetch([
      jsonResponse({
        event_id: "event-no-receiver",
        source: "agent",
        source_event_id: "agent.ses_sender.event-no-receiver",
        source_session: "ses_sender",
        topic: "notifications.agent.ses_terminal",
        dedupe_key: "agent.ses_terminal.event-no-receiver",
        issued_at: 1,
        payload_summary: "hello",
        trace_id: "trace-no-receiver",
        recipient: "ses_terminal",
        state: "no_receiver",
        last_seen: 1_762_075_200_000,
      }),
    ]);
    const client = createEnvoyClient({ baseUrl: "http://listener", fetch: recorded.fetch });

    const result = delivered(
      await client.send({
        sourceSessionID: "ses_sender",
        targetSessionID: "ses_terminal",
        message: "hello",
      })
    );

    expect(result.state).toBe("no_receiver");
    expect(result.recipientState).toBeUndefined();
    expect("recipientState" in result).toBe(false);
    expect(result).toMatchObject({
      recipient: "ses_terminal",
      confirmed: true,
      lastSeen: 1_762_075_200_000,
      duplicate: false,
    });
  });

  test("a send a listener of an earlier release answers no state for reads as connected", async () => {
    const recorded = recordFetch([
      jsonResponse({
        event_id: "event-stateless",
        source: "agent",
        source_event_id: "agent.ses_sender.event-stateless",
        source_session: "ses_sender",
        topic: "notifications.agent.ses_target",
        dedupe_key: "agent.ses_target.event-stateless",
        issued_at: 1,
        payload_summary: "hello",
        trace_id: "trace-stateless",
        recipient: "ses_target",
      }),
    ]);
    const client = createEnvoyClient({ baseUrl: "http://listener", fetch: recorded.fetch });

    const result = delivered(
      await client.send({
        sourceSessionID: "ses_sender",
        targetSessionID: "ses_target",
        message: "hello",
      })
    );

    expect(result.state).toBe("connected");
    expect(result.lastSeen).toBeUndefined();
  });

  test("a publish carries the listener's recipient counts, a count of none included", async () => {
    const envelope = {
      event_id: "event-counted",
      source: "agent",
      source_event_id: "agent.ses_sender.event-counted",
      source_session: "ses_sender",
      topic: "notifications.team.deploy-squad.all",
      dedupe_key: "agent.team.event-counted",
      issued_at: 2,
      payload_summary: "broadcast",
      trace_id: "trace-counted",
    };
    const recorded = recordFetch([
      jsonResponse({ ...envelope, recipients: 3, recipients_connected: 2 }),
      jsonResponse({ ...envelope, recipients: 0, recipients_connected: 0 }),
      jsonResponse(envelope),
    ]);
    const client = createEnvoyClient({ baseUrl: "http://listener", fetch: recorded.fetch });
    const publish = async () =>
      delivered(
        await client.publish({
          sourceSessionID: "ses_sender",
          topic: "notifications.team.deploy-squad.all",
          message: "broadcast",
        })
      );

    expect(await publish()).toMatchObject({ recipients: 3, recipientsConnected: 2 });
    expect(await publish()).toMatchObject({ recipients: 0, recipientsConnected: 0 });
    const uncounted = await publish();
    expect(uncounted.recipients).toBeUndefined();
    expect(uncounted.recipientsConnected).toBeUndefined();
  });

  test("sends a human direct message without a source session", async () => {
    const recorded = recordFetch([
      jsonResponse({
        event_id: "event-human",
        source: "human",
        source_event_id: "human.event-1",
        topic: "notifications.agent.ses_target",
        dedupe_key: "agent.ses_target.human-event-1",
        issued_at: 1,
        payload_summary: "hello",
        trace_id: "trace-human",
        recipient: "ses_target",
      }),
    ]);
    const client = createEnvoyClient({ baseUrl: "http://listener", fetch: recorded.fetch });

    await client.send({
      source: "human",
      targetSessionID: "ses_target",
      message: "hello",
    });

    expect(await recorded.requests[0]?.json()).toMatchObject({
      source: "human",
      target_session: "ses_target",
      message: "hello",
      idempotency_key: expect.any(String),
    });
  });

  test("omits an empty source session from a send and a publish", async () => {
    const envelope = {
      event_id: "event-sourceless",
      source: "agent",
      source_event_id: "agent.event-sourceless",
      topic: "notifications.agent.ses_target",
      dedupe_key: "agent.ses_target.event-sourceless",
      issued_at: 1,
      payload_summary: "hello",
      trace_id: "trace-sourceless",
    };
    const recorded = recordFetch([jsonResponse(envelope), jsonResponse(envelope)]);
    const client = createEnvoyClient({ baseUrl: "http://listener", fetch: recorded.fetch });

    await client.send({ sourceSessionID: "", targetSessionID: "ses_target", message: "hello" });
    await client.publish({
      sourceSessionID: "",
      topic: "notifications.role.controller",
      message: "broadcast",
    });

    expect(await recorded.requests[0]?.json()).not.toHaveProperty("source_session");
    expect(await recorded.requests[1]?.json()).not.toHaveProperty("source_session");
  });

  test("publishes a broadcast using the listener request shape", async () => {
    const recorded = recordFetch([
      jsonResponse({
        event_id: "event-2",
        source: "agent",
        source_event_id: "agent.ses_sender.event-2",
        source_session: "ses_sender",
        topic: "notifications.role.controller",
        dedupe_key: "agent.controller.event-2",
        issued_at: 2,
        payload_summary: "broadcast",
        trace_id: "trace-2",
      }),
    ]);
    const client = createEnvoyClient({ baseUrl: "http://listener", fetch: recorded.fetch });

    const result = delivered(
      await client.publish({
        sourceSessionID: "ses_sender",
        topic: "notifications.role.controller",
        message: "broadcast",
        payload: `{"kind":"role-event"}`,
      })
    );
    expect(result).toMatchObject({ envelope: { event_id: "event-2" } });
    expect(result.holder).toBeUndefined();

    expect(await recorded.requests[0]?.json()).toMatchObject({
      source: "agent",
      source_session: "ses_sender",
      topic: "notifications.role.controller",
      message: "broadcast",
      payload: `{"kind":"role-event"}`,
      idempotency_key: expect.any(String),
    });
  });

  test("a role publish names its holder and that holder's state, and a topic publish names neither", async () => {
    const envelope = {
      event_id: "event-stored",
      source: "agent",
      source_event_id: "agent.ses_sender.event-stored",
      source_session: "ses_sender",
      topic: "notifications.team.deploy-squad.all",
      dedupe_key: "agent.team.event-stored",
      issued_at: 3,
      payload_summary: "broadcast",
      trace_id: "trace-3",
    };
    const recorded = recordFetch([
      jsonResponse({
        ...envelope,
        topic: "notifications.role.controller",
        holder: "ses_holder",
        holder_state: "live",
      }),
      jsonResponse(envelope),
    ]);
    const client = createEnvoyClient({ baseUrl: "http://listener", fetch: recorded.fetch });
    const publish = async (topic: string) =>
      delivered(
        await client.publish({ sourceSessionID: "ses_sender", topic, message: "broadcast" })
      );

    const role = await publish("notifications.role.controller");
    const taken = await publish("notifications.team.deploy-squad.all");

    expect(role.holder).toBe("ses_holder");
    expect(role.holderState).toBe("live");
    expect(taken.holder).toBeUndefined();
    expect(taken.holderState).toBeUndefined();
  });

  test("reads a 202 kept answer as a published message the listener holds for the role's next holder", async () => {
    const keptBody = (role: string, fields: Record<string, unknown>) =>
      new Response(
        JSON.stringify({
          event_id: `event-${role}`,
          source: "agent",
          source_event_id: `agent.ses_sender.event-${role}`,
          source_session: "ses_sender",
          topic: `notifications.role.${role}`,
          dedupe_key: `agent.${role}.event-kept`,
          issued_at: 3,
          payload_summary: "the worker is stalled",
          trace_id: "trace-kept",
          kept: true,
          ...fields,
        }),
        { status: 202, headers: { "Content-Type": "application/json" } }
      );
    const recorded = recordFetch([
      keptBody("legion-architect", { kept_reason: "unclaimed", kept_until: 1_793_003_600_000 }),
      keptBody("reviewer", {
        kept_reason: "holder_lapsed",
        kept_until: 1_793_003_600_000,
        holder: "ses_reviewer",
        holder_state: "gone",
        last_seen: 0,
      }),
    ]);
    const client = createEnvoyClient({ baseUrl: "http://listener", fetch: recorded.fetch });
    const publish = async (role: string) =>
      delivered(
        await client.publish({
          sourceSessionID: "ses_sender",
          topic: `notifications.role.${role}`,
          message: "the worker is stalled",
        })
      );

    const result = await publish("legion-architect");
    expect(result.kept).toBe(true);
    expect(result.keptReason).toBe("unclaimed");
    expect(result.keptUntil).toBe(1_793_003_600_000);
    expect(result.envelope.event_id).toBe("event-legion-architect");

    const lapsed = await publish("reviewer");
    expect(lapsed).toMatchObject({
      kept: true,
      keptReason: "holder_lapsed",
      keptUntil: 1_793_003_600_000,
      holder: "ses_reviewer",
      holderState: "gone",
    });
    expect(lapsed).not.toHaveProperty("lastSeen");
  });

  test("sends keep on the wire only when the caller asked for it, and still throws the listener's 404", async () => {
    const refused = () =>
      new Response(
        JSON.stringify({ error: "no holder for role legion-architect", reason: "unclaimed" }),
        {
          status: 404,
          headers: { "Content-Type": "application/json" },
        }
      );
    const accepted = jsonResponse({
      event_id: "event-delivered",
      source: "agent",
      source_event_id: "agent.ses_sender.event-delivered",
      source_session: "ses_sender",
      topic: "notifications.role.legion-architect",
      dedupe_key: "agent.legion-architect.event-delivered",
      issued_at: 4,
      payload_summary: "ping",
      trace_id: "trace-delivered",
      holder: "ses_architect",
    });
    const recorded = recordFetch([accepted, refused()]);
    const client = createEnvoyClient({ baseUrl: "http://listener", fetch: recorded.fetch });

    const plain = delivered(
      await client.publish({
        sourceSessionID: "ses_sender",
        topic: "notifications.role.legion-architect",
        message: "ping",
      })
    );
    expect(plain.kept).toBeUndefined();
    expect(plain.keptReason).toBeUndefined();
    expect(await recorded.requests[0]?.json()).not.toHaveProperty("keep");

    await expect(
      client.publish({
        sourceSessionID: "ses_sender",
        topic: "notifications.role.legion-architect",
        message: "ping",
        keep: false,
      })
    ).rejects.toThrow("no holder for role legion-architect");
    expect(await recorded.requests[1]?.json()).toMatchObject({ keep: false });
  });

  test("deletes a session registration", async () => {
    const recorded = recordFetch([new Response(null, { status: 200 })]);
    const client = createEnvoyClient({ baseUrl: "http://listener", fetch: recorded.fetch });

    await client.unregisterSession({ sessionID: "ses_closed" });

    expect(recorded.requests).toHaveLength(1);
    expect(recorded.requests[0]?.method).toBe("DELETE");
    expect(recorded.requests[0]?.url).toBe("http://listener/v1/sessions/ses_closed");
  });

  test("a deregistration with a client instance id sends it as an encoded query parameter", async () => {
    const recorded = recordFetch([
      Response.json({ deleted: true }, { status: 200 }),
      Response.json(
        { deleted: false, reason: "the registration belongs to another client instance" },
        { status: 200 }
      ),
    ]);
    const client = createEnvoyClient({ baseUrl: "http://listener", fetch: recorded.fetch });

    await client.unregisterSession({ sessionID: "ses_closed", clientInstanceID: "0f8c/2b 1a" });
    await client.unregisterSession({ sessionID: "ses_closed", clientInstanceID: "0f8c2b1a" });

    expect(recorded.requests[0]?.method).toBe("DELETE");
    expect(recorded.requests[0]?.url).toBe(
      "http://listener/v1/sessions/ses_closed?client_instance_id=0f8c%2F2b%201a"
    );
    expect(recorded.requests[1]?.url).toBe(
      "http://listener/v1/sessions/ses_closed?client_instance_id=0f8c2b1a"
    );
  });

  test("sets a role and returns the listener interest response", async () => {
    const recorded = recordFetch([
      jsonResponse({
        session_id: "ses_sender",
        machine_id: "host-a",
        dir: "/work",
        topics: ["notifications.role.controller"],
      }),
    ]);
    const client = createEnvoyClient({ baseUrl: "http://listener", fetch: recorded.fetch });

    const result = await client.setRole({ sessionID: "ses_sender", role: "controller" });

    expect(result).toEqual({
      claimed: true,
      interest: expect.objectContaining({ topics: ["notifications.role.controller"] }),
      warnings: [],
    });
    expect(await recorded.requests[0]?.json()).toEqual({
      session_id: "ses_sender",
      role: "controller",
    });
  });

  test("a conditional claim retries a lost answer without displacing a new holder", async () => {
    for (const takeover of [false, true]) {
      let holder = "";
      let calls = 0;
      const client = createEnvoyClient({
        baseUrl: "http://listener",
        fetch: async (input, init) => {
          const request = new Request(input, init);
          const body = (await request.json()) as {
            session_id: string;
            if_holder_session_id?: string;
          };
          const conditional = new URL(request.url).pathname === "/v1/roles/set-if-holder";
          calls++;
          if (conditional && holder && holder !== body.if_holder_session_id) {
            return Response.json({ error: "held", role: "controller", holder }, { status: 409 });
          }
          holder = body.session_id;
          if (calls <= 2) {
            if (takeover) holder = "ses_other";
            throw new Error("connection reset");
          }
          return Response.json({
            session_id: holder,
            machine_id: "host",
            dir: "/work",
            topics: [],
          });
        },
      });
      const result = await client.setRole({
        sessionID: "ses_worker",
        role: "controller",
        retryUnansweredConditionally: true,
      });
      expect(calls).toBe(takeover ? 2 : 3);
      expect(holder).toBe(takeover ? "ses_other" : "ses_worker");
      expect(result.claimed).toBe(!takeover);
      if (!result.claimed) expect(result.holder).toBe("ses_other");
    }
  });

  test("an old listener keeps main's retry behavior for hard and soft claims", async () => {
    for (const soft of [false, true]) {
      const paths: string[] = [];
      const retryState = { conditioned: false, legacy: false };
      const client = createEnvoyClient({
        baseUrl: "http://listener",
        fetch: async (input, init) => {
          const request = new Request(input, init);
          const path = new URL(request.url).pathname;
          paths.push(path);
          if (paths.length === 1) throw new Error("connection reset");
          if (path === "/v1/roles/set-if-holder") return new Response(null, { status: 405 });
          const body = (await request.json()) as { soft?: boolean };
          expect(body.soft === true).toBe(soft);
          if (paths.length <= 4)
            return Response.json({ error: "service starting" }, { status: 503 });
          return jsonResponse({
            session_id: "ses_worker",
            machine_id: "host",
            dir: "/work",
            topics: [],
          });
        },
      });
      const input = {
        sessionID: "ses_worker",
        role: "controller",
        soft,
        retryUnansweredConditionally: true,
        retryState,
      };
      await expect(client.setRole(input)).rejects.toBeInstanceOf(EnvoyApiError);
      expect(retryState.legacy).toBe(true);
      expect((await client.setRole(input)).claimed).toBe(true);
      expect(paths).toEqual([
        "/v1/roles/set",
        "/v1/roles/set-if-holder",
        "/v1/roles/set",
        "/v1/roles/set",
        "/v1/roles/set",
      ]);
    }
  });

  test("a conditional 503 stays retryable and keeps the condition for the next call", async () => {
    const paths: string[] = [];
    const retryState = { conditioned: false, legacy: false };
    const client = createEnvoyClient({
      baseUrl: "http://listener",
      fetch: async (input, init) => {
        paths.push(new URL(new Request(input, init).url).pathname);
        if (paths.length === 1) throw new Error("connection reset");
        if (paths.length === 2) {
          return Response.json(
            { error: "service starting", code: "role_claim_not_written" },
            { status: 503 }
          );
        }
        return Response.json(
          { error: "held", role: "controller", holder: "ses_other" },
          { status: 409 }
        );
      },
    });
    const input = {
      sessionID: "ses_worker",
      role: "controller",
      retryUnansweredConditionally: true,
      retryState,
    };
    const refusal = await client.setRole(input).catch((error: unknown) => error);
    expect(refusal).toBeInstanceOf(EnvoyApiError);
    if (!(refusal instanceof EnvoyApiError)) throw new Error("expected a listener refusal");
    expect(refusal.notSent).toBe(false);
    expect(retryState.conditioned).toBe(true);
    expect(await client.setRole(input)).toMatchObject({
      claimed: false,
      holder: "ses_other",
      conditioned: true,
    });
    expect(paths).toEqual(["/v1/roles/set", "/v1/roles/set-if-holder", "/v1/roles/set-if-holder"]);
  });

  test.each(["ses_predecessor", ""])(
    "outer 503 retries retain the first predecessor %s",
    async (first) => {
      const sent: Array<{ path: string; predecessor: string | undefined }> = [];
      const retryState = { conditioned: false, legacy: false };
      const client = createEnvoyClient({
        baseUrl: "http://listener",
        fetch: async (input, init) => {
          const request = new Request(input, init);
          const body = (await request.json()) as { previous_session_id?: string };
          sent.push({ path: new URL(request.url).pathname, predecessor: body.previous_session_id });
          if (sent.length === 1) throw new Error("connection reset");
          if (sent.length === 2)
            return Response.json({ error: "service starting" }, { status: 503 });
          return Response.json(
            { error: "held", role: "controller", holder: "ses_third" },
            { status: 409 }
          );
        },
      });
      const input = {
        sessionID: "ses_worker",
        role: "controller",
        retryUnansweredConditionally: true,
        retryState,
      };
      await expect(client.setRole({ ...input, previousSessionID: first })).rejects.toBeInstanceOf(
        EnvoyApiError
      );
      expect(await client.setRole({ ...input, previousSessionID: "ses_third" })).toMatchObject({
        claimed: false,
        holder: "ses_third",
        conditioned: true,
      });
      const predecessor = first || undefined;
      expect(sent).toEqual([
        { path: "/v1/roles/set", predecessor },
        { path: "/v1/roles/set-if-holder", predecessor },
        { path: "/v1/roles/set-if-holder", predecessor },
      ]);
    }
  );

  // If this test fails because it is brittle, delete it.
  test("unanswered claims stop at the thirty-second retry budget", async () => {
    jest.useFakeTimers();
    let calls = 0;
    const client = createEnvoyClient({
      baseUrl: "http://listener",
      fetch: async () => {
        calls++;
        throw new Error("connection reset");
      },
    });
    let outcome: unknown = "still trying";
    void client
      .setRole({
        sessionID: "ses_worker",
        role: "controller",
        retryUnansweredConditionally: true,
      })
      .then(
        () => {
          outcome = "claimed";
        },
        (error: unknown) => {
          outcome = error;
        }
      );
    let atLastMillisecond = false;
    setTimeout(() => {
      atLastMillisecond = true;
    }, 29_999);
    await turn();
    await turnsUntil("the last millisecond of the claim budget", () => atLastMillisecond, {
      each: () => jest.advanceTimersToNextTimer(),
    });
    expect(outcome).toBe("still trying");
    jest.advanceTimersByTime(1);
    await turn();
    expect(outcome).toBeInstanceOf(Error);
    expect(calls).toBeGreaterThan(4);
  });

  test("a soft claim keeps its predecessor rule first and conditions a lost-answer retry", async () => {
    for (const takeover of [false, true]) {
      let holder = "ses_predecessor";
      const paths: string[] = [];
      const client = createEnvoyClient({
        baseUrl: "http://listener",
        fetch: async (input, init) => {
          const request = new Request(input, init);
          const body = (await request.json()) as {
            session_id: string;
            previous_session_id?: string;
          };
          paths.push(new URL(request.url).pathname);
          if (paths.length === 1) {
            expect(body.previous_session_id).toBe("ses_predecessor");
            holder = takeover ? "ses_other" : body.session_id;
            throw new Error("connection reset");
          }
          if (holder !== body.session_id) {
            return Response.json({ error: "held", role: "controller", holder }, { status: 409 });
          }
          return Response.json({
            session_id: holder,
            machine_id: "host",
            dir: "/work",
            topics: [],
          });
        },
      });
      const result = await client.setRole({
        sessionID: "ses_worker",
        role: "controller",
        soft: true,
        previousSessionID: "ses_predecessor",
        retryUnansweredConditionally: true,
      });
      expect(paths).toEqual(["/v1/roles/set", "/v1/roles/set-if-holder"]);
      expect(result.claimed).toBe(!takeover);
      expect(holder).toBe(takeover ? "ses_other" : "ses_worker");
    }
  });

  test("an older listener gets a soft legacy retry after an unanswered soft claim", async () => {
    const paths: string[] = [];
    const client = createEnvoyClient({
      baseUrl: "http://listener",
      fetch: async (input, init) => {
        const request = new Request(input, init);
        const path = new URL(request.url).pathname;
        paths.push(path);
        if (paths.length === 1) throw new Error("connection reset");
        if (path === "/v1/roles/set-if-holder") return new Response(null, { status: 405 });
        expect(await request.json()).toMatchObject({ soft: true });
        return jsonResponse({
          session_id: "ses_worker",
          machine_id: "host",
          dir: "/work",
          topics: [],
        });
      },
    });
    const result = await client.setRole({
      sessionID: "ses_worker",
      role: "controller",
      soft: true,
      retryUnansweredConditionally: true,
    });
    expect(result.claimed).toBe(true);
    expect(paths).toEqual(["/v1/roles/set", "/v1/roles/set-if-holder", "/v1/roles/set"]);
  });

  // If this test fails because it is brittle, delete it.
  test("a lost claim survives a listener refusing connections for three seconds", async () => {
    useRowGuard(10_000);
    jest.useFakeTimers();
    const paths: string[] = [];
    let refused = 0;
    const started = Date.now();
    const client = createEnvoyClient({
      baseUrl: "http://listener",
      fetch: async (input, init) => {
        paths.push(new URL(new Request(input, init).url).pathname);
        if (paths.length === 1) throw Object.assign(new Error("reset"), { code: "ECONNRESET" });
        if (Date.now() - started < 3_000) {
          refused++;
          throw Object.assign(new Error("refused"), { code: "ECONNREFUSED" });
        }
        return jsonResponse({
          session_id: "ses_worker",
          machine_id: "host",
          dir: "/work",
          topics: [],
        });
      },
    });
    let outcome: unknown;
    void client
      .setRole({
        sessionID: "ses_worker",
        role: "controller",
        retryUnansweredConditionally: true,
      })
      .then(
        (result) => {
          outcome = result;
        },
        (error: unknown) => {
          outcome = error;
        }
      );
    await turn();
    await turnsUntil("the claim to settle", () => outcome !== undefined, {
      each: () => jest.advanceTimersToNextTimer(),
    });
    expect(outcome).toMatchObject({ claimed: true });
    expect(refused).toBeGreaterThan(1);
    expect(paths[0]).toBe("/v1/roles/set");
    expect(paths.slice(1).every((path) => path === "/v1/roles/set-if-holder")).toBe(true);
  }, 10_000);

  test("an unrecorded takeover retries the original soft claim of a predecessor", async () => {
    const paths: string[] = [];
    const client = createEnvoyClient({
      baseUrl: "http://listener",
      fetch: async (input, init) => {
        paths.push(new URL(new Request(input, init).url).pathname);
        if (paths.length === 1) {
          return Response.json(
            { error: "takeover record did not store", code: "role_claim_not_written" },
            { status: 503 }
          );
        }
        return jsonResponse({
          session_id: "ses_worker",
          machine_id: "host",
          dir: "/work",
          topics: [],
        });
      },
    });
    const result = await client.setRole({
      sessionID: "ses_worker",
      role: "controller",
      soft: true,
      previousSessionID: "ses_predecessor",
      retryUnansweredConditionally: true,
    });
    expect(result.claimed).toBe(true);
    expect(paths).toEqual(["/v1/roles/set", "/v1/roles/set"]);
  });

  test("a granted claim answers the listener's warnings beside the interest, never inside it", async () => {
    const handover =
      "no message of ses_old is handed over to this session: the claim's credential and ses_old's last registration name different principals";
    const edge =
      "this edge listener hands over no messages: the unread messages of ses_old stay on its own subject, and a claim through a shared listener hands them to this session";
    const recorded = recordFetch([
      jsonResponse({
        session_id: "ses_new",
        machine_id: "host-a",
        dir: "/work",
        topics: ["notifications.role.controller"],
        warnings: [handover, edge],
      }),
    ]);
    const client = createEnvoyClient({ baseUrl: "http://listener", fetch: recorded.fetch });

    const result = await client.setRole({
      sessionID: "ses_new",
      role: "controller",
      previousSessionID: "ses_old",
    });

    expect(result).toEqual({
      claimed: true,
      interest: {
        session_id: "ses_new",
        machine_id: "host-a",
        dir: "/work",
        topics: ["notifications.role.controller"],
      },
      warnings: [handover, edge],
    });
  });

  test("a soft claim sends soft:true and maps the listener's 409 to a not-claimed result", async () => {
    const recorded = recordFetch([
      Response.json(
        { error: "role controller is held by ses_live", role: "controller", holder: "ses_live" },
        { status: 409 }
      ),
    ]);
    const client = createEnvoyClient({ baseUrl: "http://listener", fetch: recorded.fetch });

    const result = await client.setRole({
      sessionID: "ses_resumer",
      role: "controller",
      soft: true,
    });

    expect(result).toEqual({ claimed: false, holder: "ses_live" });
    expect(await recorded.requests[0]?.json()).toEqual({
      session_id: "ses_resumer",
      role: "controller",
      soft: true,
    });
  });

  test("previous_session_id is sent with a soft claim and a hard one, and only when it names a session", async () => {
    const interest = { session_id: "ses_child", machine_id: "host-a", dir: "/work", topics: [] };
    const recorded = recordFetch([
      jsonResponse(interest),
      jsonResponse(interest),
      jsonResponse(interest),
      jsonResponse(interest),
    ]);
    const client = createEnvoyClient({ baseUrl: "http://listener", fetch: recorded.fetch });

    await client.setRole({
      sessionID: "ses_child",
      role: "controller",
      soft: true,
      previousSessionID: "ses_parent",
    });
    await client.setRole({
      sessionID: "ses_child",
      role: "controller",
      previousSessionID: "ses_parent",
    });
    await client.setRole({ sessionID: "ses_child", role: "controller" });
    await client.setRole({ sessionID: "ses_child", role: "controller", previousSessionID: "" });

    expect(await recorded.requests[0]?.json()).toEqual({
      session_id: "ses_child",
      role: "controller",
      soft: true,
      previous_session_id: "ses_parent",
    });
    expect(await recorded.requests[1]?.json()).toEqual({
      session_id: "ses_child",
      role: "controller",
      previous_session_id: "ses_parent",
    });
    expect(await recorded.requests[2]?.json()).toEqual({
      session_id: "ses_child",
      role: "controller",
    });
    expect(await recorded.requests[3]?.json()).toEqual({
      session_id: "ses_child",
      role: "controller",
    });
  });

  test("a claim names the process making it, and omits the key without one", async () => {
    const interest = { session_id: "ses_sender", machine_id: "host-a", dir: "/work", topics: [] };
    const recorded = recordFetch([jsonResponse(interest), jsonResponse(interest)]);
    const client = createEnvoyClient({ baseUrl: "http://listener", fetch: recorded.fetch });

    await client.setRole({
      sessionID: "ses_sender",
      role: "controller",
      soft: true,
      clientInstanceID: "0f8c2b1a4d6e7f90",
    });
    await client.setRole({ sessionID: "ses_sender", role: "controller", soft: true });

    expect(await recorded.requests[0]?.json()).toEqual({
      session_id: "ses_sender",
      role: "controller",
      soft: true,
      client_instance_id: "0f8c2b1a4d6e7f90",
    });
    const unnamed = (await recorded.requests[1]?.json()) as Record<string, unknown>;
    expect(Object.hasOwn(unnamed, "client_instance_id")).toBe(false);
    expect(unnamed).toEqual({ session_id: "ses_sender", role: "controller", soft: true });
  });

  test("a 409 without the held-role shape stays a typed API error", async () => {
    const recorded = recordFetch([Response.json({ error: "duplicate" }, { status: 409 })]);
    const client = createEnvoyClient({ baseUrl: "http://listener", fetch: recorded.fetch });

    await expect(
      client.setRole({ sessionID: "ses_x", role: "controller", soft: true })
    ).rejects.toBeInstanceOf(EnvoyApiError);
  });

  test("a 409 whose body does not arrive stays a typed API error, sent once", async () => {
    let calls = 0;
    const client = createEnvoyClient({
      baseUrl: "http://listener",
      fetch: async () => {
        calls += 1;
        const body = new ReadableStream({
          pull(controller) {
            controller.error(new TypeError("body lost"));
          },
        });
        return new Response(body, { status: 409 });
      },
    });

    await expect(
      client.setRole({ sessionID: "ses_x", role: "controller", soft: true })
    ).rejects.toBeInstanceOf(EnvoyApiError);
    expect(calls).toBe(1);
  });

  test("lists listener sessions and retains their registration metadata, plugin or none", async () => {
    const unversioned = {
      session_id: "ses_sender",
      machine_id: "host-a",
      dir: "/work",
      port: 13381,
      title: "Envoy QA",
      topics: ["notifications.agent.ses_sender"],
      self_subscribed: false,
    };
    const versioned = {
      ...unversioned,
      session_id: "ses_versioned",
      topics: ["notifications.agent.ses_versioned"],
      plugin: "@sjawhar/claude-envoy",
      plugin_version: "afe10b2f3e1b",
    };
    const recorded = recordFetch([jsonResponse([unversioned, versioned])]);
    const client = createEnvoyClient({ baseUrl: "http://listener", fetch: recorded.fetch });

    const sessions = await client.listSessions();

    expect(sessions).toEqual([
      { ...unversioned, state: "live", roles: [], capabilities: [] },
      { ...versioned, state: "live", roles: [], capabilities: [] },
    ]);
    expect(recorded.requests[0]?.url).toBe("http://listener/v1/sessions");
  });

  test("keeps each session's delivery mode apart from a listener that reports none", async () => {
    const row = {
      machine_id: "host-a",
      dir: "/work",
      port: 13381,
      title: "Envoy QA",
      topics: [],
      self_subscribed: false,
    };
    const relayed = { ...row, session_id: "ses_relayed", delivery: "consumer" };
    const core = { ...row, session_id: "ses_core", delivery: "" };
    const unreported = { ...row, session_id: "ses_unreported" };
    const recorded = recordFetch([jsonResponse([relayed, core, unreported])]);
    const client = createEnvoyClient({ baseUrl: "http://listener", fetch: recorded.fetch });

    const sessions = await client.listSessions();

    expect(sessions).toEqual([
      { ...relayed, state: "live", roles: [], capabilities: [] },
      { ...core, state: "live", roles: [], capabilities: [] },
      { ...unreported, state: "live", roles: [], capabilities: [] },
    ]);
    expect(sessions.map((session) => session.delivery)).toEqual(["consumer", "", undefined]);
  });

  test("drops a session row's tmux place, and any other member this build does not read", async () => {
    const row = {
      session_id: "ses_placed",
      machine_id: "host-a",
      dir: "/work",
      port: 0,
      title: "Envoy QA",
      topics: ["notifications.agent.ses_placed"],
      self_subscribed: false,
    };
    const placed = {
      ...row,
      tmux_place: {
        socket: "/tmp/tmux-1000/default",
        server_pid: "4242",
        session_name: "legion",
        window_id: "@7",
        window_index: 3,
        window_name: "worker",
        pane_id: "%3",
        pane_index: 1,
        zoomed: true,
      },
    };
    const recorded = recordFetch([
      jsonResponse([placed, { ...placed, session_id: "ses_newer", pane_title: "worker 3" }]),
    ]);
    const client = createEnvoyClient({ baseUrl: "http://listener", fetch: recorded.fetch });

    const sessions = await client.listSessions();

    expect(sessions[0]).toEqual({ ...row, state: "live", roles: [], capabilities: [] });
    expect(sessions[1]).toEqual({
      ...row,
      session_id: "ses_newer",
      state: "live",
      roles: [],
      capabilities: [],
    });
  });

  test("reads a listener's null topics as an empty list and keeps the row's other values", async () => {
    const recorded = recordFetch([jsonResponse([noInterestsFixture.before_this_change])]);
    const client = createEnvoyClient({ baseUrl: "http://listener", fetch: recorded.fetch });

    const sessions = await client.listSessions();

    expect(sessions).toEqual([
      {
        session_id: "ses_infra742_no_interests",
        state: "live",
        machine_id: "envoy-fixture",
        host: "envoy-fixture",
        dir: "/work/infra-742-fixture",
        port: 0,
        title: "INFRA-742 fixture session",
        topics: [],
        roles: [],
        capabilities: [],
        self_subscribed: true,
        last_seen: 0,
        delivery: "consumer",
      },
    ]);
  });

  test("reads the fixed listener's empty lists unchanged", async () => {
    const recorded = recordFetch([jsonResponse([noInterestsFixture.after_this_change])]);
    const client = createEnvoyClient({ baseUrl: "http://listener", fetch: recorded.fetch });

    const sessions = await client.listSessions();

    expect(sessions[0]).toMatchObject({ topics: [], roles: [], capabilities: [] });
  });

  test("reads null and absent topics, roles and capabilities as empty lists", async () => {
    const base = {
      session_id: "ses_null",
      machine_id: "host-a",
      dir: "/work",
      port: 13381,
      title: "Envoy QA",
      self_subscribed: false,
    };
    const recorded = recordFetch([
      jsonResponse([
        { ...base, topics: null, roles: null, capabilities: null },
        { ...base, session_id: "ses_absent" },
      ]),
    ]);
    const client = createEnvoyClient({ baseUrl: "http://listener", fetch: recorded.fetch });

    const sessions = await client.listSessions();

    const empty = { topics: [], roles: [], capabilities: [] };
    expect(sessions).toEqual([
      { ...base, state: "live", ...empty },
      { ...base, session_id: "ses_absent", state: "live", ...empty },
    ]);
  });

  test("still rejects a session row whose topics hold a wrong element type", async () => {
    const recorded = recordFetch([
      jsonResponse([
        {
          session_id: "ses_bad",
          machine_id: "host-a",
          dir: "/work",
          port: 13381,
          title: "Envoy QA",
          topics: [1],
          self_subscribed: false,
        },
      ]),
    ]);
    const client = createEnvoyClient({ baseUrl: "http://listener", fetch: recorded.fetch });

    await expect(client.listSessions()).rejects.toMatchObject({
      issues: [{ code: "invalid_type", path: [0, "topics", 0] }],
    });
  });

  test("keeps an unresponsive row's state and its last registration, and asks for it by name", async () => {
    const stalled = {
      session_id: "ses_stalled",
      machine_id: "host-a",
      dir: "/work",
      port: 0,
      title: "Reviewer",
      topics: ["notifications.agent.ses_stalled"],
      self_subscribed: true,
      last_seen: 1_700_000_000_000,
      state: "unresponsive",
    };
    const recorded = recordFetch([jsonResponse([stalled])]);
    const client = createEnvoyClient({ baseUrl: "http://listener", fetch: recorded.fetch });

    const sessions = await client.listSessions({ include: "unresponsive" });

    expect(recorded.requests[0]?.url).toBe("http://listener/v1/sessions?include=unresponsive");
    expect(sessions[0]).toMatchObject({ state: "unresponsive", last_seen: 1_700_000_000_000 });
  });

  test("names the recipient's state on a send, and reads a listener that names none as live", async () => {
    const envelope = {
      event_id: "event-stalled",
      source: "agent",
      source_event_id: "agent.sender.event-stalled",
      topic: "notifications.agent.ses_stalled",
      dedupe_key: "event-stalled",
      issued_at: 1,
      payload_summary: "hello",
      trace_id: "trace-stalled",
      recipient: "ses_stalled",
    };
    const recorded = recordFetch([
      jsonResponse({ ...envelope, recipient_state: "unresponsive" }),
      jsonResponse(envelope),
    ]);
    const client = createEnvoyClient({ baseUrl: "http://listener", fetch: recorded.fetch });

    const stalled = delivered(
      await client.send({
        sourceSessionID: "ses_sender",
        targetSessionID: "ses_stalled",
        message: "hello",
      })
    );
    const older = delivered(
      await client.send({
        sourceSessionID: "ses_sender",
        targetSessionID: "ses_stalled",
        message: "hello",
      })
    );

    expect(stalled.recipientState).toBe("unresponsive");
    expect(older.recipientState).toBe("live");
  });

  test("carries the recipient's last registration from a send, and omits one the listener cannot name", async () => {
    const envelope = {
      event_id: "event-stalled",
      source: "agent",
      source_event_id: "agent.sender.event-stalled",
      topic: "notifications.agent.ses_stalled",
      dedupe_key: "event-stalled",
      issued_at: 1,
      payload_summary: "hello",
      trace_id: "trace-stalled",
      recipient: "ses_stalled",
      recipient_state: "unresponsive",
    };
    const recorded = recordFetch([
      jsonResponse({ ...envelope, last_seen: 1_700_000_000_000 }),
      jsonResponse(envelope),
    ]);
    const client = createEnvoyClient({ baseUrl: "http://listener", fetch: recorded.fetch });

    const timed = delivered(
      await client.send({
        sourceSessionID: "ses_sender",
        targetSessionID: "ses_stalled",
        message: "hello",
      })
    );
    const untimed = delivered(
      await client.send({
        sourceSessionID: "ses_sender",
        targetSessionID: "ses_stalled",
        message: "hello",
      })
    );

    expect(timed.lastSeen).toBe(1_700_000_000_000);
    expect(untimed.lastSeen).toBeUndefined();
  });

  // If this test fails because it is brittle, delete it.
  test("a lapsed role's refusal says which state its holder is in, and that the claim stands", async () => {
    const recorded = recordFetch([
      Response.json(
        {
          error:
            "role reviewer holder ses_stalled lapsed; claim retained (last seen 1700000000000)",
          reason: "holder_lapsed",
          holder: "ses_stalled",
          holder_state: "unresponsive",
          last_seen: 1_700_000_000_000,
          claim_released: false,
        },
        { status: 404 }
      ),
      Response.json(
        {
          error: "role reviewer holder ses_ended lapsed; claim retained (last seen unavailable)",
          reason: "holder_lapsed",
          holder: "ses_ended",
          holder_state: "gone",
          claim_released: false,
        },
        { status: 404 }
      ),
    ]);
    const client = createEnvoyClient({ baseUrl: "http://listener", fetch: recorded.fetch });

    const stalled = await client.getRole("reviewer").catch((error: unknown) => error);
    const ended = await client.getRole("reviewer").catch((error: unknown) => error);

    expect(stalled).toBeInstanceOf(EnvoyApiError);
    const unresponsive = stalled as EnvoyApiError;
    expect(unresponsive.message).toBe(
      "role reviewer holder ses_stalled lapsed; claim retained (last seen 1700000000000) (reason: holder_lapsed) Holder ses_stalled is unresponsive, last seen 2023-11-14T22:13:20.000Z. An unresponsive session is not dead: it keeps its role claims and its issue claims, and a message sent to it is stored until it answers. Start no replacement for it and take no claim from it until it is gone, " +
        `or until ${GRACE_MINUTES} minutes have passed since its last_seen, the time of its last registration.`
    );
    expect(unresponsive.sessionState).toBe("unresponsive");
    expect(unresponsive.holder).toBe("ses_stalled");
    expect(unresponsive.lastSeen).toBe(1_700_000_000_000);
    expect(unresponsive.claimReleased).toBe(false);

    const gone = ended as EnvoyApiError;
    expect(gone.message).toBe(
      "role reviewer holder ses_ended lapsed; claim retained (last seen unavailable) (reason: holder_lapsed) Holder ses_ended is gone."
    );
    expect(gone.sessionState).toBe("gone");
    expect(gone.lastSeen).toBeUndefined();
  });

  // If this test fails because it is brittle, delete it.
  test("a refused send says whether the session is unresponsive or gone", async () => {
    const recorded = recordFetch([
      Response.json(
        {
          error: "no live session ses_stalled",
          state: "unresponsive",
          last_seen: 1_700_000_000_000,
        },
        { status: 404 }
      ),
    ]);
    const client = createEnvoyClient({ baseUrl: "http://listener", fetch: recorded.fetch });

    const refusal = (await client
      .send({ sourceSessionID: "ses_sender", targetSessionID: "ses_stalled", message: "hello" })
      .catch((error: unknown) => error)) as EnvoyApiError;

    expect(refusal.message).toStartWith(
      "no live session ses_stalled That session is unresponsive, last seen 2023-11-14T22:13:20.000Z. An unresponsive session is not dead:"
    );
    expect(refusal.sessionState).toBe("unresponsive");
    expect(refusal.lastSeen).toBe(1_700_000_000_000);
  });

  test("normalizes non-success responses into a typed API error", async () => {
    const recorded = recordFetch([new Response("invalid role", { status: 400 })]);
    const client = createEnvoyClient({ baseUrl: "http://listener", fetch: recorded.fetch });

    const request = client.setRole({ sessionID: "ses_sender", role: "invalid role" });

    await expect(request).rejects.toEqual(
      new EnvoyApiError({
        method: "POST",
        url: "http://listener/v1/roles/set",
        status: 400,
        responseBody: "invalid role",
      })
    );
  });

  test("isBusUnanswered is true only for a 503 whose error begins with the bus-outage prefix", () => {
    const answer = (status: number, error: string) =>
      new EnvoyApiError({
        method: "POST",
        url: "http://listener/v1/interests/unsubscribe",
        status,
        responseBody: JSON.stringify({ error }),
      });
    const outage = `${BUS_UNANSWERED_PREFIX}: set the filter of ses_a's session consumer: bus: NATS is reconnecting`;

    expect(isBusUnanswered(answer(503, outage))).toBe(true);
    expect(isBusUnanswered(answer(503, "service starting"))).toBe(false);
    expect(isBusUnanswered(answer(500, outage))).toBe(false);
    expect(isBusUnanswered(new Error(outage))).toBe(false);
  });

  describe("a registration whose first attempt got the bus-outage 503", () => {
    const UNRECORDED = `${BUS_UNANSWERED_PREFIX}: write the known-session record of ses_sender: context deadline exceeded`;
    const BOUND = 60_000;

    function registrations(retry: () => Promise<Response>) {
      let calls = 0;
      let clock = 0;
      const told: string[] = [];
      const kinds: InboundOutageKind[] = [];
      const client = createEnvoyClient({
        baseUrl: "http://listener",
        fetch: async () => {
          calls += 1;
          if (calls % 2 === 1) return Response.json({ error: UNRECORDED }, { status: 503 });
          return retry();
        },
      });
      const outage = inboundUnavailable(
        ({ kind, why }) => {
          told.push(why);
          kinds.push(kind);
        },
        { now: () => clock, firstOpenBoundMs: BOUND }
      );
      return {
        told,
        kinds,
        calls: () => calls,
        at: (ms: number) => {
          clock = ms;
        },
        register: () =>
          registerWithRelay({
            counts: () => true,
            relay: {
              setFollowed: () => undefined,
              unfollow: () => undefined,
              registration: () => DELIVERY_REQUEST,
            },
            ownAgentSubject: "notifications.agent.ses_sender",
            followed: () => [],
            outage,
            send: (topics, delivery) =>
              client.subscribe({
                sessionID: "ses_sender",
                directory: "/work",
                topics,
                port: 0,
                title: "",
                driving: false,
                delivery,
                plugin: PLUGIN,
                transcriptSources: { kind: "none" },
              }),
            answered: () => undefined,
            drop: () => undefined,
            log: () => undefined,
          }),
      };
    }

    test("a malformed registration success cannot disclose a proof in the error or outage notice", async () => {
      const canary = "unprinted_registration_proof_canary_123456";
      const session = registrations(
        async () => new Response(`{"registration_proof":"${canary}",`, { status: 200 })
      );
      session.at(BOUND);
      const error = await session.register().catch((thrown: unknown) => thrown);
      expect(error).toBeInstanceOf(SyntaxError);
      expect(String(error).includes(canary)).toBe(false);
      expect(session.told).toHaveLength(1);
      const [kind] = session.kinds;
      const [why] = session.told;
      if (kind === undefined || why === undefined)
        throw new Error("expected a registration outage notice");
      const notice = inboundUnavailableNoticeText({ kind, why });
      expect(notice.includes(canary)).toBe(false);
    });

    // If this test fails because it is brittle, delete it.
    test("a retry that gets no answer fails with that 503, which is held and told as not recorded for certain", async () => {
      const session = registrations(() => {
        throw new DOMException("The operation timed out.", "TimeoutError");
      });

      const failure = await session.register().catch((thrown: unknown) => thrown);
      expect(session.calls()).toBe(2);
      expect(isBusUnanswered(failure)).toBe(true);
      expect((failure as Error).message).toBe(UNRECORDED);
      session.at(BOUND - 1);
      await expect(session.register()).rejects.toThrow(UNRECORDED);
      expect(session.told).toEqual([]);

      session.at(BOUND);
      await expect(session.register()).rejects.toThrow(UNRECORDED);
      expect(session.calls()).toBe(6);
      expect(session.told).toEqual([UNRECORDED]);
      expect(session.kinds).toEqual(["unrecorded"]);
      const notice = inboundUnavailableNoticeText({ kind: "unrecorded", why: UNRECORDED });
      expect(notice).toContain("This session's registration is not recorded for certain");
      expect(notice).not.toContain("no durable consumer");
      expect(notice).not.toContain("receives none");
    });

    test.each([
      [
        "consumer_limit",
        "the ENVOY_NOTIFICATIONS stream holds as many consumers as its max_consumers allows, so it can give ses_sender none and that session receives nothing: raise the stream's max_consumers",
      ],
      [
        "no_grant",
        "this listener may not manage session consumers, so it can give ses_sender none",
      ],
      ["consumer_error", "the session consumer of ses_sender could not be read or created"],
    ] as const)(
      "a retry the listener refuses with its %s 503 fails with that refusal, told at once",
      async (reason, error) => {
        const session = registrations(async () =>
          Response.json({ error, reason }, { status: 503 })
        );

        const failure = await session.register().catch((thrown: unknown) => thrown);

        expect(session.calls()).toBe(2);
        expect(isBusUnanswered(failure)).toBe(false);
        expect(failure).toMatchObject({ reason, details: { status: 503 } });
        expect(session.told).toEqual([`${error} (reason: ${reason})`]);
        expect(session.kinds).toEqual(["refused"]);
        const refusedNotice = inboundUnavailableNoticeText({
          kind: "refused",
          why: session.told[0] ?? "",
        });
        expect(refusedNotice).toContain("no durable consumer");
        expect(refusedNotice).toContain("receives none");
      }
    );

    test("a retry the listener refuses with a 4xx fails with that refusal, told at once", async () => {
      const refusal =
        "ses_sender asked for no session consumer: a session receives only what its own consumer holds, so register with delivery.consumer true";
      const session = registrations(async () =>
        Response.json({ error: refusal, reason: "not_requested" }, { status: 409 })
      );

      const failure = await session.register().catch((thrown: unknown) => thrown);

      expect(session.calls()).toBe(2);
      expect(isBusUnanswered(failure)).toBe(false);
      expect((failure as EnvoyApiError).details.status).toBe(409);
      expect(session.told).toEqual([`${refusal} (reason: not_requested)`]);
    });

    // If this test fails because it is brittle, delete it.
    test("a send whose retry gets no answer still names the retry's failure", async () => {
      let calls = 0;
      const client = createEnvoyClient({
        baseUrl: "http://listener",
        fetch: async () => {
          calls += 1;
          if (calls === 1) return Response.json({ error: UNRECORDED }, { status: 503 });
          throw new DOMException("The operation timed out.", "TimeoutError");
        },
      });

      const error = await client
        .send({ sourceSessionID: "ses_sender", targetSessionID: "ses_target", message: "hello" })
        .catch((thrown: unknown) => thrown);

      expect(error).toBeInstanceOf(EnvoySendUnconfirmedError);
      expect((error as Error).message).toContain(
        "the listener did not answer (POST http://listener/v1/messages/send got no answer: TimeoutError"
      );
    });
  });

  test.each([
    [
      "times out",
      () => {
        throw new DOMException("The operation timed out.", "TimeoutError");
      },
    ],
    ["gets a 5xx that names no reason", async () => new Response("bad gateway", { status: 502 })],
  ] as const)(
    "an unsubscribe whose first attempt got the bus-outage 503 and whose retry %s fails with that 503",
    async (_name, retry) => {
      const outage = `${BUS_UNANSWERED_PREFIX}: set the filter of ses_sender's session consumer: bus: NATS is reconnecting`;
      let calls = 0;
      const client = createEnvoyClient({
        baseUrl: "http://listener",
        fetch: async () => {
          calls += 1;
          if (calls === 1) return Response.json({ error: outage }, { status: 503 });
          return retry();
        },
      });

      const failure = await client
        .unsubscribe({ sessionID: "ses_sender", topics: ["notifications.role.reviewer"] })
        .catch((thrown: unknown) => thrown);

      expect(calls).toBe(2);
      expect(isBusUnanswered(failure)).toBe(true);
      expect((failure as Error).message).toBe(outage);
    }
  );

  test("retries one 503 response and keeps the direct-send recipient", async () => {
    const recorded = recordFetch([
      Response.json({ error: "listener is starting" }, { status: 503 }),
      jsonResponse({
        event_id: "event-retried",
        source: "agent",
        source_event_id: "agent.sender.event-retried",
        source_session: "01a00000-0000-7000-0000-000000000001",
        topic: "notifications.agent.01a01111-2222-7333-4444-555555555555",
        dedupe_key: "event-retried",
        issued_at: 1,
        payload_summary: "hello",
        trace_id: "trace-retried",
        recipient: "01a01111-2222-7333-4444-555555555555",
      }),
    ]);
    const client = createEnvoyClient({ baseUrl: "http://listener", fetch: recorded.fetch });

    const result = await client.send({
      sourceSessionID: "01a00000-0000-7000-0000-000000000001",
      targetSessionID: "01a01111-2222-7333-4444-555555555555",
      message: "hello",
    });

    expect(recorded.requests).toHaveLength(2);
    expect(result).toMatchObject({
      recipient: "01a01111-2222-7333-4444-555555555555",
      envelope: { event_id: "event-retried" },
    });
  });

  test("retries a send answered 408 under the same key, and the second attempt delivers it", async () => {
    const recorded = recordFetch([
      new Response("<html>408 Request Timeout</html>", { status: 408 }),
      jsonResponse({
        event_id: "event-retried",
        source: "agent",
        source_event_id: "agent.sender.event-retried",
        source_session: "01a00000-0000-7000-0000-000000000001",
        topic: "notifications.agent.01a01111-2222-7333-4444-555555555555",
        dedupe_key: "event-retried",
        issued_at: 1,
        payload_summary: "hello",
        trace_id: "trace-retried",
        recipient: "01a01111-2222-7333-4444-555555555555",
      }),
    ]);
    const client = createEnvoyClient({ baseUrl: "http://listener", fetch: recorded.fetch });

    const result = await client.send({
      sourceSessionID: "01a00000-0000-7000-0000-000000000001",
      targetSessionID: "01a01111-2222-7333-4444-555555555555",
      message: "hello",
    });

    expect(recorded.requests).toHaveLength(2);
    const keys = await Promise.all(
      recorded.requests.map(async (request) => (await request.json()).idempotency_key)
    );
    expect(keys[0]).toBeString();
    expect(keys[1]).toBe(keys[0]);
    expect(result).toMatchObject({ envelope: { event_id: "event-retried" } });
  });
  test("retries a delivered direct message with one generated idempotency key", async () => {
    const idempotencyKeys: string[] = [];
    const client = createEnvoyClient({
      baseUrl: "http://listener",
      fetch: async (_input, init) => {
        const body = JSON.parse(String(init?.body)) as { readonly idempotency_key?: string };
        if (typeof body.idempotency_key !== "string") {
          return new Response("idempotency key required", { status: 400 });
        }
        idempotencyKeys.push(body.idempotency_key);
        if (idempotencyKeys.length === 1) {
          throw new TypeError("response lost after delivery");
        }
        if (body.idempotency_key !== idempotencyKeys[0]) {
          return new Response("duplicate message", { status: 409 });
        }
        return jsonResponse({
          event_id: "event-delivered",
          source: "agent",
          source_event_id: "agent.sender.event-delivered",
          source_session: "ses_sender",
          topic: "notifications.agent.ses_target",
          dedupe_key: "event-delivered",
          issued_at: 1,
          payload_summary: "hello",
          trace_id: "trace-delivered",
          recipient: "ses_target",
        });
      },
    });

    await client.send({
      sourceSessionID: "ses_sender",
      targetSessionID: "ses_target",
      message: "hello",
    });

    expect(idempotencyKeys).toHaveLength(2);
    expect(idempotencyKeys[1]).toBe(idempotencyKeys[0]);
  });

  test("a send no attempt of which is answered is not confirmed delivered, and names the key a resend reuses", async () => {
    const idempotencyKeys: string[] = [];
    const client = createEnvoyClient({
      baseUrl: "http://listener",
      fetch: async (_input, init) => {
        const body = JSON.parse(String(init?.body)) as { readonly idempotency_key: string };
        idempotencyKeys.push(body.idempotency_key);
        throw new DOMException("The operation timed out.", "TimeoutError");
      },
    });

    const error = await client
      .send({ sourceSessionID: "ses_sender", targetSessionID: "ses_target", message: "hello" })
      .then(
        () => undefined,
        (thrown: unknown) => thrown
      );

    expect(idempotencyKeys).toHaveLength(2);
    expect(idempotencyKeys[1]).toBe(idempotencyKeys[0]);
    const key = idempotencyKeys[0] as string;
    expect(`agent.ses_target.${key}`).toMatch(new RegExp(MINTED_DEDUPE_KEY_PATTERN));
    expect(error).toBeInstanceOf(EnvoySendUnconfirmedError);
    expect(error).toMatchObject({
      targetSessionID: "ses_target",
      idempotencyKey: key,
      attempts: 2,
      resendSafe: true,
    });
    expect((error as Error).message).toBe(
      "The send to ses_target is not confirmed delivered: the listener did not answer " +
        "(POST http://listener/v1/messages/send got no answer: TimeoutError (message withheld)) " +
        "on the last of 2 attempts. It may or may not have arrived. " +
        `Sending it again with idempotency_key ${key} within 72 hours is the safe resend: ` +
        "Envoy drops it as a repeat if the first copy arrived (a recipient that restarted in " +
        "between can rarely see it twice)."
    );
  });

  test("a send refused after an unanswered attempt stays unconfirmed: that attempt may have stored it", async () => {
    let calls = 0;
    const client = createEnvoyClient({
      baseUrl: "http://listener",
      fetch: async () => {
        calls += 1;
        if (calls === 1) throw new DOMException("The operation timed out.", "TimeoutError");
        return Response.json({ error: "no live session ses_target" }, { status: 404 });
      },
    });

    const error = await client
      .send({ sourceSessionID: "ses_sender", targetSessionID: "ses_target", message: "hello" })
      .then(
        () => undefined,
        (thrown: unknown) => thrown
      );

    expect(calls).toBe(2);
    expect(error).toBeInstanceOf(EnvoySendUnconfirmedError);
    expect((error as EnvoySendUnconfirmedError).message).toStartWith(
      "The send to ses_target is not confirmed delivered: the listener answered 404 " +
        "(no live session ses_target) on the last of 2 attempts. It may or may not have arrived."
    );
  });

  test.each([301, 302, 303, 307, 308])(
    "a send a %i answers is refused, and the redirect is not followed",
    async (status) => {
      let followed = 0;
      let sent = 0;
      const client = createEnvoyClient({
        baseUrl: "http://listener",
        fetch: (async (_url: RequestInfo | URL, init?: RequestInit) => {
          sent += 1;
          if (init?.redirect !== "manual") {
            followed += 1;
            return Response.json(
              { event_id: "evt-elsewhere", recipient: "ses_target", recipient_state: "live" },
              { status: 202 }
            );
          }
          return new Response("moved", {
            status,
            headers: { Location: "http://elsewhere.test/v1/messages/send" },
          });
        }) as unknown as typeof fetch,
      });
      const error = await client
        .send({ sourceSessionID: "ses_source", targetSessionID: "ses_target", message: "hello" })
        .catch((caught: unknown) => caught);
      expect(followed).toBe(0);
      expect(sent).toBe(1);
      expect(error).not.toBeInstanceOf(EnvoySendUnconfirmedError);
      expect(error).toBeInstanceOf(EnvoyApiError);
      expect((error as EnvoyApiError).details.status).toBe(status);
    }
  );

  // If this test fails because it is brittle, delete it.
  test("a send a redirect answers prints its body as one redacted line, with the redirect's origin", async () => {
    const listenerToken = fixtureSecret("listener");
    const echoed = `<html><body><h1>Moved</h1>\n<p>Authorization: Bearer ${listenerToken}</p>\n${"<p>filler</p>\n".repeat(400)}</body></html>`;
    const client = createEnvoyClient({
      baseUrl: "http://listener",
      credential: bearerCredential(listenerToken),
      fetch: (async () =>
        new Response(echoed, {
          status: 308,
          headers: {
            "Content-Type": "text/html",
            Location: "https://user:pass@elsewhere.test/v1/messages/send?token=abc",
          },
        })) as unknown as typeof fetch,
    });
    const error = await client
      .send({ sourceSessionID: "ses_source", targetSessionID: "ses_target", message: "hello" })
      .catch((caught: unknown) => caught);
    expect(error).toBeInstanceOf(EnvoyApiError);
    const message = (error as EnvoyApiError).message;
    expect(message).toStartWith(
      "POST http://listener/v1/messages/send failed with 308 (a redirect to https://elsewhere.test, " +
        "which this client does not follow): a body that is not the listener's error JSON " +
        '("Moved Authorization: Bearer [redacted]'
    );
    expect(message).not.toContain(listenerToken);
    expect(message).not.toContain("\n");
    expect(message).not.toContain("pass@");
    expect(message.length).toBeLessThan(400);
  });

  // If this test fails because it is brittle, delete it.
  test.each([
    [403, "Forbidden"],
    [502, "Bad Gateway"],
  ] as const)(
    "a %i page a proxy answers in the listener's place prints as one redacted line",
    async (status, phrase) => {
      const listenerToken = fixtureSecret("listener");
      const page =
        `<html><head><title>${status} ${phrase}</title><style>body{margin:0}</style></head>\n` +
        `<body><h1>${status} ${phrase}</h1>\n<pre>GET /v1/interests/ses_sender\n` +
        `Authorization: Bearer ${listenerToken}</pre>\n${"<p>filler</p>\n".repeat(400)}</body></html>`;
      const client = createEnvoyClient({
        baseUrl: "http://listener",
        credential: bearerCredential(listenerToken),
        retry: false,
        fetch: (async () =>
          new Response(page, {
            status,
            headers: { "Content-Type": "text/html" },
          })) as unknown as typeof fetch,
      });
      const error = await client.getInterest("ses_sender").catch((caught: unknown) => caught);
      expect(error).toBeInstanceOf(EnvoyApiError);
      const message = (error as EnvoyApiError).message;
      expect(message).toStartWith(
        `GET http://listener/v1/interests/ses_sender failed with ${status}: a body that is not the ` +
          `listener's error JSON ("${status} ${phrase} ${status} ${phrase} GET /v1/interests/ses_sender ` +
          "Authorization: Bearer [redacted]"
      );
      expect(message).not.toContain(listenerToken);
      expect(message).not.toContain("\n");
      expect(message).not.toContain("<");
      expect(message.length).toBeLessThan(400);
    }
  );

  test("a page that echoes a DPoP token sent before a renewal prints none of it", async () => {
    const sent = fixtureSecret("sent");
    const renewed = fixtureSecret("renewed");
    let presentations = 0;
    const credential: RequestCredential = {
      scheme: "DPoP",
      headers: () => {
        presentations += 1;
        return { Authorization: `DPoP ${sent}`, DPoP: "proof" };
      },
      secret: () => (presentations === 0 ? sent : renewed),
    };
    const page =
      `<html><body><h1>502 Bad Gateway</h1><pre>Authorization: DPoP ${sent}\n` +
      `X-Echo: DPoP ${sent.slice(2)}\nX-Raw: ${sent}</pre></body></html>`;
    const client = createEnvoyClient({
      baseUrl: "http://listener",
      credential,
      retry: false,
      fetch: (async () =>
        new Response(page, {
          status: 502,
          headers: { "Content-Type": "text/html" },
        })) as unknown as typeof fetch,
    });
    const error = await client.getInterest("ses_sender").catch((caught: unknown) => caught);
    expect(error).toBeInstanceOf(EnvoyApiError);
    const message = (error as EnvoyApiError).message;
    expect(message).toContain(
      '("502 Bad Gateway Authorization: DPoP [redacted] X-Echo: DPoP [redacted] X-Raw: [redacted]")'
    );
    expect(message).not.toContain(sent.slice(-12));
  });

  test("a listener redacts only its five newest distinct presented tokens", async () => {
    const tokens = Array.from({ length: 6 }, (_, index) => fixtureSecret(`t${index}`));
    const recorded = recordFetch([
      ...Array.from({ length: 5 }, () => jsonResponse([])),
      new Response(`<p>echoed ${tokens.join(" ")}</p>`, {
        status: 502,
        headers: { "Content-Type": "text/html" },
      }),
    ]);
    let made = 0;
    const client = createEnvoyClient({
      baseUrl: "http://listener",
      credential: {
        scheme: "Bearer",
        headers: () => ({ Authorization: `Bearer ${tokens[made++]}` }),
        secret: () => "secret",
      },
      retry: false,
      fetch: recorded.fetch,
    });
    for (let request = 0; request < 5; request += 1) {
      expect(await client.listSessions()).toEqual([]);
    }
    const error = await client.listSessions().catch((caught: unknown) => caught);
    expect(error).toBeInstanceOf(EnvoyApiError);
    expect(recorded.requests.map((request) => request.headers.get("Authorization"))).toEqual(
      tokens.map((token) => `Bearer ${token}`)
    );
    const message = (error as Error).message;
    expect(message).toContain(`echoed ${tokens[0]}`);
    expect(message).toContain("[redacted]");
    for (const token of tokens.slice(1)) {
      expect(message).not.toContain(token);
      expect(message).not.toContain(token.slice(-12));
    }
  });

  // If this test fails because it is brittle, delete it.
  test.each([
    ["Bun 1.4", TypeError, ["ECONNREFUSED", "ECONNREFUSED"]],
    ["Bun 1.3", Error, ["ConnectionRefused", "ConnectionRefused"]],
    ["Bun 1.3, a name that does not resolve", Error, ["ConnectionRefused", "FailedToOpenSocket"]],
  ] as const)(
    "a send to a listener that refuses its connection on every attempt (%s) is refused, not unconfirmed",
    async (_, Thrown, codes) => {
      let calls = 0;
      const client = createEnvoyClient({
        baseUrl: "http://listener",
        fetch: (async () => {
          const code = codes[calls % codes.length];
          calls += 1;
          throw Object.assign(new Thrown("Unable to connect"), { code });
        }) as unknown as typeof fetch,
      });
      const error = await client
        .send({ sourceSessionID: "ses_source", targetSessionID: "ses_target", message: "hello" })
        .catch((caught: unknown) => caught);
      expect(calls).toBe(2);
      expect(error).not.toBeInstanceOf(EnvoySendUnconfirmedError);
      expect((error as Error).message).toBe(
        `POST http://listener/v1/messages/send got no answer: ${codes[1]}`
      );
    }
  );

  test("a send whose 2xx answer does not parse is not confirmed delivered", async () => {
    const recorded = recordFetch([new Response("{", { status: 200 })]);
    const client = createEnvoyClient({ baseUrl: "http://listener", fetch: recorded.fetch });

    const error = await client
      .send({ sourceSessionID: "ses_sender", targetSessionID: "ses_target", message: "hello" })
      .then(
        () => undefined,
        (thrown: unknown) => thrown
      );

    expect(error).toBeInstanceOf(EnvoySendUnconfirmedError);
    expect((error as EnvoySendUnconfirmedError).last).toBeInstanceOf(SyntaxError);
  });

  test("a send under a key no repeat is recognised by does not call a resend safe", async () => {
    const client = createEnvoyClient({
      baseUrl: "http://listener",
      fetch: async () => {
        throw new TypeError("connection refused");
      },
    });

    for (const [targetSessionID, idempotencyKey] of [
      ["ses_target", "retry-1"],
      ["ses.dotted", "0f6c1e3a-7d2b-4c8e-9a51-3b7e2d4f6a80"],
    ] as const) {
      const error = await client
        .send({ sourceSessionID: "ses_sender", targetSessionID, message: "hello", idempotencyKey })
        .then(
          () => undefined,
          (thrown: unknown) => thrown
        );

      expect(error).toMatchObject({ resendSafe: false });
      expect((error as Error).message).toEndWith(
        `Envoy cannot recognise a resend under idempotency_key ${idempotencyKey} as a repeat ` +
          "(the key is not a lower-case UUID, or the session id holds a dot): ask the recipient " +
          "whether it arrived before sending it again."
      );
    }
  });

  test("a send whose last attempt the listener answered with a 5xx is not confirmed delivered", async () => {
    const refusal = () =>
      Response.json(
        { error: "envoy: the message bus did not answer: context deadline exceeded" },
        { status: 503 }
      );
    const recorded = recordFetch([refusal(), refusal()]);
    const client = createEnvoyClient({ baseUrl: "http://listener", fetch: recorded.fetch });

    const error = await client
      .send({ sourceSessionID: "ses_sender", targetSessionID: "ses_target", message: "hello" })
      .then(
        () => undefined,
        (thrown: unknown) => thrown
      );

    expect(recorded.requests).toHaveLength(2);
    expect(error).toBeInstanceOf(EnvoySendUnconfirmedError);
    const unconfirmed = error as EnvoySendUnconfirmedError;
    expect(unconfirmed.last).toBeInstanceOf(EnvoyApiError);
    expect((unconfirmed.last as EnvoyApiError).details.status).toBe(503);
    expect(unconfirmed.message).toStartWith(
      "The send to ses_target is not confirmed delivered: the listener answered 503 " +
        "(envoy: the message bus did not answer: context deadline exceeded) on the last of 2 " +
        "attempts. It may or may not have arrived. Sending it again with idempotency_key "
    );
  });

  const NOT_SENT_ERROR =
    `${MESSAGE_NOT_SENT_PREFIX}: nothing was sent: the deployed stream does not capture a topic ` +
    "this build stores (stream ENVOY_NOTIFICATIONS, topic notifications.agent.ses_target)";
  const notSent = () =>
    Response.json({ error: NOT_SENT_ERROR }, { status: 503, headers: { "Retry-After": "1" } });

  test("a send the listener did not send on any attempt is that answer: nothing was stored", async () => {
    const recorded = recordFetch([notSent(), notSent()]);
    const client = createEnvoyClient({ baseUrl: "http://listener", fetch: recorded.fetch });

    const error = await client
      .send({ sourceSessionID: "ses_sender", targetSessionID: "ses_target", message: "hello" })
      .then(
        () => undefined,
        (thrown: unknown) => thrown
      );

    expect(recorded.requests).toHaveLength(2);
    const first: unknown = await recorded.requests[0]?.json();
    expect(first).toMatchObject({ idempotency_key: expect.any(String) });
    expect(await recorded.requests[1]?.json()).toEqual(first);
    expect(error).not.toBeInstanceOf(EnvoySendUnconfirmedError);
    expect(error).toBeInstanceOf(EnvoyApiError);
    expect(error).toMatchObject({ notSent: true, details: { status: 503 } });
    expect((error as Error).message).toBe(NOT_SENT_ERROR);
  });

  test("a send not sent after an unanswered attempt stays unconfirmed: that attempt may have stored it", async () => {
    let calls = 0;
    const client = createEnvoyClient({
      baseUrl: "http://listener",
      fetch: async () => {
        calls += 1;
        if (calls === 1) throw new DOMException("The operation timed out.", "TimeoutError");
        return notSent();
      },
    });

    const error = await client
      .send({ sourceSessionID: "ses_sender", targetSessionID: "ses_target", message: "hello" })
      .then(
        () => undefined,
        (thrown: unknown) => thrown
      );

    expect(calls).toBe(2);
    expect(error).toBeInstanceOf(EnvoySendUnconfirmedError);
    expect((error as Error).message).toContain("It may or may not have arrived.");
  });

  test("a publish the listener did not send on any attempt is that answer: nothing was stored", async () => {
    const recorded = recordFetch([notSent(), notSent()]);
    const client = createEnvoyClient({ baseUrl: "http://listener", fetch: recorded.fetch });

    const error = await client
      .publish({ sourceSessionID: "ses_sender", topic: "notifications.team.x", message: "hello" })
      .then(
        () => undefined,
        (thrown: unknown) => thrown
      );

    expect(recorded.requests).toHaveLength(2);
    expect(error).toBeInstanceOf(EnvoyApiError);
    expect(error).toMatchObject({ notSent: true, details: { status: 503 } });
    expect((error as Error).message).toBe(NOT_SENT_ERROR);
  });

  test("a publish not sent after a 5xx does not say nothing was stored", async () => {
    const recorded = recordFetch([
      Response.json(
        { error: "envoy: the message bus did not answer: context deadline exceeded" },
        { status: 503 }
      ),
      notSent(),
    ]);
    const client = createEnvoyClient({ baseUrl: "http://listener", fetch: recorded.fetch });

    const error = await client
      .publish({ sourceSessionID: "ses_sender", topic: "notifications.team.x", message: "hello" })
      .then(
        () => undefined,
        (thrown: unknown) => thrown
      );

    expect(recorded.requests).toHaveLength(2);
    expect(error).toBeInstanceOf(EnvoyApiError);
    expect(error).toMatchObject({ notSent: false, details: { status: 503 } });
    expect((error as Error).message).toBe(
      "envoy: the message bus did not answer: context deadline exceeded; the retry failed: " +
        `${NOT_SENT_ERROR} An earlier attempt got no answer, a 5xx or a 408, so that attempt may have ` +
        "stored the message."
    );
  });

  test("a publish whose retry is refused keeps the answer that it may be stored, and names the refusal", async () => {
    const maybe = "envoy: the message bus did not answer: the stream may hold the message";
    const refused = () =>
      Response.json({ error: "no holder for role reviewer", reason: "unclaimed" }, { status: 404 });
    const publish = async (first: () => Promise<Response>) => {
      const recorded = recordFetch([refused(), refused()]);
      let calls = 0;
      const client = createEnvoyClient({
        baseUrl: "http://listener",
        fetch: async (input, init) => {
          calls += 1;
          return calls === 1 ? first() : recorded.fetch(input, init);
        },
      });
      const error = await client
        .publish({
          sourceSessionID: "ses_sender",
          topic: "notifications.role.reviewer",
          message: "hi",
        })
        .then(
          () => undefined,
          (thrown: unknown) => thrown as Error
        );
      return { calls, error };
    };
    const refusal = "the retry was refused: no holder for role reviewer (reason: unclaimed)";

    const answered = await publish(async () =>
      Response.json({ error: maybe, code: "maybe_stored" }, { status: 503 })
    );
    expect(answered.calls).toBe(2);
    expect(answered.error).toMatchObject({ code: "maybe_stored", details: { status: 503 } });
    expect(answered.error?.message).toBe(`${maybe}; ${refusal}`);
    expect(lastAnswerOf(answered.error)).toMatchObject({
      reason: "unclaimed",
      details: { status: 404 },
    });

    const unanswered = await publish(async () => {
      throw new DOMException("the listener did not answer", "TimeoutError");
    });
    expect(unanswered.calls).toBe(2);
    expect(unanswered.error).toBeInstanceOf(EnvoyUnansweredError);
    expect(unanswered.error?.message).toEndWith(`; ${refusal}`);

    const control = await publish(async () => refused());
    expect(control.calls).toBe(1);
    expect(control.error).toMatchObject({ reason: "unclaimed", details: { status: 404 } });
    expect(control.error?.message).toBe("no holder for role reviewer (reason: unclaimed)");
  });

  describe("a publish that may be stored keeps that answer when its retry ends in", () => {
    const maybe = "envoy: the message bus did not answer: the stream may hold the message";
    const answer = (status: number, body: Record<string, unknown>) => () =>
      Response.json(body, { status });
    const retries: {
      name: string;
      retry: () => Response;
      ends: string;
      answered?: Record<string, unknown>;
    }[] = [
      {
        name: "404",
        retry: answer(404, { error: "no holder for role reviewer", reason: "unclaimed" }),
        ends: "the retry was refused: no holder for role reviewer",
        answered: { reason: "unclaimed", details: { status: 404 } },
      },
      {
        name: "408",
        retry: answer(408, { error: "upstream request timeout" }),
        ends: "the retry failed: upstream request timeout",
        answered: { details: { status: 408 } },
      },
      {
        name: "429",
        retry: answer(429, { error: "too many messages", reason: "sender_rate_limited" }),
        ends: "the retry was refused: too many messages",
        answered: { reason: "sender_rate_limited", details: { status: 429 } },
      },
      {
        name: "500",
        retry: answer(500, { error: "internal error" }),
        ends: "the retry failed: internal error",
        answered: { details: { status: 500 } },
      },
      {
        name: "503 not sent",
        retry: notSent,
        ends: `the retry failed: ${NOT_SENT_ERROR}`,
        answered: { notSent: false, details: { status: 503 } },
      },
      {
        name: "504 delivery_failed",
        retry: answer(504, {
          error: "role reviewer: event e1 was not stored for its holder ses_a within 4s",
          reason: "delivery_failed",
        }),
        ends: "the retry failed: role reviewer: event e1 was not stored for its holder ses_a within 4s",
        answered: { reason: "delivery_failed", details: { status: 504 } },
      },
      {
        name: "no answer in time",
        retry: () => {
          throw new DOMException("The operation timed out.", "TimeoutError");
        },
        ends: "the retry failed: ",
      },
      {
        name: "never reached",
        retry: () => {
          throw Object.assign(new TypeError("Unable to connect."), { code: "ECONNREFUSED" });
        },
        ends: "the retry failed: ",
      },
    ];
    test.each(retries)("$name", async ({ retry, ends, answered }) => {
      let calls = 0;
      const client = createEnvoyClient({
        baseUrl: "http://listener",
        fetch: (async () => {
          calls += 1;
          return calls === 1 ? answer(503, { error: maybe, code: "maybe_stored" })() : retry();
        }) as unknown as typeof fetch,
      });
      const error = await client
        .publish({
          sourceSessionID: "ses_sender",
          topic: "notifications.role.reviewer",
          message: "hi",
        })
        .then(
          () => undefined,
          (thrown: unknown) => thrown as Error
        );
      expect(calls).toBe(2);
      expect(error).toMatchObject({ code: "maybe_stored", details: { status: 503 } });
      expect(error?.message).toStartWith(`${maybe}; ${ends}`);
      expect(mayHaveReachedListener(error)).toBe(true);
      expect(lastAnswerOf(error)).toMatchObject(answered ?? { code: "maybe_stored" });
    });
  });

  describe("a publish refused by a full stream whose retry may be stored reports the retry when it ends in", () => {
    const full = "envoy: the message bus refused the message because its stream is full";
    const maybe = "envoy: the message bus did not answer: the stream may hold the message";
    const publish = async (retry: () => Response) => {
      let calls = 0;
      const client = createEnvoyClient({
        baseUrl: "http://listener",
        fetch: (async () => {
          calls += 1;
          return calls === 1 ? Response.json({ error: full }, { status: 503 }) : retry();
        }) as unknown as typeof fetch,
      });
      const error = await client
        .publish({ sourceSessionID: "ses_sender", topic: "notifications.team.x", message: "hi" })
        .then(
          () => undefined,
          (thrown: unknown) => thrown as Error
        );
      expect(calls).toBe(2);
      return error;
    };

    test("503 maybe_stored", async () => {
      const error = await publish(() =>
        Response.json({ error: maybe, code: "maybe_stored" }, { status: 503 })
      );
      expect(error).toMatchObject({ code: "maybe_stored", details: { status: 503 } });
      expect(error?.message).toStartWith(maybe);
    });

    test("no answer in time", async () => {
      const error = await publish(() => {
        throw new DOMException("The operation timed out.", "TimeoutError");
      });
      expect(error).toBeInstanceOf(EnvoyUnansweredError);
      expect(mayHaveReachedListener(error)).toBe(true);
    });

    test("control: a full stream again, where the first answer stands", async () => {
      const error = await publish(() =>
        Response.json({ error: `${full}: again` }, { status: 503 })
      );
      expect((error as EnvoyApiError).code).toBeUndefined();
      expect(error?.message).toBe(`${full}; the retry failed: ${full}: again`);
    });
  });

  test("a publish whose retry never reaches the listener keeps the answer that it may be stored", async () => {
    const maybe = "envoy: the message bus did not answer: the stream may hold the message";
    const mintFailure = "the broker did not answer";
    const failures: Record<string, { retry: () => Response; mintFails: boolean; ends: string }> = {
      "a credential that cannot be renewed, answered 401 without it": {
        retry: () => Response.json({ error: "unauthorized" }, { status: 401 }),
        mintFails: true,
        ends: "answered 401, and this machine's Envoy credential could not be minted",
      },
      "a connection that is refused": {
        retry: () => {
          throw Object.assign(new TypeError("Unable to connect."), { code: "ECONNREFUSED" });
        },
        mintFails: false,
        ends: "got no answer: ECONNREFUSED",
      },
    };
    for (const [name, failure] of Object.entries(failures)) {
      let calls = 0;
      let minted = 0;
      const client = createEnvoyClient({
        baseUrl: "http://listener",
        credential: {
          ...bearerCredential("listener-token"),
          headers: () => {
            minted += 1;
            if (minted > 1 && failure.mintFails) throw new Error(mintFailure);
            return { Authorization: "Bearer listener-token" };
          },
        },
        fetch: (async () => {
          calls += 1;
          return calls === 1
            ? Response.json({ error: maybe, code: "maybe_stored" }, { status: 503 })
            : failure.retry();
        }) as unknown as typeof fetch,
      });
      const error = await client
        .publish({ sourceSessionID: "ses_sender", topic: "notifications.team.x", message: "hi" })
        .then(
          () => undefined,
          (thrown: unknown) => thrown as Error
        );
      expect(calls, name).toBe(2);
      expect(error, name).toMatchObject({ code: "maybe_stored", details: { status: 503 } });
      expect(error?.message, name).toStartWith(`${maybe}; the retry failed: `);
      expect(error?.message, name).toContain(failure.ends);
      for (let at: unknown = error; at instanceof Error; at = at.cause)
        expect(at.message, name).not.toContain(mintFailure);
    }
  });

  test("a send not sent after a 408 is sent again and stays unconfirmed: the 408 may have stored it", async () => {
    const recorded = recordFetch([
      Response.json({ error: "upstream request timeout" }, { status: 408 }),
      notSent(),
    ]);
    const client = createEnvoyClient({ baseUrl: "http://listener", fetch: recorded.fetch });

    const error = await client
      .send({ sourceSessionID: "ses_sender", targetSessionID: "ses_target", message: "hello" })
      .then(
        () => undefined,
        (thrown: unknown) => thrown
      );

    expect(recorded.requests).toHaveLength(2);
    expect(error).toBeInstanceOf(EnvoySendUnconfirmedError);
  });

  test("a 408 after the listener's not-sent answer makes the send unconfirmed", async () => {
    const recorded = recordFetch([
      notSent(),
      Response.json({ error: "upstream request timeout" }, { status: 408 }),
    ]);
    const client = createEnvoyClient({ baseUrl: "http://listener", fetch: recorded.fetch });

    const error = await client
      .send({ sourceSessionID: "ses_sender", targetSessionID: "ses_target", message: "hello" })
      .then(
        () => undefined,
        (thrown: unknown) => thrown
      );

    expect(recorded.requests).toHaveLength(2);
    expect(error).toBeInstanceOf(EnvoySendUnconfirmedError);
  });

  test("a send the listener refused with a 4xx is that refusal, sent once", async () => {
    const recorded = recordFetch([
      Response.json({ error: "no live session ses_target" }, { status: 404 }),
    ]);
    const client = createEnvoyClient({ baseUrl: "http://listener", fetch: recorded.fetch });

    const error = await client
      .send({ sourceSessionID: "ses_sender", targetSessionID: "ses_target", message: "hello" })
      .then(
        () => undefined,
        (thrown: unknown) => thrown
      );

    expect(recorded.requests).toHaveLength(1);
    expect(error).toBeInstanceOf(EnvoyApiError);
    expect(error).not.toBeInstanceOf(EnvoySendUnconfirmedError);
    expect((error as Error).message).toBe("no live session ses_target");
  });

  // If this test fails because it is brittle, delete it.
  test("a send answered with an outage on every attempt: a 408 or a 5xx is unconfirmed, a 429 is one request", async () => {
    const outcomes: Record<number, readonly [number, string]> = {};
    for (const status of [408, 429, 500, 501, 503]) {
      const recorded = recordFetch(
        Array.from({ length: 2 }, () => Response.json({ error: `answered ${status}` }, { status }))
      );
      const client = createEnvoyClient({ baseUrl: "http://listener", fetch: recorded.fetch });
      const error = await client
        .send({ sourceSessionID: "ses_sender", targetSessionID: "ses_target", message: "hello" })
        .then(
          () => undefined,
          (thrown: unknown) => thrown
        );
      outcomes[status] = [recorded.requests.length, (error as Error).name];
    }
    expect(outcomes).toEqual({
      408: [2, "EnvoySendUnconfirmedError"],
      429: [1, "EnvoyApiError"],
      500: [2, "EnvoySendUnconfirmedError"],
      501: [2, "EnvoySendUnconfirmedError"],
      503: [2, "EnvoySendUnconfirmedError"],
    });
  });

  const RATE_LIMITED_SENTENCE =
    "Your sending is rate limited. This message was not sent. This listener lets one session " +
    "send 4 messages a minute and 2 at once. You can send it again after 15 seconds.";
  const RATE_LIMITED_BODY = {
    error: RATE_LIMITED_SENTENCE,
    reason: "sender_rate_limited",
    retry_after_seconds: 15,
    messages_per_minute: 4,
    burst: 2,
  };

  test("a send whose sender is rate limited is that refusal, with its wait, after one request", async () => {
    const recorded = recordFetch([Response.json(RATE_LIMITED_BODY, { status: 429 })]);
    const client = createEnvoyClient({ baseUrl: "http://listener", fetch: recorded.fetch });

    const error = await client
      .send({ sourceSessionID: "ses_sender", targetSessionID: "ses_target", message: "hello" })
      .then(
        () => undefined,
        (thrown: unknown) => thrown
      );

    expect(recorded.requests).toHaveLength(1);
    expect(error).toBeInstanceOf(EnvoyApiError);
    expect(error).not.toBeInstanceOf(EnvoySendUnconfirmedError);
    expect(error).toMatchObject({ reason: "sender_rate_limited", retryAfterSeconds: 15 });
    expect((error as Error).message).toBe(`${RATE_LIMITED_SENTENCE} (reason: sender_rate_limited)`);
  });

  test("a publish whose sender is rate limited is that refusal, with its wait, after one request", async () => {
    const recorded = recordFetch([Response.json(RATE_LIMITED_BODY, { status: 429 })]);
    const client = createEnvoyClient({ baseUrl: "http://listener", fetch: recorded.fetch });

    const error = await client
      .publish({ sourceSessionID: "ses_sender", topic: "notifications.team.x", message: "hello" })
      .then(
        () => undefined,
        (thrown: unknown) => thrown
      );

    expect(recorded.requests).toHaveLength(1);
    expect(error).toBeInstanceOf(EnvoyApiError);
    expect(error).toMatchObject({ reason: "sender_rate_limited", retryAfterSeconds: 15 });
    expect((error as Error).message).toBe(`${RATE_LIMITED_SENTENCE} (reason: sender_rate_limited)`);
  });

  test("a refusal whose body does not arrive is still the listener's refusal, sent once", async () => {
    let calls = 0;
    const client = createEnvoyClient({
      baseUrl: "http://listener",
      fetch: async () => {
        calls += 1;
        const body = new ReadableStream({
          pull(controller) {
            controller.error(new TypeError("body lost"));
          },
        });
        return new Response(body, { status: 409 });
      },
    });

    const error = await client
      .send({ sourceSessionID: "ses_sender", targetSessionID: "ses_target", message: "hello" })
      .then(
        () => undefined,
        (thrown: unknown) => thrown
      );

    expect(calls).toBe(1);
    expect(error).toBeInstanceOf(EnvoyApiError);
    expect((error as EnvoyApiError).details.status).toBe(409);
  });

  test("a resend under the named key sends that key and reports the listener's repeat", async () => {
    const key = "0f6c1e3a-7d2b-4c8e-9a51-3b7e2d4f6a80";
    const recorded = recordFetch([
      jsonResponse({
        event_id: "event-resent",
        source: "agent",
        source_event_id: "agent.ses_sender.event-resent",
        source_session: "ses_sender",
        topic: "notifications.agent.ses_target",
        dedupe_key: `agent.ses_target.${key}`,
        issued_at: 1,
        payload_summary: "hello",
        trace_id: "trace-resent",
        recipient: "ses_target",
        duplicate: true,
      }),
    ]);
    const client = createEnvoyClient({ baseUrl: "http://listener", fetch: recorded.fetch });

    const result = await client.send({
      sourceSessionID: "ses_sender",
      targetSessionID: "ses_target",
      message: "hello",
      idempotencyKey: key,
    });

    expect(await recorded.requests[0]?.json()).toMatchObject({ idempotency_key: key });
    expect(result).toMatchObject({ recipient: "ses_target", confirmed: true, duplicate: true });
  });

  test("retries a delivered publish with one generated idempotency key", async () => {
    const idempotencyKeys: string[] = [];
    const client = createEnvoyClient({
      baseUrl: "http://listener",
      fetch: async (_input, init) => {
        const body = JSON.parse(String(init?.body)) as { readonly idempotency_key?: string };
        if (typeof body.idempotency_key !== "string") {
          return new Response("idempotency key required", { status: 400 });
        }
        idempotencyKeys.push(body.idempotency_key);
        if (idempotencyKeys.length === 1) {
          throw new TypeError("response lost after delivery");
        }
        if (body.idempotency_key !== idempotencyKeys[0]) {
          return new Response("duplicate message", { status: 409 });
        }
        return jsonResponse({
          event_id: "event-published",
          source: "agent",
          source_event_id: "agent.sender.event-published",
          source_session: "ses_sender",
          topic: "notifications.role.legion-reviewer",
          dedupe_key: "event-published",
          issued_at: 1,
          payload_summary: "review this",
          trace_id: "trace-published",
        });
      },
    });

    await client.publish({
      sourceSessionID: "ses_sender",
      topic: "notifications.role.legion-reviewer",
      message: "review this",
    });

    expect(idempotencyKeys).toHaveLength(2);
    expect(idempotencyKeys[1]).toBe(idempotencyKeys[0]);
  });

  test("serializes all additive message fields and retains role holder results", async () => {
    const recorded = recordFetch([
      jsonResponse({
        event_id: "event-role",
        source: "agent",
        source_event_id: "agent.sender.event-role",
        source_session: "01a00000-0000-7000-0000-000000000001",
        topic: "notifications.role.legion-reviewer",
        dedupe_key: "event-role",
        issued_at: 1,
        payload_summary: "review this",
        trace_id: "trace-role",
        holder: "01a01111-2222-7333-4444-555555555555",
      }),
    ]);
    const client = createEnvoyClient({ baseUrl: "http://listener", fetch: recorded.fetch });

    const result = await client.publish({
      sourceSessionID: "01a00000-0000-7000-0000-000000000001",
      topic: "notifications.role.legion-reviewer",
      message: "review this",
      inReplyTo: "event-before",
      supersedes: "event-obsolete",
      urgency: "blocking",
      expectsReply: "required",
      expiresAt: Date.parse("2026-09-07T05:00:00Z"),
    });

    expect(await recorded.requests[0]?.json()).toMatchObject({
      in_reply_to: "event-before",
      supersedes: "event-obsolete",
      urgency: "blocking",
      expects_reply: "required",
      expires_at: Date.parse("2026-09-07T05:00:00Z"),
    });
    expect(result).toMatchObject({
      envelope: { event_id: "event-role" },
      holder: "01a01111-2222-7333-4444-555555555555",
    });
  });

  test("uses listener directory and title session filters and gets a live role holder", async () => {
    const recorded = recordFetch([
      jsonResponse([
        {
          session_id: "01a00000-0000-7000-0000-000000000001",
          machine_id: "example-host",
          dir: "/work/example",
          port: 0,
          title: "Reviewer",
          topics: ["notifications.role.legion-reviewer"],
          roles: ["legion-reviewer"],
          self_subscribed: true,
          last_seen: 42,
        },
      ]),
      jsonResponse({
        role: "legion-reviewer",
        holder: "01a00000-0000-7000-0000-000000000001",
        last_seen: 42,
      }),
    ]);
    const client = createEnvoyClient({ baseUrl: "http://listener", fetch: recorded.fetch });

    const sessions = await client.listSessions({ directory: "example", title: "Review" });
    const role = await client.getRole("legion-reviewer");

    expect(sessions[0]).toMatchObject({ roles: ["legion-reviewer"], last_seen: 42 });
    expect(recorded.requests[0]?.url).toBe("http://listener/v1/sessions?dir=example&title=Review");
    expect(role).toEqual({
      role: "legion-reviewer",
      holder: "01a00000-0000-7000-0000-000000000001",
      last_seen: 42,
      state: "live",
      holder_state: undefined,
    });
    expect(recorded.requests[1]?.url).toBe("http://listener/v1/roles/legion-reviewer");
  });

  test("a role lookup gives the holder's process, and parses an answer naming none", async () => {
    const recorded = recordFetch([
      jsonResponse({
        role: "controller",
        holder: "ses_holder",
        last_seen: 42,
        state: "live",
        client_instance_id: "0f8c2b1a4d6e7f90",
      }),
      jsonResponse({ role: "controller", holder: "ses_holder", last_seen: 42, state: "live" }),
    ]);
    const client = createEnvoyClient({ baseUrl: "http://listener", fetch: recorded.fetch });

    const named = await client.getRole("controller");
    const unnamed = await client.getRole("controller");

    expect(named.client_instance_id).toBe("0f8c2b1a4d6e7f90");
    expect(unnamed.client_instance_id).toBeUndefined();
    expect(unnamed).toMatchObject({ role: "controller", holder: "ses_holder" });
  });

  test("surfaces listener error text and expected fields without retrying a 400", async () => {
    const recorded = recordFetch([
      Response.json(
        {
          error: "message must not be empty",
          expected: ["message"],
        },
        { status: 400 }
      ),
    ]);
    const client = createEnvoyClient({ baseUrl: "http://listener", fetch: recorded.fetch });

    await expect(
      client.publish({
        sourceSessionID: "01a00000-0000-7000-0000-000000000001",
        topic: "notifications.role.legion-reviewer",
        message: "",
        urgency: "low",
      })
    ).rejects.toThrow("message must not be empty (expected: message)");
    expect(recorded.requests).toHaveLength(1);
  });
  test("sends the token it is given as a bearer token to the listener", async () => {
    const recorded = recordFetch([new Response(null, { status: 200 })]);
    const listenerToken = fixtureSecret("listener");
    const client = createEnvoyClient({
      baseUrl: "http://listener",
      fetch: recorded.fetch,
      credential: bearerCredential(listenerToken),
    });

    await client.unregisterSession({ sessionID: "ses_closed" });

    expect(recorded.requests[0]?.headers.get("Authorization")).toBe(`Bearer ${listenerToken}`);
  });

  test("sends no Authorization header without a token, whatever ENVOY_TOKEN says", async () => {
    const previous = process.env.ENVOY_TOKEN;
    const environmentToken = fixtureSecret("envoy");
    process.env.ENVOY_TOKEN = environmentToken;
    try {
      const recorded = recordFetch([new Response(null, { status: 200 })]);
      const client = createEnvoyClient({ baseUrl: "http://listener", fetch: recorded.fetch });

      await client.unregisterSession({ sessionID: "ses_closed" });

      expect(recorded.requests[0]?.headers.has("Authorization")).toBe(false);
    } finally {
      if (previous === undefined) delete process.env.ENVOY_TOKEN;
      else process.env.ENVOY_TOKEN = previous;
    }
  });

  test("a credential this machine could not mint leaves a listener that asks for none working", async () => {
    const unmintable: RequestCredential = {
      scheme: "DPoP",
      headers: () => Promise.reject(new LoggableError("the secrets broker did not answer")),
      secret: () => "",
    };
    const open = recordFetch([new Response(null, { status: 200 })]);
    const client = createEnvoyClient({
      baseUrl: "http://listener",
      fetch: open.fetch,
      credential: unmintable,
    });

    await client.unregisterSession({ sessionID: "ses_closed" });

    expect(open.requests[0]?.headers.has("Authorization")).toBe(false);

    const closed = recordFetch([
      new Response(null, { status: 401 }),
      new Response(null, { status: 401 }),
    ]);
    await expect(
      createEnvoyClient({
        baseUrl: "http://listener",
        fetch: closed.fetch,
        credential: unmintable,
      }).unregisterSession({ sessionID: "ses_closed" })
    ).rejects.toThrow("the secrets broker did not answer");
  });

  const user = "user-7f2a";
  const pw = "pw-4c7e19";
  test.each([
    ["a user and a password", `http://${user}:${pw}@listener`, pw],
    ["a password holding an '@' and no host", `http://${user}:p@ssw0rdTAIL7c`, "ssw0rdtail7c"],
  ])(
    "names a listener URL that carries %s by its fixed phrase in the errors it throws",
    async (_, baseUrl, secret) => {
      const unmintable: RequestCredential = {
        scheme: "DPoP",
        headers: () => Promise.reject(new LoggableError("the secrets broker did not answer")),
        secret: () => "",
      };
      const refused = recordFetch([new Response("no such route", { status: 404 })]);
      const closed = recordFetch([new Response(null, { status: 401 })]);
      const lost = (async () => {
        throw Object.assign(new TypeError(`getaddrinfo ENOTFOUND ${secret}`), {
          code: "ENOTFOUND",
          syscall: "getaddrinfo",
        });
      }) as unknown as typeof fetch;
      const failure = (call: Promise<unknown>) =>
        call.then(
          () => "",
          (error: unknown) => {
            const texts: string[] = [];
            for (let at: unknown = error; at instanceof Error; at = at.cause)
              texts.push(at.message);
            return texts.join(" <- ");
          }
        );

      const messages = [
        await failure(
          createEnvoyClient({ baseUrl, fetch: refused.fetch, retry: false }).getInterest(
            "ses_sender"
          )
        ),
        await failure(
          createEnvoyClient({
            baseUrl,
            fetch: closed.fetch,
            credential: unmintable,
            retry: false,
          }).getInterest("ses_sender")
        ),
        await failure(
          createEnvoyClient({ baseUrl, fetch: lost, retry: false }).getInterest("ses_sender")
        ),
      ];

      const shown = `the configured Envoy URL ${URL_NOT_PRINTED}`;
      expect(refused.requests[0]?.url.toLowerCase()).toBe(
        `${baseUrl}/v1/interests/ses_sender`.toLowerCase()
      );
      expect(messages[0]).toContain(
        `GET ${shown} failed with 404: a body that is not the listener's error JSON ("no such route")`
      );
      expect(messages[1]).toContain(
        `GET ${shown} answered 401, and this machine's Envoy credential could not be minted: ` +
          "the secrets broker did not answer"
      );
      expect(messages[2]).toContain(`GET ${shown} got no answer: getaddrinfo ENOTFOUND`);
      for (const message of messages) {
        expect(message).not.toContain("user-7f2a");
        expect(message.toLowerCase()).not.toContain(secret.toLowerCase());
      }
    }
  );

  test("a call none of whose attempts reached the listener throws EnvoyUnreachedError, and one an attempt of which may have reached it throws EnvoyUnansweredError", async () => {
    const unresolved = () =>
      Object.assign(new TypeError("getaddrinfo ENOTFOUND listener"), {
        code: "ENOTFOUND",
        syscall: "getaddrinfo",
      });
    const refused = () =>
      Object.assign(new TypeError("Unable to connect. Is the computer able to access the url?"), {
        code: "ECONNREFUSED",
      });
    const timedOut = () => new DOMException("The operation timed out.", "TimeoutError");
    const failing = (...failures: (() => Error)[]) =>
      (async () => {
        const failure = failures.shift();
        if (failure === undefined) throw new Error("test fetch received an unexpected request");
        throw failure();
      }) as unknown as typeof fetch;
    const failureOf = (fetch: typeof globalThis.fetch) =>
      createEnvoyClient({ baseUrl: "http://listener", fetch })
        .getInterest("ses_sender")
        .then(
          () => undefined,
          (error: unknown) => error
        );

    const unreached = await failureOf(failing(unresolved, refused));
    expect(unreached).toBeInstanceOf(EnvoyUnreachedError);
    expect((unreached as Error).message).toBe(
      "GET http://listener/v1/interests/ses_sender got no answer: ECONNREFUSED"
    );
    expect(await failureOf(failing(refused, unresolved))).toBeInstanceOf(EnvoyUnreachedError);
    expect(mayHaveReachedListener(unreached)).toBe(false);

    const mayHaveReached = await failureOf(failing(timedOut, unresolved));
    expect(mayHaveReached).toBeInstanceOf(EnvoyUnansweredError);
    expect(mayHaveReachedListener(mayHaveReached)).toBe(true);
    expect((mayHaveReached as Error).message).toBe(
      "GET http://listener/v1/interests/ses_sender got no answer: getaddrinfo ENOTFOUND"
    );
    expect(await failureOf(failing(timedOut, timedOut))).toBeInstanceOf(EnvoyUnansweredError);
  });

  test("a subscription whose fence closes after its first attempt sends no second attempt", async () => {
    let attempts = 0;
    let fenced = false;
    const client = createEnvoyClient({
      baseUrl: "http://listener",
      fetch: (async () => {
        attempts += 1;
        fenced = true;
        throw new DOMException("The operation timed out.", "TimeoutError");
      }) as unknown as typeof fetch,
    });
    const failure = await client
      .subscribe({
        sessionID: "ses_sender",
        directory: "/work",
        topics: [],
        port: 0,
        title: "",
        driving: false,
        delivery: DELIVERY_REQUEST,
        plugin: PLUGIN,
        transcriptSources: { kind: "none" },
        fenced: () => fenced,
      })
      .catch((error: unknown) => error);
    expect(attempts).toBe(1);
    expect(failure).toBeInstanceOf(EnvoyUnansweredError);
  });

  test("a call whose first attempt got no answer and whose last was not sent throws EnvoyUnansweredError", async () => {
    let minted = 0;
    const credential: RequestCredential = {
      ...bearerCredential("listener-token"),
      allowAnonymousFallback: false,
      headers: () => {
        minted += 1;
        if (minted > 1) throw new Error("the credential could not be minted");
        return { Authorization: "Bearer listener-token" };
      },
    };
    const failure = await createEnvoyClient({
      baseUrl: "http://listener",
      credential,
      fetch: (async () => {
        throw new DOMException("The operation timed out.", "TimeoutError");
      }) as unknown as typeof fetch,
    })
      .getInterest("ses_sender")
      .then(
        () => undefined,
        (error: unknown) => error
      );
    expect(minted).toBe(2);
    expect(failure).toBeInstanceOf(EnvoyUnansweredError);
    expect(mayHaveReachedListener(failure)).toBe(true);
  });

  test("a role claim of separate requests throws EnvoyUnreachedError only when none of them reached the listener, EnvoyUnansweredError once one got no answer whatever route the later ones take, and the error its last request built", async () => {
    useRowGuard(10_000);
    jest.useFakeTimers();
    const unresolved = () =>
      Object.assign(new TypeError("getaddrinfo ENOTFOUND listener"), {
        code: "ENOTFOUND",
        syscall: "getaddrinfo",
      });
    const timedOut = () => new DOMException("The operation timed out.", "TimeoutError");
    const claimFailure = async (...answers: (() => Error | Response)[]): Promise<unknown> => {
      const client = createEnvoyClient({
        baseUrl: "http://listener",
        fetch: (async () => {
          const answer = (answers.length > 1 ? answers.shift() : answers[0])?.();
          if (answer instanceof Response) return answer;
          throw answer;
        }) as unknown as typeof fetch,
      });
      let outcome: unknown;
      void client
        .setRole({
          sessionID: "ses_worker",
          role: "controller",
          retryUnansweredConditionally: true,
        })
        .then(
          () => {
            outcome = "claimed";
          },
          (error: unknown) => {
            outcome = error;
          }
        );
      await turnsUntil("the claim to end", () => outcome !== undefined, {
        each: () => jest.advanceTimersByTime(50),
      });
      return outcome;
    };

    const unreachedClaim = await claimFailure(unresolved);
    expect(unreachedClaim).toBeInstanceOf(EnvoyUnreachedError);
    let unreachedRead: unknown;
    void createEnvoyClient({
      baseUrl: "http://listener",
      fetch: (async () => {
        throw unresolved();
      }) as unknown as typeof fetch,
    })
      .getInterest("ses_worker")
      .catch((error: unknown) => {
        unreachedRead = error;
      });
    await turnsUntil("the read to end", () => unreachedRead !== undefined, {
      each: () => jest.advanceTimersByTime(50),
    });
    const builtAt = (error: unknown) => (error as Error).stack?.split("\n")[1]?.trim();
    expect(builtAt(unreachedClaim)).toBe(builtAt(unreachedRead));

    const afterTimeout = await claimFailure(timedOut, unresolved);
    expect(afterTimeout).toBeInstanceOf(Error);
    expect(afterTimeout).not.toBeInstanceOf(EnvoyUnreachedError);
    expect((afterTimeout as Error).message).toBe(
      "POST http://listener/v1/roles/set-if-holder got no answer: getaddrinfo ENOTFOUND"
    );

    const afterAnswer = await claimFailure(
      timedOut,
      () => new Response(null, { status: 405 }),
      unresolved
    );
    expect(afterAnswer).toBeInstanceOf(EnvoyUnansweredError);
    expect(mayHaveReachedListener(afterAnswer)).toBe(true);
    expect((afterAnswer as Error).message).toBe(
      "POST http://listener/v1/roles/set got no answer: getaddrinfo ENOTFOUND"
    );
    expect(builtAt(afterAnswer)).toBe(builtAt(unreachedRead));
  });

  test("spreads the retries of 1,000 sessions that fail one call together over the retry window", async () => {
    jest.useFakeTimers();
    let seed = 0x8474;
    const retryDraw = () => {
      seed = (Math.imul(seed, 1_664_525) + 1_013_904_223) >>> 0;
      return seed / 0x1_0000_0000;
    };
    const sessions = Array.from({ length: 1_000 }, (_, index) => {
      const attempts: number[] = [];
      const client = createEnvoyClient({
        baseUrl: "http://listener",
        retryDraw,
        fetch: async () => {
          attempts.push(Date.now());
          return new Response(attempts.length === 1 ? "down" : "ok", {
            status: attempts.length === 1 ? 503 : 200,
          });
        },
      });
      return {
        attempts,
        call: client.unsubscribe({ sessionID: `ses_${index}`, topics: [] }),
      };
    });
    await turn();
    expect(new Set(sessions.map(({ attempts }) => attempts[0])).size).toBe(1);
    expect(sessions.every(({ attempts }) => attempts.length === 1)).toBe(true);

    for (let elapsed = 0; elapsed < LISTENER_CALL_RETRY_DELAY_MS; elapsed += 1) {
      jest.advanceTimersByTime(1);
      await turn();
    }
    const milliseconds = new Map<number, number>();
    for (const { attempts } of sessions) {
      expect(attempts).toHaveLength(2);
      const [first, second] = attempts;
      if (first === undefined || second === undefined) throw new Error("both attempts must start");
      const delay = second - first;
      expect(delay).toBeGreaterThanOrEqual(125);
      expect(delay).toBeLessThanOrEqual(LISTENER_CALL_RETRY_DELAY_MS);
      milliseconds.set(delay, (milliseconds.get(delay) ?? 0) + 1);
    }
    expect(milliseconds.size).toBeGreaterThanOrEqual(100);
    expect(Math.max(...milliseconds.values())).toBeLessThanOrEqual(20);
    await Promise.all(sessions.map(({ call }) => call));
  });

  test("draws each retry's wait across its window", async () => {
    jest.useFakeTimers();
    const draws = [0, 0.5, 1, ...Array.from({ length: 101 }, (_, index) => index / 100)];
    let draw = 0;
    const retryDraw = jest.fn(() => draw);
    const attempts: number[] = [];
    const client = createEnvoyClient({
      baseUrl: "http://listener",
      retryDraw,
      fetch: async () => {
        attempts.push(Date.now());
        return new Response(attempts.length === 1 ? "down" : "ok", {
          status: attempts.length === 1 ? 503 : 200,
        });
      },
    });

    for (const [index, value] of draws.entries()) {
      draw = value;
      attempts.length = 0;
      const call = client.unsubscribe({ sessionID: "ses_sender", topics: [] });
      await turn();
      expect(attempts).toHaveLength(1);
      for (
        let elapsed = 0;
        elapsed < LISTENER_CALL_RETRY_DELAY_MS && attempts.length === 1;
        elapsed += 1
      ) {
        jest.advanceTimersByTime(1);
        await turn();
      }
      const [first, second] = attempts;
      const wait = first === undefined || second === undefined ? undefined : second - first;
      const expected = [125, 188, 250][index];
      if (expected !== undefined) expect({ draw, wait }).toEqual({ draw, wait: expected });
      expect(attempts).toHaveLength(2);
      expect(wait).toBeGreaterThanOrEqual(125);
      expect(wait).toBeLessThanOrEqual(LISTENER_CALL_RETRY_DELAY_MS);
      await call;
    }
    expect(retryDraw).toHaveBeenCalledTimes(draws.length);
  });

  test("waits the retry delay its configuration names", async () => {
    jest.useFakeTimers();
    const attempts: number[] = [];
    const client = createEnvoyClient({
      baseUrl: "http://listener",
      retryDelayMs: 40,
      retryDraw: () => 1,
      fetch: async () => {
        attempts.push(Date.now());
        return new Response(attempts.length === 1 ? "down" : "ok", {
          status: attempts.length === 1 ? 503 : 200,
        });
      },
    });
    const call = client.unsubscribe({ sessionID: "ses_sender", topics: [] });
    await turn();
    jest.advanceTimersByTime(39);
    await turn();
    expect(attempts).toHaveLength(1);
    jest.advanceTimersByTime(1);
    await turn();
    expect(attempts).toHaveLength(2);
    await call;
  });

  test("gives up a call at the deadline its configuration names", async () => {
    jest.useFakeTimers();
    const attempts: AbortSignal[] = [];
    const client = createEnvoyClient({
      baseUrl: "http://listener",
      timeoutMs: 50,
      retryDraw: () => 1,
      fetch: async (_input, init) => {
        const signal = init?.signal;
        if (signal === undefined || signal === null) throw new Error("no deadline was set");
        attempts.push(signal);
        const aborted = Promise.withResolvers<never>();
        signal.addEventListener("abort", () => aborted.reject(signal.reason), { once: true });
        return aborted.promise;
      },
    });
    let failure: unknown;
    void client.getRole("reviewer").catch((error: unknown) => {
      failure = error;
    });
    const aborted = () => attempts.map((signal) => signal.aborted);

    await turn();
    jest.advanceTimersByTime(49);
    await turn();
    expect(aborted()).toEqual([false]);
    jest.advanceTimersByTime(1);
    await turn();
    expect(aborted()).toEqual([true]);
    jest.advanceTimersByTime(LISTENER_CALL_RETRY_DELAY_MS);
    await turn();
    jest.advanceTimersByTime(49);
    await turn();
    expect({ aborted: aborted(), failure }).toEqual({ aborted: [true, false], failure: undefined });
    jest.advanceTimersByTime(1);
    await turn();
    expect(aborted()).toEqual([true, true]);
    expect(failure).toBeInstanceOf(Error);
  });
});

describe("a listener answer that redirects to another origin", () => {
  test("is not followed, so the credential's proof never leaves", async () => {
    const elsewhere: string[] = [];
    const other = Bun.serve({
      port: 0,
      hostname: "127.0.0.1",
      fetch(request) {
        elsewhere.push(`${request.method} ${request.headers.get("DPoP") ?? "no proof"}`);
        return Response.json({ role: "reviewer", session_id: "ses_other" });
      },
    });
    const listener = Bun.serve({
      port: 0,
      hostname: "127.0.0.1",
      fetch: () =>
        new Response(null, {
          status: 302,
          headers: { Location: `http://127.0.0.1:${other.port}/v1/roles/reviewer` },
        }),
    });
    const credential: RequestCredential = {
      ...bearerCredential(REDIRECT_TOKEN),
      headers: async () => ({ Authorization: "DPoP listener-token", DPoP: "PROOF" }),
    };
    try {
      const client = createEnvoyClient({
        baseUrl: `http://127.0.0.1:${listener.port}/`,
        fetch,
        credential,
        retry: false,
      });
      await client.getRole("reviewer").catch((error: unknown) => error);
      expect(elsewhere).toEqual([]);
    } finally {
      listener.stop(true);
      other.stop(true);
    }
  });

  test("is refused with a line that names the origin it points at, and nothing else of its target", async () => {
    const hidden = crypto.randomUUID();
    const withUser = new URL("https://listener.example.com/v1/roles/reviewer");
    withUser.username = "user";
    withUser.password = hidden;
    for (const [location, origin] of [
      [
        "https://sso.example.com:8443/start?session=s3cr3t-query#frag",
        "https://sso.example.com:8443",
      ],
      [withUser.href, "https://listener.example.com"],
      ["/v1/roles/reviewer?again=1", "http://listener.test"],
    ] as const) {
      const client = createEnvoyClient({
        baseUrl: "http://listener.test/",
        fetch: (async (_input: RequestInfo | URL, _init?: RequestInit) =>
          new Response(null, { status: 302, headers: { Location: location } })) as typeof fetch,
        retry: false,
      });
      const failure = await client.getRole("reviewer").catch((error: unknown) => error);
      expect(failure).toBeInstanceOf(EnvoyApiError);
      const { message } = failure as EnvoyApiError;
      expect(message, location).toContain(
        `(a redirect to ${origin}, which this client does not follow)`
      );
      for (const part of ["/start", "s3cr3t-query", "frag", hidden, "user:", "again=1"]) {
        expect(message, location).not.toContain(part);
      }
    }
  });
});

test("a session that the listener removed just before its kept connection broke is not reported as refused", async () => {
  const listener = await spendsEachProof(2, {});
  const client = createEnvoyClient({
    baseUrl: listener.url,
    fetch,
    credential: newProofEachTime(),
    retryDelayMs: 1,
  });
  await client.unregisterSession({ sessionID: "ses_first" });
  const failure = await client.unregisterSession({ sessionID: "ses_closed" }).then(
    () => undefined,
    (error: unknown) => error
  );
  expect(failure).toBeUndefined();
  const request = "DELETE /v1/sessions/ses_closed";
  expect(listener.taken).toMatchObject([
    { request: "DELETE /v1/sessions/ses_first", proof: "proof-1", outcome: "answered" },
    { request, proof: "proof-2", outcome: "cut" },
    { request, proof: "proof-3", outcome: "answered" },
  ]);
});

describe("newClientInstanceID", () => {
  test("mints 128 random bits as 32 lower-case hex characters", () => {
    expect(newClientInstanceID()).toMatch(/^[0-9a-f]{32}$/);
  });

  test("mints a different id for each client instance", () => {
    expect(newClientInstanceID()).not.toBe(newClientInstanceID());
  });
});

describe("roleHeldBy", () => {
  const answer = (holder: string, instance?: string): RoleInfo => ({
    role: "legion-controller",
    holder,
    last_seen: 2,
    state: "live",
    ...(instance === undefined ? {} : { client_instance_id: instance }),
  });

  const handedBack = (holder: string, instance?: string): RoleInfo => ({
    ...answer(holder, instance),
    handed_back: true,
  });

  test("the lookup names this session and this process", () => {
    expect(roleHeldBy(answer("ses_a", "proc-one"), "ses_a", "proc-one")).toBe(true);
  });

  test("a claim this very session id carries under another process is not this one's", () => {
    expect(roleHeldBy(answer("ses_a", "another-process"), "ses_a", "proc-one")).toBe(false);
  });

  test("a claim naming no process is read as this one's, absent or empty alike", () => {
    expect(roleHeldBy(answer("ses_a"), "ses_a", "proc-one")).toBe(true);
    expect(roleHeldBy(answer("ses_a", ""), "ses_a", "proc-one")).toBe(true);
  });

  test("a caller naming no process holds nothing a claim names a process for", () => {
    expect(roleHeldBy(answer("ses_a", "proc-one"), "ses_a", undefined)).toBe(false);
    expect(roleHeldBy(answer("ses_a", "proc-one"), "ses_a", "")).toBe(false);
    expect(roleHeldBy(answer("ses_a"), "ses_a", "")).toBe(true);
  });

  test("another session's hold, and the 404 that names no holder, are neither of them this one's", () => {
    expect(roleHeldBy(answer("ses_other", "proc-one"), "ses_a", "proc-one")).toBe(false);
    expect(roleHeldBy(undefined, "ses_a", "proc-one")).toBe(false);
  });

  test("a claim marked handed back is no hold, even of the session and process it names", () => {
    expect(roleHeldBy(handedBack("ses_a", "proc-one"), "ses_a", "proc-one")).toBe(false);
    expect(roleHeldBy(handedBack("ses_a"), "ses_a", "proc-one")).toBe(false);
  });

  test("an unmarked claim is still this one's, however the listener says it is unmarked", () => {
    expect(roleHeldBy(answer("ses_a", "proc-one"), "ses_a", "proc-one")).toBe(true);
    expect(
      roleHeldBy({ ...answer("ses_a", "proc-one"), handed_back: false }, "ses_a", "proc-one")
    ).toBe(true);
    expect(Object.hasOwn(answer("ses_a", "proc-one"), "handed_back")).toBe(false);
  });
});

describe("mayActOnRoleRecord", () => {
  test("a record this process wrote is acted on whether or not it holds a role", () => {
    expect(mayActOnRoleRecord("proc-one", "proc-one", true)).toBe(true);
    expect(mayActOnRoleRecord("proc-one", "proc-one", false)).toBe(true);
  });

  test("a record naming no writer is acted on as it always was, absent or empty alike", () => {
    expect(mayActOnRoleRecord(undefined, "proc-one", true)).toBe(true);
    expect(mayActOnRoleRecord("", "proc-one", true)).toBe(true);
  });

  test("a record another process wrote is acted on only while this one holds no role", () => {
    expect(mayActOnRoleRecord("another-process", "proc-one", true)).toBe(false);
    expect(mayActOnRoleRecord("another-process", "proc-one", false)).toBe(true);
  });

  test("a reader naming no process is another process than any record names one", () => {
    expect(mayActOnRoleRecord("another-process", undefined, true)).toBe(false);
    expect(mayActOnRoleRecord("another-process", "", true)).toBe(false);
    expect(mayActOnRoleRecord("", "", true)).toBe(true);
  });
});

describe("an envelope that carries the role field", () => {
  const ROLE = "legion-legion-legion-1-architect";
  const ROLE_TOPIC = `notifications.role.${ROLE}`;
  const SESSION = "ses_target";
  const AGENT = `notifications.agent.${SESSION}`;
  const withoutRole = {
    ...(envelopeWithoutRole as Omit<Envelope, "role">),
    topic: AGENT,
    dedupe_key: `agent.${SESSION}.0123456789abcdef0123456789abcdef`,
  } satisfies Omit<Envelope, "role">;
  const withRole = { ...withoutRole, role: ROLE };

  function expectReadAsWithout(read: { readonly envelope?: object }, expected: unknown): void {
    const { role, ...envelope } = (read.envelope ?? {}) as Record<string, unknown>;
    expect(role).toBe(ROLE);
    const rest: unknown = { ...read, envelope };
    expect(rest).toEqual(expected);
  }

  const targetedDispatchPayload = readFileSync(
    new URL("../../../contracts/fixtures/dispatch-targeted-delivery.json", import.meta.url),
    "utf8"
  );

  // If this test fails because it is brittle, delete it.
  test("the envelope these rows read names every field of the contract, and the contract reads it whole", () => {
    expect(Object.keys(withRole).sort()).toEqual(Object.keys(EnvelopeSchema.shape).sort());
    expect(EnvelopeSchema.parse(withRole)).toEqual(withRole);
  });

  test("released builds (EnvelopeSchema before role) drop later keys and read every earlier key", () => {
    const released = EnvelopeSchema.omit({
      role: true,
      source_dedupe_key: true,
      github_event: true,
      github_body: true,
      github_body_omitted: true,
    });
    const read = released.parse(withRole);
    const { source_dedupe_key, github_event, github_body, github_body_omitted, ...earlier } =
      withoutRole;

    expect([source_dedupe_key, github_event, github_body, github_body_omitted]).not.toContain(
      undefined
    );
    expect("role" in read).toBe(false);
    expect(read).toEqual(released.parse(withoutRole));
    expect(read).toEqual(earlier);
  });

  const sendAnswer = {
    recipient: SESSION,
    recipient_state: "unresponsive",
    state: "connected",
    last_seen: Date.parse("2026-11-18T08:58:00Z"),
    duplicate: false,
  } as const;

  async function sendAnswered(envelope: object) {
    const recorded = recordFetch([jsonResponse({ ...envelope, ...sendAnswer })]);
    const client = createEnvoyClient({ baseUrl: "http://listener", fetch: recorded.fetch });
    return delivered(
      await client.send({
        sourceSessionID: "ses_sender",
        targetSessionID: SESSION,
        message: "Review the plan",
      })
    );
  }

  test("send (transport.ts, EnvelopeResponseSchema): an answer with the field reads as the answer without it, and its tool line is the same", async () => {
    const before = await sendAnswered(withoutRole);
    const after = await sendAnswered(withRole);

    expectReadAsWithout(after, before);
    expect(before.envelope).toEqual({ ...withoutRole, ...sendAnswer });
    expect(before).toMatchObject({
      recipient: SESSION,
      confirmed: true,
      recipientState: "unresponsive",
      state: "connected",
      lastSeen: sendAnswer.last_seen,
      duplicate: false,
    });
    expect(sendConfirmationText(after)).toBe(sendConfirmationText(before));
  });

  for (const [label, status, answer] of [
    ["stored for the role's live holder", 200, { holder: "ses_holder", holder_state: "live" }],
    [
      "kept for the role's next holder",
      202,
      {
        holder: "ses_holder",
        holder_state: "unresponsive",
        last_seen: Date.parse("2026-11-18T08:50:00Z"),
        kept: true,
        kept_reason: "holder_lapsed",
        kept_until: Date.parse("2026-11-18T10:00:00Z"),
      },
    ],
  ] as const) {
    test(`publish (transport.ts, PublishResponseSchema): an answer ${label} with the field reads as the answer without it, and its tool line and details are the same`, async () => {
      const published = async (envelope: object) => {
        const recorded = recordFetch([
          Response.json({ ...envelope, topic: ROLE_TOPIC, ...answer }, { status }),
        ]);
        const client = createEnvoyClient({ baseUrl: "http://listener", fetch: recorded.fetch });
        return delivered(
          await client.publish({
            sourceSessionID: "ses_sender",
            topic: ROLE_TOPIC,
            message: "Review the plan",
          })
        );
      };
      const before = await published(withoutRole);
      const after = await published(withRole);

      expectReadAsWithout(after, before);
      expect(before.envelope).toEqual({ ...withoutRole, topic: ROLE_TOPIC, ...answer });
      expect(before.holder).toBe("ses_holder");
      expect(publishConfirmationText(after, { senderNamed: true })).toBe(
        publishConfirmationText(before, { senderNamed: true })
      );
      expect(publishResultDetails(after)).toEqual(publishResultDetails(before));
    });
  }

  test("renderInbound (delivery.ts, InboundEnvelopeSchema): a frame with the field renders the card it renders without it, and keeps the field on the envelope it hands on", () => {
    const before = renderInbound(JSON.stringify(withoutRole), SESSION, AGENT);
    const after = renderInbound(JSON.stringify(withRole), SESSION, AGENT);

    expectReadAsWithout(after, before);
    expect(before.envelope).toEqual(withoutRole);
    expect(before.content).toContain("id: evt-role-field");
    expect(before.content).not.toContain("unrecognised");
  });

  test("renderInbound (delivery.ts): a Dispatch delivery with the field, as Dispatch's API sends one for a route to a role, reads its delivery, actor and card as without it", () => {
    const dispatchFrame = (envelope: object) =>
      JSON.stringify({ ...envelope, source: "dispatch", payload: targetedDispatchPayload });
    const before = renderInbound(dispatchFrame(withoutRole), SESSION, AGENT);
    const after = renderInbound(dispatchFrame(withRole), SESSION, AGENT);

    expectReadAsWithout(after, before);
    expect(before.delivery).toMatchObject({ resource: "message", mode: "btw" });
    expect(before.dispatchActor).toEqual({ kind: "user", id: "alice" });
  });

  test("renderInbound's tolerant read (TolerantInboundEnvelopeSchema): a frame with the field and a member it cannot read renders as without the field", () => {
    const unreadable = { issued_at: "not a time" };
    const before = renderInbound(JSON.stringify({ ...withoutRole, ...unreadable }), SESSION, AGENT);
    const after = renderInbound(JSON.stringify({ ...withRole, ...unreadable }), SESSION, AGENT);

    expectReadAsWithout(after, before);
    expect(before.content).toContain("unrecognised: issued_at");
    expect(before.content).toContain("id: evt-role-field");
  });

  test("the relay's repeat check (consumer-delivery.ts parseIdentity, DedupeIdentitySchema): a frame with the field is looked up under the identity it has without it", () => {
    const lookedUp = (envelope: object) => {
      const asked: unknown[] = [];
      const replies: Array<Parameters<ConsumerDeliveryOptions["publish"]>[1]> = [];
      const delivery = createConsumerDelivery({
        sessionID: SESSION,
        host: {
          deliver: () => undefined,
          gap: () => undefined,
          log: () => undefined,
        },
        publish: (_reply, body) => {
          replies.push(body);
        },
        ledger: {
          delivered: (identity) => {
            asked.push(identity);
            return true;
          },
          liveFailed: async () => true,
        },
        persist: () => true,
        every: () => () => undefined,
      });
      const headers: Record<string, string> = {
        [RelayHeader.subject]: AGENT,
        [RelayHeader.streamSeq]: "7",
        [RelayHeader.streamID]: "stream-1",
        [RelayHeader.delivered]: "1",
        [RelayHeader.storedAt]: "2026-11-18T09:00:01Z",
      };
      delivery.receive({
        data: new TextEncoder().encode(JSON.stringify(envelope)),
        headers: { get: (name) => headers[name] ?? "" },
        reply: "_INBOX.7",
      });
      delivery.close();
      return { asked, replies };
    };
    const before = lookedUp(withoutRole);

    expect(lookedUp(withRole)).toEqual(before);
    expect(before).toEqual({
      asked: [
        {
          event_id: withoutRole.event_id,
          dedupe_key: withoutRole.dedupe_key,
          source: "agent",
          source_event_id: withoutRole.source_event_id,
        },
      ],
      replies: ["received", "done"],
    });
    expect(DedupeIdentitySchema.parse(withRole)).toEqual(DedupeIdentitySchema.parse(withoutRole));
  });

  test("the failure notice (delivery-ledger.ts liveFailed): a frame with the field that the relay gives up on is named as without it", async () => {
    const shown = async (envelope: object) => {
      const notices: FailureNotice[] = [];
      const ledger = createDeliveryLedger({
        host: {
          sessionID: () => SESSION,
          followedSubjects: () => [AGENT],
          showFailureNotice: async (_session, notice) => {
            notices.push(notice);
          },
          failureNoticeFailed: () => undefined,
          log: () => undefined,
          write: () => undefined,
        },
        now: () => Date.parse("2026-11-18T09:10:00Z"),
      });
      const rendered = renderInbound(JSON.stringify(envelope), SESSION, AGENT).envelope;
      if (rendered === undefined) throw new Error("the frame rendered no envelope");
      expect(
        await ledger.liveFailed(SESSION, rendered, new Error("the host refused the card"))
      ).toBe(true);
      return notices;
    };
    const before = await shown(withoutRole);
    const after = await shown(withRole);

    expect(after).toHaveLength(1);
    expect(before).toHaveLength(1);
    expectReadAsWithout(after[0] ?? {}, before[0]);
    expect(before[0]).toMatchObject({
      eventId: withoutRole.event_id,
      sender: "ses_sender (Planner)",
      summary: "Review the plan",
      publishedAt: "2026-11-18T09:00:00Z",
      readWith: "envoy_inbox",
    });
  });

  test("subscriptionRemovedTopics (dispatch-subscribe.ts): a removal frame with the field names the topics it names without it", () => {
    const removal = {
      ...withoutRole,
      source: "dispatch",
      payload: JSON.stringify({
        issue_key: "DSP-1",
        type: "subscription.removed",
        actor: { kind: "user", id: "alice" },
        payload: {
          session_id: SESSION,
          by: { kind: "user", id: "alice" },
          topics: ["notifications.dispatch.issue.DSP-1.>"],
        },
      }),
    };
    const before = subscriptionRemovedTopics(JSON.stringify(removal), SESSION);

    expect(before).toEqual(["notifications.dispatch.issue.DSP-1.>"]);
    expect(subscriptionRemovedTopics(JSON.stringify({ ...removal, role: ROLE }), SESSION)).toEqual(
      before
    );
  });
});

describe("an envelope or a role answer that carries the holder epoch", () => {
  const SESSION = "ses_target";
  const AGENT = `notifications.agent.${SESSION}`;
  const EPOCH = 1794992400000000;
  const { holder_epoch: _, ...withoutEpoch } = {
    ...(envelopeWithoutRole as Envelope),
    topic: AGENT,
    dedupe_key: `agent.${SESSION}.0123456789abcdef0123456789abcdef`,
  };
  const withEpoch = { ...withoutEpoch, holder_epoch: EPOCH };

  test("the contract names the field and reads it whole, and refuses an epoch that is not a positive whole number", () => {
    expect(Object.keys(EnvelopeSchema.shape)).toContain("holder_epoch");
    expect(EnvelopeSchema.parse(withEpoch)).toEqual(withEpoch);
    expect(EnvelopeSchema.parse(withoutEpoch)).toEqual(withoutEpoch);
    for (const bad of [0, -1, 1.5, "1794992400000000"]) {
      expect(EnvelopeSchema.safeParse({ ...withoutEpoch, holder_epoch: bad }).success).toBe(false);
    }
  });

  test("released builds (EnvelopeSchema before the field): the field is dropped, and every other field reads as before", () => {
    const released = EnvelopeSchema.omit({ holder_epoch: true });
    const read = released.parse(withEpoch);

    expect("holder_epoch" in read).toBe(false);
    expect(read).toEqual(released.parse(withoutEpoch));
  });

  test("renderInbound (delivery.ts, InboundEnvelopeSchema): a frame with the field renders the card it renders without it, and keeps the field on the envelope it hands on", () => {
    const before = renderInbound(JSON.stringify(withoutEpoch), SESSION, AGENT);
    const after = renderInbound(JSON.stringify(withEpoch), SESSION, AGENT);

    expect(after.content).toBe(before.content);
    const handedOn = before.envelope;
    if (handedOn === undefined) {
      throw new Error("renderInbound handed on no envelope for the frame without the field");
    }
    expect(after.envelope).toEqual({ ...handedOn, holder_epoch: EPOCH });
    expect(before.content).not.toContain("unrecognised");
  });

  test("renderInbound's tolerant read (TolerantInboundEnvelopeSchema): a frame with the field and a member it cannot read renders as without the field, and keeps the field", () => {
    const unreadable = { issued_at: "not a time" };
    const before = renderInbound(
      JSON.stringify({ ...withoutEpoch, ...unreadable }),
      SESSION,
      AGENT
    );
    const after = renderInbound(JSON.stringify({ ...withEpoch, ...unreadable }), SESSION, AGENT);

    expect(after.content).toBe(before.content);
    expect(before.content).toContain("unrecognised: issued_at");
    expect((after.envelope as Record<string, unknown> | undefined)?.holder_epoch).toBe(EPOCH);
  });

  test("getRole (transport.ts, RoleWireSchema): a 200 that names the holder's epoch and its claim's claimed_at reads as the 200 without them", async () => {
    const answer = {
      role: "controller",
      holder: "ses_live",
      host: "host-a",
      last_seen: Date.parse("2026-11-18T08:58:00Z"),
      state: "live",
      holder_state: "live",
      claim_revision: 7,
    };
    const read = async (body: object) => {
      const recorded = recordFetch([jsonResponse(body)]);
      const client = createEnvoyClient({ baseUrl: "http://listener", fetch: recorded.fetch });
      return client.getRole("controller");
    };

    expect(
      await read({ ...answer, holder_epoch: EPOCH, claimed_at: Date.parse("2026-11-18T08:30:00Z") })
    ).toEqual(await read(answer));
  });

  test("setRole (transport.ts, RoleSetWireSchema and RoleHeldWireSchema): a grant's 200 and a held role's 409 that carry the epoch read as without it", async () => {
    const granted = {
      session_id: "ses_sender",
      machine_id: "host-a",
      dir: "/work",
      topics: ["notifications.role.controller"],
    };
    const held = {
      error: "role controller is held by ses_live",
      role: "controller",
      holder: "ses_live",
    };
    const claim = async (response: Response) => {
      const recorded = recordFetch([response]);
      const client = createEnvoyClient({ baseUrl: "http://listener", fetch: recorded.fetch });
      return client.setRole({ sessionID: "ses_sender", role: "controller", soft: true });
    };

    expect(await claim(jsonResponse({ ...granted, holder_epoch: EPOCH }))).toEqual(
      await claim(jsonResponse(granted))
    );
    expect(await claim(Response.json({ ...held, holder_epoch: EPOCH }, { status: 409 }))).toEqual(
      await claim(Response.json(held, { status: 409 }))
    );
  });
});
