import { describe, expect, test } from "bun:test";
import {
  LONG_FILES_FAILED_NOTICE,
  LONG_FILES_FILLING_NOTICE,
  LONG_FILES_HEADING,
  longFilesOnlyNotice,
  longFilesTimedOutNotice,
  SEARCH_DEGRADED_EMBEDDER_UNAVAILABLE,
  SEARCH_DEGRADED_INDEXES_BUILDING,
  SEARCH_DEGRADED_MEANING_PARTIAL,
  SEARCH_DEGRADED_MEANING_TIMEOUT,
  SEARCH_OPERATOR_PHRASE,
  type SearchAsk,
  type SearchResponse,
  type SearchResult,
} from "@legion/contracts";
import type {
  LongFileSearchResults,
  SearchResult as SearchResultV2,
} from "@legion/contracts/dispatch-api-v2";
import { type LongFilesRead, type SearchAnswerRead, searchAnswer } from "../search-answer";
import { fakeLongFileResults, fakeSearchResponse } from "./fake-search-response";

const hit: SearchResult = {
  kind: "comment",
  owner: { kind: "issue", key: "LEGION-2", title: "Astrolabe", status: "triage" },
  id: "comment-2",
  snippet: "Comment about <mark>astrolabe</mark>",
  rank: 0.5,
  href: "/issues/LEGION-2/spec#comment-2",
};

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
  test("names the degraded reason in the text and carries it in details, with results", () => {
    const search = degradedResponse([hit], { took_ms: 9 });
    const { text, details } = searchAnswer(search, "astrolabe", undefined, "http://dispatch.test");

    expect(text).toContain(
      "Searched by keyword only: meaning search was unavailable for this request."
    );
    expect(text.split("\n")).toEqual([
      '1 result for "astrolabe" (9 ms)',
      "Searched by keyword only: meaning search was unavailable for this request.",
      "LEGION-2 [triage] Astrolabe - comment: Comment about **astrolabe** -> http://dispatch.test/issues/LEGION-2/spec#comment-2",
    ]);
    expect(details["degraded"]).toBe(SEARCH_DEGRADED_EMBEDDER_UNAVAILABLE);
  });

  test("labels keyword results after the meaning statement times out", () => {
    const search = { ...fakeSearchResponse([hit]), degraded: "meaning_timeout" };
    const { text, details } = searchAnswer(search, "astrolabe", undefined, "http://dispatch.test");
    expect(text).toContain("Searched by keyword only: meaning search timed out.");
    expect(details["degraded"]).toBe("meaning_timeout");
  });

  test("labels results read around a search index still being built", () => {
    const search = { ...fakeSearchResponse([hit]), degraded: SEARCH_DEGRADED_INDEXES_BUILDING };
    const { text, details } = searchAnswer(search, "astrolabe", undefined, "http://dispatch.test");
    expect(text).toContain(
      "Search indexes are still being built after a deploy: keyword results may miss or misrank items."
    );
    expect(details["degraded"]).toBe(SEARCH_DEGRADED_INDEXES_BUILDING);
  });

  test("labels results whose meaning search left part of its search out", () => {
    const search = { ...fakeSearchResponse([hit]), degraded: SEARCH_DEGRADED_MEANING_PARTIAL };
    const { text, details } = searchAnswer(search, "astrolabe", undefined, "http://dispatch.test");
    expect(text).toContain(
      "Part of the meaning search did not run: some results were found by keyword only."
    );
    expect(details["degraded"]).toBe(SEARCH_DEGRADED_MEANING_PARTIAL);
  });

  test("a busy search's answer prints the keyword-only warning that released clients print", () => {
    const busy = "embedder_unavailable";
    const search = { ...fakeSearchResponse([hit], { took_ms: 9 }), degraded: busy };
    const { text, details } = searchAnswer(search, "astrolabe", undefined, "http://dispatch.test");
    expect(text.split("\n").slice(0, 2)).toEqual([
      '1 result for "astrolabe" (9 ms)',
      "Searched by keyword only: meaning search was unavailable for this request.",
    ]);
    expect(details["degraded"]).toBe(busy);
    expect(SEARCH_DEGRADED_EMBEDDER_UNAVAILABLE).toBe(busy);
  });

  test("labels keyword results at a cut after the meaning statement times out", () => {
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
    expect(details["degraded"]).toBe(SEARCH_DEGRADED_MEANING_TIMEOUT);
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
    expect(details["degraded"]).toBe(SEARCH_DEGRADED_EMBEDDER_UNAVAILABLE);
  });

  test("names the degraded reason on a legacy no-paging response too", () => {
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
    expect(details["degraded"]).toBe(SEARCH_DEGRADED_EMBEDDER_UNAVAILABLE);
  });

  test("omits the degraded line and the details field entirely when meaning search ran normally", () => {
    const search = fakeSearchResponse([hit], { took_ms: 9 });
    const { text, details } = searchAnswer(search, "astrolabe", undefined, "http://dispatch.test");

    expect(text).not.toContain("keyword only");
    expect(details).not.toHaveProperty("degraded");
  });
});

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
  const page = { total: 1000, reachable: 300, limit: 20, offset: 0, took_ms: 9 } as const;

  test("shows the count as 1000+ and carries total_capped in the details", () => {
    const search: SearchResponse = { ...fakeSearchResponse([hit], page), total_capped: true };
    const { text, details } = searchAnswer(search, "astrolabe", undefined, "http://dispatch.test");

    expect(text.split("\n")).toEqual([
      '1 result for "astrolabe" (showing 1-1 of 1000+, 9 ms)',
      "The pages reach only the best matches, 300 of the 1000+; narrow the query or name a project to reach the rest.",
      "LEGION-2 [triage] Astrolabe - comment: Comment about **astrolabe** -> http://dispatch.test/issues/LEGION-2/spec#comment-2",
      "Next page: offset 1.",
    ]);
    expect(details).toMatchObject({ total: 1000, total_capped: true, reachable: 300 });
  });

  test("a count that ran out of time shows the hits within reach as the least number of matches", () => {
    const search: SearchResponse = {
      ...fakeSearchResponse([hit], { ...page, total: 300 }),
      total_capped: true,
    };
    const { text, details } = searchAnswer(search, "astrolabe", undefined, "http://dispatch.test");

    expect(text.split("\n")).toEqual([
      '1 result for "astrolabe" (showing 1-1 of 300+, 9 ms)',
      "The search ran out of time before it counted every match, so there may be more than the 300 that the pages reach; narrow the query or name a project to find them.",
      "LEGION-2 [triage] Astrolabe - comment: Comment about **astrolabe** -> http://dispatch.test/issues/LEGION-2/spec#comment-2",
      "Next page: offset 1.",
    ]);
    expect(details).toMatchObject({ total: 300, total_capped: true, reachable: 300 });
  });

  test("a list whose pages reach all that was counted up to the cap does not say that time ran out", () => {
    const search: SearchResponse = {
      ...fakeSearchResponse([hit], { ...page, reachable: 1000 }),
      total_capped: true,
    };
    const { text } = searchAnswer(search, "LEGION-2", undefined, "http://dispatch.test");

    expect(text.split("\n").slice(0, 2)).toEqual([
      '1 result for "LEGION-2" (showing 1-1 of 1000+, 9 ms)',
      "The pages reach the first 1000 of the 1000+; narrow the search to reach the rest.",
    ]);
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

describe("searchAnswer: an answer whose reachable rows outnumber its total", () => {
  const issueHit: SearchResult = {
    kind: "issue",
    owner: { kind: "issue", key: "LEGION-3", title: "Pelican roster", status: "triage" },
    id: "LEGION-3",
    snippet: "The <mark>zygquxflux</mark> rollout schedule",
    rank: 0.6,
    href: "/issues/LEGION-3",
  };
  const planHit: SearchResult = {
    kind: "document",
    owner: { kind: "issue", key: "LEGION-3", title: "Pelican roster", status: "triage" },
    id: "plan-3",
    snippet: "The <mark>zygquxflux</mark> rollout schedule",
    rank: 0.5,
    href: "/issues/LEGION-3/rollout-plan",
  };

  test("a whole answer on one page reads as its rows, not as more than it matched", () => {
    const search = fakeSearchResponse([issueHit, planHit], {
      total: 1,
      reachable: 2,
      limit: 20,
      offset: 0,
      took_ms: 9,
    });
    const { text, details } = searchAnswer(search, "zygquxflux", undefined, "http://dispatch.test");

    expect(text.split("\n")[0]).toBe('2 results for "zygquxflux" (9 ms)');
    expect(text).not.toContain("of 1,");
    expect(text).not.toContain("Next page");
    expect(details).toMatchObject({ total: 1, reachable: 2 });
  });

  test("a first page of such an answer shows its place among the reachable rows", () => {
    const search = fakeSearchResponse([issueHit], {
      total: 1,
      reachable: 2,
      limit: 1,
      offset: 0,
      took_ms: 9,
    });
    const { text } = searchAnswer(search, "zygquxflux", undefined, "http://dispatch.test");

    expect(text.split("\n")[0]).toBe('1 result for "zygquxflux" (showing 1-1 of 2, 9 ms)');
    expect(text).toContain("Next page: offset 1.");
    expect(text).not.toContain("can be paged to");
  });
});

test("searchAnswer keeps meaning and reranking notices separate", () => {
  const search: SearchResponse = {
    ...fakeSearchResponse([hit], { took_ms: 9 }),
    degraded: SEARCH_DEGRADED_EMBEDDER_UNAVAILABLE,
    rerank_fallback: "timed_out",
  };
  const { text, details } = searchAnswer(search, "astrolabe", undefined, "http://dispatch.test");
  expect(text).toContain("Searched by keyword only: meaning search was unavailable");
  expect(text).toContain("Kept the original result order: reranking timed out.");
  expect(details).toMatchObject({
    degraded: SEARCH_DEGRADED_EMBEDDER_UNAVAILABLE,
    rerank_fallback: "timed_out",
  });
});

describe("searchAnswer: a broadened answer", () => {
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
    expect(details["broadened"]).toBe(true);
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
});

describe("searchAnswer: a search that reads the first part of each uploaded file", () => {
  const answer = (results: SearchResult[]): SearchResponse => ({
    ...fakeSearchResponse(results, { took_ms: 9 }),
    file_bytes_searched: 65536,
  });
  const under =
    "Only the first 64 KiB of an uploaded file is searched, so words further back are not found.";
  const read = (search: SearchResponse, longFiles?: LongFilesRead) =>
    searchAnswer(search, "astrolabe", undefined, "http://dispatch.test", undefined, longFiles);

  test("says so under an empty result, and carries it in the details", () => {
    const { text, details } = read(answer([]));

    expect(text).toBe(`No results for "astrolabe".\n${under}`);
    expect(details["file_bytes_searched"]).toBe(65536);
  });

  test("says it at a hit in a longer file, and at no other hit", () => {
    const { text } = read(answer([{ ...hit, file_bytes_searched: 65536 }, hit]));

    const lines = text.split("\n");
    expect(lines[1]).toBe(under);
    expect(lines[3]).toBe("  Only the first 64 KiB of this file is searched.");
    expect(lines).toHaveLength(5);
  });

  const MIB = 1_048_576;
  const files: SearchResult[] = [
    { ...hit, file_bytes_searched: 65536, file_bytes_listed: MIB, file_size: MIB },
    { ...hit, file_bytes_searched: 65536, file_bytes_listed: MIB, file_size: MIB + 1 },
    { ...hit, file_bytes_searched: 65536, file_size: 90_000 },
  ];
  const first = (size: string) => `  Only the first ${size} of this file is searched.`;
  const wholeList = fakeLongFileResults([], { file_bytes_searched: MIB });

  test.each<[string, LongFilesRead | undefined, string, readonly string[]]>([
    [
      "the list read every file",
      wholeList,
      under.replace("64 KiB", "1 MiB"),
      [first("1 MiB"), first("64 KiB")],
    ],
    [
      "some files wait for the list",
      fakeLongFileResults([], { file_bytes_searched: MIB, filling: true }),
      under.replace("64 KiB", "1 MiB"),
      [first("1 MiB"), first("64 KiB")],
    ],
    [
      "the list ran out of time",
      fakeLongFileResults([], { state: "timed_out" }),
      under,
      [first("64 KiB"), first("64 KiB"), first("64 KiB")],
    ],
    ["the list failed", "failed", under, [first("64 KiB"), first("64 KiB"), first("64 KiB")]],
    [
      "the list was not asked",
      undefined,
      under,
      [first("64 KiB"), first("64 KiB"), first("64 KiB")],
    ],
  ])("where %s, names as much of a file as was searched", (_, longFiles, below, atHits) => {
    const lines = read(answer(files), longFiles).text.split("\n");

    expect(lines[1]).toBe(below);
    expect(lines.filter((line) => line.includes("of this file is searched"))).toEqual([...atHits]);
  });

  test("says nothing of files where the list read them and the search did not", () => {
    expect(read(fakeSearchResponse([hit], { took_ms: 9 }), wholeList).text).not.toContain("MiB");
  });

  test("says nothing where the search reads no file", () => {
    const { text, details } = read(fakeSearchResponse([hit], { took_ms: 9 }));

    expect(text).not.toContain("KiB");
    expect(details).not.toHaveProperty("file_bytes_searched");
  });
});

describe("searchAnswer: an answer whose keyword half left words out", () => {
  const leftOut = (words_left_out: number): SearchResponse => ({
    ...fakeSearchResponse([hit], { took_ms: 9 }),
    query: { operators: [], broadened: false, words_left_out },
  });

  test.each([
    [
      50,
      "This search has too many different words, so 50 words were left out of the keyword search. Items that match only what was left out can be missing from the results and the count.",
    ],
    [
      1,
      "This search has too many different words, so 1 word was left out of the keyword search. Items that match only what was left out can be missing from the results and the count.",
    ],
  ])("says how many, %d, under the count, and carries it in the details", (count, line) => {
    const { text, details } = searchAnswer(
      leftOut(count),
      "astrolabe",
      undefined,
      "http://dispatch.test"
    );

    expect(text.split("\n").slice(0, 2)).toEqual(['1 result for "astrolabe" (9 ms)', line]);
    expect(details["words_left_out"]).toBe(count);
  });

  test("an answer that used every word has no such line and no such detail", () => {
    const { text, details } = searchAnswer(
      fakeSearchResponse([hit], { took_ms: 9 }),
      "astrolabe",
      undefined,
      "http://dispatch.test"
    );

    expect(text).not.toContain("left out");
    expect(details).not.toHaveProperty("words_left_out");
  });
});

describe("searchAnswer: the files found further back", () => {
  const fileHit = (number: number): SearchResultV2 => ({
    kind: "document",
    owner: { kind: "issue", key: "LEGION-4", title: "Logbook", status: "done" },
    artifact: { slug: `run-${number}-log`, name: `run-${number}.log` },
    id: `file-${number}`,
    snippet: "the <mark>astrolabe</mark> slipped",
    rank: 1,
    href: `/issues/LEGION-4/run-${number}-log`,
  });
  const fileLine = (number: number) =>
    `LEGION-4 [done] Logbook - document run-${number}.log: the **astrolabe** slipped -> http://dispatch.test/issues/LEGION-4/run-${number}-log`;
  const read = (found: number, fields: Partial<LongFileSearchResults> = {}) =>
    fakeLongFileResults(
      Array.from({ length: found }, (_, index) => fileHit(index + 1)),
      fields
    );
  const answer = (longFiles: LongFilesRead | undefined, results: readonly SearchResult[] = [hit]) =>
    searchAnswer(
      fakeSearchResponse(results, { took_ms: 9 }),
      "astrolabe",
      undefined,
      "http://dispatch.test",
      undefined,
      longFiles
    );
  const linesAfterResults = (longFiles: LongFilesRead) => {
    const alone = answer(undefined).text;
    const { text } = answer(longFiles);
    expect(text).toStartWith(alone);
    return text.slice(alone.length).split("\n").slice(1);
  };

  test("stand after the results, under their heading, in the form of a result, and in the details", () => {
    const longFiles = read(2);

    expect(linesAfterResults(longFiles)).toEqual([LONG_FILES_HEADING, fileLine(1), fileLine(2)]);
    expect(answer(longFiles).details).toEqual({
      ...answer(undefined).details,
      long_files: longFiles,
    });
  });

  test("say at a file that is longer than the list reads how much of it is searched", () => {
    const whole = { ...fileHit(1), file_bytes_listed: 1_048_576, file_size: 1_048_576 };
    const longer = { ...fileHit(2), file_bytes_listed: 1_048_576, file_size: 1_048_577 };

    expect(linesAfterResults(fakeLongFileResults([whole, longer]))).toEqual([
      LONG_FILES_HEADING,
      fileLine(1),
      fileLine(2),
      "  Only the first 1 MiB of this file is searched.",
    ]);
  });

  test("end with how many more match, and with at least that many when the count is capped", () => {
    const exact = linesAfterResults(read(5, { total: 12 }));
    const capped = linesAfterResults(read(5, { total: 12, total_capped: true }));
    const uncounted = linesAfterResults(read(5, { total_capped: true }));

    expect(exact).toHaveLength(7);
    expect(exact.at(-1)).toMatch(/^7 /u);
    expect(capped).toHaveLength(7);
    expect(capped.at(-1)).toMatch(/^At least 7 /u);
    expect(uncounted).toHaveLength(7);
    expect(uncounted.at(-1)).not.toMatch(/\d/u);
  });

  test("say that the time ran out and that long files are still being prepared, found or not", () => {
    expect(
      linesAfterResults(read(1, { filling: true, state: "timed_out", total_capped: true }))
    ).toEqual([
      LONG_FILES_HEADING,
      longFilesTimedOutNotice(1),
      LONG_FILES_FILLING_NOTICE,
      fileLine(1),
    ]);
    expect(linesAfterResults(read(0, { state: "timed_out", total_capped: true }))).toEqual([
      LONG_FILES_HEADING,
      longFilesTimedOutNotice(0),
    ]);
    expect(linesAfterResults(read(0, { filling: true }))).toEqual([
      LONG_FILES_HEADING,
      LONG_FILES_FILLING_NOTICE,
    ]);
  });

  test("a read that failed is one line, and a read that found nothing is none", () => {
    expect(linesAfterResults("failed")).toEqual([LONG_FILES_FAILED_NOTICE]);
    expect(answer("failed").details["long_files"]).toEqual({ state: "failed" });
    expect(linesAfterResults(read(0))).toEqual([]);
  });

  test("a search that only they answer does not say that it has no results", () => {
    const nothing = answer(undefined, []).text;

    expect(answer(read(1), []).text.split("\n")).toEqual([
      longFilesOnlyNotice("astrolabe"),
      LONG_FILES_HEADING,
      fileLine(1),
    ]);
    expect(answer(read(0), []).text).toBe(nothing);
  });
});
