/** The row check (e2e/stub/answers/rowcheck.ts), row by row of plan section 5's table "The row
 *  check": which checks a set of row lists asks for, the judgement of one check from the reads
 *  before and after its write (handed in, as the value test reads them on the real server), and
 *  the relation check of a state's declared ancestors against the server's parent chain.
 *
 *  RC9 names the rows a-d of rows/readback.ts, which come with the value test; it runs over four
 *  lists of the same shape that this file defines. */
import { describe, expect, test } from "bun:test";

import { defineBuilder } from "../stub/answers/answer";
import { inbox } from "../stub/answers/builders/inbox";
import { projects } from "../stub/answers/builders/projects";
import type { ObservedRead } from "../stub/answers/compare";
import type { AnswerBody } from "../stub/answers/contract";
import {
  checkDeclaredAncestors,
  judgeRowCheck,
  type RowCheckRead,
  rowChecks,
} from "../stub/answers/rowcheck";
import type { RegisteredState } from "../stub/answers/states";
import {
  defineHttpEntry,
  defineState,
  type InventoryEntry,
  type RowSpec,
} from "../stub/answers/types";
import { type ChangedRead, WRITES_TABLE, type WritesTable } from "../stub/answers/writes";

const FILE = "zz-readback.stub.e2e.ts";
/** The real server's origin in one value test run. */
const ORIGIN = "http://127.0.0.1:45219";

const state = defineState({
  id: "row-check",
  fixed: { issue: "CORE-1", ask: "9d2e4b1a-3c5f-4e6d-8a7b-0c1d2e3f4a5b" },
  scene: (ids) => ids,
  make: async () => {
    throw new Error("the row check's unit test makes no state on a server");
  },
});

const commentCreated = defineBuilder(
  { name: "commentCreated", route: "/api/v1/issues/{key}/comments", method: "POST", status: 201 },
  // Only the fields the row check reads; the value test compares the rest.
  { id: "c0ffee00-1111-4222-8333-444455556666", issue_key: "CORE-1" } as AnswerBody<
    "/api/v1/issues/{key}/comments",
    "POST",
    201
  >
);
const commentRefused = defineBuilder(
  { name: "commentRefused", route: "/api/v1/issues/{key}/comments", method: "POST", status: 400 },
  { code: "BAD_REQUEST", error: "body is required" }
);
const snoozed = defineBuilder(
  { name: "snoozed", route: "/api/v1/me/asks/{id}/snooze", method: "PUT", status: 200 },
  { snoozed_until: "2026-12-05T09:00:00Z" }
);
const snoozeSignedOut = defineBuilder(
  { name: "snoozeSignedOut", route: "/api/v1/me/asks/{id}/snooze", method: "PUT", status: 401 },
  { code: "UNAUTHENTICATED", error: "sign in again" }
);
const snoozeMissing = defineBuilder(
  { name: "snoozeMissing", route: "/api/v1/me/asks/{id}/snooze", method: "PUT", status: 404 },
  { code: "NOT_FOUND", error: "no ask" }
);
const issueComments = defineBuilder(
  { name: "issueComments", route: "/api/v1/issues/{key}/comments", method: "GET", status: 200 },
  []
);

const alice = { kind: "user", login: "alice" } as const;

const entries: InventoryEntry[] = [
  defineHttpEntry(state, {
    id: "rc-comment",
    answer: () => commentCreated(),
    compare: [{ kind: "present", pointer: "/id" }],
    minted: ["/id"],
    request: (ids) => ({
      method: "POST",
      path: `/api/v1/issues/${ids.issue}/comments`,
      body: { body: "Looks right." },
      principal: alice,
    }),
  }),
  defineHttpEntry(state, {
    id: "rc-comment-refused",
    answer: () => commentRefused(),
    compare: [{ kind: "value", pointer: "/code" }],
    minted: [],
    request: (ids) => ({
      method: "POST",
      path: `/api/v1/issues/${ids.issue}/comments`,
      body: { body: "" },
      principal: alice,
    }),
  }),
  defineHttpEntry(state, {
    id: "rc-snooze",
    answer: () => snoozed(),
    compare: [{ kind: "value", pointer: "/snoozed_until" }],
    minted: [],
    request: (ids) => ({
      method: "PUT",
      path: `/api/v1/me/asks/${ids.ask}/snooze`,
      body: { snoozed_until: "2026-12-05T09:00:00Z" },
      principal: alice,
    }),
  }),
  defineHttpEntry(state, {
    id: "rc-snooze-signed-out",
    answer: () => snoozeSignedOut(),
    compare: [{ kind: "value", pointer: "/code" }],
    minted: [],
    request: (ids) => ({
      method: "PUT",
      path: `/api/v1/me/asks/${ids.ask}/snooze`,
      body: { snoozed_until: "2026-12-05T09:00:00Z" },
      principal: { kind: "loggedOutUser", login: "alice" },
    }),
  }),
  defineHttpEntry(state, {
    id: "rc-snooze-missing",
    answer: () => snoozeMissing(),
    compare: [{ kind: "value", pointer: "/code" }],
    minted: [],
    request: () => ({
      method: "PUT",
      path: "/api/v1/me/asks/00000000-0000-4000-8000-000000000404/snooze",
      body: { snoozed_until: "2026-12-05T09:00:00Z" },
      principal: alice,
    }),
  }),
  defineHttpEntry(state, {
    id: "rc-comments",
    answer: () => issueComments(),
    compare: [{ kind: "length", pointer: "" }],
    minted: [],
    request: (ids) => ({
      method: "GET",
      path: `/api/v1/issues/${ids.issue}/comments`,
      principal: alice,
    }),
  }),
  defineHttpEntry(state, {
    id: "rc-inbox",
    answer: () => inbox(),
    compare: [{ kind: "length", pointer: "" }],
    minted: [],
    request: () => ({ method: "GET", path: "/api/v1/inbox", principal: alice }),
  }),
  defineHttpEntry(state, {
    id: "rc-projects",
    answer: () => projects(),
    compare: [{ kind: "length", pointer: "" }],
    minted: [],
    request: () => ({ method: "GET", path: "/api/v1/projects", principal: alice }),
  }),
];
const testInventory: ReadonlyMap<string, InventoryEntry> = new Map(
  entries.map((entry) => [entry.id, entry])
);
const testStates: ReadonlyMap<string, RegisteredState> = new Map([[state.id, state]]);

function row(title: string, list: RowSpec["entries"]): RowSpec {
  return { file: FILE, title, state: state.id, entries: list };
}

/** The four rows of c-readback, in the shape rows/readback.ts gives them (Verification v5). */
const readbackRows = [
  row("(a) a comment, then its issue's comments @pr", ["rc-comment", "rc-comments"]),
  row("(b) a snooze, then the Inbox @pr", ["rc-snooze", "rc-inbox"]),
  row("(c) a comment, then the projects @pr", ["rc-comment", "rc-projects"]),
  row("(d) a refused comment, then its issue's comments @pr", [
    "rc-comment-refused",
    "rc-comments",
  ]),
];

const COMMENT_LINE = "POST /api/v1/issues/{key}/comments";

/** The table with reads taken out of the comment's line. */
function tableWithout(drop: (read: ChangedRead) => boolean): WritesTable {
  const effect = WRITES_TABLE[COMMENT_LINE];
  if (effect === undefined || effect.changes === "nothing") {
    throw new Error(`writes.ts names no reads for ${COMMENT_LINE}`);
  }
  const [first, ...rest] = effect.changes.filter((read) => !drop(read));
  if (first === undefined) throw new Error("taking those reads out leaves the line empty");
  return { ...WRITES_TABLE, [COMMENT_LINE]: { changes: [first, ...rest] } };
}

function read(status: number, body: unknown): ObservedRead {
  return { status, body };
}

function unchanged(url: string, body: unknown): RowCheckRead {
  return { url, before: [read(200, body), read(200, body)], after: read(200, body) };
}

function changedRead(url: string, before: unknown, after: unknown): RowCheckRead {
  return { url, before: [read(200, before), read(200, before)], after: read(200, after) };
}

function postComment(key: string, body: string) {
  return { method: "POST", url: `${ORIGIN}/api/v1/issues/${key}/comments`, body: { body } };
}

const created = { status: 201, body: { id: "c0ffee00-1111-4222-8333-444455556666" } };

describe("the row check (plan section 5)", () => {
  const rowA = readbackRows[0]?.title ?? "";
  const comments = `${ORIGIN}/api/v1/issues/CORE-1/comments`;
  const commentsChange = changedRead(comments, [], [{ id: created.body.id, body: "Looks right." }]);

  test("RC1: a 2xx comment on CORE-1 whose issue's comments change, a read the table names, passes", () => {
    const result = judgeRowCheck({
      file: FILE,
      title: rowA,
      write: postComment("CORE-1", "Looks right."),
      answer: created,
      relations: {},
      reads: [commentsChange],
    });
    expect(result.failures).toEqual([]);
    expect(result.reads).toEqual([
      { url: comments, changed: ["/0", "/0/id", "/0/body"], volatile: [], guarded: true },
    ]);
  });

  test("RC2: the same with that read's line taken out of the table fails, naming the row, the write and the read", () => {
    const write = postComment("CORE-1", "Looks right.");
    const result = judgeRowCheck({
      file: FILE,
      title: rowA,
      write,
      answer: created,
      relations: {},
      reads: [commentsChange],
      table: tableWithout((changed) => changed.route === "/api/v1/issues/{key}/comments"),
    });
    expect(result.failures).toEqual([
      `row ${FILE} › ${rowA}: POST ${write.url} changes ${comments} (fields: ["/0","/0/id","/0/body"]), which e2e/stub/answers/writes.ts does not name`,
    ]);
  });

  test("RC3: the same comment and GET /api/v1/projects, whose answer does not change, passes", () => {
    const projectsUrl = `${ORIGIN}/api/v1/projects`;
    const result = judgeRowCheck({
      file: FILE,
      title: readbackRows[2]?.title ?? "",
      write: postComment("CORE-1", "Looks right."),
      answer: created,
      relations: {},
      reads: [unchanged(projectsUrl, [{ key: "CORE", name: "Core", open_asks: 0 }])],
    });
    expect(result.failures).toEqual([]);
    expect(result.reads).toEqual([{ url: projectsUrl, changed: [], volatile: [], guarded: false }]);
  });

  test("RC4: a GET whose as_of differs between the two reads before the write and again after it does not count that field, and passes", () => {
    // The comment's line names no replies read, so a counted change here would fail.
    const replies = `${ORIGIN}/api/v1/me/replies?kind=reply%2Cagent&limit=1`;
    const page = (asOf: string) => ({ rows: [], total: 0, limit: 1, offset: 0, as_of: asOf });
    const result = judgeRowCheck({
      file: FILE,
      title: rowA,
      write: postComment("CORE-1", "Looks right."),
      answer: created,
      relations: {},
      reads: [
        {
          url: replies,
          before: [
            read(200, page("2026-12-04T10:00:00.1Z")),
            read(200, page("2026-12-04T10:00:00.2Z")),
          ],
          after: read(200, page("2026-12-04T10:00:00.3Z")),
        },
      ],
    });
    expect(result.failures).toEqual([]);
    expect(result.reads).toEqual([
      { url: replies, changed: [], volatile: ["/as_of"], guarded: false },
    ]);
  });

  test("RC11: a request-local field that agrees twice before the write is excluded only when varies names it", () => {
    const url = `${ORIGIN}/api/v1/search/results?q=astrolabe&keywords_only=true`;
    const write = postComment("CORE-1", "Looks right.");
    const updatedAt = "2026-12-04T10:00:00Z";
    const search = changedRead(
      url,
      { results: [], took_ms: 11, updated_at: updatedAt },
      { results: [], took_ms: 15, updated_at: updatedAt }
    );
    const check = (observed: RowCheckRead) =>
      judgeRowCheck({
        file: FILE,
        title: rowA,
        write,
        answer: created,
        relations: {},
        reads: [observed],
      });
    expect(check({ ...search, varies: ["/took_ms"] })).toEqual({
      failures: [],
      reads: [{ url, changed: [], volatile: [], guarded: false }],
    });
    expect(check(search).failures).toEqual([
      `row ${FILE} › ${rowA}: POST ${write.url} changes ${url} (fields: ["/took_ms"]), which e2e/stub/answers/writes.ts does not name`,
    ]);
    const updated = {
      ...search,
      varies: ["/took_ms"],
      after: read(200, { results: [], took_ms: 15, updated_at: "2026-12-04T10:05:00Z" }),
    };
    const updatedResult = check(updated);
    expect(updatedResult.reads[0]?.changed).toEqual(["/updated_at"]);
    expect(updatedResult.failures).toHaveLength(1);
    const nested = changedRead(url, { timing: { ms: 11 } }, { timing: { ms: 15, calls: 2 } });
    expect(check({ ...nested, varies: ["/timing"] }).failures).toEqual([]);
  });

  test("RC12: an unguarded read changing only its container kind fails unless varies excludes it", () => {
    const url = `${ORIGIN}/api/v1/projects`;
    const before = read(200, { rows: { "0": "x" }, untouched: 1 });
    const after = read(200, { rows: ["x"], untouched: 1 });
    const check = (observed: RowCheckRead) =>
      judgeRowCheck({
        file: FILE,
        title: rowA,
        write: postComment("CORE-1", "Looks right."),
        answer: created,
        relations: {},
        reads: [observed],
      });
    const observed: RowCheckRead = { url, before: [before, before], after };
    const result = check(observed);
    expect(result.reads).toEqual([{ url, changed: ["/rows"], volatile: [], guarded: false }]);
    expect(result.failures).toEqual([
      `row ${FILE} › ${rowA}: POST ${ORIGIN}/api/v1/issues/CORE-1/comments changes ${url} (fields: ["/rows"]), which e2e/stub/answers/writes.ts does not name`,
    ]);
    expect(check({ ...observed, varies: ["/rows"] }).failures).toEqual([]);
    expect(check({ ...observed, before: [before, after] }).reads).toEqual([
      { url, changed: [], volatile: ["/rows"], guarded: false },
    ]);
  });

  test("RC5: a row whose only writes are refused (401, 404) asks for no check", () => {
    const refused = row("a bulk snooze refused two ways @pr", [
      "rc-snooze-signed-out",
      "rc-snooze-missing",
      "rc-inbox",
    ]);
    expect(rowChecks([refused], testInventory, testStates)).toEqual([]);
  });

  test("RC6: a row with two 2xx writes asks for two checks, each judged in its own setup, each naming its own write", () => {
    const twoWrites = row("a comment and a snooze @pr", [
      "rc-comment",
      "rc-snooze",
      "rc-comments",
      "rc-inbox",
    ]);
    const checks = rowChecks([twoWrites], testInventory, testStates);
    expect(checks.map((check) => check.write.id)).toEqual(["rc-comment", "rc-snooze"]);
    for (const check of checks) {
      expect(check.gets.map((get) => get.id)).toEqual(["rc-comments", "rc-inbox"]);
      expect(check.state).toBe(state.id);
    }

    // Each check sends its own write on its own setup; a read neither write's line names changes.
    const projectsUrl = `${ORIGIN}/api/v1/projects`;
    const projectsChange = changedRead(projectsUrl, [], [{ key: "CORE" }]);
    const comment = postComment("CORE-1", "Looks right.");
    const snooze = {
      method: "PUT",
      url: `${ORIGIN}/api/v1/me/asks/${state.fixed.ask}/snooze`,
      body: { snoozed_until: "2026-12-05T09:00:00Z" },
    };
    const [onComment, onSnooze] = [
      { write: comment, answer: created },
      { write: snooze, answer: { status: 200, body: { snoozed_until: "2026-12-05T09:00:00Z" } } },
    ].map(({ write, answer }) =>
      judgeRowCheck({
        file: FILE,
        title: twoWrites.title,
        write,
        answer,
        relations: {},
        reads: [projectsChange],
      })
    );
    expect(onComment?.failures).toEqual([
      `row ${FILE} › ${twoWrites.title}: POST ${comment.url} changes ${projectsUrl} (fields: ["/0","/0/key"]), which e2e/stub/answers/writes.ts does not name`,
    ]);
    expect(onSnooze?.failures).toEqual([
      `row ${FILE} › ${twoWrites.title}: PUT ${snooze.url} changes ${projectsUrl} (fields: ["/0","/0/key"]), which e2e/stub/answers/writes.ts does not name`,
    ]);
  });

  test("RC7: a 2xx comment on CORE-2 and GET /api/v1/issues/CORE-1, which changes, passes where the state declares CORE-1 an ancestor of CORE-2, and fails without it", () => {
    const parent = `${ORIGIN}/api/v1/issues/CORE-1`;
    const parentChange = changedRead(
      parent,
      { key: "CORE-1", children: [{ key: "CORE-2", active_at: "2026-12-04T10:00:00Z" }] },
      { key: "CORE-1", children: [{ key: "CORE-2", active_at: "2026-12-04T10:05:00Z" }] }
    );
    const write = postComment("CORE-2", "Looks right.");
    const check = (relations: { ancestors?: Record<string, string[]> }) =>
      judgeRowCheck({
        file: FILE,
        title: "a comment on a child @pr",
        write,
        answer: created,
        relations,
        reads: [parentChange],
      }).failures;
    expect(check({ ancestors: { "CORE-2": ["CORE-1"] } })).toEqual([]);
    expect(check({})).toEqual([
      `row ${FILE} › a comment on a child @pr: POST ${write.url} changes ${parent} (fields: ["/children/0/active_at"]), which e2e/stub/answers/writes.ts does not name`,
    ]);
  });

  test("RC8: a 2xx comment on OPS-1 citing dispatch://CORE-1 and GET /api/v1/issues/CORE-1, which changes, passes; with the citation binding taken out of the line, fails", () => {
    const cited = `${ORIGIN}/api/v1/issues/CORE-1`;
    const citedChange = changedRead(
      cited,
      { key: "CORE-1", referenced_by_count: 0 },
      { key: "CORE-1", referenced_by_count: 1 }
    );
    const write = postComment("OPS-1", "This waits on dispatch://CORE-1 first.");
    const check = (table: WritesTable) =>
      judgeRowCheck({
        file: FILE,
        title: "a citing comment @pr",
        write,
        answer: created,
        relations: {},
        reads: [citedChange],
        table,
      }).failures;
    expect(check(WRITES_TABLE)).toEqual([]);
    const withoutCitations = tableWithout((changed) =>
      Object.values(changed.bind).some((binding) => binding.kind === "bodyCitations")
    );
    expect(check(withoutCitations)).toEqual([
      `row ${FILE} › a citing comment @pr: POST ${write.url} changes ${cited} (fields: ["/referenced_by_count"]), which e2e/stub/answers/writes.ts does not name`,
    ]);
  });

  test("RC9: the checks asked for over a set of lists are one for each 2xx write entry of each list: rows a, b and c, and none for d, whose comment is refused", () => {
    const checks = rowChecks(readbackRows, testInventory, testStates);
    expect(
      checks.map((check) => ({
        title: check.title,
        write: check.write.id,
        gets: check.gets.map((get) => get.id),
      }))
    ).toEqual([
      { title: readbackRows[0]?.title, write: "rc-comment", gets: ["rc-comments"] },
      { title: readbackRows[1]?.title, write: "rc-snooze", gets: ["rc-inbox"] },
      { title: readbackRows[2]?.title, write: "rc-comment", gets: ["rc-projects"] },
    ]);
  });

  test("RC10: a state declaring CORE-1 as CORE-2's ancestor, against answers whose parent chain of CORE-2 is CORE-3, CORE-1, fails naming the state, CORE-2 and both lists", () => {
    const parents = new Map<string, string | null>([
      ["CORE-1", null],
      ["CORE-2", "CORE-3"],
      ["CORE-3", "CORE-1"],
    ]);
    expect(
      checkDeclaredAncestors({
        state: "nav",
        relations: { ancestors: { "CORE-2": ["CORE-1"], "CORE-3": ["CORE-1"] } },
        parents,
      })
    ).toEqual([
      "state nav: CORE-2 declares the ancestors [CORE-1], and the server's parent chain is [CORE-3, CORE-1]",
    ]);
    // Declared as the server's answers give them, the relations pass.
    expect(
      checkDeclaredAncestors({
        state: "nav",
        relations: { ancestors: { "CORE-2": ["CORE-3", "CORE-1"], "CORE-3": ["CORE-1"] } },
        parents,
      })
    ).toEqual([]);
  });
});
