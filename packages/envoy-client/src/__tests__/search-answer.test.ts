import { describe, expect, test } from "bun:test";
import {
  dispatchToolSpecs,
  SEARCH_BROADENED_NOTICE,
  SEARCH_DEGRADED_EMBEDDER_UNAVAILABLE,
  SEARCH_DEGRADED_INDEXES_BUILDING,
  SEARCH_DEGRADED_MEANING_PARTIAL,
  SEARCH_DEGRADED_MEANING_TIMEOUT,
  SEARCH_OPERATOR_PHRASE,
  type SearchAsk,
  type SearchResponse,
  type SearchResult,
} from "@legion/contracts";
import { type SearchAnswerRead, searchAnswer } from "../search-answer";
import { fakeSearchResponse } from "./fake-search-response";

const hit: SearchResult = {
  kind: "comment",
  owner: { kind: "issue", key: "LEGION-2", title: "Astrolabe", status: "triage" },
  id: "comment-2",
  snippet: "Comment about <mark>astrolabe</mark>",
  rank: 0.5,
  href: "/issues/LEGION-2/spec#comment-2",
};

/** `fakeSearchResponse`'s overrides type excludes `degraded` (it is not a paging field), so a
 * degraded fixture is built by spreading it on afterward - `SearchResponse.degraded` is optional,
 * so this is still a valid `SearchResponse`. */
function degradedResponse(
  results: readonly SearchResult[],
  overrides: Parameters<typeof fakeSearchResponse>[1] = {}
): SearchResponse {
  return {
    ...fakeSearchResponse(results, overrides),
    degraded: SEARCH_DEGRADED_EMBEDDER_UNAVAILABLE,
  };
}

describe("searchAnswer: degraded wording", () => {
  // LEGION-549's acceptance criterion ("with the embedder down, search answers with keyword
  // results and says it did") is a server-side behavior proven in Go
  // (TestSearchAnswersKeywordOnlyWhenTheEmbedderFails); this is the client-side half - that the
  // tool's own text and details surface the degraded flag the server sends, which was previously
  // untested at this layer (round-1/round-2 review, carried open through round 3).

  test("names the degraded reason in the text and carries it in details, with results", () => {
    const search = degradedResponse([hit], { took_ms: 9 });
    const { text, details } = searchAnswer(search, "astrolabe", undefined, "http://dispatch.test");

    expect(text).toContain(
      "Searched by keyword only: meaning search was unavailable for this request."
    );
    // The degraded line follows the count line and precedes the first result line.
    expect(text.split("\n")).toEqual([
      '1 result for "astrolabe" (9 ms)',
      "Searched by keyword only: meaning search was unavailable for this request.",
      "LEGION-2 [triage] Astrolabe - comment: Comment about **astrolabe** -> http://dispatch.test/issues/LEGION-2/spec#comment-2",
    ]);
    expect(details.degraded).toBe(SEARCH_DEGRADED_EMBEDDER_UNAVAILABLE);
  });

  test("labels keyword results after the meaning statement times out", () => {
    const search = { ...fakeSearchResponse([hit]), degraded: "meaning_timeout" };
    const { text, details } = searchAnswer(search, "astrolabe", undefined, "http://dispatch.test");
    expect(text).toContain("Searched by keyword only: meaning search timed out.");
    expect(details.degraded).toBe("meaning_timeout");
  });

  test("labels results read around a search index still being built", () => {
    const search = { ...fakeSearchResponse([hit]), degraded: SEARCH_DEGRADED_INDEXES_BUILDING };
    const { text, details } = searchAnswer(search, "astrolabe", undefined, "http://dispatch.test");
    expect(text).toContain(
      "Search indexes are still being built after a deploy: keyword results may miss or misrank items."
    );
    expect(details.degraded).toBe(SEARCH_DEGRADED_INDEXES_BUILDING);
  });

  test("labels results whose meaning search skipped a project's documents and comments", () => {
    const search = { ...fakeSearchResponse([hit]), degraded: SEARCH_DEGRADED_MEANING_PARTIAL };
    const { text, details } = searchAnswer(search, "astrolabe", undefined, "http://dispatch.test");
    expect(text).toContain(
      "A project's meaning index is not ready yet: its documents and comments were searched by keyword only, and other kinds and projects by meaning."
    );
    expect(details.degraded).toBe(SEARCH_DEGRADED_MEANING_PARTIAL);
  });

  test("a busy search's answer prints the keyword-only warning that released clients print", () => {
    // A search that found every meaning-search slot held answers its keyword hits alone, marked
    // with the value Dispatch answers it with (packages/envoy's
    // TestSearchWithEverySlotHeldAnswersByKeywordsMarkedKeywordOnly). Clients already released look
    // `degraded` up in a map of two values, the one below and meaning_timeout, with the words
    // below, and drop any other value from both their text and their details, so a value of its
    // own would reach them as no warning at all. This formatter keeps that map and that lookup
    // unchanged, so what it prints here is what they print.
    const busy = "embedder_unavailable";
    const search = { ...fakeSearchResponse([hit], { took_ms: 9 }), degraded: busy };
    const { text, details } = searchAnswer(search, "astrolabe", undefined, "http://dispatch.test");
    expect(text.split("\n").slice(0, 2)).toEqual([
      '1 result for "astrolabe" (9 ms)',
      "Searched by keyword only: meaning search was unavailable for this request.",
    ]);
    expect(details.degraded).toBe(busy);
    // The constant Dispatch's Go value is generated from is that released string.
    expect(SEARCH_DEGRADED_EMBEDDER_UNAVAILABLE).toBe(busy);
  });

  test("labels keyword results at a cut after the meaning statement times out", () => {
    // `dispatch search --as-of` hands searchAnswer the cut; a search at a cut whose meaning
    // statement ran out answers its keyword hits at the cut marked as one of the present does.
    // A hit at a cut can leave out its snippet (`Dispatch-As-Of-Absent`), and its line then names
    // the cut in the snippet's place, under the same notice.
    const cut = "2026-11-15T16:30:00Z";
    const { snippet: _snippet, ...leftOut } = hit;
    const search = {
      ...fakeSearchResponse([leftOut as SearchResult], { took_ms: 9 }),
      degraded: SEARCH_DEGRADED_MEANING_TIMEOUT,
    };
    const { text, details } = searchAnswer(
      search,
      "astrolabe",
      undefined,
      "http://dispatch.test",
      cut
    );
    expect(text.split("\n")).toEqual([
      '1 result for "astrolabe" (9 ms)',
      "Searched by keyword only: meaning search timed out.",
      `LEGION-2 [triage] Astrolabe - comment: snippet left out at ${cut} -> http://dispatch.test/issues/LEGION-2/spec#comment-2`,
    ]);
    expect(details.degraded).toBe(SEARCH_DEGRADED_MEANING_TIMEOUT);
  });

  test("names the degraded reason even when the fallback finds nothing", () => {
    const search = degradedResponse([]);
    const { text, details } = searchAnswer(
      search,
      "quarterly budget notes",
      undefined,
      "http://dispatch.test"
    );

    expect(text).toBe(
      [
        'No results for "quarterly budget notes".',
        "Searched by keyword only: meaning search was unavailable for this request.",
      ].join("\n")
    );
    expect(details.degraded).toBe(SEARCH_DEGRADED_EMBEDDER_UNAVAILABLE);
  });

  test("names the degraded reason on a legacy no-paging response too", () => {
    // A Dispatch that predates search paging still answers `degraded`: this is the response shape
    // search-answer.ts's `typeof search.total !== "number"` branch handles, whose own degraded
    // line was also never exercised by a test before this file. Such a Dispatch answers no
    // `query` reading and no applied `filters` either, since both arrived after paging did. The
    // type below is that arm of `SearchAnswerRead` itself - the one `searchAnswer` reads a legacy
    // Dispatch with, named by excluding the paged arm - rather than a second copy of its shape.
    const search: Exclude<SearchAnswerRead, SearchResponse> = {
      results: [hit],
      took_ms: 5,
      degraded: SEARCH_DEGRADED_EMBEDDER_UNAVAILABLE,
    };
    const { text, details } = searchAnswer(search, "astrolabe", undefined, "http://dispatch.test");

    expect(text.split("\n")[0]).toBe('1 result for "astrolabe" (5 ms)');
    expect(text).toContain(
      "Searched by keyword only: meaning search was unavailable for this request."
    );
    expect(details.degraded).toBe(SEARCH_DEGRADED_EMBEDDER_UNAVAILABLE);
  });

  test("omits the degraded line and the details field entirely when meaning search ran normally", () => {
    const search = fakeSearchResponse([hit], { took_ms: 9 });
    const { text, details } = searchAnswer(search, "astrolabe", undefined, "http://dispatch.test");

    expect(text).not.toContain("keyword only");
    expect(details).not.toHaveProperty("degraded");
  });
});

/** An ask hit on LEGION-3 standing as `ask` says; no `ask` at all is a Dispatch that predates it. */
function askHit(ask?: SearchAsk): SearchResult {
  return {
    kind: "ask",
    owner: { kind: "issue", key: "LEGION-3", title: "Sextant", status: "in_progress" },
    id: "ask-3",
    snippet: "Which <mark>sextant</mark> mirror?",
    rank: 0.5,
    href: "/issues/LEGION-3/ask/ask-3",
    ...(ask === undefined ? {} : { ask }),
  };
}

const askHeader = '1 result for "sextant" (4 ms)';
const askLine =
  "LEGION-3 [in_progress] Sextant - ask: Which **sextant** mirror? -> http://dispatch.test/issues/LEGION-3/ask/ask-3";

function searchText(result: SearchResult): string[] {
  const search = fakeSearchResponse([result], { took_ms: 4 });
  return searchAnswer(search, "sextant", undefined, "http://dispatch.test").text.split("\n");
}

describe("searchAnswer: where an ask hit stands", () => {
  test("an answered ask with no option chosen names who answered, when, and none chosen", () => {
    const lines = searchText(
      askHit({
        state: "answered",
        answer: { user: "ada@example.com", selected: [], text: "The silvered one.", at: "t1" },
      })
    );

    expect(lines).toEqual([
      askHeader,
      askLine,
      "  Answered by ada@example.com at t1 · options chosen: none",
      "  Answer text: The silvered one.",
    ]);
  });

  // A server may send `selected: null` rather than an empty list; the hit reads as one with no
  // option chosen, and still shows the answer's text.
  test("an answered ask whose selected is null reads as none chosen and keeps its text", () => {
    const lines = searchText(
      askHit({
        state: "answered",
        answer: { user: "ada@example.com", selected: null, text: "The silvered one.", at: "t1" },
      })
    );

    expect(lines).toEqual([
      askHeader,
      askLine,
      "  Answered by ada@example.com at t1 · options chosen: none",
      "  Answer text: The silvered one.",
    ]);
  });

  test("an answered ask lists its options and indents every later line of its text", () => {
    const lines = searchText(
      askHit({
        state: "answered",
        answer: {
          user: "ada@example.com",
          selected: ["Silvered", "Half-silvered"],
          text: "Both work.\nPrefer the silvered one.\n\nAsk again in spring.",
          at: "t1",
        },
      })
    );

    expect(lines).toEqual([
      askHeader,
      askLine,
      "  Answered by ada@example.com at t1 · options chosen: Silvered, Half-silvered",
      "  Answer text: Both work.",
      "    Prefer the silvered one.",
      "    ",
      "    Ask again in spring.",
    ]);
  });

  test("an answered ask with an empty or null text reads none", () => {
    for (const text of ["", null]) {
      const lines = searchText(
        askHit({
          state: "answered",
          answer: { user: "ada@example.com", selected: ["Silvered"], text, at: "t1" },
        })
      );

      expect(lines).toEqual([
        askHeader,
        askLine,
        "  Answered by ada@example.com at t1 · options chosen: Silvered",
        "  Answer text: none",
      ]);
    }
  });

  test("a resolved ask with no answer says so and names the actor as the tools do", () => {
    const lines = searchText(
      askHit({
        state: "resolved",
        resolution: {
          kind: "retracted",
          reason: "Asked on the wrong issue.",
          actor: {
            kind: "session",
            id: "sess-1",
            service: "system:serviceaccount:legion:legion-worker",
          },
          at: "t2",
        },
      })
    );

    expect(lines).toEqual([
      askHeader,
      askLine,
      "  Closed with no answer: retracted by session sess-1 (as legion/legion-worker) at t2: Asked on the wrong issue.",
    ]);
  });

  test("a resolved ask with a last answer shows the closing and then that answer", () => {
    const lines = searchText(
      askHit({
        state: "resolved",
        resolution: {
          kind: "resolved",
          reason: "Settled in the spec.",
          actor: { kind: "user", id: "ada@example.com" },
          at: "t3",
        },
        answer: { user: "ada@example.com", selected: [], text: "Silvered.", at: "t1" },
      })
    );

    expect(lines).toEqual([
      askHeader,
      askLine,
      "  Closed after an answer: resolved by user ada@example.com at t3: Settled in the spec.",
      "  Last answer by ada@example.com at t1 · options chosen: none",
      "  Answer text: Silvered.",
    ]);
  });

  test("a closing reason's later lines are indented under the hit, as an answer's are", () => {
    const resolution = {
      kind: "resolved" as const,
      reason: "Settled in the spec.\r\nSee the ask block.\n\nNo further work.",
      actor: { kind: "user" as const, id: "ada@example.com" },
      at: "t3",
    };

    expect(searchText(askHit({ state: "resolved", resolution }))).toEqual([
      askHeader,
      askLine,
      "  Closed with no answer: resolved by user ada@example.com at t3: Settled in the spec.",
      "    See the ask block.",
      "    ",
      "    No further work.",
    ]);
    expect(
      searchText(
        askHit({
          state: "resolved",
          resolution,
          answer: { user: "ada@example.com", selected: [], text: "Silvered.\nOr not.", at: "t1" },
        })
      )
    ).toEqual([
      askHeader,
      askLine,
      "  Closed after an answer: resolved by user ada@example.com at t3: Settled in the spec.",
      "    See the ask block.",
      "    ",
      "    No further work.",
      "  Last answer by ada@example.com at t1 · options chosen: none",
      "  Answer text: Silvered.",
      "    Or not.",
    ]);
  });

  test("an open ask says it has no answer yet", () => {
    expect(searchText(askHit({ state: "open" }))).toEqual([
      askHeader,
      askLine,
      "  Open: no answer yet.",
    ]);
  });

  test("an ask hit from a Dispatch that reports no state says so and points at the link", () => {
    expect(searchText(askHit())).toEqual([
      askHeader,
      askLine,
      "  Answer state not reported by this Dispatch; open the link to read the ask.",
    ]);
  });

  // A Dispatch newer than this client can answer with a state the union does not hold, and the
  // cast is how this test reaches that arm: every state the union holds is covered above. Before
  // the arm existed the switch returned `undefined` here and the caller's spread threw, so the
  // whole search answer was lost over one unknown word; the assertion is that the rest of the
  // answer survives and the unknown state goes on its own line as it came.
  test("an ask hit in a state newer than this client keeps the rest of the answer", () => {
    const newerState = { state: "escalated", resolution: undefined } as unknown as SearchAsk;

    expect(searchText(askHit(newerState))).toEqual([
      askHeader,
      askLine,
      '  Answer state "escalated" is newer than this client; open the link to read the ask.',
    ]);
  });

  test("a hit of any other kind gains no line", () => {
    expect(searchText(hit)).toEqual([
      askHeader,
      "LEGION-2 [triage] Astrolabe - comment: Comment about **astrolabe** -> http://dispatch.test/issues/LEGION-2/spec#comment-2",
    ]);
  });
});

describe("searchAnswer: a deleted post's hit", () => {
  // A deleted post is no hit once its delete commits, which takes its windows with its body;
  // the mark is the backstop for a hit of one all the same, whose snippet is empty. The line says who deleted it and when where the snippet would be, and a post nobody
  // deleted keeps its snippet.
  test("prints the deleted line in place of the snippet, on an issue's hit and a document's", () => {
    const deleted = {
      deleted_at: "2026-10-02T00:00:00Z",
      deleted_by: { kind: "user", id: "alice" },
      edited_at: "2026-10-01T00:00:00Z",
      snippet: "",
    } as const;
    const onDocument: SearchResult = {
      ...hit,
      ...deleted,
      id: "comment-4",
      owner: {
        kind: "document",
        project: "CORE",
        slug: "notes",
        name: "Notes",
        artifact_id: "a-1",
      },
      href: "/projects/CORE/documents/notes?comment=comment-4",
    };

    expect(searchText({ ...hit, ...deleted })).toEqual([
      askHeader,
      "LEGION-2 [triage] Astrolabe - comment: Deleted by user alice at 2026-10-02T00:00:00Z -> http://dispatch.test/issues/LEGION-2/spec#comment-2",
    ]);
    expect(searchText(onDocument)).toEqual([
      askHeader,
      "dispatch://CORE/artifact/notes [document] Notes - comment: Deleted by user alice at 2026-10-02T00:00:00Z -> http://dispatch.test/projects/CORE/documents/notes?comment=comment-4",
    ]);
    expect(searchText(hit)).toEqual([
      askHeader,
      "LEGION-2 [triage] Astrolabe - comment: Comment about **astrolabe** -> http://dispatch.test/issues/LEGION-2/spec#comment-2",
    ]);
  });
});

describe("searchAnswer: an edited post's hit", () => {
  // A hit's snippet is of the words the post holds now, which an edit replaced: the line says the
  // post was edited and when, beside them, as every line that prints an edited post does. A post
  // nobody edited keeps its snippet alone.
  test("prints the edited mark after the snippet of a post its author edited", () => {
    expect(searchText({ ...hit, edited_at: "2026-10-01T00:00:00Z" })).toEqual([
      askHeader,
      "LEGION-2 [triage] Astrolabe - comment: Comment about **astrolabe** · edited 2026-10-01T00:00:00Z -> http://dispatch.test/issues/LEGION-2/spec#comment-2",
    ]);
    expect(searchText(hit)).toEqual([
      askHeader,
      "LEGION-2 [triage] Astrolabe - comment: Comment about **astrolabe** -> http://dispatch.test/issues/LEGION-2/spec#comment-2",
    ]);
  });
});

describe("searchAnswer: the id of the search's record", () => {
  // Dispatch answers a search with the id of its record (search_id), which the command
  // bar reports an opened hit under. This client reads the members it knows by name and names no
  // opened hit, so an answer that carries the id reads exactly as one without it, as an answer of
  // a Dispatch built before the record does.
  test("an answer that carries search_id reads as one without it", () => {
    const without = fakeSearchResponse([hit], { took_ms: 9 });
    const carrying: SearchResponse & { readonly search_id: string } = {
      ...without,
      search_id: "0b7f3c1e-5d2a-4c8e-9f61-2a4b6c8d0e1f",
    };

    expect(searchAnswer(carrying, "astrolabe", undefined, "http://dispatch.test")).toEqual(
      searchAnswer(without, "astrolabe", undefined, "http://dispatch.test")
    );
  });
});

describe("searchAnswer: a count that stopped at its cap", () => {
  // Dispatch counts matches up to its cap and sets total_capped where more match, so the text
  // shows the count as the cap and more, and the details carry the flag beside the total.
  const page = { total: 1000, reachable: 300, limit: 20, offset: 0, took_ms: 9 } as const;

  test("shows the count as 1000+ and carries total_capped in the details", () => {
    const search: SearchResponse = { ...fakeSearchResponse([hit], page), total_capped: true };
    const { text, details } = searchAnswer(search, "astrolabe", undefined, "http://dispatch.test");

    expect(text.split("\n")).toEqual([
      '1 result for "astrolabe" (showing 1-1 of 1000+, 9 ms)',
      "Each kind lists only its best 100 matches, so 300 of the 1000+ can be paged to; narrow the query or name a project to reach the rest.",
      "LEGION-2 [triage] Astrolabe - comment: Comment about **astrolabe** -> http://dispatch.test/issues/LEGION-2/spec#comment-2",
      "Next page: offset 1.",
    ]);
    expect(details).toMatchObject({ total: 1000, total_capped: true, reachable: 300 });
  });

  test("an exact count of the same size shows no + and its details carry no total_capped", () => {
    const { text, details } = searchAnswer(
      fakeSearchResponse([hit], page),
      "astrolabe",
      undefined,
      "http://dispatch.test"
    );

    expect(text.split("\n")[0]).toBe('1 result for "astrolabe" (showing 1-1 of 1000, 9 ms)');
    expect(text).not.toContain("1000+");
    expect(details).not.toHaveProperty("total_capped");
  });
});

describe("searchAnswer: a broadened answer", () => {
  // Where no item met the phrase, the -word or the OR a query writes, Dispatch drops those
  // conditions, reads the words as plain words, and says so (query.broadened): the text says it on
  // its own line under the count, and the details carry the flag, so neither a person nor an agent
  // reads the hits as meeting the operators. An answer that is not broadened carries neither.
  test("says no item met the operators, under the count, and carries broadened in the details", () => {
    const search: SearchResponse = {
      ...fakeSearchResponse([hit], { took_ms: 9 }),
      query: { operators: [SEARCH_OPERATOR_PHRASE], broadened: true },
    };
    const { text, details } = searchAnswer(
      search,
      '"astrolabe drift"',
      undefined,
      "http://dispatch.test"
    );

    expect(text.split("\n")).toEqual([
      '1 result for ""astrolabe drift"" (9 ms)',
      "No item met the phrase, -word or OR as written, so those conditions were dropped.",
      "LEGION-2 [triage] Astrolabe - comment: Comment about **astrolabe** -> http://dispatch.test/issues/LEGION-2/spec#comment-2",
    ]);
    expect(details.broadened).toBe(true);
  });

  test("an answer that is not broadened has no such line and no broadened detail", () => {
    const { text, details } = searchAnswer(
      fakeSearchResponse([hit], { took_ms: 9 }),
      "astrolabe",
      undefined,
      "http://dispatch.test"
    );

    expect(text).not.toContain("No item met");
    expect(details).not.toHaveProperty("broadened");
  });

  // An agent reads what a search means from the tool's description, before it reads any answer: the
  // description says that where no item meets the operators the search drops them, and quotes the
  // line such an answer prints, so the agent knows that line when it sees it.
  test("the dispatch_search description says so and quotes the line a broadened answer prints", () => {
    const description =
      dispatchToolSpecs.find((spec) => spec.name === "dispatch_search")?.description ?? "";

    expect(description).toContain(
      "Where no item meets that, the search drops those conditions and reads the query's words as plain words"
    );
    expect(description).toContain(SEARCH_BROADENED_NOTICE);
  });
});
