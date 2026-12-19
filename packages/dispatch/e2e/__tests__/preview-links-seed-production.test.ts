import { describe, expect, test } from "bun:test";

import { linkCounts, linkSources, throughRateLimit } from "../preview-links-seed/production";
import { ISSUE, PRODUCTION } from "./production-shapes";

/**
 * `preview-links-seed/production.ts` is the seeder's read of production. This file holds how it
 * counts the links into an issue by source kind and source project and groups them into the
 * sources the list draws, over the shapes the Go case `TestReferencedBySourceKeysAreTheDrawnGroups`
 * reads with their projects named as production's are (`./production-shapes.ts`), and how it sends
 * a read again while the secrets broker refuses it.
 */

describe("the seeder's reading of production's links", () => {
  test("counts the links by source kind and source project", () => {
    expect(linkCounts(PRODUCTION)).toEqual({
      "ask part": { PRODA: 1 },
      "attached document": { PRODA: 2 },
      blocker: { PRODA: 1 },
      "child issue": { PRODA: 1 },
      "comment block": { PRODA: 2 },
      "document block": { PRODA: 2, PRODB: 1 },
      "message block": { PRODA: 1 },
    });
  });

  test("groups the links into the sources the list draws, each with its links and its document", () => {
    const sources = linkSources(PRODUCTION, ISSUE);
    expect(sources.length).toBe(10);
    expect(
      sources.find((source) => source.key === "dispatch://PRODA-481/artifact/plan-md")
    ).toEqual({
      document: "21e2855f-7e97-4386-9862-b5ca187cfadc",
      key: "dispatch://PRODA-481/artifact/plan-md",
      links: { "attached document": 1, "document block": 1 },
      newest: "2026-11-30T07:06:05.252748Z",
      own: true,
      project: "PRODA",
    });
    expect(sources.filter((source) => source.own).map((source) => source.key)).toEqual([
      "dispatch://PRODA-481/comment/a3f7e8c2-e13a-4bfe-b93c-0031b61ab205",
      "dispatch://PRODA-481/artifact/doc-1",
      "dispatch://PRODA-481/artifact/plan-md",
    ]);
  });
});

describe("the seeder's reads of production", () => {
  const RATE_LIMITED =
    "error: the secrets broker refused the projected service-account token AGENT_SECRETS_MACHINE_TOKEN_FILE names: HTTP 429 invalid_request: RATE_LIMITED: too many token requests; try again later; trading again in 10 s (1 failed, the first 0 s ago)";

  test("a read the broker rate-limits is sent again after the wait the refusal names, and its answer is read", async () => {
    const answers: ({ body: unknown } | { refusal: string })[] = [
      { refusal: RATE_LIMITED },
      { refusal: RATE_LIMITED.replace("in 10 s", "in 4 s") },
      { body: [1, 2, 3] },
    ];
    const waits: number[] = [];
    const answer = await throughRateLimit(
      async () => answers.shift() ?? { refusal: "no answer left" },
      async (ms) => {
        waits.push(ms);
      }
    );
    expect(answer).toEqual({ body: [1, 2, 3] });
    expect(waits).toEqual([10_000, 4_000]);
  });

  test("a read the broker could not be reached for is sent again after a minute, and its answer is read", async () => {
    const answers: ({ body: unknown } | { refusal: string })[] = [
      {
        refusal: "BROKER_UNAVAILABLE: the secrets broker cannot be reached; try again in a minute",
      },
      { body: [1] },
    ];
    const waits: number[] = [];
    const answer = await throughRateLimit(
      async () => answers.shift() ?? { refusal: "no answer left" },
      async (ms) => {
        waits.push(ms);
      }
    );
    expect(answer).toEqual({ body: [1] });
    expect(waits).toEqual([60_000]);
  });

  test("any other refusal is answered at once, and a rate limit that never lifts is answered as the refusal", async () => {
    const waits: number[] = [];
    const sleep = async (ms: number) => {
      waits.push(ms);
    };
    expect(
      await throughRateLimit(
        async () => ({ refusal: "ARTIFACT_NOT_FOUND: artifact not found" }),
        sleep
      )
    ).toEqual({ refusal: "ARTIFACT_NOT_FOUND: artifact not found" });
    expect(waits).toEqual([]);
    expect(await throughRateLimit(async () => ({ refusal: RATE_LIMITED }), sleep)).toEqual({
      refusal: RATE_LIMITED,
    });
    expect(waits.reduce((sum, ms) => sum + ms, 0)).toBeGreaterThanOrEqual(300_000);
  });
});
