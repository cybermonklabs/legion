import type { Database } from "bun:sqlite";
import { describe, expect, test } from "bun:test";
import { migrate, openModel, surfacePreparation, surfaceStepBudgetMs } from "../../model";
import { prepareSurfaces, surfaceGenerationRead, writeSurfaces } from "../../model/surface-steps";
import {
  createReader,
  type Params,
  StoreIncompleteError,
  type StoreReader,
  StoreResponseError,
} from "../../sources/store";
import type { Experiment } from "./contract";
import { readGraded } from "./graded";
import { migrations } from "./index";
import { mergeFactsRefresh } from "./merge-facts";
import {
  answering,
  at,
  commitRow,
  counts,
  coverage,
  cut,
  experiment,
  from,
  launched,
  longCut,
  mergeRow,
  model,
  numbers,
  project,
  proofDrop,
  type Raw,
  refreshed,
  repo,
  runKey,
  to,
  unknownCounts,
} from "./merge-facts.fixture";
import { mergeFactsSurface, readMerges } from "./merges";
import { readExperiment } from "./read";
import { withExperimentSelection } from "./window";

describe("the merge facts step, through a recording store", () => {
  test("asks the scoped read once for each piece of at most 168 whole hours of each experiment whose ID it takes, by project and experiment ID alone", async () => {
    const { reads, store } = answering({});
    await refreshed(
      model([
        "exp-one",
        ["linux-exp-one", '["experiment_repository"]'],
        ["mixed", launched],
        ["mixed", '["experiment_repository"]'],
        "a",
        "exp-two",
      ]),
      store,
      { over: longCut }
    );
    const pieces: [string, string][] = [
      ["2026-12-19 06:00:00.000", "2026-12-26 06:00:00.000"],
      ["2026-12-26 06:00:00.000", "2026-12-27 07:00:00.000"],
    ];
    const asked = reads.map(({ sql, params }) => ({
      objects: [...new Set(sql.match(/\bevents\s*\.\s*\w+/gi))],
      params,
    }));
    expect(asked.sort((a, b) => JSON.stringify(a).localeCompare(JSON.stringify(b)))).toEqual(
      ["exp-one", "exp-two"].flatMap((id) =>
        pieces.map(([since, until]) => ({
          objects: ["events.experiment_merge_facts_scoped"],
          params: { project, experiment_id: id, since, until },
        }))
      )
    );
  });

  test.each([
    { tail: "complete", expected: [12, 13, 14], proofs: 3 },
    { tail: "empty", expected: [], proofs: null },
    { tail: "short", expected: [], proofs: null },
    { tail: "refused", expected: [], proofs: null },
  ])(
    "reads a seven-day window starting at 19:09 with a $tail last piece",
    async ({ tail, expected, proofs }) => {
      const over = {
        from: at("2026-12-19T19:09:00.123Z"),
        to: at("2026-12-26T19:09:00.123Z"),
        previous: null,
      };
      using db = model();
      const { reads, store } = answering((params) => {
        const since = String(params.since);
        const until = String(params.until);
        if (since === "2026-12-19 19:00:00.000")
          return [
            coverage({ coveredFrom: since, coveredUntil: until }),
            mergeRow("before", 11, "2026-12-19 19:09:00.122"),
            mergeRow("start", 12, "2026-12-19 19:09:00.123"),
            mergeRow("before-split", 13, "2026-12-26 18:59:59.999"),
          ];
        if (tail === "refused") throw new Error("fixture refused the last piece");
        if (tail === "empty") return [];
        return [
          coverage({
            coveredFrom: since,
            coveredUntil: tail === "short" ? "2026-12-26 19:09:00.122" : until,
          }),
          mergeRow("after-split", 14, "2026-12-26 19:00:00.000"),
          mergeRow("end", 15, "2026-12-26 19:09:00.123"),
        ];
      });
      await refreshed(db, store, { over });
      expect(reads.map((entry) => [entry.params.since, entry.params.until])).toEqual([
        ["2026-12-19 19:00:00.000", "2026-12-26 19:00:00.000"],
        ["2026-12-26 19:00:00.000", "2026-12-26 20:00:00.000"],
      ]);
      const actual = readMerges(db, [experiment], over.from, over.to, "g1", project);
      expect(numbers(actual.delivered)).toEqual([...expected]);
      expect(actual.delivered.proofs).toBe(proofs);
      expect(actual.delivered.reason).toEqual(proofs === null ? expect.any(String) : null);
    }
  );

  test("runs at most four reads at once", async () => {
    let open = 0;
    let most = 0;
    const store: StoreReader = async function* () {
      open += 1;
      most = Math.max(most, open);
      await Promise.resolve();
      open -= 1;
      yield* [];
    };
    const ids = ["exp-a", "exp-b", "exp-c", "exp-d", "exp-e", "exp-f"];
    await refreshed(model(ids), store, { scope: ids, over: longCut });
    expect(most).toBe(4);
  });

  test("a covered answer with one matched merge counts it, with its times read from the store's text", async () => {
    const { store } = answering({
      [experiment]: [coverage(), mergeRow("m1", 7, "2026-12-25 10:00:00.000")],
    });
    const delivered = await refreshed(model(), store);
    expect([
      counts(delivered),
      delivered.pulls.map((pull) => [pull.number, pull.mergedAt]),
    ]).toEqual([{ merges: 1, proofs: 1, unknown: 0 }, [[7, "2026-12-25T10:00:00.000Z"]]]);
  });

  test.each([
    ["a day the calendar does not have", "2026-02-30 10:00:00.000"],
    ["the hour 24", "2026-12-25 24:00:00.000"],
    ["a time inside a millisecond", "2026-12-25 10:00:00.0001"],
  ])(
    "an answer whose merge time names %s is malformed, so no merge of it is counted",
    async (_, time) => {
      const delivered = await refreshed(
        model(),
        answering({ [experiment]: [coverage(), mergeRow("m1", 7, time)] }).store
      );
      expect([time, counts(delivered), delivered.pulls]).toEqual([time, unknownCounts, []]);
    }
  );

  const disagreements: [string, Raw[]][] = [
    [
      "a row names another project",
      [coverage(), mergeRow("m1", 7, "2026-12-25 10:00:00.000", { project: "OTHER" })],
    ],
    [
      "a row names another experiment ID",
      [coverage(), mergeRow("m1", 7, "2026-12-25 10:00:00.000", { experimentId: "exp-two" })],
    ],
    [
      "every row names another project",
      [
        coverage({ project: "OTHER" }),
        mergeRow("m1", 7, "2026-12-25 10:00:00.000", { project: "OTHER" }),
      ],
    ],
    [
      "every row names another experiment ID",
      [
        coverage({ experimentId: "exp-two" }),
        mergeRow("m1", 7, "2026-12-25 10:00:00.000", { experimentId: "exp-two" }),
      ],
    ],
    [
      "a row names no repository ID",
      [
        coverage({ repositoryId: null }),
        mergeRow("m1", 7, "2026-12-25 10:00:00.000", { repositoryId: null }),
      ],
    ],
    [
      "a row names repository ID 0",
      [
        coverage({ repositoryId: 0 }),
        mergeRow("m1", 7, "2026-12-25 10:00:00.000", { repositoryId: 0 }),
      ],
    ],
    [
      "a merge row names no repository ID under a coverage row that names one",
      [coverage(), mergeRow("m1", 7, "2026-12-25 10:00:00.000", { repositoryId: null })],
    ],
    [
      "a coverage row names no repository ID over a merge row that names one",
      [coverage({ repositoryId: null }), mergeRow("m1", 7, "2026-12-25 10:00:00.000")],
    ],
    [
      "the rows name an empty run key",
      [coverage({ runKey: "" }), mergeRow("m1", 7, "2026-12-25 10:00:00.000", { runKey: "" })],
    ],
    [
      "the rows name two run keys",
      [coverage(), mergeRow("m1", 7, "2026-12-25 10:00:00.000", { runKey: "one-launch-2" })],
    ],
    [
      "the rows name an empty publication",
      [coverage({ version: "" }), mergeRow("m1", 7, "2026-12-25 10:00:00.000", { version: "" })],
    ],
    [
      "the rows name two publications",
      [coverage(), mergeRow("m1", 7, "2026-12-25 10:00:00.000", { version: "v2" })],
    ],
    [
      "the rows name two publication times",
      [
        coverage(),
        mergeRow("m1", 7, "2026-12-25 10:00:00.000", { runAt: "2026-12-27 04:00:00.000" }),
      ],
    ],
    [
      "a segment has two coverage rows",
      [
        coverage(),
        coverage({ coveredUntil: "2026-12-26 00:00:00.000" }),
        mergeRow("m1", 7, "2026-12-25 10:00:00.000"),
      ],
    ],
  ];
  test.each(disagreements)(
    "rejects all merges and coverage for an answer where %s",
    async (_, rows) => {
      using db = model();
      const delivered = await refreshed(db, answering({ [experiment]: rows }).store);
      expect(counts(delivered)).toEqual(unknownCounts);
      expect(delivered).toMatchObject({ pulls: [], days: [], commits: [], repositories: [] });
      expect(delivered.reason).toContain(experiment);
      const { source } = readMerges(db, [experiment], from, to, "g1", project);
      expect(source).toMatchObject({
        observedAt: "2026-12-27T06:00:00.000Z",
        version: null,
        publishedAt: null,
      });
      for (const part of [experiment, "24 Dec, 00:00 UTC", "27 Dec, 06:00 UTC"])
        expect(source.reason).toContain(part);
    }
  );

  test.each([
    ["run key", { runKey: "another-launch" }],
    ["publication version", { version: "another-publication" }],
    ["publication time", { runAt: "2026-12-27 04:00:00.000" }],
  ] as const)(
    "the source identifies a rejected piece with a different %s beside the kept publication",
    async (_, conflicting) => {
      const read = async (second: Raw[]) => {
        using db = model();
        const store = answering(({ since }) =>
          since === "2026-12-26 06:00:00.000"
            ? second
            : [coverage(), mergeRow("first", 7, "2026-12-25 10:00:00.000")]
        ).store;
        await refreshed(db, store, { over: longCut });
        return {
          second: db
            .query(
              `SELECT consistent, run_key AS runKey, version, run_at AS runAt
               FROM experiment_merge_reads WHERE experiment_id = ? AND requested_since = ?`
            )
            .get(experiment, at("2026-12-26T06:00:00Z")),
          whole: readMerges(db, [experiment], from, to, "g1", project),
          first: readMerges(db, [experiment], from, at("2026-12-26T06:00:00Z"), "g1", project),
        };
      };
      const secondMerge = mergeRow("second", 18, "2026-12-26 10:00:00.000");
      const complete = await read([coverage(), secondMerge]);
      const empty = await read([]);
      const inconsistent = await read([coverage(), { ...secondMerge, ...conflicting }]);
      const publication = {
        observedAt: "2026-12-27T06:40:00.000Z",
        version: "v1",
        publishedAt: "2026-12-27T05:00:00.000Z",
      };

      expect(counts(complete.whole.delivered)).toEqual({ merges: 2, proofs: 2, unknown: 0 });
      expect(
        complete.whole.delivered.pulls.map(({ number, mergedAt }) => [number, mergedAt])
      ).toEqual([
        [7, "2026-12-25T10:00:00.000Z"],
        [18, "2026-12-26T10:00:00.000Z"],
      ]);
      expect(complete.whole.source).toEqual({ ...publication, reason: null });
      for (const { whole, first } of [empty, inconsistent]) {
        expect(counts(whole.delivered)).toEqual(unknownCounts);
        expect(whole.delivered).toMatchObject({ pulls: [], days: [], commits: [] });
        expect(whole.delivered.reason).toContain(experiment);
        expect(whole.source).toMatchObject(publication);
        for (const part of [experiment, "26 Dec, 06:00 UTC", "27 Dec, 07:00 UTC"])
          expect(whole.source.reason).toContain(part);
        expect(whole.source.reason).not.toContain("19 Dec, 06:00 UTC");
        expect(first).toEqual(complete.first);
        expect(numbers(first.delivered)).toEqual([7]);
      }
      expect([empty.second, inconsistent.second]).toEqual([
        { consistent: 1, runKey: null, version: null, runAt: null },
        { consistent: 0, runKey: null, version: null, runAt: null },
      ]);
      expect(empty.whole.rejectedPieces).toEqual([
        {
          experimentId: experiment,
          since: at("2026-12-26T06:00:00Z"),
          until: at("2026-12-27T07:00:00Z"),
          cause: "empty",
        },
      ]);
      expect(inconsistent.whole.rejectedPieces).toEqual([
        {
          experimentId: experiment,
          since: at("2026-12-26T06:00:00Z"),
          until: at("2026-12-27T07:00:00Z"),
          cause: "inconsistent",
        },
      ]);
      expect(empty.whole.source.reason).not.toBe(inconsistent.whole.source.reason);
      expect(empty.whole.delivered.reason).not.toBe(inconsistent.whole.delivered.reason);
    }
  );

  test("its control: an answer whose rows agree, over two segments, is counted", async () => {
    const { store } = answering({
      [experiment]: [
        coverage(),
        coverage({ repositoryId: 4002, repo: "acme/helper" }),
        mergeRow("m1", 7, "2026-12-25 10:00:00.000"),
        mergeRow("m2", 3, "2026-12-25 11:00:00.000", { repositoryId: 4002, repo: "acme/helper" }),
      ],
    });
    expect(counts(await refreshed(model(), store))).toEqual({ merges: 2, proofs: 2, unknown: 0 });
  });

  test("a merge of a source the answer recorded no coverage for leaves the merges unknown, with a reason that no coverage was recorded for that source", async () => {
    const helper = { repositoryId: 4002, repo: "acme/helper" };
    const { store } = answering({
      [experiment]: [
        coverage(),
        mergeRow("m1", 7, "2026-12-25 10:00:00.000"),
        mergeRow("m2", 3, "2026-12-25 11:00:00.000", helper),
      ],
    });
    const delivered = await refreshed(model(), store);
    expect(counts(delivered)).toEqual(unknownCounts);
    expect(delivered.reason ?? "").toContain(helper.repo);
    expect(delivered.reason ?? "").not.toContain(repo);
    expect(delivered.repositories.map((source) => source.repo)).toEqual([helper.repo, repo]);
  });

  test("an answer of merge rows with no coverage row at all leaves the merges unknown, with a reason that no coverage was recorded for their source, which is listed", async () => {
    const { store } = answering({ [experiment]: [mergeRow("m1", 7, "2026-12-25 10:00:00.000")] });
    const delivered = await refreshed(model(), store);
    expect(counts(delivered)).toEqual(unknownCounts);
    expect(delivered.reason ?? "").toContain(repo);
    expect(delivered.repositories.map((source) => [source.repo, source.repositoryId])).toEqual([
      [repo, 4001],
    ]);
  });

  const blankBeforeAClose = /[\s(,]\)/;

  test("each uncovered registration version leaves merges unknown and names its own segment", async () => {
    const versions = { first: "q81", second: "z47", empty: "", none: null, nullWord: "null" };
    const read: [string, Experiment["delivered"]][] = [];
    for (const [key, registrationVersion] of Object.entries(versions)) {
      const segment = mergeRow("m1", 7, "2026-12-25 10:00:00.000", { registrationVersion });
      const { store } = answering({ [experiment]: [coverage(), segment] });
      read.push([key, await refreshed(model(), store)]);
    }
    const reasons = read.map(([key, delivered]) => [key, delivered.reason ?? ""] as const);
    const shown = read.map(([key, delivered]) => {
      const reason = delivered.reason ?? "";
      return [
        key,
        {
          counts: counts(delivered),
          namesAffectedRepository: reason.includes(repo),
          sameReasonAs: reasons
            .filter(([other, text]) => other !== key && text === reason)
            .map(([other]) => other),
          blankBeforeAClose: blankBeforeAClose.test(reason),
        },
      ] as const;
    });
    const apart = {
      counts: unknownCounts,
      namesAffectedRepository: true,
      sameReasonAs: [],
      blankBeforeAClose: false,
    };
    const { first, second } = Object.fromEntries(reasons);
    expect({
      versions: Object.fromEntries(shown),
      values: {
        first: { own: first?.includes(versions.first), other: first?.includes(versions.second) },
        second: { own: second?.includes(versions.second), other: second?.includes(versions.first) },
      },
    }).toEqual({
      versions: {
        first: apart,
        second: apart,
        empty: apart,
        none: apart,
        nullWord: apart,
      },
      values: { first: { own: true, other: false }, second: { own: true, other: false } },
    });
  });

  test("a merge of the covered repository's name under another repository ID, with no coverage row of its own, leaves the merges unknown, with a reason that names that segment", async () => {
    const { store } = answering({
      [experiment]: [
        coverage(),
        mergeRow("m1", 7, "2026-12-25 10:00:00.000", { repositoryId: 4009 }),
      ],
    });
    const delivered = await refreshed(model(), store);
    const reason = delivered.reason ?? "";
    expect({
      counts: counts(delivered),
      named: reason.includes(repo) && /\b4009\b/.test(reason) && !/\b4001\b/.test(reason),
      blankBeforeAClose: blankBeforeAClose.test(reason),
    }).toEqual({ counts: unknownCounts, named: true, blankBeforeAClose: false });
  });

  test("coverage must come from the same experiment even when both answers name the same segment", async () => {
    const two = { experimentId: "exp-two", runKey: "two-launch-1" };
    const read = (ownCoverage: boolean) =>
      refreshed(
        model([experiment, two.experimentId]),
        answering({
          [experiment]: [
            ...(ownCoverage ? [coverage()] : []),
            mergeRow("m1", 7, "2026-12-25 10:00:00.000"),
          ],
          [two.experimentId]: [coverage(two)],
        }).store
      );
    const uncovered = await read(false);
    expect(counts(uncovered)).toEqual(unknownCounts);
    expect(uncovered.reason ?? "").toContain(experiment);
    expect(uncovered.reason ?? "").toContain(repo);
    expect(uncovered.reason ?? "").not.toContain(two.experimentId);
    const covered = await read(true);
    expect(numbers(covered)).toEqual([7]);
    expect(covered.reason).toBeNull();
  });

  test("a coverage row that is not complete and gives an empty reason still leaves the merges a reason", async () => {
    const { store } = answering({
      [experiment]: [
        coverage({ state: "partial", reason: "" }),
        mergeRow("m1", 7, "2026-12-25 10:00:00.000"),
      ],
    });
    const delivered = await refreshed(model(), store);
    expect([counts(delivered), (delivered.reason ?? "").length > 0]).toEqual([unknownCounts, true]);
  });

  test("a source with no coverage recorded in a piece outside the window leaves the window's merges known", async () => {
    const split = "2026-12-26 06:00:00.000";
    const helper = { repositoryId: 4002, repo: "acme/helper" };
    const answer = (params: Params) =>
      params.since === split
        ? [coverage({ coveredFrom: split }), mergeRow("m2", 8, "2026-12-26 13:00:00.000")]
        : [coverage({ coveredUntil: split }), mergeRow("m1", 7, "2026-12-20 10:00:00.000", helper)];
    const db = model();
    await refreshed(db, answering(answer).store, { over: longCut });
    const window = (start: string) =>
      readMerges(db, [experiment], at(start), to, "g1", project).delivered;
    const second = window("2026-12-26T12:00:00Z");
    const both = window("2026-12-20T00:00:00Z");
    expect({
      second: [counts(second), second.reason],
      both: [counts(both), (both.reason ?? "").includes(helper.repo)],
    }).toEqual({
      second: [{ merges: 1, proofs: 1, unknown: 0 }, null],
      both: [unknownCounts, true],
    });
  });

  test("each rejected piece keeps its experiment, period and cause", async () => {
    const second = "exp-second";
    const split = "2026-12-26 06:00:00.000";
    const answer = ({ experiment_id, since }: Params) => {
      if (experiment_id === experiment)
        return since === split ? [] : [mergeRow("m1", 7, "2026-12-25 10:00:00.000")];
      const fields = { experimentId: second };
      return since === split
        ? [coverage(fields)]
        : [coverage(fields), coverage({ ...fields, version: "different" })];
    };
    using db = model([experiment, second]);
    await refreshed(db, answering(answer).store, { over: longCut });
    const { delivered, source, rejectedPieces } = readMerges(
      db,
      [experiment, second],
      from,
      to,
      "g1",
      project
    );
    expect(counts(delivered)).toEqual(unknownCounts);
    expect(rejectedPieces).toEqual([
      {
        experimentId: experiment,
        since: at("2026-12-26T06:00:00Z"),
        until: at("2026-12-27T07:00:00Z"),
        cause: "empty",
      },
      {
        experimentId: second,
        since: at("2026-12-19T06:00:00Z"),
        until: at("2026-12-26T06:00:00Z"),
        cause: "inconsistent",
      },
    ]);
    const earlier = "19 Dec, 06:00 UTC";
    const boundary = "26 Dec, 06:00 UTC";
    const later = "27 Dec, 07:00 UTC";
    for (const fact of [experiment, second, earlier, boundary, later])
      expect(source.reason).toContain(fact);
    for (const fact of [experiment, repo, "4001", earlier, boundary, later])
      expect(delivered.reason).toContain(fact);
  });

  test("an empty answer names no source for the experiment: the merges are unknown, never 0, and no source is disclosed", async () => {
    const delivered = await refreshed(model(), answering({}).store);
    expect(counts(delivered)).toEqual(unknownCounts);
    expect(delivered).toMatchObject({ repositories: [], pulls: [], days: [], commits: [] });
    for (const part of [experiment, "24 Dec, 00:00 UTC", "27 Dec, 06:00 UTC"])
      expect(delivered.reason).toContain(part);
  });

  test("one launch whose experiment ID and run key differ is consistent: its merges count under the experiment, with the run key for audit", async () => {
    const pine = { experimentId: "pine-two", runKey: "pt-launch-7" };
    const { store } = answering({
      "pine-two": [coverage(pine), mergeRow("m1", 7, "2026-12-25 10:00:00.000", pine)],
    });
    const delivered = await refreshed(model(["pine-two"]), store, { scope: ["pine-two"] });
    expect([
      counts(delivered),
      delivered.pulls.map((pull) => pull.runKey),
      delivered.repositories,
    ]).toEqual([
      { merges: 1, proofs: 1, unknown: 0 },
      ["pt-launch-7"],
      [{ repo, repositoryId: 4001, runKey: "pt-launch-7" }],
    ]);
  });

  test("two segments of one run that both name one merge revision count it once", async () => {
    const renamed = { repo: "acme/old-name", registrationVersion: "0" };
    const { store } = answering({
      [experiment]: [
        coverage(),
        coverage(renamed),
        mergeRow("m1", 7, "2026-12-25 10:00:00.000"),
        mergeRow("m1", 7, "2026-12-25 10:00:00.000", renamed),
      ],
    });
    expect(counts(await refreshed(model(), store))).toEqual({ merges: 1, proofs: 1, unknown: 0 });
  });

  test.each([
    ["the larger name first", "acme/renamed", "acme/Original", "two-launch-1"],
    ["the smaller name first", "acme/Original", "acme/renamed", "one-launch-1"],
  ])(
    "uses the minimum repository name per revision with %s",
    async (_, earlierName, laterName, expectedRun) => {
      const one = { repo: earlierName };
      const two = { experimentId: "exp-two", runKey: "two-launch-1", repo: laterName };
      const otherRevision = { repo: "acme/Independent", registrationVersion: "2" };
      const scope = [experiment, "exp-two"];
      const { store } = answering({
        [experiment]: [
          coverage(one),
          coverage(otherRevision),
          mergeRow("renamed-merge", 7, "2026-12-25 10:00:00.000", one),
          mergeRow("separate-merge", 8, "2026-12-25 11:00:00.000", otherRevision),
          { ...commitRow("renamed-push", "direct", "2026-12-25 12:00:00.000"), ...one },
        ],
        "exp-two": [
          coverage(two),
          mergeRow("renamed-merge", 7, "2026-12-25 10:00:00.000", two),
          { ...commitRow("renamed-push", "direct", "2026-12-25 12:00:00.000"), ...two },
        ],
      });
      using db = model(scope);
      const delivered = await refreshed(db, store, { scope });
      expect({
        ...counts(delivered),
        pulls: delivered.pulls.map(({ repo, repositoryId, runKey, sha, number, kind }) => ({
          repo,
          repositoryId,
          runKey,
          sha,
          number,
          kind,
        })),
        commits: delivered.commits.map(({ repo, repositoryId, runKey, sha, kind }) => ({
          repo,
          repositoryId,
          runKey,
          sha,
          kind,
        })),
      }).toEqual({
        merges: 2,
        proofs: 2,
        unknown: 0,
        pulls: [
          {
            repo: "acme/Original",
            repositoryId: 4001,
            runKey: expectedRun,
            sha: "renamed-merge",
            number: 7,
            kind: "proof",
          },
          {
            repo: "acme/Independent",
            repositoryId: 4001,
            runKey: "one-launch-1",
            sha: "separate-merge",
            number: 8,
            kind: "proof",
          },
        ],
        commits: [
          {
            repo: "acme/Original",
            repositoryId: 4001,
            runKey: expectedRun,
            sha: "renamed-push",
            kind: "proof",
          },
        ],
      });
    }
  );

  test.each([
    { order: "old then new", reverse: false },
    { order: "new then old", reverse: true },
  ])("combines changed paths and file reasons across a rename, $order", async ({ reverse }) => {
    const file = (path: string, complete: number, reason?: string) => ({
      ...proofDrop[0],
      old_path: path,
      new_path: path,
      complete,
      reason,
    });
    const definitions = {
      before_count: 1,
      after_count: 0,
      declarations: [
        { side: "before", kind: "def", name: "sampleDefinition", count: 1 },
        { side: "after", kind: "def", name: "sampleDefinition", count: 0 },
      ],
    };
    const theorem = {
      before_count: 0,
      after_count: 0,
      declarations: [{ side: "after", kind: "theorem", name: "sampleTheorem", count: 0 }],
    };
    const segments = [
      {
        repo: "acme/Original",
        files: [
          file("shared/Proof.lean", 0, "read blocked"),
          file("refused/Proof.lean", 0, "zipped source unreadable"),
          file("src/OnlyDefinitions.lean", 0, "file listing refused"),
          file("src/Unverified/Proof.lean", 0, "file evidence missing"),
          file("unexplained/Proof.lean", 0, ""),
          file("with-reason/Proof.lean", 0),
          { ...file("\u{10400}/Proof.lean", 1), ...theorem },
        ],
      },
      {
        repo: "acme/renamed",
        files: [
          { ...file("shared/Proof.lean", 1, "stale failure"), ...theorem },
          { ...file("src/Invariant.lean", 1), ...theorem },
          file("refused/Proof.lean", 0, "Archive unavailable"),
          { ...file("src/OnlyDefinitions.lean", 1), ...definitions },
          { ...file("src/OtherDefinitions/Proof.lean", 1), ...definitions },
          file("src/Unverified/Proof.lean", 1),
          file("unexplained/Proof.lean", 0),
          file("with-reason/Proof.lean", 0, "permission denied"),
          { ...file("\uFF21/Proof.lean", 1), ...theorem },
        ],
      },
    ];
    const scope = [experiment, "exp-two"];
    const { store } = answering(
      Object.fromEntries(
        (reverse ? segments.toReversed() : segments).map(({ repo, files }, index) => {
          const id = index === 0 ? experiment : "exp-two";
          const attribution = { experimentId: id, runKey: `fixture-launch-${index}`, repo };
          const evidence = { ...attribution, files, evidence: "declarations_incomplete" };
          return [
            id,
            [
              coverage(attribution),
              mergeRow("renamed-merge", 7, "2026-12-25 10:00:00.000", evidence),
              { ...commitRow("renamed-push", "direct", "2026-12-25 12:00:00.000"), ...evidence },
            ],
          ];
        })
      )
    );
    using db = model(scope);
    const delivered = await refreshed(db, store, { scope });
    const { pulls, commits, reason } = delivered;
    expect(counts(delivered)).toEqual({ merges: 1, proofs: null, unknown: 1 });
    expect(reason).toEqual(expect.any(String));
    const expectedPaths = [
      { path: "refused/Proof.lean", reason: "Archive unavailable" },
      { path: "shared/Proof.lean", reason: null },
      { path: "src/Invariant.lean", reason: null },
      { path: "src/OnlyDefinitions.lean", reason: null },
      { path: "src/Unverified/Proof.lean", reason: null },
      { path: "unexplained/Proof.lean", reason: "the merge facts give no reason for this file" },
      { path: "with-reason/Proof.lean", reason: "permission denied" },
      { path: "\uFF21/Proof.lean", reason: null },
      { path: "\u{10400}/Proof.lean", reason: null },
    ];
    expect({ pulls, commits }).toMatchObject({
      pulls: [
        {
          sha: "renamed-merge",
          repo: "acme/Original",
          kind: "unknown",
          changedPaths: expectedPaths,
        },
      ],
      commits: [
        {
          sha: "renamed-push",
          repo: "acme/Original",
          kind: "unknown",
          changedPaths: expectedPaths,
        },
      ],
    });
  });

  test.each([
    { change: "registration", reverse: false },
    { change: "registration", reverse: true },
    { change: "repository", reverse: false },
    { change: "repository", reverse: true },
  ])(
    "counts declared proofs across a $change change, reverse: $reverse",
    async ({ change, reverse }) => {
      const rowsOf = (repo: string, registrationVersion: string, path: string, name: string) => {
        const segment = { repo, registrationVersion };
        const evidence = {
          ...segment,
          evidence: "declarations_complete",
          files: [
            {
              ...proofDrop[0],
              old_path: path,
              new_path: path,
              declarations: [
                { side: "before", kind: "theorem", name, count: 1 },
                { side: "after", kind: "theorem", name, count: 0 },
              ],
            },
          ],
        };
        return [
          coverage(segment),
          mergeRow("declared-merge", 31, "2026-12-25 10:00:00.000", evidence),
          { ...commitRow("declared-push", "direct", "2026-12-25 12:00:00.000"), ...evidence },
        ];
      };
      const changesRepository = change === "repository";
      const selected = changesRepository ? "example/archive" : "example/current";
      const rows = [
        ...rowsOf("example/current", "3", "Sample/Read.lean", "Sample.read"),
        ...rowsOf(selected, changesRepository ? "3" : "4", "Sample/Write.lean", "Sample.write"),
      ];
      const { store } = answering({ [experiment]: reverse ? rows.toReversed() : rows });
      using db = model();
      const { merges, proofs, proofChanges, unknown, pulls, commits } = await refreshed(db, store);
      const changedPaths = [
        { path: "Sample/Read.lean", reason: null },
        { path: "Sample/Write.lean", reason: null },
      ];
      expect({ merges, proofs, proofChanges, unknown, pulls, commits }).toMatchObject({
        merges: 1,
        proofs: 1,
        proofChanges: 0,
        unknown: 0,
        pulls: [{ sha: "declared-merge", repo: selected, kind: "proof", changedPaths }],
        commits: [{ sha: "declared-push", repo: selected, kind: "proof", changedPaths }],
      });
    }
  );

  test.each([false, true])(
    "two measures sharing a registration and repository cover and count the same merge, reverse: %s",
    async (reverse) => {
      const path = "Sample/Read.lean";
      const rows = ["correctness", "performance"].flatMap((measure) => {
        const evidence = {
          measure,
          evidence: "declarations_complete",
          files: [
            {
              ...proofDrop[0],
              old_path: path,
              new_path: path,
              declarations: [
                { side: "before", kind: "theorem", name: "Sample.read", count: 1 },
                { side: "after", kind: "theorem", name: "Sample.read", count: 0 },
              ],
            },
          ],
        };
        return [
          coverage({ measure }),
          mergeRow("shared-merge", 31, "2026-12-25 10:00:00.000", evidence),
          { ...commitRow("shared-push", "direct", "2026-12-25 12:00:00.000"), ...evidence },
        ];
      });
      using db = model();
      const { store } = answering({ [experiment]: reverse ? rows.toReversed() : rows });
      const delivered = await refreshed(db, store);
      expect(counts(delivered)).toEqual({ merges: 1, proofs: 1, unknown: 0 });
      const changedPaths = [{ path, reason: null }];
      expect(delivered.pulls).toMatchObject([{ sha: "shared-merge", kind: "proof", changedPaths }]);
      expect(delivered.commits).toMatchObject([
        { sha: "shared-push", kind: "proof", changedPaths },
      ]);
    }
  );

  test("reads the provider's file tuples and keeps the unread file reason", async () => {
    const path = "Sample/Read.lean";
    const { store } = answering({
      [experiment]: [
        coverage(),
        mergeRow("tuple", 31, "2026-12-25 10:00:00.000", {
          evidence: "declarations_complete",
          files: [
            [
              path,
              path,
              "modified",
              1,
              0,
              1,
              [
                ["before", "theorem", "Sample.read", 1],
                ["after", "theorem", "Sample.read", 0],
              ],
              "",
            ],
          ],
        }),
        mergeRow("unread", 32, "2026-12-25 11:00:00.000", {
          evidence: "declarations_incomplete",
          files: [[path, path, "modified", null, null, 0, [], "source refused"]],
        }),
      ],
    });
    using db = model();
    const delivered = await refreshed(db, store);
    expect(counts(delivered)).toEqual({ merges: 2, proofs: null, unknown: 1 });
    expect(delivered.pulls).toMatchObject([
      { sha: "tuple", kind: "proof", changedPaths: [{ path, reason: null }] },
      { sha: "unread", kind: "unknown", changedPaths: [{ path, reason: "source refused" }] },
    ]);
  });

  test("the provider's nullable push attribution leaves a proof-touching push unresolved", async () => {
    const push = commitRow("possibly-merged", "direct", "2026-12-25 12:00:00.000");
    const { store } = answering({
      [experiment]: [
        coverage(),
        mergeRow("known-merge", 31, "2026-12-25 10:00:00.000"),
        push,
        {
          ...push,
          prState: null,
        },
      ],
    });
    using db = model();
    const delivered = await refreshed(db, store);
    expect(counts(delivered)).toEqual({ merges: 1, proofs: null, unknown: 0 });
    expect(delivered.commits).toEqual([]);
    expect(readMerges(db, [experiment], from, to, "g1", project).gaps.unresolved).toBe(1);
  });

  test.each([
    { times: ["2026-12-25 12:00:00.000", null], at: "2026-12-25T12:00:00.000Z" },
    { times: [null, "2026-12-25 12:00:00.000"], at: "2026-12-25T12:00:00.000Z" },
    { times: [null, null], at: null },
    { times: ["2026-12-25 12:00:00.000", "2026-12-25 13:00:00.000"], at: null },
    {
      times: ["2026-12-25 12:00:00.000", "2026-12-25 13:00:00.000", "2026-12-25 12:00:00.000"],
      registrations: ["3", "3", "4"],
      at: null,
    },
    {
      times: ["2026-12-25 12:00:00.000", "2026-12-25 13:00:00.000", "2026-12-25 12:00:00.000"],
      registrations: ["3", "3", "4"],
      at: null,
      saved: true,
    },
  ])(
    "lists a declaration-era push at its single known time $times, saved: $saved",
    async ({ times, registrations = times.map((_, index) => String(index + 3)), at, saved }) => {
      const path = "Sample/Read.lean";
      const rows = [
        ...Array.from(new Set(registrations), (registrationVersion) =>
          coverage({ registrationVersion })
        ),
        ...times.map((time, index) => ({
          ...commitRow("declared-push", "direct", time),
          registrationVersion: registrations[index],
          evidence: "declarations_complete",
          files: [
            {
              ...proofDrop[0],
              old_path: path,
              new_path: path,
              declarations: [
                { side: "before", kind: "theorem", name: "Sample.read", count: 1 },
                { side: "after", kind: "theorem", name: "Sample.read", count: 0 },
              ],
            },
          ],
        })),
      ];
      using db = model();
      await refreshed(db, answering({ [experiment]: rows }).store);
      if (saved)
        db.run(
          "UPDATE experiment_merge_facts SET declaration_kind = NULL, declaration_gap = NULL, conflicting_commit_times = NULL"
        );
      const { delivered } = readMerges(db, [experiment], from, to, "g1", project);
      expect(counts(delivered)).toEqual({ merges: 0, proofs: 0, unknown: 0 });
      expect(delivered.commits).toMatchObject(
        at === null
          ? []
          : [
              {
                sha: "declared-push",
                kind: "proof",
                committedAt: at,
                changedPaths: [{ path, reason: null }],
              },
            ]
      );
    }
  );

  test("a declaration without a placeholder count leaves a merge unknown", async () => {
    const { store } = answering({
      [experiment]: [
        coverage(),
        mergeRow("missing-count", 31, "2026-12-25 10:00:00.000", {
          evidence: "declarations_complete",
          files: [
            {
              ...proofDrop[0],
              declarations: [
                { side: "before", kind: "theorem", name: "Sample.read", count: 1 },
                { side: "after", kind: "theorem", name: "Sample.read" },
              ],
            },
          ],
        }),
      ],
    });
    using db = model();
    await refreshed(db, store);
    const { delivered, gaps } = readMerges(db, [experiment], from, to, "g1", project);
    expect(counts(delivered)).toEqual({ merges: 1, proofs: null, unknown: 1 });
    expect(gaps.count).toBe(1);
  });

  test("two experiments of one scope sharing a repository and a pull request count it once", async () => {
    const two = { experimentId: "exp-two", runKey: "two-launch-1" };
    const { store } = answering({
      [experiment]: [coverage(), mergeRow("m1", 7, "2026-12-25 10:00:00.000")],
      "exp-two": [coverage(two), mergeRow("m1", 7, "2026-12-25 10:00:00.000", two)],
    });
    const scope = [experiment, "exp-two"];
    expect(counts(await refreshed(model(scope), store, { scope }))).toEqual({
      merges: 1,
      proofs: 1,
      unknown: 0,
    });
  });

  describe("two launches of one repository, each with its own experiment ID", () => {
    const studies = () => {
      const { store } = answering({
        "study-a": [
          coverage({ experimentId: "study-a", runKey: "a-launch-1" }),
          mergeRow("m1", 1, "2026-12-25 10:00:00.000", {
            experimentId: "study-a",
            runKey: "a-launch-1",
          }),
        ],
        "study-b": [
          coverage({ experimentId: "study-b", runKey: "b-launch-1" }),
          mergeRow("m2", 2, "2026-12-25 11:00:00.000", {
            experimentId: "study-b",
            runKey: "b-launch-1",
          }),
        ],
      });
      return store;
    };

    test("each scope alone shows only its own merge, and its grades read unknown", async () => {
      const db = model(["study-a", "study-b"]);
      await refreshed(db, studies(), { scope: [] });
      const alone = (id: string) => ({
        pulls: numbers(readMerges(db, [id], from, to, "g1", project).delivered),
        grades: readGraded(),
      });
      const unconfigured = { reason: "no project is configured for the scoped grade read" };
      expect([alone("study-a"), alone("study-b")]).toEqual([
        { pulls: [1], grades: unconfigured },
        { pulls: [2], grades: unconfigured },
      ]);
    });
  });

  test("a missing grade reads unknown with a reason, never 0, whether or not the merges are known", async () => {
    const unread = await refreshed(model(), answering({}).store);
    const known = await refreshed(
      model(),
      answering({
        [experiment]: [coverage(), mergeRow("m1", 1, "2026-12-25 10:00:00.000")],
      }).store
    );
    expect({ merges: [unread.merges, known.merges], grades: readGraded() }).toEqual({
      merges: [null, 1],
      grades: { reason: "no project is configured for the scoped grade read" },
    });
  });

  test("a window across two pieces gives the merges of both, each counted once", async () => {
    const split = "2026-12-26 06:00:00.000";
    const answer =
      (second: Raw = {}) =>
      (params: Params) =>
        params.since === split
          ? [
              coverage({ coveredFrom: split, ...second }),
              mergeRow("m2", 8, "2026-12-26 10:00:00.000"),
            ]
          : [coverage({ coveredUntil: split }), mergeRow("m1", 7, "2026-12-25 10:00:00.000")];
    const both = await refreshed(model(), answering(answer()).store, { over: longCut });
    const partial = await refreshed(model(), answering(answer({ state: "partial" })).store, {
      over: longCut,
    });
    expect({
      both: [counts(both), numbers(both)],
      partial: counts(partial),
    }).toEqual({
      both: [{ merges: 2, proofs: 2, unknown: 0 }, [7, 8]],
      partial: unknownCounts,
    });
  });

  test("two pull requests for one merge commit make that merge unknown", async () => {
    const { store } = answering({
      [experiment]: [
        coverage(),
        mergeRow("m1", 7, "2026-12-25 10:00:00.000"),
        mergeRow("m1", 8, "2026-12-25 10:00:00.000"),
      ],
    });
    const delivered = await refreshed(model(), store);
    expect([counts(delivered), delivered.pulls.map((pull) => [pull.number, pull.kind])]).toEqual([
      { merges: 1, proofs: null, unknown: 1 },
      [[null, "unknown"]],
    ]);
  });

  const renamed = { repositoryId: 4001, repo: "acme/old-name", registrationVersion: "0" };
  const places: [string, (second: number) => Record<string, Raw[]>][] = [
    [
      "one segment",
      (second) => ({
        [experiment]: [
          coverage(),
          mergeRow("m1", 7, "2026-12-25 10:00:00.000"),
          mergeRow("m2", second, "2026-12-25 11:00:00.000"),
        ],
      }),
    ],
    [
      "two segments of one repository",
      (second) => ({
        [experiment]: [
          coverage(),
          coverage(renamed),
          mergeRow("m1", 7, "2026-12-25 10:00:00.000"),
          mergeRow("m2", second, "2026-12-25 11:00:00.000", renamed),
        ],
      }),
    ],
    [
      "two experiments of the scope",
      (second) => ({
        [experiment]: [coverage(), mergeRow("m1", 7, "2026-12-25 10:00:00.000")],
        "exp-two": [
          coverage({ experimentId: "exp-two", runKey: "two-launch-1" }),
          mergeRow("m2", second, "2026-12-25 11:00:00.000", {
            experimentId: "exp-two",
            runKey: "two-launch-1",
          }),
        ],
      }),
    ],
  ];
  test.each(places)(
    "two merge commits for one pull request make merges unknown in %s, and separate pull requests count once each",
    async (_, answers) => {
      const scope = Object.keys(answers(7));
      const read = async (second: number) =>
        counts(await refreshed(model(scope), answering(answers(second)).store, { scope }));
      expect({ one: await read(7), two: await read(8) }).toEqual({
        one: unknownCounts,
        two: { merges: 2, proofs: 2, unknown: 0 },
      });
    }
  );

  test("one pull request number in two repositories names two pull requests: each merged once counts", async () => {
    const helper = { repositoryId: 4002, repo: "acme/helper" };
    const { store } = answering({
      [experiment]: [
        coverage(),
        coverage(helper),
        mergeRow("m1", 7, "2026-12-25 10:00:00.000"),
        mergeRow("m2", 7, "2026-12-25 11:00:00.000", helper),
      ],
    });
    expect(counts(await refreshed(model(), store))).toEqual({ merges: 2, proofs: 2, unknown: 0 });
  });

  test("a second revision outside the window can make the pull request count unknown", async () => {
    const split = "2026-12-26 06:00:00.000";
    const answer = (second: number) => (params: Params) =>
      params.since === split
        ? [coverage({ coveredFrom: split }), mergeRow("m2", second, "2026-12-26 13:00:00.000")]
        : [coverage({ coveredUntil: split }), mergeRow("m1", 7, "2026-12-20 10:00:00.000")];
    const read = async (second: number) => {
      const db = model();
      await refreshed(db, answering(answer(second)).store, { over: longCut });
      return counts(
        readMerges(db, [experiment], at("2026-12-26T12:00:00Z"), to, "g1", project).delivered
      );
    };
    expect({ one: await read(7), two: await read(8) }).toEqual({
      one: unknownCounts,
      two: { merges: 1, proofs: 1, unknown: 0 },
    });
  });

  test("two merge times for one merge make every period unknown", async () => {
    const { store } = answering({
      [experiment]: [
        coverage(),
        mergeRow("m1", 7, "2026-12-25 10:00:00.000"),
        mergeRow("m1", 7, "2026-12-25 11:00:00.000"),
      ],
    });
    expect(counts(await refreshed(model(), store))).toEqual(unknownCounts);
  });

  test("a missing merge time is filled from a row of the same pull request and merge commit", async () => {
    const { store } = answering({
      [experiment]: [
        coverage(),
        mergeRow("m1", 7, null),
        mergeRow("m1", 7, "2026-12-25 10:00:00.000"),
      ],
    });
    const delivered = await refreshed(model(), store);
    expect([counts(delivered), delivered.pulls.map((pull) => pull.mergedAt)]).toEqual([
      { merges: 1, proofs: 1, unknown: 0 },
      ["2026-12-25T10:00:00.000Z"],
    ]);
  });

  test("no receipt time stands in for a missing merge time: the merge could fall in any period", async () => {
    const { store } = answering({ [experiment]: [coverage(), mergeRow("m1", 7, null)] });
    expect(counts(await refreshed(model(), store))).toEqual(unknownCounts);
  });

  test("two rows of one merge commit whose files or evidence differ leave its kind unknown, in either order", async () => {
    const proof = mergeRow("m1", 7, "2026-12-25 10:00:00.000");
    const kept = mergeRow("m1", 7, "2026-12-25 10:00:00.000", {
      files: [
        {
          ...proofDrop[0],
          before_count: 2,
          after_count: 2,
          declarations: [
            { side: "before", kind: "theorem", name: "Sample.proof", count: 2 },
            { side: "after", kind: "theorem", name: "Sample.proof", count: 2 },
          ],
        },
      ],
    });
    const incomplete = mergeRow("m1", 7, "2026-12-25 10:00:00.000", {
      evidence: "declarations_incomplete",
    });
    const kinds = [];
    for (const rows of [
      [proof, kept],
      [kept, proof],
      [proof, incomplete],
      [incomplete, proof],
    ]) {
      const delivered = await refreshed(
        model(),
        answering({ [experiment]: [coverage(), ...rows] }).store
      );
      kinds.push(delivered.pulls.map((pull) => pull.kind));
    }
    expect(kinds).toEqual([["unknown"], ["unknown"], ["unknown"], ["unknown"]]);
  });

  test("its control: two rows of one merge commit that agree keep its kind", async () => {
    const proof = mergeRow("m1", 7, "2026-12-25 10:00:00.000");
    const delivered = await refreshed(
      model(),
      answering({ [experiment]: [coverage(), proof, proof] }).store
    );
    expect(delivered.pulls.map((pull) => pull.kind)).toEqual(["proof"]);
  });

  test.each([false, true])(
    "contradictory declarations in one segment leave the revision unknown, reverse: %s",
    async (reverse) => {
      const evidence = (name: string) => ({
        evidence: "declarations_complete",
        files: [
          {
            ...proofDrop[0],
            declarations: [
              { side: "before", kind: "theorem", name, count: 1 },
              { side: "after", kind: "theorem", name, count: 0 },
            ],
          },
        ],
      });
      const first = evidence("Sample.read");
      const second = evidence("Sample.write");
      const { store } = answering({
        [experiment]: [
          coverage(),
          ...(reverse ? [second, first] : [first, second]).flatMap((revision) => [
            mergeRow("m1", 7, "2026-12-25 10:00:00.000", revision),
            { ...commitRow("p1", "direct", "2026-12-25 12:00:00.000"), ...revision },
          ]),
        ],
      });
      using db = model();
      const delivered = await refreshed(db, store);
      expect(counts(delivered)).toEqual({ merges: 1, proofs: null, unknown: 1 });
      expect(delivered.pulls).toMatchObject([{ kind: "unknown", changedPaths: null }]);
      expect(delivered.commits).toMatchObject([{ kind: "unknown", changedPaths: null }]);
    }
  );

  test.each([false, true])(
    "keeps proof paths from equivalent rows in one segment, reverse: %s",
    async (reverse) => {
      const path = "src/Repeated/Proof.lean";
      const unread = "src/Repeated/Unavailable.lean";
      const evidence = (reason: string) => ({
        evidence: "declarations_complete",
        files: [
          {
            ...proofDrop[0],
            old_path: path,
            new_path: path,
            before_count: 0,
            after_count: 0,
            declarations: [{ side: "after", kind: "theorem", name: "sampleDeclaration", count: 0 }],
          },
          {
            ...proofDrop[0],
            old_path: unread,
            new_path: unread,
            before_count: null,
            after_count: null,
            complete: 0,
            declarations: [],
            reason,
          },
        ],
      });
      const rows = [evidence("working tree unavailable"), evidence("file read refused")];
      const { store } = answering({
        [experiment]: [
          coverage(),
          ...(reverse ? rows.toReversed() : rows).flatMap((row) => [
            mergeRow("repeated-merge", 7, "2026-12-25 10:00:00.000", row),
            { ...commitRow("repeated-push", "direct", "2026-12-25 12:00:00.000"), ...row },
          ]),
        ],
      });
      using db = model();
      const { pulls, commits } = await refreshed(db, store);
      const changedPaths = [
        { path, reason: null },
        { path: unread, reason: "file read refused" },
      ];
      expect({ pulls, commits }).toMatchObject({
        pulls: [{ sha: "repeated-merge", changedPaths }],
        commits: [{ sha: "repeated-push", changedPaths }],
      });
    }
  );

  test("a changed file reason survives refresh and does not affect its merge verdict", async () => {
    using db = model();
    const merge = (reason: string) =>
      mergeRow("unreadable", 7, "2026-12-25 10:00:00.000", {
        evidence: "declarations_incomplete",
        files: [
          {
            ...proofDrop[0],
            before_count: null,
            after_count: null,
            complete: 0,
            declarations: [],
            reason,
          },
        ],
      });
    const first = merge("unsupported_lean_header");
    const second = merge("rocq_not_read");
    const read = (rows: Raw[]) =>
      refreshed(db, answering({ [experiment]: [coverage(), ...rows] }).store);
    const initial = await read([first]);
    const repeated = await read([second, first]);
    const updated = await read([second]);
    for (const result of [initial, repeated, updated]) {
      expect(counts(result)).toEqual({ merges: 1, proofs: null, unknown: 1 });
      expect(result.pulls.map(({ kind }) => kind)).toEqual(["unknown"]);
      expect(result.reason).toBe(initial.reason);
    }
    expect(initial.pulls[0]?.changedPaths).toEqual([
      { path: "Linux/A/Proof.lean", reason: "unsupported_lean_header" },
    ]);
    expect(repeated.pulls[0]?.changedPaths?.map(({ path }) => path)).toEqual([
      "Linux/A/Proof.lean",
    ]);
    expect(updated.pulls[0]?.changedPaths).toEqual([
      { path: "Linux/A/Proof.lean", reason: "rocq_not_read" },
    ]);
  });

  test("a merge with no pull request number is a merge of unknown kind", async () => {
    const { store } = answering({
      [experiment]: [coverage(), mergeRow("m1", null, "2026-12-25 10:00:00.000")],
    });
    const delivered = await refreshed(model(), store);
    expect([counts(delivered), delivered.pulls.map((pull) => [pull.number, pull.kind])]).toEqual([
      { merges: 1, proofs: null, unknown: 1 },
      [[null, "unknown"]],
    ]);
  });

  const undatedFilenameOnlyPush = (sha: string, fields: Raw = {}) =>
    mergeRow(sha, null, null, {
      kind: "commit",
      prState: "direct",
      evidence: "complete",
      files: [
        {
          old_path: "Linux/A/Proof.lean",
          new_path: "Linux/A/Proof.lean",
          status: "modified",
          before_count: 1,
          after_count: 0,
          complete: 1,
        },
      ],
      ...fields,
    });

  test("a direct push is listed beside the merges, also one with no commit time, and an unresolved commit touching a proof file leaves the proofs unknown", async () => {
    using db = model();
    const noMatch = {
      ...proofDrop[0],
      old_path: "Linux/A/Other.lean",
      new_path: "Linux/A/Other.lean",
      declarations: undefined,
    };
    await refreshed(
      db,
      answering({
        [experiment]: [
          coverage(),
          commitRow("d1", "direct", "2026-12-25 12:00:00.000"),
          undatedFilenameOnlyPush("d2"),
          undatedFilenameOnlyPush("omitted", { files: [noMatch] }),
        ],
      }).store
    );
    const { delivered: direct, source } = readMerges(db, [experiment], from, to, "g1", project);
    expect(direct.proofChanges).toBe(0);
    expect(direct.reason).toBeNull();
    expect(source.reason).toBeNull();
    expect(direct.commits[0]).toMatchObject({ sha: "d2", changedPaths: null });
    expect(direct.commits[0]?.changedPathsReason).toBe("declarations");
    expect(
      db.query("SELECT declaration_gap AS gap FROM experiment_merge_facts WHERE sha = 'd2'").get()
    ).toEqual({ gap: "declarations" });
    const unresolved = await refreshed(
      model(),
      answering({ [experiment]: [coverage(), commitRow("u1", "none", "2026-12-25 12:00:00.000")] })
        .store
    );
    expect({
      direct: [
        counts(direct),
        direct.commits.map((change) => [change.sha, change.committedAt, change.kind]),
      ],
      unresolved: [counts(unresolved), unresolved.commits],
    }).toEqual({
      direct: [
        { merges: 0, proofs: 0, unknown: 0 },
        [
          ["d2", null, "unknown"],
          ["d1", "2026-12-25T12:00:00.000Z", "proof"],
        ],
      ],
      unresolved: [{ merges: 0, proofs: null, unknown: 0 }, []],
    });
  });

  test("a direct push with no time from a piece outside the window is listed with its source among the sources the merges were read from", async () => {
    const split = "2026-12-26 06:00:00.000";
    const helper = { repositoryId: 4002, repo: "acme/helper" };
    const answer = (params: Params) =>
      params.since === split
        ? [coverage({ coveredFrom: split })]
        : [coverage({ coveredUntil: split }), undatedFilenameOnlyPush("d1", helper)];
    const db = model();
    await refreshed(db, answering(answer).store, { over: longCut });
    const delivered = readMerges(
      db,
      [experiment],
      at("2026-12-26T12:00:00Z"),
      to,
      "g1",
      project
    ).delivered;
    expect({
      commits: delivered.commits.map((commit) => [commit.sha, commit.repo]),
      sources: delivered.repositories.map((source) => [source.repo, source.repositoryId]),
    }).toEqual({
      commits: [["d1", helper.repo]],
      sources: [
        [helper.repo, helper.repositoryId],
        [repo, 4001],
      ],
    });
  });

  test("a commit with no time, in an answer outside the window whose rows name no positive repository ID, is not listed, and the item reader answers", async () => {
    const split = "2026-12-26 06:00:00.000";
    const answer = (repositoryId: number | null) => (params: Params) =>
      params.since === split
        ? [coverage({ coveredFrom: split })]
        : [
            coverage({ repositoryId, coveredUntil: split }),
            undatedFilenameOnlyPush("d1", { repositoryId }),
          ];
    const itemOf = async (repositoryId: number | null) => {
      const opened = openModel(":memory:", migrations);
      opened.db.run(
        `UPDATE generation SET id = 'g1', start_at = ?1, end_at = ?2, observed_at = ?2,
          published_at = ?2, session_spans_generation_id = 'g1', work_sums_generation_id = 'g1',
          uncounted_work_generation_id = 'g1'`,
        [longCut.from, longCut.to]
      );
      await refreshed(model([experiment], opened.db), answering(answer(repositoryId)).store, {
        over: longCut,
      });
      try {
        const body = withExperimentSelection(
          opened,
          {
            scope: { kind: "experiments", ids: [experiment] },
            window: { from: "2026-12-26T12:00:00.000Z", to: "2026-12-27T00:00:00.000Z" },
          },
          (read) => readExperiment(opened.db, read, { project })
        );
        return [
          body.delivered.merges,
          body.delivered.commits.map((change) => [change.sha, change.repositoryId]),
        ];
      } finally {
        opened.close();
      }
    };
    expect({ none: await itemOf(null), zero: await itemOf(0), named: await itemOf(4001) }).toEqual({
      none: [0, []],
      zero: [0, []],
      named: [0, [["d1", 4001]]],
    });
  });

  test("a row the step cannot read fails the step, and the section reads unknown with the time of the failure", async () => {
    const { store } = answering({ [experiment]: [coverage({ kind: "merge" })] });
    const delivered = await refreshed(model(), store);
    expect(counts(delivered)).toEqual(unknownCounts);
    expect(delivered.reason).toContain("27 Dec, 06:00 UTC");
  });

  test("a refused store answer through the real reader keeps the last good merge facts", async () => {
    using db = model();
    let rows = [coverage(), mergeRow("kept", 7, "2026-12-25 10:00:00.000")];
    let resultRows: number | null = 2;
    const server = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      fetch() {
        const headers = new Headers();
        if (resultRows !== null)
          headers.set("X-ClickHouse-Summary", JSON.stringify({ result_rows: String(resultRows) }));
        return new Response(`${rows.map((row) => JSON.stringify(row)).join("\n")}\n`, { headers });
      },
    });
    const query = (generation = "g1") =>
      readMerges(db, [experiment], from, to, generation, project);
    try {
      const store = createReader({ TRANSCRIPT_STORE_URL: server.url.href });
      expect(counts(await refreshed(db, store))).toEqual({ merges: 1, proofs: 1, unknown: 0 });
      const good = query();
      expect(good.source).toEqual({
        observedAt: "2026-12-27T06:00:00.000Z",
        version: "v1",
        publishedAt: "2026-12-27T05:00:00.000Z",
        reason: null,
      });

      const newer = { version: "v2", runAt: "2026-12-27 06:01:00.000" };
      rows = [coverage(newer), mergeRow("fresh", 9, "2026-12-25 11:00:00.000", newer)];
      const step = mergeFactsRefresh(store, project);
      const later = { ...cut, to: cut.to + 60 * 60_000 };
      const reasons = new Set<string | null>();
      for (const [announced, cause, received] of [
        [null, "missing", 0],
        [3, "short", 2],
        [1, "surplus", 2],
      ] as const) {
        resultRows = announced;
        let refused: unknown;
        const prepared = await prepareSurfaces(
          db,
          surfaceGenerationRead(db, "experiment_memberships"),
          [
            {
              ...step,
              async prepare(...args) {
                try {
                  return await step.prepare(...args);
                } catch (error) {
                  refused = error;
                  throw error;
                }
              },
            },
          ],
          { ...later, observedAt: later.to },
          new AbortController().signal,
          surfaceStepBudgetMs
        );
        db.transaction(() => writeSurfaces(db, prepared, "g2", later.to, surfaceStepBudgetMs))();
        expect(refused).toBeInstanceOf(StoreIncompleteError);
        expect(refused).toMatchObject({ rowCountFailure: cause, expected: announced, received });
        const preparation = surfacePreparation(db, mergeFactsSurface(project));
        expect(preparation).toMatchObject({
          generation: "g1",
          observedAt: cut.to,
          failedAt: later.to,
        });
        expect(preparation?.reason).toEqual(expect.any(String));
        const kept = query("g2");
        expect(kept.delivered).toEqual(good.delivered);
        expect(kept.source).toEqual({ ...good.source, reason: preparation?.reason ?? null });
        reasons.add(kept.source.reason);
      }
      expect(reasons.size).toBe(3);
      resultRows = 2;
      const fresh = await refreshed(db, store);
      expect(numbers(fresh)).toEqual([9]);
      expect(query().source).toMatchObject({ version: "v2", reason: null });
    } finally {
      await server.stop(true);
    }
  });

  test("switching the configured project with no refresh cannot disclose a kept answer", async () => {
    using db = model();
    const publish = (requestedProject: string, version: string, pulls: number[]) => {
      const fields = { project: requestedProject, version };
      return refreshed(
        db,
        answering({
          [experiment]: [
            coverage(fields),
            ...pulls.map((number) =>
              mergeRow(`m${number}`, number, `2026-12-25 ${number}:00:00.000`, fields)
            ),
          ],
        }).store,
        { requestedProject }
      );
    };
    const read = (configured: string | undefined) =>
      readMerges(db, [experiment], from, to, "g1", configured);
    await publish("ALPHA", "v1", [11]);
    const alpha = read("ALPHA");
    expect(counts(alpha.delivered)).toEqual({ merges: 1, proofs: 1, unknown: 0 });
    expect(numbers(alpha.delivered)).toEqual([11]);
    expect(alpha.source).toMatchObject({ version: "v1", publishedAt: "2026-12-27T05:00:00.000Z" });

    for (const other of [read("BETA"), read(undefined)]) {
      expect(counts(other.delivered)).toEqual(unknownCounts);
      expect(other.delivered).toMatchObject({ repositories: [], pulls: [], commits: [] });
      expect(other.delivered.reason).toEqual(expect.any(String));
      expect(other.source).toMatchObject({
        version: null,
        publishedAt: null,
        reason: expect.any(String),
      });
    }
    expect(read("ALPHA")).toEqual(alpha);
    await publish("BETA", "v2", [12, 13]);
    const beta = read("BETA");
    expect(counts(beta.delivered)).toEqual({ merges: 2, proofs: 2, unknown: 0 });
    expect(numbers(beta.delivered)).toEqual([12, 13]);
    expect(beta.source.version).toBe("v2");
    expect(counts(read("ALPHA").delivered)).toEqual(unknownCounts);
  });

  test("merge observation and refresh failures stay with the project that read them", async () => {
    using db = model();
    const publish = (requestedProject: string, version: string) => {
      const fields = { project: requestedProject, version };
      const { store } = answering({ [experiment]: [coverage(fields)] });
      return refreshed(db, store, { requestedProject });
    };
    const fail = async (requestedProject: string, status: number, generation: string) => {
      const { store } = answering(() => {
        throw new StoreResponseError(status, undefined, "");
      });
      const later = { ...cut, to: cut.to + 3_600_000 };
      const prepared = await prepareSurfaces(
        db,
        surfaceGenerationRead(db, "experiment_memberships"),
        [mergeFactsRefresh(store, requestedProject)],
        { ...later, observedAt: later.to },
        new AbortController().signal,
        surfaceStepBudgetMs
      );
      writeSurfaces(db, prepared, generation, later.to, surfaceStepBudgetMs);
    };
    const source = (configured: string | undefined, generation = "g2") =>
      readMerges(db, [experiment], from, to, generation, configured).source;

    await publish("ALPHA", "alpha-publication");
    await fail("ALPHA", 403, "g2");
    const alpha = source("ALPHA");
    expect(alpha).toMatchObject({
      observedAt: "2026-12-27T06:00:00.000Z",
      publishedAt: "2026-12-27T05:00:00.000Z",
      version: "alpha-publication",
    });
    expect(alpha.reason).toMatch(/\b403\b/);
    for (const configured of ["BETA", undefined]) {
      const unread = source(configured);
      expect(unread).toMatchObject({ observedAt: null, publishedAt: null, version: null });
      expect(unread.reason).toMatch(/\S/);
      expect(unread.reason).not.toMatch(/\b403\b/);
    }

    await fail("BETA", 401, "g3");
    const beta = source("BETA", "g3");
    expect(beta).toMatchObject({ observedAt: null, publishedAt: null, version: null });
    expect(beta.reason).toMatch(/\b401\b/);
    expect(beta.reason).not.toMatch(/\b403\b/);
    expect(source("ALPHA", "g3")).toEqual(alpha);

    await publish("BETA", "beta-publication");
    expect(source("BETA", "g1")).toMatchObject({ version: "beta-publication", reason: null });
    const replaced = source("ALPHA", "g1");
    expect(replaced).toMatchObject({ observedAt: null, publishedAt: null, version: null });
    expect(replaced.reason).not.toMatch(/\b403\b/);
  });

  test("keeps a legacy last-good merge observation only for the saved read's project", async () => {
    using db = model();
    const { store } = answering({
      [experiment]: [
        coverage({ version: "saved-publication" }),
        mergeRow("saved-merge", 17, "2026-12-25 00:00:01.000", { version: "saved-publication" }),
      ],
    });
    await refreshed(db, store);
    db.run(
      `UPDATE surface_preparations
       SET surface = 'experiment-merges', failed_at = ?, reason = ?
       WHERE surface = ?`,
      [cut.to + 3_600_000, "planted unowned failure", mergeFactsSurface(project)]
    );

    const held = readMerges(db, [experiment], from, to, "g2", project);
    expect(held.delivered.pulls.map(({ number }) => number)).toEqual([17]);
    expect(held.source).toMatchObject({
      observedAt: "2026-12-27T06:00:00.000Z",
      publishedAt: "2026-12-27T05:00:00.000Z",
      version: "saved-publication",
    });
    for (const configured of ["ALPHA", undefined]) {
      const unread = readMerges(db, [experiment], from, to, "g2", configured);
      expect(unread.delivered.merges).toBeNull();
      expect(unread.source).toMatchObject({ observedAt: null, publishedAt: null, version: null });
      expect(unread.source.reason).not.toContain("planted unowned failure");
    }
    expect(held.source.reason).not.toContain("planted unowned failure");
  });
});

describe("a read model that applied an earlier experiment.003", () => {
  const before005 = `
    CREATE TABLE experiment_merge_reads (
      experiment_id TEXT NOT NULL, requested_since INTEGER NOT NULL,
      requested_until INTEGER NOT NULL,
      consistent INTEGER NOT NULL CHECK (consistent IN (0, 1)),
      run_key TEXT, version TEXT, run_at INTEGER,
      PRIMARY KEY (experiment_id, requested_since)
    ) WITHOUT ROWID, STRICT;
    CREATE TABLE experiment_merge_coverage (
      experiment_id TEXT NOT NULL, requested_since INTEGER NOT NULL, segment TEXT NOT NULL,
      repository_id INTEGER, repo TEXT NOT NULL, registration_version TEXT, measure TEXT,
      covered_from INTEGER, covered_until INTEGER, extended_at INTEGER, state TEXT, reason TEXT,
      PRIMARY KEY (experiment_id, requested_since, segment)
    ) WITHOUT ROWID, STRICT;
    CREATE TABLE experiment_merge_facts (
      experiment_id TEXT NOT NULL, requested_since INTEGER NOT NULL, segment TEXT NOT NULL,
      sha TEXT NOT NULL, kind TEXT NOT NULL CHECK (kind IN ('merge', 'commit')),
      repository_id INTEGER, repo TEXT NOT NULL, number INTEGER, merged_at INTEGER,
      attribution TEXT
        CHECK (attribution IN ('matched', 'unattributed', 'times', 'shas')),
      pr_state TEXT, committed_at INTEGER, evidence TEXT NOT NULL,
      CHECK ((kind = 'merge') = (attribution IS NOT NULL AND pr_state IS NULL)),
      PRIMARY KEY (experiment_id, requested_since, segment, sha, kind)
    ) WITHOUT ROWID, STRICT;
    CREATE INDEX experiment_merge_facts_merged ON experiment_merge_facts (merged_at);
    CREATE TABLE experiment_merge_files (
      experiment_id TEXT NOT NULL, requested_since INTEGER NOT NULL, segment TEXT NOT NULL,
      sha TEXT NOT NULL, kind TEXT NOT NULL,
      old_path TEXT, new_path TEXT, status TEXT NOT NULL,
      sorry_before INTEGER, sorry_after INTEGER,
      complete INTEGER NOT NULL CHECK (complete IN (0, 1))
    ) STRICT;
    CREATE INDEX experiment_merge_files_commit
      ON experiment_merge_files (experiment_id, requested_since, segment, sha, kind);
  `;
  const migrationsBefore005 = migrations.filter(({ id }) => id < "experiment.005");
  const withBefore005 = () =>
    openModel(
      ":memory:",
      migrationsBefore005.map((migration) =>
        migration.id === "experiment.003" ? { ...migration, sql: before005 } : migration
      )
    ).db;
  const indexes = (db: Database) =>
    db
      .query<{ name: string; sql: string }, []>(
        `SELECT name, sql FROM sqlite_schema
         WHERE type = 'index' AND tbl_name LIKE 'experiment_merge_%' AND sql IS NOT NULL
         ORDER BY name`
      )
      .all()
      .map(({ name, sql }) => [name, sql.replace(/\s+/g, " ")]);
  const earlier: [string, () => Database][] = [
    [
      "its first text, holding a merge row of that text",
      () => {
        const { db } = openModel(":memory:", migrationsBefore005);
        db.run(
          "INSERT INTO experiment_merge_files (repo, number, adds_proof, paths) VALUES (?, 7, 1, ?)",
          [repo, '["Linux/A/Proof.lean"]']
        );
        return db;
      },
    ],
    [
      "the tables a model built before experiment.005 holds, with an answer of that model",
      () => {
        const db = withBefore005();
        db.run(
          `INSERT INTO experiment_merge_reads
             (experiment_id, requested_since, requested_until, consistent, run_key, version, run_at)
           VALUES (?, ?, ?, 1, ?, 'v0', ?)`,
          [experiment, from, to, runKey, from]
        );
        return db;
      },
    ],
  ];
  test.each(earlier)(
    "upgrades from %s: the merges read unknown until the next refresh, which writes again and counts the merge its read gives",
    async (_, build) => {
      const db = model([experiment], build());
      db.run("INSERT INTO surface_preparations VALUES (?, 'g0', ?, NULL, NULL, NULL)", [
        "experiment-merges",
        cut.from,
      ]);
      migrate(db, migrations);
      const upgraded = readMerges(db, [experiment], from, to, "g0", project).delivered;
      const { store } = answering({
        [experiment]: [coverage(), mergeRow("m1", 7, "2026-12-25 10:00:00.000")],
      });
      const delivered = await refreshed(db, store);
      expect([
        counts(upgraded),
        upgraded.reason === null,
        counts(delivered),
        numbers(delivered),
      ]).toEqual([unknownCounts, false, { merges: 1, proofs: 1, unknown: 0 }, [7]]);
    }
  );

  test("an upgrade from the tables a model built before experiment.005 keeps each of their indexes", () => {
    const db = withBefore005();
    const before = indexes(db);
    migrate(db, migrations);
    expect([before.length, indexes(db)]).toEqual([2, before]);
  });
});

describe("a read model at experiment.010", () => {
  const oldModel = () => {
    const { db } = openModel(
      ":memory:",
      migrations.filter(
        ({ id }) =>
          ![
            "experiment.008",
            "experiment.011",
            "experiment.015",
            "experiment.016",
            "experiment.017",
            "experiment.018",
          ].includes(id)
      )
    );
    model([experiment], db);
    db.run("INSERT INTO surface_preparations VALUES (?, 'g0', ?, NULL, NULL, NULL)", [
      "experiment-merges",
      cut.from,
    ]);
    // This saved owner has no project, so reads are unknown until a refresh binds one.
    db.run(
      `INSERT INTO experiment_merge_reads
         (experiment_id, requested_since, requested_until, consistent, run_key, version, run_at)
       VALUES (?, ?, ?, 1, ?, 'v0', ?)`,
      [experiment, from, to, runKey, from]
    );
    return db;
  };

  test("a saved read before experiment.011 is unknown until a refresh binds its project", async () => {
    using db = oldModel();
    using empty = model();
    const neverRead = readMerges(empty, [experiment], from, to, "g0", project);
    migrate(db, migrations);
    const legacy = readMerges(db, [experiment], from, to, "g0", project);
    expect(counts(legacy.delivered)).toEqual(unknownCounts);
    expect(legacy.delivered.reason).toEqual(expect.any(String));
    expect(legacy.delivered.reason).not.toBe(neverRead.delivered.reason);
    expect(legacy.source).toMatchObject({
      observedAt: null,
      version: null,
      publishedAt: null,
      reason: legacy.delivered.reason,
    });
    const outside = readMerges(db, [experiment], to, cut.to, "g0", project);
    expect(outside.source.reason).toBe(neverRead.source.reason);
    expect(counts(outside.delivered)).toEqual(unknownCounts);
    const { store } = answering({
      [experiment]: [coverage(), mergeRow("fresh", 7, "2026-12-25 10:00:00.000")],
    });
    expect(counts(await refreshed(db, store))).toEqual({ merges: 1, proofs: 1, unknown: 0 });
    expect(readMerges(db, [experiment], from, to, "g1", project).source.version).toBe("v1");
  });

  test("an older populated model withholds filename-only paths", () => {
    using db = oldModel();
    const segment = JSON.stringify([4001, repo, "1"]);
    db.run(
      `INSERT INTO experiment_merge_coverage
         (experiment_id, requested_since, segment, repository_id, repo, registration_version,
          covered_from, covered_until, state)
       VALUES (?, ?, ?, 4001, ?, '1', ?, ?, 'complete')`,
      [experiment, from, segment, repo, from, to]
    );
    db.run(
      `INSERT INTO experiment_merge_facts
         (experiment_id, requested_since, segment, sha, kind, repository_id, repo, number,
          merged_at, attribution, evidence)
       VALUES (?, ?, ?, 'old-file', 'merge', 4001, ?, 7, ?, 'matched', 'incomplete')`,
      [experiment, from, segment, repo, from + 1]
    );
    const insertFile = db.query(
      `INSERT INTO experiment_merge_files
         (experiment_id, requested_since, segment, sha, kind, old_path, new_path, status,
          sorry_before, sorry_after, complete)
       VALUES (?, ?, ?, 'old-file', 'merge', ?, ?, 'modified', 1, ?, ?)`
    );
    insertFile.run(experiment, from, segment, "old/Proof.lean", "old/Proof.lean", null, 0);
    insertFile.run(experiment, from, segment, "old/Kept/Proof.lean", "old/Kept/Proof.lean", 0, 1);
    migrate(db, migrations);
    expect(db.query("SELECT reason FROM experiment_merge_files").get()).toEqual({ reason: null });
    expect(readMerges(db, [experiment], from, to, "g0", project).delivered.merges).toBeNull();
    db.run("UPDATE experiment_merge_reads SET project = ? WHERE experiment_id = ?", [
      project,
      experiment,
    ]);
    const { delivered } = readMerges(db, [experiment], from, to, "g0", project);
    expect(counts(delivered)).toEqual({ merges: 1, proofs: null, unknown: 1 });
    expect(delivered.pulls).toMatchObject([
      { sha: "old-file", kind: "unknown", changedPaths: null },
    ]);
    expect(delivered.reason?.trim()).toBeTruthy();
  });
});
