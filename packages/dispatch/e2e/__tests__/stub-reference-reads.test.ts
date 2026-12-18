/** The read of several records (`GET /api/v1/reference-reads`) as a stubbed row is served it
 *  (e2e/stub/answers/reference-reads.ts and the matcher in e2e/stub/answers/match.ts).
 *
 *  A page batches the reads its surfaces ask within one tick, in the order they asked, and the
 *  margin's ask card and a document's link titles ask in either order or in separate ticks. The
 *  server answers each read alone, so a row's entry of the route answers any batch of the reads it
 *  names, in any order, from the members its single-read entries answer, and no other request. */
import { describe, expect, test } from "bun:test";
import { REFERENCE_TARGETS_MAX } from "@legion/contracts/dispatch-api-constants";

import { askThread } from "../stub/answers/builders/asks";
import { issueReferenceSummary, issueSummaryNotFound } from "../stub/answers/builders/issues";
import { createRowMatcher, type MatchOutcome, type RowMatcher } from "../stub/answers/match";
import {
  deriveReferenceReads,
  READS_ROUTE,
  type ReadMember,
} from "../stub/answers/reference-reads";
import { rowKey } from "../stub/answers/rows";
import type { RegisteredState } from "../stub/answers/states";
import {
  defineHttpEntry,
  defineState,
  type HttpInventoryEntry,
  type InventoryEntry,
  type RowSpec,
} from "../stub/answers/types";

const FILE = "reads.stub.e2e.ts";
const TITLE = "a row whose page reads several records at once @pr";
const ORIGIN = "http://127.0.0.1:41733";
const ALICE = { kind: "user", login: "alice" } as const;

const state = defineState({
  id: "reference-reads",
  fixed: { ask: "fd09f95c-674b-4068-a14b-064807e76f80", issue: "CORE-1", other: "OPS-7" },
  scene: (ids) => ids,
  make: async () => {
    throw new Error("this unit test makes no state on a server");
  },
});

/** A read of the reader's at `path` and `query`, answered an issue summary titled `id`. */
const summaryEntry = (id: string, path: string, query?: Readonly<Record<string, string>>) =>
  defineHttpEntry(state, {
    id,
    answer: () => issueReferenceSummary({ title: id }),
    compare: [{ kind: "value", pointer: "/title" }],
    minted: [],
    request: () => ({
      method: "GET",
      path,
      ...(query === undefined ? {} : { query }),
      principal: ALICE,
    }),
  });

const askRead = defineHttpEntry(state, {
  id: "reads-ask",
  answer: (ids) => askThread({ ask: { ...askThread().body.ask, id: ids.ask } }),
  compare: [{ kind: "value", pointer: "/ask/id" }],
  minted: ["/ask/created_at"],
  request: (ids) => ({ method: "GET", path: `/api/v1/asks/${ids.ask}`, principal: ALICE }),
});
const summaryRead = summaryEntry("reads-summary", `/api/v1/issues/${state.fixed.issue}/summary`);
const missingRead = defineHttpEntry(state, {
  id: "reads-missing",
  answer: () => issueSummaryNotFound(),
  compare: [{ kind: "value", pointer: "/code" }],
  minted: [],
  request: (ids) => ({
    method: "GET",
    path: `/api/v1/issues/${ids.other}/summary`,
    principal: ALICE,
  }),
});
const queryRead = summaryEntry("reads-query", "/api/v1/issues/CORE-9/summary", { a: "1", b: "2" });

const reads = deriveReferenceReads(state, "reads-of-three", [askRead, summaryRead, missingRead]);
const queryReads = deriveReferenceReads(state, "reads-of-one-query", [queryRead]);

const entries = [askRead, summaryRead, missingRead, queryRead, reads, queryReads];
const inventory: ReadonlyMap<string, InventoryEntry> = new Map(
  entries.map((entry) => [entry.id, entry])
);
const states: ReadonlyMap<string, RegisteredState> = new Map([[state.id, state]]);

function matcherFor(entries: RowSpec["entries"]): RowMatcher {
  const row: RowSpec = { file: FILE, title: TITLE, state: state.id, entries };
  return createRowMatcher({
    file: FILE,
    title: TITLE,
    rows: new Map([[rowKey(FILE, TITLE), row]]),
    inventory,
    states,
  });
}

const ask = `/api/v1/asks/${state.fixed.ask}`;
const summary = `/api/v1/issues/${state.fixed.issue}/summary`;
const missing = `/api/v1/issues/${state.fixed.other}/summary`;

/** The URL of a read of several records naming `named`, as the page's client writes it. */
const address = (...named: string[]) =>
  `${ORIGIN}${READS_ROUTE}?${named.map((read) => new URLSearchParams({ read })).join("&")}`;

function answerBody(outcome: MatchOutcome): unknown {
  if (outcome.kind !== "answer") {
    throw new Error(`expected an answer, got ${JSON.stringify(outcome)}`);
  }
  if (outcome.answer.format !== "json") throw new Error("expected a JSON answer");
  return outcome.answer.body;
}

function member(entry: HttpInventoryEntry, read: string): ReadMember {
  const answer = entry.answer(state.fixed);
  if (answer.format !== "json") throw new Error(`${entry.id} answers no JSON`);
  return { read, status: answer.status, body: answer.body as Record<string, unknown> };
}

const page = (...items: ReadMember[]) => ({
  items,
  limit: REFERENCE_TARGETS_MAX,
  offset: 0,
  total: items.length,
});

describe("a read of several records", () => {
  test("R1: the value test sends the entry's reads whole, in its bases' order, and is answered each base's member", () => {
    expect(reads.request(state.fixed)).toMatchObject({
      method: "GET",
      path: READS_ROUTE,
      query: { read: [ask, summary, missing] },
      principal: ALICE,
    });
    const entire = matcherFor([reads.id]).match({
      method: "GET",
      url: address(ask, summary, missing),
    });
    expect(answerBody(entire)).toEqual(
      page(member(askRead, ask), member(summaryRead, summary), member(missingRead, missing))
    );
    expect(reads.compare).toContainEqual({ kind: "value", pointer: "/items/1/body/title" });
    expect(reads.compare).toContainEqual({ kind: "value", pointer: "/items/2/status" });
    expect(reads.minted).toEqual(["/items/0/body/ask/created_at"]);
  });

  test("R2: the entry answers its reads in another order, each member where the page named its read", () => {
    const matcher = matcherFor([reads.id]);
    const outcome = matcher.match({ method: "GET", url: address(missing, summary, ask) });
    expect(answerBody(outcome)).toEqual(
      page(member(missingRead, missing), member(summaryRead, summary), member(askRead, ask))
    );
    expect(matcher.failures()).toEqual([]);
  });

  test("R3: the entry answers its reads one at a time, and two of them together, each batch its own page", () => {
    const matcher = matcherFor([reads.id]);
    expect(answerBody(matcher.match({ method: "GET", url: address(ask) }))).toEqual(
      page(member(askRead, ask))
    );
    expect(answerBody(matcher.match({ method: "GET", url: address(summary, missing) }))).toEqual(
      page(member(summaryRead, summary), member(missingRead, missing))
    );
    expect(matcher.failures()).toEqual([]);
  });

  test("R4: a read whose query the page writes in another order is the member of that read, named as the page wrote it", () => {
    const asked = "/api/v1/issues/CORE-9/summary?b=2&a=1";
    const outcome = matcherFor([queryReads.id]).match({ method: "GET", url: address(asked) });
    expect(answerBody(outcome)).toEqual(page(member(queryRead, asked)));
  });

  test("R5: a read the entry does not name, a read named twice, a parameter beside the reads and another method have no answer", () => {
    const matcher = matcherFor([reads.id]);
    const outcomes = [
      matcher.match({ method: "GET", url: address(summary, "/api/v1/issues/CORE-2/summary") }),
      matcher.match({ method: "GET", url: address(summary, summary) }),
      matcher.match({ method: "GET", url: `${address(summary)}&limit=1` }),
      matcher.match({ method: "GET", url: `${ORIGIN}${READS_ROUTE}` }),
      matcher.match({ method: "POST", url: address(summary) }),
    ];
    expect(outcomes.map((outcome) => outcome.kind)).toEqual(Array(5).fill("none"));
  });

  test("R6: a held entry answers each request it held with that request's own batch once the row releases it", () => {
    const matcher = matcherFor([{ hold: reads.id }]);
    const held = [
      matcher.match({ method: "GET", url: address(summary) }),
      matcher.match({ method: "GET", url: address(missing, ask) }),
    ];
    expect(held.map((outcome) => outcome.kind)).toEqual(["held", "held"]);
    const released = matcher.release(reads.id);
    expect(released.map(answerBody)).toEqual([
      page(member(summaryRead, summary)),
      page(member(missingRead, missing), member(askRead, ask)),
    ]);
    expect(answerBody(matcher.match({ method: "GET", url: address(ask) }))).toEqual(
      page(member(askRead, ask))
    );
  });

  test("R7: an entry naming one read twice, more reads than one request takes, a base of another state or one that sends headers of its own is refused", () => {
    expect(() => deriveReferenceReads(state, "twice", [summaryRead, summaryRead])).toThrow(
      "twice names one read twice: reads-summary and reads-summary"
    );
    const many = Array.from({ length: REFERENCE_TARGETS_MAX + 1 }, (_, index) =>
      summaryEntry(`reads-many-${index}`, `/api/v1/issues/CORE-${index}/summary`)
    ) as [HttpInventoryEntry, ...HttpInventoryEntry[]];
    expect(() => deriveReferenceReads(state, "many", many)).toThrow(
      `many names ${REFERENCE_TARGETS_MAX + 1} reads, past the ${REFERENCE_TARGETS_MAX} a request takes`
    );
    const elsewhere = defineState({
      id: "elsewhere",
      fixed: state.fixed,
      scene: (ids) => ids,
      make: state.make,
    });
    expect(() => deriveReferenceReads(elsewhere, "elsewhere-reads", [summaryRead])).toThrow(
      "reads-summary is not an entry of state elsewhere"
    );
    const withHeader: HttpInventoryEntry = {
      ...summaryRead,
      id: "reads-with-header",
      request: (ids) => ({ ...summaryRead.request(ids), headers: { "Dispatch-Asks": "1" } }),
    };
    expect(() => deriveReferenceReads(state, "headed", [withHeader])).toThrow(
      "reads-with-header sends headers of its own, which the read of several records does not send"
    );
  });
});
