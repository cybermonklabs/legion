import { describe, expect, test } from "bun:test";

import {
  BROAD_RULES,
  broadRuleLines,
  type HiddenTab,
  isOwnersRead,
  issueOfOwnerAnswer,
  judgeHidden,
  judgeLists,
  judgeLive,
  judgePolls,
  judgeRequests,
  judgeSignIn,
  judgeSockets,
  LIST_FAMILIES,
  type LiveTab,
  listFamilyOf,
  listItems,
  type OwnerIssues,
  ownerIssueRead,
  ownerOfRead,
  type RequestsWindow,
  SIGNED_OUT_CLOCK_MS,
  TAB_WORK_GROUPS,
} from "../tab-work/bounds";
import { API_OPERATIONS } from "../tab-work/reads";
import type { EventReading } from "../tab-work/window";

// The bounds of each of the seven groups, each with a passing input, a breaking input and an
// UNKNOWN input, and the rule a window the test hook makes is judged by: the owner its event
// names (dispatch://INFRA-7690/comment/c9393127-de0b-4809-a514-d6658f0c908c).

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

  // The four rows of the hook-window rule, which the decision names.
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
  test("each list family's operation id is in the committed documents", () => {
    const ids = new Set(API_OPERATIONS.map((operation) => operation.operationId));
    const named = LIST_FAMILIES.flatMap((family) => family.operationIds);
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

  test("breach: no limit, and an answer of more than 200 items", () => {
    const verdict = judgeLists([
      { itemsAnswered: 1616, key: "GET /api/v1/agents", page: "agents" },
    ]);
    expect(verdict.breaches.map((item) => [item.why, item.count])).toEqual([
      ["a read of the roster with no limit", 1],
      ["the roster answered more than 200 items", 1616],
    ]);
  });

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

  // The run of the signed-out clock stops early at the cap or at its real-time bound, so that a
  // tab that asks without a pause cannot keep the measure from writing its verdict.

  test("a whole run: each settled tab's count is a breach of that count, as before", () => {
    const verdict = judgeSignIn({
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
