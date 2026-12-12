import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";

import { DISPATCH_EVENT_TYPES, EVENT_PAYLOAD_CONTRACTS, type EventType } from "@legion/contracts";

import {
  CONTRACT_SCHEMAS,
  OPENAPI_DOCUMENTS,
  readOpenApiEntries,
} from "../../web/scripts/openapi-entries";
import * as api from "../api";
import {
  type ClassContext,
  type ClassSource,
  classCall,
  hookOwner,
  inboxAskOpened,
  makeClassEvent,
  prepareTargets,
  TAB_WORK_API_HELPERS,
  TAB_WORK_CLASSES,
  TAB_WORK_READ_HELPERS,
  type TabWorkApi,
} from "../tab-work/classes";

// The inventory of event classes: one for each type of `DISPATCH_EVENT_TYPES`, each from
// its product write or from the test hook. The context every write and payload is built from is
// the real server's: the subjects file and A's comments that `e2e/tools/capture-live.ts` captured
// at the `ci` shape.

const fixtures = new URL("./fixtures/tab-work/", import.meta.url);
const read = (name: string): unknown => JSON.parse(readFileSync(new URL(name, fixtures), "utf8"));
const field = (value: unknown, key: string): unknown =>
  typeof value === "object" && value !== null ? Reflect.get(value, key) : undefined;
const text = (value: unknown, key: string): string => {
  const found = field(value, key);
  if (typeof found !== "string") throw new Error(`the fixture holds no ${key}`);
  return found;
};

const subjects = read("subjects.json");
const comments = field(field(read("answers/comments-twice.equal.json"), "first"), "body");
const roster = field(subjects, "roster_sessions");
const blocks = field(subjects, "block_ids");
const session = (at: number) =>
  Array.isArray(roster) && typeof roster[at] === "string" ? roster[at] : "";

const context: ClassContext = {
  otherLogin: text(subjects, "other_person"),
  otherSession: session(1),
  projectKey: text(subjects, "project"),
  pullRequestUrl: text(subjects, "pull_request_url"),
  readerLogin: text(subjects, "reader"),
  rosterSession: session(0),
  round: 1,
  secondIssue: text(subjects, "second_issue"),
  specArtifactId: text(subjects, "spec_artifact_id"),
  specBlockId: Array.isArray(blocks) && typeof blocks[0] === "string" ? blocks[0] : "",
  specSlug: text(subjects, "spec_slug"),
  subjectAskId: text(subjects, "subject_ask_id"),
  subjectCommentId: text(Array.isArray(comments) ? comments[0] : undefined, "id"),
  subjectIssue: text(subjects, "subject_issue"),
  targets: {
    askToAnswer: "ask-answer",
    askToAnswerEditedAt: null,
    askToEdit: "ask-edit",
    askToFollow: "ask-follow",
    askToHand: "ask-hand",
    askToResolve: "ask-resolve",
    commentToDelete: "comment-delete",
    commentToEdit: "comment-edit",
    commentToResolve: "comment-resolve",
    documentToRename: "doc-rename",
    issueToClaim: "SHAPE-90",
    issueToClose: "SHAPE-91",
    issueToRelease: "SHAPE-92",
    scratchGatedSteps: [],
    scratchProject: "TWSCRATCH",
  },
};

const entries = Object.entries(TAB_WORK_CLASSES) as [EventType, ClassSource<EventType>][];

/** What the stand-in's server holds: the gated steps it creates the scratch project with, the
 *  scratch project's default assignee, and the reader's pins of `otherSession` and of B, where
 *  `null` is no state of the reader's on it at all. */
interface Held {
  readonly agentPinned: boolean | null;
  readonly defaultAssignee: string;
  readonly gatedSteps: readonly string[];
  readonly issuePinned: boolean | null;
}

const HELD: Held = {
  agentPinned: false,
  defaultAssignee: context.readerLogin,
  gatedSteps: [],
  issuePinned: false,
};

/** A session's state in `getAgentStates`'s answer, which names `pinned_at` only for a pin. */
const agentState = (pinned: boolean) => ({
  unread_replies: 0,
  ...(pinned ? { pinned_at: "2026-12-01T00:00:00Z" } : {}),
});

/** An issue's state in `getMyState`'s answer. */
const issueState = (pinned: boolean) => ({ dismissed: [], last_read_seq: 0, pinned, seq: 1 });

/**
 * A stand-in of the class writes' helpers that records each call by name, with its arguments. It
 * answers as a server holding `held` would: each read with it, beside a row of the other value that
 * no write names (P, the roster session, A), `createProject` with the gated steps and
 * `setGatedSteps` with the steps it was sent; and every other call with an id of its name and its
 * place among the calls, which `createIssueArtifact` answers under `artifact`, as the server does.
 */
function recordingApi(held: Held = HELD): {
  api: TabWorkApi;
  calls: { name: string; args: unknown[] }[];
} {
  const calls: { name: string; args: unknown[] }[] = [];
  const answers: Readonly<Record<string, (...args: unknown[]) => unknown>> = {
    createIssueArtifact: () => ({ artifact: { id: `createIssueArtifact-${calls.length}` } }),
    createProject: () => ({ gated_steps: [...held.gatedSteps] }),
    getAgentStates: () => ({
      ...(held.agentPinned === null
        ? {}
        : { [context.otherSession]: agentState(held.agentPinned) }),
      [context.rosterSession]: agentState(held.agentPinned !== true),
    }),
    getMyState: () => ({
      ...(held.issuePinned === null ? {} : { [context.secondIssue]: issueState(held.issuePinned) }),
      [context.subjectIssue]: issueState(held.issuePinned !== true),
    }),
    listProjectDefaultAssignees: () => [
      {
        assignee:
          held.defaultAssignee === context.otherLogin ? context.readerLogin : context.otherLogin,
        project: context.projectKey,
      },
      { assignee: held.defaultAssignee, project: context.targets.scratchProject },
    ],
    setGatedSteps: (project, steps) => ({ project, steps }),
  };
  const stand = Object.fromEntries(
    TAB_WORK_API_HELPERS.map((name) => [
      name,
      async (...args: unknown[]) => {
        calls.push({ args, name });
        return (
          answers[name]?.(...args) ?? {
            edited_at: null,
            id: `${name}-${calls.length}`,
            key: `SHAPE-${calls.length}`,
          }
        );
      },
    ])
  );
  return { api: stand as unknown as TabWorkApi, calls };
}

/** The types of `types` that `classes` holds no entry of, and the keys it holds that are no type. */
function inventoryGaps(classes: object, types: readonly string[]) {
  const keys = Object.keys(classes);
  return {
    extra: keys.filter((key) => !types.includes(key)).sort(),
    missing: types.filter((type) => !keys.includes(type)).sort(),
  };
}

test("the classes are exactly the types of DISPATCH_EVENT_TYPES", () => {
  expect(DISPATCH_EVENT_TYPES.length).toBeGreaterThan(0);
  expect(inventoryGaps(TAB_WORK_CLASSES, DISPATCH_EVENT_TYPES)).toEqual({ extra: [], missing: [] });
  expect(Object.keys(TAB_WORK_CLASSES)).toHaveLength(DISPATCH_EVENT_TYPES.length);
  for (const [type, entry] of entries) expect(entry.event).toBe(type);
});

// The comparison above is what fails when a type joins the list with no class: planted here, a
// type the map does not hold is named, and a key the list does not hold is named too.
test("a type with no class, and a class of no type, are each named", () => {
  const planted = [...DISPATCH_EVENT_TYPES, "made.up"];
  expect(inventoryGaps(TAB_WORK_CLASSES, planted).missing).toEqual(["made.up"]);
  expect(
    inventoryGaps({ ...TAB_WORK_CLASSES, "also.made.up": 1 }, DISPATCH_EVENT_TYPES).extra
  ).toEqual(["also.made.up"]);
});

test("every helper a class write calls is an e2e/api.ts helper", () => {
  for (const name of TAB_WORK_API_HELPERS) {
    expect(typeof Reflect.get(api, name), name).toBe("function");
  }
});

test("each product write calls its named helper once, after reads alone, and says why it makes one event", async () => {
  const writes = entries.filter(([, entry]) => entry.source === "write");
  expect(writes.length).toBeGreaterThan(20);
  for (const [type, entry] of writes) {
    if (entry.source !== "write") continue;
    expect(entry.oneEvent.length, `${type}'s reason`).toBeGreaterThan(0);
    const { api: recording, calls } = recordingApi();
    await makeClassEvent(recording, type, context);
    const names = calls.map((call) => call.name);
    // A write may first read the value it changes; its own helper is its one other call, and last.
    expect(names.at(-1), type).toBe(entry.helper);
    const reads: readonly string[] = TAB_WORK_READ_HELPERS;
    expect(
      names.slice(0, -1).filter((name) => !reads.includes(name)),
      type
    ).toEqual([]);
    expect(classCall(type)).toBe(entry.helper);
  }
});

// A write that changes or ends a row works on a row of its own, so no class moves what a page's
// mark reads: none of them names the Inbox's subject ask, A's comment the issue page draws, or A.
test("no product write changes the subject ask, the subject comment, or A itself", async () => {
  for (const [type, entry] of entries) {
    if (entry.source !== "write" || type === "comment.created" || type === "artifact.version") {
      continue;
    }
    const { api: recording, calls } = recordingApi();
    await makeClassEvent(recording, type, context);
    const [first] = calls.find((call) => call.name === entry.helper)?.args ?? [];
    expect(
      [context.subjectAskId, context.subjectCommentId, context.subjectIssue],
      type
    ).not.toContain(first);
  }
});

/** A class whose write reads the value it changes first: the two values it moves between, the
 *  stand-in's server holding one of them, the read, the actor that read went as (in the shape of a
 *  write's options), and the value the write sent. */
interface ReadFirst {
  readonly held: (value: unknown) => Held;
  readonly read: (typeof TAB_WORK_READ_HELPERS)[number];
  readonly readAs: (args: readonly unknown[]) => unknown;
  readonly sent: (args: readonly unknown[]) => unknown;
  readonly type: EventType;
  readonly values: readonly [unknown, unknown];
}

const READ_FIRST: readonly ReadFirst[] = [
  {
    held: (value) => ({ ...HELD, defaultAssignee: String(value) }),
    read: "listProjectDefaultAssignees",
    readAs: ([options]) => options,
    sent: ([, body]) => field(body, "assignee"),
    type: "settings.project_default_assignee.updated",
    values: [context.otherLogin, context.readerLogin],
  },
  {
    held: (value) => ({ ...HELD, agentPinned: value === true }),
    read: "getAgentStates",
    readAs: ([options]) => options,
    sent: ([, body]) => field(body, "pinned"),
    type: "user_agent_state.updated",
    values: [false, true],
  },
  {
    held: (value) => ({ ...HELD, issuePinned: value === true }),
    read: "getMyState",
    // getMyState takes the login it reads as, where a write takes `{ login }`.
    readAs: ([login]) => ({ login }),
    sent: ([, body]) => field(body, "pinned"),
    type: "user_state.updated",
    values: [false, true],
  },
];

// A write of the value the server already holds makes no event
// (api/project_gated_steps.go#writeProjectGatedSteps) or one that changes nothing, so each of
// these classes sends the other of the value the server holds, whatever the window's number. Each
// runs from both of its values, at an odd and an even window, so a write that picks its value by
// the window's parity fails here.
test("each write of a value the server may hold sends the other one, from either value", async () => {
  for (const round of [1, 2]) {
    for (const steps of [[], ["spec"]]) {
      const what = `project.updated from [${steps}] at window ${round}`;
      const { api: recording, calls } = recordingApi({ ...HELD, gatedSteps: steps });
      // The steps as createProject answered them, then as each setGatedSteps answers them.
      const targets = await prepareTargets(recording, context);
      expect(targets.scratchGatedSteps, what).toEqual(steps);
      const from = calls.length;
      await makeClassEvent(recording, "project.updated", { ...context, round, targets });
      await makeClassEvent(recording, "project.updated", { ...context, round: round + 1, targets });
      expect(calls.slice(from), what).toEqual([
        {
          args: [targets.scratchProject, steps.length === 0 ? ["spec"] : []],
          name: "setGatedSteps",
        },
        { args: [targets.scratchProject, steps], name: "setGatedSteps" },
      ]);
    }
    for (const item of READ_FIRST) {
      for (const value of item.values) {
        const what = `${item.type} from ${String(value)} at window ${round}`;
        const { api: recording, calls } = recordingApi(item.held(value));
        await makeClassEvent(recording, item.type, { ...context, round });
        expect(
          calls.map((call) => call.name),
          what
        ).toEqual([item.read, classCall(item.type)]);
        const [read, written] = calls;
        expect(item.sent(written?.args ?? []), what).toBe(
          value === item.values[0] ? item.values[1] : item.values[0]
        );
        // The read goes as the write's own actor.
        expect(item.readAs(read?.args ?? []), what).toEqual(written?.args[2]);
      }
    }
  }
});

// The server leaves out a session or an issue the reader holds no state on: one the reader has not
// pinned, which the write pins.
test("a pin the reader holds no state of is one the write sets", async () => {
  for (const [type, held] of [
    ["user_agent_state.updated", { ...HELD, agentPinned: null }],
    ["user_state.updated", { ...HELD, issuePinned: null }],
  ] as const) {
    const { api: recording, calls } = recordingApi(held);
    await makeClassEvent(recording, type, context);
    expect(field(calls.at(-1)?.args[1], "pinned"), type).toBe(true);
  }
});

test("the rows the writes work on are written before the windows, each a row of its own", async () => {
  const { api: recording, calls } = recordingApi();
  const targets = await prepareTargets(recording, context);
  const names = calls.map((call) => call.name);
  expect(names.filter((name) => name === "createAsk")).toHaveLength(5);
  expect(names.filter((name) => name === "createComment")).toHaveLength(3);
  expect(names.filter((name) => name === "createIssue")).toHaveLength(3);
  expect(names).toContain("claimIssue");
  expect(names).toContain("createProject");
  const ids = [
    targets.askToAnswer,
    targets.askToEdit,
    targets.askToFollow,
    targets.askToHand,
    targets.askToResolve,
    targets.commentToDelete,
    targets.commentToEdit,
    targets.commentToResolve,
  ];
  expect(new Set(ids).size).toBe(ids.length);
  expect(ids).not.toContain(context.subjectAskId);
  // The claim released in a window is the one the setup made, by the session that releases it.
  const claimed = calls.find((call) => call.name === "claimIssue");
  expect(claimed?.args[0]).toBe(targets.issueToRelease);
});

// The issue page's mark waits for A's newest open root comment, which the setup writes last: the
// comment.deleted and comment.resolved windows must each end another, older one.
test("the newest comment the setup writes, which the issue page's mark waits for, is one no class ends", async () => {
  const { api: recording, calls } = recordingApi();
  const targets = await prepareTargets(recording, context);
  // The stand-in answers each call with an id of its name and its place among the calls.
  const written = calls.flatMap((call, at) =>
    call.name === "createComment" ? [`${call.name}-${at + 1}`] : []
  );
  const newest = written.at(-1);
  expect(newest).toBe(targets.commentToEdit);
  for (const type of ["comment.deleted", "comment.resolved"] as const) {
    const { api: ending, calls: ended } = recordingApi();
    await makeClassEvent(ending, type, { ...context, targets });
    const endedId = String(ended[0]?.args[0]);
    expect(endedId, type).not.toBe(newest);
    expect(written, type).toContain(endedId);
  }
});

test("each hook entry names its owner, a payload its type's contract reads", () => {
  const hooks = entries.filter(([, entry]) => entry.source === "hook");
  for (const [type, entry] of hooks) {
    if (entry.source !== "hook") continue;
    expect(classCall(type)).toBe(`publishTestEvent(${type}, ${entry.owner})`);
    const payload = entry.payload(context);
    // The contract read as a plain value: its generic type, a union over every event type, is too
    // deep for the checker to follow member by member inside this loop.
    const contract: unknown = EVENT_PAYLOAD_CONTRACTS[type];
    const zod = field(contract, "zod");
    if (zod !== undefined) {
      // The contract's own zod schema, read as a parser of any value.
      const schema = zod as {
        safeParse(value: unknown): { success: boolean; error?: { message: string } };
      };
      const parsed = schema.safeParse(payload);
      expect(parsed.success, `${type}: ${parsed.error?.message ?? ""}`).toBe(true);
    } else {
      // A payload whose contract is an OpenAPI component: every property it requires is there.
      const component = field(contract, "openapi");
      if (typeof component !== "string") throw new Error(`${type} names no OpenAPI component`);
      const { components } = readOpenApiEntries(join(CONTRACT_SCHEMAS, OPENAPI_DOCUMENTS[0]));
      const required = field(components.schemas?.[component], "required");
      if (!Array.isArray(required)) throw new Error(`${component} lists no required property`);
      expect(
        required.filter((name) => field(payload, name) === undefined),
        type
      ).toEqual([]);
    }
  }
});

// The server writes an event whose payload names an issue on that issue, a message on an issue's
// thread among them, and a message on no issue with no owner (`api/messages.go#messageEvent`). So
// each hook entry publishes on the issue its payload's `issue_key` names, an entry with no owner
// names no issue, and a message with no owner names the session the server files it under
// (`events.EventOwnerKey`).
test("each hook entry publishes on the issue its payload names, and an ownerless one names none", async () => {
  const hooks = entries.filter(([, entry]) => entry.source === "hook");
  expect(hooks.length).toBeGreaterThan(0);
  for (const [type] of hooks) {
    const { api: recording, calls } = recordingApi();
    await makeClassEvent(recording, type, context);
    expect(
      calls.map((call) => call.name),
      type
    ).toEqual(["publishTestEvent"]);
    const [, owner, payload] = calls[0]?.args ?? [];
    const issueKey = field(payload, "issue_key");
    if (owner === null) {
      expect(issueKey ?? null, type).toBeNull();
      if (type.startsWith("message.")) {
        expect(String(field(payload, "target")), type).toMatch(/^session:[A-Za-z0-9_-]+$/u);
      }
    } else if (typeof issueKey === "string") {
      expect(owner, type).toEqual({ issue: issueKey });
    }
  }
});

test("the Inbox's ask.opened entry is the hook's: an ask on B that waits on bob and no ask row holds", () => {
  const entry = TAB_WORK_CLASSES["ask.opened"];
  expect(entry.source).toBe("hook");
  if (entry.source !== "hook") return;
  expect(hookOwner(entry.owner, context)).toEqual({ issue: context.secondIssue });
  const payload = entry.payload(context);
  expect(payload.asked_of).toBe("bob");
  expect(payload.issue_key).toBe(context.secondIssue);
  expect(payload.state).toBe("open");
  // Every ask id the seeded data holds: the Inbox's rows, and A's asks.
  const inbox = field(field(read("answers/inbox-twice.equal.json"), "first"), "body");
  const issue = field(field(read("answers/issue-twice.equal.json"), "first"), "body");
  const openAsks = field(issue, "open_asks");
  const held = [
    ...(Array.isArray(inbox) ? inbox : []).map(
      (row) => field(field(row, "ask"), "id") ?? field(row, "id")
    ),
    ...(Array.isArray(openAsks) ? openAsks : []).map((ask) => field(ask, "id")),
  ].filter((id) => typeof id === "string");
  expect(held).toContain(context.subjectAskId);
  expect(held).not.toContain(payload.id);
  // Two windows publish two asks: a new id each time.
  expect(entry.payload(context).id).not.toBe(payload.id);
});

// The capture published the Inbox's ask.opened through the hook and read the Inbox around it: the
// event reached the socket, and neither Inbox answer holds a row of it.
test("the captured Inbox answers around the published ask hold no row of it", () => {
  const frames = read("frames.json");
  const published = (Array.isArray(frames) ? frames : [])
    .map((frame) => field(frame, "frame"))
    .filter((frame) => field(frame, "type") === "event")
    .map((frame) => field(frame, "event"))
    .find(
      (event) =>
        field(event, "type") === "ask.opened" && field(field(event, "actor"), "id") === "e2e-seed"
    );
  const id = field(field(published, "payload"), "id");
  expect(typeof id).toBe("string");
  const around = read("answers/inbox-across-the-hook-ask.equal.json");
  for (const side of ["first", "second"]) {
    expect(JSON.stringify(field(field(around, side), "body"))).not.toContain(String(id));
  }
  expect(inboxAskOpened(context, String(id)).id).toBe(String(id));
});
