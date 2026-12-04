/** The read-back guard (e2e/stub/answers/readback.ts), row by row of plan section 5's table "The
 *  read-back guard": within one stubbed row, after a write answered with a 2xx status, a GET of a
 *  read that write changes by the table of writes is refused, matched by route template and path
 *  parameters and never by query.
 *
 *  The rows run against the table in e2e/stub/answers/writes.ts. G10 and G14 need a line whose
 *  write changes nothing, and G27 a read bound through the body's id list, which that table does
 *  not hold, so they add one to a table of their own. In the table's terms: W changes R; R' is
 *  R's template with another parameter; C is a collection and O another read W names; U is a
 *  read W does not name. */
import { describe, expect, test } from "bun:test";

import {
  createReadbackGuard,
  type GuardRequest,
  type ReadbackGuard,
} from "../stub/answers/readback";
import type { StateRelations } from "../stub/answers/types";
import { WRITES_TABLE, type WritesTable } from "../stub/answers/writes";

/** The stub server's origin in one run; the guard reads only a URL's path. */
const ORIGIN = "http://127.0.0.1:41733";
const DOCUMENT = "6a1f0c33-7e2b-4c55-9d0e-1b2c3d4e5f60";
const OTHER_DOCUMENT = "6a1f0c33-7e2b-4c55-9d0e-1b2c3d4e5f61";
const ASK = "9d2e4b1a-3c5f-4e6d-8a7b-0c1d2e3f4a5b";
const COMMENT = "c0ffee00-1111-4222-8333-444455556666";
const OTHER_COMMENT = "c0ffee00-1111-4222-8333-444455556667";
const SESSION = "019a1c01-0d7b-7a2a-8e93-4a5b6c7d8e01";
const READ_REPLY = "f07b5c93-a23c-4c92-9b87-d0a244cec769";

/** The table with one more write, which changes nothing. */
const tableWithANothingWrite: WritesTable = {
  ...WRITES_TABLE,
  "POST /api/v1/me/inbox/read": { changes: "nothing" },
};

const AGENT_STATE_LINE = "PUT /api/v1/me/agents/{session_id}/state";

/** The table with the agent state's line also naming each reply its body lists as read. */
function tableWithAListedRead(): WritesTable {
  const effect = WRITES_TABLE[AGENT_STATE_LINE];
  if (effect === undefined || effect.changes === "nothing") {
    throw new Error(`writes.ts names no reads for ${AGENT_STATE_LINE}`);
  }
  return {
    ...WRITES_TABLE,
    [AGENT_STATE_LINE]: {
      changes: [
        ...effect.changes,
        {
          route: "/api/v1/comments/{id}",
          bind: { id: { kind: "bodyList", pointer: "/read_replies" } },
        },
      ],
    },
  };
}

const markDocumentRead: GuardRequest = {
  method: "PUT",
  url: `${ORIGIN}/api/v1/me/documents/${DOCUMENT}/read`,
  body: { version: 3 },
};
const readDocumentMark = `${ORIGIN}/api/v1/me/documents/${DOCUMENT}/read`;
const readOtherDocumentMark = `${ORIGIN}/api/v1/me/documents/${OTHER_DOCUMENT}/read`;
const snooze: GuardRequest = {
  method: "PUT",
  url: `${ORIGIN}/api/v1/me/asks/${ASK}/snooze`,
  body: { snoozed_until: "2026-12-05T09:00:00Z" },
};

function comment(key: string, body: string): GuardRequest {
  return { method: "POST", url: `${ORIGIN}/api/v1/issues/${key}/comments`, body: { body } };
}

const created = (id: string) => ({ status: 201, body: { id, issue_key: "CORE-1" } });

function get(guard: ReadbackGuard, path: string) {
  return guard.judge({ method: "GET", url: path.startsWith("http") ? path : `${ORIGIN}${path}` });
}

function readBack(write: GuardRequest, template: string, getUrl: string): string {
  return `A stubbed row may not read back its own write: ${write.method} ${write.url} changes ${template}, and this row read ${getUrl} after it.`;
}

/** Sends a write as the fixture does: judged, then recorded with the status it was answered. */
function write(
  guard: ReadbackGuard,
  request: GuardRequest,
  served: { readonly status: number; readonly body?: unknown },
  relations?: StateRelations
): void {
  expect(guard.judge(request)).toEqual({ kind: "pass" });
  guard.answered(request, served, relations);
}

describe("the read-back guard (plan section 5)", () => {
  test("G1: a GET of R with no write before it passes", () => {
    const guard = createReadbackGuard();
    expect(get(guard, readDocumentMark)).toEqual({ kind: "pass" });
    expect(guard.failures()).toEqual([]);
  });

  test("G2: W answered 200, then a GET of R, fails naming W and R", () => {
    const guard = createReadbackGuard();
    write(guard, markDocumentRead, { status: 200 });
    const failure = readBack(markDocumentRead, "/api/v1/me/documents/{id}/read", readDocumentMark);
    expect(get(guard, readDocumentMark)).toEqual({ kind: "refuse", failure });
    expect(guard.failures()).toEqual([failure]);
  });

  test("G3: W answered 201, then a GET of the collection C, fails naming W and C", () => {
    const guard = createReadbackGuard();
    const request = comment("CORE-1", "Looks right.");
    write(guard, request, created(COMMENT));
    const collection = `${ORIGIN}/api/v1/issues/CORE-1/comments`;
    expect(get(guard, collection)).toEqual({
      kind: "refuse",
      failure: readBack(request, "/api/v1/issues/{key}/comments", collection),
    });
  });

  test("G4: W answered 200, then a GET of O, another read W names, fails naming W and O", () => {
    const guard = createReadbackGuard();
    const markIssueRead = {
      method: "PUT",
      url: `${ORIGIN}/api/v1/me/issues/CORE-1/state`,
      body: { last_read_seq: 4 },
    };
    write(guard, markIssueRead, { status: 200 });
    const eventLog = `${ORIGIN}/api/v1/events/log`;
    expect(get(guard, eventLog)).toEqual({
      kind: "refuse",
      failure: readBack(markIssueRead, "/api/v1/events/log", eventLog),
    });
  });

  test("G5: W answered 200, then a GET of R' (another parameter), passes", () => {
    const guard = createReadbackGuard();
    write(guard, markDocumentRead, { status: 200 });
    expect(get(guard, readOtherDocumentMark)).toEqual({ kind: "pass" });
    expect(guard.failures()).toEqual([]);
  });

  test("G6: W answered 200, then a GET of U, a read W does not name, passes", () => {
    const guard = createReadbackGuard();
    write(guard, markDocumentRead, { status: 200 });
    expect(get(guard, "/api/v1/projects")).toEqual({ kind: "pass" });
    expect(get(guard, "/api/v1/me/state")).toEqual({ kind: "pass" });
    expect(guard.failures()).toEqual([]);
  });

  test("G7: W answered 400, then a GET of R, passes", () => {
    const guard = createReadbackGuard();
    write(guard, markDocumentRead, { status: 400, body: { code: "BAD_REQUEST", error: "no" } });
    expect(get(guard, readDocumentMark)).toEqual({ kind: "pass" });
    expect(guard.recorded()).toEqual([]);
  });

  test("G8: W answered 503, then a GET of R, passes", () => {
    const guard = createReadbackGuard();
    write(guard, markDocumentRead, { status: 503, body: {} });
    expect(get(guard, readDocumentMark)).toEqual({ kind: "pass" });
    expect(guard.recorded()).toEqual([]);
  });

  test("G9: a write route the table does not name fails at that request, whatever its status, naming it", () => {
    const url = `${ORIGIN}/api/v1/projects`;
    const failure = `POST ${url} is a write that e2e/stub/answers/writes.ts does not name.`;
    for (const status of [200, 201, 400, 503]) {
      const guard = createReadbackGuard();
      const request = { method: "POST", url, body: { key: "OPS", name: "Ops" } };
      expect(guard.judge(request)).toEqual({ kind: "refuse", failure });
      expect(guard.answered(request, { status, body: {} })).toEqual([]);
      expect(guard.failures()).toEqual([failure]);
    }
  });

  test("G10: a write whose table line is `nothing`, then a GET of any route, passes", () => {
    const guard = createReadbackGuard(tableWithANothingWrite);
    write(
      guard,
      { method: "POST", url: `${ORIGIN}/api/v1/me/inbox/read`, body: { ids: [ASK] } },
      {
        status: 200,
      }
    );
    for (const path of [
      "/api/v1/inbox",
      "/auth/whoami",
      "/api/v1/events/log",
      "/api/v1/projects",
    ]) {
      expect(get(guard, path)).toEqual({ kind: "pass" });
    }
    expect(guard.recorded()).toEqual([]);
  });

  test("G11: W answered 200, then a reload, then a GET of R, fails", () => {
    const guard = createReadbackGuard();
    write(guard, markDocumentRead, { status: 200 });
    // A reload sends the page's first reads again; the guard has no reset, so nothing clears.
    for (const path of ["/auth/whoami", "/api/v1/projects", "/api/v1/inbox"]) {
      expect(get(guard, path)).toEqual({ kind: "pass" });
    }
    expect(get(guard, readDocumentMark).kind).toBe("refuse");
  });

  test("G12: W answered 200, then a GET of R with any query, fails, since the query is not read", () => {
    const guard = createReadbackGuard();
    write(guard, markDocumentRead, { status: 200 });
    for (const query of ["?as_of=2026-12-01T00:00:00Z", "?version=1", "?a=1&b=2"]) {
      const url = `${readDocumentMark}${query}`;
      expect(get(guard, url)).toEqual({
        kind: "refuse",
        failure: readBack(markDocumentRead, "/api/v1/me/documents/{id}/read", url),
      });
    }
  });

  test("G13: a GET of R, then W answered 200, passes", () => {
    const guard = createReadbackGuard();
    expect(get(guard, readDocumentMark)).toEqual({ kind: "pass" });
    write(guard, markDocumentRead, { status: 200 });
    expect(guard.failures()).toEqual([]);
  });

  test("G14: W1 (changes R) and W2 (`nothing`), then a GET of R, fails naming W1", () => {
    const guard = createReadbackGuard(tableWithANothingWrite);
    write(guard, markDocumentRead, { status: 200 });
    write(
      guard,
      { method: "POST", url: `${ORIGIN}/api/v1/me/inbox/read`, body: { ids: [ASK] } },
      {
        status: 200,
      }
    );
    expect(get(guard, readDocumentMark)).toEqual({
      kind: "refuse",
      failure: readBack(markDocumentRead, "/api/v1/me/documents/{id}/read", readDocumentMark),
    });
  });

  test("G15: row 1 answers W with 200, row 2 reads R and passes, since each row starts empty", () => {
    const rowOne = createReadbackGuard();
    write(rowOne, markDocumentRead, { status: 200 });
    const rowTwo = createReadbackGuard();
    expect(get(rowTwo, readDocumentMark)).toEqual({ kind: "pass" });
    expect(rowTwo.failures()).toEqual([]);
  });

  test("G16: a snooze answered 200, then GET /auth/whoami, fails naming both", () => {
    const guard = createReadbackGuard();
    write(guard, snooze, { status: 200, body: { snoozed_until: "2026-12-05T09:00:00Z" } });
    const whoami = `${ORIGIN}/auth/whoami`;
    expect(get(guard, whoami)).toEqual({
      kind: "refuse",
      failure: readBack(snooze, "/auth/whoami", whoami),
    });
  });

  test("G17: a comment answered 201 with /id X, then GET /api/v1/comments/X, fails naming both", () => {
    const guard = createReadbackGuard();
    const request = comment("CORE-1", "Looks right.");
    write(guard, request, created(COMMENT));
    const read = `${ORIGIN}/api/v1/comments/${COMMENT}`;
    expect(get(guard, read)).toEqual({
      kind: "refuse",
      failure: readBack(request, "/api/v1/comments/{id}", read),
    });
  });

  test("G18: the same comment answered 201 with /id X, then GET /api/v1/comments/Y, passes", () => {
    const guard = createReadbackGuard();
    write(guard, comment("CORE-1", "Looks right."), created(COMMENT));
    expect(get(guard, `/api/v1/comments/${OTHER_COMMENT}`)).toEqual({ kind: "pass" });
  });

  test("G19: a snooze answered 200, then GET /api/v1/inbox, fails naming both", () => {
    const guard = createReadbackGuard();
    write(guard, snooze, { status: 200, body: { snoozed_until: "2026-12-05T09:00:00Z" } });
    const inbox = `${ORIGIN}/api/v1/inbox`;
    expect(get(guard, inbox)).toEqual({
      kind: "refuse",
      failure: readBack(snooze, "/api/v1/inbox", inbox),
    });
  });

  test("G20: the same snooze, then the Inbox of another project or as of a time before the write, fails, since the query is not read", () => {
    const guard = createReadbackGuard();
    write(guard, snooze, { status: 200, body: { snoozed_until: "2026-12-05T09:00:00Z" } });
    for (const query of ["?project=OPS", "?as_of=2026-12-01T00:00:00Z"]) {
      const inbox = `${ORIGIN}/api/v1/inbox${query}`;
      expect(get(guard, inbox)).toEqual({
        kind: "refuse",
        failure: readBack(snooze, "/api/v1/inbox", inbox),
      });
    }
  });

  test("G21: the same snooze, then GET /api/v1/asks/{id} of the snoozed ask, passes", () => {
    const guard = createReadbackGuard();
    write(guard, snooze, { status: 200, body: { snoozed_until: "2026-12-05T09:00:00Z" } });
    expect(get(guard, `/api/v1/asks/${ASK}`)).toEqual({ kind: "pass" });
  });

  test("G22: a comment answered 201, then GET /api/v1/events/log after the head before it, fails naming both", () => {
    const guard = createReadbackGuard();
    const request = comment("CORE-1", "Looks right.");
    write(guard, request, created(COMMENT));
    const log = `${ORIGIN}/api/v1/events/log?after=41`;
    expect(get(guard, log)).toEqual({
      kind: "refuse",
      failure: readBack(request, "/api/v1/events/log", log),
    });
  });

  const nav: StateRelations = { ancestors: { "CORE-2": ["CORE-1"] } };

  test("G23: in a state where CORE-2 is a child of CORE-1, a comment on CORE-2 answered 201, then GET /api/v1/issues/CORE-1, fails naming both", () => {
    const guard = createReadbackGuard();
    const request = comment("CORE-2", "Looks right.");
    write(guard, request, created(COMMENT), nav);
    const parent = `${ORIGIN}/api/v1/issues/CORE-1`;
    expect(get(guard, parent)).toEqual({
      kind: "refuse",
      failure: readBack(request, "/api/v1/issues/{key}", parent),
    });
    // The guard holds the commented issue as well as its ancestor.
    expect(get(guard, "/api/v1/issues/CORE-2").kind).toBe("refuse");
  });

  test("G24: the same state with an unrelated CORE-3, the same comment, then GET /api/v1/issues/CORE-3, passes", () => {
    const guard = createReadbackGuard();
    write(guard, comment("CORE-2", "Looks right."), created(COMMENT), nav);
    expect(get(guard, "/api/v1/issues/CORE-3")).toEqual({ kind: "pass" });
    expect(guard.failures()).toEqual([]);
  });

  test("G25: a comment on OPS-1 whose body cites dispatch://CORE-1, answered 201, then GET /api/v1/issues/CORE-1, fails naming both", () => {
    const guard = createReadbackGuard();
    const request = comment("OPS-1", "This waits on dispatch://CORE-1 first.");
    write(guard, request, created(COMMENT));
    const cited = `${ORIGIN}/api/v1/issues/CORE-1`;
    expect(get(guard, cited)).toEqual({
      kind: "refuse",
      failure: readBack(request, "/api/v1/issues/{key}", cited),
    });
    expect(get(guard, "/api/v1/issues/OPS-1").kind).toBe("refuse");
  });

  test("G26: the same comment with no citation, then GET /api/v1/issues/CORE-1, passes", () => {
    const guard = createReadbackGuard();
    write(guard, comment("OPS-1", "This waits on the other issue first."), created(COMMENT));
    expect(get(guard, "/api/v1/issues/CORE-1")).toEqual({ kind: "pass" });
    expect(guard.failures()).toEqual([]);
  });

  test("G27: an agent state with read_replies answered 200, then GET /api/v1/me/replies?kind=reply,agent, fails naming both", () => {
    const guard = createReadbackGuard();
    const request = {
      method: "PUT",
      url: `${ORIGIN}/api/v1/me/agents/${SESSION}/state`,
      body: { read_replies: [READ_REPLY] },
    };
    write(guard, request, { status: 200, body: {} });
    const replies = `${ORIGIN}/api/v1/me/replies?kind=reply%2Cagent`;
    expect(get(guard, replies)).toEqual({
      kind: "refuse",
      failure: readBack(request, "/api/v1/me/replies", replies),
    });

    // A read bound through the body's id list holds each id the list names and no other.
    const listed = createReadbackGuard(tableWithAListedRead());
    write(listed, request, { status: 200, body: {} });
    const reply = `${ORIGIN}/api/v1/comments/${READ_REPLY}`;
    expect(get(listed, reply)).toEqual({
      kind: "refuse",
      failure: readBack(request, "/api/v1/comments/{id}", reply),
    });
    expect(get(listed, `/api/v1/comments/${OTHER_COMMENT}`)).toEqual({ kind: "pass" });
  });
});
