import { describe, expect, spyOn, test } from "bun:test";
import type {
  Actor,
  Artifact,
  Comment,
  DispatchEvent,
  HandoffSummary,
  IssueSteps,
  MessageRead,
  StepRecord,
} from "@legion/contracts";
import { commentDeliveryFields, movedThreads } from "../../__tests__/comment-fixture";
import { messageCorrectionFields } from "../../__tests__/message-fixture";
import { buildActivityItems, dayLabel } from "../activity/activity-model";
import { keptForRoleWait, queuedWait } from "../conversation/delivery";
import { buildIssuePath } from "../refs/page-routes";
import { parseNodeReference, referenceHref } from "../refs/routes";
import { stepRecord } from "../steps/step-record-fixture";
import * as stepsModel from "../steps/steps-model";
import { stepTasks } from "../steps/steps-model";
import capturedRun from "./fixtures/step-with-report.json";
import {
  addressedPlace,
  buildHistory,
  type HistoryBlock,
  type HistoryDay,
  type HistoryEntry,
  type HistoryInput,
  historyBlocks,
  historyDownTo,
  placeUnder,
  turnPlace,
} from "./history-model";
import { CONTROL_LABELS, DECLARED_WORDS, NODE_TYPE_NAMES, wordsIn } from "./page-words";
import { PAGE_SIZE } from "./show-more-fixture";

const KEY = "CORE-1";
const PERSON: Actor = { id: "alice", kind: "user" };
const AGENT: Actor = { id: "planner", kind: "session" };
const DAEMON: Actor = { id: "legion-daemon:CORE", kind: "session" };
const REVIEWER: Actor = { id: "reviewer", kind: "session" };

let seq = 0;
function event(type: string, at: string, payload: unknown, actor: Actor = AGENT): DispatchEvent {
  seq += 1;
  return {
    actor,
    created_at: at,
    id: seq,
    issue_key: KEY,
    notify: false,
    payload,
    seq,
    type,
  } as DispatchEvent;
}

function file(id: string, kind: Artifact["kind"], name: string): Artifact {
  return {
    created_at: "2026-11-05T00:00:00Z",
    created_by: PERSON,
    id,
    issue_key: KEY,
    kind,
    name,
    primary: false,
    project: "CORE",
    ref_key: `artifact:${id}`,
    session_id: null,
    slug: name.replace(".", "-"),
    versions: [],
  };
}

function comment(id: string, at: string, author: Actor, over: Partial<Comment> = {}): Comment {
  return {
    ...commentDeliveryFields(),
    anchor: null,
    ask_id: null,
    author,
    body: `Comment ${id}.`,
    created_at: at,
    edited_at: null,
    id,
    issue_key: KEY,
    reply_to: null,
    resolved: false,
    resolved_at: null,
    resolved_by: null,
    suggestion: null,
    turn: null,
    ...over,
  };
}

const flat = (days: readonly HistoryDay[]): HistoryEntry[] => days.flatMap((day) => day.entries);

const NO_RUNS_READ: Pick<HistoryInput, "handoffs" | "issueCreatedAt" | "runs"> = {
  handoffs: undefined,
  issueCreatedAt: "2026-11-01T00:00:00Z",
  runs: undefined,
};

function message(
  id: string,
  at: string,
  author: Actor,
  over: Partial<MessageRead["message"]> = {}
): MessageRead["message"] {
  return {
    author,
    body: `Message ${id}.`,
    broadcast_id: null,
    created_at: at,
    deliveries: [],
    ...messageCorrectionFields(),
    id,
    in_reply_to: null,
    issue_key: KEY,
    reply_block: null,
    target: null,
    ...over,
  };
}

const TIED = {
  artifact_id: "spec",
  block_id: null,
  mark_id: "mark-1",
  orphaned: false,
  quote: "The words it is tied to.",
  version: 1,
};

function threadsIn(entries: readonly HistoryEntry[]): { replies: string[]; root: string }[] {
  return entries.flatMap((entry) =>
    entry.kind === "thread"
      ? [{ replies: entry.replies.map((one) => one.id), root: entry.root.id }]
      : []
  );
}

const QUESTION = { id: "q1", kind: "question", question: "Ship it?" } as const;

const APPROVAL = { id: "a1", kind: "approval", question: "Approve spec.md (version 2)?" } as const;

const CHECK_STATE = {
  check: "k1",
  checks: ["k1"],
  ci_case: "",
  head: "a".repeat(40),
  pull_requests: [70],
  reason: "fail",
  repo: "acme/widgets",
  state: "no",
};

const FORMER_OUTLINE_KINDS: readonly (readonly [string, Readonly<Record<string, unknown>>])[] = [
  ["ask.anchor_refreshed", { ...QUESTION, anchor: { orphaned: false } }],
  ["ask.answered", QUESTION],
  ["ask.asked_of", { ...QUESTION, asked_of: "bob" }],
  ["ask.edited", QUESTION],
  ["ask.follower_added", { ask_id: QUESTION.id, by: AGENT, session_id: "reviewer" }],
  ["ask.follower_removed", { ask_id: QUESTION.id, by: AGENT, session_id: "reviewer" }],
  ["ask.handed_back", QUESTION],
  ["ask.opened", QUESTION],
  [
    "ask.resolved",
    { ...QUESTION, resolution: { actor: PERSON, kind: "resolved", reason: "" }, state: "resolved" },
  ],
  ["check.state_changed", CHECK_STATE],
  ["child.added", { child_key: "CORE-2" }],
  ["child.status", { child_key: "CORE-2", from: "todo", to: "done" }],
  ["comment.anchor_refreshed", { anchor: { orphaned: false }, artifact_name: "spec.md", id: "c1" }],
  [
    "comment.delivery",
    {
      attempt: 1,
      comment_id: "c1",
      delivery: "btw",
      duplicate: false,
      reply_id: null,
      session_id: "tester-7",
      state: "sent",
      target: "session:tester-7",
    },
  ],
  ["comment.reopened", { artifact_name: "spec.md", id: "c1" }],
  ["comment.resolved", { artifact_name: "spec.md", id: "c1" }],
  ["decision.kept", {}],
  [
    "message.delivery",
    {
      attempt: 1,
      delivery: "steer",
      message_id: "m1",
      session_id: "tester-7",
      state: "sent",
      target: "session:tester-7",
      title: "",
    },
  ],
  ["result.recorded", { check_block_id: "c-units" }],
  ["result.retracted", { check_block_id: "c-units" }],
  ["suggestion.accepted", { artifact_name: "spec.md" }],
  ["suggestion.rejected", { artifact_name: "spec.md" }],
  ["thread.follower_added", { by: REVIEWER, comment_id: "c1", session_id: "reviewer" }],
  ["thread.follower_removed", { by: REVIEWER, comment_id: "c1", session_id: "reviewer" }],
];

const DRAWN_IN_THE_CONVERSATION: readonly string[] = ["ask.answered", "ask.opened"];

function minute(index: number): string {
  return new Date(Date.UTC(2026, 10, 15, 9, index)).toISOString();
}

interface ListedLine {
  readonly at: string;
  readonly person: Actor;
  readonly words: unknown;
}

function activityLines(events: readonly DispatchEvent[]): Map<number, ListedLine> {
  return new Map(
    buildActivityItems({ events: [...events], lastReadSeq: 0, today: "2026-11-15" }).flatMap(
      (item) =>
        item.kind === "event"
          ? [[item.event.id, { at: item.at, person: item.author, words: item.description }]]
          : []
    )
  );
}

function listedIn(lines: ReadonlyMap<number, ListedLine>, id: number): ListedLine {
  const line = lines.get(id);
  if (line === undefined) throw new Error(`Activity lists no line for event ${id}`);
  return line;
}

function historyLines(
  events: readonly DispatchEvent[],
  input: Partial<HistoryInput> = {}
): Map<number, ListedLine> {
  return new Map(
    flat(
      buildHistory({
        artifacts: [],
        asks: [{ id: QUESTION.id, kind: "question" }],
        blocks: new Map(),
        comments: [
          comment("c1", minute(0), PERSON),
          ...movedThreads([{ message: message("m1", minute(0), PERSON), replies: [] }]),
        ],
        events,
        ...NO_RUNS_READ,
        lastReadSeq: 0,
        today: "2026-11-15",
        ...input,
      })
    ).flatMap((entry) =>
      entry.kind === "event"
        ? [[entry.event.id, { at: entry.at, person: entry.author, words: entry.description }]]
        : []
    )
  );
}

test("each of the 24 kinds the outline once drew is a line of the history as Activity lists it, but a question's asking and answer", () => {
  seq = 0;
  expect(FORMER_OUTLINE_KINDS).toHaveLength(24);
  const events = FORMER_OUTLINE_KINDS.map(([type, payload], index) =>
    event(type, minute(index + 1), payload, index % 2 === 0 ? AGENT : PERSON)
  );
  const activity = activityLines(events);
  const history = historyLines(events);

  const table = FORMER_OUTLINE_KINDS.map(([type], index) => [
    type,
    history.get(events[index]?.id ?? -1) ?? "not listed",
  ]);
  expect(table).toEqual(
    FORMER_OUTLINE_KINDS.map(([type], index) => {
      const drawn = events[index];
      if (drawn === undefined) throw new Error(`no event of ${type}`);
      const line = listedIn(activity, drawn.id);
      expect(line.person, `Activity draws ${type} with another person`).toEqual(drawn.actor);
      return [type, DRAWN_IN_THE_CONVERSATION.includes(type) ? "not listed" : line];
    })
  );
  expect(
    [...history.keys()],
    "the history lists its lines in another order than Activity's, newest first"
  ).toEqual([...activity.keys()].filter((id) => history.has(id)));
});

test("an approval request's asking and answer are lines of the history, as the conversation draws no row for it", () => {
  seq = 0;
  const events = [
    event("ask.opened", minute(1), APPROVAL),
    event("ask.answered", minute(2), APPROVAL, PERSON),
  ];
  const activity = activityLines(events);

  expect(activity.size).toBe(2);
  expect([...historyLines(events, { asks: [{ id: APPROVAL.id, kind: "approval" }] })]).toEqual([
    ...activity,
  ]);
});

test("an answer a later answer replaced is a line of the history, and only the question's current answer is left to the conversation", () => {
  seq = 0;
  const events = [
    event("ask.opened", minute(1), QUESTION),
    event("ask.answered", minute(2), QUESTION, PERSON),
    event(
      "ask.answered",
      minute(3),
      { ...QUESTION, previous_answer: { selected: ["Ship"], text: "" } },
      { id: "bob", kind: "user" }
    ),
  ];
  const activity = activityLines(events);
  const [, first] = events;
  if (first === undefined) throw new Error("the first answer was not seeded");

  expect([...historyLines(events)]).toEqual([[first.id, listedIn(activity, first.id)]]);
});

test("a taken-back answer and its take-back are lines of the history, as the conversation draws the question open again", () => {
  seq = 0;
  const answer = { at: minute(2), selected: ["Ship"], text: "", user: "alice" };
  const events = [
    event("ask.opened", minute(1), QUESTION),
    event("ask.answered", minute(2), { ...QUESTION, answer }, PERSON),
    event("ask.opened", minute(3), { ...QUESTION, withdrawn_answer: answer }, PERSON),
  ];
  const activity = activityLines(events);
  const [, answered, takenBack] = events;
  if (answered === undefined || takenBack === undefined) {
    throw new Error("the answer and its take-back were not seeded");
  }

  expect([...historyLines(events)]).toEqual([
    [takenBack.id, listedIn(activity, takenBack.id)],
    [answered.id, listedIn(activity, answered.id)],
  ]);
});

test("a document's saved version and a person's edit of it are lines, an upload is one entry and a handoff is no line", () => {
  seq = 0;
  const spec = file("spec", "doc", "spec.md");
  const shot = file("shot", "image", "shot.png");
  const events = [
    event("artifact.version", minute(1), {
      artifact_id: spec.id,
      name: spec.name,
      version: { number: 2 },
    }),
    event(
      "artifact.human_edited",
      minute(2),
      { artifact_id: spec.id, from_version: 2, name: spec.name, to_version: 3 },
      PERSON
    ),
    event("artifact.created", minute(3), { artifact: shot }, PERSON),
    event("handoff.recorded", minute(4), { handoff_id: "h1", phase: "implement", version: 1 }),
  ];
  const [saved, edited, uploaded] = events;
  if (saved === undefined || edited === undefined || uploaded === undefined) {
    throw new Error("the document's events were not seeded");
  }
  const activity = activityLines(events);
  const days = buildHistory({
    artifacts: [spec, shot],
    asks: [],
    blocks: new Map(),
    comments: [],
    events,
    ...NO_RUNS_READ,
    lastReadSeq: 0,
    today: "2026-11-15",
  });

  expect([...historyLines(events, { artifacts: [spec, shot], comments: [] })]).toEqual(
    [edited, saved].map((one) => [one.id, listedIn(activity, one.id)])
  );
  expect(
    flat(days).flatMap((entry) =>
      entry.kind === "uploads" ? entry.files.map((one) => one.id) : []
    ),
    "the upload is not one entry of its own"
  ).toEqual([uploaded.id]);
});

test("the history draws no line for a row that stands for an event its reader may not see", () => {
  seq = 0;
  const events = [
    event("issue.claimed", "2026-11-15T09:00:00Z", {}),
    event("event.withheld", "2026-11-15T09:01:00Z", {}),
  ];
  const kept = flat(
    buildHistory({
      artifacts: [],
      asks: [],
      blocks: new Map(),
      comments: [],
      events,
      ...NO_RUNS_READ,
      lastReadSeq: 0,
      today: "2026-11-15",
    })
  ).flatMap((entry) => (entry.kind === "event" ? [entry.event.type] : []));

  expect(kept).toEqual(["issue.claimed"]);
});

test("every follower an ask or a thread gains or loses is a line, whoever began the thread", () => {
  seq = 0;
  const among = comment("among", minute(0), AGENT);
  const mine = comment("mine", minute(0), PERSON);
  const events = [
    event("ask.follower_added", minute(1), { ask_id: APPROVAL.id, by: AGENT, session_id: "r" }),
    event("ask.follower_added", minute(2), { ask_id: QUESTION.id, by: AGENT, session_id: "r" }),
    event("ask.follower_removed", minute(3), { ask_id: "unheld", by: AGENT, session_id: "r" }),
    event("thread.follower_added", minute(4), { by: AGENT, comment_id: "among", session_id: "r" }),
    event("thread.follower_removed", minute(5), { by: AGENT, comment_id: "mine", session_id: "r" }),
  ];

  expect([
    ...historyLines(events, {
      asks: [
        { id: APPROVAL.id, kind: "approval" },
        { id: QUESTION.id, kind: "question" },
      ],
      comments: [among, mine],
    }).keys(),
  ]).toEqual(events.map((one) => one.id).reverse());
});

test("one author's uploads within a minute are one entry that opens each file", () => {
  seq = 0;
  const shots = [1, 2, 3].map((at) => file(`shot-${at}`, "image", `shot-${at}.png`));
  const uploads = shots.map((shot, index) =>
    event("artifact.created", `2026-11-15T09:00:${10 + index * 20}Z`, { artifact: shot }, PERSON)
  );
  const later = event(
    "artifact.created",
    "2026-11-15T09:05:00Z",
    { artifact: file("late", "file", "late.txt") },
    PERSON
  );
  const history = (events: typeof uploads) =>
    flat(
      buildHistory({
        artifacts: shots,
        asks: [],
        blocks: new Map(),
        comments: [],
        events,
        ...NO_RUNS_READ,
        lastReadSeq: 0,
        today: "2026-11-15",
      })
    );
  const entries = history([...uploads, later]);

  const runs = entries.flatMap((entry) =>
    entry.kind === "uploads" ? [entry.files.map((one) => one.name)] : []
  );
  expect(runs).toEqual([["late.txt"], ["shot-3.png", "shot-2.png", "shot-1.png"]]);
  const runOf = (drawn: typeof entries) =>
    drawn.find((entry) => entry.kind === "uploads" && entry.files.length > 1)?.id;
  expect(
    runOf(history([...uploads.slice(1), later])),
    "an older page that extends a run of uploads renamed the run"
  ).toBe(runOf(entries));
});

function shot(time: string, name: string, actor: Actor = PERSON): DispatchEvent {
  return event(
    "artifact.created",
    `2026-11-15T${time}Z`,
    { artifact: file(name, "image", `${name}.png`) },
    actor
  );
}

function uploadRuns(events: readonly DispatchEvent[]): { files: number[]; id: string }[] {
  return flat(
    buildHistory({
      artifacts: [],
      asks: [],
      blocks: new Map(),
      comments: [],
      events,
      ...NO_RUNS_READ,
      lastReadSeq: 0,
      today: "2026-11-15",
    })
  ).flatMap((entry) =>
    entry.kind === "uploads" ? [{ files: entry.files.map((one) => one.id), id: entry.id }] : []
  );
}

test("an older page that extends the oldest run of uploads moves no file of a run drawn", () => {
  seq = 999;
  const uploads = [
    shot("09:00:00", "first"),
    shot("09:00:50", "second"),
    shot("09:01:20", "third"),
    shot("09:02:00", "fourth"),
  ];
  const firstPage = uploadRuns(uploads.slice(1));
  const whole = uploadRuns(uploads);

  expect(firstPage, "the first page's runs are not counted back from each run's newest").toEqual([
    { files: [1003, 1002], id: "uploads:1003" },
    { files: [1001], id: "uploads:1001" },
  ]);
  for (const run of firstPage) {
    const holders = new Set(run.files.map((id) => whole.find((one) => one.files.includes(id))?.id));
    expect([...holders], `the older page moved a file of ${run.id} to another run`).toEqual([
      run.id,
    ]);
  }
  expect(whole, "the older page did more than extend the oldest run").toEqual([
    { files: [1003, 1002], id: "uploads:1003" },
    { files: [1001, 1000], id: "uploads:1001" },
  ]);
});

test("a newer upload within a minute of the newest run's newest upload joins it and splits off the run's uploads more than a minute older than it", () => {
  seq = 0;
  const drawn = [
    shot("09:00:00", "early"),
    shot("09:00:20", "agents", AGENT),
    shot("09:00:40", "first"),
    shot("09:01:20", "second"),
  ];
  const before = uploadRuns(drawn);
  expect(before.map((run) => run.files)).toEqual([[4, 3], [2], [1]]);

  const after = uploadRuns([...drawn, shot("09:02:00", "third")]);

  expect(after[0]?.files, "the newer upload did not join the newest run's newest upload").toEqual([
    5, 4,
  ]);
  expect(
    after[1]?.files,
    "the newest run's upload 80 s older than the newer one was not split off into a run of its own"
  ).toEqual([3]);
  expect(after.slice(2), "a newer upload moved a file of a run under the newest").toEqual(
    before.slice(1)
  );
});

test("three uploads 40 s apart are two entries, the newest two together", () => {
  seq = 0;
  expect(
    uploadRuns([shot("09:00:00", "first"), shot("09:00:40", "second"), shot("09:01:20", "third")]),
    "the upload 80 s older than the newest is in the newest run"
  ).toEqual([
    { files: [3, 2], id: "uploads:3" },
    { files: [1], id: "uploads:1" },
  ]);
});

test("a thread agents wrote among themselves is one entry with its replies, until a person writes", () => {
  seq = 0;
  const root = comment("among", "2026-11-15T09:00:00Z", AGENT);
  const reply = comment(
    "answer",
    "2026-11-15T09:01:00Z",
    { id: "reviewer", kind: "session" },
    {
      answers: "among",
      reply_to: "among",
    }
  );
  const daemon: MessageRead = {
    message: {
      author: DAEMON,
      body: "The daemon moved the issue.",
      broadcast_id: null,
      created_at: "2026-11-15T09:02:00Z",
      deliveries: [],
      ...messageCorrectionFields(),
      id: "daemon",
      in_reply_to: null,
      issue_key: KEY,
      reply_block: null,
      target: null,
    },
    replies: [],
  };
  const history = (comments: Comment[], asks: HistoryInput["asks"] = []) =>
    flat(
      buildHistory({
        artifacts: [],
        asks,
        blocks: new Map(),
        comments: [...comments, ...movedThreads([daemon])],
        events: [],
        ...NO_RUNS_READ,
        lastReadSeq: 0,
        today: "2026-11-15",
      })
    ).flatMap((entry) =>
      entry.kind === "thread"
        ? [{ replies: entry.replies.map((one) => one.id), root: entry.root.id }]
        : []
    );

  expect(history([root, reply])).toEqual([
    { replies: [], root: "daemon" },
    { replies: ["answer"], root: "among" },
  ]);
  const person = comment("person", "2026-11-15T09:03:00Z", PERSON, {
    answers: "answer",
    reply_to: "among",
  });
  expect(history([root, reply, person])).toEqual([{ replies: [], root: "daemon" }]);
  const ask = { id: "approval-1", kind: "approval" as const };
  const later = comment("approve-later", "2026-11-15T08:30:00Z", AGENT, { ask_id: ask.id });
  const earlier = comment("approve-first", "2026-11-15T08:00:00Z", AGENT, { ask_id: ask.id });
  expect(history([later, earlier], [ask])).toEqual([
    { replies: [], root: "daemon" },
    { replies: ["approve-later"], root: "approve-first" },
  ]);
});

test("a thread the Legion daemon began is one entry, and stays one when a person replies", () => {
  seq = 0;
  const root = message("daemon", "2026-11-15T09:00:00Z", DAEMON);
  const agent = message("planner-reply", "2026-11-15T09:01:00Z", AGENT, { in_reply_to: "daemon" });
  const person = message("person-reply", "2026-11-15T09:02:00Z", PERSON, {
    in_reply_to: "daemon",
  });

  expect(threadsIn(flat(daysOf([], 0, [], [{ message: root, replies: [agent] }])))).toEqual([
    { replies: ["planner-reply"], root: "daemon" },
  ]);
  expect(threadsIn(flat(daysOf([], 0, [], [{ message: root, replies: [agent, person] }])))).toEqual(
    [{ replies: ["planner-reply", "person-reply"], root: "daemon" }]
  );
});

test("carried agent-only threads join history, while threads tied to text stay in the margin", () => {
  seq = 0;
  const note = message("note", "2026-11-15T09:00:00Z", AGENT);
  const between = message("asked", "2026-11-15T09:01:00Z", AGENT, {
    target: "role:legion-p-core-1-reviewer",
  });
  const answer = message("answered", "2026-11-15T09:02:00Z", REVIEWER, { in_reply_to: "asked" });
  const tied = comment("tied", "2026-11-15T09:03:00Z", AGENT, { anchor: TIED });
  const tiedReply = comment("tied-reply", "2026-11-15T09:04:00Z", REVIEWER, {
    answers: "tied",
    reply_to: "tied",
  });
  const post = comment("post", "2026-11-15T09:05:00Z", AGENT);

  expect(
    threadsIn(
      flat(
        daysOf(
          [],
          0,
          [tied, tiedReply, post],
          [
            { message: note, replies: [] },
            { message: between, replies: [answer] },
          ]
        )
      )
    )
  ).toEqual([
    { replies: [], root: "post" },
    { replies: ["answered"], root: "asked" },
    { replies: [], root: "note" },
  ]);
});

test("no event that creates, edits, deletes, answers, takes or withdraws a post, or reports whether its session saved it, is a line, whichever thread it is of", () => {
  seq = 0;
  const daemon = message("daemon", "2026-11-15T09:00:00Z", DAEMON);
  const daemonReply = message("daemon-reply", "2026-11-15T09:01:00Z", PERSON, {
    in_reply_to: "daemon",
  });
  const note = message("note", "2026-11-15T09:02:00Z", AGENT);
  const post = comment("post", "2026-11-15T09:03:00Z", AGENT);
  const mine = comment("mine", "2026-11-15T09:04:00Z", PERSON);
  const at = "2026-11-15T09:10:00Z";
  const events = [
    ...["post", "mine"].flatMap((id) => [
      ...["comment.created", "comment.edited", "comment.deleted", "comment.answered"].map((type) =>
        event(type, at, { id })
      ),
      event("comment.accepted", at, { comment_id: id }),
      event("comment.withdrawn", at, { comment_id: id }),
      event("comment.written", at, { comment_id: id }),
    ]),
    ...["daemon", "daemon-reply", "note"].flatMap((id) => [
      ...["message.created", "message.edited", "message.deleted", "message.answered"].map((type) =>
        event(type, at, { id })
      ),
      event("message.accepted", at, { message_id: id }),
      event("message.withdrawn", at, { message_id: id }),
    ]),
    event("issue.closed", at, {}),
  ];

  const lines = flat(
    daysOf(
      events,
      0,
      [post, mine],
      [
        { message: daemon, replies: [daemonReply] },
        { message: note, replies: [] },
      ]
    )
  ).flatMap((entry) => (entry.kind === "event" ? [entry.event.type] : []));
  expect(lines).toEqual(["issue.closed"]);
});

test("a delivery of a message is a line, whether a thread the daemon began or an agent's note", () => {
  seq = 0;
  const daemon = message("daemon", "2026-11-15T09:00:00Z", DAEMON);
  const note = message("note", "2026-11-15T09:01:00Z", AGENT);
  const delivered = (id: string) =>
    event("message.delivery", "2026-11-15T09:02:00Z", {
      message_id: id,
      session_id: "tester-7",
      state: "sent",
      target: "session:tester-7",
    });

  const lines = flat(
    daysOf(
      [delivered("daemon"), delivered("note")],
      0,
      [],
      [
        { message: daemon, replies: [] },
        { message: note, replies: [] },
      ]
    )
  ).flatMap((entry) =>
    entry.kind === "event" && entry.event.type === "message.delivery"
      ? [{ id: entry.event.payload.message_id, line: entry.description }]
      : []
  );
  expect(lines).toEqual(
    ["note", "daemon"].map((id) => ({
      id,
      line: ["sent a message to ", { sessionId: "tester-7", storedTitle: undefined }],
    }))
  );
});

function november(day: number, hour: number, minute = 0): string {
  return new Date(2026, 10, day, hour, minute).toISOString();
}

test("each day is headed, newest first, and the read mark falls between read and unread", () => {
  seq = 0;
  const events = [
    event("issue.claimed", november(13, 9), {}),
    event("issue.claimed", november(14, 9), {}),
    event("issue.claimed", november(15, 9), {}),
  ];
  const days = buildHistory({
    artifacts: [],
    asks: [],
    blocks: new Map(),
    comments: [],
    events,
    ...NO_RUNS_READ,
    lastReadSeq: 2,
    today: "2026-11-15",
  });

  expect(days.map((day) => day.date)).toEqual(["2026-11-15", "2026-11-14", "2026-11-13"]);
  expect(
    wordsIn(`${days[0]?.label} ${days[1]?.label}`).filter((word) => !DECLARED_WORDS.includes(word)),
    "a day's heading draws a word the page does not declare"
  ).toEqual([]);
  expect(days.map((day) => day.label)).toEqual([
    CONTROL_LABELS.history_today,
    CONTROL_LABELS.history_yesterday,
    dayLabel("2026-11-13", "2026-11-15"),
  ]);
  expect(days[0]?.entries.map((entry) => entry.kind)).toEqual(["event", "unread"]);
  expect(days[1]?.entries.map((entry) => entry.kind)).toEqual(["event"]);
});

test("the read mark falls inside a day where that day holds read and unread entries", () => {
  seq = 0;
  const events = [
    event("issue.claimed", "2026-11-15T08:00:00Z", {}),
    event("issue.claimed", "2026-11-15T09:00:00Z", {}),
  ];
  const days = buildHistory({
    artifacts: [],
    asks: [],
    blocks: new Map(),
    comments: [],
    events,
    ...NO_RUNS_READ,
    lastReadSeq: 1,
    today: "2026-11-15",
  });
  expect(days[0]?.entries.map((entry) => entry.kind)).toEqual(["event", "unread", "event"]);
});

test("a thread that began before the oldest event read so far waits for its page", () => {
  seq = 0;
  const old = comment("old", "2026-11-10T09:00:00Z", AGENT);
  const recent = comment("recent", "2026-11-15T09:00:00Z", AGENT);
  const events = [event("issue.claimed", "2026-11-14T09:00:00Z", {})];
  const roots = (loadedFrom: string | undefined) =>
    flat(
      buildHistory({
        artifacts: [],
        asks: [],
        blocks: new Map(),
        comments: [old, recent],
        events,
        ...NO_RUNS_READ,
        lastReadSeq: 0,
        ...(loadedFrom === undefined ? {} : { loadedFrom }),
        today: "2026-11-15",
      })
    ).flatMap((entry) => (entry.kind === "thread" ? [entry.root.id] : []));
  expect(roots("2026-11-14T09:00:00Z")).toEqual(["recent"]);
  expect(roots(undefined)).toEqual(["recent", "old"]);
});

function claims(count: number): DispatchEvent[] {
  return Array.from({ length: count }, (_, index) =>
    event("issue.claimed", new Date(Date.UTC(2026, 10, 15, 12, index - count)).toISOString(), {})
  );
}

function daysOf(
  events: readonly DispatchEvent[],
  lastReadSeq = 0,
  comments: readonly Comment[] = [],
  messages: readonly MessageRead[] = []
): HistoryDay[] {
  return buildHistory({
    artifacts: [],
    asks: [],
    blocks: new Map(),
    comments: [...comments, ...movedThreads(messages)],
    events,
    ...NO_RUNS_READ,
    lastReadSeq,
    today: "2026-11-15",
  });
}

function entriesIn(days: readonly HistoryDay[]): number {
  return flat(days).filter((entry) => entry.kind !== "unread").length;
}

test("the history is drawn 20 entries at a time, a thread and a run of uploads one entry each", () => {
  seq = 0;
  const thread = comment("post", "2026-11-15T12:00:30Z", AGENT);
  const replies = ["first", "second"].map((id, index) =>
    comment(id, `2026-11-15T12:00:4${index}Z`, REVIEWER, { answers: "post", reply_to: "post" })
  );
  const events = [
    ...claims(41),
    ...["09:00:10", "09:00:20", "09:00:30"].map((time, index) => shot(time, `run-${index}`)),
  ];
  const days = buildHistory({
    artifacts: [],
    asks: [],
    blocks: new Map(),
    comments: [thread, ...replies],
    events,
    ...NO_RUNS_READ,
    lastReadSeq: 32,
    today: "2026-11-15",
    unreadFrom: "2026-11-15T11:50:00Z",
  });
  expect(entriesIn(days), "the history holds 41 claims, a thread and a run").toBe(43);

  const first = historyDownTo(days, placeUnder(days, undefined, PAGE_SIZE));
  expect(entriesIn(first.days)).toBe(PAGE_SIZE);
  expect(
    flat(first.days).some((entry) => entry.kind === "unread"),
    "the line that says what is new is not drawn among the first entries"
  ).toBe(true);
  expect(flat(first.days)[0]?.kind, "the thread is not the newest entry").toBe("thread");
  expect(first.left).toBe(23);

  const second = historyDownTo(
    days,
    placeUnder(days, placeUnder(days, undefined, PAGE_SIZE), PAGE_SIZE)
  );
  expect(entriesIn(second.days)).toBe(2 * PAGE_SIZE);
  expect(second.left).toBe(3);

  const end = placeUnder(days, placeUnder(days, undefined, 2 * PAGE_SIZE), PAGE_SIZE);
  const whole = historyDownTo(days, end);
  expect(entriesIn(whole.days)).toBe(43);
  expect(whole.left).toBe(0);
  expect(flat(whole.days).at(-1)?.kind, "the run of three uploads is not the last entry").toBe(
    "uploads"
  );
  expect(placeUnder(days, end, PAGE_SIZE), "no entry is left under the last one").toEqual(end);
});

test("an entry that arrives above the entries drawn is drawn, and every entry drawn stays", () => {
  seq = 0;
  const events = claims(30);
  const end = placeUnder(daysOf(events), undefined, PAGE_SIZE);
  const arrived = event("issue.claimed", "2026-11-15T12:00:00Z", {});

  const drawn = historyDownTo(daysOf([...events, arrived]), end);
  expect(entriesIn(drawn.days)).toBe(PAGE_SIZE + 1);
  expect(flat(drawn.days)[0]?.id).toBe(`event:${arrived.id}`);
  expect(drawn.left).toBe(10);
});

test("the line that says what is new is drawn only with the entry under it", () => {
  seq = 0;
  const events = claims(25);
  const days = daysOf(events, 5);
  const first = historyDownTo(days, placeUnder(days, undefined, PAGE_SIZE));
  expect(flat(first.days).map((entry) => entry.kind)).not.toContain("unread");
  const next = historyDownTo(days, placeUnder(days, undefined, PAGE_SIZE + 1));
  expect(flat(next.days).at(-2)?.kind).toBe("unread");
});

test("a turn's place is its thread's, and the history drawn down to it draws its thread", () => {
  seq = 0;
  const root = message("daemon", "2026-11-15T09:00:00Z", DAEMON);
  const reply = message("reply", "2026-11-15T12:00:00Z", PERSON, { in_reply_to: "daemon" });
  const days = daysOf(claims(30), 0, [], [{ message: root, replies: [reply] }]);
  const first = historyDownTo(days, placeUnder(days, undefined, PAGE_SIZE));
  expect(threadsIn(flat(first.days)), "the thread is among the first entries").toEqual([]);

  const toTurn = historyDownTo(days, turnPlace(days, "reply"));
  expect(threadsIn(flat(toTurn.days))).toEqual([{ replies: ["reply"], root: "daemon" }]);
  expect(toTurn.left).toBe(0);
  expect(turnPlace(days, "no-such-turn")).toBeUndefined();
});

test("a turn carries when its author edited it, and its deletion", () => {
  seq = 0;
  const root = message("daemon", "2026-11-15T09:00:00Z", DAEMON, {
    edited_at: "2026-11-15T09:30:00Z",
  });
  const reply = message("reply", "2026-11-15T09:10:00Z", PERSON, {
    body: "",
    deleted_at: "2026-11-15T09:20:00Z",
    deleted_by: PERSON,
    in_reply_to: "daemon",
  });
  const [thread] = flat(daysOf([], 0, [], [{ message: root, replies: [reply] }]));
  if (thread?.kind !== "thread") throw new Error("the daemon's thread is no entry");
  expect(thread.root).toMatchObject({ deleted: null, editedAt: "2026-11-15T09:30:00Z" });
  expect(thread.replies[0]).toMatchObject({
    deleted: { at: "2026-11-15T09:20:00Z", by: PERSON },
    editedAt: null,
  });
});

test("a delivery and a resolution are lines of the history, whoever began the thread", () => {
  seq = 0;
  const among = comment("among", "2026-11-15T09:00:00Z", AGENT);
  const mine = comment("mine", "2026-11-15T09:00:00Z", PERSON);
  const events = [
    event("comment.created", "2026-11-15T09:00:00Z", { id: "among" }),
    event("comment.delivery", "2026-11-15T09:01:00Z", { comment_id: "among" }),
    event("comment.resolved", "2026-11-15T09:02:00Z", { id: "among" }),
    event("comment.delivery", "2026-11-15T09:03:00Z", { comment_id: "mine" }),
    event("comment.resolved", "2026-11-15T09:04:00Z", { id: "mine" }),
  ];
  const lines = flat(
    buildHistory({
      artifacts: [],
      asks: [],
      blocks: new Map(),
      comments: [among, mine],
      events,
      ...NO_RUNS_READ,
      lastReadSeq: 0,
      today: "2026-11-15",
    })
  ).flatMap((entry) => (entry.kind === "event" ? [entry.event.type] : []));
  expect(lines).toEqual([
    "comment.resolved",
    "comment.delivery",
    "comment.resolved",
    "comment.delivery",
  ]);
});

test("a delivery of an agents' thread names its agent, never its address", () => {
  seq = 0;
  const among = comment("among", "2026-11-15T09:00:00Z", AGENT);
  const delivery = (at: string, target: string, sessionId: string | null) =>
    event("comment.delivery", at, {
      attempt: 1,
      comment_id: "among",
      delivery: "btw",
      duplicate: false,
      reply_id: null,
      session_id: sessionId,
      state: "sent",
      target,
    });
  const events = [
    event("comment.created", "2026-11-15T09:00:00Z", { id: "among" }),
    delivery("2026-11-15T09:01:00Z", "session:reviewer", null),
    delivery("2026-11-15T09:02:00Z", "role:legion-p-core-1-tester", "tester-7"),
  ];
  const lines = flat(
    buildHistory({
      artifacts: [],
      asks: [],
      blocks: new Map(),
      comments: [among],
      events,
      ...NO_RUNS_READ,
      lastReadSeq: 0,
      today: "2026-11-15",
    })
  ).flatMap((entry) => (entry.kind === "event" ? [entry.description] : []));
  expect(lines).toEqual([
    ["sent a comment mention to ", { sessionId: "tester-7", storedTitle: undefined }],
    ["sent a comment mention to ", { sessionId: "reviewer", storedTitle: undefined }],
  ]);
});

test("a delivery kept for a role names the role by its address, never an agent", () => {
  seq = 0;
  const role = "role:legion-p-core-1-tester";
  const among = comment("among", "2026-11-15T09:00:00Z", AGENT);
  const daemon = message("daemon", "2026-11-15T09:00:00Z", DAEMON, { target: role });
  const mention = (at: string, target: string, sessionId: string | null, state: string) =>
    event("comment.delivery", at, {
      attempt: 1,
      comment_id: "among",
      delivery: "btw",
      duplicate: false,
      ...(state === "failed" ? { error: "no live session" } : {}),
      reply_id: null,
      session_id: sessionId,
      state,
      target,
    });
  const events = [
    event("comment.created", "2026-11-15T09:00:00Z", { id: "among" }),
    mention("2026-11-15T09:01:00Z", role, null, "queued"),
    event("message.delivery", "2026-11-15T09:02:00Z", {
      attempt: 1,
      delivery: "steer",
      message_id: "daemon",
      session_id: "",
      state: "queued",
      target: role,
      title: "",
    }),
    mention("2026-11-15T09:03:00Z", "session:reviewer", "reviewer", "queued"),
    mention("2026-11-15T09:04:00Z", role, null, "failed"),
  ];
  const lines = flat(daysOf(events, 0, [among], [{ message: daemon, replies: [] }])).flatMap(
    (entry) => (entry.kind === "event" ? [entry.description] : [])
  );
  expect(lines).toEqual([
    ["could not deliver a comment mention to ", role],
    [
      "queued a comment mention for ",
      { sessionId: "reviewer", storedTitle: undefined },
      `, which ${queuedWait}`,
    ],
    ["kept a message for ", role, `; ${keptForRoleWait}`],
    ["kept a comment mention for ", role, `; ${keptForRoleWait}`],
  ]);
  for (const kept of lines.slice(2)) {
    expect(kept, "a kept attempt's line does not name its role").toContain(role);
    expect(kept, "a kept attempt's line names an agent nothing names").not.toContain(
      CONTROL_LABELS.unnamed_recipient
    );
  }
});

test("an approval request's line keeps its question as one part the renderer draws, and no markup or address as words", () => {
  seq = 0;
  const question =
    "Approve **spec.md** (version 10)? It reaches `main` in parts, as dispatch://CORE-2/spec#b-r1 asks.";
  const events = [
    event("ask.opened", "2026-11-15T09:00:00Z", { id: "a1", kind: "approval", question }),
    event("ask.answered", "2026-11-15T09:01:00Z", { id: "a1", kind: "approval", question }, PERSON),
  ];
  const lines = flat(
    buildHistory({
      artifacts: [],
      asks: [{ id: "a1", kind: "approval" }],
      blocks: new Map(),
      comments: [],
      events,
      ...NO_RUNS_READ,
      lastReadSeq: 0,
      today: "2026-11-15",
    })
  ).flatMap((entry) => (entry.kind === "event" ? [entry.description] : []));
  expect(lines, "the request's two lines are not drawn").toHaveLength(2);
  for (const line of lines) {
    expect(
      line.filter((part) => typeof part === "object" && "prose" in part),
      "the approval request's line does not keep its question as one part the renderer draws"
    ).toEqual([expect.objectContaining({ prose: question })]);
    const words = line.filter((part): part is string => typeof part === "string").join("");
    for (const typed of ["`", "**", "dispatch://"]) {
      expect(words, `the approval request's line draws "${typed}" as typed`).not.toContain(typed);
    }
  }
});

const QUESTION_BLOCK = "01f349b4-2a84-4ebb-81be-91fa2f4e2300";
const CHECK_BLOCK = "6c0e1a52-93d4-4b7f-a0c8-2f5d8e9b1c47";
const GONE_BLOCK = "9a7b3c2d-1e4f-4a5b-8c6d-7e8f9a0b1c2d";

const BLOCKS = historyBlocks(
  KEY,
  [
    {
      block_id: QUESTION_BLOCK,
      id: "q1",
      question: "Which **layout** reads best on a phone? The rail or the drawer.",
      question_tree: undefined,
    },
  ],
  [
    {
      artifact_id: "verification-artifact",
      block_id: CHECK_BLOCK,
      ref: `dispatch://${KEY}/artifact/verification-md#b-${CHECK_BLOCK}`,
      text: "The units pass on a clean checkout.",
      text_tree: undefined,
    },
    {
      artifact_id: "verification-artifact",
      block_id: "c-units",
      ref: `dispatch://${KEY}/artifact/verification-md#b-c-units`,
      text: "The units pass.",
      text_tree: undefined,
    },
  ]
);

function blockLines(
  blocks: HistoryInput["blocks"],
  events: readonly DispatchEvent[]
): { block: HistoryBlock | undefined; text: string }[] {
  return flat(
    buildHistory({
      artifacts: [],
      asks: [{ id: "q1", kind: "question" }],
      blocks,
      comments: [],
      events,
      ...NO_RUNS_READ,
      lastReadSeq: 0,
      today: "2026-11-15",
    })
  ).flatMap((entry) => {
    if (entry.kind !== "event") return [];
    if (entry.block !== undefined) {
      expect(
        entry.description[entry.block.part],
        "the block's part of the line is not its node's kind's word"
      ).toBe(NODE_TYPE_NAMES[entry.block.block.node.type]);
    }
    return [
      {
        block: entry.block?.block,
        text: entry.description.filter((part): part is string => typeof part === "string").join(""),
      },
    ];
  });
}

test("a repaired block's line holds its node's kind word in place of its id and names the block's node and link", () => {
  seq = 0;
  const [line, ...rest] = blockLines(BLOCKS, [
    event("block.repaired", "2026-11-15T09:00:00Z", {
      block_id: QUESTION_BLOCK,
      disturbed_by: PERSON,
      version: 3,
    }),
  ]);
  expect(rest).toEqual([]);
  expect(line?.text, "the repaired block's line draws its id").not.toContain(QUESTION_BLOCK);
  expect(line?.text).toBe(`repaired server-owned state on block “${NODE_TYPE_NAMES.ask}”`);
  expect(line?.block).toEqual({
    node: {
      id: "q1",
      source: { document: undefined, id: "q1", issue: KEY, kind: "ask" },
      text: "Which **layout** reads best on a phone? The rail or the drawer.",
      tree: undefined,
      type: "ask",
    },
    path: buildIssuePath({ id: "q1", key: KEY, kind: "ask" }),
  });
});

test("a malformed question's block line holds its node's kind word in place of its id and names the block's link", () => {
  seq = 0;
  const [line, ...rest] = blockLines(BLOCKS, [
    event("block.invalid", "2026-11-15T09:00:00Z", {
      block_id: QUESTION_BLOCK,
      disturbed_by: PERSON,
      reason: "it names no options",
      version: 3,
    }),
  ]);
  expect(rest).toEqual([]);
  expect(line?.text, "the malformed block's line draws its id").not.toContain(QUESTION_BLOCK);
  expect(line?.text).toBe(
    `marked decision “${NODE_TYPE_NAMES.ask}” malformed: it names no options`
  );
  expect(line?.block?.path).toBe(buildIssuePath({ id: "q1", key: KEY, kind: "ask" }));
});

test("a refused check's line holds its node's kind word with its node and link where its id is a UUID, and keeps its id where that is a slug", () => {
  seq = 0;
  const refused = (at: string, blockId: string) =>
    event("block.invalid", at, {
      block_id: blockId,
      block_type: "check",
      disturbed_by: PERSON,
      reason: "its ci_check names no job",
      version: 2,
    });
  const lines = blockLines(BLOCKS, [
    refused("2026-11-15T09:00:00Z", CHECK_BLOCK),
    refused("2026-11-15T09:01:00Z", "c-units"),
  ]);
  expect(lines[1]?.text, "the refused check's line draws its id").not.toContain(CHECK_BLOCK);
  expect(lines.map((line) => line.text)).toEqual([
    "refused check c-units: its ci_check names no job",
    `refused check “${NODE_TYPE_NAMES.check}”: its ci_check names no job`,
  ]);
  expect(lines.map((line) => line.block)).toEqual([
    undefined,
    {
      node: {
        id: CHECK_BLOCK,
        source: {
          document: "verification-artifact",
          id: "verification-artifact",
          issue: KEY,
          kind: "artifact",
        },
        text: "The units pass on a clean checkout.",
        tree: undefined,
        type: "check",
      },
      path: checkPath(),
    },
  ]);
});

function checkPath(): string {
  const route = parseNodeReference(`dispatch://${KEY}/artifact/verification-md#b-${CHECK_BLOCK}`);
  const href = route === undefined ? undefined : referenceHref(route);
  if (href === undefined) throw new Error("the check's ref reads as no page address");
  return href;
}

test("a block whose id is a UUID that no node carries reads as a block that is gone", () => {
  seq = 0;
  const lines = blockLines(BLOCKS, [
    event("block.repaired", "2026-11-15T09:00:00Z", {
      block_id: GONE_BLOCK,
      disturbed_by: PERSON,
      version: 3,
    }),
    event("block.invalid", "2026-11-15T09:01:00Z", {
      block_id: GONE_BLOCK,
      disturbed_by: PERSON,
      reason: "it names no options",
      version: 3,
    }),
  ]);
  expect(lines).toEqual([
    {
      block: undefined,
      text: `marked ${CONTROL_LABELS.history_gone_block} malformed: it names no options`,
    },
    {
      block: undefined,
      text: `repaired server-owned state on ${CONTROL_LABELS.history_gone_block}`,
    },
  ]);
  expect(CONTROL_LABELS.history_gone_block).toBe("a block that is gone");
});

test("while the blocks are not known, a repaired block's line names a block, never its id or one that is gone", () => {
  seq = 0;
  const lines = blockLines(undefined, [
    event("block.repaired", "2026-11-15T09:00:00Z", {
      block_id: QUESTION_BLOCK,
      disturbed_by: PERSON,
      version: 3,
    }),
  ]);
  expect(lines).toEqual([{ block: undefined, text: "repaired server-owned state on a block" }]);
  expect(lines[0]?.text, "the repaired block's line draws its id").not.toContain(QUESTION_BLOCK);
  expect(lines[0]?.text, "the repaired block's line says it is gone").not.toContain(
    CONTROL_LABELS.history_gone_block
  );
});

test("two threads at one instant are two places when created events are left out of the log", () => {
  seq = 0;
  const instant = "2026-11-15T10:00:00Z";
  const first = comment("c-1", instant, AGENT);
  const second = comment("c-2", instant, AGENT);
  const days = daysOf([], 0, [first, second]);
  const places = days.flatMap((day) => day.entries).map((entry) => entry.id);
  expect(places, "two threads at one instant are not ordered by id").toEqual([
    "thread:c-2",
    "thread:c-1",
  ]);

  const firstPlace = placeUnder(days, undefined, 1);
  const drawn = historyDownTo(days, firstPlace);
  expect(
    drawn.days.flatMap((day) => day.entries).map((entry) => entry.id),
    "the first thread drawn is not the first by id"
  ).toEqual(["thread:c-2"]);
  expect(drawn.left, "one thread is left under the first").toBe(1);

  const secondPlace = placeUnder(days, firstPlace, 1);
  const both = historyDownTo(days, secondPlace);
  expect(
    both.days.flatMap((day) => day.entries).map((entry) => entry.id),
    "the second thread drawn is not the second by id"
  ).toEqual(["thread:c-2", "thread:c-1"]);
  expect(both.left, "no thread is left under both").toBe(0);
});

test("a thread is new where it began at or after the first unread event", () => {
  seq = 0;
  const before = comment("before", "2026-11-15T09:00:00Z", AGENT);
  const after = comment("after", "2026-11-15T11:00:00Z", REVIEWER);
  const events = [
    event("issue.claimed", "2026-11-15T08:00:00Z", {}),
    event("issue.claimed", "2026-11-15T12:00:00Z", {}),
  ];
  const draw = (unreadFrom: string | undefined) =>
    flat(
      buildHistory({
        artifacts: [],
        asks: [],
        blocks: new Map(),
        comments: [before, after],
        events,
        ...NO_RUNS_READ,
        lastReadSeq: 1,
        today: "2026-11-15",
        ...(unreadFrom === undefined ? {} : { unreadFrom }),
      })
    ).map((entry) => entry.id);

  expect(
    draw("2026-11-15T10:30:00Z"),
    "the thread after the read mark is not new, or the line that says what is new is not between the threads"
  ).toEqual(["event:2", "thread:after", "unread", "thread:before", "event:1"]);
  expect(
    draw(undefined),
    "threads were told apart as read and unread while the first unread event is not known"
  ).toEqual(["event:2", "thread:after", "thread:before", "event:1"]);
});

const ISSUE_MADE = "2026-11-10T08:00:00Z";

function handoffOf(id: string, at: string, over: Partial<HandoffSummary> = {}): HandoffSummary {
  return {
    author: AGENT,
    created_at: at,
    id,
    issue_key: KEY,
    phase: "implement",
    version: 1,
    ...over,
  };
}

function stepsOf(...tasks: (readonly StepRecord[])[]): IssueSteps {
  return {
    issue: KEY,
    tasks: tasks.map((records) => ({
      document: null,
      needs: null,
      steps: [...records],
      task: records[0]?.task ?? "default",
    })),
  };
}

function runOf(
  id: string,
  started: string | null,
  over: Partial<StepRecord> = {},
  task = "default"
): StepRecord {
  return stepRecord({ ended_at: null, id, issue: KEY, started_at: started, task, ...over });
}

function timelineDays(input: {
  addressed?: HistoryInput["addressed"];
  events?: readonly DispatchEvent[];
  handoffs?: readonly HandoffSummary[];
  loadedFrom?: string;
  runs?: IssueSteps;
}): HistoryDay[] {
  return buildHistory({
    ...(input.addressed === undefined ? {} : { addressed: input.addressed }),
    artifacts: [],
    asks: [],
    blocks: new Map(),
    comments: [],
    events: input.events ?? [],
    handoffs: input.handoffs,
    issueCreatedAt: ISSUE_MADE,
    lastReadSeq: 0,
    ...(input.loadedFrom === undefined ? {} : { loadedFrom: input.loadedFrom }),
    runs: input.runs,
    today: "2026-11-15",
  });
}

function timeline(input: Parameters<typeof timelineDays>[0]): string[] {
  return flat(timelineDays(input)).flatMap((entry) => {
    if (entry.kind === "unread") return [];
    if (entry.kind === "run") {
      return [entry.handoff === undefined ? entry.id : `${entry.id}+${entry.handoff.id}`];
    }
    return [entry.id];
  });
}

function runPlaces(input: Parameters<typeof timelineDays>[0]): Record<string, string> {
  return Object.fromEntries(
    flat(timelineDays(input)).flatMap((entry) =>
      entry.kind === "run" ? [[entry.id, entry.at]] : []
    )
  );
}

describe("the timeline holds each run and the handoff it reports", () => {
  test("M1: a run stands at its start", () => {
    seq = 0;
    const events = [
      event("issue.claimed", "2026-11-15T09:30:00Z", {}),
      event("issue.closed", "2026-11-15T11:00:00Z", {}),
    ];
    const runs = stepsOf([
      runOf("long", "2026-11-15T09:00:00Z", { ended_at: "2026-11-15T12:00:00Z" }),
      runOf("short", "2026-11-15T10:00:00Z", { ended_at: "2026-11-15T10:30:00Z" }),
    ]);
    expect(timeline({ events, handoffs: [], runs })).toEqual([
      `event:${events[1]?.id}`,
      "run:short",
      `event:${events[0]?.id}`,
      "run:long",
    ]);
    expect(runPlaces({ events, handoffs: [], runs })).toEqual({
      "run:long": "2026-11-15T09:00:00Z",
      "run:short": "2026-11-15T10:00:00Z",
    });
  });

  test("M2: a run with no start stands at its end, then at its handoff, then at the next run of its task, then at the issue's start", () => {
    seq = 0;
    const runs = stepsOf(
      [
        runOf("before-next", null),
        runOf("next", "2026-11-15T10:00:00Z"),
        runOf("ended-only", null, { ended_at: "2026-11-15T11:00:00Z" }),
        runOf("reported", null, { report: "reported-handoff" }),
        runOf("reports-unknown", null, { report: "no-such-handoff" }),
        runOf("last-of-task", "2026-11-15T13:00:00Z"),
      ],
      [runOf("docs-before", null, {}, "docs"), runOf("docs-last", null, {}, "docs")]
    );
    const handoffs = [handoffOf("reported-handoff", "2026-11-15T12:00:00Z")];
    expect(runPlaces({ handoffs, runs })).toEqual({
      "run:before-next": "2026-11-15T10:00:00Z",
      "run:docs-before": ISSUE_MADE,
      "run:docs-last": ISSUE_MADE,
      "run:ended-only": "2026-11-15T11:00:00Z",
      "run:last-of-task": "2026-11-15T13:00:00Z",
      "run:next": "2026-11-15T10:00:00Z",
      "run:reported": "2026-11-15T12:00:00Z",
      "run:reports-unknown": "2026-11-15T13:00:00Z",
    });
  });

  test("each run takes its own record's time and report, in whatever order the steps model gives its rows", () => {
    seq = 0;
    const runs = stepsOf(
      [
        runOf("plan", null, { report: "plan-handoff" }),
        runOf("wait", null),
        runOf("build", "2026-11-15T10:00:00Z"),
      ],
      [runOf("docs", "2026-11-15T11:00:00Z", { report: "docs-handoff" }, "docs")]
    );
    const handoffs = [
      handoffOf("plan-handoff", "2026-11-15T09:00:00Z"),
      handoffOf("docs-handoff", "2026-11-15T11:30:00Z"),
    ];
    const read = stepTasks;
    const reordered = spyOn(stepsModel, "stepTasks").mockImplementation((steps) =>
      read(steps)
        .reverse()
        .map((task) => ({ ...task, rows: [...task.rows].reverse() }))
    );
    try {
      const drawn = flat(timelineDays({ handoffs, runs })).flatMap((entry) =>
        entry.kind === "run"
          ? [
              {
                at: entry.at,
                handoff: entry.handoff?.id,
                id: entry.id,
                row: entry.row.id,
                task: entry.task,
              },
            ]
          : []
      );
      expect(reordered, "the steps model's rows were not read in another order").toHaveBeenCalled();
      expect(drawn).toEqual([
        {
          at: "2026-11-15T11:00:00Z",
          handoff: "docs-handoff",
          id: "run:docs",
          row: "docs",
          task: "docs",
        },
        {
          at: "2026-11-15T10:00:00Z",
          handoff: undefined,
          id: "run:wait",
          row: "wait",
          task: "default",
        },
        {
          at: "2026-11-15T10:00:00Z",
          handoff: undefined,
          id: "run:build",
          row: "build",
          task: "default",
        },
        {
          at: "2026-11-15T09:00:00Z",
          handoff: "plan-handoff",
          id: "run:plan",
          row: "plan",
          task: "default",
        },
      ]);
    } finally {
      reordered.mockRestore();
    }
  });

  test("M3: the handoff a run reports is in that run's entry and in no other", () => {
    seq = 0;
    const record = stepRecord(capturedRun as Partial<StepRecord> & Pick<StepRecord, "id">);
    const reported = handoffOf(record.report ?? "", "2026-11-21T23:12:47.459605Z", {
      issue_key: record.issue,
      version: 15,
    });
    const other = handoffOf("not-reported", "2026-11-22T08:00:00Z", { phase: "review" });
    const events = [
      event("handoff.recorded", reported.created_at, {
        handoff_id: reported.id,
        phase: reported.phase,
        version: reported.version,
      }),
    ];
    const entries = flat(
      timelineDays({ events, handoffs: [reported, other], runs: stepsOf([record]) })
    );
    const holding = entries.filter(
      (entry) =>
        (entry.kind === "run" && entry.handoff?.id === reported.id) ||
        (entry.kind === "handoff" && entry.handoff.id === reported.id)
    );
    expect(holding.map((entry) => entry.id)).toEqual([`run:${record.id}`]);
    const run = holding[0];
    if (run?.kind !== "run") throw new Error("the captured run has no entry of its own");
    expect(run.handoff).toEqual(reported);
    expect(run.at).toBe(record.started_at ?? "");
    expect(run.task).toBe(record.task);
    expect(run.row).toEqual(stepTasks(stepsOf([record]))[0]?.rows[0] ?? {});
    expect(timeline({ events, handoffs: [reported, other], runs: stepsOf([record]) })).toEqual([
      "handoff:not-reported",
      `run:${record.id}+${reported.id}`,
    ]);
  });

  test("M4: two runs that report one handoff: the newer holds it", () => {
    seq = 0;
    const runs = stepsOf(
      [runOf("newer", "2026-11-15T10:00:00Z", { report: "shared" }, "docs")],
      [runOf("older", "2026-11-15T09:00:00Z", { report: "shared" })]
    );
    expect(timeline({ handoffs: [handoffOf("shared", "2026-11-15T09:30:00Z")], runs })).toEqual([
      "run:newer+shared",
      "run:older",
    ]);
  });

  test("M5: a handoff no run reports has an entry of its own", () => {
    seq = 0;
    const events = [
      event("issue.claimed", "2026-11-15T09:00:00Z", {}),
      event("issue.closed", "2026-11-15T11:00:00Z", {}),
    ];
    const runs = stepsOf([runOf("silent", "2026-11-15T08:00:00Z")]);
    const entries = flat(
      timelineDays({ events, handoffs: [handoffOf("alone", "2026-11-15T10:00:00Z")], runs })
    );
    expect(
      timeline({ events, handoffs: [handoffOf("alone", "2026-11-15T10:00:00Z")], runs })
    ).toEqual([`event:${events[1]?.id}`, "handoff:alone", `event:${events[0]?.id}`, "run:silent"]);
    const alone = entries.find((entry) => entry.kind === "handoff");
    expect(alone?.kind === "handoff" ? alone.at : undefined).toBe("2026-11-15T10:00:00Z");
    expect(alone?.kind === "handoff" ? alone.handoff.author : undefined).toEqual(AGENT);
  });

  test("M6: a recorded handoff's event makes no entry, and gives its pin", () => {
    seq = 0;
    const recorded = (id: string, at: string) =>
      event("handoff.recorded", at, { handoff_id: id, phase: "implement", version: 1 });
    const events = [
      recorded("in-run", "2026-11-15T09:30:00Z"),
      recorded("alone", "2026-11-15T10:00:00Z"),
    ];
    const handoffs = [
      handoffOf("in-run", "2026-11-15T09:30:00Z"),
      handoffOf("alone", "2026-11-15T10:00:00Z"),
      handoffOf("unlogged", "2026-11-15T10:30:00Z"),
    ];
    const runs = stepsOf([runOf("reporter", "2026-11-15T09:00:00Z", { report: "in-run" })]);
    const entries = flat(timelineDays({ events, handoffs, runs })).filter(
      (entry) => entry.kind !== "unread"
    );
    expect(entries.filter((entry) => entry.kind === "event")).toEqual([]);
    expect(
      entries.map((entry) =>
        entry.kind === "run" || entry.kind === "handoff"
          ? { id: entry.id, recorded: entry.recorded, seq: entry.seq }
          : { id: entry.id }
      )
    ).toEqual([
      { id: "handoff:unlogged", recorded: undefined, seq: 0 },
      { id: "handoff:alone", recorded: events[1]?.id, seq: events[1]?.seq },
      { id: "run:reporter", recorded: events[0]?.id, seq: 0 },
    ]);
  });

  test("M7: a run older than the log read waits for its page", () => {
    seq = 0;
    const runs = stepsOf([
      runOf("old", "2026-11-12T09:00:00Z"),
      runOf("recent", "2026-11-15T09:00:00Z"),
    ]);
    const handoffs = [
      handoffOf("old-handoff", "2026-11-12T10:00:00Z"),
      handoffOf("recent-handoff", "2026-11-15T10:00:00Z"),
    ];
    expect(timeline({ handoffs, loadedFrom: "2026-11-14T00:00:00Z", runs })).toEqual([
      "handoff:recent-handoff",
      "run:recent",
    ]);
    expect(timeline({ handoffs, runs })).toEqual([
      "handoff:recent-handoff",
      "run:recent",
      "handoff:old-handoff",
      "run:old",
    ]);
  });

  test("M8: the entry an address names is not held back", () => {
    seq = 0;
    const runs = stepsOf([
      runOf("oldest", "2026-11-11T09:00:00Z"),
      runOf("old", "2026-11-12T09:00:00Z", { report: "in-run" }),
    ]);
    const handoffs = [
      handoffOf("in-run", "2026-11-12T09:30:00Z"),
      handoffOf("alone", "2026-11-12T10:00:00Z"),
    ];
    const loadedFrom = "2026-11-14T00:00:00Z";
    expect(timeline({ handoffs, loadedFrom, runs })).toEqual([]);
    expect(
      timeline({ addressed: { id: "alone", kind: "handoff" }, handoffs, loadedFrom, runs })
    ).toEqual(["handoff:alone"]);
    expect(
      timeline({ addressed: { id: "in-run", kind: "handoff" }, handoffs, loadedFrom, runs })
    ).toEqual(["run:old+in-run"]);
    expect(timeline({ addressed: { kind: "steps" }, handoffs, loadedFrom, runs })).toEqual([
      "run:old+in-run",
    ]);
  });

  test("the place an address names is the entry that holds its handoff, or the newest run", () => {
    seq = 0;
    const runs = stepsOf([
      runOf("older", "2026-11-14T09:00:00Z", { report: "in-run" }),
      runOf("newest", "2026-11-15T09:00:00Z"),
    ]);
    const handoffs = [
      handoffOf("in-run", "2026-11-14T09:30:00Z"),
      handoffOf("alone", "2026-11-14T10:00:00Z"),
    ];
    const days = timelineDays({ handoffs, runs });
    const at = (addressed: NonNullable<HistoryInput["addressed"]>) =>
      addressedPlace(days, addressed)?.id;
    expect(at({ id: "in-run", kind: "handoff" })).toBe("run:older");
    expect(at({ id: "alone", kind: "handoff" })).toBe("handoff:alone");
    expect(at({ id: "missing", kind: "handoff" })).toBeUndefined();
    expect(at({ kind: "steps" })).toBe("run:newest");
    expect(addressedPlace(timelineDays({ handoffs }), { kind: "steps" })).toBeUndefined();
  });

  test("M9: runs at one instant stand in one order, by their ids, in whatever order the server lists them", () => {
    seq = 0;
    const at = "2026-11-15T09:00:00Z";
    const drawn = ["run:third", "run:second", "run:first"];
    expect(
      timeline({
        handoffs: [],
        runs: stepsOf([runOf("first", at), runOf("second", at)], [runOf("third", at, {}, "docs")]),
      })
    ).toEqual(drawn);
    expect(
      timeline({
        handoffs: [],
        runs: stepsOf([runOf("third", at, {}, "docs")], [runOf("second", at), runOf("first", at)]),
      })
    ).toEqual(drawn);
  });

  test("M10: with no runs read, every handoff has its own entry", () => {
    seq = 0;
    const handoffs = [
      handoffOf("reported", "2026-11-15T09:30:00Z"),
      handoffOf("alone", "2026-11-15T10:00:00Z"),
    ];
    expect(timeline({ handoffs })).toEqual(["handoff:alone", "handoff:reported"]);
    expect(
      timeline({
        handoffs,
        runs: stepsOf([runOf("reporter", "2026-11-15T09:00:00Z", { report: "reported" })]),
      })
    ).toEqual(["handoff:alone", "run:reporter+reported"]);
  });

  test("M11: a handoff of an earlier day stands in that day", () => {
    seq = 0;
    const days = timelineDays({
      handoffs: [handoffOf("earlier", november(13, 9)), handoffOf("today", november(15, 9))],
      runs: stepsOf([runOf("yesterday", november(14, 9))]),
    });
    expect(
      days.map((day) => ({
        date: day.date,
        entries: day.entries.map((entry) => entry.id),
      }))
    ).toEqual([
      { date: "2026-11-15", entries: ["handoff:today"] },
      { date: "2026-11-14", entries: ["run:yesterday"] },
      { date: "2026-11-13", entries: ["handoff:earlier"] },
    ]);
  });

  test("M12: a run is one entry of a page of 20", () => {
    seq = 0;
    const records = Array.from({ length: 25 }, (_, index) =>
      runOf(`run-${index}`, new Date(Date.UTC(2026, 10, 15, 9, index)).toISOString(), {
        report: `handoff-${index}`,
      })
    );
    const handoffs = records.map((record, index) =>
      handoffOf(`handoff-${index}`, record.started_at ?? "")
    );
    const days = timelineDays({ handoffs, runs: stepsOf(records) });
    expect(entriesIn(days)).toBe(25);
    const first = historyDownTo(days, placeUnder(days, undefined, PAGE_SIZE));
    expect(entriesIn(first.days)).toBe(PAGE_SIZE);
    expect(first.left).toBe(5);
    expect(
      flat(first.days).every((entry) => entry.kind === "run" && entry.handoff !== undefined)
    ).toBe(true);
  });
});
