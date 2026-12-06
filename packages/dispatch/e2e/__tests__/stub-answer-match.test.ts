/** The fixture's matcher (e2e/stub/answers/match.ts), row by row of plan section 5's table "The
 *  fixture's matcher": which entry served to a stubbed row answers one API request, or that none
 *  does, or that the row leaves it unanswered on purpose.
 *
 *  Each row builds its own row list, inventory and state, and hands them to the matcher, so no
 *  row depends on which families the registries hold. */
import { describe, expect, test } from "bun:test";

import { defineBuilder } from "../stub/answers/answer";
import { docFrames } from "../stub/answers/builders/doc";
import { meReplies } from "../stub/answers/builders/inbox";
import {
  agentReplayFrame,
  agentResponderFrame,
  eventsStartFrame,
  liveAgent,
  liveEventFrame,
  liveEvents,
} from "../stub/answers/builders/live";
import {
  createRowMatcher,
  createRowServer,
  type MatchOutcome,
  type RowMatcher,
} from "../stub/answers/match";
import { createReadbackGuard } from "../stub/answers/readback";
import { rowKey } from "../stub/answers/rows";
import { createRowSocketAnswerer } from "../stub/answers/sockets";
import type { RegisteredState } from "../stub/answers/states";
import {
  defineDocEntry,
  defineHttpEntry,
  defineLiveEntry,
  defineState,
  type FixtureRowAnswers,
  type InventoryEntry,
  type RowSpec,
  type UnansweredRoute,
} from "../stub/answers/types";

const FILE = "matcher.stub.e2e.ts";
const TITLE = "a row the matcher serves @pr";
/** The stub server's origin in one run; the matcher reads only a URL's path and query. */
const ORIGIN = "http://127.0.0.1:41733";

const state = defineState({
  id: "matcher",
  fixed: {
    first: "0b0e7f4e-1c55-4d4a-9a39-5d0d0a2f1e01",
    second: "0b0e7f4e-1c55-4d4a-9a39-5d0d0a2f1e02",
    issue: "CORE-1",
  },
  scene: (ids) => ids,
  make: async () => {
    throw new Error("the matcher's unit test makes no state on a server");
  },
});

const documentRead = defineBuilder(
  { name: "documentRead", route: "/api/v1/me/documents/{id}/read", method: "GET", status: 200 },
  { artifact_id: "00000000-0000-4000-8000-000000000000", version: null, read_at: null }
);

const issueStateMark = defineBuilder(
  { name: "issueStateMark", route: "/api/v1/me/issues/{key}/state", method: "PUT", status: 200 },
  { pinned: false, last_read_seq: 4, dismissed: null, seq: 5 }
);

const userState = defineBuilder(
  { name: "userState", route: "/api/v1/me/state", method: "GET", status: 200 },
  {}
);

const readFirst = defineHttpEntry(state, {
  id: "read-first",
  answer: (ids) => documentRead({ artifact_id: ids.first, version: 1 }),
  compare: [{ kind: "value", pointer: "/version" }],
  minted: [],
  request: (ids) => ({
    method: "GET",
    path: `/api/v1/me/documents/${ids.first}/read`,
    principal: { kind: "user", login: "alice" },
  }),
});

const readFirstAgain = defineHttpEntry(state, {
  id: "read-first-again",
  answer: (ids) => documentRead({ artifact_id: ids.first, version: 2 }),
  compare: [{ kind: "value", pointer: "/version" }],
  minted: [],
  request: (ids) => ({
    method: "GET",
    path: `/api/v1/me/documents/${ids.first}/read`,
    principal: { kind: "user", login: "alice" },
  }),
});

const readSecond = defineHttpEntry(state, {
  id: "read-second",
  answer: (ids) => documentRead({ artifact_id: ids.second, version: 7 }),
  compare: [{ kind: "value", pointer: "/version" }],
  minted: [],
  request: (ids) => ({
    method: "GET",
    path: `/api/v1/me/documents/${ids.second}/read`,
    principal: { kind: "user", login: "alice" },
  }),
});

const replies = defineHttpEntry(state, {
  id: "replies",
  answer: () => meReplies({ total: 3 }),
  compare: [{ kind: "value", pointer: "/total" }],
  minted: ["/as_of"],
  request: () => ({
    method: "GET",
    path: "/api/v1/me/replies",
    principal: { kind: "user", login: "alice" },
  }),
});

const repliesOfOne = defineHttpEntry(state, {
  id: "replies-of-one",
  answer: () => meReplies({ limit: 1 }),
  compare: [{ kind: "value", pointer: "/limit" }],
  minted: ["/as_of"],
  request: () => ({
    method: "GET",
    path: "/api/v1/me/replies",
    query: { kind: "reply,agent", limit: "1" },
    principal: { kind: "user", login: "alice" },
  }),
});

const markIssueRead = defineHttpEntry(state, {
  id: "mark-issue-read",
  answer: () => issueStateMark(),
  compare: [{ kind: "value", pointer: "/last_read_seq" }],
  minted: ["/seq"],
  request: (ids) => ({
    method: "PUT",
    path: `/api/v1/me/issues/${ids.issue}/state`,
    body: { last_read_seq: 4 },
    principal: { kind: "user", login: "alice" },
  }),
});

const readState = defineHttpEntry(state, {
  id: "read-state",
  answer: () => userState(),
  compare: [{ kind: "value", pointer: "" }],
  minted: [],
  request: () => ({
    method: "GET",
    path: "/api/v1/me/state",
    principal: { kind: "user", login: "alice" },
  }),
});

const testInventory: ReadonlyMap<string, InventoryEntry> = new Map(
  [readFirst, readFirstAgain, readSecond, replies, repliesOfOne, markIssueRead, readState].map(
    (entry) => [entry.id, entry]
  )
);
const testStates: ReadonlyMap<string, RegisteredState> = new Map([[state.id, state]]);

function matcherFor(
  entries: RowSpec["entries"],
  options: {
    readonly unanswered?: readonly UnansweredRoute[];
    readonly served?: FixtureRowAnswers;
    readonly listed?: boolean;
  } = {}
): RowMatcher {
  const row: RowSpec = {
    file: FILE,
    title: TITLE,
    state: state.id,
    entries,
    ...(options.unanswered === undefined ? {} : { unanswered: options.unanswered }),
  };
  return createRowMatcher({
    file: FILE,
    title: TITLE,
    ...(options.served === undefined ? {} : { served: options.served }),
    rows: options.listed === false ? new Map() : new Map([[rowKey(FILE, TITLE), row]]),
    inventory: testInventory,
    states: testStates,
  });
}

function answerBody(outcome: MatchOutcome): unknown {
  if (outcome.kind !== "answer") {
    throw new Error(`expected an answer, got ${JSON.stringify(outcome)}`);
  }
  if (outcome.answer.format !== "json") throw new Error("expected a JSON answer");
  return outcome.answer.body;
}

const firstUrl = `${ORIGIN}/api/v1/me/documents/${state.fixed.first}/read`;
const secondUrl = `${ORIGIN}/api/v1/me/documents/${state.fixed.second}/read`;

describe("the fixture's matcher (plan section 5)", () => {
  test("M1: a builder with one override answers its route with that field from the override and every other from the defaults", () => {
    const matcher = matcherFor(["replies"]);
    expect(
      answerBody(matcher.match({ method: "GET", url: `${ORIGIN}/api/v1/me/replies` }))
    ).toEqual({
      rows: [],
      total: 3,
      limit: 0,
      offset: 0,
      as_of: "2026-01-01T00:00:00Z",
    });
    expect(matcher.failures()).toEqual([]);
  });

  test("M2: two entries of one route with different path parameters each answer their own parameter", () => {
    const matcher = matcherFor(["read-first", "read-second"]);
    expect(answerBody(matcher.match({ method: "GET", url: secondUrl }))).toEqual({
      artifact_id: state.fixed.second,
      version: 7,
      read_at: null,
    });
    expect(answerBody(matcher.match({ method: "GET", url: firstUrl }))).toEqual({
      artifact_id: state.fixed.first,
      version: 1,
      read_at: null,
    });
    expect(matcher.failures()).toEqual([]);
  });

  test("M3: a list of two entries for one request answers it first, second, second", () => {
    const matcher = matcherFor([{ sequence: ["read-first", "read-first-again"] }]);
    const bodies = [1, 2, 3].map(() => answerBody(matcher.match({ method: "GET", url: firstUrl })));
    // toEqual, not toMatchObject: Bun 1.4.4's toMatchObject passes an array that holds one
    // object twice, which is what a list answering its first entry again would give.
    const answered = (version: number) => ({
      artifact_id: state.fixed.first,
      version,
      read_at: null,
    });
    expect(bodies).toEqual([answered(1), answered(2), answered(2)]);
    expect(matcher.failures()).toEqual([]);
  });

  test("M4: an entry naming a query does not answer its route with another query", () => {
    const matcher = matcherFor(["replies-of-one"]);
    const other = matcher.match({
      method: "GET",
      url: `${ORIGIN}/api/v1/me/replies?kind=reply%2Cagent&state=inbox`,
    });
    expect(other.kind).toBe("none");
    // The same query in another order is the query the entry names.
    const same = matcher.match({
      method: "GET",
      url: `${ORIGIN}/api/v1/me/replies?limit=1&kind=reply%2Cagent`,
    });
    expect(answerBody(same)).toMatchObject({ limit: 1 });
  });

  test("M5: a held entry answers its request only after the row releases it", () => {
    const matcher = matcherFor(["read-second", { hold: "read-first" }]);
    const held = matcher.match({ method: "GET", url: firstUrl });
    expect(held).toMatchObject({ kind: "held", entry: { id: "read-first" } });
    const heldAgain = matcher.match({ method: "GET", url: firstUrl });
    expect(heldAgain.kind).toBe("held");
    // Another entry of the row answers while the held one waits.
    expect(answerBody(matcher.match({ method: "GET", url: secondUrl }))).toMatchObject({
      version: 7,
    });

    const released = matcher.release("read-first");
    expect(released.map(({ ticket }) => ticket)).toEqual([
      held.kind === "held" ? held.ticket : -1,
      heldAgain.kind === "held" ? heldAgain.ticket : -1,
    ]);
    expect(released.map(({ answer }) => answer.format === "json" && answer.body)).toEqual([
      { artifact_id: state.fixed.first, version: 1, read_at: null },
      { artifact_id: state.fixed.first, version: 1, read_at: null },
    ]);
    expect(answerBody(matcher.match({ method: "GET", url: firstUrl }))).toMatchObject({
      version: 1,
    });
    expect(() => matcher.release("read-second")).toThrow(
      `row ${FILE} › ${TITLE} releases read-second, which it is not served held.`
    );
    expect(matcher.failures()).toEqual([]);
  });

  test("M6: an API request no entry answers and no unanswered line names is not answered, and the row fails naming its method and URL", () => {
    const matcher = matcherFor(["read-first"]);
    const url = `${ORIGIN}/api/v1/projects`;
    const outcome = matcher.match({ method: "GET", url });
    const failure = `row ${FILE} › ${TITLE}: GET ${url} has no answer: no entry the row is served answers it, and the row leaves no such request unanswered.`;
    expect(outcome).toEqual({ kind: "none", failure });
    expect(matcher.failures()).toEqual([failure]);
  });

  test("M7: an entry not in inventory.ts is refused when it is served, naming the entry", () => {
    const stranger = defineHttpEntry(state, {
      id: "stranger",
      answer: () => userState(),
      compare: [{ kind: "value", pointer: "" }],
      minted: [],
      request: () => ({
        method: "GET",
        path: "/api/v1/me/state",
        principal: { kind: "user", login: "alice" },
      }),
    });
    // The same id as an inventory entry, but not the object the inventory holds.
    const copy = { ...readFirst };
    const matcher = matcherFor(["stranger", "read-first"], {
      served: { entries: [stranger, copy] },
    });
    const strangerFailure = `row ${FILE} › ${TITLE} is served stranger, which e2e/stub/answers/inventory.ts does not hold.`;
    const copyFailure = `row ${FILE} › ${TITLE} is served an entry named read-first that is not the entry e2e/stub/answers/inventory.ts holds under that name.`;
    expect(matcher.failures()).toEqual([strangerFailure, copyFailure]);
    expect(matcher.match({ method: "GET", url: `${ORIGIN}/api/v1/me/state` })).toEqual({
      kind: "refused",
      failure: strangerFailure,
    });
    expect(matcher.match({ method: "GET", url: firstUrl })).toEqual({
      kind: "refused",
      failure: copyFailure,
    });
  });

  test("M8: live entries for two views answer a subscribe to each with that view's frames in order, under the page's subscription id", async () => {
    const sessionId = "019a5200-0008-7a00-8000-000000000008";
    const liveState = defineState({
      id: "matcher-live",
      fixed: { person: "alice", sessionId },
      scene: (ids) => ({ person: ids.person, sessionId: ids.sessionId }),
      make: async () => ({ person: "alice", sessionId }),
    });

    const agentEntry = defineLiveEntry(liveState, {
      id: "live-agent-view",
      answer: (ids) =>
        liveAgent([
          agentResponderFrame({ v: 1, responding: true }),
          agentReplayFrame({
            v: 1,
            session_id: ids.sessionId,
            frames: [
              {
                v: 1,
                seq: 1,
                kind: "message",
                message: {
                  id: "u1",
                  role: "user",
                  at: 1000,
                  streaming: false,
                  parts: [{ type: "text", text: "Status?" }],
                },
              },
            ],
          }),
        ]),
      compare: [
        { kind: "value", pointer: "/0/event" },
        { kind: "value", pointer: "/1/event" },
      ],
      minted: ["/0/sub", "/1/sub"],
      request: (ids) => ({
        subscribe: {
          type: "subscribe",
          sub: "agent-default",
          view: { kind: "agent", session_id: ids.sessionId },
        },
        principal: { kind: "user", login: ids.person },
      }),
    });

    const eventsEntry = defineLiveEntry(liveState, {
      id: "live-events-view",
      answer: () =>
        liveEvents([
          eventsStartFrame({ since: "192", replay_complete: true }),
          liveEventFrame({
            id: "193",
            event: {
              id: 193,
              issue_key: "CORE-1",
              artifact_id: null,
              project: "CORE",
              seq: 1,
              type: "user_state.updated",
              actor: { kind: "user", id: "alice" },
              notify: false,
              created_at: "2026-10-14T09:30:00Z",
              payload: { login: "alice", changed: ["last_read_seq"] },
            },
          }),
        ]),
      compare: [
        { kind: "value", pointer: "/0/type" },
        { kind: "value", pointer: "/1/id" },
      ],
      minted: ["/0/sub", "/1/sub"],
      request: (ids) => ({
        subscribe: {
          type: "subscribe",
          sub: "events-default",
          view: { kind: "events" },
        },
        principal: { kind: "user", login: ids.person },
      }),
    });

    const liveStates = new Map<string, RegisteredState>([[liveState.id, liveState]]);
    const liveInventory = new Map<string, InventoryEntry>([
      [agentEntry.id, agentEntry],
      [eventsEntry.id, eventsEntry],
    ]);
    const liveRows = new Map<string, RowSpec>([
      [
        rowKey(FILE, TITLE),
        { file: FILE, title: TITLE, state: liveState.id, entries: [agentEntry.id, eventsEntry.id] },
      ],
    ]);

    // The HTTP matcher accepts both live entries with no failures.
    const matcher = createRowMatcher({
      file: FILE,
      title: TITLE,
      rows: liveRows,
      inventory: liveInventory,
      states: liveStates,
    });
    expect(matcher.failures()).toEqual([]);

    expect(matcher.served).toEqual([agentEntry, eventsEntry]);
    const answerer = await createRowSocketAnswerer(matcher.served, { states: liveStates });

    // Subscribe to the agent view under the page's subscription id "page-agent-9".
    const agentReply = answerer
      .answer(
        { kind: "live" },
        JSON.stringify({
          type: "subscribe",
          sub: "page-agent-9",
          view: { kind: "agent", session_id: sessionId },
        })
      )
      .map((frame) => JSON.parse(frame as string));
    expect(agentReply.map((frame) => frame.type)).toEqual(["agent", "agent"]);
    expect(agentReply).toEqual([
      { type: "agent", sub: "page-agent-9", event: "responder", data: { v: 1, responding: true } },
      {
        type: "agent",
        sub: "page-agent-9",
        event: "replay",
        data: {
          v: 1,
          session_id: sessionId,
          frames: [
            {
              v: 1,
              seq: 1,
              kind: "message",
              message: {
                id: "u1",
                role: "user",
                at: 1000,
                streaming: false,
                parts: [{ type: "text", text: "Status?" }],
              },
            },
          ],
        },
      },
    ]);

    // Subscribe to the events view under the page's subscription id "page-events-4".
    const eventsRaw = answerer.answer(
      { kind: "live" },
      JSON.stringify({ type: "subscribe", sub: "page-events-4", view: { kind: "events" } })
    );
    const eventsReply = eventsRaw.map((frame) => JSON.parse(frame as string));
    expect(eventsReply.map((frame) => [frame.type, frame.sub])).toEqual([
      ["events_start", "page-events-4"],
      ["event", "page-events-4"],
    ]);
    expect(eventsReply[0].since).toBe("192");
    expect(eventsReply[1].id).toBe("193");
  });

  test("missing ids fail resolution without serving a shortened sequence to HTTP or sockets", async () => {
    for (const entries of [
      ["missing-entry"],
      [{ sequence: ["read-first", "missing-entry", "read-first-again"] }],
      [{ hold: "missing-entry" }],
    ] as const) {
      const matcher = matcherFor(entries);
      expect(matcher.served).toEqual([]);
      expect(matcher.failures()).toEqual([
        `row ${FILE} › ${TITLE}: its list names missing-entry, which e2e/stub/answers/inventory.ts does not hold.`,
      ]);
      const answerer = await createRowSocketAnswerer(matcher.served, { defaults: false });
      expect(
        answerer.answer(
          { kind: "live" },
          JSON.stringify({ type: "subscribe", sub: "missing", view: { kind: "events" } })
        )
      ).toEqual([]);
    }
  });

  test("row resolution rejects socket holds, including untyped fixture input", () => {
    const doc = defineDocEntry(state, {
      id: "held-doc",
      answer: () => docFrames(),
      compare: [{ kind: "value", pointer: "/content" }],
      minted: [],
      request: () => ({
        artifactId: docFrames().artifactId,
        principal: { kind: "user", login: "alice" },
      }),
    });
    const live = defineLiveEntry(state, {
      id: "held-live",
      answer: () => liveEvents([eventsStartFrame()]),
      compare: [{ kind: "value", pointer: "/0/type" }],
      minted: [],
      request: () => ({
        subscribe: { type: "subscribe", sub: "s", view: { kind: "events" } },
        principal: { kind: "user", login: "alice" },
      }),
    });
    for (const entry of [doc, live]) {
      const row: RowSpec = {
        file: FILE,
        title: TITLE,
        state: state.id,
        entries: [{ hold: entry.id }],
      };
      for (const served of [undefined, { entries: [{ hold: entry }] }]) {
        const matcher = createRowMatcher({
          file: FILE,
          title: TITLE,
          rows: new Map([[rowKey(FILE, TITLE), row]]),
          inventory: new Map<string, InventoryEntry>([[entry.id, entry]]),
          states: testStates,
          ...(served === undefined ? {} : { served: served as unknown as FixtureRowAnswers }),
        });
        expect(matcher.served).toEqual([]);
        expect(matcher.failures()).toEqual([
          `row ${FILE} › ${TITLE}: cannot hold ${entry.kind} entry ${entry.id}; only HTTP entries can be held.`,
        ]);
      }
    }
  });
  test("M9: a request the row leaves unanswered is not answered, fails nothing, and a write so left records nothing for the guard", () => {
    const route: UnansweredRoute = "PUT /api/v1/me/issues/{key}/state";
    const write = {
      method: "PUT",
      url: `${ORIGIN}/api/v1/me/issues/CORE-1/state`,
      body: { last_read_seq: 4 },
    };
    const read = { method: "GET", url: `${ORIGIN}/api/v1/me/state` };

    const matcher = matcherFor(["read-state"], { unanswered: [route] });
    expect(matcher.match(write)).toEqual({ kind: "unanswered", declared: route });
    expect(matcher.failures()).toEqual([]);

    // Through the fixture's whole decision: the write is aborted, the guard records nothing, so
    // the state read the table names for that write is answered.
    const left = createRowServer(
      matcherFor(["read-state"], { unanswered: [route] }),
      createReadbackGuard()
    );
    expect(left.serve(write)).toEqual({ action: "abort" });
    expect(left.serve(read)).toMatchObject({ action: "fulfil" });
    expect(left.failures()).toEqual([]);

    // The same write answered by an entry is recorded, and the same read is then refused.
    const answered = createRowServer(
      matcherFor(["mark-issue-read", "read-state"]),
      createReadbackGuard()
    );
    expect(answered.serve(write)).toMatchObject({ action: "fulfil" });
    expect(answered.serve(read)).toEqual({ action: "abort" });
    expect(answered.failures()).toEqual([
      `A stubbed row may not read back its own write: PUT ${write.url} changes /api/v1/me/state, and this row read ${read.url} after it.`,
    ]);
  });

  test("M11: a row with no list in rows/ fails at its first request, naming its file and title", () => {
    const matcher = matcherFor(["read-first"], { listed: false });
    const failure = `row ${FILE} › ${TITLE} has no list in e2e/stub/answers/rows/, so it is served nothing: a stubbed row is served only the entries its list names.`;
    expect(matcher.match({ method: "GET", url: firstUrl })).toEqual({ kind: "refused", failure });
    expect(matcher.failures()).toEqual([failure]);
  });

  test("M11: a row served an entry its list does not name fails at a request that entry answers, naming its file, its title and the entry", () => {
    const matcher = matcherFor(["read-first"], { served: { entries: [readFirst, readSecond] } });
    const failure = `row ${FILE} › ${TITLE} is served read-second, which its list in e2e/stub/answers/rows/ does not name.`;
    expect(matcher.failures()).toEqual([failure]);
    expect(matcher.match({ method: "GET", url: secondUrl })).toEqual({
      kind: "refused",
      failure,
    });
    // The entry the list names still answers.
    expect(answerBody(matcher.match({ method: "GET", url: firstUrl }))).toMatchObject({
      version: 1,
    });
  });
});
