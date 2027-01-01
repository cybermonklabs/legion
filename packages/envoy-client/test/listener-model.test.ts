import { describe, expect, test } from "bun:test";
import { settled } from "@legion/test-fixtures/wait";
import {
  createEnvoyClient,
  type SubscribeInput,
  stopHandBack,
  taskSubagentAddress,
} from "../src/transport";
import { createScheduler } from "./harness-scheduler";
import {
  type Arrival,
  createListenerModel,
  createRelayedMail,
  HAND_BACK_APPLIED_WITHIN_MS,
  type ListenerAge,
  type ListenerModel,
  UNFOLLOW_APPLIED_WITHIN_MS,
} from "./listener-model";

const BASE = "http://listener.test";
const SESSION = "ses_model";
const AGENT = "notifications.agent.ses_model";
const TEAM = "notifications.team.model";
const OTHER = "notifications.team.other";
const FULL_KEY = "notifications.github.example-org.example-repo";
const SHORT_KEY = "github.example-org.example-repo";
const OTHER_SESSION = "ses_model_other";
const OTHER_AGENT = "notifications.agent.ses_model_other";
const ROLE_TOPIC = "notifications.role.reviewer";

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
  signal?: AbortSignal
): Promise<Response> {
  const body = {
    session_id: SESSION,
    dir: "/work",
    topics,
    port: 0,
    title: "model",
    driving: true,
    delivery: { consumer: true, epoch: "epoch-1" },
  };
  return post(model, process, "/v1/interests/subscribe", body, signal);
}

function unsubscribe(
  model: ListenerModel,
  process: string,
  topics: readonly string[],
  options: { readonly signal?: AbortSignal; readonly clientInstanceID?: string } = {}
): Promise<Response> {
  const body = {
    session_id: SESSION,
    topics,
    ...(options.clientInstanceID === undefined
      ? {}
      : { client_instance_id: options.clientInstanceID }),
  };
  return post(model, process, "/v1/interests/unsubscribe", body, options.signal);
}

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

function marks(arrivals: readonly Arrival[]) {
  return arrivals.map(({ op, appliedAt, status, held, holdEnd, end }) => [
    op,
    appliedAt,
    status,
    held,
    holdEnd,
    end,
  ]);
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

const OWN_CHILD = `notifications.agent.${taskSubagentAddress(SESSION, "one")}`;
const OTHER_CHILD = `notifications.agent.${taskSubagentAddress(OTHER_SESSION, "one")}`;

type Row = {
  readonly name: string;
  readonly go: string;
  readonly age?: ListenerAge;
  readonly run: (model: ListenerModel) => Promise<unknown>;
  readonly want: unknown;
};

const ROWS: readonly Row[] = [
  {
    name: "a subscribe merges its topics into the row, sorted, with the session's agent subject",
    go: "internal/store/interest_writes.go mergeForUpsert, internal/store/interest.go MergedTopics",
    run: async (model) => {
      model.seedRow(SESSION, [OTHER]);
      const answer = await answerOf(subscribe(model, "p1", [TEAM]));
      return {
        answer,
        row: model.row(SESSION),
        arrivals: model.log().map(({ process, route, op, session, topics, appliedAt, end }) => ({
          process,
          route,
          op,
          session,
          topics,
          appliedAt,
          end,
        })),
      };
    },
    want: {
      answer: { status: 200, body: expect.objectContaining({ topics: [AGENT, TEAM, OTHER] }) },
      row: { topics: [AGENT, TEAM, OTHER] },
      arrivals: [
        {
          process: "p1",
          route: "POST /v1/interests/subscribe",
          op: "subscribe",
          session: SESSION,
          topics: [TEAM],
          appliedAt: 1,
          end: "answered",
        },
      ],
    },
  },
  {
    name: "a subscribe answers the stored row with a consumer delivery",
    go: "cmd/listener/api.go subscribeHandler, listenerwire/listenerwire.go SubscribeResponse",
    run: async (model) => answerOf(subscribe(model, "p1", [TEAM])),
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
    name: "a subscribe stores a topic in its old form, and warns of each that the session named but its own agent subject",
    go: "internal/store/legacy_topics.go LegacyTopicWarnings, oldFormOf",
    run: async (model) => {
      model.seedRow(SESSION, ["notifications.dispatch.issue.INFRA-1"]);
      const { status, body } = await answerOf(
        subscribe(model, "p1", [
          "notifications.role.legion-infra-x-implementer",
          "notifications.dispatch.issue.INFRA-12.>",
          "notifications.dispatch.issue.INFRA.INFRA-13",
          AGENT,
          TEAM,
        ])
      );
      return { status, warnings: (body as { readonly warnings?: unknown }).warnings };
    },
    want: {
      status: 200,
      warnings: [
        "notifications.role.legion-infra-x-implementer is the old form of notifications.role.INFRA.legion-infra-x-implementer; a role's lane delivers nothing to an interest: claim INFRA.legion-infra-x-implementer through POST /v1/roles/set",
        "notifications.dispatch.issue.INFRA-12.> is the old form of notifications.dispatch.issue.INFRA.INFRA-12.>; register notifications.dispatch.issue.INFRA.INFRA-12.>",
      ],
    },
  },
  {
    name: "a subscribe leaves a topic without its full name out of the row, and answers 200 with a warning",
    go: "cmd/listener/api.go registrationAnswer, cmd/listener/session_delivery.go sessionFilterLeftOut",
    run: async (model) => {
      const answer = await answerOf(subscribe(model, "p1", [SHORT_KEY]));
      return { answer, row: model.row(SESSION) };
    },
    want: {
      answer: {
        status: 200,
        body: expect.objectContaining({
          topics: [AGENT],
          warnings: [
            expect.stringContaining(
              `${SHORT_KEY} was not registered: the consumer filter of ${SESSION} carries only topics`
            ),
          ],
        }),
      },
      row: { topics: [AGENT] },
    },
  },
  {
    name: "a subscribe leaves another session's inbox out of the row, and answers 200 with a warning",
    go: "cmd/listener/api.go registrationAnswer, internal/bus/stream.go ReachesPrivateStreamSubject",
    run: async (model) => {
      const answer = await answerOf(
        subscribe(model, "p1", [
          OTHER_AGENT,
          `notifications.agent.*.${OTHER_SESSION}`,
          OTHER_CHILD,
          OWN_CHILD,
          TEAM,
        ])
      );
      return { answer, row: model.row(SESSION) };
    },
    want: {
      answer: {
        status: 200,
        body: expect.objectContaining({
          topics: [AGENT, OWN_CHILD, TEAM],
          warnings: [
            ...[OTHER_AGENT, `notifications.agent.*.${OTHER_SESSION}`, OTHER_CHILD].map(
              (topic) =>
                `${topic} was not registered: it reaches a private stream subject (another session's inbox, a failed-delivery lane, a session's list, the record of a refused message, or a Legion controller notice lane), and of those a session registers only its own agent subject, ${AGENT}, and the notice lane of a project whose controller role it holds`
            ),
            expect.stringContaining(`${OWN_CHILD} is the old form of `),
          ],
        }),
      },
      row: { topics: [AGENT, OWN_CHILD, TEAM] },
    },
  },
  {
    name: "an unsubscribe removes only the topics it names, each in every form of its interest, and answers the forms it took",
    go: "internal/store/interest.go Remove, oneInterest, internal/store/interest_writes.go otherFormsHeld",
    run: async (model) => {
      model.seedRow(SESSION, [
        "notifications.dispatch.issue.INFRA.INFRA-12.>",
        "notifications.agent.PRIV.ses_model",
        "notifications.role.INFRA.legion-infra-x-implementer",
        "notifications.role.PUB.lead",
        "notifications.role.PRIV.lead",
        "notifications.role.lead",
        "notifications.role._.lead-reviewer",
        "notifications.github.o.r.>",
      ]);
      const answer = await answerOf(
        unsubscribe(model, "p1", [
          "notifications.dispatch.issue.INFRA-12.>",
          "notifications.agent.ses_model",
          "notifications.role.legion-infra-x-implementer",
          "notifications.role.PUB.lead",
          "notifications.role.lead-reviewer",
        ])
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
        topics: [
          "notifications.role.PRIV.lead",
          "notifications.role.lead",
          "notifications.github.o.r.>",
        ],
      },
    },
  },
  {
    name: "an unsubscribe that names no topic empties the row and frees the roles that its process holds, and one for a session with no row removes nothing",
    go: "internal/store/interest_writes.go Registry.Remove, internal/store/role_release.go Registry.releaseAllRoleClaims",
    run: async (model) => {
      model.seedRow(SESSION, [AGENT, TEAM]);
      await claim(model, "p1", { session_id: SESSION, role: "reviewer", client_instance_id: "a" });
      const emptied = await answerOf(unsubscribe(model, "p1", [], { clientInstanceID: "a" }));
      const none = await answerOf(
        post(model, "p1", "/v1/interests/unsubscribe", { session_id: "ses_none", topics: [TEAM] })
      );
      return {
        emptied,
        none,
        row: model.row(SESSION),
        claim: model.roleClaim("reviewer"),
        noRow: model.row("ses_none"),
      };
    },
    want: {
      emptied: { status: 200, body: { removed: [] } },
      none: { status: 200, body: { removed: [] } },
      row: { topics: [] },
      claim: undefined,
      noRow: undefined,
    },
  },
  {
    name: "a removal that waits while a second process follows its topic takes that topic away when it is applied",
    go: "internal/store/interest_writes.go removeInterestTopics",
    run: async (model) => {
      model.seedRow(SESSION, [AGENT, TEAM]);
      const hold = model.holdNext((arrival) => arrival.op === "unsubscribe", "before-apply");
      const removal = answerOf(unsubscribe(model, "p1", [TEAM]));
      await settled("the removal reaches the model and is held", hold.reached);
      const followed = await settled(
        "the second process's subscribe is answered while the removal is held",
        answerOf(subscribe(model, "p2", [TEAM, OTHER]))
      );
      hold.release();
      return {
        followed: followed.status,
        removal: await settled("the released removal is answered", removal),
        row: model.row(SESSION),
        marks: marks(model.log()),
      };
    },
    want: {
      followed: 200,
      removal: { status: 200, body: { removed: [TEAM] } },
      row: { topics: [AGENT, OTHER] },
      marks: [
        ["unsubscribe", 2, 200, "before-apply", "released", "answered"],
        ["subscribe", 1, 200, undefined, undefined, "answered"],
      ],
    },
  },
  {
    name: "a release applies the held call at once, so a call sent after the release finds it applied",
    go: "none: how the model holds a call",
    run: async (model) => {
      model.seedRow(SESSION, [AGENT, TEAM]);
      const hold = model.holdNext((arrival) => arrival.op === "unsubscribe", "before-apply");
      const removal = answerOf(unsubscribe(model, "p1", [TEAM]));
      await settled("the removal reaches the model and is held", hold.reached);
      hold.release();
      const atRelease = model.row(SESSION);
      const later = answerOf(subscribe(model, "p2", [OTHER]));
      return {
        atRelease,
        removal: (await settled("the released removal is answered", removal)).status,
        later: (await settled("the later subscribe is answered", later)).status,
        row: model.row(SESSION),
      };
    },
    want: {
      atRelease: { topics: [AGENT] },
      removal: 200,
      later: 200,
      row: { topics: [AGENT, OTHER] },
    },
  },
  {
    name: "a read answers the session's row, and 404 for a session with none",
    go: "cmd/listener/api.go adminInterestsHandler",
    run: async (model) => {
      model.seedRow(SESSION, [AGENT, TEAM]);
      const fetch = model.fetchFor("p1");
      return {
        found: await answerOf(fetch(`${BASE}/v1/interests/${SESSION}`)),
        missing: await answerOf(fetch(`${BASE}/v1/interests/ses_none`)),
        arrivals: model.log().map(({ op, session, appliedAt }) => [op, session, appliedAt]),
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
      arrivals: [
        ["read", SESSION, undefined],
        ["read", "ses_none", undefined],
      ],
    },
  },
  {
    name: "a route the model does not hold is answered 404 and logged as unmodelled",
    go: "cmd/listener/api.go registerV1Routes",
    run: async (model) => ({
      answer: await answerOf(
        model.fetchFor("p1")(`${BASE}/v1/legion/agents/roles/legion-infra-tester`)
      ),
      arrivals: model.log().map(({ route, op, end }) => [route, op, end]),
    }),
    want: {
      answer: { status: 404, body: { error: "not found" } },
      arrivals: [["GET /v1/legion/agents/roles/legion-infra-tester", "unmodelled", "answered"]],
    },
  },
  {
    name: "an answer lost after the apply leaves the row changed, and its caller sees a reset",
    go: "none: the connection ends",
    run: async (model) => {
      model.seedRow(SESSION, [AGENT, TEAM]);
      const hold = model.holdNext((arrival) => arrival.op === "unsubscribe", "after-apply");
      const call = unsubscribe(model, "p1", [TEAM]).then(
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
      row: { topics: [AGENT] },
      marks: [["unsubscribe", 1, 200, "after-apply", "dropped", "reset"]],
    },
  },
  {
    name: "a call that fails because the bus did not answer is a 503: after the apply the row stays changed, before it nothing changes",
    go: "cmd/listener/api.go writeStoreError, writeBusUnavailable",
    run: async (model) => {
      model.seedRow(SESSION, [AGENT, TEAM]);
      const after = model.holdNext((arrival) => arrival.op === "unsubscribe", "after-apply");
      const removal = unsubscribe(model, "p1", [TEAM]);
      await settled("the removal is applied and its answer held", after.reached);
      after.fail(503);
      const failedAfter = await settled("the removal is answered", removal);
      const before = model.holdNext((arrival) => arrival.op === "subscribe", "before-apply");
      const subscription = subscribe(model, "p1", [OTHER]);
      await settled("the subscribe reaches the model and is held", before.reached);
      before.fail(503);
      const failedBefore = await settled("the subscribe is answered", subscription);
      return {
        after: [failedAfter.status, failedAfter.headers.get("Retry-After")],
        body: await failedAfter.json(),
        before: failedBefore.status,
        row: model.row(SESSION),
        marks: marks(model.log()),
      };
    },
    want: {
      after: [503, "1"],
      body: {
        error: "envoy: the message bus did not answer: nats: timeout",
        code: "bus_unanswered",
      },
      before: 503,
      row: { topics: [AGENT] },
      marks: [
        ["unsubscribe", 1, 503, "after-apply", "failed", "answered"],
        ["subscribe", undefined, 503, "before-apply", "failed", "answered"],
      ],
    },
  },
  {
    name: "a subscribe its caller gives up before the apply is never applied",
    go: "cmd/listener/apiauth.go isStopRequest, which names no subscribe",
    run: async (model) => {
      const hold = model.holdNext((arrival) => arrival.op === "subscribe", "before-apply");
      const stop = new AbortController();
      const call = subscribe(model, "p1", [TEAM], stop.signal).catch((error: Error) => error.name);
      await settled("the subscribe reaches the model and is held", hold.reached);
      stop.abort(new DOMException("The operation timed out.", "TimeoutError"));
      const caller = await settled("the abandoned subscribe ends", call);
      hold.release();
      return { caller, row: model.row(SESSION), marks: marks(model.log()) };
    },
    want: {
      caller: "TimeoutError",
      row: undefined,
      marks: [["subscribe", undefined, undefined, "before-apply", "aborted", "aborted"]],
    },
  },
  {
    name: "an unsubscribe its caller gives up before the apply is still applied when it is released, by a listener without the short rule",
    go: "cmd/listener/apiauth.go isStopRequest, stopOutlivesItsCaller",
    age: "older",
    run: async (model) => {
      model.seedRow(SESSION, [AGENT, TEAM]);
      const hold = model.holdNext((arrival) => arrival.op === "unsubscribe", "before-apply");
      const stop = new AbortController();
      const call = unsubscribe(model, "p1", [TEAM], { signal: stop.signal }).catch(
        (error: Error) => error.name
      );
      await settled("the removal reaches the model and is held", hold.reached);
      stop.abort(new DOMException("The operation timed out.", "TimeoutError"));
      const caller = await settled("the abandoned removal ends", call);
      const abandoned = { row: model.row(SESSION), marks: marks(model.log()) };
      hold.release();
      return { caller, abandoned, row: model.row(SESSION), marks: marks(model.log()) };
    },
    want: {
      caller: "TimeoutError",
      abandoned: {
        row: { topics: [AGENT, TEAM] },
        marks: [["unsubscribe", undefined, undefined, "before-apply", undefined, "aborted"]],
      },
      row: { topics: [AGENT] },
      marks: [["unsubscribe", 1, 200, "before-apply", "released", "aborted"]],
    },
  },
  {
    name: "an unsubscribe its caller gives up before the apply is never applied",
    go: "cmd/listener/apiauth.go unsubscribeContext",
    age: "newer",
    run: async (model) => {
      model.seedRow(SESSION, [AGENT, TEAM]);
      const hold = model.holdNext((arrival) => arrival.op === "unsubscribe", "before-apply");
      const stop = new AbortController();
      const call = unsubscribe(model, "p1", [TEAM], { signal: stop.signal }).catch(
        (error: Error) => error.name
      );
      await settled("the removal reaches the model and is held", hold.reached);
      stop.abort(new DOMException("The operation timed out.", "TimeoutError"));
      const caller = await settled("the abandoned removal ends", call);
      const abandoned = { row: model.row(SESSION), marks: marks(model.log()) };
      hold.release();
      return { caller, abandoned, row: model.row(SESSION), marks: marks(model.log()) };
    },
    want: {
      caller: "TimeoutError",
      abandoned: {
        row: { topics: [AGENT, TEAM] },
        marks: [["unsubscribe", undefined, undefined, "before-apply", "aborted", "aborted"]],
      },
      row: { topics: [AGENT, TEAM] },
      marks: [["unsubscribe", undefined, undefined, "before-apply", "aborted", "aborted"]],
    },
  },
  {
    name: "how long after its arrival a held call can be applied by the older listener: an unsubscribe that names an ordinary topic, one that names only roles or no topic, and any other call for as long as its caller waits",
    go: "cmd/listener/apiauth.go stopRequestBound",
    age: "older",
    run: async (model) => {
      const bounds: number[] = [];
      model.holdEvery(
        () => true,
        "before-apply",
        (hold) => {
          bounds.push(hold.appliedWithinMs);
          hold.release();
        }
      );
      for (const topics of [[TEAM], [ROLE_TOPIC, TEAM], [ROLE_TOPIC], []]) {
        await unsubscribe(model, "p1", topics);
      }
      await subscribe(model, "p1", [TEAM]);
      return bounds;
    },
    want: [
      UNFOLLOW_APPLIED_WITHIN_MS.older,
      UNFOLLOW_APPLIED_WITHIN_MS.older,
      HAND_BACK_APPLIED_WITHIN_MS,
      HAND_BACK_APPLIED_WITHIN_MS,
      Number.POSITIVE_INFINITY,
    ],
  },
  {
    name: "how long after its arrival a held call can be applied by the newer listener: an unsubscribe that names an ordinary topic, one that names only roles or no topic, and any other call for as long as its caller waits",
    go: "cmd/listener/apiauth.go unsubscribeContext",
    age: "newer",
    run: async (model) => {
      const bounds: number[] = [];
      model.holdEvery(
        () => true,
        "before-apply",
        (hold) => {
          bounds.push(hold.appliedWithinMs);
          hold.release();
        }
      );
      for (const topics of [[TEAM], [ROLE_TOPIC, TEAM], [ROLE_TOPIC], []]) {
        await unsubscribe(model, "p1", topics);
      }
      await subscribe(model, "p1", [TEAM]);
      return bounds;
    },
    want: [
      UNFOLLOW_APPLIED_WITHIN_MS.newer,
      UNFOLLOW_APPLIED_WITHIN_MS.newer,
      HAND_BACK_APPLIED_WITHIN_MS,
      HAND_BACK_APPLIED_WITHIN_MS,
      Number.POSITIVE_INFINITY,
    ],
  },
  {
    name: "no call of a killed process ever ends for it, while the older listener still applies the unsubscribe it holds",
    go: "none: how the model holds a call",
    age: "older",
    run: async (model) => {
      model.seedRow(SESSION, [AGENT, TEAM]);
      const ends: string[] = [];
      const ended = (what: string) => () => ends.push(what);
      const hold = model.holdNext((arrival) => arrival.process === "p1", "before-apply");
      const stop = new AbortController();
      void unsubscribe(model, "p1", [TEAM], { signal: stop.signal }).then(
        ended("the held removal was answered"),
        ended("the held removal threw")
      );
      await settled("the removal reaches the model and is held", hold.reached);
      model.kill("p1");
      hold.release();
      stop.abort();
      void subscribe(model, "p1", [OTHER]).then(
        ended("the later subscribe was answered"),
        ended("the later subscribe threw")
      );
      const live = await settled(
        "a live process's subscribe is answered",
        answerOf(subscribe(model, "p2", [TEAM]))
      );
      return {
        ends,
        live: live.status,
        row: model.row(SESSION),
        arrivals: model
          .log()
          .map(({ process, op, appliedAt, end }) => [process, op, appliedAt, end]),
      };
    },
    want: {
      ends: [],
      live: 200,
      row: { topics: [AGENT, TEAM] },
      arrivals: [
        ["p1", "unsubscribe", 1, "killed"],
        ["p1", "subscribe", undefined, "killed"],
        ["p2", "subscribe", 2, "answered"],
      ],
    },
  },
  {
    name: "no call of a killed process ever ends for it, and the newer listener applies no unsubscribe that it holds for it",
    go: "none: how the model holds a call",
    age: "newer",
    run: async (model) => {
      model.seedRow(SESSION, [AGENT, TEAM]);
      const ends: string[] = [];
      const ended = (what: string) => () => ends.push(what);
      const hold = model.holdNext((arrival) => arrival.process === "p1", "before-apply");
      const stop = new AbortController();
      void unsubscribe(model, "p1", [TEAM], { signal: stop.signal }).then(
        ended("the held removal was answered"),
        ended("the held removal threw")
      );
      await settled("the removal reaches the model and is held", hold.reached);
      model.kill("p1");
      hold.release();
      stop.abort();
      void subscribe(model, "p1", [OTHER]).then(
        ended("the later subscribe was answered"),
        ended("the later subscribe threw")
      );
      const live = await settled(
        "a live process's subscribe is answered",
        answerOf(subscribe(model, "p2", [TEAM]))
      );
      return {
        ends,
        live: live.status,
        row: model.row(SESSION),
        arrivals: model
          .log()
          .map(({ process, op, appliedAt, end }) => [process, op, appliedAt, end]),
      };
    },
    want: {
      ends: [],
      live: 200,
      row: { topics: [AGENT, TEAM] },
      arrivals: [
        ["p1", "unsubscribe", undefined, "killed"],
        ["p1", "subscribe", undefined, "killed"],
        ["p2", "subscribe", 1, "answered"],
      ],
    },
  },
  {
    name: "a call held before the apply, released, and held again after it reads as held after the apply until that second hold ends",
    go: "none: how the model holds a call",
    run: async (model) => {
      model.seedRow(SESSION, [AGENT]);
      const before = model.holdNext(({ op }) => op === "subscribe", "before-apply");
      const after = model.holdNext(({ op }) => op === "subscribe", "after-apply");
      const call = subscribe(model, "p1", [TEAM]).then((response) => response.status);
      await settled("the call is held before the apply", before.reached);
      before.release();
      await settled("the call is held again after the apply", after.reached);
      const atSecondHold = marks(model.log());
      after.release();
      const status = await settled("the call is answered", call);
      return { atSecondHold, status, answered: marks(model.log()) };
    },
    want: {
      atSecondHold: [["subscribe", 1, 200, "after-apply", undefined, undefined]],
      status: 200,
      answered: [["subscribe", 1, 200, "after-apply", "released", "answered"]],
    },
  },
  {
    name: "a short registry key an earlier build stored is removed only by its own name",
    go: "internal/store/interest.go Remove, oneInterest",
    run: async (model) => {
      model.seedRow(SESSION, [AGENT, SHORT_KEY, TEAM]);
      const byFullName = await answerOf(unsubscribe(model, "p1", [FULL_KEY]));
      const kept = model.row(SESSION);
      const byKey = await answerOf(unsubscribe(model, "p1", [FULL_KEY, SHORT_KEY]));
      return { byFullName, kept, byKey, row: model.row(SESSION) };
    },
    want: {
      byFullName: { status: 200, body: { removed: [FULL_KEY] } },
      kept: { topics: [AGENT, SHORT_KEY, TEAM] },
      byKey: { status: 200, body: { removed: [FULL_KEY, SHORT_KEY] } },
      row: { topics: [AGENT, TEAM] },
    },
  },
  {
    name: "a registration leaves a stored short registry key out of the row",
    go: "internal/store/interest_writes.go mergeForUpsert (InterestPlan.LeftOut)",
    run: async (model) => {
      model.seedRow(SESSION, [AGENT, SHORT_KEY, TEAM]);
      const answer = await answerOf(subscribe(model, "p1", [OTHER]));
      return { answer, row: model.row(SESSION) };
    },
    want: {
      answer: { status: 200, body: expect.objectContaining({ topics: [AGENT, TEAM, OTHER] }) },
      row: { topics: [AGENT, TEAM, OTHER] },
    },
  },
  {
    name: "a body that is no JSON, a call with no session and a GET of a write route are refused, and change nothing",
    go: "cmd/listener/body_limit.go decodeAPIBody, cmd/listener/api.go registerV1Routes",
    run: async (model) => ({
      noJson: await answerOf(post(model, "p1", "/v1/interests/subscribe", "{")),
      noSession: await answerOf(post(model, "p1", "/v1/interests/unsubscribe", { topics: [TEAM] })),
      wrongMethod: await answerOf(model.fetchFor("p1")(`${BASE}/v1/interests/subscribe`)),
      row: model.row(SESSION),
    }),
    want: {
      noJson: { status: 400, body: { error: "invalid json" } },
      noSession: {
        status: 400,
        body: { error: "session_id is required", expected: ["session_id"] },
      },
      wrongMethod: { status: 405, body: { error: "method not allowed" } },
      row: undefined,
    },
  },
  {
    name: "a removal whose answer the real transport lost after the apply is sent again, and applied again",
    go: "internal/store/interest_writes.go removeInterestTopics",
    run: async (model) => {
      const client = createEnvoyClient({
        baseUrl: BASE,
        fetch: model.fetchFor("p1"),
        retryDelayMs: 0,
      });
      await client.subscribe({ ...SUBSCRIPTION, topics: [TEAM, OTHER] });
      const hold = model.holdNext((arrival) => arrival.op === "unsubscribe", "after-apply");
      const call = client.unsubscribe({ sessionID: SESSION, topics: [TEAM] });
      await settled("the first attempt is applied and its answer held", hold.reached);
      hold.drop();
      await settled("the retried removal ends", call);
      return { marks: marks(model.log()).slice(1), row: model.row(SESSION) };
    },
    want: {
      marks: [
        ["unsubscribe", 2, 200, "after-apply", "dropped", "reset"],
        ["unsubscribe", 3, 200, undefined, undefined, "answered"],
      ],
      row: { topics: [AGENT, OTHER] },
    },
  },
];

const ROLE_ROWS: readonly Row[] = [
  {
    name: "a claim by a registered session merges the role's topic into its row and names the session and its process, and an old role name is answered with a warning",
    go: "cmd/listener/api.go roleSetHandler, internal/store/role_claim.go Registry.SetRoleWithPrevious, internal/store/legacy_topics.go Registry.ClaimedRole",
    run: async (model) => {
      model.seedRow(SESSION, [AGENT]);
      const answer = await answerOf(
        claim(model, "p1", { session_id: SESSION, role: "reviewer", client_instance_id: "a" })
      );
      return {
        answer,
        row: model.row(SESSION),
        claim: model.roleClaim("reviewer"),
        arrivals: model
          .log()
          .map(({ route, op, session, topics, appliedAt }) => [
            route,
            op,
            session,
            topics,
            appliedAt,
          ]),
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
          holder_epoch: 1,
          warnings: ["reviewer is the old form of _.reviewer; claim _.reviewer"],
        },
      },
      row: { topics: [AGENT, ROLE_TOPIC] },
      claim: { holder: SESSION, clientInstanceID: "a", handedBack: false, revision: 1 },
      arrivals: [["POST /v1/roles/set", "claim", SESSION, [ROLE_TOPIC], 1]],
    },
  },
  {
    name: "a claim over another session's claim takes the role's topic off that session's row, and a role named with its project carries no warning",
    go: "internal/store/role_claim.go Registry.SetRoleWithPrevious, internal/store/legacy_topics.go Registry.ClaimedRole",
    run: async (model) => {
      model.seedRow(SESSION, [AGENT]);
      model.seedRow(OTHER_SESSION, [OTHER_AGENT]);
      await claim(model, "p2", { session_id: OTHER_SESSION, role: "_.reviewer" });
      const before = model.row(OTHER_SESSION);
      const answer = await answerOf(
        claim(model, "p1", { session_id: SESSION, role: "_.reviewer", client_instance_id: "a" })
      );
      return {
        before,
        warned: JSON.stringify(answer.body).includes("warnings"),
        row: model.row(SESSION),
        other: model.row(OTHER_SESSION),
        claim: model.roleClaim("reviewer"),
      };
    },
    want: {
      before: { topics: [OTHER_AGENT, ROLE_TOPIC] },
      warned: false,
      row: { topics: [AGENT, ROLE_TOPIC] },
      other: { topics: [OTHER_AGENT] },
      claim: { holder: SESSION, clientInstanceID: "a", handedBack: false, revision: 2 },
    },
  },
  {
    name: "a soft claim of a role another registered session holds is refused, naming the holder, and one that names that holder as its previous session takes it",
    go: "cmd/listener/api.go roleSetHandler, cmd/listener/role_holder.go roleSupersessionVerdict",
    run: async (model) => {
      model.seedRow(SESSION, [AGENT]);
      model.seedRow(OTHER_SESSION, [OTHER_AGENT]);
      await claim(model, "p2", { session_id: OTHER_SESSION, role: "_.reviewer" });
      const soft = { session_id: SESSION, role: "_.reviewer", soft: true };
      const refused = await answerOf(claim(model, "p1", soft));
      const refusedRow = model.row(SESSION);
      const taken = await answerOf(
        claim(model, "p1", { ...soft, previous_session_id: OTHER_SESSION })
      );
      return {
        refused,
        refusedRow,
        taken: taken.status,
        holder: model.roleClaim("reviewer")?.holder,
        applied: model.log().map(({ appliedAt }) => appliedAt),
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
      refusedRow: { topics: [AGENT] },
      taken: 200,
      holder: SESSION,
      applied: [1, undefined, 2],
    },
  },
  {
    name: "a soft claim of a role the claimant's own session holds is granted to the process that holds it and refused to another",
    go: "cmd/listener/role_holder.go roleOwnSessionVerdict, internal/store/roles.go RoleClaim.HeldByProcess",
    run: async (model) => {
      model.seedRow(SESSION, [AGENT]);
      const own = { session_id: SESSION, role: "_.reviewer", client_instance_id: "a" };
      await claim(model, "p1", own);
      const same = await answerOf(claim(model, "p1", { ...own, soft: true }));
      const another = await answerOf(
        claim(model, "p2", { ...own, soft: true, client_instance_id: "b" })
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
    name: "a claim by a session with no registration, one that names no session and one that names no role are refused, and claim nothing",
    go: "cmd/listener/api.go roleSetHandler",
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
    name: "an unsubscribe of the role's topic that names no process marks the claim handed back and keeps the topic, and one from the process that holds the claim frees it",
    go: "internal/store/role_release.go Registry.releaseReadRoleClaim, Registry.markRoleClaimHandedBack, internal/store/interest_writes.go Registry.Remove",
    run: async (model) => {
      model.seedRow(SESSION, [AGENT]);
      await claim(model, "p1", { session_id: SESSION, role: "reviewer", client_instance_id: "a" });
      const unnamed = await answerOf(unsubscribe(model, "p1", [ROLE_TOPIC]));
      const afterUnnamed = { claim: model.roleClaim("reviewer"), row: model.row(SESSION) };
      const named = await answerOf(
        unsubscribe(model, "p1", [ROLE_TOPIC], { clientInstanceID: "a" })
      );
      return {
        unnamed,
        afterUnnamed,
        named,
        claim: model.roleClaim("reviewer"),
        row: model.row(SESSION),
      };
    },
    want: {
      unnamed: { status: 200, body: { removed: [] } },
      afterUnnamed: {
        claim: { holder: SESSION, clientInstanceID: "a", handedBack: true, revision: 2 },
        row: { topics: [AGENT, ROLE_TOPIC] },
      },
      named: { status: 200, body: { removed: [ROLE_TOPIC] } },
      claim: undefined,
      row: { topics: [AGENT] },
    },
  },
  {
    name: "a role read answers the live holder while a claim stands, and 404 once the claim is freed",
    go: "cmd/listener/api.go roleGetHandler",
    run: async (model) => {
      model.seedRow(SESSION, [AGENT]);
      await claim(model, "p1", { session_id: SESSION, role: "reviewer", client_instance_id: "a" });
      const reviewer = `${BASE}/v1/roles/reviewer`;
      const held = await answerOf(model.fetchFor("p1")(reviewer));
      await unsubscribe(model, "p1", [ROLE_TOPIC], { clientInstanceID: "a" });
      const freed = await answerOf(model.fetchFor("p1")(reviewer));
      return { held, freed };
    },
    want: {
      held: {
        status: 200,
        body: {
          capabilities: [],
          claim_revision: 1,
          holder_epoch: 1,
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
    },
  },
  {
    name: "the real transport reads the model's grant as claimed and its soft refusal as the holder's, and its hand-back at a stop frees the claim",
    go: "cmd/listener/api.go roleSetHandler, internal/store/role_release.go Registry.releaseReadRoleClaim",
    run: async (model) => {
      const client = createEnvoyClient({ baseUrl: BASE, fetch: model.fetchFor("p1") });
      model.seedRow(OTHER_SESSION, [OTHER_AGENT]);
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
        row: model.row(SESSION),
      };
    },
    want: {
      granted: [[AGENT, ROLE_TOPIC, TEAM], []],
      refused: { claimed: false, holder: SESSION },
      claim: undefined,
      row: { topics: [AGENT, TEAM] },
    },
  },
];

describe.each([
  ["interest rows", ROWS],
  ["role claims", ROLE_ROWS],
] as const)("the listener model's %s", (_kind, rows) => {
  for (const { name, go, age, run, want } of rows) {
    test(`${name} [${go}]`, async () => {
      expect(await run(createListenerModel(age && { age }))).toEqual(want);
    });
  }
});

describe("what the listener relays to a session", () => {
  test("a message comes again to each new subscription of its subject until one answers `done`", () => {
    const mail = createRelayedMail<{ readonly reply: string }>();
    const pushed: string[] = [];
    const to =
      (subscription: string) =>
      ({ reply }: { readonly reply: string }, delivered: number) => {
        pushed.push(`${reply} ${delivered} to ${subscription}`);
      };
    mail.send("own", { reply: "one" }, to("first"));
    mail.send("own", { reply: "two" }, to("first"));
    mail.answered("one", "done");
    mail.answered("two", "received");
    mail.subscribed("other", to("elsewhere"));
    mail.subscribed("own", to("second"));
    mail.answered("two", "nak");
    mail.subscribed("own", to("third"));
    mail.answered("two", "done");
    mail.subscribed("own", to("fourth"));

    expect(pushed).toEqual([
      "one 1 to first",
      "two 1 to first",
      "two 2 to second",
      "two 3 to third",
    ]);
  });
});

describe("the real transport against the listener model", () => {
  const sentAs = (outcome: Promise<unknown>): Promise<string> =>
    outcome.then(
      () => "sent",
      (error: unknown) => String(error)
    );

  test("a subscribe that the listener applies after the session's newer unsubscribe does not put the removed topic back", async () => {
    const model = createListenerModel();
    const client = createEnvoyClient({
      baseUrl: BASE,
      fetch: model.fetchFor("p1"),
      retryDelayMs: 0,
    });
    await client.subscribe({ ...SUBSCRIPTION, topics: [OTHER] });
    const held = model.holdNext(({ op }) => op === "subscribe", "before-apply");
    const following = sentAs(client.subscribe({ ...SUBSCRIPTION, topics: [OTHER, TEAM] }));
    await settled("the follow is held before the apply", held.reached);
    const removing = sentAs(client.unsubscribe({ sessionID: SESSION, topics: [TEAM] }));
    await settled("a turn for the removal to reach the listener", Promise.resolve());
    held.release();
    const outcomes = await settled("both calls end", Promise.all([following, removing]));

    expect({ outcomes, topics: model.row(SESSION)?.topics }).toEqual({
      outcomes: ["sent", "sent"],
      topics: [AGENT, OTHER],
    });
  });

  test("a call that waits behind two silent calls of its session past its own deadline is not sent, and says so", async () => {
    const model = createListenerModel();
    const scheduler = createScheduler({ seed: 3, listener: model });
    try {
      const process = scheduler.start("p");
      const client = createEnvoyClient({
        baseUrl: BASE,
        fetch: scheduler.fetchFor(process),
        retryDelayMs: 0,
      });
      scheduler.hold(({ op }) => op === "subscribe", "before-apply");
      const ends: string[] = [];
      process.run(() => {
        for (const nth of ["first", "second"]) {
          void sentAs(client.subscribe(SUBSCRIPTION)).then((end) =>
            ends.push(`${nth} follow ${end}`)
          );
        }
        void sentAs(client.unsubscribe({ sessionID: SESSION, topics: [TEAM] })).then((end) =>
          ends.push(`removal ${end}`)
        );
      });
      await scheduler.settle();
      for (let step = 0; step < 50 && ends.length < 3; step += 1) {
        const next =
          scheduler.choices().find(({ kind }) => kind === "timer") ??
          scheduler.choices().find(({ kind }) => kind === "advance");
        if (next === undefined) break;
        await scheduler.take(next.id);
      }

      expect({
        removalSent: model.log().some(({ op }) => op === "unsubscribe"),
        removal: ends.find((end) => end.startsWith("removal")),
      }).toEqual({ removalSent: false, removal: expect.stringContaining("was not sent") });
    } finally {
      scheduler.uninstall();
    }
  });
});
