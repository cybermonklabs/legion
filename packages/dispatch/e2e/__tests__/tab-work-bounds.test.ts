import { describe, expect, jest, spyOn, test } from "bun:test";
import { turn as nextTurn, turnsUntil } from "@legion/test-fixtures/fake-clock";

import { createComment, getInbox, withRequestTimeout } from "../api";
import {
  BROAD_RULES,
  type BusySettle,
  type BusySettleCause,
  broadRuleLines,
  type CrashWhere,
  crashWords,
  cutByCrash,
  eventOwnerOf,
  type GroupUnknown,
  type GroupVerdict,
  type HiddenTab,
  isOwnersRead,
  issueOfOwnerAnswer,
  judgeBytes,
  judgeCrash,
  judgeHidden,
  judgeLists,
  judgeLive,
  judgeLost,
  judgePolls,
  judgeRequests,
  judgeSettle,
  judgeSignIn,
  judgeSkipped,
  judgeSockets,
  judgeStop,
  LIST_FAMILIES,
  type ListRead,
  type LiveTab,
  type LostTab,
  listAnswerOf,
  listFamilyOf,
  listItems,
  type OwnerIssues,
  ownerIssueRead,
  ownerOfRead,
  type RendererCrash,
  type RequestsWindow,
  type RunStop,
  readJudgment,
  SESSION_CONVERSATION_OPERATIONS,
  type SettleAtBound,
  type SettleJudgment,
  type SettleProbe,
  SIGNED_OUT_CLOCK_MS,
  type StepCompletion,
  type StopJudgment,
  TAB_WORK_GROUPS,
  type TabCrash,
  type TaskTimeRead,
  unansweredPages,
  unreadAnswer,
  withCrashes,
  withinBound,
  withinDeadline,
} from "../tab-work/bounds";
import type { TabWorkPage } from "../tab-work/pages";
import { API_OPERATIONS } from "../tab-work/reads";
import { exitOf, reportLines, type TabWorkVerdict } from "../tab-work/report";
import type { EventReading } from "../tab-work/window";

const onA = (type: string): EventReading => ({
  artifactId: null,
  eventId: "31",
  eventType: type,
  issueKey: "SHAPE-1",
  payload: {},
  projectKey: "SHAPE",
});

const ISSUE_A = "GET /api/v1/issues/SHAPE-1";
const COMMENTS_A = "GET /api/v1/issues/SHAPE-1/comments?limit=50";
const INBOX = "GET /api/v1/inbox";
const ASK_1 = "GET /api/v1/asks/ask-1";

/** The session a session-addressed event names, reads of sessions, the roster, and a read of a
 *  priority. */
const SESSION = "sess-1";
const MESSAGES_S = `GET /api/v1/agents/${SESSION}/messages`;
const OTHER_SESSION_MESSAGES = "GET /api/v1/agents/sess-2/messages";
const ROSTER = "GET /api/v1/agents";
const PRIORITY_HISTORY = "GET /api/v1/priorities/prio-1/history";

/** An event the broker writes with no issue, document or project, as a frame carries it: its
 *  `project` empty (`model.Event.Project`, which no owner row fills for it). */
const ownerless = (type: string, payload: Readonly<Record<string, unknown>>): EventReading => ({
  ...onA(type),
  issueKey: null,
  payload,
  projectKey: "",
});

/** A message addressed to session `SESSION`, on no issue. */
const TO_SESSION = ownerless("message.created", { target: `session:${SESSION}` });
/** A message on issue A addressed to session `SESSION`, which the broker gives A as its owner. */
const ON_A_TO_SESSION: EventReading = {
  ...onA("message.created"),
  payload: { target: `session:${SESSION}` },
};
const OF_PRIORITY = ownerless("priority.updated", { change: "changed", id: "prio-1" });
const OF_GROUP = ownerless("access_group.changed", { change: "updated", name: "ops" });
const OF_REFERENCES = ownerless("references.published", {
  artifact_id: "doc-1",
  version: 2,
  version_event_id: null,
});

/** No ask or document resolved to an issue. */
const NONE: OwnerIssues = new Map();
/** The ask `ask-1` and the document `doc-1`, both of issue A. */
const IN_A: OwnerIssues = new Map([
  ["ask:ask-1", "SHAPE-1"],
  ["artifact:doc-1", "SHAPE-1"],
]);

const window = (given: Partial<RequestsWindow>): RequestsWindow => ({
  classType: "comment.created",
  event: onA("comment.created"),
  loadRequests: 12,
  ownerIssues: NONE,
  page: "issue",
  reads: [],
  source: "write",
  windowUnknown: null,
  ...given,
});

test("the groups are the seven of the bounds table", () => {
  expect([...TAB_WORK_GROUPS]).toEqual([
    "requests",
    "hidden",
    "polls",
    "lists",
    "live",
    "sign-in",
    "sockets",
  ]);
});

describe("the owner of a read", () => {
  test("a path parameter after issues, projects or artifacts names the read's owner", () => {
    expect(ownerOfRead(ISSUE_A)).toEqual({ ownerKey: "SHAPE-1", ownerKind: "issue" });
    expect(ownerOfRead(COMMENTS_A)).toEqual({ ownerKey: "SHAPE-1", ownerKind: "issue" });
    expect(ownerOfRead("GET /api/v2/issues/SHAPE-1/asks")).toEqual({
      ownerKey: "SHAPE-1",
      ownerKind: "issue",
    });
    expect(ownerOfRead("GET /api/v1/artifacts/doc-1/text")).toEqual({
      ownerKey: "doc-1",
      ownerKind: "artifact",
    });
    expect(ownerOfRead("GET /api/v1/projects/SHAPE/legion/board")).toEqual({
      ownerKey: "SHAPE",
      ownerKind: "project",
    });
  });

  test("a list narrowed by its query is its owner's; a whole list is no owner's", () => {
    expect(ownerOfRead("GET /api/v1/issues?project=SHAPE&status=open")).toEqual({
      ownerKey: "SHAPE",
      ownerKind: "project",
    });
    expect(ownerOfRead(INBOX)).toEqual({ ownerKind: "list" });
    expect(ownerOfRead("GET /api/v1/agents")).toEqual({ ownerKind: "list" });
    expect(ownerOfRead("GET /api/v1/issues?status=open")).toEqual({ ownerKind: "list" });
    expect(ownerOfRead("GET /auth/whoami")).toEqual({ ownerKind: "list" });
  });

  test("a path parameter after asks names an ask; a query of one id names the document or issue its kind names", () => {
    expect(ownerOfRead(ASK_1)).toEqual({ ownerKey: "ask-1", ownerKind: "ask" });
    expect(ownerOfRead("GET /api/v1/asks/ask-1/followers")).toEqual({
      ownerKey: "ask-1",
      ownerKind: "ask",
    });
    expect(ownerOfRead("GET /api/v1/references/questions?id=doc-1&kind=artifact")).toEqual({
      ownerKey: "doc-1",
      ownerKind: "artifact",
    });
    expect(ownerOfRead("GET /api/v2/me/marks?id=SHAPE-1&kind=issue")).toEqual({
      ownerKey: "SHAPE-1",
      ownerKind: "issue",
    });
    // Several ids, or a kind that names no owner, read a list wider than one owner.
    expect(ownerOfRead("GET /api/v2/me/marks?id=SHAPE-1&id=SHAPE-2&kind=issue")).toEqual({
      ownerKind: "list",
    });
    expect(ownerOfRead("GET /api/v1/references/questions?id=ask-1&kind=comment")).toEqual({
      ownerKind: "list",
    });
  });

  test("the issue that holds an ask or a document is the one the server's answer to its read names", () => {
    expect(ownerIssueRead(ownerOfRead("GET /api/v1/asks/ask-1/followers"))).toEqual({
      id: "ask:ask-1",
      kind: "ask",
      path: "/api/v1/asks/ask-1",
    });
    expect(
      ownerIssueRead(ownerOfRead("GET /api/v1/references/questions?id=doc-1&kind=artifact"))
    ).toEqual({ id: "artifact:doc-1", kind: "artifact", path: "/api/v1/artifacts/doc-1" });
    expect(ownerIssueRead(ownerOfRead(ISSUE_A))).toBeUndefined();
    expect(ownerIssueRead(ownerOfRead(INBOX))).toBeUndefined();
    expect(
      issueOfOwnerAnswer("ask", { body: { ask: { issue_key: "SHAPE-1" } }, status: 200 })
    ).toBe("SHAPE-1");
    expect(issueOfOwnerAnswer("artifact", { body: { issue_key: "SHAPE-1" }, status: 200 })).toBe(
      "SHAPE-1"
    );
    // A project document, and an id the server does not answer, have no issue.
    expect(issueOfOwnerAnswer("artifact", { body: { issue_key: null }, status: 200 })).toBeNull();
    expect(issueOfOwnerAnswer("ask", { body: { code: "NOT_FOUND" }, status: 404 })).toBeNull();
  });

  test("a read is the event's own when it names the event's issue or document, or its project for a project's event", () => {
    expect(isOwnersRead(ISSUE_A, onA("comment.created"), NONE)).toBe(true);
    expect(isOwnersRead("GET /api/v1/issues/SHAPE-2", onA("comment.created"), NONE)).toBe(false);
    // An issues list of A's project is a list wider than A.
    expect(isOwnersRead("GET /api/v1/issues?project=SHAPE", onA("comment.created"), NONE)).toBe(
      false
    );
    expect(isOwnersRead(INBOX, onA("ask.opened"), NONE)).toBe(false);
    const ofDocument = { ...onA("artifact.version"), artifactId: "doc-1" };
    expect(isOwnersRead("GET /api/v1/artifacts/doc-1/text", ofDocument, NONE)).toBe(true);
    expect(isOwnersRead("GET /api/v1/artifacts/doc-2/text", ofDocument, NONE)).toBe(false);
    const ofProject = { ...onA("project.updated"), issueKey: null };
    expect(isOwnersRead("GET /api/v1/issues?project=SHAPE", ofProject, NONE)).toBe(true);
    expect(isOwnersRead(ISSUE_A, ofProject, NONE)).toBe(false);
  });

  test("an ask or a document the server places in the event's issue is the event's own; an unresolved one is another owner's", () => {
    const reads = [
      ASK_1,
      "GET /api/v1/artifacts/doc-1",
      "GET /api/v1/artifacts/doc-1/text",
      "GET /api/v1/references/questions?id=doc-1&kind=artifact",
    ];
    // An event of A that names no document.
    const ofA = onA("ask.handed_back");
    const ofB = { ...onA("ask.handed_back"), issueKey: "SHAPE-2" };
    expect(reads.filter((key) => isOwnersRead(key, ofA, IN_A))).toEqual(reads);
    expect(reads.filter((key) => isOwnersRead(key, ofB, IN_A))).toEqual([]);
    expect(reads.filter((key) => isOwnersRead(key, ofA, NONE))).toEqual([]);
    expect(isOwnersRead("GET /api/v1/asks/ask-2", ofA, IN_A)).toBe(false);
  });

  test("a path parameter after agents names a session, after priorities a priority; the roster, the agents' states and the priorities are whole lists", () => {
    expect(ownerOfRead(MESSAGES_S)).toEqual({ ownerKey: SESSION, ownerKind: "session" });
    expect(ownerOfRead(`GET /api/v1/agents/${SESSION}/answers`)).toEqual({
      ownerKey: SESSION,
      ownerKind: "session",
    });
    expect(ownerOfRead(PRIORITY_HISTORY)).toEqual({ ownerKey: "prio-1", ownerKind: "priority" });
    expect(ownerOfRead(ROSTER)).toEqual({ ownerKind: "list" });
    expect(ownerOfRead("GET /api/v1/me/agents/state")).toEqual({ ownerKind: "list" });
    expect(ownerOfRead("GET /api/v1/priorities")).toEqual({ ownerKind: "list" });
  });

  test("an event's owner is the one the broker gives it: its issue, else its document, else its project, else its priority, its access group or the session it addresses", () => {
    expect(eventOwnerOf(onA("comment.created"))).toEqual({
      ownerKey: "SHAPE-1",
      ownerKind: "issue",
    });
    expect(
      eventOwnerOf({ ...onA("artifact.version"), artifactId: "doc-1", issueKey: null })
    ).toEqual({ ownerKey: "doc-1", ownerKind: "artifact" });
    expect(eventOwnerOf({ ...onA("project.updated"), issueKey: null })).toEqual({
      ownerKey: "SHAPE",
      ownerKind: "project",
    });
    expect(eventOwnerOf(OF_PRIORITY)).toEqual({ ownerKey: "prio-1", ownerKind: "priority" });
    expect(eventOwnerOf(OF_GROUP)).toEqual({ ownerKey: "ops", ownerKind: "access_group" });
    expect(
      eventOwnerOf(ownerless("user_agent_state.updated", { login: "alice", session_id: SESSION }))
    ).toEqual({ ownerKey: SESSION, ownerKind: "session" });
    expect(eventOwnerOf(TO_SESSION)).toEqual({ ownerKey: SESSION, ownerKind: "session" });
    // A message to a role, and a target that is no session route, have no owner: the broker
    // refuses them.
    expect(eventOwnerOf(ownerless("message.created", { target: "role:architect" }))).toBeNull();
    expect(eventOwnerOf(ownerless("message.created", { target: "session:a b" }))).toBeNull();
  });

  test("a references publication and a document event have distinct owners even with the same artifact id", () => {
    const ofDocument = {
      ...ownerless("artifact.version", { artifact_id: "doc-1" }),
      artifactId: "doc-1",
    };
    expect(eventOwnerOf(OF_REFERENCES)).toEqual({
      ownerKey: "doc-1",
      ownerKind: "references",
    });
    expect(eventOwnerOf(ofDocument)).toEqual({ ownerKey: "doc-1", ownerKind: "artifact" });
    const reads = [
      "GET /api/v1/artifacts/doc-1",
      "GET /api/v1/artifacts/doc-1/text",
      "GET /api/v1/artifacts/doc-1/references",
      "GET /api/v2/artifacts/doc-1/references",
      "GET /api/v1/references/questions?id=doc-1&kind=artifact",
    ];
    for (const key of reads) {
      expect(ownerOfRead(key)).toEqual({ ownerKey: "doc-1", ownerKind: "artifact" });
      expect(isOwnersRead(key, ofDocument, IN_A), key).toBe(true);
      expect(isOwnersRead(key, OF_REFERENCES, IN_A), key).toBe(false);
    }
    for (const key of [
      "GET /api/v1/references?from=SHAPE-1/spec&since=31",
      "GET /api/v2/references?from=SHAPE-1/spec&after=31",
      ISSUE_A,
      INBOX,
    ]) {
      expect(isOwnersRead(key, OF_REFERENCES, IN_A), key).toBe(false);
    }
  });

  test("a references publication with no nonempty string artifact id has no broker owner", () => {
    for (const payload of [{}, { artifact_id: "" }, { artifact_id: null }, { artifact_id: 7 }]) {
      expect(eventOwnerOf(ownerless("references.published", payload))).toBeNull();
    }
  });

  test("a read of the session or the priority an ownerless event names is the event's own; another session's read and a whole list are not", () => {
    expect(isOwnersRead(MESSAGES_S, TO_SESSION, NONE)).toBe(true);
    expect(isOwnersRead(OTHER_SESSION_MESSAGES, TO_SESSION, NONE)).toBe(false);
    expect(isOwnersRead(ROSTER, TO_SESSION, NONE)).toBe(false);
    expect(isOwnersRead("GET /api/v1/me/agents/state", TO_SESSION, NONE)).toBe(false);
    expect(isOwnersRead(PRIORITY_HISTORY, OF_PRIORITY, NONE)).toBe(true);
    expect(isOwnersRead("GET /api/v1/priorities/prio-2/history", OF_PRIORITY, NONE)).toBe(false);
    expect(isOwnersRead("GET /api/v1/priorities", OF_PRIORITY, NONE)).toBe(false);
    expect(isOwnersRead(PRIORITY_HISTORY, TO_SESSION, NONE)).toBe(false);
    // No route reads one access group, so no read is its event's own.
    expect(
      [MESSAGES_S, ROSTER, PRIORITY_HISTORY].filter((key) => isOwnersRead(key, OF_GROUP, NONE))
    ).toEqual([]);
  });

  // The server's conversation read of a session lists a message whose target or thread_target
  // names that session, whatever the message's issue (`agentConversationRootsCTE`).
  test("a conversation read of the session a message on an issue addresses is the event's own", () => {
    for (const key of [
      MESSAGES_S,
      `${MESSAGES_S}?session=${SESSION}`,
      `GET /api/v2/agents/${SESSION}/messages`,
      `GET /api/v2/agents/${SESSION}/messages?limit=25&offset=25&unread=true`,
    ]) {
      expect(isOwnersRead(key, ON_A_TO_SESSION, NONE), key).toBe(true);
    }
    expect(isOwnersRead(ISSUE_A, ON_A_TO_SESSION, NONE)).toBe(true);
  });

  test("a message on an issue owns no unrelated session read, another session's conversation or the roster", () => {
    for (const key of [
      `GET /api/v1/agents/${SESSION}/answers`,
      `GET /api/v1/agents/${SESSION}/stream/history`,
      `GET /api/v2/agents/${SESSION}/answers`,
      `GET /api/v2/agents/${SESSION}/stream/history`,
    ]) {
      expect(ownerOfRead(key), key).toEqual({ ownerKey: SESSION, ownerKind: "session" });
      expect(isOwnersRead(key, ON_A_TO_SESSION, NONE), key).toBe(false);
      expect(isOwnersRead(key, TO_SESSION, NONE), key).toBe(true);
    }
    expect(isOwnersRead(OTHER_SESSION_MESSAGES, ON_A_TO_SESSION, NONE)).toBe(false);
    expect(isOwnersRead(ROSTER, ON_A_TO_SESSION, NONE)).toBe(false);
  });

  test("a message whose thread_target names a second session owns both sessions' reads", () => {
    const inThreadOfS2 = {
      ...ON_A_TO_SESSION,
      payload: { target: `session:${SESSION}`, thread_target: "session:sess-2" },
    };
    expect(isOwnersRead(MESSAGES_S, inThreadOfS2, NONE)).toBe(true);
    expect(isOwnersRead(OTHER_SESSION_MESSAGES, inThreadOfS2, NONE)).toBe(true);
  });

  test("a non-message event on an issue owns no session's read its payload names", () => {
    const deliveryOnA = {
      ...onA("comment.delivery"),
      payload: { session_id: SESSION, target: `session:${SESSION}` },
    };
    expect(isOwnersRead(MESSAGES_S, deliveryOnA, NONE)).toBe(false);
  });
});

describe("requests", () => {
  test("pass: one request to a changed read, none to an unchanged one, one to a new read", () => {
    const verdict = judgeRequests([
      window({
        reads: [
          { answer: "changed", key: COMMENTS_A, requests: 1 },
          { answer: "unchanged", key: INBOX, requests: 0 },
          { answer: "new", key: "GET /api/v1/issues/SHAPE-2", requests: 1 },
        ],
      }),
    ]);
    expect(verdict.breaches).toEqual([]);
    expect(verdict.unknowns).toEqual([]);
  });

  test("breach: a request to a read the event did not change, and two to a changed one, each named", () => {
    const verdict = judgeRequests([
      window({
        reads: [
          { answer: "unchanged", key: INBOX, requests: 1 },
          { answer: "changed", key: COMMENTS_A, requests: 2 },
        ],
      }),
    ]);
    expect(verdict.breaches).toEqual([
      {
        classType: "comment.created",
        count: 1,
        group: "requests",
        hookWindow: false,
        page: "issue",
        read: INBOX,
        why: "a request to a read that the event did not change",
      },
      {
        classType: "comment.created",
        count: 2,
        group: "requests",
        hookWindow: false,
        page: "issue",
        read: COMMENTS_A,
        why: "more than one request to a read that the event changed",
      },
    ]);
  });

  test("UNKNOWN: the page made no request at its load, and a class whose window is UNKNOWN", () => {
    const verdict = judgeRequests([
      window({ loadRequests: 0 }),
      window({
        classType: "issue.created",
        windowUnknown: "the write made no event of issue.created",
      }),
    ]);
    expect(verdict.unknowns.map((item) => [item.page, item.classType, item.why])).toEqual([
      ["issue", null, "the page made no request at its load"],
      ["issue", "issue.created", "the write made no event of issue.created"],
    ]);
  });

  test("hook window: one request to a shown read of the event's own issue, its answer unchanged, is counted and no breach", () => {
    const hook = window({
      reads: [{ answer: "unchanged", key: COMMENTS_A, requests: 1 }],
      source: "hook",
    });
    expect(judgeRequests([hook]).breaches).toEqual([]);
  });

  test("hook window: two requests to that same shown read breach the cap of one", () => {
    const hook = window({
      reads: [{ answer: "unchanged", key: COMMENTS_A, requests: 2 }],
      source: "hook",
    });
    expect(judgeRequests([hook]).breaches).toEqual([
      {
        classType: "comment.created",
        count: 2,
        group: "requests",
        hookWindow: true,
        page: "issue",
        read: COMMENTS_A,
        why: "more than one request to a read of the published event's owner",
      },
    ]);
  });

  test("hook window: a read of an ask the server places in the event's issue is the event's own, one request at most", () => {
    const hook = (requests: number, ownerIssues: OwnerIssues) =>
      window({
        classType: "ask.handed_back",
        event: onA("ask.handed_back"),
        ownerIssues,
        reads: [{ answer: "unchanged", key: ASK_1, requests }],
        source: "hook",
      });
    expect(judgeRequests([hook(1, IN_A)]).breaches).toEqual([]);
    expect(judgeRequests([hook(2, IN_A)]).breaches).toEqual([
      {
        classType: "ask.handed_back",
        count: 2,
        group: "requests",
        hookWindow: true,
        page: "issue",
        read: ASK_1,
        why: "more than one request to a read of the published event's owner",
      },
    ]);
    // An ask the server placed in no issue is another owner's read.
    expect(judgeRequests([hook(1, NONE)]).breaches.map((item) => item.why)).toEqual([
      "a request to a read that a published event did not change",
    ]);
  });

  test("hook window: one request to a read of another owner, or to the whole Inbox, breaches", () => {
    const hook = window({
      classType: "ask.opened",
      event: { ...onA("ask.opened"), issueKey: "SHAPE-2" },
      page: "inbox",
      reads: [
        { answer: "unchanged", key: ISSUE_A, requests: 1 },
        { answer: "unchanged", key: INBOX, requests: 1 },
      ],
      source: "hook",
    });
    expect(
      judgeRequests([hook]).breaches.map((item) => [item.read, item.why, item.hookWindow])
    ).toEqual([
      [ISSUE_A, "a request to a read that a published event did not change", true],
      [INBOX, "a request to a read that a published event did not change", true],
    ]);
  });

  test("hook window: one request to a read of the session a session-addressed event names, its answer unchanged, is counted with no verdict and no breach", () => {
    const read = { answer: "unchanged", key: MESSAGES_S, requests: 1 } as const;
    const hook = window({
      classType: "message.created",
      event: TO_SESSION,
      page: "agents",
      reads: [read],
      source: "hook",
    });
    expect(readJudgment(hook, read)).toBe("owner");
    expect(judgeRequests([hook]).breaches).toEqual([]);
  });

  test("hook window: two requests to that session's read breach the bound of one", () => {
    const hook = window({
      classType: "message.created",
      event: TO_SESSION,
      page: "agents",
      reads: [{ answer: "unchanged", key: MESSAGES_S, requests: 2 }],
      source: "hook",
    });
    expect(judgeRequests([hook]).breaches).toEqual([
      {
        classType: "message.created",
        count: 2,
        group: "requests",
        hookWindow: true,
        page: "agents",
        read: MESSAGES_S,
        why: "more than one request to a read of the published event's owner",
      },
    ]);
  });

  test("hook window: a message on an issue owns the read of the session it addresses, one request at most", () => {
    const hook = (requests: number) =>
      window({
        classType: "message.created",
        event: ON_A_TO_SESSION,
        page: "agents",
        reads: [{ answer: "unchanged", key: MESSAGES_S, requests }],
        source: "hook",
      });
    const one = hook(1);
    expect(one.reads.map((read) => readJudgment(one, read))).toEqual(["owner"]);
    expect(judgeRequests([one]).breaches).toEqual([]);
    expect(judgeRequests([hook(2)]).breaches).toEqual([
      {
        classType: "message.created",
        count: 2,
        group: "requests",
        hookWindow: true,
        page: "agents",
        read: MESSAGES_S,
        why: "more than one request to a read of the published event's owner",
      },
    ]);
  });

  test("hook window: one request to the roster, or to another session's read, breaches in a session-addressed event's window", () => {
    const hook = window({
      classType: "message.created",
      event: TO_SESSION,
      page: "agents",
      reads: [
        { answer: "unchanged", key: ROSTER, requests: 1 },
        { answer: "unchanged", key: OTHER_SESSION_MESSAGES, requests: 1 },
      ],
      source: "hook",
    });
    expect(
      judgeRequests([hook]).breaches.map((item) => [item.read, item.why, item.hookWindow])
    ).toEqual([
      [ROSTER, "a request to a read that a published event did not change", true],
      [OTHER_SESSION_MESSAGES, "a request to a read that a published event did not change", true],
    ]);
  });

  test("hook window: a references publication gives unchanged document, graph and list reads no owner exception", () => {
    const keys = [
      "GET /api/v1/artifacts/doc-1/text",
      "GET /api/v1/artifacts/doc-1/references",
      "GET /api/v2/artifacts/doc-1/references",
      "GET /api/v1/references/questions?id=doc-1&kind=artifact",
      "GET /api/v1/references?from=SHAPE-1/spec&since=31",
      "GET /api/v2/references?from=SHAPE-1/spec&after=31",
      ISSUE_A,
      INBOX,
    ];
    const hook = window({
      classType: "references.published",
      event: OF_REFERENCES,
      ownerIssues: IN_A,
      reads: keys.map((key) => ({ answer: "unchanged", key, requests: 1 })),
      source: "hook",
    });
    expect(hook.reads.map((read) => readJudgment(hook, read))).toEqual(keys.map(() => "unchanged"));
    expect(
      judgeRequests([hook]).breaches.map((item) => [
        item.classType,
        item.read,
        item.count,
        item.why,
        item.hookWindow,
      ])
    ).toEqual(
      keys.map((key) => [
        "references.published",
        key,
        1,
        "a request to a read that a published event did not change",
        true,
      ])
    );
    expect(
      judgeRequests([{ ...hook, reads: hook.reads.map((read) => ({ ...read, requests: 0 })) }])
        .breaches
    ).toEqual([]);
  });

  test("hook window: a references publication preserves the one-request bound for changed and new reads", () => {
    for (const answer of ["changed", "new"] as const) {
      const read = { answer, key: "GET /api/v1/artifacts/doc-1/references", requests: 1 };
      const hook = window({
        classType: "references.published",
        event: OF_REFERENCES,
        reads: [read],
        source: "hook",
      });
      expect(judgeRequests([hook]).breaches).toEqual([]);
      const twice = { ...hook, reads: [{ ...read, requests: 2 }] };
      expect(judgeRequests([twice]).breaches).toEqual([
        {
          classType: "references.published",
          count: 2,
          group: "requests",
          hookWindow: true,
          page: "issue",
          read: "GET /api/v1/artifacts/doc-1/references",
          why:
            answer === "changed"
              ? "more than one request to a read that the event changed"
              : "more than one request to a new read",
        },
      ]);
    }
  });

  test("control: in a product-write window, one request to the same read with the same unchanged answer breaches", () => {
    const write = window({
      reads: [{ answer: "unchanged", key: COMMENTS_A, requests: 1 }],
      source: "write",
    });
    expect(judgeRequests([write]).breaches.map((item) => [item.read, item.hookWindow])).toEqual([
      [COMMENTS_A, false],
    ]);
  });

  test("a broad rule lets one request to a read its event did not change, and prints with its reason", () => {
    const access = { ...onA("project.access_changed"), issueKey: null };
    const allowed = window({
      classType: "project.access_changed",
      event: access,
      reads: [{ answer: "unchanged", key: ISSUE_A, requests: 1 }],
    });
    expect(judgeRequests([allowed]).breaches).toEqual([]);
    // A change of access names an ask read as it names a document read.
    expect(BROAD_RULES.some((rule) => rule.names(access, ASK_1))).toBe(true);
    const twice = window({
      ...allowed,
      reads: [{ answer: "unchanged", key: ISSUE_A, requests: 2 }],
    });
    expect(judgeRequests([twice]).breaches.map((item) => item.why)).toEqual([
      "more than one request to a read a broad rule names",
    ]);
    const unnamed = window({
      classType: "artifact.version",
      event: onA("artifact.version"),
      reads: [
        { answer: "unchanged", key: "GET /api/v1/issues/SHAPE-1/artifacts/spec/text", requests: 1 },
      ],
    });
    expect(judgeRequests([unnamed]).breaches).toEqual([]);
    const named = { ...onA("artifact.version"), payload: { artifact_id: "doc-1" } };
    expect(BROAD_RULES.some((rule) => rule.names(named, "GET /api/v1/artifacts/doc-2/text"))).toBe(
      false
    );
    expect(broadRuleLines()).toEqual([
      expect.stringMatching(
        /^broad rule project\.access_changed: a change of access can change any read of the project$/u
      ),
      expect.stringMatching(/^broad rule artifact\.version with no artifact_id: /u),
      expect.stringMatching(
        /^broad rule a window the test hook makes is judged by the owner its event names: a hook event changes no row/u
      ),
    ]);
  });

  test("the hook-window rule's printed line names each owner the broker gives an event, and the roster as a whole list", () => {
    const line = broadRuleLines().at(-1) ?? "";
    for (const owner of [
      "issue",
      "document",
      "project",
      "priority",
      "access group",
      "references publication",
      "session",
    ]) {
      expect(line).toContain(owner);
    }
    expect(line).toContain("the roster");
  });

  test("a change of access names a session's read and a priority's read, as it named them as whole lists", () => {
    const access = { ...onA("project.access_changed"), issueKey: null };
    expect(BROAD_RULES.some((rule) => rule.names(access, MESSAGES_S))).toBe(true);
    expect(BROAD_RULES.some((rule) => rule.names(access, PRIORITY_HISTORY))).toBe(true);
  });
});

describe("hidden", () => {
  const tab = (given: Partial<HiddenTab>): HiddenTab => ({
    agentStreamsAtFiveMinutes: 0,
    changedWhileHidden: [COMMENTS_A],
    page: "issue",
    readsAfterShow: [{ bytes: 812, key: COMMENTS_A, requests: 1 }],
    requestsWhileHidden: [],
    subscribedAtLoad: true,
    viewsAtFiveMinutes: 0,
    ...given,
  });

  test("pass: no request hidden, nothing held at 5 minutes, each changed read once on show", () => {
    expect(judgeHidden([tab({})])).toEqual({
      breaches: [],
      group: "hidden",
      listedApart: [],
      unknowns: [],
    });
  });

  test("breach: a request while hidden, a view held, a changed read not read, a read twice", () => {
    const verdict = judgeHidden([
      tab({
        readsAfterShow: [{ bytes: 2_048, key: INBOX, requests: 2 }],
        requestsWhileHidden: ["GET /api/v1/agents", "GET /api/v1/agents"],
        viewsAtFiveMinutes: 1,
      }),
    ]);
    expect(verdict.breaches.map((item) => [item.why, item.read, item.count])).toEqual([
      ["a request while hidden", "GET /api/v1/agents", 2],
      ["live views held at 5 minutes hidden", null, 1],
      ["no read, once shown, of a read that changed while hidden", COMMENTS_A, 0],
      ["more than one request to a read once shown", INBOX, 2],
    ]);
  });

  test("UNKNOWN: no read the ten writes changed, or no subscribe frame at the load", () => {
    const verdict = judgeHidden([tab({ changedWhileHidden: [], subscribedAtLoad: false })]);
    expect(verdict.unknowns.map((item) => item.why)).toEqual([
      "the tab had no read that the 10 writes changed",
      "the tab sent no subscribe frame at its load",
    ]);
  });
});

describe("polls", () => {
  const GITHUB = "GET /api/github/rest/repos/acme/widgets/pulls/1";

  test("pass: no Dispatch request over the quiet step; the GitHub reads listed apart", () => {
    const verdict = judgePolls([
      { page: "issue", reads: [{ key: GITHUB, kind: "github", requests: 10 }] },
    ]);
    expect(verdict.breaches).toEqual([]);
    expect(verdict.unknowns).toEqual([]);
    expect(verdict.listedApart).toEqual([`issue GitHub ${GITHUB}: 10`]);
  });

  test("breach: a read on a timer of 61 s, and the roster's poll, each by route", () => {
    const verdict = judgePolls([
      {
        page: "issue",
        reads: [
          { key: GITHUB, kind: "github", requests: 10 },
          { key: ISSUE_A, kind: "dispatch", requests: 4 },
        ],
      },
      { page: "agents", reads: [{ key: "GET /api/v1/agents", kind: "dispatch", requests: 20 }] },
    ]);
    expect(verdict.breaches.map((item) => [item.page, item.read, item.count])).toEqual([
      ["issue", ISSUE_A, 4],
      ["agents", "GET /api/v1/agents", 20],
    ]);
  });

  test("UNKNOWN: the issue page made no GitHub read, so its clock did not run", () => {
    const verdict = judgePolls([{ page: "issue", reads: [] }]);
    expect(verdict.unknowns.map((item) => item.why)).toEqual([
      "the issue page made no GitHub read in the 5 minutes: its clock did not run",
    ]);
  });

  test("no UNKNOWN of the issue page's GitHub reads where the run measured no issue page", () => {
    const verdict = judgePolls([{ page: "inbox", reads: [] }]);
    expect(verdict.unknowns).toEqual([]);
    expect(verdict.breaches).toEqual([]);
  });
});

describe("lists", () => {
  const ROSTER_READS = [
    ROSTER,
    "GET /api/v1/agents/states?id=sess-1&role=reviewer",
    "GET /api/v2/agents/states?id=sess-1&role=reviewer",
  ];

  test("each list family's and each conversation read's operation id is in the committed OpenAPI entries", () => {
    const ids = new Set(API_OPERATIONS.map((operation) => operation.operationId));
    const named = [
      ...LIST_FAMILIES.flatMap((family) => family.operationIds),
      ...SESSION_CONVERSATION_OPERATIONS,
    ];
    expect(named.length).toBeGreaterThan(0);
    expect(named.filter((id) => !ids.has(id))).toEqual([]);
    expect(listFamilyOf("GET /api/v1/agents")).toBe("the roster");
    expect(listFamilyOf("GET /api/v2/asks?state=open")).toBe("the Inbox");
    expect(listFamilyOf(ISSUE_A)).toBeUndefined();
  });

  test("pass: a limit of at most 200, and at most 200 items answered", () => {
    const verdict = judgeLists([
      { itemsAnswered: 50, key: "GET /api/v1/issues/SHAPE-1/comments?limit=50", page: "issue" },
    ]);
    expect(verdict.breaches).toEqual([]);
    expect(verdict.unknowns).toEqual([]);
  });

  test.each(ROSTER_READS)(
    "breach: no limit, and an answer of more than 200 items: %s",
    (key) => {
      const verdict = judgeLists([{ itemsAnswered: 1616, key, page: "agents" }]);
      expect(verdict.breaches.map((item) => [item.why, item.count])).toEqual([
        ["a read of the roster with no limit", 1],
        ["the roster answered more than 200 items", 1616],
      ]);
      expect(verdict.unknowns).toEqual([]);
      const within = judgeLists([
        {
          ...listAnswerOf('{"items":[],"total":0,"limit":100,"offset":0}'),
          key,
          page: "agents",
        },
      ]);
      expect(within.breaches.map((item) => [item.why, item.count])).toEqual([
        ["a read of the roster with no limit", 1],
      ]);
      expect(within.unknowns).toEqual([]);
    }
  );

  test("UNKNOWN: no page read any of the lists", () => {
    expect(
      judgeLists([{ itemsAnswered: 1, key: ISSUE_A, page: "issue" }]).unknowns.map(
        (item) => item.why
      )
    ).toEqual(["no page read any of the bounded lists"]);
    expect(listItems([1, 2, 3])).toBe(3);
    expect(listItems({ items: [1, 2], total: 2 })).toBe(2);
    expect(listItems({ login: "alice" })).toBeNull();
  });

  /** A read of the roster under the bound's limit. */
  const ROSTER_200 = "GET /api/v1/agents?limit=200";

  test.each(ROSTER_READS)(
    "breach: 201 items answered under a limit of 200, and a limit of 201; 200 items pass: %s",
    (key) => {
      const separator = key.includes("?") ? "&" : "?";
      const limit200 = `${key}${separator}limit=200`;
      const limit201 = `${key}${separator}limit=201`;
      const items = Array.from({ length: 201 }, (_, index) => ({
        capabilities: [],
        dir: "/workspace",
        host: "test-host",
        last_seen: null,
        machine_id: "test-machine",
        roles: [],
        session_id: `sess-${index}`,
        state: "live",
        title: `Session ${index}`,
      }));
      const verdict = judgeLists([
        {
          ...listAnswerOf(JSON.stringify({ items, limit: 100, offset: 0, total: 999 })),
          key: limit200,
          page: "agents",
        },
        {
          ...listAnswerOf(
            JSON.stringify({ items: items.slice(0, 10), limit: 100, offset: 0, total: 999 })
          ),
          key: limit201,
          page: "agents",
        },
      ]);
      expect(verdict.breaches.map((item) => [item.read, item.why, item.count])).toEqual([
        [limit200, "the roster answered more than 200 items", 201],
        [limit201, "a read of the roster with limit 201", 1],
      ]);
      expect(verdict.unknowns).toEqual([]);
      expect(
        judgeLists([
          {
            ...listAnswerOf(
              JSON.stringify({ items: items.slice(0, 200), limit: 100, offset: 0, total: 999 })
            ),
            key: limit200,
            page: "agents",
          },
        ])
      ).toEqual({
        breaches: [],
        group: "lists",
        listedApart: [],
        unknowns: [],
      });
    }
  );

  test.each(ROSTER_READS)(
    "UNKNOWN: an answer whose items went uncounted names its page and read, with no cause: %s",
    (key) => {
      const bounded = `${key}${key.includes("?") ? "&" : "?"}limit=200`;
      const verdict = judgeLists([{ ...unreadAnswer(undefined), key: bounded, page: "agents" }]);
      expect(verdict.breaches).toEqual([]);
      expect(verdict.unknowns).toStrictEqual([
        {
          classType: null,
          group: "lists",
          page: "agents",
          why: `the roster: 1 of 1 answers to ${bounded} went uncounted`,
        },
      ]);
    }
  );

  test("a counted answer to the same read hides no uncounted one, in either order, and 201 items still breach beside it", () => {
    const uncounted: ListRead = { itemsAnswered: null, key: ROSTER_200, page: "agents" };
    const counted: ListRead = { itemsAnswered: 50, key: ROSTER_200, page: "agents" };
    const why = `the roster: 1 of 2 answers to ${ROSTER_200} went uncounted`;
    for (const reads of [
      [uncounted, counted],
      [counted, uncounted],
    ]) {
      const verdict = judgeLists(reads);
      expect(verdict.breaches).toEqual([]);
      expect(verdict.unknowns.map((item) => [item.page, item.why])).toEqual([["agents", why]]);
    }
    const over: ListRead = { itemsAnswered: 201, key: ROSTER_200, page: "agents" };
    const beside = judgeLists([uncounted, over]);
    expect(beside.breaches.map((item) => [item.why, item.count])).toEqual([
      ["the roster answered more than 200 items", 201],
    ]);
    expect(beside.unknowns.map((item) => item.why)).toEqual([why]);
    // The same read of another page, its every answer counted, is judged on its own.
    const ofIssue: ListRead = { itemsAnswered: 50, key: ROSTER_200, page: "issue" };
    const otherPage = judgeLists([uncounted, ofIssue]);
    expect(otherPage.unknowns.map((item) => [item.page, item.why])).toEqual([
      ["agents", `the roster: 1 of 1 answers to ${ROSTER_200} went uncounted`],
    ]);
  });

  test("an uncounted answer's cause is its page's crash only where that crash cut off every uncounted answer of the read", () => {
    const BOARD_ISSUES = "GET /api/v1/issues?limit=200&project=P";
    const family = "the project's issues, which the board reads";
    const cutOff: ListRead = {
      crashedAt: "comment.created",
      itemsAnswered: null,
      key: BOARD_ISSUES,
      page: "board",
    };
    const counted: ListRead = { itemsAnswered: 40, key: BOARD_ISSUES, page: "board" };
    // Every uncounted answer cut off by the crash, beside a counted one: the crash is the cause.
    expect(judgeLists([cutOff, counted, cutOff]).unknowns).toStrictEqual([
      {
        classType: null,
        crashOf: { page: "board", where: "comment.created" },
        group: "lists",
        page: "board",
        why: `${family}: 2 of 3 answers to ${BOARD_ISSUES} went uncounted: the renderer crashed at comment.created before they were read`,
      },
    ]);
    // An answer lost while the page was still read, before its crash, beside one the crash cut
    // off: the crash is no cause of the first, so the UNKNOWN has none.
    const lostBefore: ListRead = { itemsAnswered: null, key: BOARD_ISSUES, page: "board" };
    expect(judgeLists([lostBefore, cutOff]).unknowns).toStrictEqual([
      {
        classType: null,
        group: "lists",
        page: "board",
        why: `${family}: 2 of 2 answers to ${BOARD_ISSUES} went uncounted`,
      },
    ]);
  });

  test("an answer that went unread takes its page's first loss at that moment as its cause where that loss is a crash; one that was read takes none", () => {
    const crash: LostTab = {
      cause: "crash",
      page: "board",
      where: "comment.created",
      words: null,
    };
    expect(unreadAnswer(crash)).toStrictEqual({
      crashedAt: "comment.created",
      itemsAnswered: null,
    });
    // A page still read, one that went silent, and one whose renderer stopped answering.
    const losses: readonly (LostTab | undefined)[] = [
      undefined,
      { cause: "silent", missed: "marker", page: "board", where: "comment.created" },
      { cause: "hung", page: "board", where: "comment.created" },
    ];
    for (const loss of losses) expect(unreadAnswer(loss)).toStrictEqual({ itemsAnswered: null });
    // An answer that was read is counted, or holds no count, whatever crash came after it.
    expect(listAnswerOf("[1,2,3]")).toStrictEqual({ itemsAnswered: 3 });
    expect(listAnswerOf('{"items":[1,2],"total":2}')).toStrictEqual({ itemsAnswered: 2 });
    expect(listAnswerOf("<html>Bad gateway</html>")).toStrictEqual({ itemsAnswered: null });
    expect(listAnswerOf('{"error":"internal"}')).toStrictEqual({ itemsAnswered: null });
  });

  /** The busy settle that stopped a run at ask.answered, its issue tab stalled, with its
   *  readings. */
  const BUSY: BusySettle = {
    boundMs: 600_000,
    pages: ["issue"],
    probes: [],
    stalled: [{ clockMs: 1_765_000_000_000, page: "issue", readWallMs: 720_300, taskMs: 300_006 }],
    targetMs: 1_765_000_001_101,
    waitedMs: 600_012,
    what: "context.clock.runFor for ask.answered's settle",
    where: "ask.answered",
  };
  /** That settle's identity alone, as each UNKNOWN it causes names it. */
  const BUSY_CAUSE: BusySettleCause = { pages: ["issue"], what: BUSY.what, where: BUSY.where };

  test("an answer the run's busy settle cut off unread takes that settle, without its readings, as its cause on a page still read; a lost page's answer keeps its loss's cause", () => {
    expect(unreadAnswer(undefined, BUSY)).toStrictEqual({
      busyOf: BUSY_CAUSE,
      itemsAnswered: null,
    });
    const crash: LostTab = { cause: "crash", page: "board", where: "comment.created", words: null };
    expect(unreadAnswer(crash, BUSY)).toStrictEqual({
      crashedAt: "comment.created",
      itemsAnswered: null,
    });
    const silentOrHung: readonly LostTab[] = [
      { cause: "silent", missed: "marker", page: "board", where: "comment.created" },
      { cause: "hung", page: "board", where: "comment.created" },
    ];
    for (const loss of silentOrHung) {
      expect(unreadAnswer(loss, BUSY)).toStrictEqual({ itemsAnswered: null });
    }
  });

  test("an uncounted answer's cause is the busy settle that stopped the run only where that stop cut off every uncounted answer of the read", () => {
    const BOARD_ISSUES = "GET /api/v1/issues?limit=200&project=P";
    const family = "the project's issues, which the board reads";
    const cutOff: ListRead = { ...unreadAnswer(undefined, BUSY), key: BOARD_ISSUES, page: "board" };
    const counted: ListRead = { itemsAnswered: 40, key: BOARD_ISSUES, page: "board" };
    // Every uncounted answer cut off by the stop, beside a counted one, on a page the settle did
    // not stall: the settle is the cause.
    expect(judgeLists([cutOff, counted, cutOff]).unknowns).toStrictEqual([
      {
        busyOf: BUSY_CAUSE,
        classType: null,
        group: "lists",
        page: "board",
        why: `${family}: 2 of 3 answers to ${BOARD_ISSUES} went uncounted: a busy settle stopped the run at ask.answered during ${BUSY.what} before they were read`,
      },
    ]);
    // An answer whose read failed while the page was still read, before the stop, beside one the
    // stop cut off: the settle is no cause of the first, so the UNKNOWN has none.
    const failedBefore: ListRead = { ...unreadAnswer(undefined), key: BOARD_ISSUES, page: "board" };
    expect(judgeLists([failedBefore, cutOff]).unknowns).toStrictEqual([
      {
        classType: null,
        group: "lists",
        page: "board",
        why: `${family}: 2 of 2 answers to ${BOARD_ISSUES} went uncounted`,
      },
    ]);
    // Answers cut off by two different settles name neither.
    const otherSettle: ListRead = {
      busyOf: { ...BUSY_CAUSE, where: "comment.created" },
      itemsAnswered: null,
      key: BOARD_ISSUES,
      page: "board",
    };
    expect(judgeLists([cutOff, otherSettle]).unknowns.map((item) => item.busyOf)).toEqual([
      undefined,
    ]);
  });
});

describe("live", () => {
  const tab = (given: Partial<LiveTab>): LiveTab => ({
    classFrames: [{ changedShownReads: 1, classType: "comment.created", eventFrames: 1 }],
    liveSocketsOpened: 1,
    mostOpenAtOnce: 1,
    openAtEnd: 1,
    page: "issue",
    subscribedEventsView: false,
    ...given,
  });

  test("pass: one socket, no whole events view, frames only of events that changed a shown read", () => {
    expect(judgeLive([tab({})]).breaches).toEqual([]);
  });

  test("breach: two sockets at once, the whole events view, and a frame of an event that changed nothing shown", () => {
    const verdict = judgeLive([
      tab({
        classFrames: [{ changedShownReads: 0, classType: "priority.updated", eventFrames: 1 }],
        mostOpenAtOnce: 2,
        subscribedEventsView: true,
      }),
    ]);
    expect(verdict.breaches.map((item) => item.why)).toEqual([
      "/ws/live sockets: 2 open at once, 1 at the end",
      "a subscription to the whole events view",
      "frames of an event that changed none of the tab's shown reads",
    ]);
  });

  test("UNKNOWN: a tab that opened no /ws/live socket", () => {
    expect(judgeLive([tab({ liveSocketsOpened: 0 })]).unknowns.map((item) => item.why)).toEqual([
      "the tab opened no /ws/live socket",
    ]);
  });
});

describe("sign-in", () => {
  const changes = (counts: readonly (readonly number[])[]) =>
    ["alice signs out", "alice signs in", "bob signs in in her place"].map((change, at) => ({
      change,
      whoamiByTab: counts[at] ?? [],
    }));
  /** A run of the signed-out clock that ran its whole 5 minutes. */
  const whole = { signedOutClockMs: SIGNED_OUT_CLOCK_MS, signedOutStop: null };

  test("pass: at most one /auth/whoami of each tab for each change, and none of the settled signed-out tabs", () => {
    expect(
      judgeSignIn({
        acceptedConfirms: [],
        changes: changes([
          [1, 1],
          [1, 1],
          [1, 0],
        ]),
        settledSignedOutWhoami: [0, 0],
        ...whole,
      }).breaches
    ).toEqual([]);
  });

  test("breach: two of one tab for a change, and one of a settled signed-out tab", () => {
    const verdict = judgeSignIn({
      acceptedConfirms: [],
      changes: changes([
        [2, 1],
        [1, 1],
        [1, 1],
      ]),
      settledSignedOutWhoami: [0, 3],
      ...whole,
    });
    expect(verdict.breaches.map((item) => [item.why, item.count])).toEqual([
      ["tab 1 when alice signs out: /auth/whoami requests", 2],
      ["settled signed-out tab 2 while a third opened: /auth/whoami requests", 3],
    ]);
  });

  test("UNKNOWN: neither tab sent a /auth/whoami for a change", () => {
    const verdict = judgeSignIn({
      acceptedConfirms: [],
      changes: changes([
        [0, 0],
        [1, 1],
        [1, 1],
      ]),
      settledSignedOutWhoami: [0, 0],
      ...whole,
    });
    expect(verdict.unknowns.map((item) => item.why)).toEqual([
      "neither tab sent a /auth/whoami when alice signs out",
    ]);
  });

  // The page asks before it signs out where another tab does not answer in 300 ms, and the step,
  // whose act is a reader who signs out, accepts: the question is the run's to show, beside the
  // counts, and is no breach and no UNKNOWN.
  test("listed apart: each confirm the step accepted, with its tab, change and message; none, no entry", () => {
    const counts = changes([
      [1, 1],
      [1, 1],
      [1, 1],
    ]);
    const message = "Sign out and discard any unsent changes in your other Dispatch tabs?";
    const verdict = judgeSignIn({
      acceptedConfirms: [{ change: "alice signs out", message, tab: 1 }],
      changes: counts,
      settledSignedOutWhoami: [0, 0],
      ...whole,
    });
    expect(verdict.listedApart).toEqual([
      `tab 1 when alice signs out: the page asked to sign out with another tab unanswered (window.confirm), and the step accepted: ${message}`,
    ]);
    expect(verdict.breaches).toEqual([]);
    expect(verdict.unknowns).toEqual([]);
    expect(
      judgeSignIn({
        acceptedConfirms: [],
        changes: counts,
        settledSignedOutWhoami: [0, 0],
        ...whole,
      }).listedApart
    ).toEqual([]);
  });

  // The run of the signed-out clock stops early at the cap or at its real-time bound, so that a
  // tab that asks without a pause cannot keep the measure from writing its verdict.

  test("a whole run: each settled tab's count is a breach of that count, naming no stop", () => {
    const verdict = judgeSignIn({
      acceptedConfirms: [],
      changes: changes([
        [1, 1],
        [1, 1],
        [1, 1],
      ]),
      settledSignedOutWhoami: [23, 24],
      ...whole,
    });
    expect(verdict.breaches.map((item) => [item.why, item.count])).toEqual([
      ["settled signed-out tab 1 while a third opened: /auth/whoami requests", 23],
      ["settled signed-out tab 2 while a third opened: /auth/whoami requests", 24],
    ]);
    expect(verdict.unknowns).toEqual([]);
  });

  test("a run stopped at the cap: each count is a breach of at least that count, naming where the clock stopped and why", () => {
    const verdict = judgeSignIn({
      acceptedConfirms: [],
      changes: changes([
        [1, 1],
        [1, 1],
        [1, 1],
      ]),
      settledSignedOutWhoami: [1001, 1004],
      signedOutClockMs: 35_000,
      signedOutStop: "cap",
    });
    expect(verdict.breaches.map((item) => [item.why, item.count])).toEqual([
      [
        "settled signed-out tab 1 while a third opened: /auth/whoami requests, at least 1001 (the clock stopped at 35 s of 300 s: the cap)",
        1001,
      ],
      [
        "settled signed-out tab 2 while a third opened: /auth/whoami requests, at least 1004 (the clock stopped at 35 s of 300 s: the cap)",
        1004,
      ],
    ]);
    expect(verdict.unknowns).toEqual([]);
  });

  test("a run stopped by real time: a tab that sent none is UNKNOWN, and one that sent some is a breach of at least its count", () => {
    const verdict = judgeSignIn({
      acceptedConfirms: [],
      changes: changes([
        [1, 1],
        [1, 1],
        [1, 1],
      ]),
      settledSignedOutWhoami: [0, 640],
      signedOutClockMs: 120_000,
      signedOutStop: "real time",
    });
    expect(verdict.unknowns.map((item) => [item.group, item.why])).toEqual([
      [
        "sign-in",
        "settled signed-out tab 1 while a third opened: no /auth/whoami request in the 120 s of 300 s the clock ran before the real-time bound stopped it, so its 5 minutes were not observed",
      ],
    ]);
    expect(verdict.breaches.map((item) => [item.why, item.count])).toEqual([
      [
        "settled signed-out tab 2 while a third opened: /auth/whoami requests, at least 640 (the clock stopped at 120 s of 300 s: the real-time bound)",
        640,
      ],
    ]);
  });
});

describe("sockets", () => {
  test("pass: no /ws/doc socket; breach: one; never UNKNOWN", () => {
    expect(judgeSockets([{ docSockets: 0, page: "spec" }])).toEqual({
      breaches: [],
      group: "sockets",
      listedApart: [],
      unknowns: [],
    });
    const verdict = judgeSockets([{ docSockets: 1, page: "spec" }]);
    expect(verdict.breaches.map((item) => [item.page, item.count])).toEqual([["spec", 1]]);
    // UNKNOWN never: a page that opened no socket at all is a pass.
    expect(judgeSockets([]).unknowns).toEqual([]);
  });
});

describe("a renderer crash", () => {
  const OOM = "V8 javascript OOM (MarkCompactCollector: young object promotion failed).";
  /** The steps and class windows of a run, in the order the measure enters them. */
  const STEPS: readonly CrashWhere[] = [
    "the load",
    "the quiet step",
    "the calibration",
    "architecture.sync_failed",
    "comment.created",
    "issue.created",
    "the hidden step",
  ];
  const atSync: TabCrash = { page: "board", where: "architecture.sync_failed", words: OOM };
  const syncCause: RendererCrash = { page: "board", where: "architecture.sync_failed" };

  test("a crash is a breach that names the page, the class it crashed in and Chromium's words", () => {
    expect(judgeCrash(atSync, STEPS).breach).toEqual({
      classType: "architecture.sync_failed",
      count: 1,
      crash: syncCause,
      group: "requests",
      hookWindow: false,
      page: "board",
      read: null,
      why: `the renderer crashed at architecture.sync_failed: ${OOM}`,
    });
    // A crash in a step names the step and no class.
    const inQuiet = judgeCrash({ page: "spec", where: "the quiet step", words: null }, STEPS);
    expect(inQuiet.breach).toMatchObject({
      classType: null,
      crash: { page: "spec", where: "the quiet step" },
      page: "spec",
    });
  });

  test("an unrecognized Chromium reason keeps the crash and step and reports the matcher's limitation", () => {
    const reason = "Renderer terminated after synthetic state corruption.";
    const words = crashWords(
      `[1209/024500.000001:ERROR:content/renderer/synthetic_reason.cc:7] ${reason}\n`
    );
    expect(words).toBeNull();
    const crashed = judgeCrash({ page: "spec", where: "the quiet step", words }, STEPS);
    expect(crashed.breach).toMatchObject({
      classType: null,
      count: 1,
      crash: { page: "spec", where: "the quiet step" },
      group: "requests",
      page: "spec",
    });
    const run: TabWorkVerdict = {
      breaches: [crashed.breach],
      broadRules: [],
      checked: TAB_WORK_GROUPS,
      leftOut: [],
      lines: [],
      shape: "ci",
      summary: [],
      unknowns: crashed.unknowns,
      verdictVersion: 1,
    };
    const report = reportLines(run);
    const crashLine = report.find((line) => line.startsWith("breach requests:"));
    expect(crashLine).toContain("spec: the renderer crashed at the quiet step");
    expect(crashLine).toMatch(/no known crash.reason line matched/u);
    expect(crashLine).toContain("captured Chromium log");
    expect(report.join("\n")).not.toContain("Chromium wrote no reason");
    expect(exitOf(run)).toBe(1);
  });

  test("each class window and group the crashed tab could not then measure is UNKNOWN, the crash its one cause", () => {
    const why = "the renderer crashed at architecture.sync_failed";
    const { unknowns } = judgeCrash(atSync, STEPS);
    expect(unknowns.map((item) => [item.group, item.page, item.classType, item.why])).toEqual([
      ["requests", "board", "architecture.sync_failed", why],
      ["requests", "board", "comment.created", why],
      ["requests", "board", "issue.created", why],
      ["hidden", "board", null, why],
      ["lists", "board", null, why],
      ["live", "board", null, why],
      ["sockets", "board", null, why],
    ]);
    expect(unknowns.map((item) => item.crashOf)).toEqual(unknowns.map(() => syncCause));
    // A crash at the load leaves every class window and every step after it UNKNOWN, the quiet
    // step's polls among them.
    const atLoad = judgeCrash({ page: "board", where: "the load", words: OOM }, STEPS);
    expect(atLoad.unknowns.map((item) => [item.group, item.classType])).toEqual([
      ["requests", "architecture.sync_failed"],
      ["requests", "comment.created"],
      ["requests", "issue.created"],
      ["hidden", null],
      ["polls", null],
      ["lists", null],
      ["live", null],
      ["sockets", null],
    ]);
  });

  test("a crash cuts short the step or class window it came in and each one after it", () => {
    expect(STEPS.filter((where) => cutByCrash(syncCause, STEPS, where))).toEqual([
      "architecture.sync_failed",
      "comment.created",
      "issue.created",
      "the hidden step",
    ]);
    expect(STEPS.filter((where) => cutByCrash(undefined, STEPS, where))).toEqual([]);
  });

  test("the other tabs are still measured: their breaches and UNKNOWNs are those of a run with no crash", () => {
    const pages: readonly TabWorkPage[] = ["issue", "board"];
    const classes = ["architecture.sync_failed", "comment.created", "issue.created"] as const;
    const windows = pages.flatMap((page) =>
      classes.map((classType) =>
        window({
          classType,
          event: onA(classType),
          page,
          reads: [{ answer: "unchanged", key: INBOX, requests: 1 }],
        })
      )
    );
    const hidden = pages.map(
      (page): HiddenTab => ({
        agentStreamsAtFiveMinutes: 0,
        changedWhileHidden: [COMMENTS_A],
        page,
        readsAfterShow: [{ bytes: 812, key: COMMENTS_A, requests: 1 }],
        requestsWhileHidden: [INBOX],
        subscribedAtLoad: true,
        viewsAtFiveMinutes: 0,
      })
    );
    // The issue tab opened no /ws/live socket, with no crash: a plain UNKNOWN.
    const live = pages.map(
      (page): LiveTab => ({
        classFrames: [],
        liveSocketsOpened: page === "issue" ? 0 : 1,
        mostOpenAtOnce: page === "issue" ? 0 : 1,
        openAtEnd: page === "issue" ? 0 : 1,
        page,
        subscribedEventsView: false,
      })
    );
    /** The run's verdicts where `crashed` is the one crash, or no tab crashed. */
    const judge = (crashed: TabCrash | undefined): GroupVerdict[] => {
      const of = (page: TabWorkPage) => (page === crashed?.page ? crashed : undefined);
      const verdicts = [
        judgeRequests(windows.filter((item) => !cutByCrash(of(item.page), STEPS, item.classType))),
        judgeHidden(hidden.filter((tab) => !cutByCrash(of(tab.page), STEPS, "the hidden step"))),
        // A crashed tab's sockets are judged up to its crash, unless it crashed at its load.
        judgeLive(
          live
            .filter((tab) => !cutByCrash(of(tab.page), STEPS, "the load"))
            .map((tab) => (of(tab.page) === undefined ? tab : { ...tab, openAtEnd: null }))
        ),
      ];
      return crashed === undefined ? verdicts : withCrashes(verdicts, [judgeCrash(crashed, STEPS)]);
    };
    const itemsOf = (verdicts: readonly GroupVerdict[], page: TabWorkPage) => ({
      breaches: verdicts.flatMap((item) => item.breaches).filter((item) => item.page === page),
      unknowns: verdicts.flatMap((item) => item.unknowns).filter((item) => item.page === page),
    });
    const inComment: TabCrash = { page: "board", where: "comment.created", words: OOM };
    const crashedRun = judge(inComment);
    expect(itemsOf(crashedRun, "issue")).toEqual(itemsOf(judge(undefined), "issue"));
    // The issue page's own plain UNKNOWN stands beside the crash, with no cause.
    expect(itemsOf(crashedRun, "issue").unknowns.map((item) => [item.why, item.crashOf])).toEqual([
      ["the tab opened no /ws/live socket", undefined],
    ]);
    // The crashed tab keeps the breach of the window it finished before its crash and names the
    // crash; nothing of it after the crash is judged, and each part of it is UNKNOWN instead.
    const board = itemsOf(crashedRun, "board");
    expect(board.breaches.map((item) => [item.group, item.classType, item.why])).toEqual([
      ["requests", "architecture.sync_failed", "a request to a read that the event did not change"],
      ["requests", "comment.created", `the renderer crashed at comment.created: ${OOM}`],
    ]);
    expect(board.unknowns.map((item) => [item.group, item.classType, item.crashOf])).toEqual([
      ["requests", "comment.created", { page: "board", where: "comment.created" }],
      ["requests", "issue.created", { page: "board", where: "comment.created" }],
      ["hidden", null, { page: "board", where: "comment.created" }],
      ["lists", null, { page: "board", where: "comment.created" }],
      ["live", null, { page: "board", where: "comment.created" }],
      ["sockets", null, { page: "board", where: "comment.created" }],
    ]);
  });

  test("a crash's breach and UNKNOWNs join their groups' verdicts, and make one for a group the run did not judge", () => {
    const verdicts = withCrashes([judgeLive([])], [judgeCrash(atSync, STEPS)]);
    expect(
      verdicts.map((item) => [item.group, item.breaches.length, item.unknowns.length])
    ).toEqual([
      ["requests", 1, 3],
      ["hidden", 0, 1],
      ["lists", 0, 1],
      ["live", 0, 1],
      ["sockets", 0, 1],
    ]);
  });

  test("a tab that goes silent with no crash is a plain UNKNOWN, with no cause", () => {
    const silent = [
      ...judgeRequests([window({ loadRequests: 0 })]).unknowns,
      ...judgeLive([
        {
          classFrames: [],
          liveSocketsOpened: 0,
          mostOpenAtOnce: 0,
          openAtEnd: 0,
          page: "issue",
          subscribedEventsView: false,
        },
      ]).unknowns,
    ];
    expect(silent).toEqual([
      {
        classType: null,
        group: "requests",
        page: "issue",
        why: "the page made no request at its load",
      },
      { classType: null, group: "live", page: "issue", why: "the tab opened no /ws/live socket" },
    ]);
    expect(silent.filter((item) => "crashOf" in item)).toEqual([]);
  });

  const silentInComment: LostTab = {
    cause: "silent",
    missed: "marker",
    page: "inbox",
    where: "comment.created",
  };

  test("a tab that went silent breaks no bound, and each class window and group it could not then measure is UNKNOWN, with no cause", () => {
    const why =
      "the tab went silent at comment.created: it received no frame of the marker in 600 s";
    const judged = judgeLost(silentInComment, STEPS);
    expect(judged.breach).toBeNull();
    expect(judged.why).toBe(why);
    expect(judged.unknowns).toEqual([
      { classType: "comment.created", group: "requests", page: "inbox", why },
      { classType: "issue.created", group: "requests", page: "inbox", why },
      { classType: null, group: "hidden", page: "inbox", why },
      { classType: null, group: "lists", page: "inbox", why },
      { classType: null, group: "live", page: "inbox", why },
      { classType: null, group: "sockets", page: "inbox", why },
    ]);
    expect(judged.unknowns.filter((item) => "crashOf" in item)).toEqual([]);
    // A tab that heard no heartbeat in the quiet step is silent from there: its polls too.
    const inQuiet = judgeLost(
      { cause: "silent", missed: "heartbeat", page: "inbox", where: "the quiet step" },
      STEPS
    );
    expect(inQuiet.breach).toBeNull();
    expect(inQuiet.unknowns.map((item) => [item.group, item.classType])).toEqual([
      ["requests", "architecture.sync_failed"],
      ["requests", "comment.created"],
      ["requests", "issue.created"],
      ["hidden", null],
      ["polls", null],
      ["lists", null],
      ["live", null],
      ["sockets", null],
    ]);
    expect(new Set(inQuiet.unknowns.map((item) => item.why))).toEqual(
      new Set([
        "the tab went silent at the quiet step: it received no heartbeat on its /ws/live socket in 90 s",
      ])
    );
    // A loss the run never entered is the measure's own mistake.
    expect(() => judgeLost({ ...silentInComment, where: "ask.opened" }, STEPS)).toThrow(
      "the tab inbox went silent at ask.opened, which the run never entered"
    );
  });

  test("a lost tab's crash is judged as judgeCrash judges it", () => {
    expect(judgeLost({ ...atSync, cause: "crash" }, STEPS)).toEqual(judgeCrash(atSync, STEPS));
    expect(judgeCrash(atSync, STEPS).why).toBe(judgeCrash(atSync, STEPS).breach.why);
  });

  test("beside a tab that went silent, every other tab's breaches and UNKNOWNs are those of a run with no silence", () => {
    const pages: readonly TabWorkPage[] = ["issue", "inbox"];
    const classes = ["architecture.sync_failed", "comment.created", "issue.created"] as const;
    const windows = pages.flatMap((page) =>
      classes.map((classType) =>
        window({
          classType,
          event: onA(classType),
          page,
          reads: [{ answer: "unchanged", key: INBOX, requests: 1 }],
        })
      )
    );
    // The issue tab opened no /ws/live socket, with no loss: a plain UNKNOWN. The Inbox tab held
    // two at once before it went silent.
    const live = pages.map(
      (page): LiveTab => ({
        classFrames: [],
        liveSocketsOpened: page === "issue" ? 0 : 2,
        mostOpenAtOnce: page === "issue" ? 0 : 2,
        openAtEnd: page === "issue" ? 0 : 1,
        page,
        subscribedEventsView: false,
      })
    );
    /** The run's verdicts where `silent` is the one lost tab, or the measure lost none. */
    const judge = (silent: LostTab | undefined): GroupVerdict[] => {
      const of = (page: TabWorkPage) => (page === silent?.page ? silent : undefined);
      const verdicts = [
        judgeRequests(windows.filter((item) => !cutByCrash(of(item.page), STEPS, item.classType))),
        // A silent tab's sockets are judged up to its silence, and its end was not observed.
        judgeLive(
          live.map(
            (tab): LiveTab =>
              of(tab.page) === undefined ? tab : { ...tab, lostBy: "silent", openAtEnd: null }
          )
        ),
      ];
      return silent === undefined ? verdicts : withCrashes(verdicts, [judgeLost(silent, STEPS)]);
    };
    const itemsOf = (verdicts: readonly GroupVerdict[], page: TabWorkPage) => ({
      breaches: verdicts.flatMap((item) => item.breaches).filter((item) => item.page === page),
      unknowns: verdicts.flatMap((item) => item.unknowns).filter((item) => item.page === page),
    });
    const silentRun = judge(silentInComment);
    expect(itemsOf(silentRun, "issue")).toEqual(itemsOf(judge(undefined), "issue"));
    // The silent tab keeps the breaches of what it did before its silence, and no breach names
    // the silence; each part of it after is UNKNOWN, with no cause.
    const inbox = itemsOf(silentRun, "inbox");
    expect(inbox.breaches.map((item) => [item.group, item.classType, item.why])).toEqual([
      ["requests", "architecture.sync_failed", "a request to a read that the event did not change"],
      ["live", null, "/ws/live sockets: 2 open at once; the tab went silent before the end"],
    ]);
    expect(inbox.breaches.filter((item) => item.crash !== undefined)).toEqual([]);
    expect(inbox.unknowns.map((item) => [item.group, item.classType, item.crashOf])).toEqual([
      ["requests", "comment.created", undefined],
      ["requests", "issue.created", undefined],
      ["hidden", null, undefined],
      ["lists", null, undefined],
      ["live", null, undefined],
      ["sockets", null, undefined],
    ]);
  });

  test("a silence's UNKNOWNs join their groups' verdicts, and it adds no breach", () => {
    const verdicts = withCrashes([judgeLive([])], [judgeLost(silentInComment, STEPS)]);
    expect(
      verdicts.map((item) => [item.group, item.breaches.length, item.unknowns.length])
    ).toEqual([
      ["requests", 0, 2],
      ["hidden", 0, 1],
      ["lists", 0, 1],
      ["live", 0, 1],
      ["sockets", 0, 1],
    ]);
  });

  const hungInComment: LostTab = { cause: "hung", page: "inbox", where: "comment.created" };

  test("a tab whose renderer stopped answering breaks no bound, and each class window and group it could not then measure is UNKNOWN, with no cause", () => {
    const why = "the renderer stopped answering at comment.created";
    const judged = judgeLost(hungInComment, STEPS);
    expect(judged.breach).toBeNull();
    expect(judged.why).toBe(why);
    expect(judged.unknowns).toEqual([
      { classType: "comment.created", group: "requests", page: "inbox", why },
      { classType: "issue.created", group: "requests", page: "inbox", why },
      { classType: null, group: "hidden", page: "inbox", why },
      { classType: null, group: "lists", page: "inbox", why },
      { classType: null, group: "live", page: "inbox", why },
      { classType: null, group: "sockets", page: "inbox", why },
    ]);
    expect(judged.unknowns.filter((item) => "crashOf" in item)).toEqual([]);
    // Its UNKNOWNs join their groups' verdicts, and it adds no breach.
    expect(
      withCrashes([judgeLive([])], [judged]).map((item) => [
        item.group,
        item.breaches.length,
        item.unknowns.length,
      ])
    ).toEqual([
      ["requests", 0, 2],
      ["hidden", 0, 1],
      ["lists", 0, 1],
      ["live", 0, 1],
      ["sockets", 0, 1],
    ]);
    // A tab that stopped answering in the quiet step is lost from there: its polls too.
    const inQuiet = judgeLost({ cause: "hung", page: "inbox", where: "the quiet step" }, STEPS);
    expect(inQuiet.breach).toBeNull();
    expect(inQuiet.unknowns.map((item) => [item.group, item.classType])).toEqual([
      ["requests", "architecture.sync_failed"],
      ["requests", "comment.created"],
      ["requests", "issue.created"],
      ["hidden", null],
      ["polls", null],
      ["lists", null],
      ["live", null],
      ["sockets", null],
    ]);
    expect(new Set(inQuiet.unknowns.map((item) => item.why))).toEqual(
      new Set(["the renderer stopped answering at the quiet step"])
    );
    // A loss the run never entered is the measure's own mistake.
    expect(() => judgeLost({ ...hungInComment, where: "ask.opened" }, STEPS)).toThrow(
      "the tab inbox stopped answering at ask.opened, which the run never entered"
    );
  });

  test("beside a tab whose renderer stopped answering, every other tab's breaches and UNKNOWNs are those of a run with no loss", () => {
    const pages: readonly TabWorkPage[] = ["issue", "inbox"];
    const classes = ["architecture.sync_failed", "comment.created", "issue.created"] as const;
    const windows = pages.flatMap((page) =>
      classes.map((classType) =>
        window({
          classType,
          event: onA(classType),
          page,
          reads: [{ answer: "unchanged", key: INBOX, requests: 1 }],
        })
      )
    );
    // The issue tab opened no /ws/live socket, with no loss: a plain UNKNOWN. The Inbox tab held
    // two at once before its renderer stopped answering.
    const live = pages.map(
      (page): LiveTab => ({
        classFrames: [],
        liveSocketsOpened: page === "issue" ? 0 : 2,
        mostOpenAtOnce: page === "issue" ? 0 : 2,
        openAtEnd: page === "issue" ? 0 : 1,
        page,
        subscribedEventsView: false,
      })
    );
    /** The run's verdicts where `hung` is the one lost tab, or the measure lost none. */
    const judge = (hung: LostTab | undefined): GroupVerdict[] => {
      const of = (page: TabWorkPage) => (page === hung?.page ? hung : undefined);
      const verdicts = [
        judgeRequests(windows.filter((item) => !cutByCrash(of(item.page), STEPS, item.classType))),
        // A closed tab's sockets are judged up to its loss, and its end was not observed.
        judgeLive(
          live.map(
            (tab): LiveTab =>
              of(tab.page) === undefined ? tab : { ...tab, lostBy: "hung", openAtEnd: null }
          )
        ),
      ];
      return hung === undefined ? verdicts : withCrashes(verdicts, [judgeLost(hung, STEPS)]);
    };
    const itemsOf = (verdicts: readonly GroupVerdict[], page: TabWorkPage) => ({
      breaches: verdicts.flatMap((item) => item.breaches).filter((item) => item.page === page),
      unknowns: verdicts.flatMap((item) => item.unknowns).filter((item) => item.page === page),
    });
    const hungRun = judge(hungInComment);
    // The issue tab's measurements are kept: its breaches and UNKNOWNs are a run's with no loss.
    expect(itemsOf(hungRun, "issue")).toEqual(itemsOf(judge(undefined), "issue"));
    expect(itemsOf(hungRun, "issue").breaches.map((item) => [item.group, item.classType])).toEqual(
      classes.map((classType) => ["requests", classType])
    );
    // The Inbox tab keeps the breaches of what it did before it stopped answering, and no breach
    // names the hang; each part of it after is UNKNOWN, with no cause.
    const inbox = itemsOf(hungRun, "inbox");
    expect(inbox.breaches.map((item) => [item.group, item.classType, item.why])).toEqual([
      ["requests", "architecture.sync_failed", "a request to a read that the event did not change"],
      [
        "live",
        null,
        "/ws/live sockets: 2 open at once; the renderer stopped answering before the end",
      ],
    ]);
    expect(inbox.breaches.filter((item) => item.crash !== undefined)).toEqual([]);
    expect(inbox.unknowns.map((item) => [item.group, item.classType, item.crashOf])).toEqual([
      ["requests", "comment.created", undefined],
      ["requests", "issue.created", undefined],
      ["hidden", null, undefined],
      ["lists", null, undefined],
      ["live", null, undefined],
      ["sockets", null, undefined],
    ]);
  });

  test("live: a crashed tab is judged up to its crash, and the end it never reached breaks no bound", () => {
    const crashed: LiveTab = {
      classFrames: [],
      liveSocketsOpened: 1,
      mostOpenAtOnce: 1,
      openAtEnd: null,
      page: "board",
      subscribedEventsView: false,
    };
    expect(judgeLive([crashed]).breaches).toEqual([]);
    expect(judgeLive([{ ...crashed, mostOpenAtOnce: 2 }]).breaches.map((item) => item.why)).toEqual(
      ["/ws/live sockets: 2 open at once; the renderer crashed before the end"]
    );
  });

  test("Chromium's words are the newest line of its log that says why a process died, its prefix stripped", () => {
    const log = [
      "[1204/225001.000001:WARNING:gpu/ipc/service/gpu_init.cc:12] a warning of no crash",
      `[1204/225039.694398:ERROR:third_party/blink/renderer/bindings/core/v8/v8_oom.cc:49] ${OOM}`,
      "[1204/225040.000002:INFO:content/browser/renderer_host/x.cc:7] a line after the crash",
      "",
    ].join("\n");
    expect(crashWords(log)).toBe(OOM);
    expect(
      crashWords(`${log}[7:7:1204/225041.1:FATAL:v8/src/heap/heap.cc:9] Check failed: heap.\n`)
    ).toBe("Check failed: heap.");
    expect(crashWords("[1204/225001.000001:WARNING:x.cc:1] nothing of a crash\n")).toBeNull();
    expect(
      crashWords(
        "[1208/202916.000001:ERROR:content/browser/child_process_launcher_helper_linux.cc:123] Failed to adjust OOM score of renderer with pid 10622: Permission denied (13)\n"
      )
    ).toBeNull();
    expect(crashWords("")).toBeNull();
  });

  test("Chromium's deliberate-crash reason is retained instead of an OOM-score permission warning", () => {
    const reason =
      "Intentionally crashing (with null pointer dereference) because user navigated to chrome://crash/";
    const log = [
      "[1209/012719.541190:ERROR:content/browser/zygote_host/zygote_host_impl_linux.cc:312] Failed to adjust OOM score of renderer with pid 10429: Permission denied (13)",
      `[1209/012936.503940:ERROR:third_party/blink/common/chrome_debug_urls.cc:167] ${reason}`,
      "",
    ].join("\n");
    expect(crashWords(log)).toBe(reason);
  });
});

describe("a stop of the measured run", () => {
  const pages: readonly TabWorkPage[] = ["issue", "inbox", "board", "agents", "spec"];
  const planned: readonly CrashWhere[] = [
    "the load",
    "the quiet step",
    "the calibration",
    "architecture.sync_failed",
    "comment.created",
    "issue.created",
    "the hidden step",
  ];
  const beforeWindows: readonly CrashWhere[] = ["the load", "the quiet step", "the calibration"];
  const clockStop: RunStop = {
    error: "no answer in 600 s, and every tab the context holds open answered a probe in 120 s",
    page: null,
    what: "context.clock.runFor for comment.created's settle",
    where: "comment.created",
  };
  const verdict = (judgments: readonly GroupVerdict[], stopped: StopJudgment): TabWorkVerdict => ({
    breaches: judgments.flatMap((item) => item.breaches),
    broadRules: [],
    checked: TAB_WORK_GROUPS,
    leftOut: [],
    lines: [],
    shape: "production-10x",
    summary: [],
    unknowns: [
      ...stopped.unknowns.filter((item) => item.group === "run"),
      ...judgments.flatMap((item) => item.unknowns),
    ],
    verdictVersion: 1,
  });

  /** One UNKNOWN by its group, its page and its class. */
  type Placed = readonly [GroupUnknown["group"], GroupUnknown["page"], GroupUnknown["classType"]];

  const completedSteps = (...steps: readonly CrashWhere[]) =>
    new Map<CrashWhere, StepCompletion>(
      steps.map((step): [CrashWhere, StepCompletion] => [step, { state: "completed" }])
    );

  test("a clock stop keeps an earlier crash separate and leaves every incomplete planned window UNKNOWN", () => {
    const crash: TabCrash & { readonly cause: "crash" } = {
      cause: "crash",
      page: "board",
      where: "architecture.sync_failed",
      words: "V8 javascript OOM (MarkCompactCollector: young object promotion failed).",
    };
    const crashed = judgeCrash(crash, planned);
    const completion = completedSteps(...beforeWindows, "architecture.sync_failed");
    const stopped = judgeStop(clockStop, pages, planned, completion, [crash], true);
    const measured = judgeRequests([
      window({
        classType: "architecture.sync_failed",
        event: onA("architecture.sync_failed"),
        page: "issue",
        reads: [{ answer: "unchanged", key: INBOX, requests: 1 }],
      }),
    ]);
    const judgments = withCrashes([measured], [crashed, stopped]);
    expect(judgments.flatMap((item) => item.breaches)).toEqual([
      ...measured.breaches,
      crashed.breach,
    ]);
    expect(measured.breaches).toHaveLength(1);
    expect(
      judgments.flatMap((item) => item.unknowns).filter((item) => item.page === "board")
    ).toEqual([...crashed.unknowns]);
    expect(crashed.unknowns.map((item) => [item.group, item.classType, item.crashOf])).toEqual([
      ["requests", "architecture.sync_failed", { page: "board", where: crash.where }],
      ["requests", "comment.created", { page: "board", where: crash.where }],
      ["requests", "issue.created", { page: "board", where: crash.where }],
      ["hidden", null, { page: "board", where: crash.where }],
      ["lists", null, { page: "board", where: crash.where }],
      ["live", null, { page: "board", where: crash.where }],
      ["sockets", null, { page: "board", where: crash.where }],
    ]);
    for (const page of pages.filter((page) => page !== "board")) {
      expect(
        stopped.unknowns
          .filter((item) => item.page === page)
          .map((item) => [item.group, item.classType, item.crashOf])
      ).toEqual([
        ["requests", "comment.created", undefined],
        ["requests", "issue.created", undefined],
        ["hidden", null, undefined],
        ["lists", null, undefined],
        ["live", null, undefined],
        ["sockets", null, undefined],
      ]);
    }
    expect(stopped.unknowns.filter((item) => item.page === "board")).toEqual([]);
    expect(stopped.unknowns.filter((item) => item.group === "polls")).toEqual([]);
    expect(stopped.unknowns.filter((item) => item.group === "sign-in")).toEqual([
      { classType: null, group: "sign-in", page: null, why: stopped.why },
    ]);
    expect(stopped.unknowns.filter((item) => item.group === "run")).toEqual([
      { classType: null, group: "run", page: null, why: stopped.why },
    ]);
    expect(stopped.why).toContain(clockStop.what);
    expect(stopped.why).toContain(clockStop.where);
    expect(stopped.why).toContain("no page is attributed");
    expect(stopped.why).toContain(clockStop.error);
    expect(stopped.unknowns.every((item) => item.crashOf === undefined)).toBe(true);
    expect(exitOf(verdict(judgments, stopped))).toBe(2);
  });

  test("a load stop attributes its operation to one page and leaves not-yet-loaded pages UNKNOWN, never crashed", () => {
    const stop: RunStop = {
      error: "locator.click: Timeout 600000ms exceeded.",
      page: "issue",
      what: "the issue page's open-issue-details step",
      where: "the load",
    };
    const stopped = judgeStop(stop, pages, planned, completedSteps(), [], true);
    for (const page of pages) {
      const unknowns = stopped.unknowns.filter((item) => item.page === page);
      expect(unknowns.map((item) => [item.group, item.classType])).toEqual([
        ["requests", "architecture.sync_failed"],
        ["requests", "comment.created"],
        ["requests", "issue.created"],
        ["polls", null],
        ["hidden", null],
        ["lists", null],
        ["live", null],
        ["sockets", null],
      ]);
      expect(unknowns.every((item) => item.crashOf === undefined)).toBe(true);
      expect(new Set(unknowns.map((item) => item.why))).toEqual(new Set([stopped.why]));
    }
    expect(stopped.why).toContain("the operation was on the issue page");
    expect(stopped.why).toContain(stop.what);
    expect(stopped.why).toContain(stop.where);
    expect(stopped.why).toContain(stop.error);
    const judgments = withCrashes([], [stopped]);
    expect(judgments.flatMap((item) => item.breaches)).toEqual([]);
    expect(exitOf(verdict(judgments, stopped))).toBe(2);
  });

  test("a stop in the quiet step keeps earlier silence and hang causes on all their never-run windows", () => {
    const lost: readonly LostTab[] = [
      { cause: "silent", missed: "heartbeat", page: "inbox", where: "the quiet step" },
      { cause: "hung", page: "agents", where: "the quiet step" },
    ];
    const stopped = judgeStop(
      { ...clockStop, where: "the quiet step" },
      pages,
      planned,
      completedSteps("the load"),
      lost,
      false
    );
    const judgments = lost.map((item) => judgeLost(item, planned));
    for (const judgment of judgments) {
      expect(judgment.breach).toBeNull();
      expect(judgment.unknowns.map((item) => [item.group, item.classType])).toEqual([
        ["requests", "architecture.sync_failed"],
        ["requests", "comment.created"],
        ["requests", "issue.created"],
        ["hidden", null],
        ["polls", null],
        ["lists", null],
        ["live", null],
        ["sockets", null],
      ]);
      expect(judgment.unknowns.every((item) => item.crashOf === undefined)).toBe(true);
      expect(judgment.unknowns.some((item) => item.why === stopped.why)).toBe(false);
    }
    expect(
      stopped.unknowns.filter((item) => item.group === "polls").map((item) => item.page)
    ).toEqual(["issue", "board", "spec"]);
    expect(stopped.unknowns.filter((item) => item.group === "sign-in")).toEqual([]);
    expect(
      stopped.unknowns.filter((item) => item.page === "inbox" || item.page === "agents")
    ).toEqual([]);
    const grouped = withCrashes([], [...judgments, stopped]);
    expect(exitOf(verdict(grouped, stopped))).toBe(2);
  });

  test("a stop in the final captures leaves completed windows, polls and hidden measurements intact", () => {
    const stopped = judgeStop(
      {
        ...clockStop,
        what: "the original answers of the tabs' list reads",
        where: "the hidden step",
      },
      pages,
      planned,
      completedSteps(...planned),
      [],
      true
    );
    expect(stopped.unknowns.map((item): Placed => [item.group, item.page, item.classType])).toEqual(
      [
        ["run", null, null],
        ...pages.flatMap((page): Placed[] => [
          ["lists", page, null],
          ["live", page, null],
          ["sockets", page, null],
        ]),
        ["sign-in", null, null],
      ]
    );
    const grouped = withCrashes([], [stopped]);
    expect(exitOf(verdict(grouped, stopped))).toBe(2);
  });

  test("a class window refused before it opens, and each after it, keeps the refusal as its cause beside a later hidden-step stop", () => {
    const reason = "the timer read issue GET /api/v1/agents falls inside every window";
    const refused = `the window was refused: ${reason}`;
    const notRun = `not run after comment.created's window was refused: ${reason}`;
    const completion = completedSteps(...beforeWindows, "architecture.sync_failed");
    completion.set("comment.created", { state: "skipped", why: refused });
    completion.set("issue.created", { state: "skipped", why: notRun });
    const crash: LostTab = {
      cause: "crash",
      page: "board",
      where: "architecture.sync_failed",
      words: null,
    };
    const lost: readonly LostTab[] = [
      crash,
      { cause: "hung", page: "agents", where: "the hidden step" },
    ];
    const hiddenStop: RunStop = {
      ...clockStop,
      what: "setHidden of the issue tab to hidden",
      where: "the hidden step",
    };
    const stopped = judgeStop(hiddenStop, pages, planned, completion, lost, true);
    const passedOver = judgeSkipped(completion, pages, planned, lost);
    // Each page the refusal kept from both windows, the one lost after them included, keeps it.
    for (const page of ["issue", "inbox", "agents", "spec"] as const) {
      expect(passedOver.filter((item) => item.page === page)).toEqual([
        { classType: "comment.created", group: "requests", page, why: refused },
        { classType: "issue.created", group: "requests", page, why: notRun },
      ]);
    }
    // The board crashed before the refusal, so its skipped windows keep that crash.
    expect(passedOver.filter((item) => item.page === "board")).toEqual([]);
    expect(
      judgeLost(crash, planned)
        .unknowns.filter((item) => item.group === "requests")
        .map((item): Placed => [item.group, item.page, item.classType])
    ).toEqual([
      ["requests", "board", "architecture.sync_failed"],
      ["requests", "board", "comment.created"],
      ["requests", "board", "issue.created"],
    ]);
    // The stop names only what it left unmeasured, never a skipped window.
    expect(stopped.unknowns.some((item) => item.group === "requests")).toBe(false);
    for (const page of ["issue", "inbox", "spec"] as const) {
      expect(
        stopped.unknowns
          .filter((item) => item.page === page)
          .map((item): Placed => [item.group, item.page, item.classType])
      ).toEqual([
        ["hidden", page, null],
        ["lists", page, null],
        ["live", page, null],
        ["sockets", page, null],
      ]);
    }
    expect(stopped.why).toContain(hiddenStop.what);
    expect(passedOver.every((item) => item.crashOf === undefined)).toBe(true);
    // With no stop at all, the same windows are still each UNKNOWN with the refusal, and a
    // skipped calibration holds no page's class window.
    expect(judgeSkipped(completion, pages, planned, [])).toHaveLength(pages.length * 2);
    const calibration = new Map<CrashWhere, StepCompletion>([
      ["the calibration", { state: "skipped", why: refused }],
    ]);
    expect(judgeSkipped(calibration, pages, planned, [])).toEqual([]);
  });

  test("a read whose response sizes could not all be read is the run's own UNKNOWN, placed by page and class, with no crash as its cause, and exits 2 alone", () => {
    const reads = [
      { key: INBOX, requests: 3, unknownSizes: 2 },
      { key: ISSUE_A, requests: 1 },
    ];
    const inWindow = judgeBytes("inbox", "comment.created", reads);
    expect(inWindow).toEqual([
      {
        classType: "comment.created",
        group: "run",
        page: "inbox",
        why: `${INBOX}: the response size of 2 of its 3 requests in its class window could not be read, so those bytes are UNKNOWN`,
      },
    ]);
    expect(
      judgeBytes("issue", "the load", reads).map(
        (item): Placed => [item.group, item.page, item.classType]
      )
    ).toEqual([["run", "issue", null]]);
    expect(judgeBytes("issue", "the quiet step", [{ key: ISSUE_A, requests: 2 }])).toEqual([]);
    // No stop, no crash and no breach: the unreadable bytes alone leave the run UNKNOWN.
    expect(exitOf(verdict([], { breach: null, unknowns: inWindow, why: "" }))).toBe(2);
  });

  test("live keeps an observed breach before the stop without inventing an end count or a crash", () => {
    const judged = judgeLive([
      {
        classFrames: [],
        liveSocketsOpened: 2,
        lostBy: "stop",
        mostOpenAtOnce: 2,
        openAtEnd: null,
        page: "issue",
        subscribedEventsView: false,
      },
    ]);
    expect(judged.breaches).toHaveLength(1);
    expect(judged.breaches[0]).toMatchObject({
      count: 2,
      group: "live",
      page: "issue",
      why: "/ws/live sockets: 2 open at once; the run stopped before the end",
    });
    expect(judged.breaches[0]?.crash).toBeUndefined();
  });
});

// A settle is the measure's `context.clock.runFor`, which moves every tab's page clock to its
// target. Where it reaches its wall-time bound, the measure probes each tab its context still
// holds open once, for its page clock and its TaskDuration, and judges those readings
// (`judgeSettle`). These rows build the run the measure builds from that judgment, and read its
// exit and the lines it prints.
describe("a settle at its wall-time bound", () => {
  const OOM = "V8 javascript OOM (MarkCompactCollector: young object promotion failed).";
  const pages: readonly TabWorkPage[] = ["issue", "inbox", "board", "agents", "spec"];
  const planned: readonly CrashWhere[] = [
    "the load",
    "the quiet step",
    "the calibration",
    "architecture.sync_failed",
    "ask.answered",
    "issue.created",
    "the hidden step",
  ];
  /** Every step before the ask.answered window, each measured to its end. */
  const completion = new Map<CrashWhere, StepCompletion>(
    planned
      .slice(0, planned.indexOf("ask.answered"))
      .map((step): [CrashWhere, StepCompletion] => [step, { state: "completed" }])
  );
  const what = "context.clock.runFor for ask.answered's settle";
  const where: CrashWhere = "ask.answered";
  /** The settle's wall-time bound, and the wall time the measure had waited when it probed. */
  const BOUND_MS = 600_000;
  const WAITED_MS = 600_012;
  /** Half of `WAITED_MS`: the least task time of a stalled tab of a busy settle. */
  const HALF_MS = 300_006;
  /** The page-clock time the settle moves every tab to, and a stalled tab's, which has not moved
   *  since the settle's start. */
  const TARGET_MS = 1_765_000_001_101;
  const STALLED_MS = TARGET_MS - 1_101;
  /** Each tab's TaskDuration at the settle's start, and the Node wall time its read answered. */
  const START_MS = 41_250;
  const START_AT_MS = 5_000;
  /** The Node wall time each probe's TaskDuration read answered, and how long after the start
   *  read's answer that is. */
  const PROBE_AT_MS = 725_300;
  const READ_WALL_MS = PROBE_AT_MS - START_AT_MS;
  /** A rejected read's first line, as `failureLine` takes it from Playwright's error. */
  const REJECTED = "cdpSession.send: Target page, context or browser has been closed";
  /** Two of the reasons `judgeSettle` gives for a settle that is no busy settle. */
  const BELOW_HALF = "a stalled tab's task time is below half the wall time waited";
  const NO_CHANGE = "a stalled tab has no task-time change";

  const started: TaskTimeRead = { answeredAtMs: START_AT_MS, ms: START_MS, state: "read" };
  /** A probe's TaskDuration read, `spentMs` of task time past the start read. */
  const spent = (spentMs: number): TaskTimeRead => ({
    answeredAtMs: PROBE_AT_MS,
    ms: START_MS + spentMs,
    state: "read",
  });
  /** An open tab's answered probe: its page clock at `clockMs`, and its TaskDuration read. */
  const answered = (
    page: TabWorkPage,
    clockMs: number,
    taskTime: TaskTimeRead = spent(40)
  ): SettleProbe => ({ answered: true, clockMs, clockRead: "read", page, taskTime });
  /** A stalled tab's answered probe: its page clock has not moved since the settle's start. */
  const stalled = (page: TabWorkPage, taskTime: TaskTimeRead): SettleProbe =>
    answered(page, STALLED_MS, taskTime);
  /** The probe of each tab of `open`, in the order the measure opened them: the one `given` names,
   *  and for every other an answer at the target. */
  const probesOf = (
    given: Partial<Record<TabWorkPage, SettleProbe>>,
    open: readonly TabWorkPage[] = pages
  ): SettleProbe[] => open.map((page) => given[page] ?? answered(page, TARGET_MS));
  /** The settle at its bound with `probes`, each probed tab's start read `started` unless
   *  `starts` says otherwise; a tab `starts` leaves out has no start read. */
  const atBound = (
    probes: readonly SettleProbe[],
    starts: ReadonlyMap<TabWorkPage, TaskTimeRead> = new Map(
      probes.map((probe): [TabWorkPage, TaskTimeRead] => [probe.page, started])
    )
  ): SettleAtBound => ({
    boundMs: BOUND_MS,
    probes,
    starts,
    targetMs: TARGET_MS,
    waitedMs: WAITED_MS,
    what,
    where,
  });
  /** The start reads of every tab: the issue tab's `issue`, and every other's `started`. */
  const issueStart = (issue: TaskTimeRead) =>
    new Map(
      pages.map((page): [TabWorkPage, TaskTimeRead] => [page, page === "issue" ? issue : started])
    );

  const verdictOf = (
    breaches: TabWorkVerdict["breaches"],
    unknowns: TabWorkVerdict["unknowns"]
  ): TabWorkVerdict => ({
    breaches,
    broadRules: [],
    checked: TAB_WORK_GROUPS,
    leftOut: [],
    lines: [],
    shape: "production-10x",
    summary: [],
    unknowns,
    verdictVersion: 1,
  });

  /** What a settle at its bound leaves: the judgment, the run's verdict and its printed lines. */
  interface SettleRun {
    readonly judged: SettleJudgment;
    readonly report: readonly string[];
    readonly verdict: TabWorkVerdict;
  }

  /** The run a settle at its bound leaves, as the measure makes it of the judgment. A tab that
   *  answered no probe is lost as one whose renderer stopped answering, its loss naming the
   *  settle's readings, and the call then answers, since closing that tab ends the call's wait
   *  on it. Where every tab answered, the settle stops the run: a busy settle as its breach
   *  (`BusySettleError`), and any other with its readings in the stop's error. `earlier` are the
   *  tabs lost before the settle. */
  const runOf = (settle: SettleAtBound, earlier: readonly LostTab[] = []): SettleRun => {
    const judged = judgeSettle(settle);
    const unanswered = settle.probes.filter((probe) => !probe.answered);
    const hung = unanswered.map(
      (probe): LostTab => ({ boundDetail: judged.why, cause: "hung", page: probe.page, where })
    );
    const lost = [...earlier, ...hung];
    let stop: RunStop | null = null;
    if (hung.length === 0 && judged.busy) {
      stop = { busy: judged.settle, error: judged.why, page: null, what, where };
    } else if (hung.length === 0) {
      const error = `${what}: no answer in 600 s, and every tab the context holds open answered a probe in 120 s; ${judged.why}`;
      stop = { error, page: null, what, where };
    }
    const stopped = stop === null ? [] : [judgeStop(stop, pages, planned, completion, lost, true)];
    const groups = withCrashes([], [...lost.map((item) => judgeLost(item, planned)), ...stopped]);
    const unknowns = [
      ...stopped.flatMap((item) => item.unknowns.filter((unknown) => unknown.group === "run")),
      ...groups.flatMap((item) => item.unknowns),
    ];
    const verdict = verdictOf(
      groups.flatMap((item) => item.breaches),
      unknowns
    );
    return { judged, report: reportLines(verdict), verdict };
  };

  /** The readings every line of a settle at its bound prints: the step and its class, the
   *  wall-time bound, the wall time waited and the target, then each tab's probe answer with its
   *  page clock. */
  const readingsOf = (settle: SettleAtBound): string[] => [
    `${what} at ${where}: wall-time bound ${BOUND_MS} ms, waited ${WAITED_MS} ms, target page-clock ${TARGET_MS} ms`,
    ...settle.probes.map((probe) =>
      probe.answered
        ? `${probe.page}: probe answered, page-clock ${probe.clockMs} ms`
        : `${probe.page}: probe unanswered, page-clock unanswered`
    ),
  ];
  /** A stalled tab's reading: its page clock against the target, then its task time. */
  const stalledText = (page: TabWorkPage, taskTime: string) =>
    `${page}: stalled, page-clock ${STALLED_MS} ms < target ${TARGET_MS} ms, ${taskTime}`;
  /** A task time, with the wall time from the start read's answer to the probe read's beside it. */
  const taskText = (taskMs: number) =>
    `task time ${taskMs} ms, read-to-read wall time ${READ_WALL_MS} ms`;
  /** Why a stalled tab has no task time: what each of its two TaskDuration reads gave. */
  const noTaskText = (start: string, probe: string) =>
    `task time unavailable: start TaskDuration ${start}, probe TaskDuration ${probe}`;

  /** `run` names `cause` as a busy settle: its judgment and its printed breach line each hold
   *  every reading of `fields`, and it exits 1. */
  const expectNamedBusy = (run: SettleRun, cause: BusySettleCause, ...fields: string[]) => {
    const { judged, report, verdict } = run;
    for (const field of fields) expect(judged.why).toContain(field);
    const page = cause.pages.length === 1 ? (cause.pages[0] ?? null) : null;
    const prefix = `breach requests: ${page === null ? where : `${page} ${where}`}: busy settle: `;
    const printed = report.find((line) => line.startsWith(prefix));
    if (printed === undefined) {
      throw new Error(`no breach line names the busy settle:\n${report.join("\n")}`);
    }
    for (const field of fields) expect(printed).toContain(field);
    expect(verdict.breaches.filter((item) => item.busy !== undefined)).toEqual([
      expect.objectContaining({
        busy: expect.objectContaining(cause),
        classType: where,
        group: "requests",
        page,
      }),
    ]);
    expect(exitOf(verdict)).toBe(1);
    expect(report.at(-1)).toBe(
      "tab-work: a checked bound breaks; each UNKNOWN is a renderer crash or busy settle the run names (exit 1)"
    );
  };

  /** `settle` is no busy settle, for `reason`: no breach and no UNKNOWN of its run names one, the
   *  run exits 2, and the UNKNOWN it prints holds the settle's readings and each of `fields`. */
  const expectNoBusySettle = (settle: SettleAtBound, reason: string, ...fields: string[]) => {
    const run = runOf(settle);
    const { judged, report, verdict } = run;
    expect(judged.busy).toBe(false);
    expect(judged.why).toStartWith(`not a busy settle: ${reason}; `);
    expect(verdict.breaches.filter((item) => item.busy !== undefined)).toEqual([]);
    expect(verdict.unknowns.filter((item) => item.busyOf !== undefined)).toEqual([]);
    const printed = report.find((line) => line.startsWith("UNKNOWN ") && line.includes(judged.why));
    if (printed === undefined) {
      throw new Error(`no UNKNOWN line prints the settle's readings:\n${report.join("\n")}`);
    }
    for (const field of [...readingsOf(settle), ...fields]) expect(printed).toContain(field);
    expect(exitOf(verdict)).toBe(2);
    expect(report.at(-1)).toBe("tab-work: UNKNOWN (exit 2)");
    return run;
  };

  test("one stalled tab whose task time is exactly half of the wall time waited, every probe answered: a busy settle the run names with every field, its UNKNOWNs' one cause, and the run exits 1", () => {
    expect(HALF_MS).toBe(WAITED_MS / 2);
    const settle = atBound(probesOf({ issue: stalled("issue", spent(HALF_MS)) }));
    const run = runOf(settle);
    expect(run.judged).toEqual({
      busy: true,
      readings: expect.stringContaining("wall-time bound"),
      settle: {
        boundMs: BOUND_MS,
        pages: ["issue"],
        probes: settle.probes,
        stalled: [
          { clockMs: STALLED_MS, page: "issue", readWallMs: READ_WALL_MS, taskMs: HALF_MS },
        ],
        targetMs: TARGET_MS,
        waitedMs: WAITED_MS,
        what,
        where,
      },
      why: expect.stringMatching(/^busy settle: /u),
    });
    const cause: BusySettleCause = { pages: ["issue"], what, where };
    expectNamedBusy(run, cause, ...readingsOf(settle), stalledText("issue", taskText(HALF_MS)));
    // Each class window and group the settle left unmeasured, and the run's own, is UNKNOWN with
    // the busy settle as its one cause.
    const { unknowns } = run.verdict;
    expect(unknowns.filter((item) => item.group === "run")).toHaveLength(1);
    expect(unknowns.length).toBeGreaterThan(1);
    expect(unknowns.map((item) => [item.busyOf, item.crashOf])).toEqual(
      unknowns.map(() => [cause, undefined])
    );
  });

  test("two stalled tabs that are both busy: one busy settle naming both, each with its fields, and the run exits 1", () => {
    const probes = probesOf({
      inbox: stalled("inbox", spent(HALF_MS + 7_000)),
      issue: stalled("issue", spent(HALF_MS)),
    });
    const settle = atBound(probes);
    const run = runOf(settle);
    if (!run.judged.busy) throw new Error(run.judged.why);
    expect(run.judged.settle.pages).toEqual(["issue", "inbox"]);
    expect(run.judged.settle.stalled).toEqual([
      { clockMs: STALLED_MS, page: "issue", readWallMs: READ_WALL_MS, taskMs: HALF_MS },
      { clockMs: STALLED_MS, page: "inbox", readWallMs: READ_WALL_MS, taskMs: HALF_MS + 7_000 },
    ]);
    const cause: BusySettleCause = { pages: ["issue", "inbox"], what, where };
    expectNamedBusy(
      run,
      cause,
      ...readingsOf(settle),
      stalledText("issue", taskText(HALF_MS)),
      stalledText("inbox", taskText(HALF_MS + 7_000))
    );
    expect(run.verdict.breaches).toHaveLength(1);
    const { unknowns } = run.verdict;
    expect(unknowns.map((item) => item.busyOf)).toEqual(unknowns.map(() => cause));
  });

  test("a tab that crashed, then a settle at its bound with another tab stalled and busy: the run exits 1 naming both breaches, and the crashed tab, closed, is no tab that left the probe unanswered", () => {
    const crash: LostTab = {
      cause: "crash",
      page: "board",
      where: "architecture.sync_failed",
      words: OOM,
    };
    const crashCause: RendererCrash = { page: "board", where: "architecture.sync_failed" };
    // The measure probes only the tabs its context still holds open, and the crash closed the
    // board's.
    const open = pages.filter((page) => page !== "board");
    const settle = atBound(probesOf({ issue: stalled("issue", spent(HALF_MS)) }, open));
    const run = runOf(settle, [crash]);
    expect(settle.probes.map((probe) => [probe.page, probe.answered])).toEqual([
      ["issue", true],
      ["inbox", true],
      ["agents", true],
      ["spec", true],
    ]);
    expect(
      run.verdict.breaches.map((item) => [item.page, item.classType, item.crash, item.busy?.pages])
    ).toEqual([
      ["board", "architecture.sync_failed", crashCause, undefined],
      ["issue", "ask.answered", undefined, ["issue"]],
    ]);
    expect(run.report).toContain(
      `breach requests: board architecture.sync_failed: the renderer crashed at architecture.sync_failed: ${OOM}, 1`
    );
    const cause: BusySettleCause = { pages: ["issue"], what, where };
    expectNamedBusy(run, cause, ...readingsOf(settle), stalledText("issue", taskText(HALF_MS)));
    // The board's UNKNOWNs keep its crash as their one cause, no tab is lost as one whose
    // renderer stopped answering, and every other UNKNOWN has the busy settle as its one cause.
    const board = run.verdict.unknowns.filter((item) => item.page === "board");
    expect(board.length).toBeGreaterThan(0);
    expect(board.map((item) => [item.crashOf, item.busyOf])).toEqual(
      board.map(() => [crashCause, undefined])
    );
    expect(run.verdict.unknowns.some((item) => item.why.includes("stopped answering"))).toBe(false);
    const others = run.verdict.unknowns.filter((item) => item.page !== "board");
    expect(others.map((item) => [item.busyOf, item.crashOf])).toEqual(
      others.map(() => [cause, undefined])
    );
  });

  test("the same settle with one tab that does not answer the probe: that tab is lost as one whose renderer stopped answering, the run names no busy settle, and it exits 2", () => {
    const unanswered: SettleProbe = {
      answered: false,
      clockMs: null,
      clockRead: "unanswered",
      page: "agents",
      taskTime: { state: "unanswered" },
    };
    const { judged, verdict } = expectNoBusySettle(
      atBound(probesOf({ agents: unanswered, issue: stalled("issue", spent(HALF_MS)) })),
      "a tab did not answer the probe",
      stalledText("issue", taskText(HALF_MS))
    );
    // Each UNKNOWN of the agents tab names its loss with the settle's readings, and no cause.
    const agents = verdict.unknowns.filter((item) => item.page === "agents");
    expect(agents.length).toBeGreaterThan(0);
    expect(new Set(agents.map((item) => item.why))).toEqual(
      new Set([`the renderer stopped answering at ask.answered; ${judged.why}`])
    );
    expect(agents.every((item) => item.crashOf === undefined)).toBe(true);
  });

  test("the same settle with every probe answered and an idle stalled tab: no busy settle, and the run exits 2", () => {
    expectNoBusySettle(
      atBound(probesOf({ issue: stalled("issue", spent(2_400)) })),
      BELOW_HALF,
      stalledText("issue", taskText(2_400))
    );
  });

  test("a settle at its bound with no stalled tab: no busy settle, even beside a tab that spent half the wait in tasks, and the run exits 2", () => {
    const onTime = answered("issue", TARGET_MS, spent(HALF_MS));
    expectNoBusySettle(atBound(probesOf({ issue: onTime })), "no tab is stalled");
  });

  test("two stalled tabs of which one is idle: no busy settle, and the run exits 2", () => {
    const probes = probesOf({
      inbox: stalled("inbox", spent(2_400)),
      issue: stalled("issue", spent(HALF_MS)),
    });
    expectNoBusySettle(
      atBound(probes),
      BELOW_HALF,
      stalledText("issue", taskText(HALF_MS)),
      stalledText("inbox", taskText(2_400))
    );
  });

  /** Each TaskDuration read that gives no number, but a missing one, and how a line prints it. */
  const failedReads: readonly (readonly [string, TaskTimeRead, string])[] = [
    ["answers with no TaskDuration", { state: "no-task-duration" }, "no-task-duration"],
    ["is rejected", { detail: REJECTED, state: "rejected" }, `rejected (${REJECTED})`],
    ["does not answer within the probe window", { state: "unanswered" }, "unanswered"],
  ];

  test.each(failedReads)(
    "a start read that %s, while the stalled tab's probe reads a TaskDuration of at least half of the wall time waited: no busy settle, and the run exits 2",
    (_, start, printed) => {
      expectNoBusySettle(
        atBound(probesOf({ issue: stalled("issue", spent(HALF_MS)) }), issueStart(start)),
        NO_CHANGE,
        stalledText("issue", noTaskText(printed, `${START_MS + HALF_MS} ms`))
      );
    }
  );

  test("a missing start read, while the stalled tab's probe reads a TaskDuration of at least half of the wall time waited: no busy settle, and the run exits 2", () => {
    // A missing read counted as 0 would leave the probe's whole TaskDuration, which is busy.
    expect(START_MS + HALF_MS).toBeGreaterThanOrEqual(WAITED_MS / 2);
    const probes = probesOf({ issue: stalled("issue", spent(HALF_MS)) });
    const field = stalledText("issue", noTaskText("missing", `${START_MS + HALF_MS} ms`));
    // The settle's start read nothing of the stalled tab...
    const unread = issueStart(started);
    unread.delete("issue");
    expectNoBusySettle(atBound(probes, unread), NO_CHANGE, field);
    // ...or read a tab with no task-time session, which answers that its read is missing.
    expectNoBusySettle(atBound(probes, issueStart({ state: "missing" })), NO_CHANGE, field);
  });

  test.each(failedReads)(
    "a probe that answers the stalled tab's page-clock time while its TaskDuration read %s: no busy settle, and the run exits 2",
    (_, probeRead, printed) => {
      expectNoBusySettle(
        atBound(probesOf({ issue: stalled("issue", probeRead) })),
        NO_CHANGE,
        stalledText("issue", noTaskText(`${START_MS} ms`, printed))
      );
    }
  );

  test("a stalled tab whose TaskDuration at the settle's start already exceeds half of the wall time waited, and does not change: no busy settle, and the run exits 2", () => {
    const aboveHalfMs = 400_000;
    // The probe's TaskDuration taken whole for the task time would be busy.
    expect(aboveHalfMs).toBeGreaterThan(WAITED_MS / 2);
    const atStart: TaskTimeRead = { answeredAtMs: START_AT_MS, ms: aboveHalfMs, state: "read" };
    const atProbe: TaskTimeRead = { answeredAtMs: PROBE_AT_MS, ms: aboveHalfMs, state: "read" };
    expectNoBusySettle(
      atBound(probesOf({ issue: stalled("issue", atProbe) }), issueStart(atStart)),
      BELOW_HALF,
      stalledText("issue", taskText(0))
    );
  });

  test("a run with neither a crash nor a busy settle in which a line reads UNKNOWN exits 2", () => {
    const zeroCount = verdictOf([], judgeRequests([window({ loadRequests: 0 })]).unknowns);
    expect(zeroCount.unknowns.map((item) => item.why)).toEqual([
      "the page made no request at its load",
    ]);
    expect(exitOf(zeroCount)).toBe(2);
    expect(reportLines(zeroCount).at(-1)).toBe("tab-work: UNKNOWN (exit 2)");
    // UNKNOWNs that name a busy settle no breach of the run names exit 2 too: a busy settle's
    // UNKNOWNs with its breach left out.
    const busy = runOf(atBound(probesOf({ issue: stalled("issue", spent(HALF_MS)) }))).verdict;
    const unnamed = verdictOf([], busy.unknowns);
    expect(unnamed.unknowns.every((item) => item.busyOf !== undefined)).toBe(true);
    expect(exitOf(busy)).toBe(1);
    expect(exitOf(unnamed)).toBe(2);
    expect(reportLines(unnamed).at(-1)).toBe("tab-work: UNKNOWN (exit 2)");
  });
});

// A promise that has settled wins its race against a bound of 1 ms however busy the machine is:
// its answer runs as a microtask, and the bound's timer only after every microtask.
describe("a call's bound, and the probe of each page once it passes", () => {
  /** A call that never answers, as one a renderer that stopped answering holds. */
  const never = () => new Promise<never>(() => undefined);

  test("a call that settles before its bound answers its value, one that fails throws, and one the bound passes answers that it did not settle", async () => {
    expect(await withinBound(Promise.resolve(7), 1)).toEqual({ settled: true, value: 7 });
    await expect(withinBound(Promise.reject(new Error("Target crashed")), 1)).rejects.toThrow(
      "Target crashed"
    );
    expect(await withinBound(never(), 1)).toEqual({ settled: false });
  });

  test("an absolute deadline answers work that settles in time, throws its failure, and ends work that keeps progressing by aborting its signal", async () => {
    const signals: AbortSignal[] = [];
    const answering = async (signal: AbortSignal) => {
      signals.push(signal);
      return 7;
    };
    expect(await withinDeadline(1, answering)).toEqual({ settled: true, value: 7 });
    const failing = () => Promise.reject(new Error("Target crashed"));
    await expect(withinDeadline(1, failing)).rejects.toThrow("Target crashed");
    // Work that keeps making progress, a turn of the event loop at a time, as a body that keeps
    // arriving does, is still ended at the deadline, 20 ms of real time: nothing it does restarts
    // the deadline.
    const progressing = async (signal: AbortSignal) => {
      signals.push(signal);
      while (!signal.aborted) {
        await nextTurn();
      }
      throw signal.reason;
    };
    expect(await withinDeadline(20, progressing)).toEqual({ settled: false });
    expect(signals.map((signal) => signal.aborted)).toEqual([false, true]);
    expect(String(signals[1]?.reason)).toContain("no answer in 0.02 s");
  });

  test("the pages that stopped answering are those whose probe has no answer within its bound; a probe that fails is an answer", async () => {
    const probes: Readonly<Record<string, () => Promise<unknown>>> = {
      inbox: never,
      issue: () => Promise.resolve(true),
      spec: () => Promise.reject(new Error("Target page, context or browser has been closed")),
    };
    const probe = (page: TabWorkPage) => probes[page]?.() ?? never();
    expect(await unansweredPages(["issue", "inbox", "spec"], probe, 1)).toEqual(["inbox"]);
    expect(await unansweredPages(["issue", "spec"], probe, 1)).toEqual([]);
    expect(await unansweredPages([], probe, 1)).toEqual([]);
  });
});

describe("withRequestTimeout", () => {
  test.each(["headers", "JSON body", "error body"] as const)(
    "a stalled %s rejects at the absolute per-call deadline",
    async (part) => {
      const pending = Promise.withResolvers<Response>();
      const requested = Promise.withResolvers<void>();
      let serverSignal: AbortSignal | undefined;
      const headers = Promise.withResolvers<{ original: Response; copy: Response }>();
      const signals: AbortSignal[] = [];
      const encoder = new TextEncoder();
      let body: ReadableStreamDefaultController<Uint8Array> | undefined;
      let observer: ReadableStreamDefaultReader<Uint8Array> | undefined;
      const server = Bun.serve({
        hostname: "127.0.0.1",
        port: 0,
        fetch(req) {
          serverSignal = req.signal;
          requested.resolve();
          if (part === "headers") return pending.promise;
          return new Response(
            new ReadableStream<Uint8Array>({
              start(controller) {
                body = controller;
                controller.enqueue(encoder.encode("["));
              },
            }),
            { status: part === "error body" ? 503 : 200 }
          );
        },
      });
      const realFetch = globalThis.fetch;
      function observe(input: string | URL | Request, init?: RequestInit): Promise<Response> {
        const signal = init?.signal;
        if (signal === undefined || signal === null) throw new Error("the request has no signal");
        signals.push(signal);
        return realFetch(input, init).then((response) => {
          headers.resolve({ copy: response.clone(), original: response });
          return response;
        });
      }
      observe.preconnect = () => {};
      const fetch = spyOn(globalThis, "fetch").mockImplementation(observe);
      jest.useFakeTimers();
      try {
        const reading = withRequestTimeout(50, () =>
          getInbox({ as: "agent", baseUrl: server.url.origin })
        );
        void reading.catch(() => undefined);
        // The server's request signal is captured before the deadline can fire.
        await requested.promise;
        if (part !== "headers") {
          const { copy, original } = await headers.promise;
          if (copy.body === null) throw new Error("the response has no body to observe");
          observer = copy.body.getReader();
          await nextTurn();
          expect(original.bodyUsed).toBe(true);
          expect(await observer.read()).toEqual({ done: false, value: encoder.encode("[") });
          for (let chunk = 0; chunk < 2; chunk++) {
            jest.advanceTimersByTime(20);
            if (body === undefined) throw new Error("the server never started its response body");
            body.enqueue(encoder.encode(" "));
            // The clone observes real network progress while the original body is being read.
            expect(await observer.read()).toEqual({ done: false, value: encoder.encode(" ") });
            await nextTurn();
          }
          expect(signals.map((signal) => signal.aborted)).toEqual([false]);
          // Chunks at 20 and 40 ms did not move the original 50 ms deadline.
          jest.advanceTimersByTime(10);
        } else {
          jest.advanceTimersByTime(50);
        }
        expect(signals.map((signal) => signal.aborted)).toEqual([true]);
        await expect(reading).rejects.toThrow("GET /api/v1/inbox: no answer in 0.05 s");
        if (part === "headers") {
          await turnsUntil("the server to observe the abort", () => serverSignal?.aborted === true);
          expect(serverSignal?.aborted).toBe(true);
        }
        expect(jest.getTimerCount()).toBe(0);
      } finally {
        fetch.mockRestore();
        jest.useRealTimers();
        pending.resolve(Response.json([]));
        await server.stop(true);
        await observer?.cancel().catch(() => undefined);
      }
    }
  );

  test("a POST preserves its payload and options and rejects at its deadline", async () => {
    const pending = Promise.withResolvers<Response>();
    const requested = Promise.withResolvers<unknown>();
    let serverSignal: AbortSignal | undefined;
    const server = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      async fetch(req) {
        serverSignal = req.signal;
        requested.resolve({
          authorization: req.headers.get("Authorization"),
          body: await req.json(),
          contentType: req.headers.get("Content-Type"),
          idempotencyKey: req.headers.get("Idempotency-Key"),
          method: req.method,
          path: new URL(req.url).pathname,
          proof: req.headers.get("X-Request-Proof"),
        });
        return pending.promise;
      },
    });
    jest.useFakeTimers();
    try {
      const reading = withRequestTimeout(50, () =>
        createComment(
          "SHAPE-1",
          { body: "a bounded write" },
          {
            actor: { id: "deadline-writer", kind: "session" },
            as: "agent",
            baseUrl: server.url.origin,
            headers: { "X-Request-Proof": "kept" },
            idempotencyKey: "deadline-comment",
            token: "deadline-post-token",
          }
        )
      );
      void reading.catch(() => undefined);
      expect(await requested.promise).toEqual({
        authorization: "Bearer deadline-post-token",
        body: { actor: { id: "deadline-writer", kind: "session" }, body: "a bounded write" },
        contentType: "application/json",
        idempotencyKey: "deadline-comment",
        method: "POST",
        path: "/api/v1/issues/SHAPE-1/comments",
        proof: "kept",
      });
      jest.advanceTimersByTime(50);
      await expect(reading).rejects.toThrow(
        "POST /api/v1/issues/SHAPE-1/comments: no answer in 0.05 s"
      );
      await turnsUntil(
        "the server to observe the POST abort",
        () => serverSignal?.aborted === true
      );
      expect(serverSignal?.aborted).toBe(true);
      expect(jest.getTimerCount()).toBe(0);
    } finally {
      pending.resolve(Response.json({}));
      jest.useRealTimers();
      await server.stop(true);
    }
  });

  test("a fast response returns normally and clears its deadline timer", async () => {
    const server = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      fetch: () => Response.json([]),
    });
    jest.useFakeTimers();
    try {
      await expect(
        withRequestTimeout(500, () => getInbox({ as: "agent", baseUrl: server.url.origin }))
      ).resolves.toEqual([]);
      expect(jest.getTimerCount()).toBe(0);
    } finally {
      jest.useRealTimers();
      await server.stop(true);
    }
  });

  test("an explicit signal keeps its own bound without a second deadline timer", async () => {
    const requested = Promise.withResolvers<void>();
    const pending = Promise.withResolvers<Response>();
    const server = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      fetch() {
        requested.resolve();
        return pending.promise;
      },
    });
    const controller = new AbortController();
    const reason = new Error("the caller ended its request");
    jest.useFakeTimers();
    try {
      const reading = withRequestTimeout(50, () =>
        getInbox({ as: "agent", baseUrl: server.url.origin, signal: controller.signal })
      );
      reading.catch(() => undefined);
      await requested.promise;
      expect(jest.getTimerCount()).toBe(0);
      jest.advanceTimersByTime(50);
      controller.abort(reason);
      await expect(reading).rejects.toBe(reason);
    } finally {
      controller.abort();
      pending.resolve(Response.json([]));
      jest.useRealTimers();
      await server.stop(true);
    }
  });

  test("each request in a multi-call helper gets a fresh deadline", async () => {
    const calls = Array.from({ length: 2 }, () =>
      Promise.withResolvers<ReadableStreamDefaultController<Uint8Array>>()
    );
    let next = 0;
    const server = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      fetch() {
        const call = calls[next++];
        if (call === undefined) return new Response("unexpected request", { status: 500 });
        return new Response(
          new ReadableStream<Uint8Array>({
            start(controller) {
              controller.enqueue(new TextEncoder().encode("["));
              call.resolve(controller);
            },
          })
        );
      },
    });
    jest.useFakeTimers();
    try {
      const options = { as: "agent", baseUrl: server.url.origin } as const;
      const reading = withRequestTimeout(50, async () => [
        await getInbox(options),
        await getInbox(options),
      ]);
      reading.catch(() => undefined);
      for (const call of calls) {
        const body = await call.promise;
        expect(jest.getTimerCount()).toBe(1);
        jest.advanceTimersByTime(49);
        body.enqueue(new TextEncoder().encode("]"));
        body.close();
      }
      expect(await reading).toEqual([[], []]);
      expect(jest.getTimerCount()).toBe(0);
    } finally {
      jest.useRealTimers();
      await server.stop(true);
    }
  });

  test("requests outside the timeout context acquire no deadline", async () => {
    const requested = Promise.withResolvers<ReadableStreamDefaultController<Uint8Array>>();
    const server = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      fetch() {
        return new Response(
          new ReadableStream<Uint8Array>({
            start(controller) {
              controller.enqueue(new TextEncoder().encode("["));
              requested.resolve(controller);
            },
          })
        );
      },
    });
    jest.useFakeTimers();
    try {
      await withRequestTimeout(50, async () => undefined);
      const reading = getInbox({ as: "agent", baseUrl: server.url.origin });
      const body = await requested.promise;
      expect(jest.getTimerCount()).toBe(0);
      body.enqueue(new TextEncoder().encode("]"));
      body.close();
      expect(await reading).toEqual([]);
    } finally {
      jest.useRealTimers();
      await server.stop(true);
    }
  });
});
