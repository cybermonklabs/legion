import { describe, expect, test } from "bun:test";
import { settled } from "@legion/test-fixtures/wait";
import {
  createEnvoyClient,
  EnvoyApiError,
  type SubscribeInput,
  stopHandBack,
} from "../src/transport";
import { type Arrival, createListenerModel, type ListenerModel } from "./listener-model";

const BASE = "http://listener.test";
const SESSION = "ses_model";
const AGENT = "notifications.agent.ses_model";
const TEAM = "notifications.team.model";
const OTHER = "notifications.team.other";
const FULL_KEY = "notifications.github.example-org.example-repo";
const SHORT_KEY = "github.example-org.example-repo";
const ABOVE_MAX_ORDER = 9007199254740992;

type Answer = { readonly status: number; readonly body: unknown };

async function answerOf(response: Promise<Response>): Promise<Answer> {
  const answered = await response;
  return { status: answered.status, body: await answered.json() };
}

function post(
  model: ListenerModel,
  process: string,
  path: string,
  body: unknown,
  signal?: AbortSignal
): Promise<Response> {
  return model.fetchFor(process)(`${BASE}${path}`, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: typeof body === "string" ? body : JSON.stringify(body),
    ...(signal === undefined ? {} : { signal }),
  });
}

function subscribe(
  model: ListenerModel,
  process: string,
  topics: readonly string[],
  order?: number,
  signal?: AbortSignal
): Promise<Response> {
  return post(
    model,
    process,
    "/v1/interests/subscribe",
    {
      session_id: SESSION,
      dir: "/work",
      topics,
      port: 0,
      title: "model",
      driving: true,
      delivery: { consumer: true, epoch: "epoch-1" },
      ...(order === undefined ? {} : { interest_order: order }),
    },
    signal
  );
}

function unsubscribe(
  model: ListenerModel,
  process: string,
  topics: readonly string[],
  order?: number,
  signal?: AbortSignal
): Promise<Response> {
  return post(
    model,
    process,
    "/v1/interests/unsubscribe",
    { session_id: SESSION, topics, ...(order === undefined ? {} : { interest_order: order }) },
    signal
  );
}

function read(model: ListenerModel, process: string, session = SESSION): Promise<Response> {
  return model.fetchFor(process)(`${BASE}/v1/interests/${session}`);
}

function marks(arrivals: readonly Arrival[]) {
  return arrivals.map(({ op, applied, status, held, holdEnd, end }) => ({
    op,
    applied,
    status,
    held,
    holdEnd,
    end,
  }));
}

const SUBSCRIPTION: SubscribeInput = {
  sessionID: SESSION,
  directory: "/work",
  topics: [TEAM],
  port: 0,
  title: "model",
  driving: true,
  delivery: { consumer: true, epoch: "epoch-1" },
  plugin: { name: "@sjawhar/pi-envoy", version: "11.0.0" },
  transcriptSources: { kind: "none" },
};

type Row = {
  readonly name: string;
  readonly run: (model: ListenerModel) => Promise<unknown>;
  readonly want: unknown;
};

const ROWS: readonly Row[] = [
  {
    name: "an applied subscribe stores the larger order and the merged topics, sorted, with the session's agent subject (interest_writes.go:352, interest.go:145-149, api.go:3336)",
    run: async (model) => {
      model.seedRow(SESSION, { order: 10, topics: [OTHER] });
      const answer = await answerOf(subscribe(model, "p1", [TEAM], 20));
      return {
        answer,
        row: model.row(SESSION),
        arrivals: model
          .log()
          .map(({ process, route, op, session, order, topics, applied, status, end }) => ({
            process,
            route,
            op,
            session,
            order,
            topics,
            applied,
            status,
            end,
          })),
      };
    },
    want: {
      answer: { status: 200, body: expect.objectContaining({ topics: [AGENT, TEAM, OTHER] }) },
      row: { order: 20, topics: [AGENT, TEAM, OTHER], shortKeys: [], writes: 2 },
      arrivals: [
        {
          process: "p1",
          route: "POST /v1/interests/subscribe",
          op: "subscribe",
          session: SESSION,
          order: 20,
          topics: [TEAM],
          applied: true,
          status: 200,
          end: "answered",
        },
      ],
    },
  },
  {
    name: "a subscribe answers the row as the wire's Interest with a consumer delivery (listenerwire.go:286-293, 354-363; api.go:3194)",
    run: async (model) => answerOf(subscribe(model, "p1", [TEAM], 5)),
    want: {
      status: 200,
      body: {
        session_id: SESSION,
        machine_id: "listener-model",
        dir: "/work",
        topics: [AGENT, TEAM],
        updated_at: expect.any(Number),
        delivery: {
          mode: "consumer",
          subject: "notifications.envoy.deliver.ses_model",
          stream_id: "stream-1",
          gap: false,
        },
        subagent_direct: true,
      },
    },
  },
  {
    name: "a subscribe at the stored order is a retry: applied on the unchanged path, which writes no row (interest.go:194-196, registration_path.go:65, interest_writes.go:273-281)",
    run: async (model) => {
      const first = await answerOf(subscribe(model, "p1", [TEAM], 10));
      const again = await answerOf(subscribe(model, "p1", [TEAM], 10));
      return { statuses: [first.status, again.status], row: model.row(SESSION) };
    },
    want: {
      statuses: [200, 200],
      row: { order: 10, topics: [AGENT, TEAM], shortKeys: [], writes: 1 },
    },
  },
  {
    name: "a subscribe at the stored order that names a new topic is applied and merged (interest.go:194-196, interest_writes.go:352)",
    run: async (model) => {
      model.seedRow(SESSION, { order: 10, topics: [AGENT, TEAM] });
      const answer = await answerOf(subscribe(model, "p1", [OTHER], 10));
      return { status: answer.status, row: model.row(SESSION) };
    },
    want: {
      status: 200,
      row: { order: 10, topics: [AGENT, TEAM, OTHER], shortKeys: [], writes: 2 },
    },
  },
  {
    name: "a subscribe below the stored order is refused 409 with stored_order, and the row is kept (interest.go:194-199, api.go:2935, api.go:180-186, listenerwire.go:399-403)",
    run: async (model) => {
      model.seedRow(SESSION, { order: 20, topics: [AGENT, TEAM] });
      const answer = await answerOf(subscribe(model, "p1", [TEAM, OTHER], 10));
      return { answer, row: model.row(SESSION) };
    },
    want: {
      answer: {
        status: 409,
        body: {
          error:
            "envoy: ses_model's interest record stores interest order 20, above this call's 10: a newer subscribe or unsubscribe of the session is already applied",
          reason: "interest_order_superseded",
          stored_order: 20,
        },
      },
      row: { order: 20, topics: [AGENT, TEAM], shortKeys: [], writes: 1 },
    },
  },
  {
    name: "an unsubscribe below the stored order is refused 409 with stored_order and removes nothing (interest_writes.go:480, api.go:3784-3790)",
    run: async (model) => {
      model.seedRow(SESSION, { order: 20, topics: [AGENT, TEAM] });
      const answer = await answerOf(unsubscribe(model, "p1", [TEAM], 19));
      return { answer, row: model.row(SESSION) };
    },
    want: {
      answer: {
        status: 409,
        body: {
          error:
            "envoy: ses_model's interest record stores interest order 20, above this call's 19: a newer subscribe or unsubscribe of the session is already applied",
          reason: "interest_order_superseded",
          stored_order: 20,
        },
      },
      row: { order: 20, topics: [AGENT, TEAM], shortKeys: [], writes: 1 },
    },
  },
  {
    name: "an unnumbered subscribe and an unnumbered unsubscribe are applied and leave the stored order (interest.go:190-196, interest_writes.go:352, 600)",
    run: async (model) => {
      model.seedRow(SESSION, { order: 20, topics: [AGENT, TEAM] });
      const subscribed = await answerOf(subscribe(model, "p1", [OTHER]));
      const unsubscribed = await answerOf(unsubscribe(model, "p1", [TEAM]));
      return { subscribed: subscribed.status, unsubscribed, row: model.row(SESSION) };
    },
    want: {
      subscribed: 200,
      unsubscribed: { status: 200, body: { removed: [TEAM] } },
      row: { order: 20, topics: [AGENT, OTHER], shortKeys: [], writes: 3 },
    },
  },
  {
    name: "an unsubscribe removes only the topics it names, each in every form of its interest, and answers the forms it took (interest.go:109-137, interest_writes.go:511, 530-546, legacy_topics_test.go:242-273)",
    run: async (model) => {
      model.seedRow(SESSION, {
        order: 5,
        topics: [
          "notifications.dispatch.issue.INFRA.INFRA-12.>",
          "notifications.agent.PRIV.ses_model",
          "notifications.role.INFRA.legion-infra-x-implementer",
          "notifications.role.PUB.lead",
          "notifications.role.PRIV.lead",
          "notifications.role.lead",
          "notifications.role._.lead-reviewer",
          "notifications.github.o.r.>",
        ],
      });
      const answer = await answerOf(
        unsubscribe(
          model,
          "p1",
          [
            "notifications.dispatch.issue.INFRA-12.>",
            "notifications.agent.ses_model",
            "notifications.role.legion-infra-x-implementer",
            "notifications.role.PUB.lead",
            "notifications.role.lead-reviewer",
          ],
          6
        )
      );
      return { answer, row: model.row(SESSION) };
    },
    want: {
      answer: {
        status: 200,
        body: {
          removed: [
            "notifications.dispatch.issue.INFRA-12.>",
            "notifications.agent.ses_model",
            "notifications.role.legion-infra-x-implementer",
            "notifications.role.PUB.lead",
            "notifications.role.lead-reviewer",
            "notifications.dispatch.issue.INFRA.INFRA-12.>",
            "notifications.agent.PRIV.ses_model",
            "notifications.role.INFRA.legion-infra-x-implementer",
            "notifications.role._.lead-reviewer",
          ],
        },
      },
      row: {
        order: 6,
        topics: [
          "notifications.role.PRIV.lead",
          "notifications.role.lead",
          "notifications.github.o.r.>",
        ],
        shortKeys: [],
        writes: 2,
      },
    },
  },
  {
    name: "an unsubscribe naming no topic empties the row, and one for a session with no row removes nothing (interest.go:119-123, interest_writes.go:484-492, 505-507)",
    run: async (model) => {
      model.seedRow(SESSION, { order: 10, topics: [AGENT, TEAM] });
      const emptied = await answerOf(unsubscribe(model, "p1", [], 11));
      const none = await answerOf(
        post(model, "p1", "/v1/interests/unsubscribe", {
          session_id: "ses_none",
          topics: [TEAM],
          interest_order: 12,
        })
      );
      return { emptied, none, row: model.row(SESSION), noRow: model.row("ses_none") };
    },
    want: {
      emptied: { status: 200, body: { removed: [] } },
      none: { status: 200, body: { removed: [] } },
      row: { order: 11, topics: [], shortKeys: [], writes: 2 },
      noRow: undefined,
    },
  },
  {
    name: "a removal that a newer write outran while it waited is refused by the order its compare-and-swap reads, and a second process is not queued behind it (interest_writes.go:575-577, 617-619)",
    run: async (model) => {
      model.seedRow(SESSION, { order: 10, topics: [AGENT, TEAM] });
      const hold = model.holdNext((arrival) => arrival.op === "unsubscribe", "before-apply");
      const removal = answerOf(unsubscribe(model, "p1", [TEAM], 11));
      await settled("the removal reaches the model and is held", hold.reached);
      const outran = await settled(
        "the second process's subscribe is answered while the removal is held",
        answerOf(subscribe(model, "p2", [TEAM, OTHER], 12))
      );
      hold.release();
      return {
        outran: outran.status,
        removal: await settled("the released removal is answered", removal),
        row: model.row(SESSION),
        marks: marks(model.log()),
      };
    },
    want: {
      outran: 200,
      removal: {
        status: 409,
        body: {
          error:
            "envoy: ses_model's interest record stores interest order 12, above this call's 11: a newer subscribe or unsubscribe of the session is already applied",
          reason: "interest_order_superseded",
          stored_order: 12,
        },
      },
      row: { order: 12, topics: [AGENT, TEAM, OTHER], shortKeys: [], writes: 2 },
      marks: [
        {
          op: "unsubscribe",
          applied: false,
          status: 409,
          held: "before-apply",
          holdEnd: "released",
          end: "answered",
        },
        {
          op: "subscribe",
          applied: true,
          status: 200,
          held: undefined,
          holdEnd: undefined,
          end: "answered",
        },
      ],
    },
  },
  {
    name: "a release applies the held call at once, so a call sent after the release finds it applied (listener-model contract)",
    run: async (model) => {
      model.seedRow(SESSION, { order: 10, topics: [AGENT, TEAM] });
      const hold = model.holdNext((arrival) => arrival.op === "unsubscribe", "before-apply");
      const removal = answerOf(unsubscribe(model, "p1", [TEAM], 11));
      await settled("the removal reaches the model and is held", hold.reached);
      hold.release();
      const atRelease = model.row(SESSION);
      const later = answerOf(subscribe(model, "p2", [OTHER], 12));
      return {
        atRelease,
        removal: (await settled("the released removal is answered", removal)).status,
        later: (await settled("the later subscribe is answered", later)).status,
        row: model.row(SESSION),
      };
    },
    want: {
      atRelease: { order: 11, topics: [AGENT], shortKeys: [], writes: 2 },
      removal: 200,
      later: 200,
      row: { order: 12, topics: [AGENT, OTHER], shortKeys: [], writes: 3 },
    },
  },
  {
    name: "a row read is answered whatever order the row stores, and orders nothing (api.go:1806-1835, interest.go:50-59)",
    run: async (model) => {
      model.seedRow(SESSION, { order: 9007199254740991, topics: [AGENT, TEAM] });
      const found = await answerOf(read(model, "p1"));
      const missing = await answerOf(read(model, "p1", "ses_none"));
      return {
        found,
        missing,
        row: model.row(SESSION),
        arrivals: model.log().map(({ route, op, session, order, applied }) => ({
          route,
          op,
          session,
          order,
          applied,
        })),
      };
    },
    want: {
      found: {
        status: 200,
        body: {
          session_id: SESSION,
          machine_id: "listener-model",
          dir: "",
          topics: [AGENT, TEAM],
          updated_at: expect.any(Number),
        },
      },
      missing: { status: 404, body: { error: "nats: key not found" } },
      row: { order: 9007199254740991, topics: [AGENT, TEAM], shortKeys: [], writes: 1 },
      arrivals: [
        {
          route: "GET /v1/interests/ses_model",
          op: "read",
          session: SESSION,
          order: 0,
          applied: false,
        },
        {
          route: "GET /v1/interests/ses_none",
          op: "read",
          session: "ses_none",
          order: 0,
          applied: false,
        },
      ],
    },
  },
  {
    name: "a route the model does not hold is answered as the listener's catch-all answers an unknown route, and logged as unmodelled (api.go:3851-3853)",
    run: async (model) => ({
      answer: await answerOf(
        model.fetchFor("p1")(`${BASE}/v1/legion/agents/roles/legion-infra-tester`)
      ),
      arrivals: model.log().map(({ process, route, op, session, applied, end }) => ({
        process,
        route,
        op,
        session,
        applied,
        end,
      })),
    }),
    want: {
      answer: { status: 404, body: { error: "not found" } },
      arrivals: [
        {
          process: "p1",
          route: "GET /v1/legion/agents/roles/legion-infra-tester",
          op: "unmodelled",
          session: undefined,
          applied: false,
          end: "answered",
        },
      ],
    },
  },
  {
    name: "an answer held after the apply and then dropped leaves the row applied, and its caller sees a reset, not a refusal (interest_writes.go:600-603, errors.ts:43-47)",
    run: async (model) => {
      model.seedRow(SESSION, { order: 10, topics: [AGENT, TEAM] });
      const hold = model.holdNext((arrival) => arrival.op === "unsubscribe", "after-apply");
      const call = unsubscribe(model, "p1", [TEAM], 11).then(
        (response) => response.status,
        (error: unknown) =>
          error instanceof Error ? `${error.name} ${String(Reflect.get(error, "code"))}` : error
      );
      await settled("the removal is applied and its answer held", hold.reached);
      hold.drop();
      return {
        caller: await settled("the caller sees the lost answer", call),
        row: model.row(SESSION),
        marks: marks(model.log()),
      };
    },
    want: {
      caller: "TypeError ECONNRESET",
      row: { order: 11, topics: [AGENT], shortKeys: [], writes: 2 },
      marks: [
        {
          op: "unsubscribe",
          applied: true,
          status: 200,
          held: "after-apply",
          holdEnd: "dropped",
          end: "reset",
        },
      ],
    },
  },
  {
    name: "a hold that fails a call answers 503 bus-unanswered: after the apply the row stays applied, before it nothing is applied (api.go:243-270, api.go:3813-3822)",
    run: async (model) => {
      model.seedRow(SESSION, { order: 10, topics: [AGENT, TEAM] });
      const after = model.holdNext((arrival) => arrival.op === "unsubscribe", "after-apply");
      const removal = unsubscribe(model, "p1", [TEAM], 11);
      await settled("the removal is applied and its answer held", after.reached);
      after.fail(503);
      const failedAfter = await settled("the removal is answered", removal);
      const before = model.holdNext((arrival) => arrival.op === "subscribe", "before-apply");
      const subscription = subscribe(model, "p1", [OTHER], 12);
      await settled("the subscribe reaches the model and is held", before.reached);
      before.fail(503);
      const failedBefore = await settled("the subscribe is answered", subscription);
      return {
        after: {
          status: failedAfter.status,
          retryAfter: failedAfter.headers.get("Retry-After"),
          body: await failedAfter.json(),
        },
        before: { status: failedBefore.status, body: await failedBefore.json() },
        row: model.row(SESSION),
        marks: marks(model.log()),
      };
    },
    want: {
      after: {
        status: 503,
        retryAfter: "1",
        body: { error: "envoy: the message bus did not answer: nats: timeout" },
      },
      before: {
        status: 503,
        body: { error: "envoy: the message bus did not answer: nats: timeout" },
      },
      row: { order: 11, topics: [AGENT], shortKeys: [], writes: 2 },
      marks: [
        {
          op: "unsubscribe",
          applied: true,
          status: 503,
          held: "after-apply",
          holdEnd: "failed",
          end: "answered",
        },
        {
          op: "subscribe",
          applied: false,
          status: 503,
          held: "before-apply",
          holdEnd: "failed",
          end: "answered",
        },
      ],
    },
  },
  {
    name: "an attempt its signal aborts while it is held before the apply rejects with the signal's reason and is never applied (transport.ts:978-979)",
    run: async (model) => {
      model.seedRow(SESSION, { order: 10, topics: [AGENT, TEAM] });
      const hold = model.holdNext((arrival) => arrival.op === "unsubscribe", "before-apply");
      const stop = new AbortController();
      const call = unsubscribe(model, "p1", [TEAM], 11, stop.signal).then(
        (response) => response.status,
        (error: unknown) => (error instanceof Error ? error.name : error)
      );
      await settled("the removal reaches the model and is held", hold.reached);
      stop.abort(new DOMException("The operation timed out.", "TimeoutError"));
      const caller = await settled("the aborted removal ends", call);
      hold.release();
      await settled("a turn after the late release", Promise.resolve());
      return { caller, row: model.row(SESSION), marks: marks(model.log()) };
    },
    want: {
      caller: "TimeoutError",
      row: { order: 10, topics: [AGENT, TEAM], shortKeys: [], writes: 1 },
      marks: [
        {
          op: "unsubscribe",
          applied: false,
          status: undefined,
          held: "before-apply",
          holdEnd: "aborted",
          end: "aborted",
        },
      ],
    },
  },
  {
    name: "every pending and later call of a killed process never settles, not on its release and not on its abort, while the listener side goes on (listener-model contract)",
    run: async (model) => {
      model.seedRow(SESSION, { order: 10, topics: [AGENT, TEAM] });
      const ends: string[] = [];
      const hold = model.holdNext((arrival) => arrival.process === "p1", "before-apply");
      const stop = new AbortController();
      void unsubscribe(model, "p1", [TEAM], 11, stop.signal).then(
        () => ends.push("the held removal was answered"),
        () => ends.push("the held removal threw")
      );
      await settled("the removal reaches the model and is held", hold.reached);
      model.kill("p1");
      hold.release();
      stop.abort();
      void subscribe(model, "p1", [OTHER], 12).then(
        () => ends.push("the later subscribe was answered"),
        () => ends.push("the later subscribe threw")
      );
      const live = await settled(
        "a live process's subscribe is answered",
        answerOf(subscribe(model, "p2", [TEAM], 13))
      );
      return {
        ends,
        live: live.status,
        row: model.row(SESSION),
        arrivals: model.log().map(({ process, op, order, applied, end }) => ({
          process,
          op,
          order,
          applied,
          end,
        })),
      };
    },
    want: {
      ends: [],
      live: 200,
      row: { order: 13, topics: [AGENT, TEAM], shortKeys: [], writes: 3 },
      arrivals: [
        { process: "p1", op: "unsubscribe", order: 11, applied: true, end: "killed" },
        { process: "p1", op: "subscribe", order: 12, applied: false, end: "killed" },
        { process: "p2", op: "subscribe", order: 13, applied: true, end: "answered" },
      ],
    },
  },
  {
    name: "a short registry key an earlier build stored is removed only by its own name (interest.go:119-137, transport.ts:1201-1218)",
    run: async (model) => {
      model.seedRow(SESSION, { order: 10, topics: [AGENT, SHORT_KEY, TEAM] });
      const stored = model.row(SESSION)?.shortKeys;
      const byFullName = await answerOf(unsubscribe(model, "p1", [FULL_KEY], 11));
      const kept = model.row(SESSION)?.topics;
      const byKey = await answerOf(unsubscribe(model, "p1", [FULL_KEY, SHORT_KEY], 12));
      return {
        stored,
        byFullName,
        kept,
        byKey,
        row: model.row(SESSION),
        logged: model.log().map(({ shortKeys }) => shortKeys),
      };
    },
    want: {
      stored: [SHORT_KEY],
      byFullName: { status: 200, body: { removed: [FULL_KEY] } },
      kept: [AGENT, SHORT_KEY, TEAM],
      byKey: { status: 200, body: { removed: [FULL_KEY, SHORT_KEY] } },
      row: { order: 12, topics: [AGENT, TEAM], shortKeys: [], writes: 3 },
      logged: [[], [SHORT_KEY]],
    },
  },
  {
    name: "a full registration leaves a stored short registry key out of the row (interest_writes.go:363-366, api.go:2742-2753, session_delivery.go:1636-1639)",
    run: async (model) => {
      model.seedRow(SESSION, { order: 10, topics: [AGENT, SHORT_KEY, TEAM] });
      const answer = await answerOf(subscribe(model, "p1", [OTHER], 11));
      return {
        answer,
        row: model.row(SESSION),
      };
    },
    want: {
      answer: { status: 200, body: expect.objectContaining({ topics: [AGENT, TEAM, OTHER] }) },
      row: { order: 11, topics: [AGENT, TEAM, OTHER], shortKeys: [], writes: 2 },
    },
  },
  {
    name: "an interest_order above MaxInterestOrder is refused 400 naming interest_order, and nothing is stored (api.go:188-193, 3239, 3769; listenerwire.go:391-394)",
    run: async (model) => {
      const subscribed = await answerOf(subscribe(model, "p1", [TEAM], ABOVE_MAX_ORDER));
      const unsubscribed = await answerOf(unsubscribe(model, "p1", [TEAM], ABOVE_MAX_ORDER));
      return {
        subscribed,
        unsubscribed,
        row: model.row(SESSION),
        applied: model.log().map(({ applied }) => applied),
      };
    },
    want: {
      subscribed: {
        status: 400,
        body: {
          error: "interest_order may be at most 9007199254740991",
          expected: ["interest_order"],
        },
      },
      unsubscribed: {
        status: 400,
        body: {
          error: "interest_order may be at most 9007199254740991",
          expected: ["interest_order"],
        },
      },
      row: undefined,
      applied: [false, false],
    },
  },
  {
    name: "a body that is no JSON, a negative interest_order, a missing session_id and a GET of a write route are refused (body_limit.go:27-28, api.go:3752, 3758-3762, 3200)",
    run: async (model) => ({
      noJson: await answerOf(post(model, "p1", "/v1/interests/subscribe", "{")),
      negative: await answerOf(
        post(model, "p1", "/v1/interests/unsubscribe", {
          session_id: SESSION,
          topics: [TEAM],
          interest_order: -1,
        })
      ),
      noSession: await answerOf(
        post(model, "p1", "/v1/interests/unsubscribe", { topics: [TEAM], interest_order: 3 })
      ),
      wrongMethod: await answerOf(model.fetchFor("p1")(`${BASE}/v1/interests/subscribe`)),
      row: model.row(SESSION),
    }),
    want: {
      noJson: { status: 400, body: { error: "invalid json" } },
      negative: { status: 400, body: { error: "invalid json" } },
      noSession: {
        status: 400,
        body: { error: "session_id is required", expected: ["session_id"] },
      },
      wrongMethod: { status: 405, body: { error: "method not allowed" } },
      row: undefined,
    },
  },
  {
    name: "a refusal's stored_order reaches the real transport, which throws it and draws its next order above it (transport.ts:158-162, 195-201, 1228-1232)",
    run: async (model) => {
      const client = createEnvoyClient({
        baseUrl: BASE,
        fetch: model.fetchFor("p1"),
        retryDelayMs: 0,
      });
      await client.subscribe(SUBSCRIPTION);
      const stored = (model.log()[0]?.order ?? 0) + 1_000_000;
      model.seedRow(SESSION, { order: stored, topics: [AGENT, TEAM] });
      const thrown = await client
        .unsubscribe({ sessionID: SESSION, topics: [TEAM] })
        .catch((error: unknown) => error);
      await client.unsubscribe({ sessionID: SESSION, topics: [TEAM] });
      const arrivals = model.log();
      return {
        thrown:
          thrown instanceof EnvoyApiError
            ? [thrown.details.status, thrown.reason, thrown.storedOrder === stored]
            : String(thrown),
        statuses: arrivals.map(({ status }) => status),
        nextAbove: (arrivals[2]?.order ?? 0) > stored,
        topics: model.row(SESSION)?.topics,
      };
    },
    want: {
      thrown: [409, "interest_order_superseded", true],
      statuses: [200, 409, 200],
      nextAbove: true,
      topics: [AGENT],
    },
  },
  {
    name: "an answer the real transport lost after the apply is sent again at the same order, which the model applies as a retry (transport.ts:1083-1088, interest.go:194-196)",
    run: async (model) => {
      const client = createEnvoyClient({
        baseUrl: BASE,
        fetch: model.fetchFor("p1"),
        retryDelayMs: 0,
      });
      await client.subscribe({ ...SUBSCRIPTION, topics: [TEAM, OTHER] });
      const hold = model.holdNext((arrival) => arrival.op === "unsubscribe", "after-apply");
      const call = client.unsubscribe({ sessionID: SESSION, topics: [TEAM] }).then(
        () => "resolved",
        (error: unknown) => String(error)
      );
      await settled("the first attempt is applied and its answer held", hold.reached);
      hold.drop();
      const outcome = await settled("the retried removal ends", call);
      const removals = model.log().filter(({ op }) => op === "unsubscribe");
      return {
        outcome,
        sameOrder: removals.length === 2 && removals[0]?.order === removals[1]?.order,
        ends: removals.map(({ status, end }) => [status, end]),
        topics: model.row(SESSION)?.topics,
      };
    },
    want: {
      outcome: "resolved",
      sameOrder: true,
      ends: [
        [200, "reset"],
        [200, "answered"],
      ],
      topics: [AGENT, OTHER],
    },
  },
  {
    name: "a call held before the apply, released, and caught again by a hold after the apply reads as held after the apply with no hold end until that second hold ends (listener-model contract)",
    run: async (model) => {
      model.seedRow(SESSION, { order: 10, topics: [AGENT] });
      const before = model.holdNext(({ op }) => op === "subscribe", "before-apply");
      const after = model.holdNext(({ op }) => op === "subscribe", "after-apply");
      const call = subscribe(model, "p1", [TEAM], 11).then((response) => response.status);
      await settled("the call is held before the apply", before.reached);
      before.release();
      await settled("the call is held again after the apply", after.reached);
      const atSecondHold = marks(model.log());
      after.release();
      const status = await settled("the call is answered", call);
      return { atSecondHold, status, answered: marks(model.log()) };
    },
    want: {
      atSecondHold: [
        {
          op: "subscribe",
          applied: true,
          status: 200,
          held: "after-apply",
          holdEnd: undefined,
          end: undefined,
        },
      ],
      status: 200,
      answered: [
        {
          op: "subscribe",
          applied: true,
          status: 200,
          held: "after-apply",
          holdEnd: "released",
          end: "answered",
        },
      ],
    },
  },
];

describe("the listener model's interest rows", () => {
  for (const row of ROWS) {
    test(row.name, async () => {
      expect(await row.run(createListenerModel())).toEqual(row.want);
    });
  }
});

const OTHER_SESSION = "ses_model_other";
const OTHER_AGENT = "notifications.agent.ses_model_other";
const ROLE_TOPIC = "notifications.role.reviewer";
const LEGACY_ROLE_WARNING = "reviewer is the old form of _.reviewer; claim _.reviewer";

function claim(
  model: ListenerModel,
  process: string,
  body: {
    readonly session_id?: string;
    readonly role?: string;
    readonly soft?: boolean;
    readonly previous_session_id?: string;
    readonly client_instance_id?: string;
  }
): Promise<Response> {
  return post(model, process, "/v1/roles/set", body);
}

function release(
  model: ListenerModel,
  topics: readonly string[],
  order: number,
  clientInstanceID?: string
): Promise<Response> {
  return post(model, "p1", "/v1/interests/unsubscribe", {
    session_id: SESSION,
    topics,
    interest_order: order,
    ...(clientInstanceID === undefined ? {} : { client_instance_id: clientInstanceID }),
  });
}

const ROLE_ROWS: readonly Row[] = [
  {
    name: "a claim by a registered session lands: the role's topic is merged into its row without moving the stored order, the claim names the session and its process, and a legacy role name is answered with the listener's warning (api.go:2065, 2243-2255, 2380-2387; role_claim.go:79, 124-132; legacy_topics.go:46-54; interest_writes.go:352)",
    run: async (model) => {
      model.seedRow(SESSION, { order: 10, topics: [AGENT] });
      const answer = await answerOf(
        claim(model, "p1", { session_id: SESSION, role: "reviewer", client_instance_id: "a" })
      );
      return {
        answer,
        row: model.row(SESSION),
        claim: model.roleClaim("reviewer"),
        arrivals: model.log().map(({ route, op, session, order, topics, applied, status }) => ({
          route,
          op,
          session,
          order,
          topics,
          applied,
          status,
        })),
      };
    },
    want: {
      answer: {
        status: 200,
        body: {
          session_id: SESSION,
          machine_id: "listener-model",
          dir: "",
          topics: [AGENT, ROLE_TOPIC],
          updated_at: expect.any(Number),
          warnings: [LEGACY_ROLE_WARNING],
        },
      },
      row: { order: 10, topics: [AGENT, ROLE_TOPIC], shortKeys: [], writes: 2 },
      claim: { holder: SESSION, clientInstanceID: "a", handedBack: false, revision: 1 },
      arrivals: [
        {
          route: "POST /v1/roles/set",
          op: "claim",
          session: SESSION,
          order: 0,
          topics: [ROLE_TOPIC],
          applied: true,
          status: 200,
        },
      ],
    },
  },
  {
    name: "a claim that lands over another session's claim takes the role's topic off that session's row without moving its order, and a project-qualified role name carries no warning (role_claim.go:243-246, interest_writes.go:599-600, legacy_topics.go:46-50)",
    run: async (model) => {
      model.seedRow(SESSION, { order: 10, topics: [AGENT] });
      model.seedRow(OTHER_SESSION, { order: 30, topics: [OTHER_AGENT] });
      await claim(model, "p2", { session_id: OTHER_SESSION, role: "_.reviewer" });
      const before = model.row(OTHER_SESSION);
      const answer = await answerOf(
        claim(model, "p1", { session_id: SESSION, role: "_.reviewer", client_instance_id: "a" })
      );
      return {
        before,
        warnings:
          typeof answer.body === "object" && answer.body !== null && "warnings" in answer.body
            ? answer.body.warnings
            : undefined,
        row: model.row(SESSION),
        other: model.row(OTHER_SESSION),
        claim: model.roleClaim("reviewer"),
      };
    },
    want: {
      before: { order: 30, topics: [OTHER_AGENT, ROLE_TOPIC], shortKeys: [], writes: 2 },
      warnings: undefined,
      row: { order: 10, topics: [AGENT, ROLE_TOPIC], shortKeys: [], writes: 2 },
      other: { order: 30, topics: [OTHER_AGENT], shortKeys: [], writes: 3 },
      claim: { holder: SESSION, clientInstanceID: "a", handedBack: false, revision: 2 },
    },
  },
  {
    name: "a soft claim of a role another registered session holds is refused 409 naming the holder, and one naming that holder as its previous session takes it (api.go:2214-2241, 2308-2323; role_holder.go:182-193, 194-197; roles.go:503-505)",
    run: async (model) => {
      model.seedRow(SESSION, { order: 10, topics: [AGENT] });
      model.seedRow(OTHER_SESSION, { order: 30, topics: [OTHER_AGENT] });
      await claim(model, "p2", { session_id: OTHER_SESSION, role: "_.reviewer" });
      const refused = await answerOf(
        claim(model, "p1", { session_id: SESSION, role: "_.reviewer", soft: true })
      );
      const refusedRow = model.row(SESSION)?.topics;
      const taken = await answerOf(
        claim(model, "p1", {
          session_id: SESSION,
          role: "_.reviewer",
          soft: true,
          previous_session_id: OTHER_SESSION,
        })
      );
      return {
        refused,
        refusedRow,
        taken: taken.status,
        claim: model.roleClaim("reviewer")?.holder,
        applied: model.log().map(({ applied }) => applied),
      };
    },
    want: {
      refused: {
        status: 409,
        body: {
          error: `role reviewer is held by ${OTHER_SESSION}`,
          role: "reviewer",
          holder: OTHER_SESSION,
        },
      },
      refusedRow: [AGENT],
      taken: 200,
      claim: SESSION,
      applied: [true, false, true],
    },
  },
  {
    name: "a soft claim of a role held under the claimant's own session id is granted to the process the claim names and refused to another process (role_holder.go:162-168, roles.go:51-58)",
    run: async (model) => {
      model.seedRow(SESSION, { order: 10, topics: [AGENT] });
      await claim(model, "p1", {
        session_id: SESSION,
        role: "_.reviewer",
        client_instance_id: "a",
      });
      const same = await answerOf(
        claim(model, "p1", {
          session_id: SESSION,
          role: "_.reviewer",
          soft: true,
          client_instance_id: "a",
        })
      );
      const another = await answerOf(
        claim(model, "p2", {
          session_id: SESSION,
          role: "_.reviewer",
          soft: true,
          client_instance_id: "b",
        })
      );
      return { same: same.status, another, claim: model.roleClaim("reviewer") };
    },
    want: {
      same: 200,
      another: {
        status: 409,
        body: { error: `role reviewer is held by ${SESSION}`, role: "reviewer", holder: SESSION },
      },
      claim: { holder: SESSION, clientInstanceID: "a", handedBack: false, revision: 2 },
    },
  },
  {
    name: "a claim by a session with no registration is refused 404, and one naming no session or no role is refused 400, each claiming nothing (api.go:2027-2038, 2068-2080)",
    run: async (model) => ({
      unregistered: await answerOf(claim(model, "p1", { session_id: SESSION, role: "reviewer" })),
      noSession: await answerOf(claim(model, "p1", { role: "reviewer" })),
      noRole: await answerOf(claim(model, "p1", { session_id: SESSION, role: " " })),
      claim: model.roleClaim("reviewer"),
    }),
    want: {
      unregistered: { status: 404, body: { error: "session is not registered" } },
      noSession: {
        status: 400,
        body: { error: "session_id is required", expected: ["session_id"] },
      },
      noRole: { status: 400, body: { error: "role is required", expected: ["role"] } },
      claim: undefined,
    },
  },
  {
    name: "an unsubscribe of the role's topic refused by order frees nothing, one naming no process marks the claim handed back and keeps the topic without storing its order, and one from the process the claim names frees the claim (interest_writes.go:470-511; role_release.go:25-30, 47-72, 115-119; roles.go:51-53)",
    run: async (model) => {
      model.seedRow(SESSION, { order: 10, topics: [AGENT] });
      await claim(model, "p1", { session_id: SESSION, role: "reviewer", client_instance_id: "a" });
      const refused = (await release(model, [ROLE_TOPIC], 5, "a")).status;
      const afterRefusal = model.roleClaim("reviewer");
      const unnamed = await answerOf(release(model, [ROLE_TOPIC], 20));
      const afterUnnamed = { claim: model.roleClaim("reviewer"), row: model.row(SESSION) };
      const named = await answerOf(release(model, [ROLE_TOPIC], 30, "a"));
      return {
        refused,
        afterRefusal,
        unnamed,
        afterUnnamed,
        named,
        claim: model.roleClaim("reviewer"),
        row: model.row(SESSION),
      };
    },
    want: {
      refused: 409,
      afterRefusal: { holder: SESSION, clientInstanceID: "a", handedBack: false, revision: 1 },
      unnamed: { status: 200, body: { removed: [] } },
      afterUnnamed: {
        claim: { holder: SESSION, clientInstanceID: "a", handedBack: true, revision: 2 },
        row: { order: 10, topics: [AGENT, ROLE_TOPIC], shortKeys: [], writes: 2 },
      },
      named: { status: 200, body: { removed: [ROLE_TOPIC] } },
      claim: undefined,
      row: { order: 30, topics: [AGENT], shortKeys: [], writes: 3 },
    },
  },
  {
    name: "a role read answers the live holder while a claim stands and 404 naming no holder once the claim is freed, and orders nothing (api.go:2467-2534; role_holder.go:62-69)",
    run: async (model) => {
      model.seedRow(SESSION, { order: 10, topics: [AGENT] });
      await claim(model, "p1", { session_id: SESSION, role: "reviewer", client_instance_id: "a" });
      const reviewer = `${BASE}/v1/roles/reviewer`;
      const held = await answerOf(model.fetchFor("p1")(reviewer));
      await release(model, [ROLE_TOPIC], 20, "a");
      const freed = await answerOf(model.fetchFor("p1")(reviewer));
      return {
        held,
        freed,
        reads: model
          .log()
          .filter(({ op }) => op === "role")
          .map(({ route, topics, order, applied }) => ({ route, topics, order, applied })),
      };
    },
    want: {
      held: {
        status: 200,
        body: {
          capabilities: [],
          claim_revision: 1,
          client_instance_id: "a",
          dir: "",
          holder: SESSION,
          holder_state: "live",
          host: "listener-model",
          last_seen: expect.any(Number),
          machine_id: "listener-model",
          role: "reviewer",
          title: "",
        },
      },
      freed: {
        status: 404,
        body: { error: "no holder for role reviewer", reason: "unclaimed", claim_revision: 0 },
      },
      reads: [
        { route: "GET /v1/roles/reviewer", topics: [ROLE_TOPIC], order: 0, applied: false },
        { route: "GET /v1/roles/reviewer", topics: [ROLE_TOPIC], order: 0, applied: false },
      ],
    },
  },
  {
    name: "the real transport's setRole reads the model's grant as claimed and its soft refusal as the holder's, and its stop hand-back frees the claim (transport.ts:1410-1539, 896-900, 1243-1245)",
    run: async (model) => {
      const client = createEnvoyClient({ baseUrl: BASE, fetch: model.fetchFor("p1") });
      model.seedRow(OTHER_SESSION, { order: 30, topics: [OTHER_AGENT] });
      await client.subscribe(SUBSCRIPTION);
      const granted = await client.setRole({
        sessionID: SESSION,
        role: "_.reviewer",
        clientInstanceID: "a",
      });
      const refused = await client.setRole({
        sessionID: OTHER_SESSION,
        role: "_.reviewer",
        soft: true,
      });
      await stopHandBack(client)({
        sessionID: SESSION,
        topics: [ROLE_TOPIC],
        clientInstanceID: "a",
      });
      return {
        granted: granted.claimed ? [granted.interest.topics, granted.warnings] : granted,
        refused,
        claim: model.roleClaim("reviewer"),
        topics: model.row(SESSION)?.topics,
      };
    },
    want: {
      granted: [[AGENT, ROLE_TOPIC, TEAM], []],
      refused: { claimed: false, holder: SESSION },
      claim: undefined,
      topics: [AGENT, TEAM],
    },
  },
];

describe("the listener model's role claims", () => {
  for (const row of ROLE_ROWS) {
    test(row.name, async () => {
      expect(await row.run(createListenerModel())).toEqual(row.want);
    });
  }
});
