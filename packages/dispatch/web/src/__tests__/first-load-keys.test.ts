import { expect, spyOn, test } from "bun:test";
import type { NarrowedCheckResults } from "@legion/contracts";
import { QueryClient } from "@tanstack/react-query";

import { api } from "../api/client";
import { issueCheckResultsQuery, issueResultsQuery } from "../api/queries";
import { FIRST_LOAD_ISSUE, firstLoadRecord } from "./first-load-fixtures";

// Details' opening reads a refused check's words alone (`check=<block id>&results=none`), and
// Verification's "N earlier results" reads the same check whole (`check=<block id>`)
// (dispatch://INFRA-6679 K1). On one cache, in either order, each read draws from its own answer,
// the real server's (`first-load-fixtures.ts`): the key names the result mode beside the check,
// so the two never share an answer, and neither is kept under the whole results read's key.

const CHECK = "k-drawn";
const whole = firstLoadRecord<NarrowedCheckResults>("results.check").body;
const wordsAlone = firstLoadRecord<NarrowedCheckResults>("results.check.none").body;

test.each([
  ["Details' words-alone read, then Verification's whole read", "words" as const],
  ["Verification's whole read, then Details' words-alone read", "whole" as const],
])("%s of one check draw each from its own answer", async (_name, first) => {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const read = spyOn(api, "getNarrowedIssueResults").mockImplementation((async (
    _key: string,
    options: { readonly results?: string }
  ) => (options.results === "none" ? wordsAlone : whole)) as typeof api.getNarrowedIssueResults);
  const wordsRead = issueCheckResultsQuery(FIRST_LOAD_ISSUE, { check: CHECK, results: "none" });
  const wholeRead = issueCheckResultsQuery(FIRST_LOAD_ISSUE, { check: CHECK });
  try {
    const readWords = () => client.fetchQuery(wordsRead);
    const readWhole = () => client.fetchQuery(wholeRead);
    const answers =
      first === "words"
        ? { words: await readWords(), whole: await readWhole() }
        : { whole: await readWhole(), words: await readWords() };
    expect<unknown>(answers).toEqual({ whole, words: wordsAlone });
    expect(answers.whole.checks?.[0]?.results?.length).toBeGreaterThan(0);
    expect(answers.words.checks?.[0]).not.toHaveProperty("results");
    expect<unknown>(client.getQueryData(wordsRead.queryKey)).toEqual(wordsAlone);
    expect<unknown>(client.getQueryData(wholeRead.queryKey)).toEqual(whole);
    expect(client.getQueryData(issueResultsQuery(FIRST_LOAD_ISSUE).queryKey)).toBeUndefined();
    expect(read.mock.calls.map(([, options]) => options)).toEqual(
      first === "words"
        ? [
            { check: CHECK, results: "none" },
            { check: CHECK, results: undefined },
          ]
        : [
            { check: CHECK, results: undefined },
            { check: CHECK, results: "none" },
          ]
    );
  } finally {
    read.mockRestore();
  }
});
