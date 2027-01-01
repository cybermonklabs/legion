import { afterAll, beforeAll, expect, test } from "bun:test";
import { join } from "node:path";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import {
  temporaryDirectories,
  temporaryDirectory,
} from "@legion/test-fixtures/temporary-directories";
import { z } from "zod";
import { accessMessage, type Scope, withheldSessionsText } from "../shared/contract";
import { accessUnavailable } from "./access";
import {
  caller,
  type HoldService,
  heldText,
  holdService,
  sharedTitle,
} from "./access-hold.fixture";
import { createHandler, defineRoute } from "./http";
import { accessOptions } from "./index";
import { openReadModel } from "./model";
import {
  holdIssueTimelineVisibility,
  restoreIssueTimelineVisibility,
  shownSessionLimit,
} from "./model/issue-timeline";
import { withSelection } from "./selection";
import { createSources } from "./sources";
import { type StoreTrace, transcriptEvidence } from "./surfaces/ask/evidence";
import { createQuery, runQuery } from "./surfaces/ask/query";
import { fixtureCut, fixtureQuery, fixtureSince } from "./surfaces/overview/claims-fixture";
import { workGroups } from "./surfaces/overview/work/contract";

const memory = memoryRoot({ need: 64 * 1024 * 1024 });
// The shared model lives for the whole file; `temp()` directories end with their test.
const modelDirectory = temporaryDirectory("activity-access-hold-model", { root: memory });
const temp = temporaryDirectories("activity-access-hold", { root: memory });

let service: HoldService;

beforeAll(async () => {
  service = await holdService(join(modelDirectory, "model.sqlite"));
});
afterAll(() => service.close());

async function call(path: string, query: Record<string, string>, body?: object) {
  const response = await service.handle(
    new Request(`http://localhost${path}?${new URLSearchParams(query)}`, {
      method: body ? "POST" : "GET",
      headers: { "Tailscale-User-Login": caller, "Content-Type": "application/json" },
      ...(body && { body: JSON.stringify(body) }),
    })
  );
  return { status: response.status, text: await response.text() };
}

const window = { from: fixtureQuery.from, to: fixtureQuery.to };
const windowMs = { from: Date.parse(window.from), to: Date.parse(window.to) };
type Target = {
  query: Record<string, string>;
  scope: Scope;
  issue: string;
  host: string;
  session: string;
  experiment?: string;
};
const demo = { issue: "DEMO-2", host: "alpha", session: "session-one" };
/** Scopes that include the held project DEMO. */
const held: Record<string, Target> = {
  root: { query: { root: "DEMO-1" }, scope: { kind: "roots", roots: ["DEMO-1"] }, ...demo },
  project: { query: { project: "DEMO" }, scope: { kind: "project", project: "DEMO" }, ...demo },
  all: { query: { scope: "all" }, scope: { kind: "all" }, ...demo },
  default: { query: {}, scope: { kind: "all" }, ...demo },
};
const heldExperiment: Target = {
  query: { experiment: "exp-held" },
  scope: { kind: "experiments", ids: ["exp-held"] },
  issue: "",
  experiment: "exp-held",
  host: "trial",
  session: "held-run",
};
/** Scopes without DEMO: another project, and an experiment whose session links to that project. */
const other: Target = {
  query: { project: "OTHER" },
  scope: { kind: "project", project: "OTHER" },
  issue: "OTHER-1",
  host: "gamma",
  session: "session-three",
};
const freeExperiment: Target = {
  query: { experiment: "exp-free" },
  scope: { kind: "experiments", ids: ["exp-free"] },
  issue: "",
  experiment: "exp-free",
  host: "trial",
  session: "free-run",
};

function cursor(fields: unknown[]) {
  return Buffer.from(JSON.stringify(fields)).toString("base64url");
}
const rowOf = (target: Target): Record<string, string> =>
  target.experiment ? { experimentId: target.experiment } : { issue: target.issue };
const sessionOf = (target: Target) => ({
  ...rowOf(target),
  host: target.host,
  session: target.session,
});

type Kind = "held" | "heldExperiment" | "other" | "freeExperiment";
type RouteCase = {
  path: string;
  /** The route's own parameters for a target, read once before the hold. */
  query: (target: Target) => Promise<Record<string, string>> | Record<string, string>;
  experiments?: true;
  /**
   * What the route answers by itself, by kind of target; 200 unless the fixture lacks the route's
   * data (a cursor position, a store read, a pull request of the other project).
   */
  answers?: Partial<Record<Kind, number>>;
};

async function json(path: string, query: Record<string, string>) {
  return JSON.parse((await call(path, { ...window, ...query })).text);
}

async function checkinCursor(target: Target) {
  const next = (await json("/api/overview/checkin", { ...target.query, since: fixtureSince }))
    .changes?.next;
  return typeof next === "string" ? next : "none";
}

/** A cursor after the first open-work row: a position the list holds. */
async function workCursor(target: Target) {
  const first = (await json("/api/overview/work", target.query)).issues?.rows?.[0];
  return cursor([
    service.generation(),
    "open-work",
    target.scope,
    windowMs.from,
    windowMs.to,
    fixtureCut.observedAt,
    Math.max(0, workGroups.indexOf(first?.group)),
    first?.key ?? "A-1",
  ]);
}

async function firstRole(target: Target) {
  const roles = await json("/api/timeline/roles", {
    ...target.query,
    ...rowOf(target),
    generation: service.generation(),
  });
  return String(roles.roles?.rows?.[0]?.role ?? "none");
}

const cases: RouteCase[] = [
  { path: "/api/overview", query: () => ({}), experiments: true },
  { path: "/api/overview/checkin", query: () => ({ since: fixtureSince }), experiments: true },
  {
    path: "/api/overview/checkin/page",
    query: async (target) => ({
      section: "changes",
      cursor: await checkinCursor(target),
      since: fixtureSince,
    }),
    experiments: true,
    // An experiment scope has no Check-in changes, so no cursor.
    answers: { heldExperiment: 400, freeExperiment: 400 },
  },
  { path: "/api/overview/work", query: () => ({}), experiments: true },
  {
    path: "/api/overview/work/page",
    query: async (target) => ({ cursor: await workCursor(target) }),
    experiments: true,
  },
  {
    path: "/api/overview/work/should-move/page",
    query: (target) => ({
      cursor: cursor([
        service.generation(),
        "should-move",
        target.scope,
        windowMs.from,
        windowMs.to,
        fixtureCut.observedAt,
        windowMs.from,
        0,
        0,
        "A-1",
      ]),
    }),
    experiments: true,
    // The fixture's issue scopes have no should-move row, so this cursor names no position.
    answers: { held: 400, other: 400 },
  },
  { path: "/api/pulls", query: () => ({}) },
  {
    path: "/api/pulls/detail",
    query: () => ({ repo: "example/overview", number: "11", generation: service.generation() }),
    // The pull request is credited to DEMO-3 only.
    answers: { other: 404 },
  },
  { path: "/api/timeline", query: () => ({}), experiments: true },
  { path: "/api/timeline/summary", query: () => ({}), experiments: true },
  {
    path: "/api/timeline/roles",
    query: (target) => ({ ...rowOf(target), generation: service.generation() }),
    experiments: true,
  },
  {
    path: "/api/timeline/sessions",
    query: async (target) => ({
      ...rowOf(target),
      role: await firstRole(target),
      generation: service.generation(),
    }),
    experiments: true,
  },
  {
    path: "/api/timeline/markers",
    query: (target) => ({ issue: target.issue, generation: service.generation() }),
  },
  {
    path: "/api/timeline/transcript",
    query: (target) => ({ ...sessionOf(target), generation: service.generation() }),
    experiments: true,
  },
  ...["/api/timeline/skills", "/api/timeline/skill-subagents"].map(
    (path): RouteCase => ({
      path,
      query: (target) => ({ ...sessionOf(target), generation: service.generation() }),
      experiments: true,
      // The fixture's store answers no Skills evidence read, so the route fails by itself.
      answers: { held: 500, heldExperiment: 500, other: 500, freeExperiment: 500 },
    })
  ),
  {
    path: "/api/timeline/workflow-skill-sessions",
    query: (target) => ({ issue: target.issue, generation: service.generation() }),
  },
  {
    path: "/api/ask/transcript",
    query: (target) => ({ host: target.host, session: target.session }),
    experiments: true,
  },
  { path: "/api/experiment", query: () => ({}), experiments: true },
];

const refusal = { error: { code: "access_denied", message: accessMessage } };
const shown = (text: string) => heldText.filter((part) => text.includes(part));

for (const route of cases)
  test(`a recorded hold refuses ${route.path} for each scope that includes the held project and serves the others`, async () => {
    const issueScopes = route.path !== "/api/experiment";
    const targets: (readonly [string, Kind, Target])[] = [
      ...(issueScopes
        ? Object.entries(held).map(([name, target]): [string, Kind, Target] => [
            name,
            "held",
            target,
          ])
        : []),
      ...(route.experiments
        ? [["held experiment", "heldExperiment", heldExperiment] as const]
        : []),
      ...(issueScopes ? [["other project", "other", other] as const] : []),
      ...(route.experiments
        ? [["other experiment", "freeExperiment", freeExperiment] as const]
        : []),
    ];
    const requests = await Promise.all(
      targets.map(async ([name, kind, target]) => ({
        name,
        kind,
        query: { ...window, ...target.query, ...(await route.query(target)) },
      }))
    );
    // Each request is read once before the hold, which fills any cache the route keeps.
    for (const { name, kind, query } of requests) {
      const { status, text } = await call(route.path, query);
      expect({ name, status }).toEqual({ name, status: route.answers?.[kind] ?? 200 });
      if (name === "root" && status === 200) expect(shown(text)).toContain("DEMO-");
    }
    holdIssueTimelineVisibility(service.db, service.generation(), ["DEMO"]);
    try {
      for (const { name, kind, query } of requests) {
        const { status, text } = await call(route.path, query);
        if (kind === "held" || kind === "heldExperiment")
          expect({ name, status, body: JSON.parse(text) }).toEqual({
            name,
            status: 403,
            body: refusal,
          });
        else {
          expect({ name, status }).toEqual({ name, status: route.answers?.[kind] ?? 200 });
          expect({ name, shown: shown(text) }).toEqual({ name, shown: [] });
        }
      }
    } finally {
      restoreIssueTimelineVisibility(service.db, ["DEMO"]);
    }
  });

test("Check-in under a hold leaves out DEMO-2's saved Dispatch comment text", async () => {
  const query = { ...window, root: "DEMO-1", since: fixtureSince };
  const before = await call("/api/overview/checkin", query);
  expect(shown(before.text)).toEqual(expect.arrayContaining(heldText.slice(1, 4)));
  holdIssueTimelineVisibility(service.db, service.generation(), ["DEMO"]);
  try {
    const after = await call("/api/overview/checkin", query);
    expect({ status: after.status, shown: shown(after.text) }).toEqual({ status: 403, shown: [] });
  } finally {
    restoreIssueTimelineVisibility(service.db, ["DEMO"]);
  }
});

/**
 * Reads the issue that pull request 11 was credited to when it merged, in the Check-in of OTHER,
 * before and after a hold of DEMO. Pull request 11 is credited to DEMO-3 when it merges; here it is
 * also credited to OTHER-1, so the Check-in of OTHER lists it. `creditAtMerge` replaces DEMO-3 as
 * the issue it was credited to when it merged.
 */
async function otherCheckinCredits(creditAtMerge: string) {
  const pull = "repo = 'example/overview' AND number = 11";
  const credit = service.db
    .query<Record<string, string | number | null>, []>(`SELECT * FROM pulls_credit WHERE ${pull}`)
    .get();
  if (!credit) throw new Error("The fixture credits no issue with pull request 11.");
  // Moves the credit of pull request 11 from the second issue to the first.
  const moveCredit = service.db.query(
    `UPDATE checkin_dispatch SET credit = ?
     WHERE kind = 'issue.pull_request_attribution_changed' AND credit = ? AND ${pull}`
  );
  const shared = { ...credit, issue_key: "OTHER-1", project: "OTHER" };
  service.db
    .query(
      `INSERT INTO pulls_credit (${Object.keys(shared).join(", ")})
       VALUES (${Object.keys(shared)
         .map(() => "?")
         .join(", ")})`
    )
    .run(...Object.values(shared));
  const query = { ...window, project: "OTHER", since: fixtureSince };
  const merge = (text: string) => {
    const found: unknown[] = [];
    JSON.parse(text, (_key, value) => {
      if (
        value?.repository === "example/overview" &&
        value.number === 11 &&
        "creditAtMerge" in value
      )
        found.push(value.creditAtMerge);
      return value;
    });
    return found;
  };
  try {
    if (creditAtMerge !== "DEMO-3" && moveCredit.run(creditAtMerge, "DEMO-3").changes === 0)
      throw new Error("The fixture records no credit of pull request 11 to DEMO-3.");
    const before = await call("/api/overview/checkin", query);
    holdIssueTimelineVisibility(service.db, service.generation(), ["DEMO"]);
    const after = await call("/api/overview/checkin", query);
    return {
      before: { status: before.status, credits: merge(before.text) },
      after: { status: after.status, credits: merge(after.text), text: after.text },
    };
  } finally {
    restoreIssueTimelineVisibility(service.db, ["DEMO"]);
    if (creditAtMerge !== "DEMO-3") moveCredit.run("DEMO-3", creditAtMerge);
    service.db.run(`DELETE FROM pulls_credit WHERE ${pull} AND issue_key = 'OTHER-1'`);
  }
}

// Fails if Check-in of a project that no hold covers names a held project's issue as the issue a
// merge was credited to.
test("Check-in of another project names no held project's issue as a merge's credit", async () => {
  const { before, after } = await otherCheckinCredits("DEMO-3");
  expect(before).toEqual({ status: 200, credits: ["DEMO-3"] });
  // The merge stays in the Check-in of OTHER, without the held issue.
  expect({ status: after.status, credits: after.credits, shown: shown(after.text) }).toEqual({
    status: 200,
    credits: [null],
    shown: [],
  });
});

// Fails if Check-in names an issue that has no snapshot, and so no known project, as the issue a
// merge was credited to while a hold is recorded.
test("Check-in names no issue of an unknown project as a merge's credit while a hold is recorded", async () => {
  const { before, after } = await otherCheckinCredits("GHOST-1");
  expect(before).toEqual({ status: 200, credits: ["GHOST-1"] });
  expect({
    status: after.status,
    credits: after.credits,
    named: after.text.includes("GHOST-1"),
  }).toEqual({ status: 200, credits: [null], named: false });
});

type WorkIssues = {
  rows: { key: string; prerequisites: { key: string }[]; withheldPrerequisites: unknown }[];
};
const prerequisitesOf = ({ rows }: WorkIssues) =>
  Object.fromEntries(
    rows.map(({ key, prerequisites, withheldPrerequisites }) => [
      key,
      { named: prerequisites.map((item) => item.key), withheld: withheldPrerequisites },
    ])
  );
const withheld = { count: 1, reason: "access_withdrawn" };

/**
 * Reads the open work of OTHER from Work, Overview and the Work page after OTHER-1, before and
 * after a hold of DEMO. OTHER-1 waits on OTHER-2, which waits on DEMO-6; `blocker` replaces DEMO-6
 * as the issue OTHER-2 waits on.
 */
async function otherOpenWork(blocker: string) {
  const query = { ...window, project: "OTHER" };
  const after = cursor([
    service.generation(),
    "open-work",
    { kind: "project", project: "OTHER" },
    windowMs.from,
    windowMs.to,
    fixtureCut.observedAt,
    workGroups.indexOf("blocked"),
    "OTHER-1",
  ]);
  const moveBlocker = service.db.query(
    "UPDATE overview_work_edge SET blocker = ? WHERE issue_key = 'OTHER-2' AND blocker = ?"
  );
  const read = async () => {
    const [work, overview, page] = await Promise.all([
      call("/api/overview/work", query),
      call("/api/overview", query),
      call("/api/overview/work/page", { ...query, cursor: after }),
    ]);
    const first = JSON.parse(work.text);
    return {
      status: [work.status, overview.status, page.status],
      work: prerequisitesOf(first.issues),
      chain: first.prerequisiteChain.map(({ key }: { key: string }) => key),
      chainWithheld: first.prerequisiteChainWithheld,
      overview: prerequisitesOf(JSON.parse(overview.text).work.issues),
      page: prerequisitesOf(JSON.parse(page.text).issues),
      named: [work, overview, page].map(({ text }) => text.includes(blocker)),
      shown: [work, overview, page].flatMap(({ text }) => shown(text)),
    };
  };
  try {
    if (blocker !== "DEMO-6" && moveBlocker.run(blocker, "DEMO-6").changes === 0)
      throw new Error("The fixture records no link from OTHER-2 to DEMO-6.");
    const before = await read();
    holdIssueTimelineVisibility(service.db, service.generation(), ["DEMO"]);
    return { before, after: await read() };
  } finally {
    restoreIssueTimelineVisibility(service.db, ["DEMO"]);
    if (blocker !== "DEMO-6") moveBlocker.run("DEMO-6", blocker);
  }
}

// Fails if Work, Overview or the Work page of a project that no hold covers names a withdrawn
// issue as a prerequisite, or leaves it out without counting it.
for (const [blocker, kind] of [
  ["DEMO-6", "a held project's issue"],
  ["GHOST-7", "an issue of no known project"],
] as const)
  test(`open work of another project withholds ${kind} as a prerequisite and counts it`, async () => {
    const { before, after } = await otherOpenWork(blocker);
    const open = { "OTHER-1": { named: ["OTHER-2"], withheld: null } };
    expect(before).toMatchObject({
      status: [200, 200, 200],
      work: { ...open, "OTHER-2": { named: [blocker], withheld: null } },
      chain: ["OTHER-1", "OTHER-2", blocker],
      chainWithheld: null,
      page: { "OTHER-2": { named: [blocker], withheld: null } },
      named: [true, true, true],
    });
    const held = { ...open, "OTHER-2": { named: [], withheld } };
    expect(after).toEqual({
      status: [200, 200, 200],
      work: held,
      chain: ["OTHER-1", "OTHER-2"],
      chainWithheld: withheld,
      overview: held,
      page: { "OTHER-2": { named: [], withheld } },
      named: [false, false, false],
      shown: [],
    });
  });

/**
 * Reads what an open pull request waits on in the Check-in of OTHER, before and after a hold of
 * DEMO. Pull request 12 is also credited to OTHER-2 here, so the Check-in of OTHER lists it, and
 * OTHER-2 waits on DEMO-6; `blockers` are further open prerequisites of OTHER-2.
 */
async function otherCheckinWaits(blockers: readonly string[] = []) {
  const pull = "repo = 'example/overview' AND number = 12";
  const credit = service.db
    .query<Record<string, string | number | null>, []>(`SELECT * FROM pulls_credit WHERE ${pull}`)
    .get();
  if (!credit) throw new Error("The fixture credits no issue with pull request 12.");
  const shared = { ...credit, issue_key: "OTHER-2", project: "OTHER" };
  service.db
    .query(
      `INSERT INTO pulls_credit (${Object.keys(shared).join(", ")})
       VALUES (${Object.keys(shared)
         .map(() => "?")
         .join(", ")})`
    )
    .run(...Object.values(shared));
  const addBlocker = service.db.query(
    `INSERT INTO overview_work_edge (issue_key, at, event_id, observed_at, blocker)
     SELECT issue_key, at, event_id, observed_at, ? FROM overview_work_edge
     WHERE issue_key = 'OTHER-2' AND blocker = 'DEMO-6'`
  );
  const query = { ...window, project: "OTHER", since: fixtureSince };
  const waits = (text: string) => {
    const found: string[] = [];
    JSON.parse(text, (_key, value) => {
      if (typeof value === "string" && value.includes(" waits on ")) found.push(value);
      return value;
    });
    return found;
  };
  try {
    for (const blocker of blockers)
      if (addBlocker.run(blocker).changes === 0)
        throw new Error("The fixture records no link from OTHER-2 to DEMO-6.");
    const before = await call("/api/overview/checkin", query);
    holdIssueTimelineVisibility(service.db, service.generation(), ["DEMO"]);
    const after = await call("/api/overview/checkin", query);
    return {
      before: { status: before.status, waits: waits(before.text) },
      after: { status: after.status, waits: waits(after.text), shown: shown(after.text) },
    };
  } finally {
    restoreIssueTimelineVisibility(service.db, ["DEMO"]);
    service.db.run(`DELETE FROM pulls_credit WHERE ${pull} AND issue_key = 'OTHER-2'`);
    service.db
      .query(
        `DELETE FROM overview_work_edge
         WHERE issue_key = 'OTHER-2' AND blocker IN (SELECT value FROM json_each(?))`
      )
      .run(JSON.stringify(blockers));
  }
}

// Fails if Check-in of a project that no hold covers names a held project's issue as the open
// prerequisite a pull request waits on, or drops the wait.
test("Check-in of another project withholds a held project's issue as an open prerequisite", async () => {
  expect(await otherCheckinWaits()).toEqual({
    before: { status: 200, waits: ["OTHER-2 waits on DEMO-6"] },
    after: {
      status: 200,
      waits: ["OTHER-2 waits on a prerequisite withheld because access to a project was withdrawn"],
      shown: [],
    },
  });
});

// Fails if Check-in counts a withheld issue among the further open prerequisites a pull request
// waits on without saying that it is withheld and why. OTHER-2 waits on DEMO-1, DEMO-6 and OTHER-1;
// the label names the first and counts the other two, of which DEMO-6 is withheld.
test("Check-in of another project says how many of the further open prerequisites it counts are withheld", async () => {
  const withdrawn = "withheld because access to a project was withdrawn";
  expect(await otherCheckinWaits(["DEMO-1", "OTHER-1"])).toEqual({
    before: { status: 200, waits: ["OTHER-2 waits on DEMO-1 and 2 more open prerequisites"] },
    after: {
      status: 200,
      waits: [
        `OTHER-2 waits on a prerequisite ${withdrawn} and 2 more open prerequisites, 1 of them ${withdrawn}`,
      ],
      shown: [],
    },
  });
});

type Answer = { status: number; text: string };
const body = ({ text }: Answer) => JSON.parse(text);
const byKey = <T extends Record<string, unknown>>(rows: T[], field: keyof T, value: unknown) =>
  rows.find((row) => row[field] === value);

// Fails if a session linked to a held project and to another project keeps its title or its
// transcript in a scope of the other project, or if a count that includes it does not say that
// it is withheld and why.
for (const [name, query] of [
  ["project OTHER", { project: "OTHER" }],
  ["root OTHER-1", { root: "OTHER-1" }],
] as const)
  test(`a session linked to a held project has its title and transcript withheld in the scope ${name}, and its counts say so`, async () => {
    const scope = { ...window, ...query };
    const generation = service.generation();
    const shared = { issue: "OTHER-1", host: "gamma", session: "shared-run" };
    const read = async () => {
      const answers = await Promise.all([
        call("/api/timeline", scope),
        call("/api/timeline/roles", { ...scope, issue: "OTHER-1", generation }),
        call("/api/timeline/sessions", {
          ...scope,
          issue: "OTHER-1",
          role: "reviewer",
          generation,
        }),
        call("/api/timeline/summary", scope),
        call("/api/timeline/transcript", { ...scope, ...shared, generation }),
        call("/api/ask/transcript", { ...scope, host: shared.host, session: shared.session }),
      ]);
      const [timeline, roles, sessions, summary, transcript, askTranscript] = answers as [
        Answer,
        Answer,
        Answer,
        Answer,
        Answer,
        Answer,
      ];
      const row = byKey(body(timeline).issues.rows, "key", "OTHER-1");
      const role = byKey(body(roles).roles.rows, "role", "reviewer");
      const session = byKey(body(sessions).sessions.rows, "sessionId", "shared-run");
      return {
        status: [timeline, roles, sessions, summary].map(({ status }) => status),
        // How many sessions each count includes, and how many of them it says are withheld.
        sessions: { issue: row?.sessions, total: body(summary).totals.sessions },
        counts: {
          issue: row?.withheldSessions ?? null,
          role: role?.withheldSessions ?? null,
          total: body(summary).totals.withheldSessions ?? null,
        },
        session: { title: session?.title, withheld: session?.withheldSessions ?? null },
        transcripts: [transcript, askTranscript].map((answer) => ({
          status: answer.status,
          code: answer.status === 200 ? null : body(answer).error.code,
        })),
        named: answers.some(({ text }) => text.includes(sharedTitle)),
      };
    };
    const before = await read();
    holdIssueTimelineVisibility(service.db, service.generation(), ["DEMO"]);
    try {
      const after = await read();
      // Each count includes the shared session, and says that one session is withheld: the
      // prepared issue row of OTHER-1 and the total of each scope include all three of OTHER-1's
      // sessions.
      expect(before).toEqual({
        status: [200, 200, 200, 200],
        sessions: { issue: 3, total: 3 },
        counts: { issue: null, role: null, total: null },
        session: { title: sharedTitle, withheld: null },
        transcripts: [
          { status: 200, code: null },
          { status: 200, code: null },
        ],
        named: true,
      });
      expect(after).toEqual({
        status: [200, 200, 200, 200],
        sessions: { issue: 3, total: 3 },
        counts: { issue: withheld, role: withheld, total: withheld },
        session: { title: null, withheld },
        transcripts: [
          { status: 403, code: "transcript_withheld" },
          { status: 403, code: "transcript_withheld" },
        ],
        named: false,
      });
    } finally {
      restoreIssueTimelineVisibility(service.db, ["DEMO"]);
    }
  });

// Fails if a route reads the store for the transcript, the Skills or the subagents of a session
// whose transcript a hold withholds: each route refuses before its read, not only after it.
test("no route reads the store for a session whose transcript a hold withholds", async () => {
  const scope = { ...window, project: "OTHER" };
  const shared = { issue: "OTHER-1", host: "gamma", session: "shared-run" };
  const read = async () => {
    const generation = service.generation();
    const answers: Record<string, { code: string | null; reads: number }> = {};
    for (const [path, query] of [
      ["/api/timeline/transcript", { ...shared, generation }],
      ["/api/timeline/skills", { ...shared, generation }],
      ["/api/timeline/skill-subagents", { ...shared, generation }],
      ["/api/ask/transcript", { host: shared.host, session: shared.session }],
    ] as const) {
      const reads = service.storeReads.length;
      const answer = await call(path, { ...scope, ...query });
      answers[path] = {
        code: answer.status === 403 ? body(answer).error.code : null,
        reads: service.storeReads.length - reads,
      };
    }
    return answers;
  };
  const before = await read();
  holdIssueTimelineVisibility(service.db, service.generation(), ["DEMO"]);
  try {
    const after = await read();
    // Without the hold, each route reads the store for this session. The store answers no rows,
    // so the Skills routes fail after their first read; the read is what this test counts.
    expect(
      Object.entries(before).map(([path, { code, reads }]) => [path, code, reads > 0])
    ).toEqual(Object.keys(before).map((path) => [path, null, true]));
    expect(after).toEqual(
      Object.fromEntries(
        Object.keys(before).map((path) => [path, { code: "transcript_withheld", reads: 0 }])
      )
    );
  } finally {
    restoreIssueTimelineVisibility(service.db, ["DEMO"]);
  }
});

/**
 * Each route's answer for the shared session in the project OTHER and whether a hold landed. With
 * `holdDuringRead`, a hold of DEMO is recorded as the route's first store read starts.
 */
async function answersWithHoldDuringRead(
  routes: readonly (readonly [string, () => Record<string, string>])[],
  holdDuringRead: boolean
) {
  const scope = { ...window, project: "OTHER" };
  const answers: Record<string, { status: number; code: string | null; held: boolean }> = {};
  for (const [path, query] of routes) {
    let held = false;
    service.duringStoreRead(() => {
      if (!holdDuringRead || held) return;
      held = true;
      holdIssueTimelineVisibility(service.db, service.generation(), ["DEMO"]);
    });
    try {
      const answer = await call(path, { ...scope, ...query() });
      const code = answer.status === 200 ? null : body(answer).error.code;
      answers[path] = { status: answer.status, code, held };
    } finally {
      service.duringStoreRead(undefined);
      if (held) restoreIssueTimelineVisibility(service.db, ["DEMO"]);
    }
  }
  return answers;
}
const sharedSession = { issue: "OTHER-1", host: "gamma", session: "shared-run" };
const withheldAnswer = { status: 403, code: "transcript_withheld", held: true };

// Fails if the Timeline or Ask transcript route serves the transcript of a session that a hold
// recorded during the route's store read withholds: each route checks again after its read.
test("a hold recorded while a transcript is read withholds that transcript", async () => {
  const routes = [
    ["/api/timeline/transcript", () => ({ ...sharedSession, generation: service.generation() })],
    ["/api/ask/transcript", () => ({ host: sharedSession.host, session: sharedSession.session })],
  ] as const;
  const paths = routes.map(([path]) => path);
  // Without a hold each route serves the transcript; the hold lands only once a read started.
  expect(await answersWithHoldDuringRead(routes, false)).toEqual(
    Object.fromEntries(paths.map((path) => [path, { status: 200, code: null, held: false }]))
  );
  expect(await answersWithHoldDuringRead(routes, true)).toEqual(
    Object.fromEntries(paths.map((path) => [path, withheldAnswer]))
  );
});

// Fails if the Timeline Skills or subagents route answers for a session that a hold recorded during
// the route's store read withholds, with what it read or with an error about it: each route checks
// again once its read ends.
test("a hold recorded while a session's Skills or subagents are read withholds them", async () => {
  const query = () => ({ ...sharedSession, generation: service.generation() });
  const routes = [
    ["/api/timeline/skills", query],
    ["/api/timeline/skill-subagents", query],
  ] as const;
  const paths = routes.map(([path]) => path);
  // The fixture's store answers no Skills evidence, so without a hold each route reads the store
  // and then fails by itself.
  expect(await answersWithHoldDuringRead(routes, false)).toEqual(
    Object.fromEntries(
      paths.map((path) => [path, { status: 500, code: "internal_error", held: false }])
    )
  );
  expect(await answersWithHoldDuringRead(routes, true)).toEqual(
    Object.fromEntries(paths.map((path) => [path, withheldAnswer]))
  );
});

// Fails if the Experiment list, or the page of an experiment that a hold does not refuse, counts a
// withheld session without saying so. The session of exp-held links to DEMO-2; while a hold is
// recorded, the session of exp-free also links to an issue of no known project.
test("the Experiment list and page say how many of the sessions they count are withheld", async () => {
  const ghost = "issue_key = 'GHOST-9' AND session_id = 'free-run'";
  const read = async () => {
    const [list, page, heldPage] = await Promise.all([
      call("/api/experiment/list", window),
      call("/api/experiment", { ...window, experiment: "exp-free" }),
      call("/api/experiment", { ...window, experiment: "exp-held" }),
    ]);
    const role = byKey(body(page).roles, "role", "worker");
    return {
      list: Object.fromEntries(
        body(list).items.map(
          (item: { experiment: string; sessions: number; sessions_withheld?: unknown }) => [
            item.experiment,
            [item.sessions, item.sessions_withheld ?? null],
          ]
        )
      ),
      status: [page.status, heldPage.status],
      role: [role?.sessions, role?.withheldSessions ?? null],
      total: [body(page).total.sessions, body(page).total.withheldSessions ?? null],
    };
  };
  const before = await read();
  service.db.run(
    `INSERT INTO memberships (issue_key, host, session_id, title, role, started_at, ended_at, evidence)
     SELECT 'GHOST-9', host, session_id, title, role, started_at, ended_at, evidence
     FROM memberships WHERE session_id = 'free-run'`
  );
  holdIssueTimelineVisibility(service.db, service.generation(), ["DEMO"]);
  try {
    const after = await read();
    expect({ before, after }).toEqual({
      before: {
        list: { "exp-free": [1, null], "exp-held": [1, null] },
        status: [200, 200],
        role: [1, null],
        total: [1, null],
      },
      after: {
        list: { "exp-free": [1, withheld], "exp-held": [1, withheld] },
        status: [200, 403],
        role: [1, withheld],
        total: [1, withheld],
      },
    });
  } finally {
    restoreIssueTimelineVisibility(service.db, ["DEMO"]);
    service.db.run(`DELETE FROM memberships WHERE ${ghost}`);
  }
});

// Fails if the Overview counts a withheld session in its session count without saying so. In the
// project OTHER the shared session links to DEMO-2; while a hold is recorded, the session of
// exp-free also links to an issue of no known project.
test("the Overview says how many of the sessions it counts are withheld", async () => {
  const ghost = "issue_key = 'GHOST-9' AND session_id = 'free-run'";
  const read = async () => {
    const answers = await Promise.all([
      call("/api/overview", { ...window, project: "OTHER" }),
      call("/api/overview", { ...window, experiment: "exp-free" }),
    ]);
    return answers.map((answer) => {
      const { linkedSessions, withheldSessions } = body(answer).activity;
      return [answer.status, linkedSessions, withheldSessions ?? null];
    });
  };
  const before = await read();
  service.db.run(
    `INSERT INTO memberships (issue_key, host, session_id, title, role, started_at, ended_at, evidence)
     SELECT 'GHOST-9', host, session_id, title, role, started_at, ended_at, evidence
     FROM memberships WHERE session_id = 'free-run'`
  );
  holdIssueTimelineVisibility(service.db, service.generation(), ["DEMO"]);
  try {
    const after = await read();
    expect({ before, after }).toEqual({
      before: [
        [200, 3, null],
        [200, 1, null],
      ],
      after: [
        [200, 3, { count: 2, reason: "access_withdrawn" }],
        [200, 1, withheld],
      ],
    });
  } finally {
    restoreIssueTimelineVisibility(service.db, ["DEMO"]);
    service.db.run(`DELETE FROM memberships WHERE ${ghost}`);
  }
});

// Fails if the OpenAPI document leaves out the 403 of a route that a hold refuses, lists it for a
// route that serves no project rows, or leaves out `transcript_withheld` on a route that refuses a
// withheld session's transcript (or names it on any other route).
test("the OpenAPI document lists a 403 for each route that a hold refuses, and for no route without project rows", async () => {
  const { paths } = JSON.parse((await call("/api/openapi.json", {})).text) as {
    paths: Record<
      string,
      Record<string, { responses: Record<string, { description: string } | undefined> }>
    >;
  };
  const lists403 = (path: string, method = "get") =>
    paths[path]?.[method]?.responses[403] !== undefined;
  const refused = [...cases.map(({ path }) => path), "/api/ask"];
  expect(refused.filter((path) => !lists403(path, path === "/api/ask" ? "post" : "get"))).toEqual(
    []
  );
  const withoutRows = ["/api/preview", "/api/experiment/list", "/api/change-effect/cases"];
  expect(withoutRows.filter((path) => !paths[path]?.get)).toEqual([]);
  expect(withoutRows.filter((path) => lists403(path))).toEqual([]);
  const namesWithheld = Object.entries(paths)
    .filter(([, methods]) =>
      Object.values(methods).some(({ responses }) =>
        responses[403]?.description.includes("transcript_withheld")
      )
    )
    .map(([path]) => path)
    .sort();
  expect(namesWithheld).toEqual([
    "/api/ask/transcript",
    "/api/timeline/skill-subagents",
    "/api/timeline/skills",
    "/api/timeline/transcript",
  ]);
  expect(paths["/api/timeline/transcript"]?.get?.responses[403]?.description).toContain(
    "access_denied"
  );
});

test("a fresh Ask in a scope that includes a held project is refused before any job starts", async () => {
  const body = { question: "How many issues are in scope?" };
  const started: string[] = [];
  holdIssueTimelineVisibility(service.db, service.generation(), ["DEMO"]);
  try {
    for (const [name, target] of Object.entries({ ...held, heldExperiment })) {
      const { status, text } = await call("/api/ask", target.query, body);
      expect({ name, status, body: JSON.parse(text) }).toEqual({
        name,
        status: 403,
        body: refusal,
      });
    }
    expect(service.spawned).toEqual([]);
    for (const [name, target] of Object.entries({ other, freeExperiment })) {
      const { status, text } = await call("/api/ask", target.query, body);
      expect({ name, status, state: JSON.parse(text).status }).toEqual({
        name,
        status: 200,
        state: "planning",
      });
      started.push(JSON.parse(text).id);
    }
    expect(service.spawned).toEqual(["ask", "ask"]);
  } finally {
    restoreIssueTimelineVisibility(service.db, ["DEMO"]);
    // The fixture's child never answers, so the questions stay open until they are cancelled.
    for (const id of started) await call("/api/ask/cancel", { id }, {});
  }
});

/** Starts an Ask question in the window and the scope `query`, and returns its job ID. */
async function startAsk(query: Record<string, string>, body: object) {
  const started = await call("/api/ask", { ...window, ...query }, body);
  expect({ status: started.status, text: started.text }).toMatchObject({ status: 200 });
  return JSON.parse(started.text).id as string;
}

/** Reads an Ask job until it ends or a read of it is refused, and returns the last status read. */
async function settleAsk(id: string) {
  // The child and the main routes pass messages in microtasks, so the job ends within them.
  for (let attempt = 0; attempt < 2_000; attempt++) {
    const answer = await call("/api/ask/status", { id });
    const job = JSON.parse(answer.text);
    if (answer.status !== 200 || job.status === "complete" || job.status === "failed")
      return { status: answer.status, job, text: answer.text };
    await Promise.resolve();
  }
  throw new Error(`The Ask job ${id} did not end.`);
}

/** Asks a question in the scope `query` and returns its complete answer's job ID and text. */
async function savedAnswer(query: Record<string, string>, question: string) {
  const id = await startAsk(query, { question });
  const answer = await settleAsk(id);
  expect(answer).toMatchObject({ status: 200, job: { status: "complete" } });
  return { id, text: z.string().parse(answer.job.answer.text) };
}

/** The status and error code of a read of a saved Ask answer's status. */
async function savedStatus(id: string) {
  const response = await call("/api/ask/status", { id });
  return { status: response.status, code: JSON.parse(response.text).error?.code ?? null };
}

const servedRead = { status: 200, code: null };
const staleRead = { status: 409, code: "stale_generation" };

// Fails if an experiment question that the Ask child answers over this model still ends with its
// answer once a hold that covers its scope is recorded while the child answers: the main process
// checks the recorded holds when the answer arrives. The same question without the hold ends with
// the child's answer, so the child really reads and answers.
test("an experiment question that a hold covers while the Ask child answers it ends with access_denied", async () => {
  const body = { question: "How many sessions ran?" };
  const query = { ...window, experiment: "exp-free" };
  try {
    service.answerAsk(runQuery);
    const free = await settleAsk(await startAsk(query, body));
    expect(free).toMatchObject({
      status: 200,
      job: {
        status: "complete",
        answer: {
          kind: "verified",
          receipt: { scope: { kind: "experiments", ids: ["exp-free"] } },
          text: expect.stringContaining("1 session"),
        },
      },
    });
    const answered = Promise.withResolvers<void>();
    const release = Promise.withResolvers<void>();
    service.answerAsk(async (run) => {
      const result = await runQuery(run);
      answered.resolve();
      await release.promise;
      return result;
    });
    const id = await startAsk(query, body);
    await answered.promise;
    holdIssueTimelineVisibility(service.db, service.generation(), ["OTHER"]);
    release.resolve();
    const ended = await settleAsk(id);
    expect(ended).toMatchObject({
      status: 200,
      job: { status: "failed", error: { code: "access_denied" } },
    });
    expect(ended.job.answer).toBeUndefined();
  } finally {
    service.answerAsk(undefined);
    restoreIssueTimelineVisibility(service.db, ["OTHER"]);
  }
});

const holdDemo = () => holdIssueTimelineVisibility(service.db, service.generation(), ["DEMO"]);

/** Records the DEMO hold as the next store read starts, once. */
function holdDuringStoreRead() {
  const state = { landed: false };
  service.duringStoreRead(() => {
    if (state.landed) return;
    state.landed = true;
    holdDemo();
  });
  return state;
}

/**
 * Ask with a stand-in model that plans an exploratory read and writes `sql`; its answer lists the
 * rows, and `onRows` runs as the model is given them.
 */
function exploreWith(sql: string, onRows?: () => void) {
  return createQuery({
    complete: async (system, input) => {
      const payload = JSON.parse(input) as { rows?: unknown };
      if (Array.isArray(payload.rows)) {
        onRows?.();
        return { text: `Rows: ${JSON.stringify(payload.rows)}` };
      }
      return /sql/i.test(system) ? { reports: "other", sql } : { read: "explore" };
    },
  });
}
const exploratory = {
  question: "List the linked sessions with their titles.",
  mode: "exploratory",
};
const titlesWithPulls =
  "SELECT l.issue_key, l.host, l.session_id, l.title, count(p.number) AS pulls FROM session_links l LEFT JOIN pull_request_events p ON p.issue_key = l.issue_key GROUP BY l.issue_key, l.host, l.session_id, l.title ORDER BY l.session_id";

const freeTitle = "Free run title";
const freeRun = { experiment: "exp-free" };
const freeRunQuestion = { question: "What did session free-run do?" };
/** Links the session of exp-free also to an issue of no known project, which withholds it while
 * any hold is recorded; returns the clean-up. */
function linkFreeRunToGhost() {
  service.db.run(
    `INSERT INTO memberships (issue_key, host, session_id, title, role, started_at, ended_at, evidence)
     SELECT 'GHOST-9', host, session_id, title, role, started_at, ended_at, evidence
     FROM memberships WHERE session_id = 'free-run'`
  );
  return () =>
    service.db.run(
      "DELETE FROM memberships WHERE issue_key = 'GHOST-9' AND session_id = 'free-run'"
    );
}

// Fails if status, cancel or a follow-up still serves a saved Ask answer that names a session's
// title once a hold withholds that session, in a scope that no hold covers. The answer was built
// before the hold, so the main process checks the sessions it shows on each read of it. A count
// saved while the hold is recorded already counts that session as withheld and names no other, so
// it is still served; the first answer is served again after a release.
test("a saved Ask answer that names a session is refused in a scope without the hold once a hold withholds that session", async () => {
  const unlink = linkFreeRunToGhost();
  try {
    service.answerAsk(runQuery);
    const named = await startAsk(freeRun, freeRunQuestion);
    const before = await settleAsk(named);
    expect(before).toMatchObject({ status: 200, job: { status: "complete" } });
    expect(before.text).toContain(freeTitle);
    holdDemo();
    const counted = await startAsk(freeRun, { question: "How many sessions ran?" });
    expect(await settleAsk(counted)).toMatchObject({ status: 200, job: { status: "complete" } });
    const reads = [
      await call("/api/ask/status", { id: named }),
      await call("/api/ask/cancel", { id: named }, {}),
      await call(
        "/api/ask",
        { ...window, ...freeRun },
        { question: "Show the transcript.", previous: named }
      ),
    ];
    for (const read of reads) {
      expect({ status: read.status, code: JSON.parse(read.text).error?.code }).toEqual({
        status: 409,
        code: "stale_generation",
      });
      expect(read.text).not.toContain(freeTitle);
    }
    expect(await settleAsk(counted)).toMatchObject({ status: 200, job: { status: "complete" } });
    restoreIssueTimelineVisibility(service.db, ["DEMO"]);
    expect(await settleAsk(named)).toMatchObject({ status: 200, job: { status: "complete" } });
  } finally {
    service.answerAsk(undefined);
    restoreIssueTimelineVisibility(service.db, ["DEMO"]);
    unlink();
  }
});

// Fails if an Ask answer that names a session's title still ends complete when a hold that
// withholds the session is recorded while the answer reads the store, after it read the title: the
// main process checks the sessions the answer shows when the answer arrives.
test("an Ask answer that names a session ends stale when a hold withholds that session while it reads", async () => {
  const unlink = linkFreeRunToGhost();
  const landed = holdDuringStoreRead();
  try {
    service.answerAsk(runQuery);
    const ended = await settleAsk(await startAsk(freeRun, freeRunQuestion));
    expect(landed.landed).toBe(true);
    expect(ended).toMatchObject({
      status: 200,
      job: { status: "failed", error: { code: "stale_generation" } },
    });
    expect(ended.text).not.toContain(freeTitle);
  } finally {
    service.duringStoreRead(undefined);
    service.answerAsk(undefined);
    restoreIssueTimelineVisibility(service.db, ["DEMO"]);
    unlink();
  }
});

const titlesWithEvents =
  "SELECT l.issue_key, l.host, l.session_id, l.title, (SELECT count(*) FROM issue_events e WHERE e.issue_key = l.issue_key) AS events FROM session_links l ORDER BY l.session_id";

/**
 * Moves OTHER-2 to the project MOVED, with the store's witness for MOVED, so that a saved answer
 * that read the issue events of OTHER needs a replay of its evidence; returns the move back.
 */
function moveOther2() {
  service.db.run("UPDATE issues SET project = 'MOVED' WHERE issue_key = 'OTHER-2'");
  service.db.run(
    "INSERT OR REPLACE INTO visible_projects (project, issue_key) VALUES ('MOVED', 'OTHER-2')"
  );
  return () => {
    service.db.run("UPDATE issues SET project = 'OTHER' WHERE issue_key = 'OTHER-2'");
    service.db.run("DELETE FROM visible_projects WHERE project = 'MOVED'");
  };
}

// Fails if status or cancel serves a saved answer that shows a session's title when a hold that
// withholds the session is recorded while the read replays the answer's evidence in an Ask child:
// the main process checks the shown sessions again after the replay. Without the hold, the same
// replay serves the answer.
test("a hold recorded while a saved Ask answer's evidence is replayed refuses that read", async () => {
  service.db.run(
    "INSERT OR REPLACE INTO visible_projects (project, issue_key) VALUES ('OTHER', 'OTHER-1')"
  );
  const saved = async () => {
    const id = await startAsk({ project: "OTHER" }, exploratory);
    const answer = await settleAsk(id);
    expect(answer).toMatchObject({ status: 200, job: { status: "complete" } });
    expect(answer.text).toContain(sharedTitle);
    return id;
  };
  let moveBack = () => {};
  let landed = false;
  try {
    service.answerAsk(exploreWith(titlesWithEvents));
    const plain = await saved();
    moveBack = moveOther2();
    let spawns = service.spawned.length;
    const served = await call("/api/ask/status", { id: plain });
    expect({ status: served.status, replays: service.spawned.length - spawns }).toEqual({
      status: 200,
      replays: 1,
    });
    expect(served.text).toContain(sharedTitle);
    moveBack();
    for (const route of ["status", "cancel"] as const) {
      const id = await saved();
      moveBack = moveOther2();
      landed = false;
      service.duringSpawn(() => {
        if (landed) return;
        landed = true;
        holdDemo();
      });
      spawns = service.spawned.length;
      const read = await call(`/api/ask/${route}`, { id }, route === "cancel" ? {} : undefined);
      service.duringSpawn(undefined);
      expect({
        route,
        landed,
        replays: service.spawned.length - spawns,
        status: read.status,
        code: JSON.parse(read.text).error?.code,
      }).toEqual({ route, landed: true, replays: 1, status: 409, code: "stale_generation" });
      expect(read.text).not.toContain(sharedTitle);
      restoreIssueTimelineVisibility(service.db, ["DEMO"]);
      moveBack();
    }
  } finally {
    service.duringSpawn(undefined);
    service.answerAsk(undefined);
    restoreIssueTimelineVisibility(service.db, ["DEMO"]);
    moveBack();
    service.db.run("DELETE FROM visible_projects WHERE project = 'OTHER'");
  }
});

// Fails if Ask's verified count of an experiment's sessions counts a withheld session without
// saying so. While the DEMO hold is recorded, the session of exp-free is withheld: it also links to
// an issue of no known project. Without the hold, the same count says nothing is withheld.
test("Ask's count of an experiment's sessions says how many of them are withheld", async () => {
  const unlink = linkFreeRunToGhost();
  const count = async () => {
    const answer = await settleAsk(await startAsk(freeRun, { question: "How many sessions ran?" }));
    expect(answer).toMatchObject({
      status: 200,
      job: { status: "complete", answer: { kind: "verified" } },
    });
    return z.string().parse(answer.job.answer.text);
  };
  try {
    service.answerAsk(runQuery);
    const before = await count();
    expect(before).toContain("1 session in the selected experiments during the window.");
    expect(before).not.toContain(withheldSessionsText(1));
    holdDemo();
    expect(await count()).toContain(
      `1 session in the selected experiments during the window. ${withheldSessionsText(1)}`
    );
  } finally {
    service.answerAsk(undefined);
    restoreIssueTimelineVisibility(service.db, ["DEMO"]);
    unlink();
  }
});

// Fails if a verified count of an experiment's sessions saved before a hold is served after the hold
// withholds a session that it counted: the saved count would say that no session is withheld. A
// count read while the hold is recorded counts that session as withheld already, so it is served.
// Without the hold, both are served.
test("a saved count of an experiment's sessions is refused once a hold withholds a session it counted", async () => {
  const unlink = linkFreeRunToGhost();
  const saved = async () => {
    const id = await startAsk(freeRun, { question: "How many sessions ran?" });
    const answer = await settleAsk(id);
    expect(answer).toMatchObject({
      status: 200,
      job: { status: "complete", answer: { kind: "verified" } },
    });
    return { id, text: z.string().parse(answer.job.answer.text) };
  };
  const read = async (id: string) => {
    const response = await call("/api/ask/status", { id });
    return { status: response.status, code: JSON.parse(response.text).error?.code ?? null };
  };
  const served = { status: 200, code: null };
  try {
    service.answerAsk(runQuery);
    const before = await saved();
    expect(before.text).not.toContain(withheldSessionsText(1));
    expect(await read(before.id)).toEqual(served);
    holdDemo();
    expect(await read(before.id)).toEqual({ status: 409, code: "stale_generation" });
    const during = await saved();
    expect(during.text).toContain(withheldSessionsText(1));
    expect(await read(during.id)).toEqual(served);
    restoreIssueTimelineVisibility(service.db, ["DEMO"]);
    expect([await read(before.id), await read(during.id)]).toEqual([served, served]);
  } finally {
    service.answerAsk(undefined);
    restoreIssueTimelineVisibility(service.db, ["DEMO"]);
    unlink();
  }
});

// Fails if a saved count of more than 10,000 experiment sessions, which keeps only its first
// read's withdrawal revision and generation, is refused after a publication while no hold is
// recorded (no session is withheld then), or if it does not say that while a withdrawal is
// recorded a publication or a change of the withdrawals refuses it. Control: a hold recorded after
// the publication refuses it, and the release serves it again.
test("a saved count of more than 10,000 experiment sessions is served after a publication while no hold is recorded", async () => {
  const bulk = `WITH RECURSIVE n(i) AS (SELECT 0 UNION ALL SELECT i + 1 FROM n WHERE i < ${shownSessionLimit})`;
  service.db.run(
    `${bulk} INSERT INTO experiment_memberships (experiment_id, host, session_id, title, role, started_at, ended_at, evidence)
     SELECT 'exp-bulk', m.host, 'bulk-' || n.i, m.title, m.role, m.started_at, m.ended_at, m.evidence
     FROM n, experiment_memberships m WHERE m.experiment_id = 'exp-free' AND m.session_id = 'free-run'`
  );
  service.db.run(
    `${bulk} INSERT INTO session_spans (host, session_id, from_at, to_at)
     SELECT s.host, 'bulk-' || n.i, s.from_at, s.to_at FROM n, session_spans s WHERE s.session_id = 'free-run'`
  );
  const generation = service.generation();
  try {
    service.answerAsk(runQuery);
    const { id, text } = await savedAnswer({ experiment: "exp-bulk" }, "How many sessions ran?");
    expect(text).toContain(
      "10,001 sessions in the selected experiments during the window. This count covers more than 10,000 sessions, too many for Activity to check one by one when the saved answer is read again. While any withdrawal of access is recorded, Activity refuses the saved answer once the data is refreshed or the recorded withdrawals change; ask again then."
    );
    expect(await savedStatus(id)).toEqual(servedRead);
    service.db.query("UPDATE generation SET id = ?").run(`${generation}-later`);
    expect(await savedStatus(id)).toEqual(servedRead);
    holdIssueTimelineVisibility(service.db, service.generation(), ["ZZZ"]);
    expect(await savedStatus(id)).toEqual(staleRead);
    restoreIssueTimelineVisibility(service.db, ["ZZZ"]);
    expect(await savedStatus(id)).toEqual(servedRead);
  } finally {
    service.answerAsk(undefined);
    restoreIssueTimelineVisibility(service.db, ["ZZZ"]);
    service.db.query("UPDATE generation SET id = ?").run(generation);
    service.db.run("DELETE FROM experiment_memberships WHERE experiment_id = 'exp-bulk'");
    service.db.run("DELETE FROM session_spans WHERE session_id LIKE 'bulk-%'");
  }
});

// Fails if a saved answer whose sentence counts the issue–session links, none of them to a withheld
// session, is still served after a hold withholds a linked session that the answer does not show:
// here an untitled one, which links to OTHER-1 and to an issue of no known project. Its sentence
// would then count too few withheld links. An answer given during the hold counts that link as
// withheld and is served; after the release both are served.
test("a saved count of issue–session links is refused once a hold withholds a linked session it does not show", async () => {
  const session = "untitled-run";
  service.db
    .query(
      `INSERT INTO memberships (issue_key, host, session_id, title, role, started_at, ended_at, evidence)
       SELECT k.value, m.host, ?1, NULL, m.role, m.started_at, m.ended_at, m.evidence
       FROM memberships m, json_each('["OTHER-1","GHOST-9"]') k
       WHERE m.session_id = 'shared-run' AND m.issue_key = 'OTHER-1'`
    )
    .run(session);
  service.db
    .query(
      `INSERT INTO session_spans (host, session_id, from_at, to_at)
       SELECT host, ?1, from_at, to_at FROM session_spans WHERE session_id = 'shared-run'`
    )
    .run(session);
  // A question about one issue reads its issue–session links without a model.
  const linked = () => savedAnswer({ root: "OTHER-1" }, "What happened on OTHER-1?");
  try {
    service.answerAsk(runQuery);
    const before = await linked();
    expect(before.text).toContain("recorded issue–session links overlap the window.");
    expect(before.text).not.toContain("withheld");
    expect(before.text).not.toContain("more than 10,000 sessions");
    expect(await savedStatus(before.id)).toEqual(servedRead);
    holdIssueTimelineVisibility(service.db, service.generation(), ["ZZZ"]);
    expect(await savedStatus(before.id)).toEqual(staleRead);
    const during = await linked();
    expect(during.text).toContain(
      "1 of them links to a session whose title and transcript are withheld because access to a project was withdrawn."
    );
    expect(await savedStatus(during.id)).toEqual(servedRead);
    restoreIssueTimelineVisibility(service.db, ["ZZZ"]);
    expect([await savedStatus(before.id), await savedStatus(during.id)]).toEqual([
      servedRead,
      servedRead,
    ]);
  } finally {
    service.answerAsk(undefined);
    restoreIssueTimelineVisibility(service.db, ["ZZZ"]);
    service.db.query("DELETE FROM memberships WHERE session_id = ?").run(session);
    service.db.query("DELETE FROM session_spans WHERE session_id = ?").run(session);
  }
});

// Fails if an answer whose issue–session links cover more than 10,000 sessions, too many to record
// for its later checks, does not say so on the links' sentence: an investigate answer ends with its
// pull request part, where "This count" would name the wrong count. The count uses the same number
// format as the sentence. Control: the links test above, with a few links, has no such sentence.
test("an answer whose links cover more than 10,000 sessions says so after the sentence that counts them", async () => {
  const bulk = `WITH RECURSIVE n(i) AS (SELECT 0 UNION ALL SELECT i + 1 FROM n WHERE i < ${shownSessionLimit})`;
  service.db.run(
    `${bulk} INSERT INTO memberships (issue_key, host, session_id, title, role, started_at, ended_at, evidence)
     SELECT m.issue_key, m.host, 'bulk-' || n.i, m.title, m.role, m.started_at, m.ended_at, m.evidence
     FROM n, memberships m WHERE m.session_id = 'shared-run' AND m.issue_key = 'OTHER-1'`
  );
  service.db.run(
    `${bulk} INSERT INTO session_spans (host, session_id, from_at, to_at)
     SELECT s.host, 'bulk-' || n.i, s.from_at, s.to_at FROM n, session_spans s WHERE s.session_id = 'shared-run'`
  );
  try {
    service.answerAsk(runQuery);
    const { text } = await savedAnswer({ root: "OTHER-1" }, "What happened on OTHER-1?");
    const parts = text.split("\n\n");
    const links =
      parts.find((part) => part.includes("recorded issue–session links overlap")) ??
      expect.unreachable();
    expect(links).toMatch(/^\d{1,3}(?:,\d{3})+ recorded issue–session links overlap the window\. /);
    expect(links).toContain(
      "overlap the window. These links cover more than 10,000 sessions, too many for Activity to check one by one when the saved answer is read again. While any withdrawal of access is recorded, Activity refuses the saved answer once the data is refreshed or the recorded withdrawals change; ask again then. Examples: "
    );
    expect(parts.filter((part) => part.includes("more than 10,000 sessions"))).toEqual([links]);
  } finally {
    service.answerAsk(undefined);
    service.db.run("DELETE FROM memberships WHERE session_id LIKE 'bulk-%'");
    service.db.run("DELETE FROM session_spans WHERE session_id LIKE 'bulk-%'");
  }
});

// Fails if the sentence that says how many issue–session links are to a withheld session writes
// a count of 1,000 or more without the thousands separator of the count before it. The test plants
// 1,234 sessions linked to OTHER-1 and DEMO-2 like the shared session; a hold of DEMO withholds
// them. Control: the test above, with one withheld link, says "It links".
test("an answer with 1,000 or more links to withheld sessions formats that count", async () => {
  const bulk = "WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 1234)";
  service.db.run(
    `${bulk} INSERT INTO memberships (issue_key, host, session_id, title, role, started_at, ended_at, evidence)
     SELECT m.issue_key, m.host, 'bulk-' || n.i, m.title, m.role, m.started_at, m.ended_at, m.evidence
     FROM n, memberships m WHERE m.session_id = 'shared-run'`
  );
  service.db.run(
    `${bulk} INSERT INTO session_spans (host, session_id, from_at, to_at)
     SELECT s.host, 'bulk-' || n.i, s.from_at, s.to_at FROM n, session_spans s WHERE s.session_id = 'shared-run'`
  );
  try {
    service.answerAsk(runQuery);
    holdIssueTimelineVisibility(service.db, service.generation(), ["DEMO"]);
    const { text } = await savedAnswer({ root: "OTHER-1" }, "What happened on OTHER-1?");
    const links =
      text.split("\n\n").find((part) => part.includes("recorded issue–session links overlap")) ??
      expect.unreachable();
    expect(links).toMatch(
      /^\d{1,3}(?:,\d{3})+ recorded issue–session links overlap the window\. \d{1,3}(?:,\d{3})+ of them link to sessions whose titles and transcripts are withheld because /
    );
    expect(links).not.toMatch(/\d{4}/);
  } finally {
    service.answerAsk(undefined);
    restoreIssueTimelineVisibility(service.db, ["DEMO"]);
    service.db.run("DELETE FROM memberships WHERE session_id LIKE 'bulk-%'");
    service.db.run("DELETE FROM session_spans WHERE session_id LIKE 'bulk-%'");
  }
});

// Fails if Ask's transcript evidence shows a session's transcript or title when a hold that
// withholds the session is recorded while the store reads that transcript: it checks again after
// the read. Without the hold, the same read shows both and reports the session as shown.
test("a hold recorded while Ask reads a transcript withholds that transcript", async () => {
  const model = openReadModel(service.db.filename);
  try {
    const read = withSelection(
      model,
      { scope: { kind: "project", project: "OTHER" }, window },
      (resolved) => resolved
    );
    const store = () => (async function* () {})();
    const transcript = async (holdDuringRead: boolean) => {
      const shown: { host: string; sessionId: string }[] = [];
      const traces: StoreTrace[] = [];
      const evidence = await transcriptEvidence(
        {
          read,
          db: model.db,
          store,
          sources: {
            ...createSources({}, store),
            async transcript() {
              if (holdDuringRead) holdDemo();
              traces.push({ sql: "SELECT planted transcript", params: {}, queryId: "planted" });
              return [
                { at: windowMs.to - 60_000, id: "entry-1", kind: "message", text: "Planted entry" },
              ];
            },
          },
          traces,
          signal: new AbortController().signal,
          onSessionsShown: (sessions) => shown.push(...sessions),
        },
        { host: "gamma", sessionId: "shared-run", title: sharedTitle, experimentId: "exp-shared" },
        () => []
      );
      return { text: JSON.stringify(evidence), shown };
    };
    const free = await transcript(false);
    expect(free.text).toContain(sharedTitle);
    expect(free.text).toContain("Planted entry");
    expect(free.shown).toEqual([{ host: "gamma", sessionId: "shared-run" }]);
    const raced = await transcript(true);
    expect(raced.text).toContain("is withheld because");
    expect(raced.text).not.toContain(sharedTitle);
    expect(raced.text).not.toContain("Planted entry");
    expect(raced.shown).toEqual([]);
  } finally {
    model.close();
    restoreIssueTimelineVisibility(service.db, ["DEMO"]);
  }
});

// Fails if an exploratory answer copies a session's title when a hold that withholds the session
// is recorded during Ask's pull request read, after the copy's SQL was built: the copy decides by
// the holds of its own read. Without the hold, the same question shows the title.
test("an exploratory answer copies no title of a session that a hold recorded during its store read withholds", async () => {
  let landed = { landed: false };
  try {
    service.answerAsk(exploreWith(titlesWithPulls));
    const before = await settleAsk(await startAsk({ project: "OTHER" }, exploratory));
    expect(before).toMatchObject({ status: 200, job: { status: "complete" } });
    expect(before.text).toContain(sharedTitle);
    landed = holdDuringStoreRead();
    const raced = await settleAsk(await startAsk({ project: "OTHER" }, exploratory));
    expect(landed.landed).toBe(true);
    expect(raced).toMatchObject({ status: 200, job: { status: "complete" } });
    expect(raced.text).not.toContain(sharedTitle);
    const rows = (raced.job.answer.queries as { rows: Record<string, unknown>[] }[]).flatMap(
      ({ rows }) => rows
    );
    expect(rows).toContainEqual(expect.objectContaining({ session_id: "shared-run", title: null }));
  } finally {
    service.duringStoreRead(undefined);
    service.answerAsk(undefined);
    restoreIssueTimelineVisibility(service.db, ["DEMO"]);
  }
});

// Fails if an exploratory answer whose model SQL read session titles still ends complete when a
// hold that withholds one of them is recorded after the copy, while the model writes the answer.
// An answer whose SQL reads no title ends complete under the same hold.
test("an exploratory answer that read a withheld session's title ends stale, and one that read no title completes", async () => {
  for (const [sql, status] of [
    ["SELECT issue_key, host, session_id, title FROM session_links ORDER BY session_id", "failed"],
    ["SELECT issue_key, host, session_id FROM session_links ORDER BY session_id", "complete"],
  ] as const) {
    let landed = false;
    try {
      service.answerAsk(
        exploreWith(sql, () => {
          landed = true;
          holdDemo();
        })
      );
      const ended = await settleAsk(await startAsk({ project: "OTHER" }, exploratory));
      expect({ sql, landed, status: ended.status, job: ended.job.status }).toEqual({
        sql,
        landed: true,
        status: 200,
        job: status,
      });
      if (status === "failed") expect(ended.job.error.code).toBe("stale_generation");
      expect(ended.text).not.toContain(sharedTitle);
    } finally {
      service.answerAsk(undefined);
      restoreIssueTimelineVisibility(service.db, ["DEMO"]);
    }
  }
});

// Fails if a fresh Ask answer in a scope that no hold covers counts a link to a withheld session
// without saying that it is withheld and why. The test plants a session with a UUID, which a
// named-session question can name, linked to OTHER-1 and DEMO-2 like the shared session; a hold of
// DEMO withholds it.
test("a fresh Ask answer says how many of the issue–session links it counts are withheld", async () => {
  const session = "5f0e2c1a-1b2c-4d3e-8f40-0123456789ab";
  const query = { ...window, project: "OTHER" };
  const named = async () => {
    const { status, job } = await settleAsk(
      await startAsk(query, { question: `What did session ${session} do?` })
    );
    const links = job.answer?.queries.find(
      ({ source }: { source: string }) => source === "Activity snapshot: issue–session links"
    );
    return {
      status: [status, job.status, job.answer?.kind],
      text: job.answer?.text,
      rows: links?.rows.map(({ issueKey, title, withheld }: Record<string, unknown>) => [
        issueKey,
        title,
        withheld,
      ]),
    };
  };
  service.db
    .query(
      `INSERT INTO memberships (issue_key, host, session_id, title, role, started_at, ended_at, evidence)
       SELECT issue_key, host, ?1, title, role, started_at, ended_at, evidence
       FROM memberships WHERE session_id = 'shared-run'`
    )
    .run(session);
  service.db
    .query(
      `INSERT INTO session_spans (host, session_id, from_at, to_at)
       SELECT host, ?1, from_at, to_at FROM session_spans WHERE session_id = 'shared-run'`
    )
    .run(session);
  try {
    service.answerAsk(runQuery);
    const before = await named();
    holdIssueTimelineVisibility(service.db, service.generation(), ["DEMO"]);
    const after = await named();
    const counted = "1 recorded issue–session link overlaps the window.";
    expect({ before, after }).toEqual({
      before: {
        status: [200, "complete", "verified"],
        text: expect.stringContaining(`${counted} Examples: OTHER-1: ${sharedTitle}.`),
        rows: [["OTHER-1", sharedTitle, false]],
      },
      after: {
        status: [200, "complete", "verified"],
        text: expect.stringContaining(
          `${counted} It links to a session whose title and transcript are withheld because access to a project was withdrawn. Examples: OTHER-1: ${session} (withheld).`
        ),
        rows: [["OTHER-1", null, true]],
      },
    });
    expect(after.text).not.toContain(sharedTitle);
  } finally {
    service.answerAsk(undefined);
    restoreIssueTimelineVisibility(service.db, ["DEMO"]);
    service.db.query("DELETE FROM memberships WHERE session_id = ?").run(session);
    service.db.query("DELETE FROM session_spans WHERE session_id = ?").run(session);
  }
});

test("a hold recorded while a route reads refuses the answer it read", async () => {
  const dbPath = service.db.filename;
  const handle = createHandler(
    [
      defineRoute({
        path: "/api/probe",
        schema: z.strictObject({ issue: z.string() }),
        handle() {
          holdIssueTimelineVisibility(service.db, service.generation(), ["DEMO"]);
          return { issue: "DEMO-2" };
        },
      }),
    ],
    accessOptions(dbPath)
  );
  try {
    const response = await handle(
      new Request("http://localhost/api/probe?project=DEMO", {
        headers: { "Tailscale-User-Login": caller },
      })
    );
    expect({ status: response.status, body: await response.json() }).toEqual({
      status: 403,
      body: refusal,
    });
  } finally {
    restoreIssueTimelineVisibility(service.db, ["DEMO"]);
  }
});

test("a route that serves project rows answers 503 when the holds cannot be read", async () => {
  const handle = createHandler(
    [defineRoute({ path: "/api/probe", schema: z.null(), handle: () => null })],
    accessOptions(join(temp(), "missing", "model.sqlite"))
  );
  const response = await handle(
    new Request("http://localhost/api/probe?project=OTHER", {
      headers: { "Tailscale-User-Login": caller },
    })
  );
  const unavailable = accessUnavailable();
  expect({ status: response.status, body: await response.json() }).toEqual({
    status: unavailable.status,
    body: { error: { code: unavailable.code, message: unavailable.message } },
  });
});
