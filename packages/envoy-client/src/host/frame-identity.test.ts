import { describe, expect, test } from "bun:test";
import type { Envelope } from "@legion/contracts";
import { asLateMessage } from "@legion/test-fixtures/late-message";
import { renderInbound } from "../delivery";
import { marksOf, personInputUuid } from "./card-correlation";
import { frameIdentity } from "./frame-identity";
import { decideDelivery, type HandledIdentity } from "./identity";
import { computeLegacyTakeover, identityFromCard } from "./legacy-takeover";
import { projectRecords } from "./records";
import { completion, EFFECT, found, HOUR, T0 } from "./records-test-fixtures";

const SESSION = "01a01111-2222-7333-8444-555555555555";
const SENDER = "01a0cccc-dddd-7eee-8fff-0123456789ab";
const OWN_TOPIC = `notifications.agent.${SESSION}`;
const OWN_ADDRESS = `session:${SESSION}`;
const ISSUE_TOPIC = "notifications.dispatch.issue.CORE.CORE-1.message.created";
const BINDING = { sessionId: SESSION, journalId: "journal-a" };

type Fields = Readonly<Record<string, unknown>>;

const mail = (fields: Fields = {}): Fields => ({
  event_id: "mail-1",
  source: "agent",
  source_session: SENDER,
  source_event_id: "source-1",
  topic: OWN_TOPIC,
  dedupe_key: "publish.0123456789abcdef0123456789abcdef",
  issued_at: T0,
  payload_summary: "the build is green",
  trace_id: "trace-1",
  ...fields,
});

const github = (fields: Fields = {}): Fields =>
  mail({
    event_id: "github-1",
    source: "github",
    source_session: undefined,
    dedupe_key: "github.source-1",
    payload_summary: "check suite completed",
    payload: JSON.stringify({ conclusion: "success", branches: ["main"] }),
    ...fields,
  });

const outside = (source: string, fields: Fields): Fields =>
  mail({ event_id: `${source}-1`, source, source_session: undefined, ...fields });

const RATE_ID =
  "github-rate.legion-daemon.box-lnx-7.box-lnx-7/4242.1797642123456000000.app.5341305.1";
const DISPATCH_RATE_ID =
  "github-rate.dispatch.dispatch.dispatch-0/1.1797642123456000000.none.dispatch.1";
const REPAIR_ID = "repair:check_run:example-org/example-repo:101:1798372740000000000";
const LANE_ORDER_ID = "lane-control:3:order-1";
const STARTED_COMMIT = "0123456789abcdef0123456789abcdef01234567";
const WHATSAPP_URI = "whatsapp://messages/15551234567/5551234567@s.whatsapp.net";

type OutsideEvent = [what: string, event: Fields];

const LISTED: Readonly<Record<Exclude<Envelope["source"], "agent" | "envoy">, OutsideEvent>> = {
  github: ["a GitHub event", github()],
  slack: [
    "a Slack message",
    outside("slack", {
      source_event_id: "Ev0123456789",
      topic: "notifications.slack.T01234567.C01234567.message",
      dedupe_key: "slack.Ev0123456789",
      payload_summary: "slack message in C01234567 from U01234567: the build is green",
      payload: JSON.stringify({
        kind: "message",
        team_id: "T01234567",
        channel_id: "C01234567",
        user_id: "U01234567",
        text: "the build is green",
      }),
    }),
  ],
  whatsapp: [
    "a WhatsApp message",
    outside("whatsapp", {
      source_event_id: WHATSAPP_URI,
      topic: "notifications.whatsapp.15551234567.5551234567@s.whatsapp.net.message",
      dedupe_key: "whatsapp.1eeb610b3cdd91b298ad5e6d816dfdc45561608b9580389736a5993d54be29db",
      payload_summary: "Hello from WhatsApp",
      payload_ref: WHATSAPP_URI,
    }),
  ],
  ghostwispr: [
    "a Ghost Wispr event",
    outside("ghostwispr", {
      topic: "notifications.ghostwispr.20261128090000.summary.ready",
      dedupe_key: "publish.3f2a9c1e-5b7d-4e8f-9a0b-1c2d3e4f5a6b",
      payload_summary: "ghostwispr summary_ready for session 20261128090000",
      payload: JSON.stringify({
        event_type: "summary_ready",
        session_id: "20261128090000",
        version: "1",
      }),
    }),
  ],
  human: ["a message that a person sent", outside("human", { payload_summary: "hello" })],
  "dispatch-repair": [
    "a CI repair of Dispatch",
    outside("dispatch-repair", {
      source_event_id: REPAIR_ID,
      topic: "notifications.github.example-org.example-repo.ci.repair",
      dedupe_key: REPAIR_ID,
      payload_summary: "repair check_run example-org/example-repo test overdue status 200",
      payload: JSON.stringify({
        repair: true,
        kind: "check_run",
        repo: "example-org/example-repo",
        object_id: 101,
        reason: "overdue",
      }),
    }),
  ],
  "legion-daemon": [
    "a GitHub rate message of a Legion daemon",
    outside("legion-daemon", {
      source_event_id: RATE_ID,
      topic: "notifications.envoy.github_rate._app.5341305",
      dedupe_key: RATE_ID,
      payload_summary: "github rate legion-daemon app 5341305 seq 1: 0 calls, 0 holds",
      payload: JSON.stringify({ seq: 1, scope_kind: "app", scope_id: "5341305", callers: [] }),
    }),
  ],
  program: [
    "a message of a program",
    outside("program", {
      topic: "notifications.team.program.deploys.started",
      dedupe_key: "publish.5d2a9c1e-5b7d-4e8f-9a0b-1c2d3e4f5a6b",
      payload_summary: "the deploy of example-app started",
      payload: JSON.stringify({ app: "example-app", state: "started" }),
    }),
  ],
  dispatch: [
    "Dispatch's notice that a server started",
    outside("dispatch", {
      event_id: `dispatch-server-started-${STARTED_COMMIT}-4`,
      source_event_id: `dispatch-server-started-${STARTED_COMMIT}-4`,
      topic: "notifications.dispatch.server.started",
      dedupe_key: `dispatch-server-started-${STARTED_COMMIT}-4`,
      payload_summary: "dispatch serves 0123456 on every server process",
      payload: JSON.stringify({ commit: STARTED_COMMIT, started_at: "2026-12-27T11:59:00Z" }),
    }),
  ],
};

const OUTSIDE: Readonly<Record<string, OutsideEvent>> = {
  ...LISTED,
  "dispatch-ci-control": [
    "an order to Dispatch's CI lane",
    outside("dispatch-ci-control", {
      source_event_id: LANE_ORDER_ID,
      topic: "notifications.github._lane._control.ci.repair",
      dedupe_key: LANE_ORDER_ID,
      payload_summary: "ci lane suspend, generation 3 (order-1)",
      payload: JSON.stringify({
        kind: "lane_control",
        op: "suspend",
        generation: 3,
        id: "order-1",
      }),
    }),
  ],
  pagerduty: [
    "an event of a source that nobody knows",
    outside("pagerduty", { topic: "notifications.team.builds" }),
  ],
};

const dispatchMessage = (event: Fields, topic = ISSUE_TOPIC): Fields =>
  mail({
    event_id: "dispatch-7",
    source: "dispatch",
    source_session: undefined,
    source_event_id: "7",
    topic,
    dedupe_key: "dispatch-7",
    payload_summary: "CORE-1 message",
    payload: JSON.stringify({
      id: 7,
      seq: 7,
      issue_key: "CORE-1",
      type: "message.created",
      actor: { kind: "user", id: "alice" },
      notify: true,
      created_at: "2026-12-27T11:59:00Z",
      payload: {
        id: "44444444-4444-4444-8444-444444444444",
        issue_key: "CORE-1",
        author: { kind: "user", id: "alice" },
        body: "Look at the build.",
        created_at: "2026-12-27T11:59:00Z",
      },
      ...event,
    }),
  });

function arrives(fields: Fields) {
  const topic = String(fields["topic"]);
  const rendered = renderInbound(JSON.stringify(fields), SESSION, topic);
  return { content: rendered.content, identity: frameIdentity(SESSION, rendered) };
}

describe("a message that an older server sent and the session ended before its update", () => {
  const ID = "44444444-4444-4444-8444-444444444444";
  const NOON = "2026-12-27T12:00:00Z";
  const late = (attempt: number, edited_at: string | null = null) => {
    const alice = { kind: "user", id: "alice" };
    const sent = {
      event: {
        id: 7,
        seq: 7,
        actor: alice,
        notify: false,
        created_at: NOON,
        payload: { id: ID, author: alice, body: "look", created_at: NOON, edited_at },
      },
      delivery: { attempt, mode: "steer" },
    };
    const payload = asLateMessage(JSON.stringify(sent));
    const names = {
      event_id: `late-${attempt}-${edited_at}`,
      dedupe_key: `agent.${SESSION}.${ID}:steer`,
    };
    return arrives(mail({ ...names, source: "dispatch", source_session: undefined, payload }))
      .identity;
  };
  const ended: HandledIdentity = {
    sessionId: SESSION,
    source: "dispatch",
    eventId: "another-route",
    person: { resource: "comment", id: ID, target: OWN_ADDRESS, mode: "steer", attempt: 1 },
  };

  test.each([
    ["withdrawn", { kind: "withdrawn", shown: false, reason: "a Stop took it back" }],
    ["refused", { kind: "refused", shown: false, reason: "the queue is full" }],
    ["failed", { kind: "failed", shown: false, reason: "no answer" }],
  ] as const)("stays away when it was %s, and its Retry and a correction arrive", (_, outcome) => {
    for (const held of [ended, late(1)]) {
      const view = found(projectRecords(BINDING, [{ ...completion(held, outcome), ...BINDING }]));
      const decided = (next: HandledIdentity) =>
        decideDelivery(view, next, undefined, T0 + HOUR).kind;
      expect({
        again: decided(late(1)),
        retry: decided(late(2)),
        corrected: decided(late(1, NOON)),
      }).toEqual({ again: "handled", retry: "unseen", corrected: "unseen" });
    }
  });

  test("shows once with the same words, and again with corrected ones", () => {
    const seen = completion(late(1), { kind: "conversation", shown: true, effect: SEEN });
    const view = found(projectRecords(BINDING, [{ ...seen, ...BINDING }]));
    const decided = (next: HandledIdentity, after = HOUR) =>
      decideDelivery(view, next, undefined, T0 + after).kind;
    expect({
      again: decided(late(1)),
      retry: decided(late(2)),
      laterRetry: decided(late(2), 73 * HOUR),
      corrected: decided(late(1, NOON)),
      correctedRetry: decided(late(2, NOON)),
    }).toEqual({
      again: "handled",
      retry: "handled",
      laterRetry: "unseen",
      corrected: "unseen",
      correctedRetry: "unseen",
    });
  });
});

const SEEN = {
  ...EFFECT,
  row: {
    binding: BINDING,
    journal: { journalId: BINDING.journalId, incarnation: "incarnation-a" },
    location: { kind: "entry" as const, entryId: "entry-a", ordinal: 7 },
  },
  receipt: { ...EFFECT.receipt, binding: BINDING },
};

const afterItWasSeen = (held: HandledIdentity, next: HandledIdentity) => {
  const record = completion(held, { kind: "conversation", shown: true, effect: SEEN });
  const view = found(projectRecords(BINDING, [{ ...record, ...BINDING }]));
  return decideDelivery(view, next, undefined, T0 + HOUR).kind;
};

describe("the words of a session's message", () => {
  const structured = JSON.stringify({ ref: 1, checks: { failed: [] } });
  test.each([
    ["its summary", { payload_summary: "approve A" }, { payload_summary: "approve B" }],
    [
      "its summary beside a structured payload",
      { payload_summary: "approve A", payload: structured },
      { payload_summary: "approve B", payload: structured },
    ],
    [
      "its summary beside a text",
      { payload_summary: "approve A", payload: "the same text" },
      { payload_summary: "approve B", payload: "the same text" },
    ],
    [
      "its text",
      { payload_summary: "approve", payload: "the first text" },
      { payload_summary: "approve", payload: "the second text" },
    ],
    [
      "its structured payload",
      { payload_summary: "approve", payload: structured },
      { payload_summary: "approve", payload: JSON.stringify({ ref: 2, checks: { failed: [] } }) },
    ],
    [
      "whether a payload stands beside it",
      { payload_summary: "approve", payload: structured },
      { payload_summary: `["approve",${structured}]` },
    ],
    [
      "whether its payload is null or not there",
      { payload_summary: "approve" },
      { payload_summary: "approve", payload: "null" },
    ],
  ])("differ where %s differs, so both messages show", (_, first, second) => {
    const held = arrives(mail(first)).identity;
    expect(afterItWasSeen(held, arrives(mail(first)).identity)).toBe("handled");
    expect(afterItWasSeen(held, arrives(mail({ event_id: "mail-2", ...second })).identity)).toBe(
      "unseen"
    );
  });
});

describe("a program's message", () => {
  const program = (dedupe_key: string, fields: Fields = {}) =>
    outside("program", {
      topic: "notifications.team.program.deploys",
      dedupe_key,
      payload_summary: "the deploy started",
      ...fields,
    });
  const MINTED = "publish.3f2a9c1e-5b7d-4e8f-9a0b-1c2d3e4f5a6b";

  test.each([
    ["Dispatch's event", dispatchMessage({}), "dispatch-7"],
    ["GitHub's event", github(), "github.source-1"],
    ["a session's message", mail(), "publish.0123456789abcdef0123456789abcdef"],
    ["a daemon's notice", mail({ dedupe_key: "legion-outbox:17" }), "legion-outbox:17"],
    [
      "another program's message",
      program(MINTED, { event_id: "program-2", topic: "notifications.team.program.backups" }),
      MINTED,
    ],
  ])("and %s under the same key both show, in either order", (_, other, key) => {
    const own = arrives(program(key)).identity;
    const others = arrives(other).identity;
    expect(afterItWasSeen(own, others)).toBe("unseen");
    expect(afterItWasSeen(others, own)).toBe("unseen");
  });

  test("shows once however often it arrives", () => {
    const own = arrives(program(MINTED)).identity;
    expect(afterItWasSeen(own, arrives(program(MINTED)).identity)).toBe("handled");
  });
});

describe("a card that today's release showed", () => {
  const upgraded = (content: string) =>
    found(
      projectRecords(
        BINDING,
        found(
          computeLegacyTakeover({
            binding: BINDING,
            view: found(projectRecords(BINDING, [])),
            now: T0,
            checkpoint: { sources: [{ source: "transcript", incarnation: "a", position: 1 }] },
            follows: { kind: "retain" },
            rows: [
              {
                content,
                effect: SEEN,
              },
            ],
            people: [],
            commands: [],
          })
        )
      )
    );

  const MANNERS: [how: string, fields: Fields][] = [
    ["that wants a reply", {}],
    ["that wants no reply", { expects_reply: false }],
    ["with a title", { sender: { title: "Reviewer (second)" } }],
    [
      "with a title, that wants no reply",
      { sender: { title: "Reviewer (second)" }, expects_reply: false },
    ],
  ];

  test.each([
    ["a session's plain message", mail()],
    ["a session's message with a text", mail({ payload: "All of it.\n\nTwo parts." })],
    [
      "a session's structured message",
      mail({ payload: JSON.stringify({ ref: 1, nested: { list: [1, 2] } }) }),
    ],
    ["a list that a session sent", mail({ payload: JSON.stringify(["one", "two"]) })],
    ["a message of a session with a title", mail({ sender: { title: "Reviewer" } })],
    ["a message of a session that wants no reply", mail({ expects_reply: false })],
    ["a message of a session that calls itself github", mail({ source_session: "github" })],
    [
      "a message with no source that names a publisher as its session",
      mail({ source: undefined, source_session: "slack" }),
    ],
    ...Object.values(OUTSIDE),
    ["a GitHub event without a payload", github({ payload: undefined })],
    [
      "a GitHub rate message of Dispatch",
      outside("dispatch", {
        source_event_id: DISPATCH_RATE_ID,
        topic: "notifications.envoy.github_rate._none.dispatch",
        dedupe_key: DISPATCH_RATE_ID,
        payload_summary: "github rate dispatch none dispatch seq 1: 0 calls, 0 holds",
        payload: JSON.stringify({ seq: 1, scope_kind: "none", scope_id: "dispatch", callers: [] }),
      }),
    ],
    [
      "a message that a person sent and that wants a reply",
      outside("human", { expects_reply: "required" }),
    ],
    ["a Slack message that can have a reply", outside("slack", { expects_reply: "optional" })],
    [
      "a message of an unknown source that wants no reply",
      outside("pagerduty", { expects_reply: false }),
    ],
    [
      "a message that a session with a title sent under a person's name",
      mail({ source: "human", source_session: "ses_3f2a9c1e5b7d", sender: { title: "Reviewer" } }),
    ],
    ["a message that a session sent under GitHub's name", mail({ source: "github" })],
    ["a message of an agent that names no session", mail({ source_session: undefined })],
    [
      "a report of Envoy",
      outside("envoy", {
        topic: "notifications.envoy.exception.notifications.team.builds",
        dedupe_key: "envoy.exception.0123456789abcdef0123456789abcdef",
        payload_summary: "delivery exception: no session took it",
        payload: JSON.stringify({ reason: "no session took it", source: "agent" }),
      }),
    ],
    ["a Dispatch event", dispatchMessage({})],
  ])("hides the next copy of %s", (_, fields) => {
    const { content, identity } = arrives(fields);
    const view = upgraded(content);
    expect(decideDelivery(view, identity, undefined, T0 + 100 * HOUR).kind).toBe("handled");
  });

  describe.each([
    SENDER,
    "ses_3f2a9c1e5b7d",
    "legion-daemon:INFRA",
    "subagent~c2VzX3Y~child",
    ...Object.keys(OUTSIDE),
  ])("of a session with the id %s", (session) => {
    test.each(MANNERS)("%s, hides its next copy", (_, fields) => {
      const { content, identity } = arrives(mail({ source_session: session, ...fields }));
      const view = upgraded(content);
      expect(decideDelivery(view, identity, undefined, T0 + 100 * HOUR).kind).toBe("handled");
    });
  });

  describe.each(Object.entries(OUTSIDE))("and an event of %s with its id", (source, [_, event]) => {
    test.each([
      ...MANNERS.map(([how, fields]): [string, Fields] => [
        `a session called that, ${how}`,
        { source_session: source, ...fields },
      ]),
      ["a session with that title", { sender: { title: source } }],
      [
        "a session with that title, that wants no reply",
        { sender: { title: source }, expects_reply: false },
      ],
    ])("of %s, do not hide each other", (_, fields) => {
      const message = arrives(mail({ event_id: event["event_id"], ...fields }));
      const happened = arrives(event);
      const [afterMessage, afterEvent] = [upgraded(message.content), upgraded(happened.content)];
      const now = T0 + HOUR;
      expect(decideDelivery(afterMessage, happened.identity, undefined, now).kind).toBe("unseen");
      expect(decideDelivery(afterEvent, message.identity, undefined, now).kind).toBe("unseen");
    });
  });

  const SENDERS: [what: string, fields: Fields, sender: string][] = [
    [
      "a source session before a conflicting sender stamp",
      { sender: { session_id: "legion-daemon:CORE", title: "Coordinator (primary)" } },
      SENDER,
    ],
    [
      "a daemon stamp without a source session",
      { source_session: undefined, sender: { session_id: "legion-daemon:CORE" } },
      "legion-daemon:CORE",
    ],
    [
      "a titled daemon stamp without a source session",
      {
        source_session: undefined,
        sender: { session_id: "legion-daemon:CORE", title: "Coordinator (primary)" },
      },
      "legion-daemon:CORE",
    ],
    [
      "the source of a message whose stamp names no daemon",
      { source_session: undefined, sender: { session_id: "github" } },
      "agent",
    ],
    [
      "a daemon stamp under a non-agent source",
      {
        source: "human",
        source_session: undefined,
        sender: { session_id: "legion-daemon:CORE" },
      },
      "legion-daemon:CORE",
    ],
  ];

  test.each(SENDERS)("keeps %s as the card-takeover repeat identity", (_, fields, sender) => {
    const { content, identity } = arrives(mail(fields));
    expect(identity.sender).toBe(sender);
    expect(identityFromCard(BINDING, content)?.sender).toBe(sender);
    expect(decideDelivery(upgraded(content), identity, undefined, T0 + 100 * HOUR).kind).toBe(
      "handled"
    );
  });

  test("a handled daemon message does not hide the same event from another daemon", () => {
    const held = arrives(
      mail({ source_session: undefined, sender: { session_id: "legion-daemon:CORE" } })
    );
    const next = arrives(
      mail({ source_session: undefined, sender: { session_id: "legion-daemon:OTHER" } })
    ).identity;
    expect(afterItWasSeen(held.identity, next)).toBe("unseen");
    expect(decideDelivery(upgraded(held.content), next, undefined, T0 + HOUR).kind).toBe("unseen");
  });
});

const POSTED = "44444444-4444-4444-8444-444444444444";
const personPost = (
  edited_at: string | null,
  event_id: string,
  dedupe_key = `agent.${SESSION}.${event_id}`
): Fields => {
  const author = { id: "alice", kind: "user" };
  return mail({
    event_id,
    source: "dispatch",
    source_session: undefined,
    dedupe_key,
    payload: JSON.stringify({
      event: {
        actor: author,
        issue_key: null,
        payload: {
          author,
          body: `the text of ${event_id}`,
          created_at: "2026-12-27T11:59:00Z",
          edited_at,
          deleted_at: null,
          deleted_by: null,
          id: POSTED,
          issue_key: null,
          artifact_id: null,
          artifact_name: "",
          direct_session_id: SESSION,
          reply_to: null,
          answers: null,
          ask_id: null,
          mentions: [{ target: `session:${SESSION}`, delivery: "steer", session_id: SESSION }],
          deliveries: [],
          reply_block: null,
        },
        type: "comment.created",
      },
      delivery: {
        attempt: 1,
        mode: "steer",
        comment_id: POSTED,
        target: `session:${SESSION}`,
      },
    }),
  });
};

const mention = (): Fields =>
  mail({
    event_id: "comment-1",
    source: "dispatch",
    source_session: undefined,
    dedupe_key: `agent.${SESSION}.comment-1`,
    payload: JSON.stringify({
      event: {
        actor: { id: "alice", kind: "user" },
        issue_key: "CORE-1",
        payload: {
          artifact_id: null,
          artifact_name: "spec.md",
          artifact_slug: "spec",
          ask_id: null,
          author: { id: "alice", kind: "user" },
          body: "Look at the build.",
          created_at: "2026-12-27T11:59:00Z",
          edited_at: null,
          deliveries: [],
          id: "55555555-5555-4555-8555-555555555555",
          issue_key: "CORE-1",
          mentions: [],
          project_key: "CORE",
          reply_to: null,
        },
        type: "comment.created",
      },
      delivery: {
        attempt: 1,
        comment_id: "55555555-5555-4555-8555-555555555555",
        mode: "aside",
        target: "role:reviewer",
      },
    }),
  });

test("an identity holds no words of a session's message", () => {
  const { identity } = arrives(mail({ payload_summary: "for my subagent", payload: "alone" }));
  expect(identity.wordsDigest).toMatch(/^[0-9a-f]{64}$/);
  expect(JSON.stringify(identity)).not.toMatch(/subagent|alone/);
});

test("the marks and input UUIDs that a shipped build stored keep their form", () => {
  const cards: readonly [Fields, string][] = [
    [mail(), "20bee104db3358721c188d8d 199b72c66a572549b1cfdf6c"],
    [
      mail({
        payload_summary: "approve",
        payload: JSON.stringify({ ref: 1, checks: { failed: [] } }),
      }),
      "fe08b40bdb5cc3300f6557b2 4ecf5c1f42da89a0cc197d30",
    ],
    [github(), "22fa2addd9eb22482a3c6e6c 4e5320f5aa5f15a8d34074c5"],
    [
      personPost(null, "post-1"),
      "ec6f2e587b15922858659856 3aefcb6b5b3114e81af11007 26b6c695a8c0ddc3d59ebb61",
    ],
    [
      personPost("2026-12-27T12:01:00Z", "post-2"),
      "20323effdc7174bbef253c4f b19c7babb64254fca713688f 78234bdea09cf0d223fe67e1",
    ],
    [mention(), "17e99016b369fa9a77273c9b c791e493af725ac7b52c3143 61b10f343a17673e642b5206"],
  ];
  for (const [fields, marks] of cards)
    expect(marksOf(arrives(fields).identity, "secret-a").join(" ")).toBe(marks);

  const inputs: readonly [Fields, words: string, card: string][] = [
    [
      personPost(null, "post-1"),
      "2b7e13f5-59d6-833f-a028-dca49a18000c",
      "4b2b96a4-c7fd-8771-92dc-62ac0aca4349",
    ],
    [
      personPost("2026-12-27T12:01:00Z", "post-2"),
      "c7d8334f-7fc8-8304-85f5-0d2642e4511a",
      "7cc62fd2-2f86-8a4d-bbec-ded153fda79c",
    ],
    [mention(), "2000e37b-e40a-8ff4-83c8-68c2d6869c41", "300b24e4-c90d-85b8-b47a-c81bc4eff4aa"],
  ];
  for (const [fields, words, card] of inputs) {
    const { identity } = arrives(fields);
    expect([personInputUuid(identity), personInputUuid(identity, "card")]).toEqual([words, card]);
  }
});

test.each([
  ["a key of its own", undefined],
  ["the same key", `agent.${SESSION}.44444444-4444-4444-8444-444444444444:steer`],
])(
  "a corrected text of the same attempt under %s is new, and the text before it is a repeat of it",
  (_, key) => {
    const first = arrives(personPost(null, "post-1", key)).identity;
    const corrected = arrives(personPost("2026-12-27T12:01:00Z", "post-2", key)).identity;
    expect(first.person?.attempt).toBe(1);
    expect(afterItWasSeen(first, corrected)).toBe("unseen");
    expect(afterItWasSeen(corrected, first)).toBe("handled");
  }
);

test("only an event that shows to nobody is a silent copy", () => {
  const silent = (fields: Fields) => arrives(fields).identity["silent"] === true;
  expect(silent(dispatchMessage({ notify: false, quiet: true }))).toBe(true);
  expect(silent(dispatchMessage({ notify: false, quiet: true }, OWN_TOPIC))).toBe(false);
  expect(silent(dispatchMessage({ actor: { kind: "session", id: SESSION } }))).toBe(true);
  expect(silent(dispatchMessage({}))).toBe(false);
  expect(silent(mail())).toBe(false);
});
