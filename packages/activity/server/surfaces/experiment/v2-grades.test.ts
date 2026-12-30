import { describe, expect, test } from "bun:test";
import { experimentItemSchema } from "../../../shared/experiment-api";
import type { Experiment } from "./contract";
import { itemGrades } from "./v2-grades";

type Graded = Experiment["graded"];
type Source = Experiment["sources"]["grades"];

const grades = experimentItemSchema.shape.grades;
const summary = { repositories: [], functionsAdded: null, pointsAdded: null, coversWindow: false };
const source = (refreshReason: string | null): Source => ({
  observedAt: "2026-12-27T03:00:00.000Z",
  publishedAt: "2026-12-27T00:00:00.000Z",
  version: "2026-12-27T00:00:00.000Z",
  reason: null,
  refreshReason,
});
const run = (fields: object) => ({
  commit: "first",
  pushedAt: "2026-12-26T01:00:00.000Z",
  gradedAt: "2026-12-26T02:00:00.000Z",
  functions: 20,
  proofs: 30,
  links: 40,
  points: 6,
  reason: null,
  repositoryId: "4001",
  repo: "acme/exp-a",
  branch: "topic",
  releaseSlug: "v1",
  releaseCommit: "release-v1",
  runId: "9007199254740991",
  runAttempt: 1,
  loadedAt: "2026-12-26T03:00:00.000Z",
  state: "graded",
  decisionUrl: null,
  totals: { functions: 9000, proofs: 9000, links: 9000, points: 90 },
  ...fields,
});

describe("the v2 item's grades", () => {
  test("an unread grade source gives no measure and the read's own reason", () => {
    const refused = "the store refused the scoped grade read (HTTP 403)";
    const answer = itemGrades({ ...summary, reason: refused }, source(null));
    expect(answer).toEqual({ measures: [], reason: refused });
    expect(grades.safeParse(answer).success).toBe(true);
  });

  test("each measure keeps its runs, endpoints and reasons under the item's names", () => {
    const replaced = "grading attempt 2 of this run replaced this result";
    const measure = {
      measure: "acme-boot",
      coverage: [
        {
          coveredFrom: "2026-12-19T00:00:00.000Z",
          coveredUntil: "2026-12-27T00:00:00.000Z",
          listedAt: "2026-12-27T00:00:00.000Z",
          state: "complete",
          reason: null,
        },
      ],
      before: run({ commit: "before", runId: "11", functions: 12, points: 5 }),
      runs: [
        run({ functions: null, proofs: null, links: null, points: null, reason: replaced }),
        run({ runAttempt: 2, functions: null, reason: "the grade lacks complete build evidence" }),
      ],
      added: {
        functions: null,
        points: 1,
        from: "2026-12-25T23:00:00.000Z",
        through: "2026-12-26T01:00:00.000Z",
        coversWindow: true,
      },
      reason:
        "build_functions at the last endpoint is unknown. the grade lacks complete build evidence",
    };
    const graded: Graded = { ...summary, reason: null, scoped: true, measures: [measure] };
    const answer = itemGrades(graded, source("the grade refresh failed"));
    expect(grades.safeParse(answer).success).toBe(true);
    expect(answer).toEqual({
      measures: [
        {
          measure: "acme-boot",
          coverage: [
            {
              covered_from: "2026-12-19T00:00:00.000Z",
              covered_until: "2026-12-27T00:00:00.000Z",
              listed_at: "2026-12-27T00:00:00.000Z",
              state: "complete",
              reason: null,
            },
          ],
          before: {
            repository_id: 4001,
            repo: "acme/exp-a",
            branch: "topic",
            commit: "before",
            release_slug: "v1",
            release_commit: "release-v1",
            run_id: 11,
            run_attempt: 1,
            pushed_at: "2026-12-26T01:00:00.000Z",
            graded_at: "2026-12-26T02:00:00.000Z",
            loaded_at: "2026-12-26T03:00:00.000Z",
            state: "graded",
            reason: null,
            decision_url: null,
            build_functions: 12,
            build_proofs: 30,
            build_links: 40,
            points: 5,
            totals: { functions: 9000, proofs: 9000, links: 9000, points: 90 },
          },
          runs: [
            expect.objectContaining({
              run_id: 9007199254740991,
              run_attempt: 1,
              build_functions: null,
              build_proofs: null,
              build_links: null,
              points: null,
              reason: replaced,
            }),
            expect.objectContaining({
              run_attempt: 2,
              build_functions: null,
              build_proofs: 30,
              points: 6,
              reason: "the grade lacks complete build evidence",
            }),
          ],
          added: {
            build_functions: null,
            points: 1,
            from: "2026-12-25T23:00:00.000Z",
            through: "2026-12-26T01:00:00.000Z",
            covers_window: true,
          },
          reason:
            "build_functions at the last endpoint is unknown. the grade lacks complete build evidence",
        },
      ],
      reason: "the grade refresh failed",
    });
  });

  test("a coverage row the projection could not verify keeps its nulls, and the measure says why", () => {
    const unverified = "a scoped grade listing does not cover the window";
    const measure = {
      measure: "acme-boot",
      coverage: [
        { coveredFrom: null, coveredUntil: null, listedAt: null, state: null, reason: null },
      ],
      before: null,
      runs: null,
      added: null,
      reason: unverified,
    };
    const answer = itemGrades({ ...summary, reason: null, measures: [measure] }, source(null));
    expect(grades.safeParse(answer).success).toBe(true);
    expect(answer).toEqual({
      measures: [
        {
          measure: "acme-boot",
          coverage: [
            { covered_from: null, covered_until: null, listed_at: null, state: null, reason: null },
          ],
          before: null,
          runs: null,
          added: null,
          reason: unverified,
        },
      ],
      reason: null,
    });
  });
});
