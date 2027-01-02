import { describe, expect, test } from "bun:test";
import {
  AGENT_STREAM_INTERRUPT_ANSWER_MS,
  type Envelope,
  uncapturedTopicWarning,
} from "@legion/contracts";
import { agentInputSubject } from "@legion/contracts/envoy-native";
import { turn, turnsUntil } from "@legion/test-fixtures/fake-clock";
import { gapIdOf } from "../../test/native/hex-id";
import {
  ack,
  beat,
  currentReceipt,
  known,
  page,
  STORED,
  list as standing,
  withOptions,
} from "../../test/native/session-bench";
import { bearerCredential } from "../bearer";
import { executeDispatchTool } from "../dispatch-execute";
import { DispatchServiceError } from "../dispatch-http";
import { systemClock } from "../native/clock";
import type { CiWithoutText, HostWord, RoleNotice } from "../native/host";
import { readRoleCopy } from "../native/read-copy";
import type { SessionGap, TopicChange } from "../native/session-news";
import type { SessionMailNotice } from "../native/session-state";
import { taskSubagentAddress } from "../task-subagent-address";
import { MAY_BE_A_REPEAT } from "./identity";
import { createNativeRegistry, type NativeRegistryOptions } from "./native-registry";
import { COMMAND_LATE_REPLY, createStoreHold } from "./record-delivery";
import {
  type ConfirmedOutcome,
  type DurableEffect,
  type HostRecord,
  type HostRecordPayloads,
  projectRecords,
} from "./records";
import {
  type NativeSessionPayload,
  newsOf,
  type ReplacedSession,
  replacedChain,
} from "./records-native";
import { BINDING, EFFECT, found, HOUR, RECEIPT, ROW, T0 } from "./records-test-fixtures";
import { followChange, savedFollows } from "./saved-follows";
import type { SessionItem, SessionNews } from "./session-mail";
import type {
  Acceptance,
  HandledBefore,
  SessionMailHarness,
  SessionMailHostSetup,
  StopEnd,
  TakenBack,
} from "./session-mail-host";
import {
  AT,
  gap,
  list,
  loss,
  MINUTE,
  message,
  type NewRecord,
  NextWorld,
  news,
  POST,
  PROTO,
  type Process,
  ProtoWorld,
  personsMessage,
  ReplyRoute,
  roleCopy,
  SAVED_AT,
  SESSION,
  STOP_WORDS,
  World,
} from "./session-mail-host-test-fixtures";
import { notAtEnvoy } from "./session-mail-news";
import {
  COMMAND_NOT_RUN,
  ciEventWords,
  FOLLOWS_GONE,
  GIVEN_AGAIN,
  HANDLED_ELSEWHERE,
  LOST_OR_PUT_BACK,
  leavesOutWords,
  movedWords,
  movingWords,
  PUT_BACK,
  RECORD_LOST,
  refusedWords,
  roleWords,
  sessionWords,
  silentWords,
  statusWords,
  takenOnWords,
} from "./session-mail-words";

type MentionCopy = ReturnType<typeof message>;

const NOON = "2026-12-27T12:00:00Z";
const ONE = "2026-12-27T13:00:00Z";
const ROLE = { role: "deployer", project: "project-a" };
const OWN_TOPIC = `notifications.agent.${SESSION}`;
const OTHER_POST = "6b1f0c7e-2d3a-4c4b-9e5f-6a7b8c9d0e1f";
const LAST_POST = "7b1f0c7e-2d3a-4c4b-9e5f-6a7b8c9d0e1f";
const LATER_GAP = "f".repeat(32);
const IN_ANOTHER_LOG = { logId: "log-b", listSeq: 3n, write: "write-b" };

const follows = (...topics: readonly string[]) => ({
  kind: "follow-change" as const,
  payload: { operation: "replace", topics } as HostRecordPayloads["follow-change"],
});
const native = (payload: NativeSessionPayload) => ({ kind: "native-session" as const, payload });
const replaced = (fields: Partial<ReplacedSession> = {}) =>
  native({ replaces: [{ session: "old-a", path: "native", ...fields }] });

const handedOn = async (
  mail: Process["mail"],
  wanted: Parameters<Process["mail"]["change"]>[0]
): Promise<readonly TopicChange[]> => {
  let given: readonly TopicChange[] = [];
  await mail.change(wanted, (changes) => {
    given = changes;
  });
  return given;
};

const noWord = () => new Promise<never>(() => undefined);
const CLOSED = new DispatchServiceError("REPLY_FORBIDDEN", 403, "the thread is closed");
const AWAY = new DispatchServiceError("UNAVAILABLE", 503, "starting");
const NOT_SIGNED_IN = new DispatchServiceError("UNAUTHENTICATED", 401, "the token is not accepted");

const LATE_ONES = "Some that reached your mailbox late can be from up to 72 hours before that.";
const LAST_DAYS =
  "Messages of the last three days may be missing, if this session could not see a project for a time.";
const LATE_THERE = "Some that reached its mailbox late can be from up to 72 hours before that.";
const UNSEEN = `For a time, this session could not see everything that it may see. Messages from ${NOON} or earlier to ${ONE} may be missing, and any that this session had not read at ${NOON}.`;
const LOOK_UP = "Look up in Dispatch what you were waiting for.";
const REPLACED = "Messages to session old-a, which this one replaced,";

interface Row {
  readonly what: string;
  readonly seeds?: readonly NewRecord[];
  readonly gives?: SessionItem;
  readonly saves?: Partial<SessionNews>;
  readonly reads: readonly string[];
}

const DURABLE: readonly Row[] = [
  {
    what: "mail that ended unread",
    gives: gap(),
    reads: [`Messages to this session since ${NOON} may be missing. ${LATE_ONES} ${LOOK_UP}`],
  },
  {
    what: "topics that slept, with their names",
    seeds: [follows("deploys", "alerts"), replaced()],
    gives: gap({ followsSlept: true }),
    reads: [
      `Messages of these topics since ${NOON} may be missing: alerts, deploys. ${LATE_ONES} This session follows them again from now on. Messages to a session that this one replaced may no longer come here.`,
    ],
  },
  {
    what: "topics that slept, from the answer to a list",
    seeds: [follows("deploys", "alerts"), native({ wholeList: "asked" })],
    saves: { list: list("alerts", "deploys"), gap: loss({ followsSlept: true }) },
    reads: [
      `Messages of these topics since ${NOON} may be missing: alerts, deploys. ${LATE_ONES} This session follows them again from now on.`,
    ],
  },
  {
    what: "topics that slept, without the one that Envoy puts off",
    seeds: [follows("deploys", "alerts"), native({ wholeList: "asked" })],
    saves: {
      changes: [{ id: "put-off", topic: "deploys", kind: "follow" }],
      list: list("alerts"),
      gap: loss({ followsSlept: true }),
    },
    reads: [
      `Messages of these topics since ${NOON} may be missing: alerts. ${LATE_ONES} This session follows them again from now on.`,
    ],
  },
  {
    what: "a list that both sides lost",
    saves: { followsGone: true },
    reads: [
      "This session follows no topic any more. Its list was lost. Follow again what you need.",
    ],
  },
  {
    what: "a project that was taken away",
    saves: { notices: [{ kind: "project-lost", project: "SECRET", since: T0 }] },
    reads: [
      "This session can no longer see project SECRET. Messages of it that were waiting do not show.",
    ],
  },
  {
    what: "a project that came back",
    saves: { notices: [{ kind: "project-back", project: "SECRET", since: T0, until: T0 + HOUR }] },
    reads: [
      `This session can see project SECRET again. Messages of it from ${NOON} or earlier to ${ONE} may be missing, and any that this session had not read at ${NOON}.`,
    ],
  },
  {
    what: "a project that another program's list did not have",
    seeds: [follows("alerts")],
    saves: {
      list: list("alerts"),
      notices: [{ kind: "project-back", project: "ALPHA", since: T0, until: T0 + HOUR }],
    },
    reads: [
      `This session can see project ALPHA again. Messages of it from ${NOON} or earlier to ${ONE} may be missing, and any that this session had not read at ${NOON}.`,
    ],
  },
  {
    what: "in the first save, a project that a list did not have, and what has no name",
    saves: {
      list: list("alerts"),
      projectRecord: "opaque",
      notices: [
        { kind: "project-back", project: "ALPHA", since: T0, until: T0 + HOUR },
        { kind: "mail-may-be-missing", since: T0, until: T0 + HOUR },
      ],
    },
    reads: [
      `This session can see project ALPHA again. Messages of it from ${NOON} or earlier to ${ONE} may be missing, and any that this session had not read at ${NOON}.`,
      UNSEEN,
    ],
  },
  {
    what: "a project whose return has an earlier time than its loss",
    saves: { notices: [{ kind: "project-back", project: "SECRET", since: T0 + HOUR, until: T0 }] },
    reads: [
      `This session can see project SECRET again. Messages of it from ${NOON} to ${ONE} may be missing, and any that this session had not read at ${NOON}.`,
    ],
  },
  {
    what: "a lost record of projects",
    saves: { notices: [{ kind: "mail-may-be-missing" }] },
    reads: [LAST_DAYS],
  },
  {
    what: "a topic that was refused or taken off, also for a reason that is new",
    seeds: [follows("ci.raw", "a.b", "c.d")],
    saves: {
      refused: [
        { topic: "ci.raw", reason: "raw_ci", instead: "ci.results" },
        { topic: "a.b", reason: "a_later_reason" },
      ],
      takenOff: [{ topic: "c.d", reason: "changed_elsewhere" }],
    },
    reads: [
      "This session does not follow ci.raw: it is the raw lane of the CI. Follow ci.results instead.",
      "This session does not follow a.b: a_later_reason.",
      refusedWords({ topic: "c.d", reason: "changed_elsewhere" }),
    ],
  },
  {
    what: "what a followed topic leaves out",
    seeds: [follows("alerts")],
    saves: {
      list: {
        ...list("alerts"),
        leavesOut: [{ topic: "alerts", what: ["private_projects", "a_later_kind"] }],
      },
    },
    reads: [
      "alerts is followed. It does not bring messages of private projects that this session may not see, or a_later_kind.",
    ],
  },
  {
    what: "what a followed topic leaves out where its session sees no such project",
    seeds: [follows("alerts")],
    saves: {
      list: { ...list("alerts"), leavesOut: [{ topic: "alerts", what: ["no_project"] }] },
    },
    reads: [
      "alerts is followed. It does not bring messages outside this session's projects (another public project, teams, meetings, a Slack channel).",
    ],
  },
  {
    what: "a topic whose messages no stream stores",
    saves: {
      list: { ...list("a.b"), leavesOut: [{ topic: "a.b", what: ["not_stored"] }] },
    },
    reads: [uncapturedTopicWarning("a.b", SESSION)],
  },
  {
    what: "a topic that a move or another program added",
    seeds: [follows("alerts")],
    saves: {
      list: list("alerts", "deploys", "builds", "reviews"),
      takenOn: [
        { topic: "deploys", reason: "move" },
        { topic: "builds", reason: "move" },
        { topic: "reviews", reason: "changed_elsewhere" },
      ],
    },
    reads: [
      "This session follows these topics too, from Envoy's old path: deploys, builds.",
      takenOnWords("reviews"),
    ],
  },
  {
    what: "a topic of the old path whose list was saved before anything said where it came from",
    seeds: [
      follows("alerts", "deploys"),
      native({
        list: {
          topics: ["alerts", "deploys"],
          leavesOut: [],
          at: { ...SAVED_AT, untold: ["deploys"] },
        },
      }),
    ],
    saves: {
      list: list("alerts", "deploys"),
      takenOn: [{ topic: "deploys", reason: "move" }],
    },
    reads: ["This session follows these topics too, from Envoy's old path: deploys."],
  },
  {
    what: "in one answer, a topic that is gone, one that is new and one that is added back",
    seeds: [
      {
        kind: "follow-change",
        payload: {
          operation: "replace",
          topics: ["alerts", "c.d", "deploys"],
          native: {
            list: {
              topics: ["alerts", "c.d", "deploys"],
              leavesOut: [],
              at: SAVED_AT,
            },
            wholeList: "asked",
            changes: [{ id: "back-1", topic: "deploys", kind: "follow" }],
          },
        },
      },
    ],
    saves: {
      list: { ...list("alerts", "reviews"), at: IN_ANOTHER_LOG },
      takenOff: [{ topic: "c.d", reason: "changed_elsewhere" }],
      takenOn: [
        { topic: "reviews", reason: "changed_elsewhere" },
        { topic: "deploys", reason: "changed_elsewhere" },
      ],
    },
    reads: [
      "This session no longer follows c.d. Another program of this session changed its topics, or Envoy lost a change. Messages of this topic may be missing. Follow it again if you need it.",
      "This session follows reviews. Another program of this session changed its topics, or Envoy lost a change. Unfollow it if you do not need it.",
      "This session follows deploys again. Another program of this session changed its topics, or Envoy lost a change. Messages of this topic may be missing. Unfollow it if you do not need it.",
    ],
  },
  {
    what: "another session that had this one's place",
    gives: gap({ kind: "went_to", to: "new-b" }),
    reads: [
      `Session new-b took the place of this one at ${NOON}. Direct messages since then went there. Messages of this session's topics from that time were not kept.`,
    ],
  },
  {
    what: "a replaced session's mail that went to another one",
    seeds: [replaced()],
    saves: { replaced: [{ session: "old-a", answer: "held", by: "other-c" }] },
    reads: [`${REPLACED} go to session other-c now.`],
  },
  {
    what: "a replaced session whose mail nobody knows, from its last handled message on",
    seeds: [
      replaced({
        connectedAt: T0,
        lastHandledStoredAt: T0 + HOUR + 5 * MINUTE,
        listConfirmedAt: T0 + 2 * HOUR,
      }),
    ],
    saves: { replaced: [{ session: "old-a", answer: "unknown" }] },
    reads: [`${REPLACED} may be missing since ${ONE}. ${LATE_THERE}`],
  },
  {
    what: "a replaced session whose mail nobody knows, from its first connection on",
    seeds: [replaced({ connectedAt: T0, listConfirmedAt: T0 + HOUR })],
    saves: { replaced: [{ session: "old-a", answer: "unknown" }] },
    reads: [`${REPLACED} may be missing since ${NOON}. ${LATE_THERE}`],
  },
  {
    what: "a replaced session whose mail nobody knows, from a first connection that is unsure",
    seeds: [replaced({ connectedAt: T0, connectedAtUnsure: true, listConfirmedAt: T0 + HOUR })],
    saves: { replaced: [{ session: "old-a", answer: "unknown" }] },
    reads: [`${REPLACED} may be missing since ${NOON} or earlier.`],
  },
  {
    what: "a replaced session's lost mail, from a first connection that is unsure",
    seeds: [replaced({ connectedAt: T0, connectedAtUnsure: true, listConfirmedAt: T0 + HOUR })],
    gives: gap({ session: "old-a", since: T0 + HOUR, open_start: true }),
    reads: [`${REPLACED} may be missing since ${NOON} or earlier.`],
  },
  {
    what: "nothing about a replaced session that never connected",
    seeds: [replaced()],
    saves: { replaced: [{ session: "old-a", answer: "unknown" }] },
    reads: [],
  },
  {
    what: "a replaced session on the old path",
    seeds: [replaced()],
    saves: { replaced: [{ session: "old-a", answer: "went-back" }] },
    reads: [
      "Session old-a, which this one replaced, is on Envoy's old path. Its unread direct messages stayed with it. Open it within three days to get them.",
    ],
  },
  {
    what: "a replaced session's lost mail",
    gives: gap({ session: "old-a" }),
    reads: [`${REPLACED} may be missing since ${NOON}. ${LATE_THERE}`],
  },
  {
    what: "a replaced session's mail that another session took",
    gives: gap({ kind: "went_to", session: "old-a", to: "other-c" }),
    reads: [`${REPLACED} go to session other-c now.`],
  },
  {
    what: "the oldest sessions of a long chain",
    saves: { leftOut: { count: 7, since: T0 } },
    reads: [
      `This session follows on more than 1,000 others. Messages to the oldest 7 do not come here. The newest of those was replaced at ${NOON}.`,
    ],
  },
  {
    what: "a message in a newer format",
    gives: { kind: "unreadable", messageId: "m-9", reason: { kind: "newer_format", format: 4 } },
    reads: [
      "This program cannot read message m-9: it has format 4. Its sender was told. Update this program.",
    ],
  },
  {
    what: "a message that nobody can read",
    gives: { kind: "unreadable", messageId: "m-9", reason: { kind: "unreadable" } },
    reads: ["This program cannot read message m-9. Its sender was told."],
  },
  {
    what: "a word that this program does not know",
    gives: gap({ gap_id: LATER_GAP, kind: "a_later_kind", last_lost: 5n }),
    reads: [
      `Envoy says something that this program does not know: {"gap_id":"${LATER_GAP}","kind":"a_later_kind","session":"${SESSION}","mailbox_id":"mailbox-a","since":${T0},"last_lost":"5"}`,
    ],
  },
];

const endOf = (call: Promise<unknown>): Promise<string> =>
  call.then(
    () => "done",
    (error: Error) => error.name
  );

async function tell(world: World, process: Process, { gives, saves }: Row): Promise<boolean> {
  if (gives !== undefined) return (await process.handle(gives)) !== undefined;
  process.mail.host.save(news(saves ?? {})).catch(() => undefined);
  await world.settle();
  return true;
}

describe("what the agent reads on native", () => {
  test.each(DURABLE)("$what is told once, whichever write ends the process", async (row) => {
    const clean = new World(...(row.seeds ?? []));
    const process = await clean.start();
    const first = clean.writes + 1;
    await tell(clean, process, row);
    expect(clean.read).toEqual([...row.reads]);
    const last = clean.writes;
    expect(last).toBeGreaterThanOrEqual(first);
    const restarted = await clean.start();
    if (row.gives !== undefined) await tell(clean, restarted, row);
    expect(clean.read).toEqual([...row.reads]);

    for (let at = first; at <= last; at += 1) {
      for (const when of ["before", "after"] as const) {
        const world = new World(...(row.seeds ?? []));
        world.kill = { at, when };
        const killed = await world.start();
        const isAnswered = await tell(world, killed, row);
        expect(killed.isAlive).toBe(false);
        const next = await world.start();
        const isUnsaved = at === first && when === "before";
        if (row.gives === undefined ? isUnsaved : !isAnswered) await tell(world, next, row);
        expect({ at, when, read: world.read }).toEqual({ at, when, read: [...row.reads] });
      }
    }
  });

  const ciEvent = (named: Partial<CiWithoutText>, reason: string): CiWithoutText =>
    ({ repository: "acme/widgets", commit: "abc1234", ...named, reason }) as CiWithoutText;

  test.each([
    {
      event: ciEvent({ kind: "status", action: "failure", check: "unit" }, "ended"),
      says: "status failure unit in acme/widgets at commit abc1234: its text is no longer stored",
    },
    {
      event: ciEvent({ kind: "check_run", action: "completed", id: 4711 }, "too_large"),
      says: "check_run completed 4711 in acme/widgets at commit abc1234: its text is too large",
    },
    {
      event: ciEvent(
        { kind: "workflow_run", action: "completed", id: 4711, attempt: 2 },
        "unavailable"
      ),
      says: "workflow_run completed 4711, attempt 2 in acme/widgets at commit abc1234: its text cannot be read now",
    },
    {
      event: ciEvent({ kind: "merge_group", action: "checks_requested" }, "ended"),
      says: "merge_group checks_requested in acme/widgets at commit abc1234: its text is no longer stored",
    },
    {
      event: ciEvent({ kind: "check_suite", action: "completed", id: 12 }, "a_later_reason"),
      says: "check_suite completed 12 in acme/widgets at commit abc1234: a_later_reason",
    },
  ])("a CI event without its text says which event it is, and why: $says", ({ event, says }) => {
    expect(ciEventWords(event)).toBe(`CI event ${says}. Look it up on GitHub.`);
  });

  test("a CI event shows its text, or in place of its reference the line that says why it has none", async () => {
    const world = new World();
    const process = await world.start();
    const give = (id: string, item: Parameters<typeof message>[2]) => {
      const reference = {
        ...message(id, "the reference's summary").envelope,
        source: "envoy" as const,
        payload: "the reference's payload",
      };
      const mail = { body: JSON.stringify(reference) };
      return process.handle(message(id, "", { mail, envelope: reference, ...item }));
    };
    const { envelope } = message("m-text", "the event's text");
    expect(await give("m-text", { envelope })).toBe("handled");
    const events = (["ended", "too_large", "unavailable"] as const).map((reason) =>
      ciEvent({ kind: "check_run", action: "completed", id: 4711 }, reason)
    );
    for (const ciWithoutText of events)
      expect(await give(`m-${ciWithoutText.reason}`, { ciWithoutText })).toBe("handled");
    expect(world.read).toEqual(["the event's text", ...events.map(ciEventWords)]);
    for (const { rendered } of world.shown) expect(rendered.content).not.toContain("the reference");
  });

  test("a CI event without its text shows once, also where a later program gets it with its text, at whichever write the first one ends", async () => {
    const event = (envelope: Partial<Envelope>, item: Parameters<typeof message>[2] = {}) => {
      const { source_session: _, ...own } = message("ci").envelope;
      return message("ci", "", { envelope: { ...own, ...envelope }, ...item });
    };
    const reference = event(
      { source: "envoy" },
      { ciWithoutText: ciEvent({ kind: "check_run", action: "completed", id: 4711 }, "ended") }
    );
    const withText = event({ event_id: "the-event", source: "github" });
    const clean = new World();
    const process = await clean.start();
    const first = clean.writes + 1;
    await process.handle(reference);
    for (let at = first; at <= clean.writes; at += 1)
      for (const when of ["before", "after"] as const)
        for (const next of [withText, reference]) {
          const world = new World();
          world.kill = { at, when };
          await (await world.start()).handle(reference);
          await (await world.start()).handle(next);
          expect({ at, when, read: world.read }).toEqual({ at, when, read: [expect.anything()] });
        }
  });

  test("a role's gap names the role, and its content nowhere", async () => {
    const world = new World();
    const process = await world.start();
    const key = process.giveRoleGap(ROLE, T0);
    await world.settle();
    expect(process.answerTo(key)).toBe("handled");
    expect(world.read).toEqual([
      `Messages to role deployer from before ${NOON} may be missing. ${LOOK_UP}`,
    ]);
  });

  test("each return of a replaced session to the old path is a line, and an answer tells it too", async () => {
    const world = new World(replaced());
    const process = await world.start();
    const isBack = expect.stringContaining("is on Envoy's old path.");
    for (const gap_id of ["return-1", "return-2", "return-1"])
      await process.handle(gap({ gap_id, kind: "went_back", session: "old-a" }));
    expect(world.read).toEqual([isBack, isBack]);
    const answer = news({ replaced: [{ session: "old-a", answer: "went-back" }] });
    await process.mail.host.save(answer);
    await process.mail.host.save(answer);
    await world.settle();
    expect(world.read).toEqual([isBack, isBack, isBack]);
  });

  test("a corrected return of a project is one line where the agent has not read the first", async () => {
    const world = new World();
    const { host } = (await world.start()).mail;
    const back = async (since: number) => {
      const until = T0 + 2 * HOUR;
      await host.save(
        news({ notices: [{ kind: "project-back", project: "ALPHA", since, until }] })
      );
      await world.settle();
    };
    world.isBusy = true;
    await back(T0 + HOUR);
    await back(T0);
    await world.becomeFree();
    expect(world.read).toEqual([expect.stringContaining(` from ${NOON} `)]);
    expect((await world.view()).native.notices.size).toBe(0);
  });

  test("a message in no format that this program knows has the line for one that nobody can read", async () => {
    const world = new World();
    const reading = readRoleCopy(
      { role: "deployer", project: "ACME" },
      {
        ...roleCopy(message("m-9")).mail,
        origin_subject: "envoy.roles.v1.send.dispatch.dispatch",
        origin_project: "ACME",
        body: '{"format":1.5}',
      }
    );
    if (!("never" in reading) || reading.never.kind !== "unreadable")
      throw new Error(`the copy was read as ${JSON.stringify(reading)}`);
    const { kind } = reading.never;
    const process = await world.start();
    await process.handle({ kind: "unreadable", messageId: "m-9", reason: { kind } });
    expect(world.read).toEqual(["This program cannot read message m-9. Its sender was told."]);
  });

  test("a role's message that nobody can read is told once, also after a restart", async () => {
    const world = new World();
    const process = await world.start();
    const first = ["copy-2", "copy-2", "copy-3"].map((copy) => process.giveUnreadable(ROLE, copy));
    await world.settle();
    expect(first.map((key) => process.answerTo(key))).toEqual([
      "handled",
      "handled-before",
      "handled",
    ]);
    const next = await world.start();
    const again = next.giveUnreadable(ROLE, "copy-2");
    await world.settle();
    expect(next.answerTo(again)).toBe("handled-before");
    expect(world.read).toEqual([
      "This program cannot read message copy-2 to role deployer. Its sender was told.",
      "This program cannot read message copy-3 to role deployer. Its sender was told.",
    ]);
  });

  test.each([
    ["before", "handled"],
    ["after", "handled-before"],
  ] as const)(
    "a kill %s the save of a role's message that nobody can read answers nothing, and the next start tells it once",
    async (when, word) => {
      const world = new World();
      const process = await world.start();
      world.kill = { at: world.writes + 1, when };
      const key = process.giveUnreadable(ROLE, "copy-2");
      await world.settle();
      expect(process.isAlive).toBe(false);
      expect(process.answerTo(key)).toBeUndefined();
      const next = await world.start();
      const again = next.giveUnreadable(ROLE, "copy-2");
      await world.settle();
      expect(next.answerTo(again)).toBe(word);
      expect(world.read).toEqual([
        "This program cannot read message copy-2 to role deployer. Its sender was told.",
      ]);
    }
  );

  test("a gap that a further loss joined is told again, from the earlier time of the two", async () => {
    const world = new World();
    const process = await world.start();
    await process.handle(gap({ last_lost: 5n, since: T0 + HOUR }));
    expect(await process.handle(gap({ last_lost: 5n, since: T0 + HOUR }))).toBe("handled-before");
    expect(await process.handle(gap({ last_lost: 6n, open_start: true }))).toBe("handled");
    expect(world.read).toEqual([
      `Messages to this session since ${ONE} may be missing. ${LATE_ONES} ${LOOK_UP}`,
      `Messages to this session since ${NOON} or earlier may be missing. ${LOOK_UP}`,
    ]);
  });

  test.each([
    [{ kind: "presence-unfit", field: "topics" }, "cannot read what this program sends (topics)."],
    [{ kind: "call-unfit", call: "receipt" }, "cannot read what this program sends (receipt)."],
  ] as const satisfies readonly (readonly [SessionMailNotice, string])[])(
    "%o is told again where the library says it again, since it was over in between",
    async (notice, words) => {
      const world = new World();
      const { mail } = await world.start();
      mail.host.tellSession(notice);
      mail.host.tellSession(notice);
      await world.settle();
      const line = expect.stringContaining(words);
      expect(world.read).toEqual([line, line]);
    }
  );

  test.each([
    [{ kind: "no-rights" }, "does not say what this session may see."],
    [{ kind: "path-unknown", reason: "try_again" }, "on which path this session is (try_again)."],
    [{ kind: "presence-refused", code: "too_old" }, "Envoy refused this session (too_old)."],
  ] as const satisfies readonly (readonly [SessionMailNotice, string])[])(
    "%o is told once, and its end once mail arrives",
    async (notice, words) => {
      const world = new World();
      const process = await world.start();
      const { host } = process.mail;
      host.tellSession(notice);
      host.tellSession(notice);
      await world.settle();
      await process.handle(message("m-1", "hello"));
      await process.handle(message("m-2", "and again"));
      host.tellSession(notice);
      await world.settle();
      const line = expect.stringContaining(words);
      expect(world.read).toEqual([line, movingWords(), "hello", "and again", line]);
    }
  );

  test("news from before a refusal does not end it, and news that comes after it does", async () => {
    const world = new World(follows("alerts", "builds", "deploys"));
    const { host } = (await world.start()).mail;
    const refusal = { kind: "no-rights" } as const;
    const removal = (topic: string) => ({ topic, reason: "no_right" });
    const saving = Promise.withResolvers<void>();
    world.holdWrite = () => saving.promise;
    const slow = host.save(news({ takenOff: [removal("alerts")] }));
    await world.settle();
    host.tellSession(refusal);
    await world.settle();
    expect(world.read).toEqual([statusWords(refusal)]);

    saving.resolve();
    await slow;
    await host.save(news({ takenOff: [removal("builds")] }));
    await world.settle();
    const read = [
      statusWords(refusal),
      refusedWords(removal("alerts")),
      refusedWords(removal("builds")),
    ];
    expect(world.read).toEqual(read);

    await world.pass(MINUTE);
    await host.save(news({ list: list("deploys") }));
    await world.settle();
    expect(world.read).toEqual([...read, movingWords()]);
  });

  test.each([
    [{ kind: "sign-in-refused", differs: "projects" }, "just now, with another list of projects."],
    [{ kind: "sign-in-refused", differs: "access" }, "just now, with other rights in them."],
    [{ kind: "sign-in-refused", differs: "identity" }, "just now, with another person or service"],
    [{ kind: "sign-in-refused" }, "or ended just now. This one tries again by itself."],
  ] as const satisfies readonly (readonly [SessionMailNotice, string])[])(
    "a refused sign-in is told once, and its end once a connection stands: %o",
    async (refused, words) => {
      const world = new World();
      const { mail, outage } = await world.start();
      mail.host.tellSession(refused);
      mail.host.tellSession(refused);
      await world.settle();
      outage.connectionOf("native")(true);
      await world.settle();
      mail.host.tellSession(refused);
      await world.settle();
      const line = expect.stringContaining(words);
      expect(world.read).toEqual([line, movingWords(), line]);
    }
  );

  test("mail that stands still, and its end, are told once each, whatever stood still", async () => {
    const world = new World();
    const { mail } = await world.start();
    for (const notice of [
      { kind: "mail-silent", since: T0 },
      { kind: "presence-silent", since: T0 + HOUR },
      { kind: "mail-answers" },
      { kind: "presence-answers" },
    ] as const)
      mail.host.tellSession(notice);
    await world.settle();
    expect(world.read).toEqual([
      `Messages may not have reached this session since ${NOON}. It tries again by itself.`,
      "Messages arrive again.",
    ]);
  });

  test.each([
    { waits: "a message", items: [message("m-1", "first")], isOver: true },
    { waits: "a line about lost messages", items: [gap()], isOver: true },
    {
      waits: "the last of two messages",
      items: [message("m-1", "first"), message("m-2", "second")],
      isOver: false,
    },
  ])(
    "while $waits waits for the agent no silence is told, and it is over after that: $isOver",
    async ({ items, isOver }) => {
      const world = new World();
      world.isBusy = true;
      world.hasQueue = true;
      const process = await world.start();
      const { host } = process.mail;
      if (isOver) process.onAnswer = () => host.tellSession({ kind: "mail-answers" });
      const keys = items.map((item) => process.give(item));
      await world.pass(2 * MINUTE);
      host.tellSession({ kind: "mail-silent", since: T0 });
      await world.becomeFree();
      expect(keys.map((key) => process.answerTo(key))).toEqual(items.map(() => "handled"));
      expect(world.read.slice(items.length)).toEqual(
        isOver
          ? []
          : [`Messages may not have reached this session since ${NOON}. It tries again by itself.`]
      );
      expect(world.read.length).toBeGreaterThanOrEqual(items.length);
    }
  );

  test("a silence is told while a person's message waits for Dispatch", async () => {
    const world = new World();
    world.accept = noWord;
    const process = await world.start();
    process.give(personsMessage("m-1", "look"));
    await world.settle();
    process.mail.host.tellSession({ kind: "mail-silent", since: T0 });
    await world.settle();
    expect(world.read).toEqual([
      `Messages may not have reached this session since ${NOON}. It tries again by itself.`,
    ]);
  });

  test("messages arrive again when the session's mail moves, and not when only the connection is back", async () => {
    const world = new World();
    const {
      mail: { host },
      outage: { tellPath },
    } = await world.start();
    const first = [
      `Messages may not have reached this session since ${NOON}. It tries again by itself.`,
      "Messages arrive again.",
    ];
    host.tellSession({ kind: "mail-silent", since: T0 });
    host.tellSession({ kind: "presence-silent", since: T0 + HOUR });
    host.tellSession({ kind: "presence-answers" });
    await world.settle();
    expect(world.read).toEqual(first.slice(0, 1));
    host.tellSession({ kind: "mail-answers" });
    await world.settle();
    expect(world.read).toEqual(first);

    const second = `Messages may not have reached this session since ${ONE}. It tries again by itself.`;
    tellPath({ kind: "silent", text: second });
    host.tellSession({ kind: "mail-silent", since: T0 + HOUR });
    tellPath({ kind: "recovered", text: "Messages arrive again." });
    await world.settle();
    expect(world.read).toEqual([...first, second]);
    host.tellSession({ kind: "mail-answers" });
    await world.settle();
    expect(world.read).toEqual([...first, second, "Messages arrive again."]);
  });

  test("one outage is told once, and its end once, although the controller and the library tell both", async () => {
    const world = new World();
    const {
      mail: { host },
      outage: { tellPath },
    } = await world.start();
    const silentSince = (time: string) =>
      `No messages have reached this session since ${time}. It tries again by itself.`;
    const first = [silentSince(NOON), "Messages arrive again."];

    tellPath({ kind: "silent", text: silentSince(NOON) });
    host.tellSession({ kind: "presence-silent", since: T0 + HOUR });
    tellPath({ kind: "recovered", text: "Messages arrive again." });
    await world.settle();
    expect(world.read).toEqual(first.slice(0, 1));
    host.tellSession({ kind: "presence-answers" });
    await world.settle();
    expect(world.read).toEqual(first);

    host.tellSession({ kind: "presence-silent", since: T0 + HOUR });
    tellPath({ kind: "silent", text: silentSince(NOON) });
    host.tellSession({ kind: "presence-answers" });
    tellPath({ kind: "recovered", text: "Messages arrive again." });
    await world.settle();
    expect(world.read).toEqual([...first, silentSince(ONE), "Messages arrive again."]);
  });

  test("changes of topics without an answer are told with the topics that the library names", async () => {
    const world = new World(follows());
    const { mail } = await world.start();
    await handedOn(mail, [
      { topic: "deploys", kind: "follow" },
      { topic: "builds", kind: "follow" },
    ]);
    mail.host.tellSession({ kind: "changes-silent", since: T0, topics: ["deploys"] });
    mail.host.tellSession({ kind: "changes-answered", topics: ["deploys"] });
    await world.settle();
    expect(world.read).toEqual([
      `Envoy has not answered this change of topics since ${NOON}: deploys. It is sent again by itself.`,
      "Envoy has answered the change of topics: deploys.",
    ]);
  });

  test("a role's words are told, and holding it only after a claim that was pending", async () => {
    const world = new World();
    const { host } = (await world.start()).mail;
    const mail = {
      copy: "copy-1",
      seq: 1n,
      first_at: T0,
      repeat: false,
      publication_digest: "digest",
      origin_subject: "a.b",
      origin_project: "project-a",
      body: "",
    };
    const notices: readonly RoleNotice[] = [
      { kind: "held" },
      { kind: "pending" },
      { kind: "held" },
      { kind: "newer", mail, format: 4 },
      { kind: "newer", mail, format: 4 },
      { kind: "lost", holder: "other-c" },
    ];
    for (const notice of notices) {
      host.tell(ROLE, notice);
      await world.settle();
    }
    expect(world.read).toEqual([
      roleWords(ROLE, { kind: "pending" }),
      "This session holds role deployer.",
      "This program cannot read message copy-1 to role deployer: it has format 4. It waits for a newer program. Update this program.",
      "This session no longer holds role deployer. Session other-c holds it now.",
    ]);
  });
});

describe("a role that is lost without a name", () => {
  const HELD = { kind: "held" } as const;
  const LOST = { kind: "lost" } as const;
  const TAKEN = { kind: "lost", holder: "other-c" } as const;

  test("is told and claimed at once, and is told as held once it is back", async () => {
    const world = new World();
    const { host } = (await world.start()).mail;
    host.tell(ROLE, HELD);
    host.tell(ROLE, LOST);
    expect(world.claims).toEqual([ROLE]);
    host.tell(ROLE, HELD);
    await world.pass(2 * MINUTE);
    expect(world.claims).toEqual([ROLE]);
    expect(world.read).toEqual([roleWords(ROLE, LOST), roleWords(ROLE, HELD)]);
  });

  test.each([
    ["with its name", TAKEN, [LOST, TAKEN]],
    ["without a name", LOST, [LOST]],
  ] as const)(
    "is claimed once where another session has it and the refusal comes %s",
    async (_how, refusal, told) => {
      const world = new World();
      const { host } = (await world.start()).mail;
      host.tell(ROLE, HELD);
      host.tell(ROLE, LOST);
      await world.pass(MINUTE);
      host.tell(ROLE, refusal);
      await world.pass(2 * MINUTE);
      expect(world.claims).toEqual([ROLE]);
      expect(world.read).toEqual([...told].map((each) => roleWords(ROLE, each)));
    }
  );

  const withoutClaim: readonly {
    readonly what: string;
    readonly before: (mail: Process["mail"]) => void;
    readonly notice: typeof LOST | typeof TAKEN;
  }[] = [
    { what: "never held it", before: () => undefined, notice: LOST },
    {
      what: "has given it up",
      before(mail) {
        mail.host.tell(ROLE, HELD);
        mail.releaseRole(ROLE);
      },
      notice: LOST,
    },
    {
      what: "may not hold it any more",
      before({ host }) {
        host.tell(ROLE, HELD);
        host.tell(ROLE, { kind: "not-allowed" });
      },
      notice: LOST,
    },
    {
      what: "reads who has it now",
      before: ({ host }) => host.tell(ROLE, HELD),
      notice: TAKEN,
    },
  ];

  test.each(withoutClaim)("is not claimed by a session that $what", async ({ before, notice }) => {
    const world = new World();
    const { mail } = await world.start();
    before(mail);
    await world.settle();
    mail.host.tell(ROLE, notice);
    await world.settle();
    expect(world.claims).toEqual([]);
    expect(world.read.at(-1)).toBe(roleWords(ROLE, notice));
  });

  test("and lost so again within a minute of the claim waits for the agent", async () => {
    const world = new World();
    const { host } = (await world.start()).mail;
    host.tell(ROLE, HELD);
    host.tell(ROLE, LOST);
    host.tell(ROLE, HELD);
    await world.pass(MINUTE - 1);
    host.tell(ROLE, LOST);
    await world.settle();
    expect(world.claims).toEqual([ROLE]);
    expect(world.read).toEqual([LOST, HELD, LOST].map((each) => roleWords(ROLE, each)));
    host.tell(ROLE, HELD);
    await world.pass(1);
    host.tell(ROLE, LOST);
    expect(world.claims).toEqual([ROLE, ROLE]);
  });

  test("ends a silence that was told with no further line", async () => {
    const world = new World();
    const { host } = (await world.start()).mail;
    host.tell(ROLE, HELD);
    host.tell(ROLE, { kind: "silent", since: T0 });
    await world.pass(2 * MINUTE);
    host.tell(ROLE, LOST);
    host.tell(ROLE, HELD);
    await world.settle();
    const told = [silentWords(T0, ROLE.role), roleWords(ROLE, LOST), roleWords(ROLE, HELD)];
    expect(world.read).toEqual(told);
    host.tell(ROLE, { kind: "answers" });
    await world.settle();
    expect(world.read).toEqual(told);
  });
});

describe("a role that Envoy does not count as free yet", () => {
  const PENDING = { kind: "pending" } as const;
  const HELD = { kind: "held" } as const;

  test.each([
    ["an earlier process of this session still counts", PENDING],
    ["another session has given it back", { ...PENDING, holder: "other-c" }],
  ] as const)("is told as pending once where %s, and then as held", async (_, notice) => {
    const world = new World();
    const { host } = (await world.start()).mail;
    for (const each of [notice, notice, HELD]) {
      host.tell(ROLE, each);
      await world.pass(2 * MINUTE);
    }
    expect(world.read).toEqual([roleWords(ROLE, PENDING), roleWords(ROLE, HELD)]);
  });

  test("is told again at a new claim after the session gave it up", async () => {
    const world = new World();
    const { mail } = await world.start();
    mail.host.tell(ROLE, PENDING);
    mail.releaseRole(ROLE);
    mail.host.tell(ROLE, PENDING);
    await world.settle();
    expect(world.read).toEqual([roleWords(ROLE, PENDING), roleWords(ROLE, PENDING)]);
  });

  test.each([
    ["another session has it", { kind: "lost", holder: "other-c" }, []],
    ["nobody is named", { kind: "lost" }, [ROLE]],
  ] as const)(
    "is told as lost, then as pending, then as held, where %s at the loss",
    async (_, loss, claims) => {
      const world = new World();
      const { host } = (await world.start()).mail;
      host.tell(ROLE, HELD);
      for (const each of [loss, PENDING, HELD]) host.tell(ROLE, each);
      await world.settle();
      expect(world.claims).toEqual([...claims]);
      expect(world.read).toEqual([loss, PENDING, HELD].map((each) => roleWords(ROLE, each)));
    }
  );
});

describe("a claim that no role service answers", () => {
  const HELD = { kind: "held" } as const;

  test("is told once as a silent role, and as held once it is granted", async () => {
    const world = new World();
    const { host } = (await world.start()).mail;
    host.tell(ROLE, { kind: "silent", since: T0 });
    await world.pass(10 * MINUTE);
    const silence = silentWords(T0, ROLE.role);
    expect(world.read).toEqual([silence]);
    host.tell(ROLE, HELD);
    host.tell(ROLE, { kind: "answers" });
    await world.settle();
    expect(world.read).toEqual([silence, roleWords(ROLE, HELD), movingWords(ROLE.role)]);
  });

  test.each(["before", "after"] as const)(
    "is told as held where the agent stopped waiting for it %s the grant",
    async (when) => {
      const world = new World();
      const { mail } = await world.start();
      if (when === "before") mail.tellGrant(ROLE);
      mail.host.tell(ROLE, HELD);
      if (when === "after") mail.tellGrant(ROLE);
      await world.settle();
      expect(world.read).toEqual([roleWords(ROLE, HELD)]);
      mail.host.tell(ROLE, HELD);
      await world.settle();
      expect(world.read).toEqual([roleWords(ROLE, HELD)]);
    }
  );

  test("is one line where the program tells it in words of its own, also after a claim that was pending", async () => {
    const PENDING = { kind: "pending" } as const;
    const ownWords = "Now holding role: deployer (released role reviewer)";
    for (const [before, told] of [
      [[], [ownWords]],
      [[PENDING], [roleWords(ROLE, PENDING), roleWords(ROLE, HELD)]],
    ] as const) {
      const world = new World();
      const { mail } = await world.start();
      for (const notice of [...before, HELD]) mail.host.tell(ROLE, notice);
      mail.tellGrant(ROLE, ownWords);
      mail.tellGrant(ROLE, ownWords);
      await world.settle();
      expect(world.read).toEqual([...told]);
    }
  });
});

describe("what the agent reads of a role's silence", () => {
  const WAIT = 90_000;
  const OTHER_ROLE = { role: "reviewer", project: "project-a" };
  const SILENCE = `No messages have reached this session since ${NOON}. It tries again by itself.`;
  const AGAIN = "Messages arrive again.";
  const ROLE_AGAIN = "Messages to role deployer arrive again.";
  const silentTo = (role: string, since: string) =>
    `No messages to role ${role} have reached this session since ${since}. It tries again by itself.`;

  test.each([
    ["the session", true],
    ["the roles", false],
  ] as const)(
    "one cut with two roles is two lines in all where %s told it first",
    async (_who, isSessionFirst) => {
      const world = new World();
      const { host } = (await world.start()).mail;
      const cut = [
        () => host.tellSession({ kind: "presence-silent", since: T0 }),
        () => {
          for (const role of [ROLE, OTHER_ROLE]) host.tell(role, { kind: "silent", since: T0 });
        },
      ];
      for (const report of isSessionFirst ? cut : cut.reverse()) {
        report();
        await world.pass(MINUTE);
      }
      await world.pass(2 * MINUTE);
      host.tell(ROLE, { kind: "answers" });
      await world.pass(MINUTE);
      expect(world.read).toEqual([SILENCE]);

      host.tellSession({ kind: "presence-answers" });
      await world.pass(MINUTE);
      expect(world.read).toEqual([SILENCE, AGAIN]);
      host.tell(OTHER_ROLE, { kind: "answers" });
      await world.pass(2 * MINUTE);
      expect(world.read).toEqual([SILENCE, AGAIN]);
    }
  );

  test("a role that stays silent once the session is back is told a whole wait later, and then its end", async () => {
    const world = new World();
    const { host } = (await world.start()).mail;
    host.tell(ROLE, { kind: "silent", since: T0 });
    await world.pass(MINUTE);
    host.tellSession({ kind: "presence-silent", since: T0 });
    host.tellSession({ kind: "mail-silent", since: T0 });
    await world.pass(2 * MINUTE);
    host.tellSession({ kind: "presence-answers" });
    await world.pass(2 * MINUTE);
    expect(world.read).toEqual([SILENCE]);

    host.tellSession({ kind: "mail-answers" });
    await world.pass(WAIT - 1);
    expect(world.read).toEqual([SILENCE, AGAIN]);
    await world.pass(1);
    const told = [SILENCE, AGAIN, silentTo("deployer", NOON)];
    expect(world.read).toEqual(told);

    host.tellSession({ kind: "presence-silent", since: T0 + HOUR });
    await world.pass(MINUTE);
    host.tellSession({ kind: "presence-answers" });
    await world.pass(2 * MINUTE);
    const next = `No messages have reached this session since ${ONE}. It tries again by itself.`;
    expect(world.read).toEqual([...told, next, AGAIN]);
    host.tell(ROLE, { kind: "answers" });
    await world.settle();
    expect(world.read).toEqual([...told, next, AGAIN, ROLE_AGAIN]);
  });

  test("roles that alone are silent are told after the wait, each with its own time and its own end", async () => {
    const world = new World();
    const { host } = (await world.start()).mail;
    host.tell(ROLE, { kind: "silent", since: T0 });
    host.tell(OTHER_ROLE, { kind: "silent", since: T0 + HOUR });
    await world.pass(WAIT - 1);
    expect(world.read).toEqual([]);
    await world.pass(1);
    const told = [silentTo("deployer", NOON), silentTo("reviewer", ONE)];
    expect(world.read).toEqual(told);

    host.tell(OTHER_ROLE, { kind: "answers" });
    await world.settle();
    host.tell(ROLE, { kind: "answers" });
    await world.settle();
    const ended = [...told, "Messages to role reviewer arrive again.", ROLE_AGAIN];
    expect(world.read).toEqual(ended);

    host.tell(ROLE, { kind: "silent", since: T0 + HOUR });
    await world.pass(MINUTE);
    host.tell(ROLE, { kind: "answers" });
    await world.pass(2 * MINUTE);
    expect(world.read).toEqual(ended);
  });

  test.each([
    ["is lost", { kind: "lost" }, ["This session no longer holds role deployer."]],
    ["is refused", { kind: "not-allowed" }, ["This session may not hold role deployer."]],
    ["is given up", undefined, []],
  ] as const)("a role that %s ends its silence with no extra line", async (_how, notice, words) => {
    for (const told of [[], [silentTo("deployer", NOON)]]) {
      const world = new World();
      const { mail } = await world.start();
      const { host } = mail;
      host.tell(ROLE, { kind: "silent", since: T0 });
      await world.pass(told.length === 0 ? MINUTE : WAIT);
      if (notice === undefined) mail.releaseRole(ROLE);
      else host.tell(ROLE, notice);
      await world.pass(2 * MINUTE);
      host.tell(ROLE, { kind: "answers" });
      await world.pass(2 * MINUTE);
      expect(world.read).toEqual([...told, ...words]);
    }
  });

  test.each([
    [
      "held",
      { kind: "held" },
      ["This session holds role deployer.", "Messages to role deployer arrive again."],
    ],
    ["lost", { kind: "lost" }, ["This session no longer holds role deployer."]],
  ] as const)(
    "a silent role that is claimed again is told by its next silence alone, and no end before it is %s",
    async (_end, end, words) => {
      const world = new World();
      const { mail, outage } = await world.start();
      mail.host.tell(ROLE, { kind: "silent", since: T0 });
      await world.pass(MINUTE);
      mail.releaseRole(ROLE);
      mail.host.tell(ROLE, { kind: "answers" });
      outage.claimRole(ROLE);
      await world.pass(2 * MINUTE);
      mail.host.tell(ROLE, { kind: "silent", since: T0 + HOUR });
      await world.pass(WAIT - 1);
      expect(world.read).toEqual([]);
      await world.pass(1);
      const told = silentTo("deployer", ONE);
      expect(world.read).toEqual([told]);

      mail.host.tell(ROLE, { kind: "answers" });
      await world.pass(2 * MINUTE);
      mail.host.tell(ROLE, { kind: "silent", since: T0 + 2 * HOUR });
      await world.pass(2 * MINUTE);
      mail.host.tell(ROLE, { kind: "answers" });
      await world.settle();
      expect(world.read).toEqual([told]);

      mail.host.tell(ROLE, end);
      await world.settle();
      mail.host.tell(ROLE, { kind: "held" });
      await world.settle();
      expect(world.read).toEqual([told, ...words]);
    }
  );

  test("the end of a silence from before the role was given up is not told after a new claim", async () => {
    const world = new World();
    const { mail, outage } = await world.start();
    mail.host.tell(ROLE, { kind: "silent", since: T0 });
    await world.pass(WAIT);
    mail.releaseRole(ROLE);
    outage.claimRole(ROLE);
    await world.pass(MINUTE);
    mail.host.tell(ROLE, { kind: "answers" });
    await world.settle();
    mail.host.tell(ROLE, { kind: "held" });
    await world.pass(2 * MINUTE);
    expect(world.read).toEqual([silentTo("deployer", NOON)]);
  });

  test("a silence that began after a role was given up is told neither then nor after a new claim", async () => {
    const world = new World();
    const { mail, outage } = await world.start();
    mail.releaseRole(ROLE);
    mail.host.tell(ROLE, { kind: "silent", since: T0 + HOUR });
    await world.pass(2 * MINUTE);
    expect(world.read).toEqual([]);
    mail.host.tellSession({ kind: "presence-silent", since: T0 });
    await world.pass(MINUTE);
    mail.host.tellSession({ kind: "presence-answers" });
    await world.pass(2 * MINUTE);
    expect(world.read).toEqual([SILENCE, AGAIN]);
    outage.claimRole(ROLE);
    mail.host.tell(ROLE, { kind: "held" });
    await world.pass(2 * MINUTE);
    expect(world.read).toEqual([SILENCE, AGAIN]);
  });

  test.each([
    ["was lost", { kind: "lost" }, []],
    ["was refused", { kind: "not-allowed" }, [{ kind: "answers" }]],
  ] as const)(
    "a silence that began after a role %s is not told once the role is claimed again and held",
    async (_how, end, answers) => {
      const world = new World();
      const { mail, outage } = await world.start();
      mail.host.tell(ROLE, end);
      mail.host.tell(ROLE, { kind: "silent", since: T0 });
      await world.pass(MINUTE);
      outage.claimRole(ROLE);
      for (const answer of answers) mail.host.tell(ROLE, answer);
      mail.host.tell(ROLE, { kind: "held" });
      await world.pass(2 * MINUTE);
      expect(world.read).toEqual([roleWords(ROLE, end), roleWords(ROLE, { kind: "held" })]);
    }
  );

  test("a silence after a refusal is told although the role is claimed again before that, and so is its end", async () => {
    const world = new World();
    const { mail, outage } = await world.start();
    mail.host.tell(ROLE, { kind: "not-allowed" });
    mail.host.tell(ROLE, { kind: "silent", since: T0 });
    await world.pass(MINUTE);
    outage.claimRole(ROLE);
    await world.pass(WAIT - MINUTE);
    const told = [roleWords(ROLE, { kind: "not-allowed" }), silentTo("deployer", NOON)];
    expect(world.read).toEqual(told);
    mail.host.tell(ROLE, { kind: "answers" });
    await world.settle();
    expect(world.read).toEqual([...told, movingWords(ROLE.role)]);
  });

  test("a silence that still waits when the host closes is not told", async () => {
    const world = new World();
    const { mail } = await world.start();
    mail.host.tell(ROLE, { kind: "silent", since: T0 });
    await world.pass(MINUTE);
    await mail.close();
    await world.pass(MINUTE);
    expect(world.read).toEqual([]);
  });
});

describe("since when mail may be missing", () => {
  const storedAt = (first_at: number) => ({ mail: { first_at } });
  const toProto = (first_at: number) => ({
    mail: { first_at, origin_subject: `notifications.agent.${PROTO}` },
  });
  const openGap = (hours: number, fields: Parameters<typeof gap>[0] = {}) =>
    gap({ since: T0 + hours * HOUR, open_start: true, ...fields });
  const since = (time: string) => expect.stringContaining(` since ${time} may be missing.`);

  test("an older message was still open when a newer one was handled, and the program was killed", async () => {
    const world = new World();
    const process = await world.start();
    world.mailTimes = { listConfirmedAt: T0 + 4 * HOUR };
    world.slow.set("older", noWord());
    process.give(message("m-1", "older", storedAt(T0 + HOUR + 5 * MINUTE)));
    await process.handle(message("m-2", "newer", storedAt(T0 + 3 * HOUR)));
    const next = await world.start();
    await next.mail.host.save(news({ notices: [{ kind: "mail-may-be-missing" }] }));
    await world.settle();
    await next.handle(openGap(5));
    expect(world.read.at(-1)).toEqual(since(ONE));
  });

  test("nothing older is open any more once the next message is handled", async () => {
    const world = new World();
    const process = await world.start();
    world.mailTimes = { listConfirmedAt: T0 + 4 * HOUR };
    world.slow.set("older", noWord());
    process.give(message("m-1", "older", storedAt(T0)));
    await process.handle(message("m-2", "newer", storedAt(T0 + 5 * MINUTE)));
    const next = await world.start();
    await next.handle(message("m-3", "newest", storedAt(T0 + HOUR + 5 * MINUTE)));
    await (await world.start()).handle(openGap(5));
    expect(world.read.at(-1)).toEqual(since(ONE));
  });

  test("an answer that Dispatch does not have yet notes the older open message too", async () => {
    const world = new World();
    world.refusePost = () => AWAY;
    const process = await world.start();
    world.mailTimes = { listConfirmedAt: T0 + 4 * HOUR };
    world.slow.set("older", noWord());
    process.give(message("m-1", "older", storedAt(T0 + 5 * MINUTE)));
    const command = personsMessage("m-2", "!deploy", storedAt(T0 + 3 * HOUR));
    expect(await process.handle(command)).toBe("handled");
    await (await world.start()).handle(openGap(5));
    expect(world.read.at(-1)).toEqual(since(NOON));
  });

  test.each([
    ["a message that was put off is still open", undefined, NOON],
    ["a message of a project that is gone is not open any more", "secret", ONE],
  ])("%s", async (_which, gone, time) => {
    const world = new World();
    world.accept = async () => {
      throw new Error("Dispatch gave no word");
    };
    const process = await world.start();
    world.mailTimes = { listConfirmedAt: T0 + 4 * HOUR };
    const mail = { first_at: T0 + 5 * MINUTE, origin_project: "secret" };
    expect(await process.handle(personsMessage("m-1", "for later", { mail }))).toBe("not-now");
    if (gone !== undefined) process.mail.host.tellSession({ kind: "project-gone", project: gone });
    await process.handle(message("m-2", "newer", storedAt(T0 + HOUR + 5 * MINUTE)));
    await (await world.start()).handle(openGap(5));
    expect(world.read.at(-1)).toEqual(since(time));
  });

  test("a list was lost after its last heartbeat, while direct mail still came", async () => {
    const world = new World();
    const process = await world.start();
    world.mailTimes = {
      listConfirmedAt: T0 + 5 * MINUTE,
      nothingMissingAt: new Map([[SESSION, T0 + 5 * MINUTE]]),
    };
    await process.handle(message("m-1", "direct", storedAt(T0 + 16 * MINUTE)));
    const next = await world.start();
    await next.handle(message("m-2", "also direct", storedAt(T0 + 20 * MINUTE)));
    await (await world.start()).handle(openGap(1));
    expect(world.read.at(-1)).toEqual(since(NOON));
  });

  test("an idle session names the time up to which nothing was missing, while its program runs", async () => {
    const world = new World();
    const process = await world.start();
    await process.handle(message("m-1", "long ago", storedAt(T0 - 500 * HOUR)));
    world.mailTimes = {
      listConfirmedAt: T0 + HOUR + 5 * MINUTE,
      nothingMissingAt: new Map([
        [SESSION, T0 + HOUR + 5 * MINUTE],
        ["old-a", T0 + 9 * HOUR],
      ]),
    };
    await process.handle(openGap(5));
    expect(world.read.at(-1)).toEqual(since(ONE));
  });

  test("a gap whose start Envoy knows names that start alone, however long the session was idle", async () => {
    const world = new World();
    const process = await world.start();
    world.mailTimes = { listConfirmedAt: T0 - 400 * HOUR };
    await process.handle(message("m-1", "long ago", storedAt(T0 - 500 * HOUR)));
    await process.handle(gap());
    expect(world.read.at(-1)).toEqual(since(NOON));
  });

  test("a gap that begins before all that the session had names its own start", async () => {
    const world = new World();
    const process = await world.start();
    world.mailTimes = { listConfirmedAt: T0 + 4 * HOUR };
    await process.handle(message("m-1", "handled", storedAt(T0 + 3 * HOUR)));
    await process.handle(openGap(0));
    expect(world.read.at(-1)).toEqual(since(NOON));
  });

  test("the mailbox of a replaced session has the time of that session, and not of this one", async () => {
    const world = new World(
      replaced({ lastHandledStoredAt: T0 + 5 * MINUTE, listConfirmedAt: T0 + HOUR })
    );
    const process = await world.start();
    world.mailTimes = {
      listConfirmedAt: T0 + 4 * HOUR,
      nothingMissingAt: new Map([
        [SESSION, T0],
        ["old-a", T0 + 9 * HOUR],
      ]),
    };
    await process.handle(message("m-1", "own", storedAt(T0 - HOUR)));
    await process.handle(openGap(5, { session: "old-a" }));
    expect(world.read.at(-1)).toEqual(expect.stringContaining(`may be missing since ${NOON}.`));
  });

  test("the mailbox of a replaced session without saved times never has the times of this one", async () => {
    const world = new World(replaced());
    const process = await world.start();
    world.mailTimes = {
      listConfirmedAt: T0 + 4 * HOUR,
      nothingMissingAt: new Map([[SESSION, T0 + 4 * HOUR]]),
    };
    await process.handle(message("m-1", "own", storedAt(T0 - HOUR)));
    await process.handle(openGap(1, { session: "old-a" }));
    expect(world.read.at(-1)).toBe(`${REPLACED} may be missing since ${ONE} or earlier.`);
    await process.mail.host.save(news({ replaced: [{ session: "old-a", answer: "unknown" }] }));
    await world.settle();
    expect(world.read).toHaveLength(2);
  });

  test.each([
    ["names it", PROTO, ONE],
    ["does not name it", "old-a", NOON],
  ])(
    "a session called __proto__ has the library's time where the library %s",
    async (_which, session, time) => {
      const world = new ProtoWorld();
      const process = await world.start();
      const known = T0 + HOUR + 5 * MINUTE;
      world.mailTimes = { listConfirmedAt: known, nothingMissingAt: new Map([[session, known]]) };
      await process.handle(message("m-1", "own", toProto(T0 + 5 * MINUTE)));
      await process.handle(openGap(5, { session: PROTO }));
      expect(world.read.at(-1)).toEqual(since(time));
    }
  );

  test("what a session called __proto__ saved counts after a kill, and where it is replaced", async () => {
    const own = new ProtoWorld();
    const process = await own.start();
    own.mailTimes = { listConfirmedAt: T0 + 4 * HOUR };
    await process.handle(message("m-1", "own", toProto(T0 + HOUR + 5 * MINUTE)));
    await (await own.start()).handle(openGap(5, { session: PROTO }));
    expect(own.read.at(-1)).toEqual(since(ONE));

    const saved = { lastHandledStoredAt: T0 + 5 * MINUTE, listConfirmedAt: T0 + HOUR };
    const successor = new World(replaced({ session: PROTO, ...saved }));
    const next = await successor.start();
    successor.mailTimes = { nothingMissingAt: new Map([[PROTO, T0 + 9 * HOUR]]) };
    await next.handle(openGap(5, { session: PROTO }));
    expect(successor.read).toEqual([
      `Messages to session __proto__, which this one replaced, may be missing since ${NOON}. ${LATE_THERE}`,
    ]);
  });

  test.each([
    ["its record was lost", { recordLostAt: T0 }],
    ["Envoy never confirmed its list", { connectedAt: T0 + 9 * HOUR }],
  ])("where %s, the line says that it can be earlier", async (_which, seed) => {
    const world = new World(native(seed));
    await (await world.start()).handle(openGap(1));
    expect(world.read.at(-1)).toBe(
      `Messages to this session since ${ONE} or earlier may be missing. ${LOOK_UP}`
    );
  });

  test.each([
    ["an existing session", false, `${NOON} or earlier`],
    ["a new session", true, NOON],
  ])(
    "with a confirmed list, %s that has handled nothing names its first opening",
    async (_which, startsFirst, time) => {
      const world = new World();
      const process = await world.start({ startsFirst });
      world.mailTimes = { listConfirmedAt: T0 + 4 * HOUR };
      await process.handle(openGap(5));
      expect(world.read.at(-1)).toEqual(since(time));
      await process.handle(message("m-1", "own", storedAt(T0 + HOUR + 5 * MINUTE)));
      await process.handle(openGap(6));
      expect(world.read.at(-1)).toEqual(since(ONE));
    }
  );

  test("the line shows once, although a kill loses the times that it was made of", async () => {
    for (const at of [1, 2]) {
      const world = new World();
      const process = await world.start();
      await process.handle(message("m-1", "long ago", storedAt(T0 - 500 * HOUR)));
      const known = T0 + 5 * MINUTE;
      world.mailTimes = { listConfirmedAt: known, nothingMissingAt: new Map([[SESSION, known]]) };
      world.kill = { at: world.writes + at, when: "before" };
      expect(await process.handle(openGap(5))).toBeUndefined();
      expect(process.isAlive).toBe(false);
      expect(await (await world.start()).handle(openGap(5))).toBe("handled");
      expect(world.read).toEqual(["long ago", since(NOON)]);
    }
  });
});

describe("losses that the agent has not read of", () => {
  type Give = (process: Process) => object;
  const known = gap({ last_lost: 5n });
  const further = gap({ last_lost: 6n, since: T0 + HOUR, open_start: true });
  const ofMailbox: readonly Give[] = [
    (process) => process.give(known),
    (process) => process.give(further),
  ];
  const KNOWN = `Messages to this session since ${NOON} may be missing. ${LATE_ONES} ${LOOK_UP}`;
  const FURTHER = `Messages to this session since ${ONE} or earlier may be missing. ${LOOK_UP}`;
  const JOINED = `Messages to this session since ${NOON} or earlier may be missing. ${LOOK_UP}`;
  const connectedLater = native({ connectedAt: T0 + 9 * HOUR });

  const busy = async (world: World): Promise<Process> => {
    world.isBusy = true;
    return world.start();
  };
  const giveAll = async (world: World, process: Process, gives: readonly Give[]) => {
    const keys: object[] = [];
    for (const give of gives) {
      keys.push(give(process));
      await world.settle();
    }
    return () => keys.map((key) => process.answerTo(key));
  };

  test.each([
    { of: "mailbox", gives: ofMailbox, text: JOINED },
    {
      of: "role",
      gives: [T0 + HOUR, T0].map((at) => (process: Process) => process.giveRoleGap(ROLE, at)),
      text: `Messages to role deployer from before ${ONE} may be missing. ${LOOK_UP}`,
    },
  ])(
    "two of one $of are one line in their place, and each is answered",
    async ({ gives, text }) => {
      for (const hasQueue of [false, true]) {
        const world = new World();
        world.hasQueue = hasQueue;
        const process = await busy(world);
        const writes = world.writes;
        const answers = await giveAll(world, process, gives);
        const after = process.give(message("m-1", "after them"));
        await world.settle();
        expect(world.read).toEqual([]);
        expect(answers()).toEqual([undefined, undefined]);
        await world.becomeFree();
        expect(world.read).toEqual([text, "after them"]);
        expect([...answers(), process.answerTo(after)]).toEqual(["handled", "handled", "handled"]);
        expect(world.writes).toBe(writes + 3);
        expect((await world.view()).gaps.size).toBe(2);
      }
    }
  );

  const listTells =
    (fields: Partial<SessionGap> = {}): Give =>
    (process) =>
      process.mail.host.save(
        news({ list: list("deploys"), gap: loss({ last_lost: 7n, ...fields }) })
      );
  const inList = listTells();
  const inPage =
    (fields: Partial<SessionGap> = {}): Give =>
    (process) =>
      process.give(gap({ last_lost: 5n, since: T0 + HOUR, ...fields }));
  describe.each([
    { order: "the list tells it first", gives: [inList, inPage()] },
    { order: "its page tells it first", gives: [inPage({ since: T0 }), inList] },
  ])("one loss that a list and a page both tell, where $order,", ({ gives }) => {
    test("is one line, also after a restart", async () => {
      const world = new World(follows("deploys"));
      const process = await busy(world);
      await giveAll(world, process, gives);
      await world.becomeFree();
      expect(world.read).toEqual([KNOWN]);
      expect((await world.view()).native.gapIds.size + (await world.view()).gaps.size).toBe(2);
      const next = await world.start();
      await giveAll(world, next, [inPage({ since: gives[0] === inList ? T0 + HOUR : T0 })]);
      expect(world.read).toEqual([KNOWN]);
    });

    test.each([
      { envoy: "brings it again", again: [inPage({ since: T0, last_lost: 7n })] },
      { envoy: "has dropped it", again: [] },
    ])(
      "is one line at the next start where the program ends before the agent is free, and Envoy $envoy",
      async ({ again }) => {
        const world = new World(follows("deploys"));
        await giveAll(world, await busy(world), gives);
        expect(world.read).toEqual([]);
        await giveAll(world, await world.start(), again);
        await world.becomeFree();
        expect(world.read).toEqual([KNOWN]);
      }
    );

    test.each([
      { state: "has not read", isUnread: true, lines: 1 },
      { state: "has read", isUnread: false, lines: 2 },
    ])(
      "is told $lines times where the agent $state the first line",
      async ({ isUnread, lines }) => {
        const world = new World(follows("deploys"));
        const process = await world.start();
        world.isUnread = isUnread;
        await giveAll(world, process, gives);
        expect(world.read).toHaveLength(lines);
      }
    );
  });

  test("a loss of no known start that a page tells a second earlier than the list is the same one", async () => {
    const world = new World(follows("deploys"));
    const process = await world.start();
    world.isUnread = true;
    const gives = [
      listTells({ since: T0, open_start: true }),
      inPage({ since: T0 - 1_000, open_start: true }),
    ];
    await giveAll(world, process, gives);
    expect(world.read).toHaveLength(1);
  });

  test.each([
    { what: "of an earlier time", fields: { since: T0 - HOUR } },
    { what: "of a session that this one replaced", fields: { session: "old-a" } },
    { what: "of topics that slept", fields: { followsSlept: true as const } },
  ])("a loss $what has a line of its own beside one that the list told", async ({ fields }) => {
    const world = new World(follows("deploys"), replaced());
    const process = await world.start();
    world.isUnread = true;
    await giveAll(world, process, [inList, inPage(fields)]);
    expect(world.read).toHaveLength(2);
  });

  const catchUp = (issues: string): string =>
    ` To see what happened in ${issues}, run \`dispatch read --ref dispatch://<KEY>/log --events 50\` for each of them. It prints the newest events, oldest first. If the first one is later than the time above, run it again with a larger number.`;
  const issueTopic = (key: string): string => `notifications.dispatch.issue.ACME.${key}.>`;
  const pullRequest = (repo: string, number: number | string): string =>
    `notifications.github.acme.${repo}.pr.${number}.>`;
  const keys = Array.from({ length: 16 }, (_, index) => `ACME-${101 + index}`);
  const link = (number: number): string => `https://github.com/acme/widgets/pull/${number}`;
  test.each([
    {
      of: "three issues and two pull requests",
      topics: [
        ...keys.slice(0, 3).map(issueTopic),
        ...[41, 42].map((n) => pullRequest("widgets", n)),
      ],
      reads: `${catchUp("ACME-101, ACME-102, ACME-103")} Look also at these pull requests on GitHub: ${link(41)}, ${link(42)}.`,
    },
    {
      of: "sixteen issues",
      topics: keys.map(issueTopic),
      reads: catchUp(`${keys.slice(0, 10).join(", ")} and 6 more issues`),
    },
    {
      of: "twelve pull requests",
      topics: keys.slice(0, 12).map((_, index) => pullRequest("widgets", 101 + index)),
      reads: ` Look also at these pull requests on GitHub: ${keys
        .slice(0, 10)
        .map((_, index) => link(101 + index))
        .join(", ")} and 2 more.`,
    },
    {
      of: "one issue in two topics, one of them in the older form",
      topics: [issueTopic("ACME-7"), "notifications.dispatch.issue.ACME-7.comment.created"],
      reads: catchUp("ACME-7"),
    },
    {
      of: "an issue and a pull request whose repository can have another name",
      topics: [issueTopic("ACME-7"), pullRequest("widgets_js", 41)],
      reads: catchUp("ACME-7"),
    },
    {
      of: "a pull request, and a wildcard in place of an issue and of a number",
      topics: [
        "notifications.dispatch.issue.ACME.*.>",
        pullRequest("gears", "*"),
        pullRequest("widgets", 41),
      ],
      reads: ` Look also at these pull requests on GitHub: ${link(41)}.`,
    },
    {
      of: "neither an issue nor a pull request",
      topics: ["notifications.team.deploys", "notifications.github.acme.widgets.ci.>"],
      reads: "",
    },
  ])("the line of topics that slept says how to catch up with $of", async ({ topics, reads }) => {
    const world = new World(follows(...topics));
    await (await world.start()).handle(gap({ followsSlept: true }));
    const again = "This session follows them again from now on.";
    expect(world.read.map((text) => text.slice(text.indexOf(again)))).toEqual([again + reads]);
  });

  test("topics that slept and direct messages that were lost are one line, from the earlier time", async () => {
    const world = new World(follows("deploys", "alerts"));
    const process = await busy(world);
    await giveAll(world, process, [
      () => process.give(gap({ last_lost: 5n, since: T0 + HOUR, followsSlept: true })),
      () => process.give(gap({ last_lost: 6n })),
    ]);
    await world.becomeFree();
    expect(world.read).toEqual([
      `Messages of these topics since ${NOON} may be missing: alerts, deploys. ${LATE_ONES} This session follows them again from now on. ${KNOWN}`,
    ]);
  });

  const change = { topic: "alerts", kind: "unfollow" } as const;
  test.each([
    ["at its start", async (world: World) => world.start()],
    [
      "when it asked for the whole list",
      async (world: World) => {
        const process = await world.start();
        await handedOn(process.mail, [{ topic: "reviews", kind: "unfollow" }]);
        await process.mail.host.wholeList();
        return process;
      },
    ],
    [
      "when it sent the list that it remembered",
      async (world: World) => {
        const process = await world.start();
        await process.mail.host.save(news({ list: list("deploys", "alerts") }));
        await process.mail.host.save(news({ listWasAsked: true }));
        return process;
      },
    ],
  ] as const)(
    "the topics that slept are those that the library had %s, whatever the agent changed since",
    async (when, open) => {
      const topics =
        when === "at its start" ? ["deploys", "alerts"] : ["deploys", "alerts", "reviews"];
      const world = new World(follows(...topics));
      const process = await open(world);
      await handedOn(process.mail, [change, { topic: "builds", kind: "follow" }]);
      await process.handle(gap({ last_lost: 5n, followsSlept: true }));
      expect(world.read).toEqual([
        `Messages of these topics since ${NOON} may be missing: alerts, deploys. ${LATE_ONES} This session follows them again from now on.`,
      ]);
    }
  );

  test("the one line shows once and both are saved, wherever the program is killed", async () => {
    for (const at of [0, 1, 2]) {
      for (const when of ["before", "after"] as const) {
        const world = new World();
        const process = await busy(world);
        await giveAll(world, process, ofMailbox);
        if (at > 0) {
          world.kill = { at: world.writes + at, when };
          await world.becomeFree();
          expect(process.isAlive).toBe(false);
        }
        const next = await busy(world);
        const answers = await giveAll(world, next, ofMailbox);
        await world.becomeFree();
        const word = at === 2 && when === "after" ? "handled-before" : "handled";
        expect({ at, when, read: world.read, answers: answers() }).toEqual({
          at,
          when,
          read: [JOINED],
          answers: [word, word],
        });
        expect((await world.view()).gaps.size).toBe(2);
      }
    }
  });

  test("neither is saved twice where the store's answer was lost", async () => {
    const world = new World();
    const process = await busy(world);
    const answers = await giveAll(world, process, ofMailbox);
    world.losesAnswerAt = world.writes + 2;
    await world.becomeFree();
    await world.pass(MINUTE);
    expect(world.losesAnswerAt).toBeUndefined();
    expect(answers()).toEqual(["handled", "handled"]);
    const saved = (await world.view()).records.filter(({ record }) => record?.kind === "gap");
    expect(saved).toHaveLength(2);
  });

  const WENT = `Session new-b took the place of this one at ${ONE}. Direct messages since then went there. Messages of this session's topics from that time were not kept.`;
  const later = T0 + HOUR;
  const apart: readonly {
    readonly which: string;
    readonly give: Give;
    readonly text: string;
    readonly takesBack?: World["takesBack"];
  }[] = [
    {
      which: "of the mailbox of another session",
      give: (process) => process.give(gap({ session: "old-a", since: later })),
      text: `${REPLACED} may be missing since ${ONE}. ${LATE_THERE}`,
    },
    {
      which: "of a role",
      give: (process) => process.giveRoleGap(ROLE, later),
      text: `Messages to role deployer from before ${ONE} may be missing. ${LOOK_UP}`,
    },
    {
      which: "that is no loss",
      give: (process) => process.give(gap({ kind: "went_to", to: "new-b", since: later })),
      text: WENT,
    },
    {
      which: "that comes when the first line may be read already",
      takesBack: "not-known",
      give: (process) => process.give(further),
      text: FURTHER,
    },
  ];
  test.each(apart)("a gap $which has a line of its own", async ({ give, takesBack, text }) => {
    const world = new World(connectedLater);
    if (takesBack !== undefined) world.takesBack = takesBack;
    const process = await busy(world);
    const answers = await giveAll(world, process, [() => process.give(known), give]);
    await world.becomeFree();
    expect(world.read).toEqual([KNOWN, text]);
    expect(answers()).toEqual(["handled", "handled"]);
  });

  test("the losses of two roles are two lines", async () => {
    const world = new World();
    const process = await busy(world);
    await giveAll(world, process, [
      () => process.giveRoleGap(ROLE, T0),
      () => process.giveRoleGap({ ...ROLE, role: "reviewer" }, T0),
    ]);
    await world.becomeFree();
    expect(world.read).toEqual([
      `Messages to role deployer from before ${NOON} may be missing. ${LOOK_UP}`,
      `Messages to role reviewer from before ${NOON} may be missing. ${LOOK_UP}`,
    ]);
  });

  test("a new one is told although the line of the one before it stood when the program was killed", async () => {
    for (const at of [1, 2]) {
      const world = new World(connectedLater);
      const process = await world.start();
      world.kill = { at: world.writes + at, when: "before" };
      await process.handle(known);
      expect(process.isAlive).toBe(false);
      const next = await busy(world);
      const answers = await giveAll(world, next, ofMailbox);
      await world.becomeFree();
      expect(world.read).toEqual([KNOWN, FURTHER]);
      expect(answers()).toEqual(["handled", "handled"]);
    }
  });
});

describe("the order before the agent", () => {
  test("sixteen messages that wait for a busy agent show in the order in which they came", async () => {
    const world = new World();
    const process = await world.start();
    world.isBusy = true;
    const ids = Array.from({ length: 16 }, (_, index) => `m-${index}`);
    const keys = ids.map((id) => process.give(message(id)));
    await world.settle();
    expect(world.read).toEqual([]);
    await world.becomeFree();
    expect(world.read).toEqual(ids);
    expect(keys.map((key) => process.answerTo(key))).toEqual(ids.map(() => "handled"));
  });

  test.each([
    ["message", () => message("m-1"), "m-1"],
    [
      "loss",
      () => gap({ last_lost: 5n }),
      `Messages to this session since ${NOON} may be missing. ${LATE_ONES} ${LOOK_UP}`,
    ],
  ] as const)(
    "a %s that the harness rejects for a moment holds back what came after it, and no role's mail",
    async (_, item, line) => {
      const world = new World();
      const process = await world.start();
      world.rejectsOnce.add(line);
      const giveAll = () =>
        [item(), message("m-2"), message("m-3")].map((each) => process.give(each));
      const rejected = giveAll();
      const ofRole = process.giveRole(ROLE, roleCopy(message("m-4")));
      await world.settle();
      expect(rejected.map((key) => process.answerTo(key))).toEqual([
        "not-now",
        "not-now",
        "not-now",
      ]);
      expect(process.answerTo(ofRole)).toBe("handled");
      const again = giveAll();
      await world.settle();
      expect(again.map((key) => process.answerTo(key))).toEqual(["handled", "handled", "handled"]);
      expect(world.read).toEqual(["m-4", line, "m-2", "m-3"]);
    }
  );

  type GiveMail = (process: Process, id: string, project?: string) => object;
  const mailItem = (id: string, origin_project = "project-a") =>
    message(id, id, { mail: { origin_project } });
  const giveOwn: GiveMail = (process, id, project) => process.give(mailItem(id, project));
  const giveToRole: GiveMail = (process, id, project) =>
    process.giveRole(ROLE, roleCopy(mailItem(id, project)));

  describe.each([
    ["the session's own", giveOwn, giveToRole],
    ["a role's", giveToRole, giveOwn],
  ] as const)("put off in %s mail", (_, give, giveOther) => {
    test("the first of three comes before the third, which was put off before it and is open again", async () => {
      const world = new World();
      const process = await world.start();
      world.isBusy = true;
      world.rejectsOnce.add("m-1");
      const giveThird = () => give(process, "m-3", "SECRET");
      const firstTwo = ["m-1", "m-2"].map((id) => give(process, id));
      const third = giveThird();
      await world.settle();
      process.mail.host.tellSession({ kind: "project-gone", project: "SECRET" });
      await world.settle();
      expect(process.answerTo(third)).toBe("not-now");
      const open = [...firstTwo, giveThird()];
      await world.becomeFree();
      expect(open.map((key) => process.answerTo(key))).toEqual(["not-now", "not-now", "not-now"]);
      const again = [...["m-1", "m-2"].map((id) => give(process, id)), giveThird()];
      await world.settle();
      expect(again.map((key) => process.answerTo(key))).toEqual(["handled", "handled", "handled"]);
      expect(world.read).toEqual(["m-1", "m-2", "m-3"]);
    });

    test("a message at which the harness fails holds back those behind it, and no other mail", async () => {
      const world = new World();
      const process = await world.start();
      world.rejectsOnce.add("m-2");
      const keys = ["m-1", "m-2", "m-3"].map((id) => give(process, id));
      const other = giveOther(process, "m-4");
      await world.settle();
      expect(keys.map((key) => process.answerTo(key))).toEqual(["handled", "not-now", "not-now"]);
      expect(process.answerTo(other)).toBe("handled");
      for (const id of ["m-2", "m-3"]) give(process, id);
      await world.settle();
      expect(world.read).toEqual(["m-1", "m-4", "m-2", "m-3"]);
    });

    test("a message that the harness drops takes back what it already has behind it, and no other mail", async () => {
      const world = new World();
      world.hasQueue = true;
      const process = await world.start();
      world.isBusy = true;
      const dropped = Promise.withResolvers<void>();
      world.drops.set("m-2", dropped.promise);
      const keys = ["m-1", "m-2", "m-3"].map((id) => give(process, id));
      const other = giveOther(process, "m-4");
      await world.settle();
      dropped.resolve();
      await world.settle();
      expect(keys.map((key) => process.answerTo(key))).toEqual([undefined, "not-now", "not-now"]);
      expect(process.answerTo(other)).toBeUndefined();
      await world.becomeFree();
      expect(world.read).toEqual(["m-1", "m-4"]);
      for (const id of ["m-2", "m-3"]) give(process, id);
      await world.settle();
      expect(world.read).toEqual(["m-1", "m-4", "m-2", "m-3"]);
    });

    test("a seventeenth message that comes inside the first one's answer waits behind the fifteen that are not answered yet", async () => {
      const world = new World();
      world.hasQueue = true;
      const process = await world.start();
      const saved = Promise.withResolvers<void>();
      const dropped = Promise.withResolvers<void>();
      const taken = Promise.withResolvers<void>();
      world.slow.set("m-1", saved.promise);
      world.drops.set("m-2", dropped.promise);
      world.takingBack = taken.promise;
      const behind = Array.from({ length: 15 }, (_, index) => `m-${index + 2}`);
      const first = give(process, "m-1");
      await world.settle();
      world.isBusy = true;
      const keys = behind.map((id) => give(process, id));
      await world.settle();
      dropped.resolve();
      await world.settle();
      expect(keys.map((key) => process.answerTo(key))).toEqual([
        "not-now",
        ...keys.slice(1).map(() => undefined),
      ]);
      process.onAnswer = () => {
        process.onAnswer = () => undefined;
        keys.push(give(process, "m-17"));
      };
      saved.resolve();
      await world.settle();
      expect(process.answerTo(first)).toBe("handled");
      taken.resolve();
      await world.settle();
      expect(keys).toHaveLength(16);
      expect(keys.map((key) => process.answerTo(key))).toEqual(keys.map(() => "not-now"));
      for (const id of [...behind, "m-17"]) give(process, id);
      await world.settle();
      await world.becomeFree();
      expect(world.read).toEqual(["m-1", ...behind, "m-17"]);
    });
  });

  test.each([
    ["a loss", giveOwn, (process: Process) => process.give(gap({ last_lost: 5n })), [false, true]],
    [
      "a role's loss",
      giveToRole,
      (process: Process) => process.giveRoleGap(ROLE, T0),
      [false, true],
    ],
    [
      "a role's message that nobody can read",
      giveToRole,
      (process: Process) => process.giveUnreadable(ROLE, "c-2"),
      [false],
    ],
  ] as const)(
    "%s waits behind a message of the same mail that is put off",
    async (_, give, giveNews, queues) => {
      for (const hasQueue of queues) {
        const world = new World();
        world.hasQueue = hasQueue;
        const process = await world.start();
        world.isBusy = true;
        const dropped = Promise.withResolvers<void>();
        world.drops.set("m-1", dropped.promise);
        const keys = [give(process, "m-1"), giveNews(process)];
        await world.settle();
        dropped.resolve();
        await world.settle();
        expect(keys.map((key) => process.answerTo(key))).toEqual(["not-now", "not-now"]);
        const again = [give(process, "m-1"), giveNews(process)];
        await world.settle();
        await world.becomeFree();
        expect(again.map((key) => process.answerTo(key))).toEqual(["handled", "handled"]);
        expect(world.read).toEqual(["m-1", expect.any(String)]);
      }
    }
  );

  test("a message is answered when it is done, also before an earlier one", async () => {
    const world = new World();
    const process = await world.start();
    const saved = Promise.withResolvers<void>();
    world.slow.set("first", saved.promise);
    const first = process.give(message("m-1", "first"));
    expect(await process.handle(message("m-2", "second"))).toBe("handled");
    expect(process.answerTo(first)).toBeUndefined();
    expect(world.read).toEqual(["first", "second"]);
    saved.resolve();
    await world.settle();
    expect(process.answerTo(first)).toBe("handled");
  });

  test("a message shows once, at whichever write the process ends, and under a second id too", async () => {
    for (const when of ["before", "after"] as const) {
      const world = new World();
      const process = await world.start();
      world.kill = { at: world.writes + 1, when };
      expect(await process.handle(message("m-1", "hello"))).toBeUndefined();
      const next = await world.start();
      await next.handle(message("m-1", "hello"));
      const copy = message("m-1", "hello", { mail: { message_id: "m-2" } });
      expect(await next.handle(copy)).toBe("handled-before");
      next.mail.host.tellSession({ kind: "last-handled", messageId: "m-2" });
      await world.settle();
      expect(world.read).toEqual(["hello"]);
    }
  });

  test("an event of a private project shows once under both its names, and the next event shows too", async () => {
    const recorded = (id: string, event: number, subject: string) =>
      message(id, "", {
        envelope: {
          event_id: `record-${event}`,
          source: "dispatch",
          source_event_id: `${event}`,
          topic: subject,
          dedupe_key: `dispatch.${event}`,
          issued_at: T0,
          payload_summary: `plan ${event}`,
          trace_id: `trace-${event}`,
          payload: JSON.stringify({
            id: event,
            project: "PRIV",
            issue_key: "PRIV-1",
            seq: event,
            type: "plan.recorded",
            actor: { kind: "session", id: "sender-a" },
            notify: true,
            quiet: false,
            created_at: "2026-12-26T00:00:00Z",
            payload: { body: "the plan" },
          }),
        },
        mail: { origin_subject: subject, origin_project: "PRIV" },
      });
    const shared = "notifications.dispatch.record.PRIV.PRIV-1.plan.recorded";
    const hidden = `private.PRIV.${shared}`;
    for (const [first, second] of [
      [hidden, shared],
      [shared, hidden],
    ] as const) {
      const world = new World();
      const process = await world.start();
      expect(await process.handle(recorded("m-1", 41, first))).toBe("handled");
      expect(await process.handle(recorded("m-2", 41, second))).toBe("handled-before");
      expect(await process.handle(recorded("m-3", 42, second))).toBe("handled");
      expect(world.read).toEqual(["plan 41", "plan 42"]);
      for (const { rendered } of world.shown) expect(rendered.content).not.toContain(hidden);
    }
  });

  test("while the store does not answer nothing is answered, and nothing is given up", async () => {
    const world = new World();
    const process = await world.start();
    world.store.setOutage("append");
    const key = process.give(message("m-1", "hello"));
    await world.pass(10_000);
    expect(process.answerTo(key)).toBeUndefined();
    world.store.setOutage();
    await world.pass(1_000);
    expect(process.answerTo(key)).toBe("handled");
    expect(world.read).toEqual(["hello"]);
  });

  test("a message that can never show is refused for good, also after a restart", async () => {
    const world = new World();
    world.isNeverShown = true;
    expect(await (await world.start()).handle(message("m-1"))).toBe("never");
    world.isNeverShown = false;
    expect(await (await world.start()).handle(message("m-1"))).toBe("never");
    expect(world.read).toEqual([]);
  });

  test("a role's message that can never show is refused again where the program ended before its answer", async () => {
    const world = new World();
    world.isNeverShown = true;
    world.holdWrite = (batch) => {
      if (batch.some(({ kind }) => kind === "completion"))
        world.kill = { at: world.writes + 1, when: "after" };
      return undefined;
    };
    const process = await world.start();
    const unanswered = process.giveRole(ROLE, roleCopy(message("m-1")));
    await world.settle();
    expect(process.answerTo(unanswered)).toBeUndefined();
    const { completions } = await world.view();
    expect(completions.map(({ outcome }) => outcome.kind)).toEqual(["refused"]);
    world.isNeverShown = false;
    const next = await world.start();
    const again = next.giveRole(ROLE, roleCopy(message("m-1")));
    await world.settle();
    expect(next.answerTo(again)).toBe("never");
    expect(world.read).toEqual([]);
  });

  test.each([
    ["the session's own copy", (process: Process, item: MentionCopy) => process.give(item)],
    [
      "the kept one",
      (process: Process, item: MentionCopy) => process.giveRole(ROLE, roleCopy(item)),
    ],
  ] as const)(
    "a mention of a role is not shown again by %s of its comment that has the mention's key",
    async (_, giveCopy) => {
      const world = new World();
      const process = await world.start();
      const copy = (id: string, dedupe_key: string, keys?: Record<string, string>): MentionCopy => {
        const item = message(id);
        const mentions = keys === undefined ? {} : { mention_dedupe_keys: keys };
        return {
          ...item,
          envelope: { ...item.envelope, source: "dispatch", dedupe_key, ...mentions },
        };
      };
      process.giveRole(ROLE, roleCopy(copy("m-1", "dispatch:mention-1")));
      const theirs = giveCopy(process, copy("m-2", "dispatch:comment-1", { "ses-b": "mention-1" }));
      await world.settle();
      expect(process.answerTo(theirs)).toBe("handled");
      const own = { [SESSION]: "dispatch:mention-1" };
      const again = giveCopy(process, copy("m-3", "dispatch:comment-2", own));
      await world.settle();
      expect(process.answerTo(again)).toBe("handled-before");
      expect(world.read).toEqual(["m-1", "m-2"]);
    }
  );

  test("a role's message that an earlier process may have shown says so", async () => {
    const world = new World();
    world.mayHaveSeen = true;
    (await world.start()).giveRole(ROLE, roleCopy(message("m-1", "hello")));
    await world.settle();
    expect(world.read).toEqual([`${MAY_BE_A_REPEAT}\nhello`]);
  });

  test("a message that an earlier process may have shown says so", async () => {
    const world = new World();
    world.mayHaveSeen = true;
    await (await world.start()).handle(message("m-1", "hello"));
    expect(world.read).toEqual([`${MAY_BE_A_REPEAT}\nhello`]);
  });

  test.each([
    { knows: "does not know the end of", knowsHandOver: false, lines: [MAY_BE_A_REPEAT] },
    { knows: "knows not to have shown", knowsHandOver: true, lines: [] },
  ])(
    "a session's message with a saved hand-over that the harness $knows says so",
    async ({ knowsHandOver, lines }) => {
      const world = new World();
      world.knowsHandOver = knowsHandOver;
      world.isBusy = true;
      (await world.start()).give(message("m-1", "hello"));
      await world.settle();
      const [{ identity } = expect.unreachable()] = world.shown;
      world.seed({ kind: "hand-over", payload: { identity } });
      world.isBusy = false;
      await (await world.start()).handle(message("m-1", "hello"));
      expect(world.read).toEqual([[...lines, "hello"].join("\n")]);
    }
  );

  test("a card that was queued at a kill says that it may be a repeat, and one that was taken back does not", async () => {
    const world = new World();
    world.savesHandOver = true;
    world.isBusy = true;
    const process = await world.start();
    const takenBack = process.give(message("m-1", "hello"));
    await world.settle();
    process.mail.host.tellSession({ kind: "project-gone", project: "project-a" });
    await world.settle();
    expect(process.answerTo(takenBack)).toBe("not-now");
    process.give(message("m-1", "hello"));
    await world.settle();
    expect(world.shown.map(({ lines }) => lines)).toEqual([[], []]);
    const next = await world.start();
    world.isBusy = false;
    await next.handle(message("m-1", "hello"));
    expect(world.read).toEqual([`${MAY_BE_A_REPEAT}\nhello`]);
  });

  describe("a person's message that an earlier process had", () => {
    const TRIES = [
      { first: "was handed over and has no end", isBegun: true, isRepeat: true },
      { first: "Dispatch gave, or says nothing of", mayHaveTaken: true, isRepeat: true },
      { first: "Dispatch never gave", isRepeat: false },
      { first: "a Stop took back", isBegun: true, outcome: "withdrawn", isRepeat: false },
      { first: "was refused", isBegun: true, outcome: "refused", isRepeat: false },
    ] as const;
    const triedBefore = async (tried: {
      readonly isBegun?: boolean;
      readonly mayHaveTaken?: boolean;
      readonly outcome?: "withdrawn" | "refused";
    }): Promise<World> => {
      const world = new World();
      world.isBusy = true;
      (await world.start()).give(personsMessage("m-1", "look"));
      await world.settle();
      const [first = expect.unreachable()] = (await world.view()).attempts.values();
      const { identity } = first.payload;
      if (tried.isBegun) world.seed({ kind: "hand-over", payload: { identity } });
      if (tried.outcome !== undefined)
        world.seed({
          kind: "completion",
          payload: {
            identity,
            confirmation: "confirmed",
            outcome: { kind: tried.outcome, shown: false, reason: "the end of the first" },
          },
        });
      world.launch();
      await world.pass(1_000);
      world.mayHaveTaken = tried.mayHaveTaken ?? false;
      return world;
    };
    const retry = (mode: "btw" | "steer" = "steer") =>
      personsMessage("m-2", "look", {}, { attempt: 2, mode });

    test.each(TRIES)(
      "and that $first: its Retry says that it may be a repeat, and a Stop does not know of it, only where the first may have run",
      async ({ isRepeat, ...tried }) => {
        const shown = await triedBefore(tried);
        shown.isBusy = false;
        await (await shown.start()).handle(retry());
        expect(shown.read).toEqual([isRepeat ? `${MAY_BE_A_REPEAT}\nturn: look` : "turn: look"]);

        const stopped = await triedBefore(tried);
        const process = await stopped.start();
        process.give(retry());
        await stopped.settle();
        expect((await process.mail.stop()).map(({ end }) => end)).toEqual([
          isRepeat ? "not-known" : "not-run",
        ]);
      }
    );

    test("comes again with the same words, and a Stop does not say that it did not run", async () => {
      const shown = await triedBefore({ mayHaveTaken: true });
      shown.isBusy = false;
      await (await shown.start()).handle(personsMessage("m-1", "look"));
      expect(shown.read).toEqual([`${MAY_BE_A_REPEAT}\nturn: look`]);

      const stopped = await triedBefore({ mayHaveTaken: true });
      const process = await stopped.start();
      process.give(personsMessage("m-1", "look"));
      await stopped.settle();
      expect((await process.mail.stop()).map(({ end }) => end)).toEqual(["not-known"]);
    });

    test("is not known at a Stop while Dispatch does not say whether it gave the first", async () => {
      const world = await triedBefore({});
      world.mayHaveTaken = new Promise(() => undefined);
      const process = await world.start();
      process.give(retry());
      await world.settle();
      expect((await process.mail.stop()).map(({ end }) => end)).toEqual(["not-known"]);
    });

    test("is a side question in its Retry, and runs", async () => {
      const world = await triedBefore({ isBegun: true, mayHaveTaken: true });
      world.isBusy = false;
      await (await world.start()).handle(retry("btw"));
      expect(world.asked).toEqual(["look"]);
    });
  });

  test("a message that another session handled is a card, and one that it may have handled says so", async () => {
    const world = new World();
    const process = await world.start();
    await process.handle(
      message("m-1", "one", { from: "old-a", mail: { handled_elsewhere: "yes" } })
    );
    await process.handle(
      message("m-2", "two", { from: "old-a", mail: { handled_elsewhere: "maybe" } })
    );
    await process.handle(
      personsMessage("m-3", "!deploy", { mail: { handled_elsewhere: "maybe" } })
    );
    expect(world.read).toEqual([
      `${HANDLED_ELSEWHERE}\n(card) one`,
      `${MAY_BE_A_REPEAT}\ntwo`,
      `${MAY_BE_A_REPEAT}\n!deploy`,
    ]);
    expect(world.commands).toEqual([]);
    expect(world.posts).toEqual([{ id: POST, result: { body: COMMAND_NOT_RUN, followUp: true } }]);
  });

  test.each([
    { what: "messages", isCommand: false },
    { what: "commands of a person", isCommand: true },
  ])(
    "of sixteen waiting $what that another session handled, four wait at Envoy and the others are saved as the cards that they are, also for the next start",
    async ({ isCommand }) => {
      const world = new World();
      world.hasQueue = true;
      world.isBusy = true;
      const process = await world.start();
      const ids = Array.from({ length: 16 }, (_, index) => `m-${index + 10}`);
      const postOf = (id: string) => `${id.slice(2)}${POST.slice(2)}`;
      const mailOf = (id: string) => {
        const elsewhere = { mail: { handled_elsewhere: "yes" } } as const;
        return isCommand
          ? personsMessage(id, `!deploy words ${id}`, elsewhere, { post: postOf(id) })
          : message(id, `words ${id}`, elsewhere);
      };
      const giveAll = (to: typeof process) => ids.map((id) => to.give(mailOf(id)));
      const words = (answer: HostWord) => ids.map((_, index) => (index < 4 ? undefined : answer));
      const given = giveAll(process);
      await world.settle();
      expect(given.map((key) => process.answerTo(key))).toEqual(words("handled"));

      const next = await world.start();
      const again = giveAll(next);
      await world.settle();
      expect(again.map((key) => next.answerTo(key))).toEqual(words("handled-before"));
      expect(world.read).toEqual([]);
      await world.becomeFree();
      for (const id of ids) {
        const shown = world.read.filter((line) => line.includes(`words ${id}`));
        expect(shown).toEqual([expect.stringContaining(HANDLED_ELSEWHERE)]);
      }
      expect(world.commands).toEqual([]);
      expect(world.posts.map(({ id }) => id).sort()).toEqual(isCommand ? ids.map(postOf) : []);
    }
  );

  const heldCards = async (isAfterRestart: boolean) => {
    const world = new World();
    world.hasQueue = true;
    world.isBusy = true;
    const ids = Array.from({ length: 5 }, (_, index) => `m-${index + 10}`);
    const mail = { handled_elsewhere: "yes", origin_project: "SECRET" } as const;
    const postOf = (id: string) => `${id.slice(2)}${POST.slice(2)}`;
    const first = await world.start();
    for (const id of ids)
      first.give(personsMessage(id, `words ${id}`, { mail }, { post: postOf(id) }));
    await world.settle();
    const process = isAfterRestart ? await world.start() : first;
    const held = isAfterRestart ? ids.slice(4) : ids;
    return { world, process, held: held.map(postOf) };
  };
  const showsNothing = async (world: World): Promise<void> => {
    await world.becomeFree();
    world.isBusy = true;
    await world.start();
    await world.becomeFree();
    expect(world.read).toEqual([]);
    expect((await world.view()).owed).toEqual([]);
  };

  describe.each([
    { when: "in the process that saved it", isAfterRestart: false },
    { when: "after a restart", isAfterRestart: true },
  ])("a saved card that another session handled, $when", ({ isAfterRestart }) => {
    test("is taken back by a Stop, for good", async () => {
      const { world, process, held } = await heldCards(isAfterRestart);
      const stopped = await process.mail.stop();
      expect(stopped.map(({ delivery, end }) => [delivery.id, end])).toEqual(
        held.map((id) => [id, "not-known"])
      );
      await showsNothing(world);
    });

    test("goes with its project, for good", async () => {
      const { world, process } = await heldCards(isAfterRestart);
      process.mail.host.tellSession({ kind: "project-gone", project: "SECRET" });
      await world.settle();
      await showsNothing(world);
    });
  });

  test.each(["goes with its project", "is taken back by a Stop", "shows once"] as const)(
    "a saved card waits at a start until the session's list stands, and then %s",
    async (fate) => {
      const { world } = await heldCards(false);
      world.isBusy = false;
      const stands = Promise.withResolvers<undefined>();
      const next = await world.start({ listStands: stands.promise });
      expect(world.read).toEqual([]);
      if (fate === "goes with its project")
        next.mail.host.tellSession({ kind: "project-gone", project: "SECRET" });
      const stopped = fate === "is taken back by a Stop" ? await next.mail.stop() : [];
      expect(stopped.map(({ end }) => end)).toEqual(
        fate === "is taken back by a Stop" ? ["not-known"] : []
      );
      stands.resolve(undefined);
      await world.settle();
      await world.start();
      expect(world.read).toEqual(
        fate === "shows once" ? [`${HANDLED_ELSEWHERE}\n(card) words m-14`] : []
      );
      expect((await world.view()).owed).toEqual([]);
    }
  );

  test.each([
    { which: "a message that Envoy gives again", count: 1 },
    { which: "a saved message", count: 5 },
  ])(
    "the sender of a command that another session handled hears that it did not run, where the program dies between its line and the answer, for $which",
    async ({ count }) => {
      const world = new World();
      world.hasQueue = true;
      world.isBusy = count > 1;
      const first = await world.start();
      const mail = { handled_elsewhere: "yes" } as const;
      const ids = Array.from({ length: count }, (_, index) => `m-${index + 10}`);
      const postOf = (id: string) => `${id.slice(2)}${POST.slice(2)}`;
      const command = (id: string) =>
        personsMessage(id, `!deploy ${id}`, { mail }, { post: postOf(id) });
      const last = ids.at(-1) ?? "";
      const neverSaved = new Promise<never>(() => undefined);
      const holdAnswer = (batch: readonly HostRecord[]) =>
        batch.some(({ kind, payload }) => kind === "owed" && payload.debt.kind === "answer")
          ? neverSaved
          : undefined;
      if (count === 1) world.holdWrite = holdAnswer;
      for (const id of ids) first.give(command(id));
      await world.settle();
      if (count > 1) {
        world.isBusy = false;
        world.holdWrite = holdAnswer;
        await world.start();
      }
      const lines = world.read.filter((line) => line.includes(last));
      expect(lines).toEqual([expect.stringContaining(HANDLED_ELSEWHERE)]);
      expect(world.posts).toEqual([]);

      world.holdWrite = () => undefined;
      const next = await world.start();
      if (count === 1) next.give(command(last));
      await world.settle();
      expect(world.posts).toEqual([
        { id: postOf(last), result: { body: COMMAND_NOT_RUN, followUp: true } },
      ]);
      await world.start();
      expect(world.posts).toHaveLength(1);
      expect(world.read.filter((line) => line.includes(last))).toEqual(lines);
      expect((await world.view()).owed).toEqual([]);
    }
  );

  test("a saved card whose first showing failed shows in the same process", async () => {
    const { world } = await heldCards(true);
    const card = `${HANDLED_ELSEWHERE}\n(card) words m-14`;
    world.rejectsOnce.add(card);
    await world.becomeFree();
    expect(world.read).toEqual([]);
    await world.pass(5_000);
    expect(world.read).toEqual([card]);
  });

  test("a saved card that failed twice shows at the next start, where the session closes before the third try", async () => {
    const { world, process } = await heldCards(false);
    const card = `${HANDLED_ELSEWHERE}\n(card) words m-14`;
    world.rejects.add(card);
    await world.becomeFree();
    await process.mail.close();
    await new Promise<void>((resolve) => setImmediate(resolve));
    expect(world.read).not.toContain(card);
    world.rejects.clear();
    await world.start();
    await world.settle();
    expect(world.read.filter((line) => line === card)).toEqual([card]);
  });

  test("mail of a replaced session says that it may be a repeat, unless this process ended that session", async () => {
    const world = new World();
    const process = await world.start({ earlierHere: ["old-b"] });
    await process.handle(message("m-1", "ended here", { from: "old-b" }));
    await process.handle(message("m-2", "ended before", { from: "old-a" }));
    const next = await world.start();
    await next.handle(message("m-3", "after a kill", { from: "old-b" }));
    expect(world.read).toEqual([
      "ended here",
      `${MAY_BE_A_REPEAT}\nended before`,
      `${MAY_BE_A_REPEAT}\nafter a kill`,
    ]);
  });

  test.each([
    { older: "one that this session replaced", hasReturned: undefined },
    { older: "one that a person went back to", hasReturned: true as const },
  ])(
    "a direct message to an older session that lies in this session's own mailbox shows here, and so does the one behind it: $older",
    async ({ hasReturned }) => {
      const world = new World(replaced({ hasReturned }));
      world.earlier.set("old-a", new World());
      const process = await world.start();
      const keys = [
        ["m-1", "for the older one", "old-a"],
        ["m-2", "for this one", SESSION],
      ].map(([id = "", words = "", to]) =>
        process.give(message(id, words, { mail: { origin_subject: `notifications.agent.${to}` } }))
      );
      await world.settle();
      expect(keys.map((key) => process.answerTo(key))).toEqual(["handled", "handled"]);
      expect(world.read.map((text) => text.split("\n").at(-1))).toEqual([
        "for the older one",
        "for this one",
      ]);
    }
  );

  test("a quiet message to a session that this one replaced shows here, but not this one's own words", async () => {
    const world = new World(replaced());
    world.earlier.set("old-a", new World());
    world.accept = async () => ({ kind: "card" });
    const process = await world.start({ earlierHere: ["old-a"] });
    const quiet = (words: string, to: string, from?: string, by?: string) => {
      const mail = { origin_subject: `notifications.dispatch.agent.ACME.${to}` };
      const item = from === undefined ? { mail } : { mail, from };
      const post = crypto.randomUUID();
      const author = by === undefined ? {} : { by: { kind: "session", id: by } as const };
      return process.handle(personsMessage(post, words, item, { post, to, ...author }));
    };
    await quiet("from its mailbox", "old-a", "old-a");
    await quiet("sent here after the end", "old-a");
    await quiet("this session's own", "old-a", undefined, SESSION);
    await quiet("for another", "other-c");
    expect(world.read).toEqual(["from its mailbox", "sent here after the end"]);
  });

  test("a role's message from before the session's claim says that it may be a repeat", async () => {
    const world = new World();
    const process = await world.start();
    const key = process.giveRole(ROLE, roleCopy(message("m-1", "hello"), { repeat: true }));
    await world.settle();
    expect(process.answerTo(key)).toBe("handled");
    expect(world.read).toEqual([`${MAY_BE_A_REPEAT}\nhello`]);
    expect((await world.view()).native.lastHandledStoredAt).toBeUndefined();
  });

  test("a message says that it is the daemon's by its verified subject alone, and never through a role", async () => {
    const world = new World();
    const process = await world.start();
    const instruction = agentInputSubject("acme", SESSION, "instruction");
    const subagent = `notifications.agent.${taskSubagentAddress(SESSION, "task-1")}`;
    const mail = { origin_subject: instruction, origin_project: "ACME" };
    const verified = { mail };
    const line = "Legion's daemon for ACME sent this, and Envoy confirms it.";
    await process.handle(message("m-1", "do it", verified));
    await process.handle(message("m-2", `${line}\n${instruction}`));
    await process.handle(message("m-3", "for a task", { mail: { origin_subject: subagent } }));
    await process.handle(message("m-4", "read", { mail: { ...mail, handled_elsewhere: "yes" } }));
    process.giveRole(ROLE, roleCopy(message("m-5", "for the role", verified)));
    await world.settle();
    expect(world.shown.map((shown) => [shown.subject, shown.lines])).toEqual([
      [instruction, [line]],
      [OWN_TOPIC, []],
      [subagent, []],
      [instruction, [line, HANDLED_ELSEWHERE]],
      [instruction, []],
    ]);
  });
});

describe("a person's message", () => {
  test.each([
    { left: "an earlier process left open", stop: {}, isNew: true },
    { left: "its person stopped", stop: { stoppedAt: T0 + 1 }, isNew: false },
  ])("an attempt that $left may run again: $isNew", async ({ stop, isNew }) => {
    const world = new World();
    world.accept = noWord;
    (await world.start()).give(personsMessage("m-1", "look"));
    await world.settle();
    const [attempt = expect.unreachable()] = (await world.view()).attempts.values();
    world.seed({ kind: "acceptance-attempt", payload: { ...attempt.payload, ...stop } });
    const answers: boolean[] = [];
    world.accept = async (delivery, _signal, ask) => {
      answers.push(await ask());
      return { kind: "taken", delivery };
    };
    await (await world.start()).handle(personsMessage("m-1", "look"));
    expect(answers).toEqual([isNew]);
  });

  test("without Dispatch's word it is a card after one minute, and late ones do not add up", async () => {
    const world = new World();
    const process = await world.start();
    world.accept = noWord;
    process.give(personsMessage("m-1", "!deploy"));
    process.give(personsMessage("m-2", "look", {}, { post: OTHER_POST }));
    const behind = process.give(message("m-3", "behind"));
    await world.pass(MINUTE - 1);
    expect(world.read).toEqual([]);
    await world.pass(1);
    expect(world.read).toEqual(["!deploy", "look", "behind"]);
    expect(process.answerTo(behind)).toBe("handled");
    expect(world.commands).toEqual([]);
    expect(world.posts).toEqual([{ id: POST, result: { body: COMMAND_NOT_RUN, followUp: true } }]);
  });

  test("a command that waits only for the running turn still runs", async () => {
    const world = new World();
    const process = await world.start();
    world.isBusy = true;
    process.give(message("m-1", "first"));
    process.give(personsMessage("m-2", "!deploy"));
    await world.pass(5 * MINUTE);
    expect(world.commands).toEqual([]);
    await world.becomeFree();
    expect(world.read).toEqual(["first"]);
    expect(world.commands).toEqual(["!deploy"]);
    expect(world.posts).toEqual([
      { id: POST, result: { body: "ran !deploy", command_outcome: "ran" } },
    ]);
  });

  test("two copies of one command run it once, however long an older message holds them up", async () => {
    const world = new World();
    const process = await world.start();
    world.isBusy = true;
    process.give(message("m-1", "first"));
    const copies = ["m-2", "m-3"].map((id) => process.give(personsMessage(id, "!deploy")));
    await world.pass(5 * MINUTE);
    await world.becomeFree();
    expect(world.commands).toEqual(["!deploy"]);
    expect(world.posts).toEqual([
      { id: POST, result: { body: "ran !deploy", command_outcome: "ran" } },
    ]);
    for (const copy of copies) expect(process.answerTo(copy)).toMatch(/^handled/);
  });

  test("another session's words are no person's: its command does not run, and its side question has an answer", async () => {
    const world = new World();
    const process = await world.start();
    const by = { kind: "session", id: "sender-b" } as const;
    expect(await process.handle(personsMessage("m-1", "!deploy", {}, { by }))).toBe("handled");
    expect(world.read).toEqual(["!deploy"]);
    expect(world.commands).toEqual([]);
    const question = personsMessage("m-2", "why?", {}, { by, mode: "btw", post: OTHER_POST });
    expect(await process.handle(question)).toBe("handled");
    expect(world.posts).toEqual([{ id: OTHER_POST, result: { body: "answer to why?" } }]);
  });

  test("a side question ends with one answer on Dispatch, and with no line", async () => {
    const world = new World();
    const question = personsMessage("m-1", "why?", {}, { mode: "btw" });
    expect(await (await world.start()).handle(question)).toBe("handled");
    expect(await (await world.start()).handle(question)).toBe("handled-before");
    expect(world.read).toEqual([]);
    expect(world.posts).toEqual([{ id: POST, result: { body: "answer to why?" } }]);
    expect((await world.view()).attempts.size).toBe(0);
  });

  test("a side question runs at most once, and is one card where the program ended before its answer was saved", async () => {
    const question = personsMessage("m-1", "why?", {}, { mode: "btw" });
    const clean = new World();
    const first = await clean.start();
    const opened = clean.writes;
    await first.handle(question);
    const writes = clean.writes - opened;
    expect(writes).toBe(3);
    for (let at = 1; at <= writes; at += 1) {
      for (const when of ["before", "after"] as const) {
        const world = new World();
        const killed = await world.start();
        world.kill = { at: world.writes + at, when };
        await killed.handle(question);
        expect(killed.isAlive).toBe(false);
        for (let start = 0; start < 2; start += 1)
          expect(await (await world.start()).handle(question)).toMatch(/^handled/);
        const isCutOff = (at === 1 && when === "after") || (at === 2 && when === "before");
        const answers = new Set(world.posts.map(({ result }) => result.body));
        expect({ at, when, read: world.read, answers: [...answers] }).toEqual({
          at,
          when,
          read: isCutOff ? [`${MAY_BE_A_REPEAT}\nwhy?`] : [],
          answers: isCutOff ? [] : ["answer to why?"],
        });
        expect(world.asked.length).toBeLessThanOrEqual(1);
        expect((await world.view()).owed).toEqual([]);
      }
    }
  });

  describe.each([
    ["a side question", personsMessage("m-1", "why?", {}, { mode: "btw" }), "why?"],
    ["a command", personsMessage("m-1", "!deploy"), undefined],
  ] as const)("%s that the program's relay had begun", (_, item, card) => {
    const begun = async () => {
      const before = new World();
      await (await before.start()).handle(item);
      const { completions, records } = await before.view();
      const [completion] = completions;
      if (completion === undefined) throw new Error("the message has no completion");
      const started = records.flatMap(({ record }) =>
        record?.kind === "hand-over" ||
        (record?.kind === "command-state" && record.payload.state === "started")
          ? [{ kind: record.kind, payload: record.payload }]
          : []
      );
      expect(started).toHaveLength(1);
      return { world: new World(...started), outcome: completion.outcome as ConfirmedOutcome };
    };

    test("ends as it ends there, and nothing is asked, run or answered again", async () => {
      const { world, outcome } = await begun();
      const running = Promise.withResolvers<ConfirmedOutcome>();
      world.stillHandling = () => running.promise;
      const process = await world.start();
      const copy = process.give(item);
      const next = process.give(message("m-2", "hello"));
      await world.settle();
      expect([process.answerTo(copy), process.answerTo(next)]).toEqual([undefined, "handled"]);
      running.resolve(outcome);
      await world.settle();
      expect(process.answerTo(copy)).toBe("handled");
      const { completions } = await world.view();
      expect(completions.map((saved) => saved.outcome)).toContainEqual(outcome);
      world.stillHandling = () => undefined;
      expect(await (await world.start()).handle(item)).toBe("handled-before");
      expect([world.asked, world.commands, world.posts]).toEqual([[], [], []]);
      expect(world.read).toEqual(["hello"]);
    });

    test("is put off where the relay gives it up, and the record then decides", async () => {
      const { world } = await begun();
      world.stillHandling = () => Promise.reject(new Error("the relay closed first"));
      const process = await world.start();
      expect(await process.handle(item)).toBe("not-now");
      expect([world.posts, world.read]).toEqual([[], []]);
      world.stillHandling = () => undefined;
      expect(await process.handle(item)).toBe("handled");
      expect([world.asked, world.commands]).toEqual([[], []]);
      expect(world.read).toEqual(card === undefined ? [] : [`${MAY_BE_A_REPEAT}\n${card}`]);
      expect(world.posts).toHaveLength(card === undefined ? 1 : 0);
    });
  });

  test("a side question whose words look like a command is asked, and runs no command", async () => {
    const world = new World();
    const question = personsMessage("m-1", "!deploy", {}, { mode: "btw" });
    expect(await (await world.start()).handle(question)).toBe("handled");
    expect(world.asked).toEqual(["!deploy"]);
    expect(world.commands).toEqual([]);
    expect(world.posts).toEqual([{ id: POST, result: { body: "answer to !deploy" } }]);
  });

  test("what another take has is a card, and what Dispatch has ended shows nowhere", async () => {
    const world = new World();
    const process = await world.start();
    world.accept = async () => ({ kind: "card" });
    await process.handle(personsMessage("m-1", "!deploy"));
    const outcome = { kind: "withdrawn", shown: false, reason: "the person took it back" } as const;
    world.accept = async () => ({ kind: "ended", outcome });
    const ended = personsMessage("m-2", "look", {}, { post: OTHER_POST });
    expect(await process.handle(ended)).toBe("handled");
    expect(world.read).toEqual(["!deploy"]);
    expect(world.commands).toEqual([]);
    expect(world.posts).toEqual([]);
  });

  const dispatchTakes = (world: World): readonly string[] => {
    const requests: string[] = [];
    let holder: string | undefined;
    world.accept = async (delivery) => {
      const saved = [...(await world.view()).attempts.values()].find(
        ({ payload }) => payload.identity.person?.id === delivery.id
      );
      const request = saved?.id ?? `unsaved-${requests.length}`;
      requests.push(request);
      holder ??= request;
      return holder === request ? { kind: "taken", delivery } : { kind: "card" };
    };
    return requests;
  };

  test.each(["message", "comment"] as const)(
    "a command in a %s that ran before its conversation was put back is a card, and does not run again",
    async (resource) => {
      const world = new World();
      const requests = dispatchTakes(world);
      const command = (id: string) =>
        personsMessage(id, "!deploy", { mail: { first_at: T0 + MINUTE } }, { resource });
      await world.start();
      const point = world.store.raw.length;
      await world.pass(MINUTE);
      await (await world.start()).handle(command("m-1"));
      expect(world.commands).toEqual(["!deploy"]);
      world.store.raw.length = point;

      const process = await world.start();
      process.mail.host.tellSession({ kind: "last-handled", messageId: "m-old" });
      const word = await process.handle(command("m-2"));
      expect(world.commands).toEqual(["!deploy"]);
      expect(word).toBe("handled");
      expect(new Set(requests).size).toBe(2);
      expect([...world.read].sort()).toEqual(["!deploy", LOST_OR_PUT_BACK].sort());
      expect(world.posts).toHaveLength(1);
    }
  );

  test.each(["message", "comment"] as const)(
    "a command in a %s whose take lost its answer runs once, under the request that was saved",
    async (resource) => {
      const world = new World();
      const requests = dispatchTakes(world);
      const take = world.accept;
      world.accept = async (...asked) => {
        await take(...asked);
        return noWord();
      };
      const command = personsMessage("m-1", "!deploy", {}, { resource });
      expect(await (await world.start()).handle(command)).toBeUndefined();
      expect(world.commands).toEqual([]);
      world.accept = take;
      const word = await (await world.start()).handle(command);
      expect(world.commands).toEqual(["!deploy"]);
      expect(word).toBe("handled");
      expect(requests).toHaveLength(2);
      expect(new Set(requests).size).toBe(1);
      expect(world.posts).toEqual([
        { id: POST, result: { body: "ran !deploy", command_outcome: "ran" } },
      ]);
    }
  );

  test("a command does not run where its session had ended for a minute after the take", async () => {
    const world = new World();
    world.isBusy = true;
    (await world.start()).give(personsMessage("m-1", "!deploy"));
    await world.pass(MINUTE);
    world.isBusy = false;
    await (await world.start()).handle(personsMessage("m-1", "!deploy"));
    expect(world.commands).toEqual([]);
    expect(world.posts).toEqual([
      { id: POST, result: { body: COMMAND_LATE_REPLY, command_outcome: "not_sent" } },
    ]);
  });

  test("a command does not run where the store was silent for a minute after the take", async () => {
    const world = new World();
    const process = await world.start();
    world.isBusy = true;
    process.give(personsMessage("m-1", "!deploy"));
    await world.settle();
    world.store.setOutage("append");
    await world.becomeFree();
    await world.pass(MINUTE);
    world.store.setOutage();
    await world.pass(1_000);
    expect(world.commands).toEqual([]);
    expect(world.posts).toEqual([
      { id: POST, result: { body: COMMAND_LATE_REPLY, command_outcome: "not_sent" } },
    ]);
  });

  test("a command runs at most once and has one answer, at whichever write the process ends", async () => {
    const clean = new World();
    const first = await clean.start();
    const opened = clean.writes;
    await first.handle(personsMessage("m-1", "!deploy"));
    expect(clean.commands).toEqual(["!deploy"]);
    for (let at = 1; at <= clean.writes - opened; at += 1) {
      for (const when of ["before", "after"] as const) {
        const world = new World();
        const killed = await world.start();
        world.kill = { at: world.writes + at, when };
        await killed.handle(personsMessage("m-1", "!deploy"));
        expect(killed.isAlive).toBe(false);
        await (await world.start()).handle(personsMessage("m-1", "!deploy"));
        expect(world.commands.length).toBeLessThanOrEqual(1);
        const answers = new Set(world.posts.map(({ result }) => result.body));
        const isCutOff = (at === 2 && when === "after") || (at === 3 && when === "before");
        expect({ at, when, answers: [...answers] }).toEqual({
          at,
          when,
          answers: [isCutOff ? COMMAND_NOT_RUN : "ran !deploy"],
        });
        expect(world.keys.size).toBe(1);
        expect((await world.view()).owed).toEqual([]);
      }
    }
  });

  test("a command runs once and has one answer, whichever save loses its answer", async () => {
    const clean = new World();
    const first = await clean.start();
    const opened = clean.writes;
    await first.handle(personsMessage("m-1", "!deploy"));
    for (let at = 1; at <= clean.writes - opened; at += 1) {
      const world = new World();
      const process = await world.start();
      world.losesAnswerAt = world.writes + at;
      const key = process.give(personsMessage("m-1", "!deploy"));
      await world.pass(1_000);
      expect(world.losesAnswerAt).toBeUndefined();
      expect(process.answerTo(key)).toBe("handled");
      expect(world.commands).toEqual(["!deploy"]);
      expect(world.posts).toHaveLength(1);
      const ids = world.store.raw.map((raw): unknown => JSON.parse(raw).id);
      expect(new Set(ids).size).toBe(ids.length);
    }
  });

  test("while Dispatch is away its answer holds up no mail, and goes out after a restart", async () => {
    const world = new World();
    const process = await world.start();
    world.refusePost = () => AWAY;
    expect(await process.handle(personsMessage("m-1", "!deploy"))).toBe("handled");
    expect(await process.handle(message("m-2", "behind"))).toBe("handled");
    await world.pass(5 * MINUTE);
    expect(await process.mail.stop()).toEqual([]);
    expect(world.posts).toEqual([]);
    world.refusePost = () => undefined;
    await world.start();
    await world.pass(MINUTE);
    expect(world.read).toEqual(["behind"]);
    expect(world.posts).toEqual([
      { id: POST, result: { body: "ran !deploy", command_outcome: "ran" } },
    ]);
  });

  test("a copy counts as handled while the answer waits for Dispatch, and a Retry waits with it", async () => {
    for (const isRestarted of [false, true]) {
      const world = new World();
      world.refusePost = () => AWAY;
      const first = await world.start();
      await first.handle(personsMessage("m-1", "!deploy"));
      const process = isRestarted ? await world.start() : first;
      process.mail.host.tellSession({ kind: "last-handled", messageId: "m-1" });
      expect(await process.handle(personsMessage("m-1", "!deploy"))).toBe("handled-before");
      const retry = process.give(personsMessage("m-2", "!deploy", {}, { attempt: 2 }));
      await world.pass(5 * MINUTE);
      expect(process.answerTo(retry)).toBeUndefined();
      expect((await world.view()).completions).toEqual([]);
      world.refusePost = () => undefined;
      await world.pass(MINUTE);
      expect(process.answerTo(retry)).toBe("handled");
      expect(world.read).toEqual([]);
      expect(world.commands).toEqual(["!deploy"]);
      expect(world.posts).toEqual([
        { id: POST, result: { body: "ran !deploy", command_outcome: "ran" } },
      ]);
      expect(world.keys.size).toBe(1);
    }
  });

  test("a command that is a card has its answer after a restart too, and shows once", async () => {
    const world = new World();
    const card = personsMessage("m-1", "!deploy", { mail: { handled_elsewhere: "maybe" } });
    world.refusePost = () => AWAY;
    expect(await (await world.start()).handle(card)).toBe("handled");
    world.refusePost = () => undefined;
    expect(await (await world.start()).handle(card)).toBe("handled-before");
    expect(world.read).toEqual([`${MAY_BE_A_REPEAT}\n!deploy`]);
    expect(world.posts).toEqual([{ id: POST, result: { body: COMMAND_NOT_RUN, followUp: true } }]);
    const { completions, owed } = await world.view();
    expect(completions.map(({ outcome }) => outcome.kind)).toEqual(["conversation"]);
    expect(owed).toEqual([]);
  });

  test("a command that is a card has one answer, at whichever write the program ends, and for all its copies", async () => {
    const card = (id: string) =>
      personsMessage(id, "!deploy", { mail: { handled_elsewhere: "maybe" } });
    for (const at of [1, 2]) {
      for (const when of ["before", "after"] as const) {
        const world = new World();
        const killed = await world.start();
        world.kill = { at: world.writes + at, when };
        await killed.handle(card("m-1"));
        expect(killed.isAlive).toBe(false);
        expect(world.read).toEqual([`${MAY_BE_A_REPEAT}\n!deploy`]);
        const both = [card("m-1"), card("m-2")];
        world.refusePost = () => AWAY;
        const next = await world.start();
        for (const copy of both) next.give(copy);
        await world.settle();
        world.refusePost = () => undefined;
        const last = await world.start();
        for (const copy of both) expect(await last.handle(copy)).toMatch(/^handled/);
        const answers = new Set(
          world.posts.map(({ id, result }) => JSON.stringify({ id, ...result }))
        );
        expect({ at, when, answers: [...answers] }).toEqual({
          at,
          when,
          answers: [JSON.stringify({ id: POST, body: COMMAND_NOT_RUN, followUp: true })],
        });
        expect(world.keys.size).toBe(1);
        expect(world.read).toHaveLength(1);
        const { completions, owed } = await world.view();
        expect(completions.map(({ outcome }) => outcome.kind)).toEqual(["conversation"]);
        expect(owed).toEqual([]);
      }
    }
  });

  const leftByRelay = async (world: World, item: SessionItem) => {
    world.refusePost = () => AWAY;
    await (await world.start()).handle(item);
    const [left] = (await world.view()).owed;
    if (left?.debt.kind !== "answer") throw new Error("the answer was not saved");
    const { delivery: _delivery, ...debt } = left.debt;
    world.seed({ kind: "owed", payload: { identity: left.identity, debt } });
    world.refusePost = () => undefined;
    const process = await world.start();
    expect(world.posts).toEqual([]);
    return process;
  };

  test("an answer that the relay left goes out with the copy that comes, and nothing runs again", async () => {
    const world = new World();
    const process = await leftByRelay(world, personsMessage("m-1", "!deploy"));
    expect(await process.handle(personsMessage("m-1", "!deploy"))).toBe("handled");
    expect(world.commands).toEqual(["!deploy"]);
    expect(world.posts).toEqual([
      { id: POST, result: { body: "ran !deploy", command_outcome: "ran" } },
    ]);
    expect(world.keys.size).toBe(1);
    expect((await world.view()).owed).toEqual([]);
  });

  test("a side question's answer that the relay left stays one, whatever mode the copy that comes has", async () => {
    const world = new World();
    const process = await leftByRelay(world, personsMessage("m-1", "why?", {}, { mode: "btw" }));
    expect(await process.handle(personsMessage("m-1", "why?"))).toBe("handled");
    expect(world.posts).toEqual([{ id: POST, result: { body: "answer to why?" } }]);
    const [first] = (await world.view()).completions;
    expect(first?.outcome).toMatchObject({
      kind: "answered-side-question",
      answer: { mode: "btw" },
    });
  });

  test("a delivery that cannot be read is refused at once, also while Dispatch is away", async () => {
    const world = new World();
    const { envelope } = personsMessage("m-1", "look");
    const event = { type: "message.created", issue_key: null, payload: { id: POST } };
    const payload = JSON.stringify({ event, delivery: { attempt: 1, mode: "steer" } });
    const item = personsMessage("m-1", "look", { envelope: { ...envelope, payload } });
    world.refusePost = () => AWAY;
    expect(await (await world.start()).handle(item)).toBe("never");
    world.refusePost = () => undefined;
    expect(await (await world.start()).handle(item)).toBe("never");
    expect(world.read).toEqual([]);
    expect(world.posts).toEqual([{ id: POST, result: { error: expect.any(String) } }]);
    expect((await world.view()).native.lastHandledStoredAt).toBeUndefined();
  });

  test("an answer that Dispatch refuses for good is told once, with its text", async () => {
    const world = new World();
    world.refusePost = () => CLOSED;
    await (await world.start()).handle(personsMessage("m-1", "!deploy"));
    await world.start();
    await world.pass(MINUTE);
    expect(world.read).toEqual([expect.stringContaining("ran !deploy")]);
    expect((await world.view()).owed).toEqual([]);
  });

  const untilSettled = async (world: World) => {
    let view = await world.view();
    await turnsUntil("the answer to be settled", () => view.completions.length > 0, {
      turn: async () => {
        await turn();
        await world.pass(1_000);
        view = await world.view();
      },
    });
    expect(view.owed).toEqual([]);
  };

  const answered = async (
    world: World,
    target: string,
    from?: string,
    [words, mode]: readonly [string, "btw" | "steer"] = ["!deploy", "steer"]
  ) => {
    const process = await world.start({ earlierHere: [target] });
    const item = from === undefined ? {} : { from };
    const key = process.give(personsMessage("m-1", words, item, { to: target, mode }));
    await untilSettled(world);
    expect(process.answerTo(key)).toBe("handled");
    expect(world.commands).toEqual([]);
  };

  test.each([
    ["that this one replaced", "old-b", "old-b"],
    ["whose successor this one replaced", "old-a", "old-a"],
    ["that this one replaced, sent after its end,", "old-b", undefined],
  ] as const)(
    "a command to a session %s has its answer in this one's own name",
    async (_, target, from) => {
      const world = new World(
        native({
          replaces: [
            { session: "old-b", path: "native" },
            { session: "old-a", path: "native" },
          ],
        })
      );
      for (const session of ["old-b", "old-a"]) world.earlier.set(session, new World());
      world.accept = async () => ({ kind: "card" });
      const successors = ["old-b", SESSION].filter((session) => session !== target);
      const route = new ReplyRoute(target, successors);
      route.outages = 1;
      world.replyRoute = route;
      await route.during(() => answered(world, target, from));
      const request = {
        path: `/api/v1/messages/${POST}/reply?follow_up=true`,
        key: [...world.keys][0] ?? "no key",
        body: { actor: { kind: "session", id: SESSION }, attempt: 1, body: COMMAND_NOT_RUN },
      };
      expect(world.keys.size).toBe(1);
      expect(route.requests).toEqual([request, request]);
      expect(world.read).toEqual(["!deploy"]);
    }
  );

  test("a side question to a session that this one replaced has its answer in this one's own name", async () => {
    const world = new World(native({ replaces: [{ session: "old-b", path: "native" }] }));
    world.earlier.set("old-b", new World());
    const route = new ReplyRoute("old-b", [SESSION]);
    world.replyRoute = route;
    await route.during(() => answered(world, "old-b", "old-b", ["why?", "btw"]));
    expect(route.requests.map(({ path, body }) => ({ path, body }))).toEqual([
      {
        path: `/api/v1/messages/${POST}/reply?follow_up=true`,
        body: { actor: { kind: "session", id: SESSION }, attempt: 1, body: "answer to why?" },
      },
    ]);
    expect(world.asked).toEqual(["why?"]);
    expect(world.read).toEqual([]);
  });

  test("a repeat in a mode that this session does not take is refused, unless its record has the message", async () => {
    const world = new World();
    const question = (id: string, post = POST) =>
      personsMessage(id, "why?", { mail: { handled_elsewhere: "maybe" } }, { mode: "btw", post });
    await (await world.start()).handle(question("m-1"));
    const next = await world.start({ takes: () => ["steer"] });
    expect(await next.handle(question("m-1"))).toBe("handled-before");
    const { read } = world;
    const before = [...read];
    expect(await next.handle(question("m-2", OTHER_POST))).toBe("never");
    expect(read).toEqual(before);
  });

  test("a refusal of that answer is final, and the agent gets its text", async () => {
    const world = new World();
    world.accept = async () => ({ kind: "card" });
    const route = new ReplyRoute("not-in-the-chain", []);
    world.replyRoute = route;
    await route.during(() => answered(world, "not-in-the-chain", "not-in-the-chain"));
    await world.start();
    await world.pass(MINUTE);
    expect(route.requests).toHaveLength(1);
    expect(world.read).toEqual(["!deploy", expect.stringContaining(COMMAND_NOT_RUN)]);
  });

  describe.each([
    ["names", [SESSION]],
    ["does not name", []],
  ] as const)("where the listener %s this session as a successor", (_, successors) => {
    const isNamed = successors.length > 0;
    const begin = () => {
      const world = new World(native({ replaces: [{ session: "old-b", path: "native" }] }));
      world.earlier.set("old-b", new World());
      const route = new ReplyRoute("old-b", successors);
      world.accept = async () => ({ kind: "card" });
      world.replyRoute = route;
      return { world, route };
    };
    const answeredOnce = async (
      { world, route }: ReturnType<typeof begin>,
      words: string,
      mode: "btw" | "steer"
    ) => {
      await route.during(async () => {
        await answered(world, "old-b", "old-b", [words, mode]);
        await world.start();
        await world.pass(MINUTE);
      });
      expect(route.requests).toHaveLength(1);
    };

    test("the agent's own answer to a message of the replaced one is stored only then", async () => {
      const { world, route } = begin();
      await route.during(async () => {
        const process = await world.start({ earlierHere: ["old-b"] });
        await process.handle(personsMessage("m-1", "look", { from: "old-b" }, { to: "old-b" }));
        const answer = executeDispatchTool({
          tool: "dispatch_message",
          args: { in_reply_to: POST, body: "Looked." },
          cwd: "/workspace",
          host: "omp",
          sessionId: SESSION,
          config: { url: "http://dispatch.test", credential: bearerCredential("reply-token") },
          env: {},
        }).then(
          ({ details }) => details["posted"],
          ({ code }: DispatchServiceError) => code
        );
        expect(await answer).toBe(isNamed ? true : "REPLY_FORBIDDEN");
      });
      expect(world.read).toEqual(["look"]);
      expect(route.accepted).toEqual(isNamed ? [{ body: "Looked." }] : []);
    });

    test("a command to the replaced one has its answer there, or the agent has the text once", async () => {
      const { world, route } = begin();
      await answeredOnce({ world, route }, "!deploy", "steer");
      expect(route.accepted).toEqual(isNamed ? [{ body: COMMAND_NOT_RUN }] : []);
      expect(world.read).toEqual([
        "!deploy",
        ...(isNamed ? [] : [expect.stringContaining(COMMAND_NOT_RUN)]),
      ]);
    });

    test("why a side question to the replaced one got no answer is there, or the agent has it once", async () => {
      const { world, route } = begin();
      world.noAnswer = "the model gave no answer";
      await answeredOnce({ world, route }, "why?", "btw");
      expect(route.accepted).toEqual(isNamed ? [{ error: world.noAnswer }] : []);
      expect(world.read).toEqual(isNamed ? [] : [expect.stringContaining(world.noAnswer)]);
    });

    test("what a Stop did to a message of the replaced one is there, or the agent has the text once", async () => {
      const { world, route } = begin();
      world.isBusy = true;
      await route.during(async () => {
        const process = await world.start({ earlierHere: ["old-b"] });
        process.give(personsMessage("m-1", "look", { from: "old-b" }, { to: "old-b" }));
        await world.settle();
        const stopping = process.mail.stop();
        await world.settle();
        expect(await stopping).toEqual([]);
        await world.becomeFree();
        await untilSettled(world);
        await world.start();
        await world.pass(MINUTE);
      });
      const text = STOP_WORDS["not-run"];
      expect(route.requests).toHaveLength(1);
      expect(route.accepted).toEqual(isNamed ? [{ error: text }] : []);
      expect(world.read).toEqual(isNamed ? [] : [expect.stringContaining(text)]);
    });
  });

  test("an answer waits for a refused sign-in, is told after ten minutes, and is stored", async () => {
    const world = new World();
    world.refusePost = () => NOT_SIGNED_IN;
    await (await world.start()).handle(personsMessage("m-1", "!deploy"));
    await world.pass(9 * MINUTE);
    expect(world.read).toEqual([]);
    await world.pass(3 * MINUTE);
    expect(world.read).toEqual([expect.stringContaining("ran !deploy")]);
    world.refusePost = () => undefined;
    await world.pass(MINUTE);
    expect(world.read).toHaveLength(1);
    expect(world.posts).toEqual([
      { id: POST, result: { body: "ran !deploy", command_outcome: "ran" } },
    ]);
  });

  test("a Stop takes back what waits, for good", async () => {
    const world = new World();
    const process = await world.start();
    world.isBusy = true;
    const other = process.give(message("m-1", "from a session"));
    const key = process.give(personsMessage("m-2", "look"));
    await world.settle();
    const stopping = process.mail.stop();
    await world.settle();
    expect((await stopping).map(({ end }) => end)).toEqual(["not-run"]);
    await world.becomeFree();
    expect(process.answerTo(other)).toBe("handled");
    expect(process.answerTo(key)).toMatch(/^handled/);
    const next = await world.start();
    expect(await next.handle(personsMessage("m-2", "look"))).toBe("handled-before");
    await next.handle(personsMessage("m-2", "look", { givenAgain: true, givenAt: T0 }));
    expect(world.read).toEqual(["from a session"]);
  });

  test("a Stop leaves the side question of another session, and it gets its answer", async () => {
    const world = new World();
    const process = await world.start();
    world.isBusy = true;
    process.give(message("m-1", "first"));
    const by = { kind: "session", id: "sender-b" } as const;
    const question = process.give(personsMessage("m-2", "why?", {}, { by, mode: "btw" }));
    await world.settle();
    const stopping = process.mail.stop();
    await world.settle();
    const stopped = (await stopping).map(({ delivery, end }) => ({ id: delivery.id, end }));
    await world.becomeFree();
    expect({ stopped, answer: process.answerTo(question), posts: world.posts }).toEqual({
      stopped: [],
      answer: "handled",
      posts: [{ id: POST, result: { body: "answer to why?" } }],
    });
  });

  test("a Stop takes back a person's side question that waits", async () => {
    const world = new World();
    const process = await world.start();
    world.isBusy = true;
    process.give(message("m-1", "first"));
    process.give(personsMessage("m-2", "why?", {}, { mode: "btw" }));
    await world.settle();
    const stopping = process.mail.stop();
    await world.settle();
    expect((await stopping).map(({ end }) => end)).toEqual(["not-run"]);
    await world.becomeFree();
    expect(world.asked).toEqual([]);
  });

  test("a Stop says nothing of a message whose row a kill left without its end, and the message counts as shown", async () => {
    for (const isCommand of [false, true]) {
      const world = new World();
      const item = isCommand
        ? personsMessage("m-1", "!deploy", { mail: { handled_elsewhere: "maybe" } })
        : personsMessage("m-1", "look");
      const killed = await world.start();
      world.kill = { at: world.writes + (isCommand ? 1 : 2), when: "before" };
      await killed.handle(item);
      expect(killed.isAlive).toBe(false);
      expect(world.read).toHaveLength(1);
      const next = await world.start();
      world.isBusy = true;
      next.give(message("m-2", "first"));
      const key = next.give(item);
      await world.settle();
      const stopping = next.mail.stop();
      await world.settle();
      expect(await stopping).toEqual([]);
      await world.becomeFree();
      expect(next.answerTo(key)).toBe("handled");
      expect(world.read).toHaveLength(2);
      const [first] = (await world.view()).completions.filter(
        ({ identity }) => identity.person !== undefined
      );
      expect(first?.outcome.kind).toBe("conversation");
      expect(world.posts.map(({ result }) => result.body)).toEqual(
        isCommand ? [COMMAND_NOT_RUN] : []
      );
    }
  });

  test.each([
    ["an earlier process may have shown", {}],
    ["a replaced session, whose record is gone, may have shown", {}],
    ["another session may have handled", { mail: { handled_elsewhere: "maybe" } }],
    ["another session has handled", { mail: { handled_elsewhere: "yes" } }],
  ] as const)(
    "a Stop does not know of a message that %s, before the harness has it and after",
    async (what, item) => {
      for (const isPlaced of [false, true]) {
        const world = new World(replaced());
        const isGone = what === "a replaced session, whose record is gone, may have shown";
        if (!isGone) world.earlier.set("old-a", new World());
        const process = await world.start();
        world.isBusy = true;
        world.mayHaveSeen = what === "an earlier process may have shown";
        if (!isPlaced) process.give(message("m-0", "first"));
        const key = process.give(personsMessage("m-1", "look", item));
        await world.settle();
        const stopping = process.mail.stop();
        await world.settle();
        expect((await stopping).map(({ end }) => end)).toEqual(["not-known"]);
        await world.becomeFree();
        expect(process.answerTo(key)).toMatch(/^handled/);
        const first = isGone || world.mayHaveSeen ? `${MAY_BE_A_REPEAT}\nfirst` : "first";
        expect(world.read).toEqual(isPlaced ? [] : [first]);
        const { completions } = await world.view();
        expect(completions.map(({ outcome }) => outcome.kind)).toContain("stop-not-known");
      }
    }
  );

  describe("a Stop of a message to a session that this one replaced", () => {
    const toOld = () => personsMessage("m-1", "look", { from: "old-a" }, { to: "old-a" });
    const begin = async ({ isSure, isPlaced }: { isSure: boolean; isPlaced: boolean }) => {
      const world = new World(replaced());
      if (isSure) world.earlier.set("old-a", new World());
      const start = () => world.start({ earlierHere: isSure ? ["old-a"] : [] });
      const process = await start();
      world.isBusy = true;
      if (!isPlaced) process.give(message("m-0", "first"));
      const key = process.give(toOld());
      await world.settle();
      return { world, start, process, key };
    };

    test.each([
      ["did not run", { isSure: true, end: "not-run", kind: "withdrawn" }],
      ["may have run", { isSure: false, end: "not-known", kind: "stop-not-known" }],
    ] as const)(
      "tells its sender once that it %s, also after a second Stop, and waits for no answer",
      async (_, { isSure, end, kind }) => {
        for (const isPlaced of [false, true]) {
          const { world, start, process, key } = await begin({ isSure, isPlaced });
          world.refusePost = () => AWAY;
          const stops = [process.mail.stop(), process.mail.stop()];
          await world.settle();
          expect(await Promise.all(stops)).toEqual([[], []]);
          await world.becomeFree();
          expect(process.answerTo(key)).toMatch(/^handled/);
          expect(world.posts).toEqual([]);
          world.refusePost = () => undefined;
          await world.pass(MINUTE);
          const next = await start();
          expect(await next.handle(toOld())).toBe("handled-before");
          expect(await next.mail.stop()).toEqual([]);
          await world.pass(MINUTE);
          expect(world.posts).toEqual([{ id: POST, result: { error: STOP_WORDS[end] } }]);
          expect(world.keys.size).toBe(1);
          expect(world.read).toEqual(isPlaced ? [] : [expect.stringMatching(/first$/)]);
          const { completions, owed } = await world.view();
          expect(completions.map(({ outcome }) => outcome.kind)).toContain(kind);
          expect(owed).toEqual([]);
        }
      }
    );

    test("a kill at any write of the Stop leaves the message or its answer, and the answer is one", async () => {
      for (const { isPlaced, at, when } of [
        { isPlaced: false, at: 1, when: "before" },
        { isPlaced: false, at: 1, when: "after" },
        { isPlaced: true, at: 1, when: "before" },
        { isPlaced: true, at: 1, when: "after" },
        { isPlaced: true, at: 2, when: "before" },
        { isPlaced: true, at: 2, when: "after" },
      ] as const) {
        const { world, start, process } = await begin({ isSure: true, isPlaced });
        world.kill = { at: world.writes + at, when };
        process.mail.stop().catch(() => undefined);
        await world.settle();
        expect(process.isAlive).toBe(false);
        world.isBusy = false;
        const isStopSaved = at > 1 || when === "after";
        const word = await (await start()).handle(toOld());
        await world.pass(MINUTE);
        const answers = new Set(
          world.posts.map(({ id, result }) => JSON.stringify({ id, result }))
        );
        expect({ isPlaced, at, when, word, read: world.read, answers: [...answers] }).toEqual({
          isPlaced,
          at,
          when,
          word: isStopSaved ? "handled-before" : "handled",
          read: isStopSaved ? [] : ["turn: look"],
          answers: isStopSaved
            ? [JSON.stringify({ id: POST, result: { error: STOP_WORDS["not-run"] } })]
            : [],
        });
        expect(world.keys.size).toBe(isStopSaved ? 1 : 0);
      }
    });
  });

  test("a Stop says nothing of a message that the session before had handled", async () => {
    const world = new World(replaced());
    const process = await world.start({ handledBefore: ["m-1"], earlierHere: ["old-a"] });
    const key = process.give(personsMessage("m-1", "look", { from: "old-a" }));
    const stopping = process.mail.stop();
    await world.settle();
    expect(await stopping).toEqual([]);
    expect(process.answerTo(key)).toBe("handled-before");
    expect(world.read).toEqual([]);
  });

  test("a message that an earlier session has shown does not show again, also once a person has gone back to that session", async () => {
    for (const fields of [{}, { hasReturned: true as const }]) {
      const world = new World(replaced(fields));
      const old = new World();
      await (await old.start()).handle(personsMessage("m-1", "look"));
      world.earlier.set("old-a", old);
      const process = await world.start();
      expect(await process.handle(personsMessage("m-1", "look"))).toBe("handled-before");
      expect(world.read).toEqual([]);
    }
  });

  test("a Stop does not say of a message that an earlier session may have shown that it did not run", async () => {
    for (const record of ["shown", "gone"] as const) {
      const world = new World(replaced());
      const old = new World();
      if (record === "shown") {
        await (await old.start()).handle(personsMessage("m-1", "look"));
        world.earlier.set("old-a", old);
      }
      const process = await world.start({ earlierHere: ["old-a"] });
      const key = process.give(personsMessage("m-1", "look"));
      const stopping = process.mail.stop();
      await world.settle();
      expect((await stopping).map(({ end }) => end)).toEqual(
        record === "shown" ? [] : ["not-known"]
      );
      expect(process.answerTo(key)).toMatch(/^handled/);
      expect(world.read).toEqual([]);
    }
  });

  const endsOfStop = (process: Process) => {
    const stop: { ends?: readonly string[] } = {};
    void process.mail.stop().then((each) => {
      stop.ends = each.map(({ end }) => end);
    });
    return stop;
  };

  test.each(["had shown it", "had not seen it"])(
    "a Stop is answered in time while the session before still ends, and says that it does not know of a message, although that session %s",
    async (what) => {
      const world = new World(replaced());
      const old = new World();
      if (what === "had shown it") await (await old.start()).handle(personsMessage("m-1", "look"));
      world.earlier.set("old-a", old);
      const ended = Promise.withResolvers<HandledBefore>();
      const process = await world.start({ handledBefore: ended.promise, earlierHere: ["old-a"] });
      const key = process.give(personsMessage("m-1", "look"));
      const stop = endsOfStop(process);
      await world.pass(AGENT_STREAM_INTERRUPT_ANSWER_MS - 1);
      expect(stop.ends).toEqual(["not-known"]);
      const { completions } = await world.view();
      expect(completions.map(({ outcome }) => outcome.kind)).toEqual(["stop-not-known"]);

      ended.resolve([]);
      await world.settle();
      expect(process.answerTo(key)).toMatch(/^handled/);
      expect(world.read).toEqual([]);
    }
  );

  test("a Stop is answered in time while the store is silent, and what it took back is saved later", async () => {
    const world = new World();
    const process = await world.start();
    world.isBusy = true;
    process.give(personsMessage("m-1", "look"));
    await world.settle();
    world.store.setOutage("append");
    const stop = endsOfStop(process);
    await world.pass(AGENT_STREAM_INTERRUPT_ANSWER_MS - 1);
    expect(stop.ends).toEqual(["not-known"]);
    world.store.setOutage();
    await world.pass(MINUTE);
    const { completions } = await world.view();
    expect(completions.map(({ outcome }) => outcome.kind)).toEqual(["withdrawn"]);
    expect(world.read).toEqual([]);
  });

  test("a message whose first look never ends is put off once the session may not see it", async () => {
    const world = new World();
    const process = await world.start();
    world.mayHaveSeen = noWord();
    const key = process.give(message("m-1", "secret", { mail: { origin_project: "SECRET" } }));
    await world.settle();
    expect(process.answerTo(key)).toBeUndefined();
    process.mail.host.tellSession({ kind: "project-gone", project: "SECRET" });
    await world.settle();
    expect(process.answerTo(key)).toBe("not-now");
  });

  test("a Stop and the mail behind wait for no look of the program at a message that the record has", async () => {
    const world = new World();
    const process = await world.start();
    await process.handle(personsMessage("m-1", "look"));
    world.isBusy = true;
    const ahead = process.give(message("m-2", "first"));
    await world.settle();
    world.mayHaveSeen = noWord();
    const copies = ["m-1", "m-3"].map((id) => process.give(personsMessage(id, "look")));
    await world.settle();
    const ends: unknown[] = [];
    void process.mail.stop().then((stopped) => ends.push(stopped));
    await world.settle();
    expect(ends).toEqual([[]]);
    await world.becomeFree();
    expect(process.answerTo(ahead)).toBe("handled");
    expect(copies.map((key) => process.answerTo(key))).toEqual([
      "handled-before",
      "handled-before",
    ]);
    expect(world.read).toEqual(["turn: look", "first"]);
  });

  test("a Stop says that it does not know of a message that the harness may still have", async () => {
    const world = new World();
    const process = await world.start();
    world.isBusy = true;
    world.takesBack = "not-known";
    process.give(personsMessage("m-1", "look"));
    await world.settle();
    const stopping = process.mail.stop();
    await world.settle();
    expect((await stopping).map(({ end }) => end)).toEqual(["not-known"]);
    world.isBusy = false;
    expect(await (await world.start()).handle(personsMessage("m-1", "look"))).toBe(
      "handled-before"
    );
    expect(world.read).toEqual([]);
  });

  test("only a Stop asks the harness for what the running turn has taken", async () => {
    for (const isStop of [true, false]) {
      const world = new World();
      const process = await world.start();
      world.isBusy = true;
      process.give(
        isStop
          ? personsMessage("m-1", "look")
          : message("m-1", "secret", { mail: { origin_project: "SECRET" } })
      );
      await world.settle();
      const stopping = isStop ? process.mail.stop() : undefined;
      if (!isStop) process.mail.host.tellSession({ kind: "project-gone", project: "SECRET" });
      await world.settle();
      await stopping;
      expect(world.askedBackForStop).toEqual([isStop]);
    }
  });

  test("a Stop that the harness does not answer for a message that it has takes back the one behind it", async () => {
    const world = new World();
    const process = await world.start();
    world.isBusy = true;
    process.give(personsMessage("m-1", "look"));
    const behind = process.give(personsMessage("m-2", "and here", {}, { post: OTHER_POST }));
    await world.settle();
    const lost = Promise.reject(new Error("the harness gave no answer"));
    lost.catch(() => undefined);
    world.takingBack = lost;
    const stopping = process.mail.stop();
    await world.settle();
    expect((await stopping).map(({ delivery, end }) => [delivery.id, end])).toEqual([
      [POST, "not-known"],
      [OTHER_POST, "not-run"],
    ]);
    await world.becomeFree();
    expect(process.answerTo(behind)).toMatch(/^handled/);
    expect(world.read).toEqual(["turn: look"]);
  });

  test("a Stop takes back both copies of one message, and tells of it once", async () => {
    const world = new World();
    world.hasQueue = true;
    world.isBusy = true;
    const process = await world.start();
    const copies = ["m-1", "m-2"].map((id) => process.give(personsMessage(id, "!deploy")));
    await world.settle();
    const stopping = process.mail.stop();
    await world.settle();
    expect((await stopping).map(({ end }) => end)).toEqual(["not-run"]);
    await world.becomeFree();
    expect(copies.map((key) => process.answerTo(key))).toEqual(["handled", "handled-before"]);
    expect(world.commands).toEqual([]);
  });

  describe("a person's message that the program gives up in its own Stop", () => {
    const late = (fields = {}) => personsMessage("m-2", "wait", fields, { post: OTHER_POST });
    const begin = async (fields = {}) => {
      const world = new World();
      const process = await world.start();
      world.hasQueue = true;
      world.isBusy = true;
      process.give(personsMessage("m-1", "look"));
      await world.settle();
      const letGo = Promise.withResolvers<void>();
      world.takingBack = letGo.promise;
      const stopping = process.mail.stop();
      const key = process.give(late(fields));
      await world.settle();
      const giveUp = async (end: StopEnd): Promise<void> => {
        world.givesUp.get("wait")?.(end);
        await world.settle();
      };
      return { world, process, stopping, key, letGo: letGo.resolve, giveUp };
    };
    const endsIn = async (world: World) =>
      (await world.view()).completions.map(({ identity: { person }, outcome }) => [
        person?.id,
        outcome.kind,
      ]);

    test.each([
      { gives: "back", end: "not-run", fields: {}, told: "not-run", kind: "withdrawn" },
      { gives: "up", end: "not-known", fields: {}, told: "not-known", kind: "stop-not-known" },
      {
        gives: "back, and that may be a repeat",
        end: "not-run",
        fields: { mail: { handled_elsewhere: "maybe" } },
        told: "not-known",
        kind: "stop-not-known",
      },
    ] as const)(
      "has its end while that Stop still runs, and no later program gets it: one that it gives $gives",
      async ({ end, fields, told, kind }) => {
        const { world, process, stopping, key, letGo, giveUp } = await begin(fields);
        await giveUp(end);
        const posts = [{ id: OTHER_POST, result: { error: STOP_WORDS[told] } }];
        expect({ word: process.answerTo(key), posts: world.posts }).toEqual({
          word: "handled",
          posts,
        });
        expect(await endsIn(world)).toEqual([[OTHER_POST, kind]]);
        letGo();
        await world.settle();
        expect((await stopping).map(({ delivery }) => delivery.id)).toEqual([POST]);
        const next = await world.start();
        await world.becomeFree();
        expect(await next.handle(late(fields))).toBe("handled-before");
        await world.pass(MINUTE);
        expect({ read: world.read, posts: world.posts }).toEqual({ read: [], posts });
      }
    );

    test("is shown where the program keeps it, and nobody is told of a Stop", async () => {
      const { world, process, stopping, key, letGo } = await begin();
      letGo();
      await world.settle();
      await stopping;
      await world.becomeFree();
      expect({ word: process.answerTo(key), read: world.read, posts: world.posts }).toEqual({
        word: "handled",
        read: ["turn: wait"],
        posts: [],
      });
    });

    test.each([
      { before: "stop", next: "stop", word: "handled", end: "withdrawn" },
      { before: "stop", next: "leave", word: "not-now", end: undefined },
      { before: "leave", next: "stop", word: "handled", end: "withdrawn" },
    ] as const)(
      "is taken back by the $next after a $before that left it in the program",
      async ({ before, next, word, end }) => {
        const world = new World();
        const process = await world.start();
        world.hasQueue = true;
        world.isBusy = true;
        const key = process.give(personsMessage("m-1", "look"));
        await world.settle();
        world.takesBack = "seen";
        void process.mail[before]();
        await world.settle();
        world.takesBack = "as it is";
        void process.mail[next]();
        await world.settle();
        await world.becomeFree();
        const [ended] = await endsIn(world);
        expect({ word: process.answerTo(key), read: world.read, end: ended?.[1] }).toEqual({
          word,
          read: [],
          end,
        });
      }
    );

    test("has the end of the Stop that lists it, and is told once", async () => {
      const { world, process, letGo, giveUp } = await begin();
      const second = process.mail.stop();
      await giveUp("not-run");
      expect(world.posts).toEqual([]);
      letGo();
      await world.settle();
      expect((await second).map(({ delivery, end }) => [delivery.id, end])).toEqual([
        [OTHER_POST, "not-run"],
        [POST, "not-run"],
      ]);
      expect(world.posts).toEqual([]);
      expect(await endsIn(world)).toContainEqual([OTHER_POST, "withdrawn"]);
    });

    test("is not named by a Stop that comes while its end is being saved", async () => {
      const { world, process, letGo, giveUp } = await begin();
      letGo();
      await world.settle();
      const saving = Promise.withResolvers<void>();
      world.holdWrite = () => saving.promise;
      await giveUp("not-run");
      const second = process.mail.stop();
      await world.settle();
      saving.resolve();
      world.holdWrite = () => undefined;
      await world.settle();
      expect(await second).toEqual([]);
      expect(world.posts).toEqual([{ id: OTHER_POST, result: { error: STOP_WORDS["not-run"] } }]);
    });

    test("stays, or has one end that its person reads, at a kill at any write", async () => {
      for (const at of [1, 2]) {
        for (const when of ["before", "after"] as const) {
          const { world, process, letGo, giveUp } = await begin();
          letGo();
          await world.settle();
          world.kill = { at: world.writes + at, when };
          await giveUp("not-run");
          expect(process.isAlive).toBe(false);
          world.isBusy = false;
          const isSaved = at > 1 || when === "after";
          const word = await (await world.start()).handle(late());
          await world.pass(MINUTE);
          const told = new Set(world.posts.map(({ result }) => result.error));
          expect({ at, when, word, read: world.read, told: [...told] }).toEqual({
            at,
            when,
            word: isSaved ? "handled-before" : "handled",
            read: isSaved ? [] : ["turn: wait"],
            told: isSaved ? [STOP_WORDS["not-run"]] : [],
          });
          expect(world.keys.size).toBe(isSaved ? 1 : 0);
        }
      }
    });
  });

  const ANSWERED = [{ id: POST, result: { body: "ran !deploy", command_outcome: "ran" } }];
  test.each([
    { where: "waits in the program's queue", queuesCommands: true, leaves: false, end: "not-run" },
    { where: "has left that queue", queuesCommands: true, leaves: true, end: "not-known" },
    { where: "runs without a queue", queuesCommands: false, leaves: false, end: "not-known" },
  ])(
    "a Stop says of a command whose start is saved and that $where that it is $end, and the command runs once and has one answer",
    async ({ queuesCommands, leaves, end }) => {
      const world = new World();
      const running = Promise.withResolvers<void>();
      world.queuesCommands = queuesCommands;
      world.isBusy = queuesCommands;
      if (end === "not-known") world.slow.set("!deploy", running.promise);
      const process = await world.start();
      const key = process.give(personsMessage("m-1", "!deploy"));
      await world.settle();
      if (leaves) await world.becomeFree();
      expect([...(await world.view()).commands.values()].map(({ state }) => state)).toEqual([
        "started",
      ]);
      const ends = await process.mail.stop();
      expect(ends.map((each) => each.end)).toEqual([end]);
      expect(world.posts).toEqual([]);
      running.resolve();
      await world.becomeFree();
      await world.settle();
      expect(process.answerTo(key)).toMatch(/^handled/);
      expect(world.posts).toEqual(end === "not-run" ? [] : ANSWERED);
      await process.handle(personsMessage("m-2", "!deploy", {}, { attempt: 2 }));
      expect(world.commands).toEqual(["!deploy"]);
    }
  );

  test("a Stop does not say of a command that ran that it did not, and its answer stays owed", async () => {
    for (const isAway of [false, true]) {
      const world = new World();
      if (isAway) world.refusePost = () => AWAY;
      const process = await world.start();
      await process.handle(personsMessage("m-1", "!deploy"));
      world.isBusy = true;
      process.give(message("m-2", "first"));
      const copy = process.give(personsMessage("m-3", "!deploy"));
      await world.settle();
      const stopping = process.mail.stop();
      await world.settle();
      expect(await stopping).toEqual([]);
      expect((await world.view()).owed).toHaveLength(isAway ? 1 : 0);
      await world.becomeFree();
      expect(process.answerTo(copy)).toBe("handled-before");
      expect(world.commands).toEqual(["!deploy"]);
    }
  });
});

describe("the end of the host", () => {
  test("puts off the message that is open, and the next program shows it and no other again", async () => {
    const world = new World();
    const process = await world.start();
    const shown = message("m-1");
    const refused = message("m-2");
    const open = message("m-3");
    expect(await process.handle(shown)).toBe("handled");
    world.isNeverShown = true;
    expect(await process.handle(refused)).toBe("never");
    world.isNeverShown = false;
    world.isBusy = true;
    const waiting = process.give(open);
    await world.settle();
    await process.mail.close();
    await world.settle();
    expect(process.answerTo(waiting)).toBe("not-now");
    world.isBusy = false;
    const next = await world.start();
    expect(await next.handle(shown)).toBe("handled-before");
    expect(await next.handle(refused)).toBe("never");
    expect(await next.handle(open)).toBe("handled");
    expect(world.read).toEqual(["m-1", "m-3"]);
  });

  test.each([
    ["waits for", true],
    ["does not wait for", false],
  ] as const)(
    "comes from inside a hand-over that %s it, and the message shows once",
    async (_, isAwaited) => {
      const world = new World();
      const process = await world.start();
      const ended = Promise.withResolvers<void>();
      if (isAwaited) world.slow.set("m-1", ended.promise);
      world.onPlace = () => process.mail.close();
      const waiting = process.give(message("m-1"));
      await world.settle();
      expect(process.answerTo(waiting)).toBe("not-now");
      ended.resolve();
      world.onPlace = () => undefined;
      expect(await (await world.start()).handle(message("m-1"))).toBe("handled");
      expect(world.read).toEqual(["m-1"]);
    }
  );
});

describe("a second host in one program", () => {
  const unfitPresence = { kind: "presence-unfit", field: "topics" } as const;

  test("shows what the first one had queued once, and no line of the first", async () => {
    const world = new World();
    const first = await world.start();
    world.isBusy = true;
    const command = personsMessage("m-2", "!deploy");
    const waiting = [first.give(message("m-1")), first.give(command)];
    first.mail.host.tellSession(unfitPresence);
    await world.settle();
    await first.mail.close();
    first.mail.host.tellSession(unfitPresence);
    await world.settle();
    expect(waiting.map((key) => first.answerTo(key))).toEqual(["not-now", "not-now"]);
    const second = await world.openBeside();
    const again = [second.give(message("m-1")), second.give(command)];
    await world.becomeFree();
    expect(again.map((key) => second.answerTo(key))).toEqual(["handled", "handled"]);
    expect(world.read).toEqual(["m-1"]);
    expect(world.commands).toEqual(["!deploy"]);
    expect(world.posts).toHaveLength(1);
  });

  test("finds no answer that the first one saved after its end", async () => {
    const world = new World();
    const first = await world.start();
    const answered = Promise.withResolvers<void>();
    world.slow.set("why?", answered.promise);
    const question = personsMessage("m-1", "why?", {}, { mode: "btw" });
    const waiting = first.give(question);
    await world.settle();
    expect(world.asked).toEqual(["why?"]);
    await first.mail.close();
    const second = await world.openBeside();
    const { writes } = world;
    answered.resolve();
    await world.settle();
    expect(world.writes).toBe(writes);
    expect(first.answerTo(waiting)).toBe("not-now");
    expect(await second.handle(question)).toBe("handled");
    expect(world.read).toEqual([`${MAY_BE_A_REPEAT}\nwhy?`]);
    expect(world.asked).toEqual(["why?"]);
    expect((await world.view()).owed).toEqual([]);
  });

  test("opens after the write that was under way, and what it saved counts", async () => {
    const world = new World();
    const first = await world.start();
    const free = Promise.withResolvers<void>();
    world.holdWrite = (batch) =>
      batch.some(({ kind }) => kind === "completion") ? free.promise : undefined;
    const waiting = first.give(message("m-1"));
    await world.settle();
    let isClosed = false;
    const closing = first.mail.close().then(() => {
      isClosed = true;
    });
    await world.settle();
    expect(first.answerTo(waiting)).toBe("not-now");
    expect(isClosed).toBe(false);
    free.resolve();
    await world.settle();
    expect(isClosed).toBe(true);
    await closing;
    const second = await world.openBeside();
    expect(await second.handle(message("m-1"))).toBe("handled-before");
    expect(world.read).toEqual(["m-1"]);
  });
});

describe("a take-back that is under way when the host closes", () => {
  test("ends before the next host opens, and the message shows once", async () => {
    const world = new World();
    const first = await world.start();
    world.isBusy = true;
    first.give(personsMessage("m-1", "look"));
    await world.settle();
    const free = Promise.withResolvers<void>();
    world.takingBack = free.promise;
    const stopping = endOf(first.mail.stop());
    await world.settle();
    let isClosed = false;
    const closing = first.mail.close().then(() => {
      isClosed = true;
    });
    await world.settle();
    expect(isClosed).toBe(false);
    free.resolve();
    await world.settle();
    expect(isClosed).toBe(true);
    await Promise.all([closing, stopping]);
    const second = await world.openBeside();
    const again = second.give(personsMessage("m-1", "look"));
    await world.becomeFree();
    expect(second.answerTo(again)).toBe("handled");
    expect(world.read).toEqual(["turn: look"]);
  });
});

describe("a record that its schema refuses", () => {
  test("is not made for an empty topic, and the other topics of the call go on", async () => {
    const world = new World(follows("alerts"));
    const process = await world.start();
    const { writes } = world;
    const handed: (readonly string[])[] = [];
    const words: unknown[] = [];
    const change = (...topics: readonly string[]) => {
      const wanted = topics.map((topic) => ({ topic, kind: "follow" as const }));
      const handOn = (changes: readonly TopicChange[]) =>
        handed.push(changes.map(({ topic }) => topic));
      void process.mail.change(wanted, handOn).then((word) => words.push(word));
    };
    change("");
    change("deploys", "", "builds");
    await world.settle();
    expect(handed).toEqual([["deploys", "builds"]]);
    expect(words).toEqual([{ refused: [""] }, { refused: [""] }]);
    expect(world.writes).toBe(writes + 1);
    const { topics = [] } = savedFollows(await world.view()).state ?? {};
    expect([...topics].sort()).toEqual(["alerts", "builds", "deploys"]);
    expect(await process.handle(message("m-1", "behind"))).toBe("handled");
  });

  test("is not saved again and again, and holds back no mail", async () => {
    const world = new World();
    const process = await world.start();
    const { writes } = world;
    const cut = endOf(process.mail.host.save(news({ list: list("alerts", "") })));
    const behind = process.give(message("m-1", "behind"));
    await world.pass(MINUTE);
    expect(process.answerTo(behind)).toBe("handled");
    expect(world.writes).toBe(writes + 1);
    expect(await cut).toBe("InvalidRecordError");
    expect((await world.view()).native.list).toBeUndefined();
  });

  const elsewhere = { ...BINDING, sessionId: "other-c" };
  const endsAs =
    (outcome: ConfirmedOutcome): World["accept"] =>
    async () => ({ kind: "ended", outcome });
  const misfits: readonly {
    readonly what: string;
    readonly gives: SessionItem;
    readonly accept?: World["accept"];
  }[] = [
    {
      what: "an end that the program names",
      gives: personsMessage("m-1", "one"),
      accept: endsAs({
        kind: "refused",
        shown: false,
        reason: "no",
        refusal: { kind: "agent_input_refused" },
      }),
    },
    {
      what: "a row in another session's conversation",
      gives: personsMessage("m-1", "one"),
      accept: endsAs({
        kind: "conversation",
        shown: true,
        effect: {
          ...EFFECT,
          row: { ...ROW, binding: elsewhere, person: undefined },
          receipt: { ...RECEIPT, binding: elsewhere },
        },
      }),
    },
    {
      what: "the name of a message",
      gives: message("m-1", "one", { mail: { publication_digest: "" } }),
    },
  ];
  test.each(misfits)(
    "is not tried again where it is $what, and the next message arrives",
    async ({ gives, accept }) => {
      const world = new World();
      const process = await world.start();
      if (accept !== undefined) world.accept = accept;
      const words: unknown[] = [];
      do {
        words.push(await process.handle(gives));
      } while (words.at(-1) === "not-now" && words.length < 3);
      expect(words).toEqual(["never"]);
      expect(world.logged).toEqual([expect.stringContaining("fits no record")]);
      expect((await world.view()).completions).toEqual([]);
      expect(await process.handle(message("m-2", "two"))).toBe("handled");
      expect(world.read).toEqual(["two"]);
    }
  );

  test("ends its message for good, and the next one arrives", async () => {
    const world = new World();
    const process = await world.start();
    const wrong = process.give(message("", "one"));
    const behind = process.give(message("m-2", "two"));
    await world.pass(MINUTE);
    expect([wrong, behind].map((key) => process.answerTo(key))).toEqual(["never", "handled"]);
    expect(world.logged).toEqual([expect.stringContaining("fits no record")]);
  });
});

describe("mail for a subagent of the session", () => {
  const AT_SUBAGENT = `notifications.agent.${taskSubagentAddress(SESSION, "reader")}`;
  const toSubagent = (id: string) => message(id, id, { mail: { origin_subject: AT_SUBAGENT } });
  const openWith = async (
    world: World,
    handOn: NonNullable<SessionMailHarness["handOn"]>
  ): Promise<Process> => {
    const process = world.launch();
    await process.open({ harness: { ...process.harness, handOn } });
    return process;
  };

  test("ends once the subagent has it, shows in no other place, and holds up no later mail", async () => {
    const world = new World();
    const taken = Promise.withResolvers<string>();
    const given: unknown[] = [];
    const process = await openWith(world, ({ body, storedAt, subject }) => {
      if (subject !== AT_SUBAGENT) return undefined;
      given.push([JSON.parse(body).payload_summary, storedAt]);
      return { showsHere: false, taken: taken.promise };
    });
    const key = process.give(toSubagent("m-1"));
    expect(await process.handle(message("m-2"))).toBe("handled");
    expect(process.answerTo(key)).toBeUndefined();
    taken.resolve("the subagent has it");
    await world.settle();
    expect(process.answerTo(key)).toBe("handled");
    expect(await process.handle(toSubagent("m-1"))).toBe("handled-before");
    expect(given).toEqual([["m-1", T0 + 1_000]]);
    expect(world.read).toEqual(["m-2"]);
  });

  test("goes back to Envoy while the subagent does not take it", async () => {
    const world = new World();
    const ends = [Promise.reject(new Error("it still works")), Promise.resolve("it has it")];
    for (const end of ends) end.catch(() => undefined);
    const process = await openWith(world, () => {
      const taken = ends.shift();
      return taken && { showsHere: false, taken };
    });
    expect(await process.handle(toSubagent("m-1"))).toBe("not-now");
    expect(await process.handle(toSubagent("m-1"))).toBe("handled");
    expect(world.read).toEqual([]);
  });

  test("that the session follows itself shows here too, and ends once both have it", async () => {
    const world = new World();
    const taken = Promise.withResolvers<string>();
    const process = await openWith(world, () => ({ showsHere: true, taken: taken.promise }));
    const key = process.give(message("m-1"));
    await world.settle();
    expect([world.read, process.answerTo(key)]).toEqual([["m-1"], undefined]);
    taken.resolve("the subagent has it");
    await world.settle();
    expect(process.answerTo(key)).toBe("handled");
    expect(world.read).toEqual(["m-1"]);
  });

  test("shows here when an operator gives it again", async () => {
    const world = new World();
    const process = await openWith(world, () => ({
      showsHere: false,
      taken: Promise.resolve("the subagent has it"),
    }));
    await process.handle(toSubagent("m-1"));
    await process.handle({ ...toSubagent("m-1"), givenAgain: true, givenAt: T0 + HOUR });
    expect(world.read).toEqual([`${GIVEN_AGAIN}\nm-1`]);
  });
});

describe("a message that an operator gives again", () => {
  const again = (givenAt: number, item = message("m-1", "hello")) => ({
    ...item,
    givenAgain: true as const,
    givenAt,
  });
  const shown = `${GIVEN_AGAIN}\nhello`;

  test("does not show where the session before had handled it, also in a later program", async () => {
    const world = new World(replaced());
    const start = { handledBefore: [`m-1 ${T0}`], endedHere: ["old-a"] };
    for (const setup of [start, {}]) {
      const process = await world.start(setup);
      expect(await process.handle({ ...again(T0), from: "old-a" })).toBe("handled-before");
      expect(world.read).toEqual([]);
    }
    const process = await world.start();
    await process.handle({ ...again(T0 + 1), from: "old-a" });
    expect(world.read).toEqual([shown]);
  });

  test("shows once for each time that he gives it, at whichever write the process ends", async () => {
    const clean = new World();
    const process = await clean.start();
    await process.handle(message("m-1", "hello"));
    const first = clean.writes + 1;
    await process.handle(again(T0));
    const last = clean.writes;
    await process.handle(again(T0));
    await process.handle(again(T0 + 1));
    expect(clean.read).toEqual(["hello", shown, shown]);

    for (let at = first; at <= last; at += 1) {
      for (const when of ["before", "after"] as const) {
        const world = new World();
        world.kill = { at, when };
        const killed = await world.start();
        await killed.handle(message("m-1", "hello"));
        await killed.handle(again(T0));
        expect(killed.isAlive).toBe(false);
        await (await world.start()).handle(again(T0));
        expect({ at, when, read: world.read }).toEqual({ at, when, read: ["hello", shown] });
      }
    }
  });

  test("counts as handled for its ordinary copy, and its command does not run", async () => {
    const world = new World();
    const process = await world.start();
    await process.handle(again(T0, personsMessage("m-1", "!deploy")));
    expect(await process.handle(personsMessage("m-1", "!deploy"))).toBe("handled-before");
    expect(world.read).toEqual([`${GIVEN_AGAIN}\n!deploy`]);
    expect(world.commands).toEqual([]);
    expect(world.posts.map(({ result }) => result.body)).toEqual([COMMAND_NOT_RUN]);
  });
});

describe("mail that the session may not see any more", () => {
  test("of a lost project it is taken back unseen, neither handled nor refused, and can come again", async () => {
    const world = new World();
    const process = await world.start();
    const secret = message("m-2", "secret", { mail: { origin_project: "SECRET" } });
    await process.handle(message("m-1", "seen", { mail: { origin_project: "SECRET" } }));
    world.isBusy = true;
    const waiting = process.give(secret);
    const behind = process.give(message("m-3", "open to all"));
    await world.settle();
    process.mail.host.tellSession({ kind: "project-gone", project: "SECRET" });
    await world.settle();
    expect(process.answerTo(waiting)).toBe("not-now");
    await world.becomeFree();
    expect(process.answerTo(behind)).toBe("handled");
    expect(world.read).toEqual(["seen", "open to all"]);
    expect(await process.handle(secret)).toBe("handled");
    expect(world.read).toEqual(["seen", "open to all", "secret"]);
  });

  test("it does not show by itself when the agent is free, also after a recovery, but when the library gives it again", async () => {
    const world = new World(follows("alerts"));
    const process = await world.start();
    const { host } = process.mail;
    const secret = message("m-1", "secret", { mail: { origin_project: "SECRET" } });
    world.isBusy = true;
    const waiting = process.give(secret);
    await world.settle();
    host.tellSession({ kind: "project-gone", project: "SECRET" });
    await world.settle();
    expect(process.answerTo(waiting)).toBe("not-now");
    await host.save(news({ listWasAsked: true }));
    await host.wholeList();
    await host.save(news({ list: list("alerts"), listAskIsOver: true }));
    await world.becomeFree();
    await world.pass(5_000);
    expect(world.read).toEqual([]);
    expect(await process.handle(secret)).toBe("handled");
    expect(world.read).toEqual(["secret"]);
  });

  test("it is taken back too where the harness has only just got it", async () => {
    const world = new World();
    const process = await world.start();
    world.isBusy = true;
    world.onPlace = () =>
      process.mail.host.tellSession({ kind: "project-gone", project: "SECRET" });
    const key = process.give(message("m-1", "secret", { mail: { origin_project: "SECRET" } }));
    await world.settle();
    expect(process.answerTo(key)).toBe("not-now");
    await world.becomeFree();
    expect(world.read).toEqual([]);
  });

  test.each([
    ["the library gives", {}],
    ["an operator gives again", { givenAgain: true, givenAt: T0 }],
  ] as const)(
    "one that %s does not show where its project goes right before",
    async (_who, given) => {
      const world = new World();
      const { waiting, ...hold } = createStoreHold({ awaitRetry: noWord });
      let rightBefore = (): void => undefined;
      const process = await world.start({
        hold: {
          ...hold,
          waiting: () => {
            queueMicrotask(rightBefore);
            return waiting();
          },
        },
      });
      rightBefore = () => {
        process.mail.host.tellSession({ kind: "project-gone", project: "SECRET" });
      };
      const secret = message("m-1", "secret", { ...given, mail: { origin_project: "SECRET" } });
      expect(await process.handle(secret)).toBe("not-now");
      expect(world.read).toEqual([]);
    }
  );

  test("of a lost role it is taken back, and a command that waits does not start", async () => {
    const world = new World();
    const process = await world.start();
    world.isBusy = true;
    const waiting = process.giveRole(ROLE, roleCopy(message("m-1", "for the role")));
    const own = process.give(message("m-2", "for the session"));
    const command = process.give(
      personsMessage("m-3", "!deploy", { mail: { origin_project: "SECRET" } })
    );
    await world.settle();
    process.mail.host.tell(ROLE, { kind: "lost" });
    process.mail.host.tellSession({ kind: "project-gone", project: "SECRET" });
    await world.settle();
    expect([waiting, own, command].map((key) => process.answerTo(key))).toEqual([
      "not-now",
      undefined,
      "not-now",
    ]);
    await world.becomeFree();
    expect(world.commands).toEqual([]);
    expect([...world.read].sort()).toEqual([
      "This session no longer holds role deployer.",
      "for the session",
    ]);
  });

  test.each([
    ["first", ["SECRET", "project-a"]],
    ["second", ["project-a", "SECRET"]],
  ] as const)(
    "where the %s of two copies is taken back, the other one still arrives",
    async (_which, projects) => {
      for (const words of ["!deploy", "look"]) {
        const world = new World();
        world.hasQueue = true;
        world.isBusy = true;
        const process = await world.start();
        const copies = projects.map((origin_project, at) =>
          process.give(personsMessage(`m-${at}`, words, { mail: { origin_project } }))
        );
        await world.settle();
        process.mail.host.tellSession({ kind: "project-gone", project: "SECRET" });
        await world.settle();
        const answers = () => copies.map((key) => process.answerTo(key));
        const lost = projects.indexOf("SECRET");
        expect(answers()).toEqual(projects.map((_, at) => (at === lost ? "not-now" : undefined)));
        await world.becomeFree();
        expect(answers()).toEqual(projects.map((_, at) => (at === lost ? "not-now" : "handled")));
        expect([...world.commands, ...world.read]).toEqual([
          words === "look" ? "turn: look" : "!deploy",
        ]);
        const { completions } = await world.view();
        expect(completions.map(({ outcome }) => outcome.kind)).toEqual([
          words === "look" ? "conversation" : "answered-command",
        ]);
      }
    }
  );
});

describe("a record that is gone or older than the mail", () => {
  const lastHandled = { kind: "last-handled", messageId: "m-old" } as const;
  const stored = { mail: { first_at: T0 - 1 } };

  test("of a lost record the agent is told once, and old mail says that it may be a repeat", async () => {
    const world = new World();
    const process = await world.startWithLostRecord();
    expect(process.mail.options.projectRecord).toBe("lost");
    process.mail.host.tellSession(lastHandled);
    await process.handle(message("m-1", "old", { mail: { first_at: T0 - 1 } }));
    await process.handle(personsMessage("m-2", "!deploy", { mail: { first_at: T0 - 1 } }));
    await process.handle(message("m-3", "new"));
    const next = await world.start();
    next.mail.host.tellSession(lastHandled);
    await world.settle();
    expect([...world.read].sort()).toEqual(
      [RECORD_LOST, `${MAY_BE_A_REPEAT}\nold`, `${MAY_BE_A_REPEAT}\n!deploy`, "new"].sort()
    );
    expect(world.commands).toEqual([]);
    expect(world.posts.map(({ result }) => result.body)).toEqual([COMMAND_NOT_RUN]);
    expect(next.mail.options.projectRecord).toBe("lost");
    await next.mail.host.save(
      news({ projectRecord: "fresh", notices: [{ kind: "mail-may-be-missing" }] })
    );
    expect((await world.start()).mail.options.projectRecord).toBe("fresh");
  });

  const relayed: NewRecord = {
    kind: "completion",
    payload: {
      identity: { sessionId: SESSION, source: "dispatch", eventId: "event-relay" },
      confirmation: "confirmed",
      outcome: { kind: "passed-over", shown: false, reason: "it came by the relay" },
    },
  };
  const begun: readonly {
    readonly after: string;
    readonly seeds?: readonly NewRecord[];
    readonly handledBefore?: readonly string[];
    readonly run?: (process: Process) => unknown;
  }[] = [
    { after: "the first time alone" },
    {
      after: "the first list",
      run: ({ mail }) => mail.host.save(news({ list: list("alerts") })),
    },
    { after: "ids of a replaced session", handledBefore: ["m-other"] },
    { after: "messages from the relay", seeds: [relayed] },
    {
      after: "a message of a role",
      run: (process) => process.giveRole(ROLE, roleCopy(message("m-role", "for the role"))),
    },
  ];
  test.each(begun)("a lost record is told at the second start, after $after", async (first) => {
    const world = new World(...(first.seeds ?? []));
    const opened = await world.start({ handledBefore: first.handledBefore });
    await first.run?.(opened);
    await world.settle();
    const earlier = world.read.length;
    await world.pass(MINUTE);
    const process = await world.start();
    process.mail.host.tellSession(lastHandled);
    await process.handle(personsMessage("m-2", "!deploy", stored));
    expect(world.read.slice(earlier).sort()).toEqual(
      [LOST_OR_PUT_BACK, `${MAY_BE_A_REPEAT}\n!deploy`].sort()
    );
    expect(world.commands).toEqual([]);
    expect(world.posts.map(({ result }) => result.body)).toEqual([COMMAND_NOT_RUN]);
    await process.handle(personsMessage("m-3", "!status", {}, { post: OTHER_POST }));
    expect(world.commands).toEqual(["!status"]);
    expect((await world.start()).mail.options.listConfirmedAt).toBe(T0);
  });

  test("a lost record that was told has no second line at the next start", async () => {
    const world = new World();
    await world.startWithLostRecord({ handledBefore: ["m-other"] });
    const { host } = (await world.start()).mail;
    host.tellSession(lastHandled);
    await world.settle();
    expect(world.read).toEqual([RECORD_LOST]);
  });

  const holdLoss = (world: World, saved: Promise<void>): void => {
    world.holdWrite = (batch) =>
      batch.some(({ kind }) => kind === "native-session") ? saved : undefined;
  };

  test("a Stop saves nothing of a waiting message before the lost record is saved", async () => {
    const world = new World();
    const process = await world.start();
    holdLoss(world, noWord());
    process.mail.host.tellSession(lastHandled);
    process.give(personsMessage("m-1", "look", stored));
    const cut = endOf(process.mail.stop());
    await world.settle();
    expect((await world.view()).completions).toEqual([]);
    world.holdWrite = () => undefined;
    const next = await world.start();
    expect(await cut).toBe("AbortError");
    next.mail.host.tellSession(lastHandled);
    await next.handle(personsMessage("m-2", "!deploy", stored, { post: OTHER_POST }));
    expect([...world.read].sort()).toEqual(
      [LOST_OR_PUT_BACK, `${MAY_BE_A_REPEAT}\n!deploy`].sort()
    );
    expect(world.commands).toEqual([]);
  });

  test("a Stop takes a waiting message back once the lost record is saved", async () => {
    const world = new World();
    const process = await world.start();
    const saved = Promise.withResolvers<void>();
    holdLoss(world, saved.promise);
    process.mail.host.tellSession(lastHandled);
    const key = process.give(personsMessage("m-1", "look", stored));
    const stopping = process.mail.stop();
    await world.settle();
    saved.resolve();
    await world.settle();
    expect((await stopping).map(({ end }) => end)).toEqual(["not-known"]);
    expect(process.answerTo(key)).toMatch(/^handled/);
    expect(world.read).toEqual([LOST_OR_PUT_BACK]);
  });

  test("the line on missing mail shows once for each news of it, beside the one on a lost record", async () => {
    const world = new World();
    const save = async (fields: Partial<SessionNews>, isLost = false) => {
      const { mail } = await (isLost ? world.startWithLostRecord() : world.start());
      await mail.host.save(news({ ...fields, notices: [{ kind: "mail-may-be-missing" }] }));
      await world.settle();
      return (await world.start()).mail.options.projectRecord;
    };
    const lines = () => world.read.filter((line) => line !== RECORD_LOST);
    const line = expect.stringContaining("Messages of the last three days may be missing");
    expect(await save({}, true)).toBe("lost");
    expect(lines()).toEqual([line]);
    expect(await save({ projectRecord: "fresh" })).toBe("fresh");
    expect(lines()).toEqual([line, line]);
    expect(await save({})).toBe("fresh");
    expect(lines()).toEqual([line, line, line]);
  });

  test.each(["after", "before"] as const)(
    "a lost record that is found %s a record of projects was saved leaves the newest one, and has one line on missing mail",
    async (when) => {
      for (const kill of [undefined, "before", "after"] as const) {
        const world = new World();
        const { mail } = await world.start();
        expect(mail.options.projectRecord).toBe("none");
        const first = news({ list: list("alerts"), projectRecord: "fresh" });
        if (when === "after") await mail.host.save(first);
        if (kill !== undefined) world.kill = { at: world.writes + 1, when: kill };
        mail.host.tellSession(lastHandled);
        await world.settle();
        world.kill = undefined;
        const { host } = kill === undefined ? mail : (await world.start()).mail;
        if (kill !== undefined) host.tellSession(lastHandled);
        await world.settle();
        if (when === "before") await host.save(first);
        await world.settle();
        expect([...world.read].sort()).toEqual([LAST_DAYS, LOST_OR_PUT_BACK].sort());
        await host.save(news({ projectRecord: "fresh, and ALPHA is lost" }));
        const next = (await world.start()).mail;
        expect(next.options.projectRecord).toBe("fresh, and ALPHA is lost");
        await next.host.save(news({ notices: [{ kind: "mail-may-be-missing" }] }));
        await world.settle();
        expect([...world.read].sort()).toEqual([LAST_DAYS, LOST_OR_PUT_BACK].sort());
      }
    }
  );

  test("a time in which the session could not see everything is told beside the lost record", async () => {
    const world = new World();
    const unseen = { kind: "mail-may-be-missing", since: T0, until: T0 + HOUR } as const;
    const { mail } = await world.startWithLostRecord();
    await mail.host.save(
      news({
        list: list("alerts"),
        projectRecord: "fresh",
        notices: [unseen, { kind: "mail-may-be-missing" }],
      })
    );
    await world.settle();
    const next = await world.start();
    expect(next.mail.options.projectRecord).toBe("fresh");
    await next.mail.host.save(news({ notices: [unseen] }));
    await world.settle();
    expect(world.read).toEqual([RECORD_LOST, UNSEEN, LAST_DAYS]);
  });

  const envoyKnewList = news({ list: list("alerts"), knewList: true });
  const startWithoutRecord = async (world: World): Promise<Process> => {
    const process = await world.start({ isRecordNew: true });
    await process.mail.host.save(envoyKnewList);
    return process;
  };
  const gapsGiven: readonly [string, (process: Process, world: World) => Promise<unknown>][] = [
    ["in the mailbox", (process) => process.handle(gap())],
    ["beside the list", ({ mail }) => mail.host.save(news({ gap: loss() }))],
    [
      "in both",
      async (process) => {
        await process.mail.host.save(news({ gap: loss() }));
        await process.handle(gap({ gap_id: LATER_GAP }));
      },
    ],
    ["at the next start", async (_, world) => (await world.start()).handle(gap())],
  ];
  test.each(gapsGiven)(
    "a session without a record, whose list Envoy knew, hears of the lost record once at a gap %s",
    async (_, give) => {
      const world = new World();
      await give(await startWithoutRecord(world), world);
      await world.settle();
      expect(world.read.filter((line) => line === RECORD_LOST)).toEqual([RECORD_LOST]);
      const next = await world.start();
      next.mail.host.tellSession(lastHandled);
      await next.handle(personsMessage("m-1", "!deploy", stored));
      expect(world.read).toContain(`${MAY_BE_A_REPEAT}\n!deploy`);
      expect(world.read).not.toContain(LOST_OR_PUT_BACK);
      expect(world.commands).toEqual([]);
    }
  );

  test.each([
    { which: "follows nothing", wished: [], startsAgain: false },
    { which: "has followed a topic since", wished: ["builds"], startsAgain: false },
    { which: "starts again before Envoy asks", wished: [], startsAgain: true },
  ])(
    "a session without a record that $which hears once that the list is lost that Envoy knew",
    async ({ wished, startsAgain }) => {
      const world = new World();
      let process = await world.start({ isRecordNew: true, startsFirst: true });
      await process.mail.host.save(news({ knewList: true }));
      const made = await handedOn(
        process.mail,
        wished.map((topic) => ({ topic, kind: "follow" as const }))
      );
      if (startsAgain) process = await world.start({ startsFirst: true });
      expect(await process.mail.host.wholeList()).toBe("not-known");
      await process.mail.host.save(news({ followsGone: true }));
      await world.settle();
      const next = await world.start({ startsFirst: true });
      expect(await next.mail.host.wholeList()).toEqual(made);
      await world.settle();
      expect(world.read).toEqual([FOLLOWS_GONE]);
    }
  );

  test("a session without a record follows the list again that Envoy still has", async () => {
    const world = new World();
    const { host } = (await world.start({ isRecordNew: true, startsFirst: true })).mail;
    await host.save(envoyKnewList);
    expect(await host.wholeList()).toMatchObject([{ topic: "alerts", kind: "follow" }]);
  });

  test.each([
    { which: "shows nothing from before", hasNoPast: true, knewList: false, isLost: false },
    {
      which: "shows nothing from before, and starts again before the answer,",
      hasNoPast: true,
      knewList: false,
      startsAgain: true,
      isLost: false,
    },
    { which: "may have a past", hasNoPast: false, knewList: false, isLost: true },
    { which: "had a list that Envoy knew", hasNoPast: true, knewList: true, isLost: true },
  ])(
    "a session without a record that cannot say that it is new and that $which hears that the list is lost: $isLost",
    async ({ hasNoPast, knewList, startsAgain = false, isLost }) => {
      const world = new World();
      let process = await world.start({ isRecordNew: true, hasNoPast });
      await process.mail.host.save(news({ listWasAsked: true, knewList }));
      if (startsAgain) process = await world.start();
      const answer = await process.mail.host.wholeList();
      expect(answer).toEqual(isLost ? "not-known" : []);
      if (isLost) await process.mail.host.save(news({ followsGone: true }));
      await world.settle();
      expect(world.read).toEqual(isLost ? [FOLLOWS_GONE] : []);
    }
  );

  test("a gap and a message beside it wait until the lost record is saved", async () => {
    const world = new World();
    const process = await startWithoutRecord(world);
    const saved = Promise.withResolvers<void>();
    holdLoss(world, saved.promise);
    const lost = process.give(gap());
    const old = process.give(message("m-1", "old", stored));
    await world.settle();
    expect([process.answerTo(lost), process.answerTo(old), world.read]).toEqual([
      undefined,
      undefined,
      [],
    ]);
    holdLoss(world, Promise.resolve());
    saved.resolve();
    await world.settle();
    expect([process.answerTo(lost), process.answerTo(old)]).toEqual(["handled", "handled"]);
    expect(world.read).toContain(`${MAY_BE_A_REPEAT}\nold`);
  });

  const noLoss: readonly [string, (world: World) => Promise<unknown>][] = [
    [
      "whose list Envoy did not know",
      async (world) => {
        const { mail } = await world.start({ isRecordNew: true });
        await mail.host.save(news({ list: list("alerts"), knewList: false }));
      },
    ],
    [
      "with a record from before this start",
      async (world) => (await world.start()).mail.host.save(envoyKnewList),
    ],
    [
      "that has handled a message since",
      async (world) => (await startWithoutRecord(world)).handle(message("m-1", "hello")),
    ],
  ];
  test.each(noLoss)(
    "a session %s hears of a gap in its mailbox, and of no lost record",
    async (_, begin) => {
      const world = new World();
      await begin(world);
      const process = await world.start();
      expect(await process.handle(gap())).toBe("handled");
      expect(world.read).not.toContain(RECORD_LOST);
      expect((await world.view()).native.recordLostAt).toBeUndefined();
    }
  );

  test("a line in the conversation counts as handled after its record was lost", async () => {
    const world = new World();
    await (await world.start()).handle(message("m-1", "hello", { mail: { first_at: T0 - 1 } }));
    world.loseRecord();
    const process = await world.startWithLostRecord();
    const item = message("m-1", "hello", { mail: { first_at: T0 - 1 } });
    expect(await process.handle(item)).toBe("handled");
    expect(world.read.filter((line) => line !== RECORD_LOST)).toEqual(["hello"]);
    expect(world.read).toContain(RECORD_LOST);
  });

  test("a record with a message of the session, but not the last handled one, was put back", async () => {
    const world = new World();
    await (await world.start()).handle(message("m-1", "known"));
    for (let start = 0; start < 2; start += 1) {
      const { host } = (await world.start()).mail;
      host.tellSession(lastHandled);
      await world.settle();
    }
    expect(world.read).toEqual(["known", PUT_BACK]);
  });

  test("a conversation put back to before its first own message is told once, and a command sent later runs at the next start", async () => {
    for (const when of ["before", "after"] as const) {
      const world = new World();
      await world.start();
      const point = world.store.raw.length;
      await world.pass(MINUTE);
      await (await world.start()).handle(message("m-old", "handled"));
      world.store.raw.length = point;

      const found = await world.start();
      const earlier = world.read.length;
      world.kill = { at: world.writes + 1, when };
      found.mail.host.tellSession(lastHandled);
      await world.settle();
      expect(found.isAlive).toBe(false);
      (await world.start()).mail.host.tellSession(lastHandled);
      await world.settle();
      expect(world.read.slice(earlier)).toEqual([LOST_OR_PUT_BACK]);

      const next = await world.start();
      const writes = world.writes;
      next.mail.host.tellSession(lastHandled);
      await world.settle();
      expect(world.writes).toBe(writes);
      const sentNow = { mail: { first_at: T0 + 2 * MINUTE } };
      await next.handle(personsMessage("m-2", "!status", sentNow));
      expect(world.commands).toEqual(["!status"]);
      expect(world.read.slice(earlier)).toEqual([LOST_OR_PUT_BACK]);
    }
  });

  const nameLast = async (world: World, messageId: string): Promise<void> => {
    (await world.start()).mail.host.tellSession({ kind: "last-handled", messageId });
    await world.settle();
  };

  test("each time that a conversation is put back is told once", async () => {
    const world = new World();
    await world.start();
    const opened = world.store.raw.length;
    await world.pass(MINUTE);
    await (await world.start()).handle(message("m-1"));
    world.store.raw.length = opened;
    await nameLast(world, "m-1");
    await nameLast(world, "m-1");
    expect(world.read).toEqual(["m-1", LOST_OR_PUT_BACK]);

    const found = world.store.raw.length;
    await (await world.start()).handle(message("m-2"));
    world.store.raw.length = found;
    await nameLast(world, "m-2");
    await nameLast(world, "m-2");
    expect(world.read).toEqual(["m-1", LOST_OR_PUT_BACK, "m-2", LOST_OR_PUT_BACK]);
  });

  test("after a missing record and the message that Envoy named for it, a conversation that is put back is told", async () => {
    const world = new World();
    const { mail } = await world.startWithLostRecord();
    mail.host.tellSession(lastHandled);
    await world.settle();
    expect(world.read).toEqual([RECORD_LOST]);
    expect((await world.view()).native.messageIds.has("m-old")).toBe(true);

    const found = world.store.raw.length;
    await (await world.start()).handle(message("m-1"));
    world.store.raw.length = found;
    await nameLast(world, "m-1");
    expect(world.read).toEqual([RECORD_LOST, "m-1", LOST_OR_PUT_BACK]);
  });

  test("a command from between the first opening and the finding runs once", async () => {
    const world = new World();
    await world.start();
    await world.pass(MINUTE);
    const process = await world.start();
    process.mail.host.tellSession(lastHandled);
    const between = personsMessage("m-2", "!status", { mail: { first_at: T0 + MINUTE / 2 } });
    await process.handle(between);
    await process.handle(between);
    expect(world.commands).toEqual(["!status"]);
    expect(world.read).toEqual([LOST_OR_PUT_BACK]);
  });

  test("a line on missing mail does not wait for the message that Envoy names", async () => {
    const world = new World();
    await world.start();
    await world.pass(MINUTE);
    const { host } = (await world.start()).mail;
    const unseen = { kind: "mail-may-be-missing", since: T0, until: T0 + HOUR } as const;
    await host.save(news({ list: list("alerts"), notices: [unseen] }));
    await world.settle();
    expect(world.read).toEqual([UNSEEN]);
    host.tellSession(lastHandled);
    await world.settle();
    await host.save(news({ notices: [unseen] }));
    await world.settle();
    expect(world.read).toEqual([UNSEEN, LOST_OR_PUT_BACK]);
  });
});

describe("what a start gives back", () => {
  test("the list as it was saved, and beside it the changes that have no answer", async () => {
    const world = new World();
    const { mail } = await world.start();
    await handedOn(mail, [{ topic: "early", kind: "follow" }]);
    await mail.host.save(
      news({
        list: list("alerts", "deploys"),
        pathChangeSaved: "move-3",
        projectRecord: "opaque \u0000 text",
      })
    );
    const [ended] = await handedOn(mail, [{ topic: "alerts", kind: "unfollow" }]);
    const { options } = (await world.start()).mail;
    expect(options).toMatchObject({
      savedList: { at: AT, topics: ["alerts", "deploys"] },
      pathChangeSaved: "move-3",
      projectRecord: "opaque \u0000 text",
      isNew: false,
      listWasAsked: false,
    });
    expect(options.changes.map(({ topic, kind }) => [topic, kind])).toEqual([
      ["early", "follow"],
      ["alerts", "unfollow"],
    ]);
    expect(options.changes[1]).toEqual(ended);
    expect([...(savedFollows(await world.view()).state?.topics ?? [])].sort()).toEqual([
      "deploys",
      "early",
    ]);
  });

  test("the last time that the list stood, or without one the time of the first opening", async () => {
    const world = new World();
    const first = await world.start();
    expect(first.mail.options.savedList).toBeUndefined();
    expect(first.mail.options.listConfirmedAt).toBe(T0);
    await world.pass(MINUTE);
    await first.mail.host.save(news({ list: list("alerts") }));
    const second = await world.start();
    expect(second.mail.options.listConfirmedAt).toBe(T0);
    await second.handle(message("m-1"));
    expect((await world.view()).native.listConfirmedAt).toBeUndefined();
    world.mailTimes = { listConfirmedAt: T0 + HOUR };
    await second.handle(message("m-2"));
    const third = await world.start();
    expect(third.mail.options.listConfirmedAt).toBe(T0 + HOUR);
    await third.handle(message("m-3"));
    expect((await world.start()).mail.options.listConfirmedAt).toBe(T0 + HOUR);
  });

  test("a start that stops before its first save leaves its time to the next one", async () => {
    const world = new World();
    const unseen = (since: number) =>
      news({
        list: list("alerts"),
        notices: [{ kind: "mail-may-be-missing", since, until: T0 + HOUR }],
      });
    const first = await world.start();
    world.kill = { at: world.writes + 1, when: "before" };
    const cut = endOf(first.mail.host.save(unseen(first.mail.options.listConfirmedAt)));
    await world.settle();
    expect(first.isAlive).toBe(false);
    expect(await cut).toBe("AbortError");
    await world.pass(20 * MINUTE);
    const { host, options } = (await world.start()).mail;
    expect(options.savedList).toBeUndefined();
    expect(options.listConfirmedAt).toBe(T0);
    await host.save(unseen(options.listConfirmedAt));
    await world.settle();
    expect(world.read).toEqual([UNSEEN]);
  });

  test("the mail does not open while the store does not take its first time", async () => {
    const world = new World();
    world.store.setOutage("append");
    const process = await world.start();
    await world.pass(MINUTE);
    expect(() => process.mail).toThrow("the host did not open");
    world.store.setOutage();
    await world.pass(1_000);
    expect(process.mail.options.listConfirmedAt).toBe(T0);
    expect((await world.view()).native.connectedAt).toBe(T0);
  });

  test("a program that ends at the save of its first time has not opened the mail", async () => {
    for (const [when, time] of [
      ["before", T0 + 20 * MINUTE],
      ["after", T0],
    ] as const) {
      const world = new World();
      world.kill = { at: 1, when };
      const killed = await world.start();
      expect(killed.isAlive).toBe(false);
      expect(() => killed.mail).toThrow("the host did not open");
      await world.pass(20 * MINUTE);
      expect((await world.start()).mail.options.listConfirmedAt).toBe(time);
    }
  });

  test("a confirmation from before a stay on the old path counts, with a saved list and without", async () => {
    for (const topics of [["alerts"], undefined]) {
      const world = new World();
      const process = await world.start();
      if (topics !== undefined) await process.mail.host.save(news({ list: list(...topics) }));
      world.mailTimes = { listConfirmedAt: T0 + HOUR };
      await process.handle(message("m-1"));
      world.seed(follows("reviews"));
      await world.pass(9 * HOUR);
      const { options } = (await world.start()).mail;
      expect(options.savedList?.topics).toEqual(topics);
      expect(options.listConfirmedAt).toBe(T0 + HOUR);
    }
  });

  test("after a lost record, the time at which the newest loss was noticed", async () => {
    const world = new World();
    await (await world.start()).mail.host.save(news({ list: list("alerts") }));
    for (const [lostAt, words] of [
      [T0 + HOUR, ONE],
      [T0 + 2 * HOUR, "2026-12-27T14:00:00Z"],
    ] as const) {
      await world.pass(lostAt - world.timeline.now());
      world.loseRecord();
      const { mail } = await world.startWithLostRecord();
      expect(mail.options.savedList).toBeUndefined();
      expect(mail.options.listConfirmedAt).toBe(lostAt);
      await world.pass(MINUTE);
      await mail.host.save(news({ list: list("alerts") }));
      await world.pass(MINUTE);

      const { host, options } = (await world.start()).mail;
      const since = options.listConfirmedAt;
      const back = { kind: "project-back", project: "ALPHA", since, until: T0 + 3 * HOUR } as const;
      await host.save(news({ list: list("alerts"), notices: [back] }));
      await world.settle();
      expect(world.read.at(-1)).toBe(
        `This session can see project ALPHA again. Messages of it from ${words} or earlier to 2026-12-27T15:00:00Z may be missing, and any that this session had not read at ${words}.`
      );
      const { native } = await world.view();
      expect(native.connectedAt).toBe("not-known");
      expect(native.listConfirmedAt).toBeUndefined();
    }
  });

  test("a loss since a lost record says 'or earlier', also after a later confirmation, and a new one does not", async () => {
    const TWO = "2026-12-27T14:00:00Z";
    const world = new World();
    const first = await world.startWithLostRecord();
    expect(first.mail.options.listConfirmedAt).toBe(T0);
    await first.mail.host.save(news({ list: list("alerts") }));
    world.mailTimes = { listConfirmedAt: T0 + HOUR };
    await first.handle(message("m-1"));

    const { host, options } = (await world.start()).mail;
    expect(options.listConfirmedAt).toBe(T0 + HOUR);
    const earlier = world.read.length;
    for (const since of [T0, T0 + HOUR]) {
      const times = { since, until: T0 + 2 * HOUR };
      await host.save(
        news({
          notices: [
            { kind: "project-back", project: "ALPHA", ...times },
            { kind: "mail-may-be-missing", ...times },
          ],
        })
      );
      await world.settle();
    }
    expect(world.read.slice(earlier)).toEqual([
      `This session can see project ALPHA again. Messages of it from ${NOON} or earlier to ${TWO} may be missing, and any that this session had not read at ${NOON}.`,
      `For a time, this session could not see everything that it may see. Messages from ${NOON} or earlier to ${TWO} may be missing, and any that this session had not read at ${NOON}.`,
      `This session can see project ALPHA again. Messages of it from ${ONE} to ${TWO} may be missing, and any that this session had not read at ${ONE}.`,
      `For a time, this session could not see everything that it may see. Messages from ${ONE} to ${TWO} may be missing, and any that this session had not read at ${ONE}.`,
    ]);
  });

  test.each([
    ["a lost record", true],
    ["an existing session's first opening", false],
  ] as const)(
    "a loss since %s says 'or earlier' also where a later confirmation has the same millisecond",
    async (_start, isLost) => {
      const world = new World();
      const first = await (isLost ? world.startWithLostRecord() : world.start());
      expect(first.mail.options.listConfirmedAt).toBe(T0);
      world.mailTimes = { listConfirmedAt: T0 };
      await first.handle(message("m-1"));
      expect((await world.view()).native.listConfirmedAt).toBe(T0);

      const { host, options } = (await world.start()).mail;
      const since = options.listConfirmedAt;
      const back = { kind: "project-back", project: "ALPHA", since, until: T0 + HOUR } as const;
      await host.save(news({ notices: [back] }));
      await world.settle();
      expect(since).toBe(T0);
      expect(world.read.at(-1)).toBe(sessionWords(back, true));
    }
  );

  test("a loss since an existing session's first opening says 'or earlier' whatever is saved after it, and one since a new session's first start never does", async () => {
    const times = { since: T0, until: T0 + HOUR };
    const closing = news({
      list: list("alerts"),
      notices: [
        { kind: "project-back", project: "ALPHA", ...times },
        { kind: "mail-may-be-missing", ...times },
      ],
    });
    const told = async (startsFirst: boolean, kill?: World["kill"]) => {
      const world = new World();
      world.kill = kill;
      let process = await world.start({ startsFirst });
      if (kill !== undefined) process = await world.start({ startsFirst });
      await process.mail.host.save(news({ list: list("alerts"), projectRecord: "ALPHA is gone" }));
      world.mailTimes = { listConfirmedAt: T0 + MINUTE };
      await process.handle(message("m-1"));

      const { host, options } = (await world.start()).mail;
      expect(options.projectRecord).toBe("ALPHA is gone");
      expect(options.listConfirmedAt).toBe(T0 + MINUTE);
      const earlier = world.read.length;
      await host.save(closing);
      await world.settle();
      return world.read.slice(earlier);
    };
    const lines = (from: string) => [
      `This session can see project ALPHA again. Messages of it from ${from} to ${ONE} may be missing, and any that this session had not read at ${NOON}.`,
      `For a time, this session could not see everything that it may see. Messages from ${from} to ${ONE} may be missing, and any that this session had not read at ${NOON}.`,
    ];

    expect(await told(false)).toEqual(lines(`${NOON} or earlier`));
    expect(await told(false, { at: 1, when: "after" })).toEqual(lines(`${NOON} or earlier`));
    expect(await told(true)).toEqual(lines(NOON));

    const world = new World();
    await (await world.start({ startsFirst: true })).mail.host.save(closing);
    await world.settle();
    expect(world.read).toEqual(lines(NOON));
  });

  test("what the agent changed on the relay is the whole list after the move back", async () => {
    const world = new World();
    await (await world.start()).mail.host.save(news({ list: list("t-1") }));
    const onRelay = followChange(savedFollows(await world.view()).state, {
      topics: ["t-4"],
      unfollowed: ["t-1"],
    });
    if (onRelay === undefined) throw new Error("the relay changed nothing");
    world.seed({ kind: "follow-change", payload: onRelay });
    const { host, options } = (await world.start()).mail;
    expect(options.savedList).toEqual({ at: AT, topics: ["t-1"] });
    expect(options.changes).toEqual([]);
    expect(await host.wholeList()).toEqual([
      { id: expect.any(String), topic: "t-4", kind: "follow", wasFollowed: true },
    ]);
  });

  test("an answer strikes only its own changes, and a newer word on the topic stays", async () => {
    const world = new World(follows());
    const { mail } = await world.start();
    const [first] = await handedOn(mail, [{ topic: "deploys", kind: "follow" }]);
    await handedOn(mail, [{ topic: "deploys", kind: "unfollow" }]);
    await mail.host.save(news({ answered: [first?.id ?? ""], list: list("deploys") }));
    const { native } = await world.view();
    expect(native.changes.size).toBe(1);
    expect(native.list?.topics).toEqual(["deploys"]);
    expect(savedFollows(await world.view()).state?.topics).toEqual([]);
  });

  const made = { id: "list-a:deploys", topic: "deploys", kind: "follow" } as const;
  const topicsOf = async (world: World) =>
    [...(savedFollows(await world.view()).state?.topics ?? [])].sort();
  const marked = (changes: readonly TopicChange[]) =>
    changes.filter(({ wasFollowed }) => wasFollowed === true).map(({ topic }) => topic);
  const followedAgain = (topic: string) =>
    `This session follows ${topic} again. Another program of this session changed its topics, or Envoy lost a change. Messages of this topic may be missing. Unfollow it if you do not need it.`;
  const elsewhere = { topic: "deploys", reason: "changed_elsewhere" } as const;
  const NEWER = { ...AT, listSeq: AT.listSeq + 1n };
  const newer = (...topics: readonly string[]) => ({ ...list(...topics), at: NEWER });
  const later = (after: bigint, ...topics: readonly string[]) => ({
    ...list(...topics),
    at: { ...NEWER, listSeq: NEWER.listSeq + after },
  });
  const goneElsewhere = (topic: string) => ({ topic, reason: "changed_elsewhere" }) as const;
  const holdFirst = (world: World, isIt: (news: NativeSessionPayload) => boolean) => {
    const free = Promise.withResolvers<void>();
    world.holdWrite = (batch) => {
      if (!batch.some((record) => isIt(newsOf(record) ?? {}))) return undefined;
      world.holdWrite = () => undefined;
      return free.promise;
    };
    return free;
  };

  const handedTo = ({ handed }: World) => handed.map(({ kind, topic }) => `${kind} ${topic}`);
  const registryOf = (world: World, mail: Process["mail"], handed: TopicChange[] = world.handed) =>
    createNativeRegistry({
      sessionID: BINDING.sessionId,
      clientInstanceID: "instance",
      native: {
        change: (...[changes, when]: Parameters<NativeRegistryOptions["native"]["change"]>) =>
          mail.change(changes, (given) => void handed.push(...given), when),
      } as unknown as NativeRegistryOptions["native"],
      view: () => world.view(),
      directory: () => "/work",
      listener: {} as NativeRegistryOptions["listener"],
      wasNative: () => true,
      clock: systemClock,
      began: () => undefined,
      ended: () => undefined,
      roleMoved: () => undefined,
    });

  test("the first list leaves a topic that was followed on the relay alone, and Envoy is asked for it at once", async () => {
    const world = new World(follows("alerts", "deploys"));
    const { host } = (await world.start()).mail;
    await host.save(news({ list: list("alerts") }));
    expect({
      asked: handedTo(world),
      saved: await topicsOf(world),
      open: [...(await world.view()).native.changes.values()],
    }).toEqual({
      asked: ["follow deploys"],
      saved: ["alerts", "deploys"],
      open: [...world.handed],
    });
  });

  test.each(["before the list", "while the list is being saved", "right after the list"] as const)(
    "a topic that the first list lacks is asked of Envoy once, also where a registration comes %s",
    async (when) => {
      const world = new World(follows("alerts", "deploys"));
      const { mail } = await world.start();
      const registry = registryOf(world, mail);
      const register = () => registry.follow(["alerts", "deploys"]);
      if (when === "before the list") await register();
      const free = holdFirst(world, (saved) => saved.list !== undefined);
      const saving = mail.host.save(news({ list: list("alerts") }));
      await world.settle();
      if (when === "while the list is being saved") await register();
      free.resolve();
      await saving;
      await register();
      expect(handedTo(world)).toEqual(["follow deploys"]);
    }
  );

  test.each([
    { how: "refuses it", refused: true, answered: true, saved: ["alerts"] },
    {
      how: "answers the ask, and its list lacks it still",
      refused: false,
      answered: true,
      saved: ["alerts"],
    },
    {
      how: "gives its list again before its answer",
      refused: false,
      answered: false,
      saved: ["alerts", "deploys"],
    },
  ])(
    "a topic that Envoy's list lacks is asked for once where Envoy $how",
    async ({ refused, answered, saved }) => {
      const world = new World(follows("alerts", "deploys"));
      const { host } = (await world.start()).mail;
      await host.save(news({ list: list("alerts") }));
      const ids = world.handed.map(({ id }) => id);
      await host.save(
        news({
          list: newer("alerts"),
          answered: answered ? ids : [],
          refused: refused ? [{ topic: "deploys", reason: "not_allowed" }] : [],
        })
      );
      await host.save(news({ list: { ...list("alerts"), at: { ...AT, listSeq: 9n } } }));
      expect({ asked: handedTo(world), saved: await topicsOf(world) }).toEqual({
        asked: ["follow deploys"],
        saved: [...saved],
      });
    }
  );

  test.each([
    { word: "with a list", listed: { list: newer("alerts") } },
    { word: "without a list", listed: {} },
  ])(
    "a person's end that comes $word ends a topic that Envoy is asked for by its list",
    async ({ listed }) => {
      const world = new World(follows("alerts", "deploys"));
      const { host } = (await world.start()).mail;
      await host.save(news({ list: list("alerts") }));
      const takenOff = [{ topic: "deploys", reason: "person" }];
      await host.save(news({ ...listed, takenOff }));
      expect({ asked: handedTo(world), saved: await topicsOf(world) }).toEqual({
        asked: ["follow deploys"],
        saved: ["alerts"],
      });
    }
  );

  test.each([
    { topic: "with a saved ask keeps its time", asked: ["deploys"] },
    { topic: "without one gets none", asked: [] },
  ])(
    "the ask for a topic that Envoy's list lacks is no new ask of the agent: a topic $topic",
    async ({ asked }) => {
      const world = new World(follows("alerts", "deploys"), {
        kind: "follow-change",
        payload: { operation: "change", added: { asked }, removed: {} },
      });
      const { host } = (await world.start()).mail;
      const askedAt = async () => savedFollows(await world.view()).lastAskAt.get("deploys");
      const before = await askedAt();
      await world.pass(1_000);
      await host.save(news({ list: list("alerts") }));
      expect({
        isKnown: before !== undefined,
        now: await askedAt(),
        asked: handedTo(world),
      }).toEqual({ isKnown: asked.length > 0, now: before, asked: ["follow deploys"] });
    }
  );

  test("a topic that Envoy's list lacks is not asked for again, by a list or a registration, where the listener has answered for the ask", async () => {
    const world = new World(follows("alerts", "deploys"));
    const { mail } = await world.start();
    await mail.host.save(news({ list: list("alerts") }));
    await world.relayRecords().followsAnswered(["alerts", "deploys"]);
    await mail.host.save(news({ list: newer("alerts") }));
    await registryOf(world, mail).follow(["alerts", "deploys"]);
    expect(handedTo(world)).toEqual(["follow deploys"]);
  });

  describe("an ask that another native process of the session saved", () => {
    const openIn = async (world: World) => [...(await world.view()).native.changes.values()];
    async function askedByAnother(ask: "a list" | "the agent", isClosed: boolean) {
      const world = new World(ask === "a list" ? follows("alerts", "deploys") : follows("alerts"));
      const handed: TopicChange[] = [];
      const { mail } = await world.start({ handOn: (changes) => void handed.push(...changes) });
      const other = await world.openBeside();
      await other.mail.host.save(news({ list: list("alerts") }));
      if (ask === "the agent")
        world.handed.push(...(await handedOn(other.mail, [{ topic: "deploys", kind: "follow" }])));
      const asked = [...world.handed];
      if (isClosed) await world.relayRecords().followsAnswered(["alerts", "deploys"]);
      const register = () => registryOf(world, mail, handed).follow(["alerts", "deploys"]);
      return { world, mail, other, handed, asked, register };
    }

    test.each([
      { ask: "a list", by: "list", isClosed: false },
      { ask: "a list", by: "registration", isClosed: false },
      { ask: "the agent", by: "list", isClosed: false },
      { ask: "the agent", by: "registration", isClosed: false },
      { ask: "a list", by: "list", isClosed: true },
      { ask: "a list", by: "registration", isClosed: true },
    ] as const)(
      "for $ask, and did not send before it ended, goes to Envoy with this one's next $by, as the same change (listener answered: $isClosed)",
      async ({ ask, by, isClosed }) => {
        const { world, mail, other, handed, asked, register } = await askedByAnother(ask, isClosed);
        const open = await openIn(world);
        other.end();
        if (by === "list") await mail.host.save(news({ list: newer("alerts") }));
        else await register();
        const idsOf = (changes: readonly TopicChange[]) =>
          changes.map(({ id, kind, topic }) => ({ id, kind, topic }));
        expect({ handed: idsOf(handed), open: await openIn(world) }).toEqual({
          handed: idsOf(asked),
          open,
        });
        expect(asked).toHaveLength(1);
      }
    );

    test("is given to Envoy once by each process that lives on, and once Envoy has listed the topic, it is saved once and the agent hears nothing", async () => {
      const { world, mail, other, handed, asked, register } = await askedByAnother("a list", false);
      const registerOther = () => registryOf(world, other.mail).follow(["alerts", "deploys"]);
      for (const after of [1n, 2n, 3n]) {
        for (const each of [mail, other.mail])
          await each.host.save(news({ list: later(after, "alerts") }));
        await register();
        await registerOther();
      }
      const byEach = [handed, world.handed].map((changes) => changes.map(({ id }) => id));
      const answered = asked.map(({ id }) => id);
      for (const each of [mail, other.mail])
        await each.host.save(news({ list: later(4n, "alerts", "deploys"), answered }));
      await register();
      await registerOther();
      const view = await world.view();
      expect({
        byEach,
        after: [handed.length, world.handed.length],
        saved: await topicsOf(world),
        told: [...view.native.notices.values()],
      }).toEqual({
        byEach: [answered, answered],
        after: [1, 1],
        saved: ["alerts", "deploys"],
        told: [],
      });
    });
  });

  describe("a topic of which a follow is open", () => {
    const FOLLOW = [{ topic: "deploys", kind: "follow" }] as const;
    const UNFOLLOW = [{ topic: "deploys", kind: "unfollow" }] as const;
    const SPELLINGS = ["CORE-1", "CORE.CORE-1"].map(
      (key) => `notifications.dispatch.issue.${key}.message`
    ) as [string, string];
    const named = (changes: readonly TopicChange[]) =>
      changes.map(({ kind, topic }) => `${kind} ${topic}`);
    const idsOf = (changes: readonly TopicChange[]) => changes.map(({ id }) => id);
    const toldIn = async (world: World) =>
      [...(await world.view()).native.notices.values()].map(({ text }) => text);

    async function twoProcesses(...seeds: readonly NewRecord[]) {
      const world = new World(...seeds);
      const handed: TopicChange[] = [];
      const { mail } = await world.start({ handOn: (changes) => void handed.push(...changes) });
      return { world, handed, mail, other: (await world.openBeside()).mail };
    }

    async function askedBy(ask: "a list" | "the agent" | "the library") {
      const topics = ask === "the agent" ? ["alerts"] : ["alerts", "deploys"];
      const opened = await twoProcesses(follows(...topics));
      const { mail, handed } = opened;
      const changes = ask === "the library" ? [made] : [];
      await mail.host.save(news({ list: list("alerts"), changes }));
      const byAgent = ask === "the agent" ? await handedOn(mail, FOLLOW) : [];
      const asked = idsOf([...handed.splice(0), ...byAgent, ...changes]);
      return { ...opened, asked };
    }

    const ASKS = ["a list", "the agent", "the library"] as const;
    const LEAVES = [
      { left: "on the relay", unfollows: 1 },
      { left: "on the relay, once the listener has answered for the follow", unfollows: 1 },
      { left: "on the native path, and Envoy hears that before the follow", unfollows: 1 },
      { left: "on the native path, and hears of both in one answer", unfollows: 1 },
      { left: "on the native path, and Envoy hears that after the follow", unfollows: 0 },
    ] as const;
    test.each(
      ASKS.flatMap((ask) => LEAVES.map((row) => ({ ask, ...row }))).filter(
        ({ ask, left }) => ask !== "the library" || !left.endsWith("answered for the follow")
      )
    )(
      "by $ask stays ended where another process leaves it $left",
      async ({ ask, left, unfollows }) => {
        const { world, handed, mail, other, asked } = await askedBy(ask);
        const isNative = left.startsWith("on the native path");
        if (left.endsWith("answered for the follow"))
          await world.relayRecords().followsAnswered(["alerts", "deploys"]);
        if (!isNative) await world.relayRecords().saveFollows({ topics: ["alerts"] });
        const unfollowed = isNative ? idsOf(await handedOn(other, UNFOLLOW)) : [];
        const before = { list: later(1n, "alerts"), answered: unfollowed };
        if (left.endsWith("before the follow")) await other.host.save(news(before));
        if (left.endsWith("in one answer"))
          await other.host.save(news({ ...before, list: later(1n, "alerts", "deploys") }));
        await mail.host.save(news({ list: later(2n, "alerts", "deploys"), answered: asked }));
        const between = await topicsOf(world);
        const answered = [...unfollowed, ...idsOf([...handed, ...world.handed])];
        await mail.host.save(news({ list: later(3n, "alerts"), answered }));
        await registryOf(world, mail, handed).follow(await topicsOf(world));
        expect({
          between,
          saved: await topicsOf(world),
          sent: named([...handed, ...world.handed]),
          open: [...(await world.view()).native.changes.values()],
          told: await toldIn(world),
        }).toEqual({
          between: ["alerts"],
          saved: ["alerts"],
          sent: unfollows === 1 ? ["unfollow deploys"] : [],
          open: [],
          told: [],
        });
      }
    );

    test("gets one unfollow where each process hears that Envoy has it after it was left", async () => {
      const { world, handed, mail, other, asked } = await askedBy("the agent");
      await world.relayRecords().saveFollows({ topics: ["alerts"] });
      await other.host.save(news({ list: later(1n, "alerts", "deploys") }));
      await mail.host.save(news({ list: later(1n, "alerts", "deploys"), answered: asked }));
      await mail.host.save(news({ list: later(1n, "alerts", "deploys") }));
      expect({
        sent: named([...handed, ...world.handed]),
        saved: await topicsOf(world),
        told: await toldIn(world),
      }).toEqual({ sent: ["unfollow deploys"], saved: ["alerts"], told: [] });
    });

    test.each(
      (["on the relay", "on the native path"] as const).flatMap((left) =>
        (["here", "there", "on the relay"] as const).map((again) => ({ left, again }))
      )
    )(
      "stays where another process leaves it $left and the agent then follows it again $again",
      async ({ left, again }) => {
        const { world, handed, mail, other, asked } = await askedBy("the agent");
        const relay = world.relayRecords();
        if (left === "on the relay") await relay.saveFollows({ topics: ["alerts"] });
        else {
          const answered = idsOf(await handedOn(other, UNFOLLOW));
          await other.host.save(news({ list: later(1n, "alerts"), answered }));
        }
        if (again === "on the relay") await relay.saveFollows({ topics: ["alerts", "deploys"] });
        else await handedOn(again === "here" ? mail : other, FOLLOW);
        await mail.host.save(news({ list: later(2n, "alerts", "deploys"), answered: asked }));
        expect({
          saved: await topicsOf(world),
          unfollows: [...handed, ...world.handed].filter(({ kind }) => kind === "unfollow"),
          told: await toldIn(world),
        }).toEqual({ saved: ["alerts", "deploys"], unfollows: [], told: [] });
      }
    );

    const takenOver = (unfollowed?: readonly string[]): NewRecord => ({
      kind: "follow-change",
      payload: { operation: "replace", takenFrom: "asked@1", topics: ["alerts"], unfollowed },
    });
    const [OLDER, NEWEST] = SPELLINGS;
    const STANDS: readonly {
      readonly what: string;
      readonly saved?: readonly string[];
      readonly topic?: string;
      readonly byLibrary?: true;
      readonly relay?: readonly string[];
      readonly seed?: NewRecord;
      readonly listed?: string;
    }[] = [
      { what: "no list is saved yet" },
      { what: "no list is saved yet, and the library itself made the follow", byLibrary: true },
      { what: "another process saves a first list without it", relay: ["alerts"] },
      {
        what: "a start takes the topics of envoy-agent over, and they lack it",
        saved: ["alerts"],
        seed: takenOver(),
      },
      {
        what: "a start takes the topics of envoy-agent over, and it was left there",
        saved: ["alerts"],
        seed: takenOver(["deploys"]),
      },
      {
        what: "another process replaces its older spelling by its newer one",
        saved: ["alerts"],
        topic: OLDER,
        relay: ["alerts", NEWEST],
        listed: NEWEST,
      },
      {
        what: "it is the session's own address, and another process saves a list without it",
        saved: ["alerts"],
        topic: OWN_TOPIC,
        relay: ["alerts"],
      },
    ];
    test.each(STANDS)(
      "stays, here and for the next start, where $what",
      async ({ saved, topic = "deploys", byLibrary, relay, seed, listed = topic }) => {
        const { world, handed, mail } = await twoProcesses(
          ...(saved === undefined ? [] : [follows(...saved)])
        );
        if (byLibrary) await mail.host.save(news({ changes: [made] }));
        else await handedOn(mail, [{ topic, kind: "follow" }]);
        if (relay !== undefined) await world.relayRecords().saveFollows({ topics: [...relay] });
        if (seed !== undefined) world.seed(seed);
        const { options, host } = (await world.start()).mail;
        const open = named(options.changes);
        await host.save(news({ list: list("alerts", listed) }));
        expect({
          open,
          saved: (await topicsOf(world)).includes(listed),
          sent: named([...handed, ...world.handed]),
        }).toEqual({ open: [`follow ${topic}`], saved: true, sent: [] });
      }
    );

    test.each(["on the relay", "on the native path"] as const)(
      "stays ended where another process leaves it %s before the first list",
      async (left) => {
        const { world, handed, mail, other } = await twoProcesses();
        const asked = idsOf(await handedOn(mail, FOLLOW));
        if (left === "on the relay")
          await world.relayRecords().saveFollows({ topics: [], unfollowed: ["deploys"] });
        else await other.host.save(news({ answered: idsOf(await handedOn(other, UNFOLLOW)) }));
        await mail.host.save(news({ list: list("alerts", "deploys"), answered: asked }));
        expect({
          saved: await topicsOf(world),
          sent: named([...handed, ...world.handed]),
          told: await toldIn(world),
        }).toEqual({ saved: ["alerts"], sent: ["unfollow deploys"], told: [] });
      }
    );

    test("stays where another process leaves it and the agent then follows it again, all before the first list", async () => {
      const { world, handed, mail, other } = await twoProcesses();
      const asked = idsOf(await handedOn(mail, FOLLOW));
      await other.host.save(news({ answered: idsOf(await handedOn(other, UNFOLLOW)) }));
      await handedOn(mail, FOLLOW);
      await mail.host.save(news({ list: list("alerts", "deploys"), answered: asked }));
      expect({
        saved: await topicsOf(world),
        unfollows: [...handed, ...world.handed].filter(({ kind }) => kind === "unfollow"),
      }).toEqual({ saved: ["alerts", "deploys"], unfollows: [] });
    });

    test("stays where the agent follows it again before the first list, and Envoy answers that before it has the unfollow of another process", async () => {
      const { world, handed, mail, other } = await twoProcesses();
      const asked = idsOf(await handedOn(mail, FOLLOW));
      await handedOn(other, UNFOLLOW);
      asked.push(...idsOf(await handedOn(mail, FOLLOW)));
      await mail.host.save(news({ list: list("alerts", "deploys"), answered: asked }));
      expect({
        saved: await topicsOf(world),
        sent: named([...handed, ...world.handed]),
      }).toEqual({ saved: ["alerts", "deploys"], sent: [] });
    });

    test("stays ended where a person's request ends it in another process before Envoy has the follow", async () => {
      const { world, handed, mail, asked } = await askedBy("a list");
      await world.relayRecords().claimRemoval({
        eventId: "request-1",
        topics: ["deploys"],
        askedAt: undefined,
      });
      await mail.host.save(news({ list: later(2n, "alerts", "deploys"), answered: asked }));
      await mail.host.save(news({ list: later(3n, "alerts"), answered: idsOf(handed) }));
      expect({
        saved: await topicsOf(world),
        sent: named([...handed, ...world.handed]),
      }).toEqual({ saved: ["alerts"], sent: ["unfollow deploys"] });
    });

    test.each([
      { whose: "the host's", left: "on the relay" },
      { whose: "the agent's", left: "on the native path" },
    ] as const)(
      "stays, and Envoy is asked for it again, where it was left $left, and Envoy answers a later follow of another process before $whose open unfollow",
      async ({ left }) => {
        const { world, handed, mail, other, asked } = await askedBy("the agent");
        if (left === "on the relay") await world.relayRecords().saveFollows({ topics: ["alerts"] });
        await mail.host.save(news({ list: later(1n, "alerts", "deploys"), answered: asked }));
        const unfollowed =
          left === "on the relay" ? handed.splice(0) : await handedOn(mail, UNFOLLOW);
        const before = await topicsOf(world);
        const again = idsOf(await handedOn(other, FOLLOW));
        await other.host.save(news({ list: later(2n, "alerts", "deploys"), answered: again }));
        const between = await topicsOf(world);
        await mail.host.save(news({ list: later(3n, "alerts"), answered: idsOf(unfollowed) }));
        expect({
          unfollowed: named(unfollowed),
          before,
          between,
          saved: await topicsOf(world),
          sent: named([...handed, ...world.handed]),
          told: await toldIn(world),
        }).toEqual({
          unfollowed: ["unfollow deploys"],
          before: ["alerts"],
          between: ["alerts", "deploys"],
          saved: ["alerts", "deploys"],
          sent: ["follow deploys"],
          told: [],
        });
      }
    );

    test.each([
      { how: "stays, and Envoy is asked for it again", reason: "changed_elsewhere", stays: true },
      { how: "ends with a word", reason: "private_project", stays: false },
    ])(
      "$how, where Envoy answers a later follow of another process before an open unfollow, and that process hears first that Envoy took it off as $reason",
      async ({ reason, stays }) => {
        const { world, handed, mail, other, asked } = await askedBy("the agent");
        await mail.host.save(news({ list: later(1n, "alerts", "deploys"), answered: asked }));
        const unfollowed = idsOf(await handedOn(mail, UNFOLLOW));
        const again = idsOf(await handedOn(other, FOLLOW));
        await other.host.save(news({ list: later(2n, "alerts", "deploys"), answered: again }));
        const removal = { topic: "deploys", reason };
        await other.host.save(news({ list: later(3n, "alerts"), takenOff: [removal] }));
        const first = { saved: await topicsOf(world), sent: named(world.handed) };
        await mail.host.save(news({ list: later(3n, "alerts"), answered: unfollowed }));
        const open = [...(await world.view()).native.changes.values()];
        expect({
          first,
          saved: await topicsOf(world),
          sent: new Set(idsOf([...handed, ...world.handed])),
          open: named(open),
          told: await toldIn(world),
        }).toEqual({
          first: stays
            ? { saved: ["alerts", "deploys"], sent: ["follow deploys"] }
            : { saved: ["alerts"], sent: [] },
          saved: stays ? ["alerts", "deploys"] : ["alerts"],
          sent: new Set(idsOf(open)),
          open: stays ? ["follow deploys"] : [],
          told: stays ? [] : [refusedWords(removal)],
        });
      }
    );

    describe("in both spellings", () => {
      const BOTH = SPELLINGS.map((topic) => ({ topic, kind: "follow" }) as const);
      const ASKED = SPELLINGS.map((topic) => `follow ${topic}`);

      async function bothAskedBy(ask: "a list" | "the agent") {
        const topics = ask === "a list" ? SPELLINGS : [];
        const opened = await twoProcesses(follows("alerts", ...topics));
        await opened.mail.host.save(news({ list: list("alerts") }));
        if (ask === "the agent") opened.handed.push(...(await handedOn(opened.mail, BOTH)));
        return opened;
      }

      test.each(["a list", "the agent"] as const)(
        "is asked for once in each by %s, however often the session registers before Envoy answers, and another process gives each to Envoy once",
        async (ask) => {
          const { world, handed, mail, other } = await bothAskedBy(ask);
          for (const _ of [1, 2, 3]) {
            await registryOf(world, mail, handed).follow(await topicsOf(world));
            await registryOf(world, other).follow(await topicsOf(world));
          }
          await mail.host.save(news({ list: later(1n, "alerts") }));
          expect({
            here: named(handed),
            there: named(world.handed),
            open: named([...(await world.view()).native.changes.values()]),
          }).toEqual({ here: ASKED, there: ASKED, open: ASKED });
        }
      );

      test("goes to Envoy once from another process, where only one of them was asked for", async () => {
        const { world, mail, other } = await twoProcesses(follows("alerts"));
        await mail.host.save(news({ list: list("alerts") }));
        await world.relayRecords().saveFollows({ topics: ["alerts", OLDER] });
        await handedOn(mail, [{ topic: NEWEST, kind: "follow" }]);
        await registryOf(world, other).follow(await topicsOf(world));
        expect(named(world.handed)).toEqual([`follow ${NEWEST}`]);
      });

      test("stays ended where one was asked for and left, and Envoy then lists the other one", async () => {
        const { world, handed, mail } = await twoProcesses(follows("alerts"));
        await mail.host.save(news({ list: list("alerts") }));
        const asked = idsOf(await handedOn(mail, [{ topic: OLDER, kind: "follow" }]));
        await world.relayRecords().followsAnswered(["alerts", OLDER]);
        await world.relayRecords().saveFollows({ topics: ["alerts"] });
        await mail.host.save(news({ list: later(1n, "alerts", NEWEST), answered: asked }));
        expect({ saved: await topicsOf(world), sent: named(handed) }).toEqual({
          saved: ["alerts"],
          sent: [`unfollow ${NEWEST}`],
        });
      });

      test("stays in each, where both were left and followed again, and Envoy answers one follow before an older end of the other spelling reaches the session", async () => {
        const world = new World(
          follows("alerts", ...SPELLINGS),
          native({ list: { topics: ["alerts", ...SPELLINGS], leavesOut: [], at: SAVED_AT } })
        );
        const { mail } = await world.start();
        await world.relayRecords().saveFollows({ topics: ["alerts"] });
        await world.relayRecords().saveFollows({ topics: ["alerts", ...SPELLINGS] });
        await mail.host.save(news({ list: list("alerts") }));
        const [older = "", newest = ""] = idsOf(world.handed);
        await mail.host.save(news({ list: later(1n, "alerts", OLDER), answered: [older] }));
        const takenOff = [goneElsewhere(NEWEST)];
        await mail.host.save(news({ list: later(2n, "alerts", OLDER), takenOff }));
        await mail.host.save(news({ list: later(3n, "alerts", ...SPELLINGS), answered: [newest] }));
        await world.settle();
        expect({
          asked: named(world.handed),
          saved: await topicsOf(world),
          told: [...world.read, ...(await toldIn(world))],
        }).toEqual({ asked: ASKED, saved: ["alerts", ...SPELLINGS].sort(), told: [] });
      });

      test("stays ended in each, where both were left and Envoy answers the two follows one after the other", async () => {
        const { world, handed, mail } = await bothAskedBy("the agent");
        const [older = "", newest = ""] = idsOf(handed.splice(0));
        await world.relayRecords().followsAnswered(["alerts", ...SPELLINGS]);
        await world.relayRecords().saveFollows({ topics: ["alerts"] });
        await mail.host.save(news({ list: later(1n, "alerts", OLDER), answered: [older] }));
        await mail.host.save(news({ list: later(2n, "alerts", ...SPELLINGS), answered: [newest] }));
        expect({ saved: await topicsOf(world), sent: named(handed) }).toEqual({
          saved: ["alerts"],
          sent: SPELLINGS.map((topic) => `unfollow ${topic}`),
        });
      });
    });

    test("is not ended where the agent follows it again while the unfollow for it is being saved", async () => {
      const { world, handed, mail, other, asked } = await askedBy("the agent");
      await world.relayRecords().saveFollows({ topics: ["alerts"] });
      const free = holdFirst(
        world,
        ({ list: saved }) => saved?.topics.includes("deploys") === true
      );
      const saving = mail.host.save(
        news({ list: later(1n, "alerts", "deploys"), answered: asked })
      );
      await world.settle();
      await handedOn(other, FOLLOW);
      free.resolve();
      await saving;
      expect({
        saved: await topicsOf(world),
        unfollows: [...handed, ...world.handed].filter(({ kind }) => kind === "unfollow"),
      }).toEqual({ saved: ["alerts", "deploys"], unfollows: [] });
    });
  });

  test("a topic that another process ends while the list that lacks it is being saved is not asked for, and stays ended", async () => {
    const world = new World(follows("alerts", "deploys"));
    const { host } = (await world.start()).mail;
    const free = holdFirst(world, (saved) => saved.list !== undefined);
    const saving = host.save(news({ list: list("alerts") }));
    await world.settle();
    await world.relayRecords().saveFollows({ topics: ["alerts"] });
    free.resolve();
    await saving;
    await host.save(news({ list: newer("alerts") }));
    expect({
      asked: handedTo(world),
      open: [...(await world.view()).native.changes.values()],
      saved: await topicsOf(world),
    }).toEqual({ asked: [], open: [], saved: ["alerts"] });
  });

  const spelled = (key: string) => `notifications.dispatch.issue.${key}.message`;
  const SPELLINGS = [spelled("CORE-1"), spelled("CORE.CORE-1")] as const;

  test("a person's end of one spelling ends the other one too while Envoy is asked for that", async () => {
    const [asked, ended] = SPELLINGS;
    const world = new World(follows("alerts", asked));
    const { host } = (await world.start()).mail;
    await host.save(news({ list: list("alerts", ended) }));
    await host.save(
      news({ list: newer("alerts"), takenOff: [{ topic: ended, reason: "person" }] })
    );
    expect({
      asked: handedTo(world),
      open: [...(await world.view()).native.changes.values()],
      saved: await topicsOf(world),
    }).toEqual({ asked: [`follow ${asked}`], open: [], saved: ["alerts"] });
  });

  test.each([
    { named: SPELLINGS[0], isClosed: false },
    { named: SPELLINGS[0], isClosed: true },
    { named: SPELLINGS[1], isClosed: false },
    { named: SPELLINGS[1], isClosed: true },
  ])(
    "a topic that was asked for again ends, and the agent is told, where Envoy's answer lacks it and names $named as changed elsewhere (listener answered first: $isClosed)",
    async ({ named, isClosed }) => {
      const [topic] = SPELLINGS;
      const world = new World(
        follows("alerts", topic),
        native({ list: { topics: ["alerts", topic], leavesOut: [], at: SAVED_AT } })
      );
      const { host } = (await world.start()).mail;
      await world.relayRecords().saveFollows({ topics: ["alerts"] });
      await world.relayRecords().saveFollows({ topics: ["alerts", topic] });
      await host.save(news({ list: newer("alerts") }));
      if (isClosed) await world.relayRecords().followsAnswered(["alerts", topic]);
      const answered = world.handed.map(({ id }) => id);
      const takenOff = [goneElsewhere(named)];
      await host.save(news({ list: later(1n, "alerts"), answered, takenOff }));
      await host.save(news({ list: later(2n, "alerts") }));
      const view = await world.view();
      expect({
        asked: handedTo(world),
        saved: await topicsOf(world),
        told: [...view.native.notices.values()].map(({ text }) => text),
      }).toEqual({
        asked: [`follow ${topic}`],
        saved: ["alerts"],
        told: [refusedWords(goneElsewhere(named))],
      });
    }
  );

  test.each(
    [{ followed: ["deploys"] }, { followed: [...SPELLINGS] }].flatMap((row) =>
      [false, true].flatMap((isClosed) =>
        [false, true].map((isListFirst) => ({ ...row, isClosed, isListFirst }))
      )
    )
  )(
    "$followed ends, and the agent is told once, where Envoy's answer to the ask leaves it out and names nothing (listener answered first: $isClosed, list came before the answer: $isListFirst)",
    async ({ followed, isClosed, isListFirst }) => {
      const world = new World(follows("alerts", ...followed));
      const { host } = (await world.start()).mail;
      await host.save(news({ list: list("alerts") }));
      if (isClosed) await world.relayRecords().followsAnswered(["alerts", ...followed]);
      const answered = world.handed.map(({ id }) => id);
      const answer = { list: later(1n, "alerts") };
      if (isListFirst) await host.save(news(answer));
      const before = await topicsOf(world);
      await host.save(news({ ...(isListFirst ? {} : answer), answered }));
      await host.save(news({ list: later(2n, "alerts") }));
      const told = [...(await world.view()).native.notices.values()].map(({ text }) => text);
      expect({ before, asked: handedTo(world), saved: await topicsOf(world), told }).toEqual({
        before: ["alerts", ...followed].sort(),
        asked: followed.map((topic) => `follow ${topic}`),
        saved: ["alerts"],
        told: followed.slice(0, 1).map((topic) => refusedWords(goneElsewhere(topic))),
      });
    }
  );

  describe("an answer without a list, to an ask for a topic", () => {
    interface Step {
      readonly by: "here" | "there";
      readonly list?: number;
      readonly has?: true;
      readonly answers?: true;
      readonly ends?: true;
    }
    const withDeploys = () =>
      new World(
        follows("alerts", "deploys"),
        native({ list: { topics: ["alerts", "deploys"], leavesOut: [], at: SAVED_AT } })
      );
    const HERE_WITH_IT: Step = { by: "here", list: 5, has: true };
    const THERE_WITHOUT_IT: Step = { by: "there", list: 4 };
    const ANSWER: Step = { by: "here", answers: true };
    const ROWS: readonly {
      readonly what: string;
      readonly steps: readonly Step[];
      readonly end?: "ends" | "ends and returns";
    }[] = [
      {
        what: "where another process saved an older list without it, and then hears the answer with the newer one",
        steps: [
          HERE_WITH_IT,
          THERE_WITHOUT_IT,
          ANSWER,
          { by: "there", list: 5, has: true, answers: true },
        ],
      },
      {
        what: "where another process saved an older list without it, and then ends",
        steps: [
          HERE_WITH_IT,
          THERE_WITHOUT_IT,
          ANSWER,
          { by: "there", ends: true },
          { by: "here", list: 6, has: true },
        ],
      },
      {
        what: "where only the list of the start has it, and another process saved an older one without it",
        steps: [THERE_WITHOUT_IT, ANSWER, { by: "there", list: 5, has: true, answers: true }],
      },
      {
        what: "where this process's last list lacks it, and another process saved a newer one with it",
        steps: [{ by: "here", list: 4 }, { by: "there", list: 5, has: true }, ANSWER],
      },
      {
        what: "not, and the agent is told once, where the last lists of both processes lack it",
        steps: [{ by: "here", list: 4 }, THERE_WITHOUT_IT, ANSWER],
        end: "ends",
      },
      {
        what: "again, and asks Envoy for no end of it, where the answer to the other process's copy of the ask has it after such an end",
        steps: [
          { by: "here", list: 4 },
          THERE_WITHOUT_IT,
          ANSWER,
          { by: "there", list: 5, has: true, answers: true },
        ],
        end: "ends and returns",
      },
    ];
    test.each(ROWS)("keeps it $what", async ({ steps, end }) => {
      const world = withDeploys();
      const { mail } = await world.start();
      const other = await world.openBeside();
      await world.relayRecords().saveFollows({ topics: ["alerts"] });
      await world.relayRecords().saveFollows({ topics: ["alerts", "deploys"] });
      const asked = await handedOn(mail, [{ topic: "deploys", kind: "follow" }]);
      for (const { by, list: number, has, answers, ends } of steps) {
        if (ends) {
          other.end();
          continue;
        }
        const topics = has ? ["alerts", "deploys"] : ["alerts"];
        await (by === "here" ? mail : other.mail).host.save(
          news({
            ...(number === undefined ? {} : { list: later(BigInt(number), ...topics) }),
            answered: answers ? asked.map(({ id }) => id) : [],
          })
        );
      }
      await world.settle();
      const { notices } = (await world.view()).native;
      expect({
        saved: await topicsOf(world),
        unfollows: world.handed.filter(({ kind }) => kind === "unfollow"),
        told: [...world.read, ...[...notices.values()].map(({ text }) => text)],
      }).toEqual({
        saved: end === "ends" ? ["alerts"] : ["alerts", "deploys"],
        unfollows: [],
        told: end === undefined ? [] : [refusedWords(goneElsewhere("deploys"))],
      });
    });

    test("ends it where a person's end had taken it out of this process's last list", async () => {
      const world = withDeploys();
      const { mail } = await world.start();
      await mail.host.save(news({ takenOff: [{ topic: "deploys", reason: "person" }] }));
      const asked = await handedOn(mail, [{ topic: "deploys", kind: "follow" }]);
      await mail.host.save(news({ answered: asked.map(({ id }) => id) }));
      expect(await topicsOf(world)).toEqual(["alerts"]);
    });
  });

  test("a role's topic that the saved list holds is not asked of Envoy as a follow", async () => {
    const role = "notifications.role.reviewer";
    const world = new World(follows("alerts", role));
    const { host } = (await world.start()).mail;
    await host.save(news({ list: list("alerts") }));
    expect({ asked: handedTo(world), saved: await topicsOf(world) }).toEqual({
      asked: [],
      saved: ["alerts", role],
    });
  });

  test.each([
    ["the listener has closed the unfollow", "closed", []],
    [
      "the listener has closed it and Envoy gives its older list again",
      "closed",
      ["alerts", "builds"],
    ],
    ["the unfollow is open", "open", []],
    ["the unfollow is open and Envoy gives its older list again", "open", ["alerts", "builds"]],
    ["the unfollow is open and Envoy gives a list without the topic", "open", ["alerts"]],
  ] as const)(
    "a topic that is left here, and that another process follows on the relay since, stays where %s before Envoy answers",
    async (_when, unfollow, between) => {
      const world = new World(
        follows("alerts", "builds"),
        native({ list: { topics: ["alerts", "builds"], leavesOut: [], at: SAVED_AT } })
      );
      const { mail } = await world.start();
      const [left] = await handedOn(mail, [{ topic: "builds", kind: "unfollow" }]);
      if (left === undefined) throw new Error("the unsubscribe was not saved");
      const relay = world.relayRecords();
      if (unfollow === "closed") await relay.followsAnswered(["alerts", "builds"]);
      await relay.saveFollows({ topics: ["alerts", "builds"] });
      if (between.length > 0) await mail.host.save(news({ list: list(...between) }));
      await mail.host.save(news({ list: newer("alerts"), answered: [left.id] }));
      expect({
        saved: await topicsOf(world),
        asked: handedTo(world),
        toAsk: notAtEnvoy(await world.view()),
      }).toEqual({ saved: ["alerts", "builds"], asked: ["follow builds"], toAsk: [] });
    }
  );

  test("a topic that is left here and followed again on the relay ends where it is changed elsewhere once Envoy has listed it again", async () => {
    const world = new World(
      follows("alerts", "builds"),
      native({ list: { topics: ["alerts", "builds"], leavesOut: [], at: SAVED_AT } })
    );
    const { mail } = await world.start();
    const left = await handedOn(mail, [{ topic: "builds", kind: "unfollow" }]);
    await world.relayRecords().saveFollows({ topics: ["alerts", "builds"] });
    await mail.host.save(news({ list: newer("alerts"), answered: left.map(({ id }) => id) }));
    const answered = world.handed.map(({ id }) => id);
    await mail.host.save(news({ list: later(1n, "alerts", "builds"), answered }));
    const between = await topicsOf(world);
    await mail.host.save(news({ list: later(2n, "alerts"), takenOff: [goneElsewhere("builds")] }));
    expect({ asked: handedTo(world), between, saved: await topicsOf(world) }).toEqual({
      asked: ["follow builds"],
      between: ["alerts", "builds"],
      saved: ["alerts"],
    });
  });

  test("a topic that another process leaves and follows again on the relay is asked of Envoy once", async () => {
    const world = new World(
      follows("alerts", "builds"),
      native({ list: { topics: ["alerts", "builds"], leavesOut: [], at: SAVED_AT } })
    );
    const { mail } = await world.start();
    await world.relayRecords().saveFollows({ topics: ["alerts"] });
    await world.relayRecords().saveFollows({ topics: ["alerts", "builds"] });
    const before = notAtEnvoy(await world.view());
    const [asked] = await handedOn(mail, [{ topic: "builds", kind: "follow" }]);
    if (asked === undefined) throw new Error("the follow was not saved");
    await mail.host.save(news({ list: newer("alerts", "builds"), answered: [asked.id] }));
    expect({ before, after: notAtEnvoy(await world.view()) }).toEqual({
      before: ["builds"],
      after: [],
    });
  });

  const builds = (key: string) => `notifications.dispatch.issue.${key}.message`;
  const [OLDER, NEWEST] = [builds("CORE-1"), builds("CORE.CORE-1")];
  test.each([
    { how: "stays", reason: "changed_elsewhere", left: "builds", again: "builds" },
    { how: "stays in its newer spelling", reason: "changed_elsewhere", left: OLDER, again: NEWEST },
    { how: "stays in its older spelling", reason: "changed_elsewhere", left: NEWEST, again: OLDER },
    { how: "ends", reason: "person", left: "builds", again: "builds" },
    { how: "ends", reason: "a_later_reason", left: "builds", again: "builds" },
  ])(
    "a topic that another process leaves and follows again on the relay $how where Envoy then takes it off as $reason",
    async ({ how, reason, left, again }) => {
      const world = new World(
        follows("alerts", left),
        native({ list: { topics: ["alerts", left], leavesOut: [], at: SAVED_AT } })
      );
      const { mail } = await world.start();
      await world.relayRecords().saveFollows({ topics: ["alerts"] });
      await world.relayRecords().saveFollows({ topics: ["alerts", again] });
      const removal = { topic: left, reason };
      await mail.host.save(news({ list: newer("alerts"), takenOff: [removal] }));
      const view = await world.view();
      expect({
        saved: await topicsOf(world),
        asked: handedTo(world),
        toAsk: notAtEnvoy(view),
        told: [...view.native.notices.values()].map(({ text }) => text),
      }).toEqual(
        how === "ends"
          ? { saved: ["alerts"], asked: [], toAsk: [], told: [refusedWords(removal)] }
          : { saved: ["alerts", again], asked: [`follow ${again}`], toAsk: [], told: [] }
      );
    }
  );

  test.each([
    { since: "follows again", before: ["builds"], again: true, after: [], isTold: true },
    { since: "does not follow again", before: ["builds"], after: [], isTold: false },
    {
      since: "still follows in its other spelling",
      before: [OLDER, NEWEST],
      after: [],
      isTold: true,
    },
    {
      since: "keeps in its other spelling",
      before: [OLDER, NEWEST],
      after: [NEWEST],
      isTold: false,
    },
  ])(
    "an end of a topic that the agent left, whose unsubscribe is open, and that it $since, is told once: $isTold",
    async ({ before: [left = "", ...kept], again = false, after, isTold }) => {
      const before = ["alerts", left, ...kept];
      const world = new World(follows(...before));
      const { mail } = await world.start();
      await mail.host.save(news({ list: list(...before) }));
      const answered = idsOf(await handedOn(mail, [{ topic: left, kind: "unfollow" }]));
      if (again) await world.relayRecords().saveFollows({ topics: before });
      const { native: between } = await world.view();
      expect([...between.changes.values()].map(({ kind }) => kind)).toEqual(["unfollow"]);
      expect(await topicsOf(world)).toEqual(["alerts", ...kept, ...(again ? [left] : [])]);
      const reason = after.length === 0 ? "person" : "changed_elsewhere";
      const removal = { topic: left, reason } as const;
      const listed = ["alerts", ...after];
      await mail.host.save(news({ list: later(0n, ...listed), takenOff: [removal] }));
      await mail.host.save(news({ list: later(1n, ...listed), answered }));
      expect({ saved: await topicsOf(world), told: await toldIn(world) }).toEqual({
        saved: listed,
        told: isTold ? [refusedWords(removal)] : [],
      });
    }
  );

  test("a topic that another process left on the relay, and that nobody follows since, is told as ended where Envoy then takes it off as changed elsewhere", async () => {
    const world = new World(
      follows("alerts", "builds"),
      native({ list: { topics: ["alerts", "builds"], leavesOut: [], at: SAVED_AT } })
    );
    const { mail } = await world.start();
    await world.relayRecords().saveFollows({ topics: ["alerts"] });
    const removal = { topic: "builds", reason: "changed_elsewhere" } as const;
    await mail.host.save(news({ list: newer("alerts"), takenOff: [removal] }));
    const { notices } = (await world.view()).native;
    expect({
      saved: await topicsOf(world),
      told: [...notices.values()].map(({ text }) => text),
    }).toEqual({ saved: ["alerts"], told: [refusedWords(removal)] });
  });

  test("a topic that another process left on the relay, and that Envoy's next list names, is asked of Envoy by nobody", async () => {
    const world = new World(
      follows("alerts", "builds"),
      native({ list: { topics: ["alerts", "builds"], leavesOut: [], at: SAVED_AT } })
    );
    const { mail } = await world.start();
    await world.relayRecords().saveFollows({ topics: ["alerts"] });
    await mail.host.save(news({ list: newer("alerts", "builds") }));
    expect({
      saved: await topicsOf(world),
      asked: handedTo(world),
      toAsk: notAtEnvoy(await world.view()),
    }).toEqual({ saved: ["alerts", "builds"], asked: [], toAsk: [] });
  });

  test.each([
    { left: "older", again: "older", from: OLDER, listed: NEWEST, to: OLDER },
    { left: "older", again: "newer", from: OLDER, listed: NEWEST, to: NEWEST },
    { left: "newer", again: "older", from: NEWEST, listed: OLDER, to: OLDER },
    { left: "newer", again: "newer", from: NEWEST, listed: OLDER, to: NEWEST },
  ])(
    "a topic that is left here in its $left spelling, where Envoy's list has the other one, stays where the relay follows it in its $again one since",
    async ({ from, listed, to }) => {
      const world = new World(
        follows("alerts", from),
        native({ list: { topics: ["alerts", listed], leavesOut: [], at: SAVED_AT } })
      );
      const { mail } = await world.start();
      const left = await handedOn(mail, [{ topic: from, kind: "unfollow" }]);
      await world.relayRecords().saveFollows({ topics: ["alerts", to] });
      await mail.host.save(news({ list: newer("alerts"), answered: left.map(({ id }) => id) }));
      expect({
        saved: await topicsOf(world),
        asked: handedTo(world),
        toAsk: notAtEnvoy(await world.view()),
      }).toEqual({ saved: ["alerts", to], asked: [`follow ${to}`], toAsk: [] });
    }
  );

  const withBuilds = () =>
    new World(
      follows("alerts", "builds"),
      native({ list: { topics: ["alerts", "builds"], leavesOut: [], at: SAVED_AT } })
    );
  const toldIn = async (world: World) =>
    [...(await world.view()).native.notices.values()].map(({ text }) => text);
  const idsOf = (changes: readonly TopicChange[]) => changes.map(({ id }) => id);
  const followsAgain = async (world: World) => {
    await world.relayRecords().saveFollows({ topics: ["alerts"] });
    await world.relayRecords().saveFollows({ topics: ["alerts", "builds"] });
  };

  test.each(
    [
      { between: "while the ask is open", isClosed: false },
      { between: "after the listener has answered for the ask", isClosed: true },
    ].flatMap((row) => [
      { ...row, word: "with a list", listed: { list: newer("alerts") } },
      { ...row, word: "without a list", listed: {} },
    ])
  )(
    "a topic that is left and followed again on the relay, and that Envoy is asked for, stays without a word where Envoy says $word, $between, that it was changed elsewhere, and ends by the next such word after Envoy's answer",
    async ({ isClosed, listed }) => {
      const world = withBuilds();
      const { mail } = await world.start();
      await followsAgain(world);
      const asked = await handedOn(mail, [{ topic: "builds", kind: "follow" }]);
      if (isClosed) await world.relayRecords().followsAnswered(["alerts", "builds"]);
      await mail.host.save(news({ ...listed, takenOff: [goneElsewhere("builds")] }));
      const before = { saved: await topicsOf(world), told: await toldIn(world) };
      await mail.host.save(news({ list: later(1n, "alerts", "builds"), answered: idsOf(asked) }));
      const removal = goneElsewhere("builds");
      await mail.host.save(news({ list: later(2n, "alerts"), takenOff: [removal] }));
      expect({
        before,
        after: { saved: await topicsOf(world), told: await toldIn(world) },
      }).toEqual({
        before: { saved: ["alerts", "builds"], told: [] },
        after: { saved: ["alerts"], told: [refusedWords(removal)] },
      });
    }
  );

  test("a topic that is asked for, left here and followed again on the relay stays where Envoy answers the ask first and the unsubscribe then, after the listener's answer", async () => {
    const world = withBuilds();
    const { mail } = await world.start();
    await followsAgain(world);
    const asked = await handedOn(mail, [{ topic: "builds", kind: "follow" }]);
    const left = await handedOn(mail, [{ topic: "builds", kind: "unfollow" }]);
    await world.relayRecords().saveFollows({ topics: ["alerts", "builds"] });
    await world.relayRecords().followsAnswered(["alerts", "builds"]);
    await mail.host.save(news({ list: later(1n, "alerts", "builds"), answered: idsOf(asked) }));
    await mail.host.save(news({ list: later(2n, "alerts"), answered: idsOf(left) }));
    expect({ saved: await topicsOf(world), told: await toldIn(world) }).toEqual({
      saved: ["alerts", "builds"],
      told: [],
    });
  });

  test("a topic that Envoy refuses without a list once it is asked for again ends by a later end elsewhere, where the relay follows it and Envoy lists it since", async () => {
    const world = withBuilds();
    const { mail } = await world.start();
    await followsAgain(world);
    const asked = await handedOn(mail, [{ topic: "builds", kind: "follow" }]);
    const refused = [{ topic: "builds", reason: "list_too_large" }];
    await mail.host.save(news({ refused, answered: idsOf(asked) }));
    const between = await topicsOf(world);
    await world.relayRecords().saveFollows({ topics: ["alerts", "builds"] });
    await mail.host.save(news({ list: later(1n, "alerts", "builds") }));
    await mail.host.save(news({ list: later(2n, "alerts"), takenOff: [goneElsewhere("builds")] }));
    expect({ between, saved: await topicsOf(world) }).toEqual({
      between: ["alerts"],
      saved: ["alerts"],
    });
  });

  test.each(
    ["person", "changed_elsewhere"].flatMap((reason) => [
      { reason, word: "with a list", listed: { list: newer("alerts") } },
      { reason, word: "without a list", listed: {} },
    ])
  )(
    "a topic that is left here, followed, left again and then followed on the relay hears Envoy's word $reason that comes $word before its answers",
    async ({ reason, listed }) => {
      const world = withBuilds();
      const { mail } = await world.start();
      const ids: string[] = [];
      for (const kind of ["unfollow", "follow", "unfollow"] as const)
        ids.push(...idsOf(await handedOn(mail, [{ topic: "builds", kind }])));
      await world.relayRecords().saveFollows({ topics: ["alerts", "builds"] });
      await mail.host.save(news({ ...listed, takenOff: [{ topic: "builds", reason }] }));
      await mail.host.save(news({ list: later(1n, "alerts"), answered: ids }));
      expect(await topicsOf(world)).toEqual(
        reason === "person" ? ["alerts"] : ["alerts", "builds"]
      );
    }
  );

  const followedAndListedAgain = [
    { relay: ["alerts", NEWEST] },
    { envoy: { list: later(1n, "alerts", NEWEST) } },
  ];
  const keptByEnvoy: readonly {
    readonly what: string;
    readonly before: readonly string[];
    readonly listed?: readonly string[];
    readonly steps: readonly {
      readonly unfollow?: string;
      readonly relay?: readonly string[];
      readonly envoy?: Partial<SessionNews>;
    }[];
  }[] = [
    {
      what: "that Envoy's list gives in its newer spelling",
      before: [OLDER],
      steps: [
        {
          envoy: {
            list: later(0n, "alerts", NEWEST),
            takenOff: [goneElsewhere(OLDER)],
            takenOn: [goneElsewhere(NEWEST)],
          },
        },
      ],
    },
    {
      what: "whose older spelling alone Envoy ends",
      before: [OLDER, NEWEST],
      steps: [{ envoy: { list: later(0n, "alerts", NEWEST), takenOff: [goneElsewhere(OLDER)] } }],
    },
    {
      what: "whose older spelling alone another process leaves on the relay",
      before: [OLDER, NEWEST],
      steps: [{ relay: ["alerts", NEWEST] }],
    },
    {
      what: "whose older spelling alone the agent leaves here",
      before: [OLDER, NEWEST],
      steps: [{ unfollow: OLDER }, { envoy: { list: later(0n, "alerts", NEWEST) } }],
    },
    {
      what: "that a person ends, and that is followed on the relay and listed by Envoy again,",
      before: [NEWEST],
      steps: [
        { envoy: { list: later(0n, "alerts"), takenOff: [{ topic: NEWEST, reason: "person" }] } },
        ...followedAndListedAgain,
      ],
    },
    {
      what: "that a person ends without a list, and that is followed on the relay and listed by Envoy again,",
      before: [NEWEST],
      steps: [
        { envoy: { takenOff: [{ topic: NEWEST, reason: "person" }] } },
        ...followedAndListedAgain,
      ],
    },
    {
      what: "that Envoy's list lacks yet, that a person ends without a list, and that is followed on the relay and listed by Envoy again,",
      before: [NEWEST],
      listed: [],
      steps: [
        { envoy: { takenOff: [{ topic: NEWEST, reason: "person" }] } },
        ...followedAndListedAgain,
      ],
    },
    {
      what: "that Envoy refuses without a list, and that is followed on the relay and listed by Envoy again,",
      before: [NEWEST],
      steps: [
        { envoy: { refused: [{ topic: NEWEST, reason: "list_too_large" }] } },
        ...followedAndListedAgain,
      ],
    },
  ];
  test.each(
    keptByEnvoy.flatMap((row) => [
      { ...row, how: "its next list lacks it", takenOff: [] },
      { ...row, how: "it was changed elsewhere", takenOff: [goneElsewhere(NEWEST)] },
    ])
  )(
    "a topic $what ends where Envoy then says that $how",
    async ({ before, listed = before, steps, takenOff }) => {
      const world = new World(
        follows("alerts", ...before),
        native({ list: { topics: ["alerts", ...listed], leavesOut: [], at: SAVED_AT } })
      );
      const { mail } = await world.start();
      const { host } = mail;
      for (const { unfollow, relay, envoy } of steps) {
        if (unfollow !== undefined) await handedOn(mail, [{ topic: unfollow, kind: "unfollow" }]);
        if (relay !== undefined) await world.relayRecords().saveFollows({ topics: [...relay] });
        if (envoy !== undefined) await host.save(news(envoy));
      }
      const toAsk = notAtEnvoy(await world.view());
      await host.save(news({ list: later(2n, "alerts"), takenOff }));
      expect({
        toAsk,
        saved: await topicsOf(world),
        toAskAtLast: notAtEnvoy(await world.view()),
      }).toEqual({ toAsk: [], saved: ["alerts"], toAskAtLast: [] });
    }
  );

  test.each([
    ["as Envoy spells it", "notifications.dispatch.issue.CORE.CORE-1.message"],
    ["in its older spelling", "notifications.dispatch.issue.CORE-1.message"],
  ])("a topic that a person takes off with the first list ends, saved %s", async (_how, saved) => {
    const topic = "notifications.dispatch.issue.CORE.CORE-1.message";
    const world = new World(follows("alerts", saved));
    const { host } = (await world.start()).mail;
    await host.save(news({ list: list("alerts"), takenOff: [{ topic, reason: "person" }] }));
    expect(await topicsOf(world)).toEqual(["alerts"]);
  });

  test.each([
    ["older", "newer", "CORE-1", "CORE.CORE-1"],
    ["newer", "older", "CORE.CORE-1", "CORE-1"],
  ])(
    "a topic stays saved where another process leaves its %s spelling and follows its %s one",
    async (_left, _followed, left, followed) => {
      const spelled = (key: string) => `notifications.dispatch.issue.${key}.message`;
      const world = new World(follows("alerts", spelled(left)));
      const { host } = (await world.start()).mail;
      await host.save(news({ list: list("alerts", spelled(left)) }));
      await host.save(
        news({
          list: newer("alerts", spelled(followed)),
          takenOff: [{ topic: spelled(left), reason: "changed_elsewhere" }],
          takenOn: [{ topic: spelled(followed), reason: "changed_elsewhere" }],
        })
      );
      expect(await topicsOf(world)).toEqual(["alerts", spelled(followed)]);
    }
  );

  test.each([
    ["older", "newer", "CORE-1", "CORE.CORE-1"],
    ["newer", "older", "CORE.CORE-1", "CORE-1"],
  ])(
    "a topic stays saved in its %s spelling where Envoy refuses its %s one without a list",
    async (_held, _refused, held, refused) => {
      const spelled = (key: string) => `notifications.dispatch.issue.${key}.message`;
      const world = new World(follows("alerts", spelled(held)));
      const { host } = (await world.start()).mail;
      await host.save(news({ list: list("alerts", spelled(held)) }));
      await host.save(news({ refused: [{ topic: spelled(refused), reason: "list_too_large" }] }));
      expect(await topicsOf(world)).toEqual(["alerts", spelled(held)]);
    }
  );

  test("a topic stays saved where its other spelling is taken off, and a follow of that one still waits", async () => {
    const [held, waiting] = ["CORE-1", "CORE.CORE-1"].map(
      (key) => `notifications.dispatch.issue.${key}.message`
    ) as [string, string];
    const world = new World(follows("alerts", held));
    const { host } = (await world.start()).mail;
    await host.save(
      news({
        changes: [{ id: "waits", topic: waiting, kind: "follow" }],
        takenOff: [{ topic: waiting, reason: "changed_elsewhere" }],
      })
    );
    expect(await topicsOf(world)).toEqual(["alerts", held, waiting].sort());
  });

  test("a follow that the library makes is saved in one write with its list, until its own answer", async () => {
    const world = new World(follows("alerts", "deploys"));
    const { host } = (await world.start()).mail;
    const writes = world.writes;
    await host.save(news({ list: list("alerts"), changes: [made] }));
    expect(world.writes).toBe(writes + 1);
    await host.save(news({ list: list("alerts"), changes: [made] }));
    const next = (await world.start()).mail;
    expect(next.options.changes).toEqual([made]);
    expect(await topicsOf(world)).toEqual(["alerts", "deploys"]);
    await next.host.save(news({ answered: [made.id], list: list("alerts", "deploys") }));
    expect((await world.start()).mail.options.changes).toEqual([]);
    expect(await topicsOf(world)).toEqual(["alerts", "deploys"]);
    expect(world.read).toEqual([]);
  });

  test("an end that the agent made before that save stays the later word, also after a kill", async () => {
    for (const when of ["before", "after"] as const) {
      const world = new World(follows("alerts", "deploys"));
      const process = await world.start();
      const [end] = await handedOn(process.mail, [{ topic: "deploys", kind: "unfollow" }]);
      if (end === undefined) throw new Error("the end was not saved");
      world.kill = { at: world.writes + 1, when };
      const cut = endOf(process.mail.host.save(news({ list: list("alerts"), changes: [made] })));
      await world.settle();
      expect(process.isAlive).toBe(false);
      expect(await cut).toBe("AbortError");
      const { host, options } = (await world.start()).mail;
      expect(options.changes).toEqual(when === "before" ? [end] : [made, end]);
      expect(await topicsOf(world)).toEqual(["alerts"]);
      await host.save(news({ answered: [made.id, end.id], list: list("alerts") }));
      expect((await world.start()).mail.options.changes).toEqual([]);
      expect(await topicsOf(world)).toEqual(["alerts"]);
    }
  });

  test("a topic that ended stays ended for an older build, where a save had lost its answer", async () => {
    const world = new World(follows("alerts"));
    const { mail } = await world.start();
    world.losesAnswerAt = world.writes + 1;
    const changed = handedOn(mail, [{ topic: "deploys", kind: "follow" }]);
    await world.settle();
    expect(world.losesAnswerAt).toBeUndefined();
    world.seed(follows("alerts"));
    await world.pass(MINUTE);
    await changed;
    const copies = world.store.raw.map((raw, at) =>
      JSON.stringify({ ...JSON.parse(raw), id: `copy-${at}` })
    );
    const older = found(projectRecords(BINDING, copies));
    expect(savedFollows(older).state?.topics).toEqual(["alerts"]);
  });

  test("a refused topic is told once before the first list too, and again after a new follow", async () => {
    const world = new World();
    const refused = [{ topic: "deploys", reason: "raw_ci" }];
    const line = refusedWords({ topic: "deploys", reason: "raw_ci" });
    const follow = async () => {
      const { mail } = await world.start();
      const [change] = await handedOn(mail, [{ topic: "deploys", kind: "follow" }]);
      await mail.host.save(news({ answered: [change?.id ?? ""], refused }));
      await mail.host.save(news({ refused }));
      await (await world.start()).mail.host.save(news({ refused }));
      await world.settle();
    };
    await follow();
    expect(world.read).toEqual([line]);
    await follow();
    expect(world.read).toEqual([line, line]);
    expect(savedFollows(await world.view()).state).toBeUndefined();
  });

  test("a topic that Envoy refused before the first list is asked for again by the next registration that names it", async () => {
    const world = new World();
    const { mail } = await world.start();
    const registry = registryOf(world, mail);
    await registry.follow(["deploys"]);
    const refused = [{ topic: "deploys", reason: "list_too_large" }];
    await mail.host.save(news({ answered: world.handed.map(({ id }) => id), refused }));
    await registry.follow(["deploys"]);
    expect(handedTo(world)).toEqual(["follow deploys", "follow deploys"]);
  });

  test("a topic that only Envoy's old path had is told once for each move that refuses it", async () => {
    const world = new World(follows("alerts"));
    const refused = [{ topic: "deploys", reason: "not_taken_over" }];
    const line =
      "This session does not follow deploys: it was followed before, and Envoy did not take it over. Follow it again if you need it.";
    const answered = async (fields: Partial<SessionNews>) => {
      const { host } = (await world.start()).mail;
      await host.save(news({ list: list("alerts"), refused, ...fields }));
      await world.settle();
      return world.read;
    };
    expect(await answered({ pathChangeSaved: "move-1" })).toEqual([line]);
    expect(await answered({ pathChangeSaved: "move-1" })).toEqual([line]);
    expect(await answered({})).toEqual([line]);
    expect(await answered({ pathChangeSaved: "move-2" })).toEqual([line, line]);
    expect(await topicsOf(world)).toEqual(["alerts"]);
  });

  test("the whole list has the session's own topics first, and is saved once as changes and as nothing else", async () => {
    const world = new World(follows("zeta", OWN_TOPIC, "alpha"));
    const { host } = (await world.start()).mail;
    const writes = world.writes;
    const answer = await host.wholeList();
    expect(world.writes).toBe(writes + 1);
    expect(answer).not.toBe("not-known");
    if (answer === "not-known") return;
    expect(answer.map(({ topic }) => topic)).toEqual([OWN_TOPIC, "alpha", "zeta"]);
    const next = await world.start();
    expect(next.mail.options.listWasAsked).toBe(false);
    expect(next.mail.options.changes).toEqual(answer);
    const saved = world.writes;
    expect(await next.mail.host.wholeList()).toEqual(answer);
    expect(world.writes).toBe(saved);
  });

  test("a topic that Envoy's list had lost is told and stays an open change, also after a kill", async () => {
    const lowerInTheSameLog = { ...AT, listSeq: 3n };
    for (const at of [lowerInTheSameLog, IN_ANOTHER_LOG]) {
      const world = new World();
      await (await world.start()).mail.host.save(news({ list: list("alerts", "deploys") }));
      const asked = await (await world.start()).mail.host.wholeList();
      if (asked === "not-known") throw new Error("the follows were lost");
      expect(asked.map(({ topic }) => topic)).toEqual(["alerts", "deploys"]);

      const { host, options } = (await world.start()).mail;
      expect(options.savedList).toEqual({ at: AT, topics: ["alerts", "deploys"] });
      expect(await host.wholeList()).toEqual(asked);
      await host.save(
        news({
          list: { ...list("alerts"), at },
          takenOn: [{ topic: "deploys", reason: "changed_elsewhere" }],
        })
      );
      await world.settle();
      const next = (await world.start()).mail;
      await world.settle();
      expect(next.options.savedList).toEqual({ at, topics: ["alerts"] });
      expect(next.options.listWasAsked).toBe(false);
      expect(next.options.changes.map(({ id }) => id)).toEqual(asked.map(({ id }) => id));
      expect(marked(next.options.changes)).toEqual(["alerts"]);
      expect(world.read).toEqual([followedAgain("deploys")]);
    }
  });

  test("without a saved list, a topic from before is told as followed again and a first follow is not, also after a kill", async () => {
    const answerWholeList = async ({ host }: Process["mail"]) => {
      const given = await host.wholeList();
      if (given === "not-known") throw new Error("the follows were lost");
      const lost = marked(given).filter((topic) => topic !== "alerts");
      await host.save(
        news({
          list: list("alerts"),
          takenOn: lost.map((topic) => ({ topic, reason: "changed_elsewhere" as const })),
        })
      );
    };
    for (const at of [1, 2]) {
      for (const when of ["before", "after"] as const) {
        const world = new World(follows("alerts", "deploys"));
        const killed = await world.start();
        await handedOn(killed.mail, [{ topic: "builds", kind: "follow" }]);
        world.kill = { at: world.writes + at, when };
        const cut = endOf(answerWholeList(killed.mail));
        await world.settle();
        expect(killed.isAlive).toBe(false);
        expect(await cut).toBe("AbortError");
        for (let start = 0; start < 2; start += 1) {
          await answerWholeList((await world.start()).mail);
          await world.settle();
        }
        expect({ at, when, read: world.read }).toEqual({
          at,
          when,
          read: [followedAgain("deploys")],
        });
      }
    }
  });

  const onTheRelay = (followed: Readonly<Record<string, number>>): NewRecord => ({
    kind: "relay-position",
    payload: { consumer: "stream-a", sequence: 4, follows: followed },
  });
  const askedFor: NewRecord = {
    kind: "follow-change",
    payload: { operation: "change", added: { asked: ["alerts"] }, removed: {} },
  };
  test.each<{
    readonly of: string;
    readonly seeds: readonly NewRecord[];
    readonly given: "not-known" | readonly TopicChange[];
  }>([
    { of: "followed nothing on the relay", seeds: [onTheRelay({})], given: [] },
    {
      of: "followed a topic on the relay and has no list of it",
      seeds: [onTheRelay({ "notifications.team.alerts": T0 })],
      given: "not-known",
    },
    {
      of: "asked for a topic that no list has",
      seeds: [askedFor, onTheRelay({})],
      given: "not-known",
    },
    {
      of: "lost its records before it ran on the relay",
      seeds: [native({ recordLostAt: T0 }), onTheRelay({})],
      given: "not-known",
    },
    { of: "never ran on the relay", seeds: [], given: "not-known" },
  ])("the whole list of a session that $of is $given", async ({ seeds, given }) => {
    const { host } = (await new World(...seeds).start()).mail;
    expect(await host.wholeList()).toEqual(given);
  });

  test("a follow says that its topic was followed before only after an answer had taken one", async () => {
    const world = new World(follows("alerts"));
    const { mail } = await world.start();
    const follow = (...topics: readonly string[]) =>
      handedOn(
        mail,
        topics.map((topic) => ({ topic, kind: "follow" as const }))
      );
    const first = [...(await follow("builds", "builds")), ...(await follow("builds"))];
    expect(marked(first)).toEqual([]);
    expect(marked(await follow("alerts"))).toEqual(["alerts"]);
    expect(marked(await follow("alerts", "alerts"))).toEqual(["alerts", "alerts"]);
    await mail.host.save(
      news({ answered: first.map(({ id }) => id), list: list("alerts", "builds") })
    );
    expect(marked(await follow("builds"))).toEqual(["builds"]);
    await handedOn(mail, [{ topic: "alerts", kind: "unfollow" }]);
    expect(marked(await follow("alerts"))).toEqual([]);
    const { options } = (await world.start()).mail;
    expect(marked(options.changes)).toEqual(["alerts", "alerts", "alerts", "builds"]);
  });

  test("a name of an own subagent never says that it was followed before", async () => {
    const address = taskSubagentAddress(SESSION, "reader");
    const names = [`notifications.agent.${address}`, `notifications.agent.ALPHA.${address}`];
    const open = async () => (await new World(follows("alerts", ...names)).start()).mail;
    const given = await (await open()).host.wholeList();
    expect(given === "not-known" ? given : marked(given)).toEqual(["alerts"]);
    const repeated = [...names, "alerts"].map((topic) => ({ topic, kind: "follow" as const }));
    expect(marked(await handedOn(await open(), repeated))).toEqual(["alerts"]);
  });

  test.each(["before", "after"])(
    "a follow that the agent repeats right %s the save that tells its topic leaves one line and no word",
    async (order) => {
      const world = new World(follows("alerts", "deploys"));
      const { mail } = await world.start();
      await mail.host.wholeList();
      const written = Promise.withResolvers<void>();
      world.holdWrite = () => written.promise;
      const repeat = () => handedOn(mail, [{ topic: "deploys", kind: "follow" }]);
      const tell = () =>
        mail.host.save(
          news({
            list: list("alerts"),
            takenOn: [{ topic: "deploys", reason: "changed_elsewhere" }],
          })
        );
      const calls = order === "before" ? [repeat(), tell()] : [tell(), repeat()];
      await world.settle();
      written.resolve();
      await Promise.all(calls);
      await world.settle();
      const { options } = (await world.start()).mail;
      expect(options.changes.map(({ topic }) => topic)).toEqual(["alerts", "deploys", "deploys"]);
      expect(marked(options.changes)).toEqual(["alerts"]);
      expect(world.read).toEqual([followedAgain("deploys")]);
    }
  );

  describe("a topic that Envoy takes off", () => {
    const removal = { topic: "deploys", reason: "no_right" };
    const gone = refusedWords(removal);
    const removed = (fields: Partial<SessionNews> = {}) => news({ takenOff: [removal], ...fields });
    const follow = { topic: "deploys", kind: "follow" } as const;
    const topicsGiven = async ({ host }: Process["mail"]) => {
      const given = await host.wholeList();
      return given === "not-known" ? given : given.map(({ topic }) => topic);
    };

    test.each([
      ["the library asked for the whole list", (mail: Process["mail"]) => mail.host.wholeList()],
      ["the agent followed it twice more", (mail) => handedOn(mail, [follow, follow])],
    ] as readonly (readonly [string, (mail: Process["mail"]) => Promise<unknown>])[])(
      "takes each follow from before with it, where %s before the write of its notice",
      async (_, write) => {
        const world = new World(follows("alerts", "deploys"));
        const { mail } = await world.start();
        const free = Promise.withResolvers<void>();
        world.holdWrite = () => free.promise;
        const calls = [write(mail), mail.host.save(removed())];
        await world.settle();
        free.resolve();
        await Promise.all(calls);
        const next = (await world.start()).mail;
        expect(next.options.changes.map(({ topic }) => topic)).not.toContain("deploys");
        expect(next.options.savedList).toBeUndefined();
        expect(world.read).toEqual([gone]);
        expect(await topicsGiven(next)).toEqual(["alerts"]);
        expect(marked(await handedOn(next, [follow]))).toEqual([]);
      }
    );

    test("ends the open follow of what was followed before, also where the same save has the topic in its list", async () => {
      const world = new World(follows("alerts", "deploys"));
      const { mail } = await world.start();
      expect(marked(await handedOn(mail, [follow]))).toEqual(["deploys"]);
      await mail.host.save(removed({ list: list("alerts", "deploys") }));
      expect((await world.start()).mail.options.changes).toEqual([]);
      expect(world.read).toEqual([gone]);
    });

    test("is not in a whole list that is asked for while its notice is written", async () => {
      const world = new World(follows("alerts", "deploys"));
      const { mail } = await world.start();
      const free = Promise.withResolvers<void>();
      world.holdWrite = () => free.promise;
      const told = mail.host.save(removed());
      const given = topicsGiven(mail);
      await world.settle();
      free.resolve();
      await told;
      expect(await given).toEqual(["alerts"]);
    });

    test.each([
      ["before", ["alerts", "deploys"], []],
      ["after", ["alerts"], [gone]],
    ] as readonly (readonly ["before" | "after", string[], string[]])[])(
      "leaves the follows and the saved list with its notice or not at all, where the program stops right %s that write",
      async (when, topics, lines) => {
        const world = new World();
        const process = await world.start();
        await process.mail.host.save(news({ list: list("alerts", "deploys") }));
        world.kill = { at: world.writes + 2, when };
        const asked = process.mail.host.wholeList();
        const cut = endOf(process.mail.host.save(removed()));
        await world.settle();
        await asked;
        expect(process.isAlive).toBe(false);
        expect(await cut).toBe("AbortError");
        const next = (await world.start()).mail;
        expect(marked(next.options.changes)).toEqual(topics);
        expect(next.options.savedList).toEqual({ at: AT, topics });
        expect(world.read).toEqual(lines);
        await next.host.save(removed());
        const { options } = (await world.start()).mail;
        expect(marked(options.changes)).toEqual(["alerts"]);
        expect(options.savedList).toEqual({ at: AT, topics: ["alerts"] });
        expect(world.read).toEqual([...lines, gone]);
      }
    );

    test("stays followed and in the saved list where another program of the session ended it", async () => {
      const world = new World();
      const { host } = (await world.start()).mail;
      await host.save(news({ list: list("alerts", "deploys") }));
      const given = await host.wholeList();
      if (given === "not-known") throw new Error("the follows were lost");
      expect(marked(given)).toEqual(["alerts", "deploys"]);
      await host.save(news({ takenOff: [{ topic: "deploys", reason: "changed_elsewhere" }] }));
      const { options } = (await world.start()).mail;
      expect(options.changes).toEqual(given);
      expect(options.savedList).toEqual({ at: AT, topics: ["alerts", "deploys"] });
      expect(await topicsOf(world)).toEqual(["alerts", "deploys"]);
    });

    test("leaves a first follow, an end, and a follow that came after an end", async () => {
      const world = new World(follows("alerts", "deploys", "docs"));
      const { mail } = await world.start();
      const made = await handedOn(mail, [
        { topic: "builds", kind: "follow" },
        { topic: "docs", kind: "unfollow" },
        follow,
        { topic: "deploys", kind: "unfollow" },
        follow,
      ]);
      expect(marked(made)).toEqual(["deploys"]);
      await mail.host.save(
        news({
          takenOff: ["builds", "deploys", "docs"].map((topic) => ({ topic, reason: "no_right" })),
        })
      );
      const { options } = (await world.start()).mail;
      expect(options.changes).toEqual(made.filter(({ wasFollowed }) => wasFollowed !== true));
      expect(await topicsOf(world)).toEqual(["alerts", "builds", "deploys"]);
    });

    test.each([
      ["refused", { refused: [removal], list: list("alerts") }, [gone], ["alerts"]],
      ["stored", { list: list("alerts", "deploys") }, [], ["alerts", "deploys"]],
    ] as readonly (readonly [string, Partial<SessionNews>, string[], string[]])[])(
      "says nothing while a follow without the mark waits, until that one is %s",
      async (_, answer, lines, topics) => {
        for (const [listed, wishes] of [
          [["alerts"], [follow]],
          [
            ["alerts", "deploys"],
            [{ topic: "deploys", kind: "unfollow" }, follow],
          ],
        ] as const) {
          const world = new World();
          await (await world.start()).mail.host.save(news({ list: list(...listed) }));
          const { mail } = await world.start();
          const made = await handedOn(mail, wishes);
          expect(marked(made)).toEqual([]);
          await mail.host.save(removed());
          await world.settle();
          expect(world.read).toEqual([]);
          expect(await topicsOf(world)).toEqual(["alerts", "deploys"]);
          const { host, options } = (await world.start()).mail;
          expect(options.changes).toEqual(made);
          expect(options.savedList).toEqual({ at: AT, topics: ["alerts"] });
          await host.save(news({ answered: made.map(({ id }) => id), ...answer }));
          const next = (await world.start()).mail;
          expect(world.read).toEqual(lines);
          expect(next.options.changes).toEqual([]);
          expect(next.options.savedList).toEqual({ at: AT, topics });
          expect(await topicsOf(world)).toEqual(topics);
        }
      }
    );

    test("stays in a list that comes with the answer to its new follow", async () => {
      const world = new World();
      const { mail } = await world.start();
      await mail.host.save(news({ list: list("alerts", "deploys") }));
      const made = await handedOn(mail, [{ topic: "deploys", kind: "unfollow" }, follow]);
      await mail.host.save(removed());
      await mail.host.save(
        news({ answered: made.map(({ id }) => id), list: list("alerts", "deploys") })
      );
      const { options } = (await world.start()).mail;
      expect(options.savedList).toEqual({ at: AT, topics: ["alerts", "deploys"] });
      expect(options.changes).toEqual([]);
      expect(await topicsOf(world)).toEqual(["alerts", "deploys"]);
      expect(world.read).toEqual([]);
    });

    test("is told of what it leaves out again once it is back", async () => {
      const world = new World();
      const { host } = (await world.start()).mail;
      const what = ["private_projects"];
      const leavesOut = ["alerts", "deploys"].map((topic) => ({ topic, what }));
      const both = { ...list("alerts", "deploys"), leavesOut };
      await host.save(news({ list: both }));
      await host.save(removed());
      await world.settle();
      const earlier = world.read.length;
      await host.save(news({ list: both }));
      await world.settle();
      expect(world.read.slice(earlier)).toEqual(leavesOut.slice(1).map(leavesOutWords));
    });

    test("is told beside a topic that the same list adds back, and once more where it is named again after a stop", async () => {
      const world = new World(follows("alerts", "builds", "deploys"));
      const { host } = (await world.start()).mail;
      await host.wholeList();
      await host.save(
        removed({
          list: list("alerts"),
          takenOn: [{ topic: "builds", reason: "changed_elsewhere" }],
        })
      );
      const next = (await world.start()).mail;
      expect(next.options.changes.map(({ topic }) => topic)).toEqual(["alerts", "builds"]);
      expect(marked(next.options.changes)).toEqual(["alerts"]);
      await next.host.save(removed({ list: list("alerts") }));
      await world.settle();
      expect(world.read).toEqual([gone, followedAgain("builds"), gone]);
    });

    test("is told again at a second removal before any list, which changes nothing else", async () => {
      const world = new World();
      const { mail } = await world.start();
      await mail.host.save(news({ list: list("alerts", "deploys") }));
      await handedOn(mail, [{ topic: "builds", kind: "follow" }]);
      await mail.host.save(removed());
      const saved = async () => {
        const view = await world.view();
        const { changes, list: savedList } = view.native;
        return { follows: savedFollows(view).state, changes: [...changes.values()], savedList };
      };
      const before = await saved();
      await mail.host.save(removed());
      await world.settle();
      expect(world.read).toEqual([gone, gone]);
      expect(await saved()).toEqual(before);
      expect(await topicsOf(world)).toEqual(["alerts", "builds"]);
    });

    test("is told at each removal before the first list too, and not while a new follow of it waits", async () => {
      const world = new World();
      const { mail } = await world.start();
      const hidden = { topic: "deploys", reason: "private_project" };
      await mail.host.save(removed());
      await mail.host.save(news({ takenOff: [hidden] }));
      await world.settle();
      expect(world.read).toEqual([gone, refusedWords(hidden)]);
      const made = await handedOn(mail, [follow]);
      await mail.host.save(removed());
      expect((await world.start()).mail.options.changes).toEqual(made);
      expect(world.read).toHaveLength(2);
    });

    test("that came back in a list before is told as off while a new follow of it waits, stays, and ends at a later removal", async () => {
      const world = new World();
      const { host } = (await world.start()).mail;
      await host.save(news({ list: list("alerts", "deploys") }));
      await host.wholeList();
      await host.save(news({ list: list("alerts"), takenOn: [elsewhere] }));

      const back = (await world.start()).mail;
      const { changes } = back.options;
      expect(changes.map(({ topic }) => topic)).toEqual(["alerts", "deploys"]);
      expect(marked(changes)).toEqual(["alerts"]);
      await back.host.save(
        news({ answered: changes.map(({ id }) => id), list: newer("alerts", "deploys") })
      );

      const listed = (await world.start()).mail;
      expect(listed.options.changes).toEqual([]);
      const made = await handedOn(listed, [follow]);
      expect(marked(made)).toEqual(["deploys"]);
      const at = { ...AT, listSeq: AT.listSeq + 2n };
      await listed.host.save(news({ list: { ...list("alerts"), at }, takenOff: [elsewhere] }));

      const off = (await world.start()).mail;
      const read = [followedAgain("deploys"), refusedWords(elsewhere)];
      expect(world.read).toEqual(read);
      expect(off.options.changes).toEqual(made);
      expect(await topicsOf(world)).toEqual(["alerts", "deploys"]);
      await off.host.save(removed());

      expect((await world.start()).mail.options.changes).toEqual([]);
      expect(world.read).toEqual([...read, gone]);
      expect(await topicsOf(world)).toEqual(["alerts"]);
    });

    test("is told and leaves the list of the same save too", async () => {
      const world = new World();
      const { mail } = await world.start();
      await mail.host.save(news({ list: list("alerts", "deploys") }));
      await mail.host.save(removed({ list: newer("alerts", "deploys") }));
      expect((await world.start()).mail.options.savedList).toEqual({
        at: NEWER,
        topics: ["alerts"],
      });
      expect(await topicsOf(world)).toEqual(["alerts"]);
      expect(world.read).toEqual([gone]);
    });

    test("is told where only another program of the session followed it", async () => {
      const world = new World(follows("alerts"));
      await (await world.start()).mail.host.save(removed());
      await world.settle();
      expect(world.read).toEqual([gone]);
      expect(await topicsOf(world)).toEqual(["alerts"]);
    });

    test("is not told while an end that the agent made waits", async () => {
      const world = new World(follows("alerts", "deploys"));
      const { mail } = await world.start();
      const ended = await handedOn(mail, [{ topic: "deploys", kind: "unfollow" }]);
      await mail.host.save(removed());
      expect((await world.start()).mail.options.changes).toEqual(ended);
      expect(world.read).toEqual([]);
    });

    test.each([
      ["says that the topic was followed before", [follow], ["deploys"]],
      ["came after an end", [{ topic: "deploys", kind: "unfollow" }, follow], []],
    ] as const)(
      "is told where another program ended it, although a follow waits that %s",
      async (_, wishes, markedTopics) => {
        const world = new World();
        const { mail } = await world.start();
        await mail.host.save(news({ list: list("alerts", "deploys") }));
        const made = await handedOn(mail, wishes);
        expect(marked(made)).toEqual([...markedTopics]);
        await mail.host.save(news({ list: newer("alerts"), takenOff: [elsewhere] }));
        const { host, options } = (await world.start()).mail;
        expect(options.changes).toEqual(made);
        expect(options.savedList).toEqual({ at: NEWER, topics: ["alerts"] });
        expect(await topicsOf(world)).toEqual(["alerts", "deploys"]);
        await host.save(
          news({ answered: made.map(({ id }) => id), list: newer("alerts", "deploys") })
        );
        expect((await world.start()).mail.options.changes).toEqual([]);
        expect(await topicsOf(world)).toEqual(["alerts", "deploys"]);
        expect(world.read).toEqual([refusedWords(elsewhere)]);
      }
    );

    test.each([
      ["a higher number", NEWER],
      ["a lower number", { ...AT, listSeq: 3n }],
      ["another log", IN_ANOTHER_LOG],
    ] as const)(
      "is followed again right after its line, where a list with %s says that another program took it on",
      async (_, at) => {
        const world = new World();
        const { host } = (await world.start()).mail;
        await host.save(news({ list: list("alerts", "deploys") }));
        await host.save(removed());
        await host.save(news({ list: { ...list("alerts", "deploys"), at }, takenOn: [elsewhere] }));
        await world.settle();
        expect(world.read).toEqual([gone, takenOnWords("deploys")]);
        expect(await topicsOf(world)).toEqual(["alerts", "deploys"]);
        expect((await world.start()).mail.options.savedList).toEqual({
          at,
          topics: ["alerts", "deploys"],
        });
      }
    );

    test.each([
      ["the session followed", ["alerts", "deploys"]],
      ["only Envoy's old path knew", ["alerts"]],
    ] as const)(
      "has one line where %s it and only the removals of a move's answer name it",
      async (_, before) => {
        const world = new World(follows(...before));
        const { host } = (await world.start()).mail;
        await host.wholeList();
        await host.save(
          removed({
            list: list("alerts", "builds"),
            takenOn: [{ topic: "builds", reason: "move" }],
          })
        );
        const { options } = (await world.start()).mail;
        expect(options.savedList).toEqual({ at: AT, topics: ["alerts", "builds"] });
        expect(await topicsOf(world)).toEqual(["alerts", "builds"]);
        expect(world.read).toEqual([
          gone,
          "This session follows these topics too, from Envoy's old path: builds.",
        ]);
      }
    );

    test("waits for a whole list that the store takes three minutes to save, and then ends its follow", async () => {
      const world = new World(follows("alerts", "deploys"));
      const { mail } = await world.start();
      const free = Promise.withResolvers<void>();
      world.holdWrite = () => free.promise;
      const answers: string[] = [];
      const given = topicsGiven(mail).then((topics) => {
        answers.push("whole list");
        return topics;
      });
      const told = mail.host.save(removed()).then(() => answers.push("removal"));
      await world.pass(3 * MINUTE);
      expect(answers).toEqual([]);
      free.resolve();
      await told;
      expect(answers).toEqual(["whole list", "removal"]);
      expect(await given).toEqual(["alerts", "deploys"]);
      await mail.host.save(news({ list: list("alerts", "builds") }));
      const { options } = (await world.start()).mail;
      expect(options.changes.map(({ topic }) => topic)).toEqual(["alerts"]);
      expect(options.savedList).toEqual({ at: AT, topics: ["alerts", "builds"] });
      expect(world.read).toEqual([gone]);
    });

    test("stays followed anew when its removal is repeated, and a later removal is told too", async () => {
      const world = new World(follows("alerts", "deploys"));
      const { mail } = await world.start();
      await mail.host.save(removed());
      const [again] = await handedOn(mail, [follow]);
      if (again === undefined) throw new Error("the follow was not saved");
      expect(again.wasFollowed).toBeUndefined();
      await (await world.start()).mail.host.save(removed());
      const { host, options } = (await world.start()).mail;
      expect(options.changes).toEqual([again]);
      await host.save(news({ answered: [again.id], list: list("alerts", "deploys") }));
      await world.settle();
      const earlier = world.read.length;
      await host.save(removed());
      await world.settle();
      expect(world.read.slice(earlier)).toEqual([gone]);
      expect(await topicsOf(world)).toEqual(["alerts"]);
    });

    test.each([
      ["a heartbeat", {}],
      ["a list", { list: list("alerts") }],
    ] as const)(
      "by %s is gone from the saved list, so a start can tell that another program added it again",
      async (_, named) => {
        const world = new World();
        const first = (await world.start()).mail;
        await first.host.save(news({ list: list("alerts", "deploys") }));
        await first.host.save(removed(named));
        const { host, options } = (await world.start()).mail;
        expect(options.savedList).toEqual({ at: AT, topics: ["alerts"] });
        await host.save(
          news({
            list: list("alerts", "deploys"),
            takenOn: [{ topic: "deploys", reason: "changed_elsewhere" }],
          })
        );
        await world.settle();
        expect(world.read).toEqual([gone, takenOnWords("deploys")]);
        expect(await topicsOf(world)).toEqual(["alerts", "deploys"]);
      }
    );

    test("stays followed where another program takes it on while its removal is saved", async () => {
      const world = new World();
      const { mail } = await world.start();
      await mail.host.save(news({ list: list("alerts", "deploys") }));
      const free = holdFirst(world, ({ notices }) => notices !== undefined);
      const followed = handedOn(mail, [follow]);
      const calls = [mail.host.save(removed())];
      await world.settle();
      expect(marked(await followed)).toEqual(["deploys"]);
      calls.push(mail.host.save(news({ list: newer("alerts", "deploys"), takenOn: [elsewhere] })));
      await world.settle();
      free.resolve();
      await Promise.all(calls);
      await world.settle();
      expect(await topicsOf(world)).toEqual(["alerts", "deploys"]);
      expect(world.read).toEqual([gone, takenOnWords("deploys")]);
      const { options } = (await world.start()).mail;
      expect(options.changes).toEqual([]);
      expect(options.savedList).toEqual({ at: NEWER, topics: ["alerts", "deploys"] });
    });

    test("is followed by the library's own follow where Envoy cannot judge it yet, after both words", async () => {
      const world = new World();
      const { mail } = await world.start();
      await mail.host.save(news({ list: list("alerts", "deploys") }));
      const free = holdFirst(world, ({ notices }) => notices !== undefined);
      const calls = [
        handedOn(mail, [follow]),
        mail.host.save(removed()),
        mail.host.save(news({ list: newer("alerts", "deploys"), takenOn: [elsewhere] })),
        mail.host.save(news({ list: newer("alerts"), changes: [made] })),
      ];
      await world.settle();
      free.resolve();
      await Promise.all(calls);
      await world.settle();
      const next = (await world.start()).mail;
      expect(next.options.changes).toEqual([made]);
      expect(await topicsOf(world)).toEqual(["alerts", "deploys"]);
      await next.host.save(news({ answered: [made.id], list: newer("alerts", "deploys") }));
      expect((await world.start()).mail.options.changes).toEqual([]);
      expect(await topicsOf(world)).toEqual(["alerts", "deploys"]);
      expect(world.read).toEqual([gone, takenOnWords("deploys")]);
    });
  });

  test.each([
    ["follow is stored and another program ends it", "follow", ["alerts"]],
    ["end is stored and another program follows it", "unfollow", ["alerts", "deploys"]],
  ] as const)(
    "a topic is told once and keeps the later state where its %s before that answer is saved",
    async (_, kind, later) => {
      const world = new World();
      const { mail } = await world.start();
      await mail.host.save(news({ list: list(...later) }));
      const answered = (await handedOn(mail, [{ topic: "deploys", kind }])).map(({ id }) => id);
      const free = holdFirst(world, (saved) => saved.answered !== undefined);
      const stored = kind === "follow" ? list("alerts", "deploys") : list("alerts");
      const calls = [mail.host.save(news({ answered, list: stored }))];
      await world.settle();
      const word = kind === "follow" ? { takenOff: [elsewhere] } : { takenOn: [elsewhere] };
      calls.push(mail.host.save(news({ list: newer(...later), ...word })));
      await world.settle();
      free.resolve();
      await Promise.all(calls);
      await world.settle();
      expect(world.read).toEqual([
        kind === "follow" ? refusedWords(elsewhere) : takenOnWords("deploys"),
      ]);
      expect(await topicsOf(world)).toEqual([...later]);
      const { options } = (await world.start()).mail;
      expect(options.changes).toEqual([]);
      expect(options.savedList).toEqual({ at: NEWER, topics: [...later] });
    }
  );

  test("a follow is at the library before the save that waits behind it is written", async () => {
    const world = new World(follows("alerts"));
    const { mail } = await world.start();
    const order: string[] = [];
    const free = Promise.withResolvers<void>();
    world.holdWrite = (batch) => {
      if (batch.some((record) => newsOf(record)?.list !== undefined))
        order.push("the save is written");
      return free.promise;
    };
    const followed = mail.change([{ topic: "builds", kind: "follow" }], ([change]) => {
      order.push(`the library has ${change?.topic}`);
    });
    const saved = mail.host.save(news({ list: list("alerts") })).then(() => {
      order.push("the save is answered");
    });
    await world.settle();
    expect(order).toEqual([]);
    free.resolve();
    await Promise.all([followed, saved]);
    await world.settle();
    expect(order).toEqual([
      "the library has builds",
      "the save is written",
      "the save is answered",
    ]);
  });

  test("a second change of one topic waits with the first while the store is silent, and both reach the library in order", async () => {
    const world = new World(follows("alerts"));
    const { mail } = await world.start();
    world.store.setOutage("append");
    const given: string[] = [];
    const changes = (["unfollow", "follow"] as const).map((kind) =>
      mail.change([{ topic: "alerts", kind }], (made) => {
        given.push(...made.map((change) => change.kind));
      })
    );
    await world.pass(MINUTE);
    expect(given).toEqual([]);
    world.store.setOutage();
    await world.pass(1_000);
    await Promise.all(changes);
    expect(given).toEqual(["unfollow", "follow"]);
    const { options } = (await world.start()).mail;
    expect(options.changes.map(({ kind }) => kind)).toEqual(["unfollow", "follow"]);
  });

  test("each topic of the whole list is saved as a change before the library gets it", async () => {
    for (const when of ["before", "after"] as const) {
      const world = new World(follows("alerts", "deploys"));
      const process = await world.start();
      const [waiting] = await handedOn(process.mail, [{ topic: "builds", kind: "follow" }]);
      if (waiting === undefined) throw new Error("the change was not saved");
      world.kill = { at: world.writes + 1, when };
      const cut = endOf(process.mail.host.wholeList());
      await world.settle();
      expect(process.isAlive).toBe(false);
      expect(await cut).toBe("AbortError");

      const { host, options } = (await world.start()).mail;
      expect(options.listWasAsked).toBe(false);
      expect(options.changes[0]).toEqual(waiting);
      expect(options.changes.slice(1).map(({ topic }) => topic)).toEqual(
        when === "after" ? ["alerts", "deploys"] : []
      );
      const given = await host.wholeList();
      if (given === "not-known") throw new Error("the follows were lost");
      expect(given.map(({ topic }) => topic)).toEqual(["alerts", "builds", "deploys"]);
      const { changes } = (await world.view()).native;
      expect(changes.size).toBe(3);
      expect(given.map(({ id }) => changes.get(id))).toEqual([...given]);
    }
  });

  test("a whole list that is asked for again has the topics of that moment", async () => {
    const world = new World(follows("alerts", "deploys"));
    const { mail } = await world.start();
    const first = await mail.host.wholeList();
    if (first === "not-known") throw new Error("the follows were lost");
    const made = await handedOn(mail, [
      { topic: "alerts", kind: "unfollow" },
      { topic: "docs", kind: "follow" },
    ]);
    await mail.host.save(news({ answered: [...first, ...made].map(({ id }) => id) }));
    const again = await mail.host.wholeList();
    if (again === "not-known") throw new Error("the follows were lost");
    expect(again.map(({ topic }) => topic)).toEqual(["deploys", "docs"]);
    expect((await world.start()).mail.options.changes).toEqual(again);
  });

  test("unknown follows are said to be unknown, and nothing is saved for them", async () => {
    const world = new World();
    const { host } = (await world.start()).mail;
    const writes = world.writes;
    expect(await host.wholeList()).toBe("not-known");
    expect(world.writes).toBe(writes);
  });

  test.each([
    ["alone", []],
    ["beside a follow that waits", ["builds"]],
  ] as readonly (readonly [string, string[]])[])(
    "follows that are gone, %s, leave the saved list with its number and without topics",
    async (_, wished) => {
      const leavesOut = [{ topic: "deploys", what: ["private_projects"] }];
      const world = new World(
        native({ list: { topics: ["alerts", "deploys"], leavesOut, at: SAVED_AT } })
      );
      const { mail } = await world.start();
      const made = await handedOn(
        mail,
        wished.map((topic) => ({ topic, kind: "follow" as const }))
      );
      expect(await mail.host.wholeList()).toBe("not-known");
      await mail.host.save(news({ followsGone: true }));

      const { host, options } = (await world.start({ startsFirst: true })).mail;
      expect(options.savedList).toEqual({ at: AT, topics: [] });
      expect(options.isNew).toBe(false);
      expect(options.changes).toEqual(made);
      expect(await host.wholeList()).toEqual(made);
      await host.save(
        news({
          list: { ...list("deploys"), leavesOut },
          takenOn: [{ topic: "deploys", reason: "changed_elsewhere" }],
        })
      );
      await world.settle();
      expect(world.read).toEqual([
        FOLLOWS_GONE,
        ...leavesOut.map(leavesOutWords),
        takenOnWords("deploys"),
      ]);
    }
  );

  test("follows that are gone make no saved list where there was none", async () => {
    const world = new World();
    await (await world.start()).mail.host.save(news({ followsGone: true }));
    expect((await world.start()).mail.options.savedList).toBeUndefined();
  });

  test("a remembered list that goes out counts as asked for until the library's word, also after a kill", async () => {
    const world = new World(follows("alerts", "deploys"));
    const process = await world.start();
    world.kill = { at: world.writes + 1, when: "after" };
    const cut = endOf(process.mail.host.save(news({ listWasAsked: true })));
    await world.settle();
    expect(process.isAlive).toBe(false);
    expect(await cut).toBe("AbortError");

    const next = await world.start();
    expect(next.mail.options).toMatchObject({ listWasAsked: true, changes: [] });
    expect(savedFollows(await world.view()).state?.topics).toEqual(["alerts", "deploys"]);
    await next.mail.host.save(news({ listAskIsOver: true }));
    expect((await world.start()).mail.options.listWasAsked).toBe(false);
  });

  test.each(["before", "after"] as const)(
    "a list, the loss that it brings and the end of the mark stand together, where a kill comes right %s their write",
    async (when) => {
      const world = new World(follows("alerts"), native({ wholeList: "asked" }));
      const { host } = (await world.start()).mail;
      world.kill = { at: world.writes + 1, when };
      const cut = endOf(
        host.save(news({ list: list("alerts"), gap: loss({ followsSlept: true }) }))
      );
      await world.settle();
      expect(await cut).toBe("AbortError");
      const { options } = (await world.start()).mail;
      const isSaved = when === "after";
      expect(options.listWasAsked).toBe(!isSaved);
      expect(options.savedList).toEqual(isSaved ? { at: AT, topics: ["alerts"] } : undefined);
      expect(world.read).toHaveLength(isSaved ? 1 : 0);
    }
  );

  test("a loss that a page told is told again, once with each list that brings it", async () => {
    const world = new World(follows("alerts"));
    const process = await world.start();
    const line = `Messages to this session since ${NOON} may be missing. ${LATE_ONES} ${LOOK_UP}`;
    expect(await process.handle(gap())).toBe("handled");
    expect(world.read).toEqual([line]);
    for (const [at, lines] of [
      [AT, 2],
      [AT, 2],
      [NEWER, 3],
      [{ ...NEWER, write: "write-b" }, 4],
    ] as const) {
      await process.mail.host.save(news({ list: { ...list("alerts"), at }, gap: loss() }));
      await world.settle();
      expect(world.read).toEqual(Array.from({ length: lines }, () => line));
    }
  });

  test("a page's loss that a list told does not show, and another in the same words does", async () => {
    const world = new World(follows("alerts"));
    await (await world.start()).mail.host.save(news({ list: list("alerts"), gap: loss() }));
    const process = await world.start();
    expect(world.read).toHaveLength(1);
    expect(await process.handle(gap())).toBe("handled-before");
    expect(world.read).toHaveLength(1);
    expect(await process.handle(gap({ gap_id: "e".repeat(32) }))).toBe("handled");
    expect(world.read).toHaveLength(2);
    expect(new Set(world.read).size).toBe(1);
  });

  test("two own gaps on two pages both name the topics, although the program stops between them", async () => {
    const world = new World(follows("alerts", "deploys"));
    const { host } = (await world.start()).mail;
    await host.save(news({ listWasAsked: true }));
    await host.wholeList();
    for (const [last_lost, since] of [
      [5n, T0],
      [6n, T0 + HOUR],
    ] as const) {
      const process = await world.start();
      const followsSlept = process.mail.options.listWasAsked === true || undefined;
      expect(await process.handle(gap({ last_lost, since, followsSlept }))).toBe("handled");
    }
    expect(world.read).toEqual(
      [NOON, ONE].map(
        (time) =>
          `Messages of these topics since ${time} may be missing: alerts, deploys. ${LATE_ONES} This session follows them again from now on.`
      )
    );
  });

  test("a list without the session's own name does not end that name on the relay", async () => {
    const world = new World(follows(OWN_TOPIC, "alpha", "zeta"));
    const { host } = (await world.start()).mail;
    await host.save(news({ list: list("alpha", "zeta") }));
    await host.save(news({ list: newer("alpha") }));
    expect(savedFollows(await world.view()).state).toEqual({
      topics: ["alpha"],
      unfollowed: ["zeta"],
    });
  });

  test("a session is new until its first list is saved, and never where it was not started first", async () => {
    const world = new World();
    expect((await world.start()).mail.options.isNew).toBe(false);
    expect((await world.start({ startsFirst: true })).mail.options.isNew).toBe(true);
    const again = await world.start({ startsFirst: true });
    expect(again.mail.options.isNew).toBe(true);
    expect(await again.mail.host.wholeList()).toEqual([]);
    await again.mail.host.save(news({ list: list() }));
    expect((await world.start({ startsFirst: true })).mail.options.isNew).toBe(false);
  });

  test("a session names the one that it replaces, and gives the library no list of it", async () => {
    const old = new World();
    await (await old.start()).mail.host.save(news({ list: list("alerts", "deploys") }));
    const view = await old.view();
    expect(view.native.list?.topics).toEqual(["alerts", "deploys"]);
    const before = { ...view, binding: { ...BINDING, sessionId: "old-a" } };
    const world = new World(native({ replaces: replacedChain(before, "native") }));
    const { options } = (await world.start()).mail;
    expect(options.replaced).toEqual([{ session: "old-a" }]);
    expect(options.savedList).toBeUndefined();
  });

  test("a replaced session comes back with the answer that was saved", async () => {
    const world = new World(replaced());
    const { mail } = await world.start();
    expect(mail.options.replaced).toEqual([{ session: "old-a" }]);
    await mail.host.save(news({ replaced: [{ session: "old-a", answer: "taken" }] }));
    expect((await world.start()).mail.options.replaced).toEqual([
      { session: "old-a", answer: "taken" },
    ]);
  });

  test("what the session before had handled does not show after a kill either", async () => {
    const world = new World(replaced());
    world.kill = { at: 1, when: "after" };
    const killed = await world.start({ handledBefore: ["m-2"], earlierHere: ["old-a"] });
    expect(killed.isAlive).toBe(false);
    const process = await world.start();
    process.mail.host.tellSession({ kind: "last-handled", messageId: "m-2" });
    expect(await process.handle(message("m-2", "two", { from: "old-a" }))).toBe("handled-before");
    expect(await process.handle(message("m-3", "three", { from: "old-a" }))).toBe("handled");
    expect(world.read).toEqual([`${MAY_BE_A_REPEAT}\nthree`]);
    expect((await world.view()).native.lastHandledStoredAt).toBeUndefined();
  });

  test("what the session before had handled can come after this one has opened", async () => {
    const world = new World(replaced());
    world.earlier.set("old-a", new World());
    const ended = Promise.withResolvers<HandledBefore>();
    const process = await world.start({ handledBefore: ended.promise, earlierHere: ["old-a"] });
    const { handledBefore } = process.mail.options;
    let given: unknown;
    void Promise.resolve(handledBefore).then((handled) => {
      given = handled;
    });
    await world.settle();
    expect(given).toBeUndefined();
    world.store.setOutage("append");
    ended.resolve(["m-2"]);
    await world.settle();
    expect(given).toBeUndefined();
    world.store.setOutage();
    await world.pass(1_000);
    expect(given).toEqual(["m-2"]);
    expect(await process.handle(message("m-2", "two", { from: "old-a" }))).toBe("handled-before");
    expect(await process.handle(message("m-3", "three", { from: "old-a" }))).toBe("handled");
    expect(world.read).toEqual(["three"]);
  });

  test.each(["at once", "later"] as const)(
    "mail of a session whose end Envoy did not take says that it may be a repeat, where that is known %s",
    async (when) => {
      const world = new World(replaced());
      world.earlier.set("old-a", new World());
      const process = await world.start({
        handledBefore: when === "later" ? Promise.resolve("not-known" as const) : "not-known",
        earlierHere: ["old-a"],
      });
      expect(await process.mail.options.handledBefore).toEqual([]);
      expect(await process.handle(message("m-2", "two", { from: "old-a" }))).toBe("handled");
      expect(world.read).toEqual([`${MAY_BE_A_REPEAT}\ntwo`]);
    }
  );

  test("a name that the agent asked for makes no list, and lasts as long as its topic", async () => {
    const topic = "notifications.team.deploys";
    const wide = `${topic}.>`;
    const world = new World();
    const saved = async () => savedFollows(await world.view());
    const { mail } = await world.start();
    await handedOn(mail, [
      { topic, kind: "follow" },
      { topic: wide, kind: "follow" },
    ]);
    await mail.saveAsked([topic, "notifications.team.alerts"]);
    expect((await saved()).state).toBeUndefined();
    expect((await saved()).asked).toEqual([topic]);
    const next = (await world.start()).mail;
    await next.host.save(news({ list: list(topic, wide) }));
    expect((await saved()).state).toMatchObject({ topics: [topic, wide], asked: [topic] });
    await handedOn(next, [{ topic, kind: "unfollow" }]);
    expect((await saved()).state).toEqual({ topics: [wide], unfollowed: [topic] });
  });

  test("a name that another process of the session saved stays, and an own one that the agent took back goes", async () => {
    const [deploys, alerts] = ["notifications.team.deploys", "notifications.team.alerts"];
    const world = new World();
    const { mail } = await world.start();
    const other = (await world.openBeside()).mail;
    await handedOn(mail, [
      { topic: deploys, kind: "follow" },
      { topic: alerts, kind: "follow" },
    ]);
    const asked = async () => savedFollows(await world.view()).asked;
    await mail.saveAsked([deploys]);
    await other.saveAsked([alerts]);
    expect(await asked()).toEqual([deploys, alerts]);
    await other.saveAsked([]);
    expect(await asked()).toEqual([deploys]);
    await (await world.start()).mail.saveAsked([]);
    expect(await asked()).toEqual([]);
  });

  describe("a role that moves from the session before", () => {
    const copy = roleCopy(message("m-1", "for the role"));
    const nextAfter = (...sessions: readonly (readonly [string, World])[]): World => {
      const replaces = sessions.map(([session]) => ({ session, path: "native" as const }));
      const world = new NextWorld(native({ replaces }));
      for (const [session, before] of sessions) world.earlier.set(session, before);
      return world;
    };
    const moveFrom = async (before: World, options: Partial<SessionMailHostSetup> = {}) => {
      const world = nextAfter([SESSION, before]);
      const setup = { handledBefore: [], earlierHere: [SESSION], ...options };
      return { world, process: await world.start(setup) };
    };
    const hasShown = async (): Promise<World> => {
      const before = new World();
      (await before.start()).giveRole(ROLE, copy);
      await before.settle();
      expect(before.read).toEqual(["for the role"]);
      return before;
    };

    test("a message that the old session had shown does not show again", async () => {
      const { world, process } = await moveFrom(await hasShown());
      const again = process.giveRole(ROLE, copy);
      await world.settle();
      expect([process.answerTo(again), world.read]).toEqual(["handled-before", []]);
    });

    test("nor does one that an older session of the chain had shown", async () => {
      const world = nextAfter(["old-b", new NextWorld()], [SESSION, await hasShown()]);
      const process = await world.start();
      const again = process.giveRole(ROLE, copy);
      await world.settle();
      expect([process.answerTo(again), world.read]).toEqual(["handled-before", []]);
    });

    test.each([
      ["from its mailbox", { from: SESSION }],
      ["in the new session's own mailbox", {}],
    ])("nor does mail %s that an older session of the chain had shown", async (_where, item) => {
      const before = new World();
      expect(await (await before.start()).handle(message("m-1", "hello"))).toBe("handled");
      const world = nextAfter(["old-b", new NextWorld()], [SESSION, before]);
      const process = await world.start({ earlierHere: ["old-b", SESSION] });
      const word = await process.handle(message("m-1", "hello", item));
      expect([word, world.read]).toEqual(["handled-before", []]);
    });

    test("nor does one that an older session was shown when it was opened again after its successor", async () => {
      const seen = message("m-1", "hello", { mail: { first_at: T0 + HOUR } });
      const before = new World();
      await before.pass(HOUR);
      expect(await (await before.start()).handle(seen)).toBe("handled");
      const replaces = [
        { session: "old-b", path: "native" as const, connectedAt: T0 },
        { session: SESSION, path: "native" as const },
      ];
      const world = new NextWorld(native({ replaces }));
      world.earlier.set("old-b", new NextWorld()).set(SESSION, before);
      await world.pass(2 * HOUR);
      const process = await world.start({ earlierHere: ["old-b", SESSION] });
      expect([await process.handle(seen), world.read]).toEqual(["handled-before", []]);
    });

    test.each([
      ["is corrected after the move", -HOUR, 0],
      ["is measured only after the move", undefined, -HOUR],
    ])(
      "nor does one from before the move where the program's clock is an hour slow and %s",
      async (_when, atMove, since) => {
        const seen = message("m-1", "hello", { mail: { first_at: T0 + HOUR } });
        const before = new World();
        expect(await (await before.start()).handle(seen)).toBe("handled");
        const world = nextAfter([SESSION, before]);
        let offset: number | undefined = atMove;
        const process = await world.start({ earlierHere: [SESSION], clockOffset: () => offset });
        offset = since;
        expect([await process.handle(seen), world.read]).toEqual(["handled-before", []]);
      }
    );

    test("a message that the old session refused for good is refused here too", async () => {
      const before = new World();
      before.isNeverShown = true;
      const old = await before.start();
      const refused = old.giveRole(ROLE, copy);
      await before.settle();
      expect(old.answerTo(refused)).toBe("never");
      const { world, process } = await moveFrom(before);
      const again = process.giveRole(ROLE, copy);
      await world.settle();
      expect([process.answerTo(again), world.read]).toEqual(["never", []]);
    });

    test("a message from after the move is no repeat where the clock is an hour fast", async () => {
      const before = new World();
      before.store.setOutage("read");
      const { world, process } = await moveFrom(before, { clockOffset: () => HOUR });
      await process.handle(message("m-1", "new", { mail: { first_at: T0 - HOUR / 2 } }));
      expect(world.read).toEqual(["new"]);
    });

    test("what an operator gives again shows once for each time that it is given, in the whole chain", async () => {
      const given = (minutes: number) =>
        message("m-1", "hello", {
          from: SESSION,
          givenAgain: true,
          givenAt: T0 + minutes * MINUTE,
        });
      const before = new World();
      const old = await before.start();
      await old.handle(message("m-1", "hello"));
      await old.handle(given(1));
      expect(before.read).toEqual(["hello", `${GIVEN_AGAIN}\nhello`]);
      const world = nextAfter(["old-b", new NextWorld()], [SESSION, before]);
      const process = await world.start({ earlierHere: ["old-b", SESSION] });
      expect(await process.handle(given(1))).toBe("handled-before");
      expect(world.read).toEqual([]);
      expect(await process.handle(given(2))).toBe("handled");
      expect(world.read).toEqual([`${GIVEN_AGAIN}\nhello`]);
    });

    test("a command that the old session may have run does not run", async () => {
      const before = new World();
      before.store.setOutage("read");
      const { world, process } = await moveFrom(before);
      await process.handle(personsMessage("m-1", "!deploy", { from: SESSION }));
      expect(world.commands).toEqual([]);
      expect(world.posts).toEqual([
        { id: POST, result: { body: COMMAND_NOT_RUN, followUp: true } },
      ]);
    });

    test.each(["before", "after"] as const)(
      "a kill %s any write of the new session lets no message show a second time",
      async (when) => {
        for (let at = 1; ; at += 1) {
          const world = nextAfter([SESSION, await hasShown()]);
          world.kill = { at, when };
          const killed = await world.start({
            handledBefore: Promise.resolve(["m-other"]),
            earlierHere: [SESSION],
          });
          if (killed.isAlive) killed.giveRole(ROLE, copy);
          await world.settle();
          const wasKilled = !killed.isAlive;
          world.kill = undefined;
          const process = await world.start();
          const again = process.giveRole(ROLE, copy);
          await world.settle();
          expect([process.answerTo(again), world.read]).toEqual(["handled-before", []]);
          if (wasKilled) continue;
          expect(at).toBeGreaterThan(3);
          return;
        }
      }
    );

    test("a line of the old session counts, although its end was not saved", async () => {
      const before = new World();
      before.slow.set("for the role", noWord());
      const old = await before.start();
      const shown = old.giveRole(ROLE, copy);
      await before.settle();
      expect([old.answerTo(shown), before.read]).toEqual([undefined, ["for the role"]]);
      const { world, process } = await moveFrom(before);
      const again = process.giveRole(ROLE, copy);
      await world.settle();
      expect([process.answerTo(again), world.read]).toEqual(["handled-before", []]);
    });

    test.each([
      { knows: "does not know the end of", knowsHandOver: false, lines: [MAY_BE_A_REPEAT] },
      { knows: "knows not to have shown", knowsHandOver: true, lines: [] },
    ])(
      "a message that the old session had begun and that the harness $knows says so",
      async ({ knowsHandOver, lines }) => {
        const before = new World();
        before.isBusy = true;
        (await before.start()).giveRole(ROLE, copy);
        await before.settle();
        const [{ identity } = expect.unreachable()] = before.shown;
        before.seed({ kind: "hand-over", payload: { identity } });
        const { world, process } = await moveFrom(before);
        world.knowsHandOver = knowsHandOver;
        process.giveRole(ROLE, copy);
        await world.settle();
        expect(world.read).toEqual([[...lines, "for the role"].join("\n")]);
      }
    );

    test.each(["read", "findRow"] as const)(
      "where the old record does not answer a %s, a message from before the move says that it may be a repeat",
      async (operation) => {
        const before = new World();
        before.store.setOutage(operation);
        const { world, process } = await moveFrom(before);
        process.giveRole(ROLE, copy);
        const later = message("m-2", "a later one", { mail: { first_at: T0 + HOUR } });
        process.giveRole(ROLE, roleCopy(later));
        await world.settle();
        expect(world.read).toEqual([`${MAY_BE_A_REPEAT}\nfor the role`, "a later one"]);
      }
    );

    test("a message that the old session put off shows once, with no word of a repeat", async () => {
      const before = new World();
      const old = await before.start();
      const oldLeft = old.mail.leave();
      const late = old.giveRole(ROLE, copy);
      await before.settle();
      expect([old.answerTo(late), before.read]).toEqual(["not-now", []]);
      await oldLeft;
      const { world, process } = await moveFrom(before);
      process.giveRole(ROLE, copy);
      await world.settle();
      expect(world.read).toEqual(["for the role"]);
    });

    test("a loss that the old session had told is not told again", async () => {
      const before = new World();
      (await before.start()).giveRoleGap(ROLE, T0);
      await before.settle();
      expect(before.read).toHaveLength(1);
      const { world, process } = await moveFrom(before);
      process.giveRoleGap(ROLE, T0);
      await world.settle();
      expect(world.read).toEqual([]);
    });

    test("a waiting message leaves with the session, and one that is being shown is finished", async () => {
      const world = new World();
      world.isBusy = true;
      const process = await world.start();
      const waiting = process.giveRole(ROLE, copy);
      await world.settle();
      const processLeft = process.mail.leave();
      await world.becomeFree();
      expect([process.answerTo(waiting), world.read]).toEqual(["not-now", []]);
      await processLeft;

      const other = new World();
      const saving = Promise.withResolvers<void>();
      other.slow.set("for the role", saving.promise);
      const reader = await other.start();
      const shown = reader.giveRole(ROLE, copy);
      await other.settle();
      const readerLeft = reader.mail.leave();
      saving.resolve();
      await other.settle();
      expect([reader.answerTo(shown), other.read]).toEqual(["handled", ["for the role"]]);
      await readerLeft;
    });
  });

  test("an answer from before a further replacement comes back, and is told only once it differs", async () => {
    const held = { session: "old-a", answer: "held", by: "other-c" } as const;
    const world = new World(
      native({
        replaces: [
          { session: "old-b", path: "native" },
          { session: "old-a", path: "native", answer: { answer: "held", by: "other-c" } },
        ],
      })
    );
    const { mail } = await world.start();
    expect(mail.options.replaced).toEqual([{ session: "old-b" }, held]);
    await mail.host.save(news({ replaced: [{ session: "old-b", answer: "taken" }, held] }));
    await world.settle();
    expect(world.read).toEqual([]);
    await mail.host.save(news({ replaced: [{ ...held, by: "other-d" }] }));
    await world.settle();
    expect(world.read).toEqual([`${REPLACED} go to session other-d now.`]);
  });

  test("topics that a move added are told once, although the service names them again", async () => {
    const world = new World(follows("alerts"));
    const moved = news({
      list: list("alerts", "deploys"),
      takenOn: [{ topic: "deploys", reason: "move" }],
    });
    await (await world.start()).mail.host.save(moved);
    await (await world.start()).mail.host.save(moved);
    await world.settle();
    expect(world.read).toEqual([
      "This session follows these topics too, from Envoy's old path: deploys.",
    ]);
  });
});

describe("the library on this host", () => {
  const storedAs = (list_seq: bigint) => ({
    ...STORED,
    list: { ...standing, list_seq, topics: ["alerts"], came_by: 7n },
  });

  async function open(world: World) {
    const process = await world.start();
    const rig = withOptions(process.mail.options);
    rig.now = world.timeline.now();
    rig.event({ kind: "up" }).run();
    let done = 0;
    const settles = async (): Promise<void> => {
      for (const act of rig.acts.slice(done)) {
        done += 1;
        if (act.kind === "save") {
          await process.mail.host.save(act.news);
          rig.event({ kind: "saved", id: act.id }).run();
        } else if (act.kind === "give" && act.item.kind === "gap") {
          const word = await process.handle(act.item);
          if (word === undefined) throw new Error("the host gave no word");
          rig.event({ kind: "word", call: act.call, word }).run();
        }
      }
      if (done < rig.acts.length) await settles();
      await world.settle();
    };
    return { options: process.mail.options, rig, settles };
  }

  const kept = ({ rig }: Awaited<ReturnType<typeof open>>) => {
    const saved = rig.state.follows.savedList;
    return saved && { at: saved.at, topics: saved.topics };
  };

  test("a lost list, a loss and a removal leave the host with the list that the library holds", async () => {
    const world = new World();
    const lost = loss({ mailbox_id: "m1" });
    const first = await open(world);
    first.rig.answer("list", storedAs(1n));
    await first.settles();

    const recovering = await open(world);
    expect(recovering.options.savedList).toEqual(kept(first));
    recovering.rig.answer("list", { status: "no_list", last_write: null, came_by: 7n });
    await recovering.settles();
    recovering.rig.answer("list", { ...storedAs(11n), gap: lost });
    await recovering.settles();
    const slept = `Messages of these topics since ${NOON} may be missing: alerts. ${LATE_ONES} This session follows them again from now on.`;
    expect(world.read).toEqual([slept]);

    const next = await open(world);
    expect(next.options.listWasAsked).toBe(false);
    expect(next.options.savedList).toEqual(kept(recovering));
    expect(next.options.savedList?.at.listSeq).toBe(11n);
    next.rig.answer("list", storedAs(12n));
    await next.settles();
    ack(next.rig.answer("mail", page()));
    beat(next.rig, { ...known(), list_seq: 12n, gaps: true });
    next.rig.answer("mail", page([], 0n, { gaps: [lost] }));
    await next.settles();
    expect(currentReceipt(next.rig).gaps).toEqual([gapIdOf(lost)]);
    expect(world.read).toEqual([slept]);

    ack(next.rig);
    const removal = { topic: "alerts", reason: "no_right" };
    beat(next.rig, {
      ...known(),
      list_seq: 12n,
      taken_off: new Map([[removal.reason, [removal.topic]]]),
    });
    await next.settles();
    const last = await open(world);
    expect(last.options.savedList).toEqual(kept(next));
    expect(last.options.savedList?.topics).toEqual([]);
    expect(world.read).toEqual([slept, refusedWords(removal)]);
  });
});

describe("a list's answer that names a loss or a move", () => {
  const LOSS = { followsSlept: true, gap_id: LATER_GAP } as const;
  const SLEPT = `Messages of these topics since ${NOON} may be missing: builds. ${LATE_ONES} This session follows them again from now on.`;
  const answer = (write: string, fields: Parameters<typeof loss>[0] = {}) =>
    news({
      list: { ...list("builds"), at: { ...AT, write } },
      gap: loss({ ...LOSS, ...fields }),
    });

  test("the list, its loss, the line and the end of the question are one write", async () => {
    for (const when of ["before", "after"] as const) {
      const world = new World(follows("builds"));
      const process = await world.start();
      await process.mail.host.save(news({ listWasAsked: true }));
      world.kill = { at: world.writes + 1, when };
      const cut = endOf(process.mail.host.save(answer("write-1")));
      await world.settle();
      expect(process.isAlive).toBe(false);
      expect(await cut).toBe("AbortError");
      expect(world.read).toEqual([]);

      const isSaved = when === "after";
      const next = await world.start();
      expect(next.mail.options.listWasAsked).toBe(!isSaved);
      expect(next.mail.options.savedList?.topics).toEqual(isSaved ? ["builds"] : undefined);
      expect(world.read).toEqual(isSaved ? [SLEPT] : []);
      const word = await next.handle(gap(LOSS));
      expect(word).toBe(isSaved ? "handled-before" : "handled");
      expect(world.read).toHaveLength(1);
      await world.start();
      expect(world.read).toHaveLength(1);
    }
  });

  test("the same answer again tells nothing more, and another list or another loss does", async () => {
    const world = new World(follows("builds"));
    const { host } = (await world.start()).mail;
    for (const [saves, lines] of [
      [answer("write-1"), 1],
      [answer("write-1"), 1],
      [answer("write-2"), 2],
      [answer("write-2", { gap_id: "another loss" }), 3],
    ] as const) {
      await host.save(saves);
      await world.settle();
      expect(world.read).toEqual(Array.from({ length: lines }, () => SLEPT));
    }
  });

  test("a loss that a page has told is told again by a list's answer", async () => {
    const world = new World(follows("builds"));
    const process = await world.start();
    expect(await process.handle(gap(LOSS))).toBe("handled");
    await process.mail.host.save(answer("write-1"));
    await world.settle();
    expect(world.read).toEqual([SLEPT, SLEPT]);
    expect(await process.handle(gap(LOSS))).toBe("handled-before");
  });

  test("a page tells no loss that the record names beside another line", async () => {
    const told = { id: "a line of another form", text: "a loss", gapId: LATER_GAP };
    const world = new World(native({ notices: [told] }));
    const process = await world.start();
    await world.settle();
    expect(world.read).toEqual([told.text]);
    expect(await process.handle(gap(LOSS))).toBe("handled-before");
    expect(world.read).toEqual([told.text]);
  });

  test("losses that differ in their names alone are two", async () => {
    const world = new World();
    const process = await world.start();
    for (const gap_id of ["loss-1", "loss-2", "loss-1"])
      await process.handle(gap({ gap_id, last_lost: 5n }));
    expect(world.read).toHaveLength(2);
    expect((await world.view()).gaps.size).toBe(2);
  });

  test("what a move leaves open and what it does not take over are one write with its word", async () => {
    const world = new World(follows("alerts"));
    const { host } = (await world.start()).mail;
    const later = { id: "later-1", topic: "deploys", kind: "follow" as const };
    const refusal = { topic: "builds", reason: "not_taken_over" };
    world.isBusy = true;
    const writes = world.writes;
    await host.save(
      news({
        list: list("alerts", "docs"),
        takenOn: [
          { topic: "alerts", reason: "move" },
          { topic: "docs", reason: "move" },
        ],
        changes: [later],
        refused: [refusal],
        pathChangeSaved: "move-1",
      })
    );
    expect(world.writes).toBe(writes + 1);
    await world.becomeFree();
    expect([...world.read].sort()).toEqual([movedWords(["docs"]), refusedWords(refusal)].sort());

    const { mail } = await world.start();
    expect(mail.options).toMatchObject({ changes: [later], pathChangeSaved: "move-1" });
    expect(savedFollows(await world.view()).state?.topics).toEqual(["alerts", "docs", "deploys"]);
    await mail.host.save(news({ refused: [refusal] }));
    await world.settle();
    expect(world.read).toHaveLength(2);
    expect((await world.start()).mail.options.pathChangeSaved).toBe("move-1");
    const again = (await world.start()).mail.host;
    await again.save(news({ refused: [refusal], pathChangeSaved: "move-2" }));
    await world.settle();
    expect(world.read.slice(2)).toEqual([refusedWords(refusal)]);
  });
});

describe("a person's message that the program still holds from the path before", () => {
  const behindASlowOne = async (takesBack: TakenBack | Error) => {
    const world = new World();
    const asked: (boolean | undefined)[] = [];
    const written = Promise.withResolvers<DurableEffect>();
    world.takeOver = ({ person }) =>
      person?.id === OTHER_POST
        ? {
            admitted: Promise.resolve(),
            effect: written.promise,
            async takeBack(forStop) {
              asked.push(forStop);
              if (takesBack instanceof Error) throw takesBack;
              return takesBack;
            },
          }
        : undefined;
    const slow = Promise.withResolvers<Acceptance>();
    world.accept = () => slow.promise;
    const process = await world.start();
    process.give(personsMessage("m-1", "slow"));
    const held = process.give(personsMessage("m-2", "held", {}, { post: OTHER_POST }));
    await world.settle();
    return { world, process, held, asked, written, slow };
  };

  test.each([
    ["taken", "not-run"],
    ["not-known", "not-known"],
    ["seen", "not-known"],
  ] as const)(
    "a Stop that comes while an earlier message waits takes it back, and answers by the program's word: %s",
    async (word, end) => {
      const { world, process, held, asked, written } = await behindASlowOne(word);
      const stopping = process.mail.stop();
      await world.settle();
      const stopped = (await stopping).map(({ delivery, end }) => [delivery.id, end]);
      expect({ asked, stopped }).toEqual({
        asked: [true],
        stopped: [
          [POST, "not-run"],
          [OTHER_POST, end],
        ],
      });
      written.resolve(EFFECT);
      await world.settle();
      expect(process.answerTo(held)).toBe("handled");
      const { completions } = await world.view();
      const ends = new Map(
        completions.map(({ identity, outcome }) => [identity.person?.id, outcome.kind])
      );
      expect(ends.get(OTHER_POST)).toBe(
        ({ taken: "withdrawn", "not-known": "stop-not-known", seen: "conversation" } as const)[word]
      );
    }
  );

  test("a Stop at which the program fails to answer for one message takes back the one before it, and does not know of it or of the one behind it, which comes again", async () => {
    const { world, process } = await behindASlowOne(new Error("the program gave no answer"));
    const last = process.give(personsMessage("m-3", "last", {}, { post: LAST_POST }));
    await world.settle();
    const stopping = process.mail.stop();
    await world.settle();
    expect((await stopping).map(({ delivery, end }) => [delivery.id, end])).toEqual([
      [POST, "not-run"],
      [OTHER_POST, "not-known"],
      [LAST_POST, "not-known"],
    ]);
    expect(process.answerTo(last)).toBe("not-now");
    expect(world.logged.join("\n")).toContain("the program gave no answer");
  });

  test.each(["taken", "seen"] as const)(
    "a move back to the relay asks for it too, and waits for its end only where the program keeps it: %s",
    async (word) => {
      const { world, process, held, asked, written } = await behindASlowOne(word);
      const handed = process.mail.handBack();
      await world.settle();
      const unfinished = await handed;
      expect({ asked, isOpen: unfinished !== undefined }).toEqual({
        asked: [undefined],
        isOpen: word === "seen",
      });
      if (word === "taken") return expect(process.answerTo(held)).toBe("not-now");
      written.resolve(EFFECT);
      await world.settle();
      await unfinished?.ended;
      const { completions } = await world.view();
      expect(completions.map(({ identity }) => identity.person?.id)).toEqual([OTHER_POST]);
    }
  );
});

test("a move back to the relay lets a Stop that is under way end, and the record has its end", async () => {
  const world = new World();
  const process = await world.start();
  world.isBusy = true;
  process.give(personsMessage("m-1", "look"));
  await world.settle();
  const takingBack = Promise.withResolvers<void>();
  world.takingBack = takingBack.promise;
  const stopping = process.mail.stop();
  const handed = process.mail.handBack();
  await world.settle();
  takingBack.resolve();
  await world.settle();
  expect((await stopping).map(({ end }) => end)).toEqual(["not-run"]);
  await handed;
  const { completions } = await world.view();
  expect(completions.map(({ outcome }) => outcome.kind)).toEqual(["withdrawn"]);
});

describe("a card that waits and is saved as a debt", () => {
  const saved = async () => {
    const world = new World();
    world.hasQueue = true;
    world.isBusy = true;
    const process = await world.start();
    const key = process.give(message("m-1", "look"));
    await world.settle();
    expect(process.answerTo(key)).toBeUndefined();
    void world.owes.get("look")?.();
    await world.settle();
    return { world, process, word: process.answerTo(key) };
  };
  const owedBy = async (world: World) =>
    (await world.view()).owed.map(({ debt, messageId }) => [debt.kind, messageId]);

  test("is answered at once, and its record ends with the line", async () => {
    const { world, process, word } = await saved();
    expect({ word, owed: await owedBy(world) }).toEqual({
      word: "handled",
      owed: [["card", "m-1"]],
    });
    expect(await process.handle(message("m-1", "look"))).toBe("handled-before");
    await world.becomeFree();
    expect({ read: world.read, owed: await owedBy(world) }).toEqual({ read: ["look"], owed: [] });
  });

  test("stays with the harness at a move back to the relay, until its line is there", async () => {
    const { world, process } = await saved();
    const handed = process.mail.handBack();
    await world.settle();
    const unfinished = await handed;
    expect(unfinished).toBeDefined();
    await world.becomeFree();
    await unfinished?.ended;
    expect({ read: world.read, owed: await owedBy(world) }).toEqual({ read: ["look"], owed: [] });
  });

  test("a Stop still takes back a person's card", async () => {
    const world = new World();
    world.hasQueue = true;
    world.isBusy = true;
    world.accept = async () => ({ kind: "card" });
    const process = await world.start();
    const key = process.give(personsMessage("m-1", "look"));
    await world.settle();
    void world.owes.get("look")?.();
    await world.settle();
    expect(process.answerTo(key)).toBe("handled");
    const stopping = process.mail.stop();
    await world.settle();
    expect((await stopping).map(({ end }) => end)).toEqual(["not-run"]);
    expect(await owedBy(world)).toEqual([]);
  });
});

describe("a change that waits when the session goes back to the relay", () => {
  const kindsOf = (changes: readonly TopicChange[]) =>
    changes.map(({ topic, kind }) => [topic, kind]);

  test("the listener's answer ends it, also one that the whole list made", async () => {
    const world = new World(follows("alerts", "deploys"));
    const { mail } = await world.start();
    await mail.host.wholeList();
    await handedOn(mail, [
      { topic: "builds", kind: "follow" },
      { topic: "deploys", kind: "unfollow" },
    ]);
    await mail.close();
    const relay = world.relayRecords();
    expect(savedFollows(await relay.view()).state?.topics).toEqual(["alerts", "builds"]);
    await relay.followsAnswered(["alerts", "builds"]);
    const { options } = (await world.start()).mail;
    expect(kindsOf(options.changes)).toEqual([
      ["deploys", "follow"],
      ["deploys", "unfollow"],
    ]);
  });

  test("an answer of the listener writes nothing for a session without waiting changes", async () => {
    const world = new World(follows("alerts"));
    const saved = world.store.raw.length;
    await world.relayRecords().followsAnswered(["alerts"]);
    expect(world.store.raw).toHaveLength(saved);
  });

  test("a list ends what the one before had, and leaves what another process followed on the relay", async () => {
    const world = new World(
      follows("alerts", "builds"),
      native({ list: { topics: ["alerts", "builds"], leavesOut: [], at: SAVED_AT } })
    );
    const { mail } = await world.start();
    await world.relayRecords().saveFollows({ topics: ["alerts", "builds", "deploys"] });
    await mail.host.save(news({ list: list("alerts", "releases") }));
    const { state } = savedFollows(await world.view());
    expect(new Set(state?.topics)).toEqual(new Set(["alerts", "deploys", "releases"]));
  });

  test.each([
    ["follow", "unfollow"],
    ["unfollow", "follow"],
  ] as const)(
    "a waiting %s that the relay overtook without an answer goes out as its opposite, %s",
    async (waiting, wished) => {
      const world = new World(follows("alerts", ...(waiting === "follow" ? [] : ["deploys"])));
      const { mail } = await world.start();
      const [before] = await handedOn(mail, [{ topic: "deploys", kind: waiting }]);
      await mail.close();
      const topics = wished === "follow" ? ["alerts", "deploys"] : ["alerts"];
      await world.relayRecords().saveFollows({ topics });
      for (const start of [1, 2]) {
        const { options } = (await world.start()).mail;
        expect({ start, changes: kindsOf(options.changes) }).toEqual({
          start,
          changes: [["deploys", wished]],
        });
        expect(options.changes[0]?.id).not.toBe(before?.id);
      }
      expect(savedFollows(await world.view()).state?.topics).toEqual(topics);
    }
  );

  test.each([
    ["follow", ["alerts"], ["alerts", "deploys"]],
    ["unfollow", ["alerts", "deploys"], ["alerts"]],
  ] as const)(
    "a waiting %s that the relay overtook stays where another process takes the relay's word back as the start saves",
    async (waiting, overtaken, topics) => {
      const world = new World(follows(...topics.filter((topic) => topic !== "deploys")));
      if (waiting === "unfollow") world.seed(follows("alerts", "deploys"));
      const { mail } = await world.start();
      const asked = await handedOn(mail, [{ topic: "deploys", kind: waiting }]);
      await mail.close();
      const relay = world.relayRecords();
      await relay.saveFollows({ topics: [...overtaken] });
      world.holdWrite = (batch) => {
        if (!batch.some((record) => newsOf(record)?.changes !== undefined)) return undefined;
        world.holdWrite = () => undefined;
        return relay.saveFollows({ topics: [...topics] }).then(() => undefined);
      };
      const { options } = (await world.start()).mail;
      expect({
        asked: options.changes.map(({ id, kind }) => ({ id, kind })),
        saved: savedFollows(await world.view()).state?.topics,
      }).toEqual({ asked: asked.map(({ id, kind }) => ({ id, kind })), saved: [...topics] });
    }
  );
});

const closedAdmission = () => {
  const opening = Promise.withResolvers<void>();
  const admission = {
    closed: true,
    enter: (): Promise<void> | undefined => (admission.closed ? opening.promise : undefined),
    open: (): void => {
      admission.closed = false;
      opening.resolve();
    },
  };
  return admission;
};

describe("while turn admission is closed", () => {
  test("a command waits ten minutes, runs once at the opening, and no silence is told of the wait", async () => {
    const world = new World();
    const turnAdmission = closedAdmission();
    const process = await world.start({ turnAdmission });
    const { host } = process.mail;
    process.onAnswer = () => host.tellSession({ kind: "mail-answers" });
    const key = process.give(personsMessage("m-1", "!deploy"));
    await world.pass(2 * MINUTE);
    host.tellSession({ kind: "mail-silent", since: T0 });
    await world.pass(8 * MINUTE);
    expect(process.answerTo(key)).toBeUndefined();
    expect(process.mail.unsettled()).toBe(0);
    expect(world.posts).toEqual([]);
    turnAdmission.open();
    await world.settle();
    expect(process.answerTo(key)).toBe("handled");
    expect(world.commands).toEqual(["!deploy"]);
    expect(world.posts).toEqual([
      { id: POST, result: { body: "ran !deploy", command_outcome: "ran" } },
    ]);
    expect(world.read).toEqual([]);
  });

  test("a silence that outlasts the held messages is told after the last of them", async () => {
    const world = new World();
    const turnAdmission = closedAdmission();
    const process = await world.start({ turnAdmission });
    process.give(message("m-1", "first"));
    process.give(message("m-2", "second"));
    await world.pass(2 * MINUTE);
    process.mail.host.tellSession({ kind: "mail-silent", since: T0 });
    await world.settle();
    expect(world.read).toEqual([]);
    turnAdmission.open();
    await world.settle();
    expect(world.read).toEqual([
      "first",
      "second",
      `Messages may not have reached this session since ${NOON}. It tries again by itself.`,
    ]);
  });

  test("a silence during the close is not told where the session leaves the native path", async () => {
    const world = new World();
    const process = await world.start({ turnAdmission: closedAdmission() });
    const key = process.give(message("m-1", "held"));
    await world.pass(2 * MINUTE);
    process.mail.host.tellSession({ kind: "mail-silent", since: T0 });
    await process.mail.close();
    await world.settle();
    expect(process.answerTo(key)).toBe("not-now");
    expect(world.read).toEqual([]);
  });

  test("a Stop ends a held message, which then never comes and is not taken at Dispatch", async () => {
    const world = new World();
    const turnAdmission = closedAdmission();
    const process = await world.start({ turnAdmission });
    const taken: string[] = [];
    world.accept = async (delivery) => {
      taken.push(delivery.id);
      return { kind: "taken", delivery };
    };
    const key = process.give(personsMessage("m-1", "!deploy"));
    await world.settle();
    const stopping = process.mail.stop();
    await world.settle();
    expect((await stopping).map(({ end }) => end)).toEqual(["not-run"]);
    turnAdmission.open();
    await world.settle();
    expect(process.answerTo(key)).toMatch(/^handled/);
    expect([taken, world.commands, world.read]).toEqual([[], [], []]);
  });

  test("news of missing messages waits, and a message whose project is gone is put off", async () => {
    const world = new World();
    const turnAdmission = closedAdmission();
    const process = await world.start({ turnAdmission });
    const lost = process.give(gap());
    const gone = process.give(message("m-1", "gone", { mail: { origin_project: "secret" } }));
    await world.settle();
    process.mail.host.tellSession({ kind: "project-gone", project: "secret" });
    await world.settle();
    expect([lost, gone].map((key) => process.answerTo(key))).toEqual([undefined, "not-now"]);
    expect(world.read).toEqual([]);
    turnAdmission.open();
    await world.settle();
    expect(process.answerTo(lost)).toBe("handled");
    expect(world.read).toHaveLength(1);
  });
});

describe("the report of a message that waits for the session's records", () => {
  const counting = () => {
    const waiting = new Set<object>();
    const holds = (message: object) => {
      waiting.add(message);
      return () => void waiting.delete(message);
    };
    return { waiting, reporter: { holds, queued: () => () => undefined } };
  };
  const heldBehind = async (item: SessionItem) => {
    const world = new World();
    const { waiting, reporter } = counting();
    const process = await world.start({ held: { reporter, rowsInRecords: false } });
    const saving = Promise.withResolvers<void>();
    world.holdWrite = () => saving.promise;
    process.give(item);
    await world.settle();
    return { process, saving, waiting, world };
  };

  test("counts a person's message until the record takes it", async () => {
    const { saving, waiting, world } = await heldBehind(personsMessage("m-1", "hello"));
    expect(waiting.size).toBe(1);
    world.holdWrite = () => undefined;
    saving.resolve();
    await world.settle();
    expect(waiting.size).toBe(0);
  });

  test.each([
    ["message", message("m-1", "hello")],
    [
      "side question",
      personsMessage("m-1", "why?", {}, { by: { kind: "session", id: "sender-b" }, mode: "btw" }),
    ],
  ] as const)("counts no %s of another agent", async (_kind, item) => {
    const { waiting } = await heldBehind(item);
    expect(waiting.size).toBe(0);
  });

  test("counts nothing once the session's mail is closed", async () => {
    const { process, waiting } = await heldBehind(personsMessage("m-1", "hello"));
    void process.mail.close();
    expect(waiting.size).toBe(0);
  });
});

test("the envelope alone says who sent a role's copy, whatever its origin subject", async () => {
  const world = new World();
  const process = await world.start();
  const from = (origin_subject: string) => ({ mail: { origin_subject } });
  process.giveRole(
    ROLE,
    roleCopy(message("m-1", "by the service", from("envoy.roles.v1.send.session.caller-b")))
  );
  process.giveRole(
    ROLE,
    roleCopy(message("m-2", "by the listener", from("notifications.role.deployer")))
  );
  process.giveRole(
    ROLE,
    roleCopy(personsMessage("m-3", "by Dispatch", from("envoy.roles.v1.send.dispatch.caller-b")))
  );
  await world.settle();
  expect(world.shown.map(({ identity }) => [identity.source, identity.sender])).toEqual([
    ["agent", "sender-a"],
    ["agent", "sender-a"],
  ]);
  expect(world.read.slice(0, 2)).toEqual(["by the service", "by the listener"]);
  expect(world.read[2]).toEndWith("by Dispatch");
});
