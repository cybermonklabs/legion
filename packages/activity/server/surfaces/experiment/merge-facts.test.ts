import type { Database } from "bun:sqlite";
import { describe, expect, test } from "bun:test";
import { routeRunner } from "../../http";
import { migrate, openModel } from "../../model";
import type { Params, StoreReader } from "../../sources/store";
import type { SurfaceDependencies } from "../../surface-modules";
import type { Experiment } from "./contract";
import { readGraded } from "./graded";
import { migrations, routes } from "./index";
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
  proofFile,
  type Raw,
  refreshed,
  repo,
  runKey,
  to,
  unknownCounts,
} from "./merge-facts.fixture";
import { mergeFactsSurface, readMerges } from "./merges";
import { withSettings } from "./settings.fixture";

test("refresh distinguishes missing from empty declaration lists and replaces old declarations", async () => {
  const db = model();
  const without = { ...proofFile, old_path: "Kernel/Empty.lean", new_path: "Kernel/Empty.lean" };
  const empty = { ...without, declarations: [] };
  const withDeclarations = {
    ...proofFile,
    old_path: "Kernel/Facts.lean",
    new_path: "Kernel/Facts.lean",
    declarations: [
      { side: "before", kind: "example", name: null, count: 1 },
      { side: "after", kind: "theorem", name: "Kernel.sched", count: "0" },
    ],
  };
  const answer = (files: unknown[]) =>
    answering({
      [experiment]: [coverage(), mergeRow("m1", 7, "2026-12-25 10:00:00.000", { files })],
    }).store;
  const storedDeclarations = () =>
    db
      .query(`SELECT file_position, side, declaration_kind, name, count
              FROM experiment_merge_declarations ORDER BY file_position, declaration_position`)
      .all();

  const missing = await refreshed(db, answer([without]));
  const finished = await refreshed(db, answer([empty, withDeclarations]));
  expect(storedDeclarations()).toEqual([
    { file_position: 1, side: "before", declaration_kind: "example", name: null, count: 1 },
    {
      file_position: 1,
      side: "after",
      declaration_kind: "theorem",
      name: "Kernel.sched",
      count: 0,
    },
  ]);

  const explicitEmpty = await refreshed(db, answer([empty]));
  expect(
    [missing, finished, explicitEmpty].map((result) => result.pulls.map(({ kind }) => kind))
  ).toEqual([["unknown"], ["proof"], ["other"]]);
  expect(storedDeclarations()).toEqual([]);
});

test("refresh refuses a negative declaration count", async () => {
  const files = [
    {
      ...proofFile,
      declarations: [{ side: "after", kind: "theorem", name: "Kernel.sched", count: -1 }],
    },
  ];
  const { store } = answering({
    [experiment]: [coverage(), mergeRow("m1", 7, "2026-12-25 10:00:00.000", { files })],
  });
  const delivered = await refreshed(model(), store);
  expect(counts(delivered)).toEqual(unknownCounts);
});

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
      ["2026-12-26 06:00:00.000", "2026-12-27 06:00:00.000"],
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
    "an answer where %s does not agree: the merges are unknown, with the reason that the rows of one answer do not agree",
    async (_, rows) => {
      const delivered = await refreshed(model(), answering({ [experiment]: rows }).store);
      expect([counts(delivered), delivered.reason?.includes("do not agree")]).toEqual([
        unknownCounts,
        true,
      ]);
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
    expect([
      counts(delivered),
      delivered.reason?.includes("no coverage"),
      delivered.reason?.includes(helper.repo),
      delivered.reason?.includes("do not agree"),
      delivered.repositories.map((source) => source.repo),
    ]).toEqual([unknownCounts, true, true, false, [helper.repo, repo]]);
  });

  test("an answer of merge rows with no coverage row at all leaves the merges unknown, with a reason that no coverage was recorded for their source, which is listed", async () => {
    const { store } = answering({ [experiment]: [mergeRow("m1", 7, "2026-12-25 10:00:00.000")] });
    const delivered = await refreshed(model(), store);
    expect([
      counts(delivered),
      delivered.reason?.includes("no coverage"),
      delivered.reason?.includes("names no source"),
      delivered.repositories.map((source) => [source.repo, source.repositoryId]),
    ]).toEqual([unknownCounts, true, false, [[repo, 4001]]]);
  });

  test.each([
    ["another registration version", { registrationVersion: "2" }, "registration version 2"],
    ["an empty registration version", { registrationVersion: "" }, "an empty registration version"],
    ["no registration version", { registrationVersion: null }, "no registration version"],
    ["another repository ID", { repositoryId: 4009 }, "repository 4009"],
  ])(
    "a merge of the covered repository's name under %s, with no coverage row of its own, leaves the merges unknown, with a reason that names that segment",
    async (_, segment, named) => {
      const { store } = answering({
        [experiment]: [coverage(), mergeRow("m1", 7, "2026-12-25 10:00:00.000", segment)],
      });
      const delivered = await refreshed(model(), store);
      expect([
        counts(delivered),
        delivered.reason?.includes("no coverage"),
        delivered.reason?.includes(named),
        delivered.reason?.includes("version )"),
      ]).toEqual([unknownCounts, true, true, false]);
    }
  );

  test("a merge with no coverage row in its own experiment's answer stays unknown when another experiment's answer covers the same segment", async () => {
    const two = { experimentId: "exp-two", runKey: "two-launch-1" };
    const db = model([experiment, "exp-two"]);
    const { store } = answering({
      [experiment]: [mergeRow("m1", 7, "2026-12-25 10:00:00.000")],
      "exp-two": [coverage(two)],
    });
    await refreshed(db, store, { scope: [experiment] });
    const { delivered } = readMerges(db, [experiment], from, to, "g1", project);
    expect([counts(delivered), delivered.reason?.includes("no coverage")]).toEqual([
      unknownCounts,
      true,
    ]);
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
      both: [counts(both), both.reason?.includes("no coverage")],
    }).toEqual({
      second: [{ merges: 1, proofs: 1, unknown: 0 }, null],
      both: [unknownCounts, true],
    });
  });

  test("the reason each piece over the window gives names that piece's period, so the reasons of two pieces do not read as one", async () => {
    const split = "2026-12-26 06:00:00.000";
    const answer = (params: Params) =>
      params.since === split ? [] : [mergeRow("m1", 7, "2026-12-25 10:00:00.000")];
    const db = model();
    await refreshed(db, answering(answer).store, { over: longCut });
    const { reason } = readMerges(db, [experiment], from, to, "g1", project).delivered;
    const shown = (part: string | undefined) => ({
      experiment: part?.includes(experiment),
      first: part?.includes("19 Dec, 06:00 UTC to 26 Dec, 06:00 UTC"),
      second: part?.includes("26 Dec, 06:00 UTC to 27 Dec, 06:00 UTC"),
      uncovered: part?.includes("no coverage") && part.includes(repo) && part.includes("4001"),
      noSource: part?.includes("names no source"),
    });
    expect(reason?.split("; ").map(shown)).toEqual([
      { experiment: true, first: true, second: false, uncovered: true, noSource: false },
      { experiment: true, first: false, second: true, uncovered: false, noSource: true },
    ]);
  });

  test("an empty answer names no source for the experiment: the merges are unknown, never 0, and no source is disclosed", async () => {
    const delivered = await refreshed(model(), answering({}).store);
    expect([
      counts(delivered),
      delivered.reason?.includes("names no source"),
      delivered.repositories,
    ]).toEqual([unknownCounts, true, []]);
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
        grades: readGraded(db, [id], from, to, "acme").functionsAdded,
      });
      expect([alone("study-a"), alone("study-b")]).toEqual([
        { pulls: [1], grades: null },
        { pulls: [2], grades: null },
      ]);
    });
  });

  test("a missing grade reads unknown with a reason, never 0, whether or not the merges are known", async () => {
    const unread = model();
    await refreshed(unread, answering({}).store);
    const known = model();
    const merges = await refreshed(
      known,
      answering({
        [experiment]: [coverage(), mergeRow("m1", 1, "2026-12-25 10:00:00.000")],
      }).store
    );
    const grades = (db: Database) => {
      const graded = readGraded(db, [experiment], from, to, "acme");
      return {
        functions: graded.functionsAdded,
        points: graded.pointsAdded,
        reasoned: typeof graded.reason === "string" && graded.reason.length > 0,
      };
    };
    const unknownGrades = { functions: null, points: null, reasoned: true };
    expect([merges.merges, grades(unread), grades(known)]).toEqual([
      1,
      unknownGrades,
      unknownGrades,
    ]);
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
    "two merge commits for one pull request make both unknown, in %s; one commit each for two pull requests counts both",
    async (_, answers) => {
      const scope = Object.keys(answers(7));
      const read = async (second: number) =>
        counts(await refreshed(model(scope), answering(answers(second)).store, { scope }));
      expect({ one: await read(7), two: await read(8) }).toEqual({
        one: { merges: 2, proofs: null, unknown: 2 },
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

  test("two merge commits for one pull request in two pieces make the window's merge unknown, though only one is in the window; one commit each for two pull requests counts it", async () => {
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
      one: { merges: 1, proofs: null, unknown: 1 },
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
      files: [{ ...proofDrop[0], before_count: 2, after_count: 2 }],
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

  test("a direct push is listed beside the merges, also one with no commit time, and an unresolved commit touching a proof file leaves the proofs unknown", async () => {
    const direct = await refreshed(
      model(),
      answering({
        [experiment]: [
          coverage(),
          commitRow("d1", "direct", "2026-12-25 12:00:00.000"),
          commitRow("d2", "direct", null),
        ],
      }).store
    );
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
          ["d2", null, "proof"],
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
        : [
            coverage({ coveredUntil: split }),
            mergeRow("d1", null, null, {
              kind: "commit",
              prState: "direct",
              committedAt: null,
              ...helper,
            }),
          ];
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

  test("a commit with no time, in an answer outside the window whose rows name no positive repository ID, is not listed, and the route answers", async () => {
    const split = "2026-12-26 06:00:00.000";
    const answer = (repositoryId: number | null) => (params: Params) =>
      params.since === split
        ? [coverage({ coveredFrom: split })]
        : [
            coverage({ repositoryId, coveredUntil: split }),
            mergeRow("d1", null, null, {
              kind: "commit",
              prState: "direct",
              committedAt: null,
              repositoryId,
            }),
          ];
    const route = async (repositoryId: number | null) => {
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
        const result = await withSettings({ ACTIVITY_EXPERIMENT_PROJECT: project }, () => {
          const dependencies: Pick<SurfaceDependencies, "model"> = { model: opened };
          return routeRunner(routes(dependencies as SurfaceDependencies)).run(
            new Request(
              `http://activity/api/experiment?experiment=${experiment}&from=2026-12-26T12:00:00.000Z&to=2026-12-27T00:00:00.000Z`
            ),
            "test",
            new AbortController().signal
          );
        });
        const body = result.status === 200 ? (JSON.parse(String(result.body)) as Experiment) : null;
        return [
          result.status,
          body?.delivered.merges,
          body?.delivered.commits.map((change) => [change.sha, change.repositoryId]),
        ];
      } finally {
        opened.close();
      }
    };
    expect({ none: await route(null), zero: await route(0), named: await route(4001) }).toEqual({
      none: [200, 0, []],
      zero: [200, 0, []],
      named: [200, 0, [["d1", 4001]]],
    });
  });

  test("a row the step cannot read fails the step, and the section reads unknown with the time of the failure", async () => {
    const { store } = answering({ [experiment]: [coverage({ kind: "merge" })] });
    const delivered = await refreshed(model(), store);
    expect(counts(delivered)).toEqual(unknownCounts);
    expect(delivered.reason).toContain("27 Dec, 06:00 UTC");
  });
});

const migrationsBeforeDeclarations = migrations.filter(
  ({ id }) => id !== "experiment.007" && id !== "experiment.008"
);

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
  const withBefore005 = () =>
    openModel(
      ":memory:",
      migrationsBeforeDeclarations.flatMap((migration) =>
        migration.id === "experiment.005"
          ? []
          : migration.id === "experiment.003"
            ? [{ ...migration, sql: before005 }]
            : [migration]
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
        const { db } = openModel(
          ":memory:",
          migrationsBeforeDeclarations.filter(({ id }) => id !== "experiment.005")
        );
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
        mergeFactsSurface,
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
    migrate(db, migrationsBeforeDeclarations);
    expect([before.length, indexes(db)]).toEqual([2, before]);
    migrate(db, migrations);
    const after = indexes(db);
    expect(after).toEqual(expect.arrayContaining(before));
  });
});

test.each([
  ["a fresh model", []],
  ["a model with experiment.005 and experiment.006 applied", migrationsBeforeDeclarations],
])("refresh counts a declaration-based proof after migrating %s", async (_, previouslyApplied) => {
  const { db } = openModel(":memory:", previouslyApplied);
  migrate(db, migrations);
  const { store } = answering({
    [experiment]: [coverage(), mergeRow("m1", 7, "2026-12-25 10:00:00.000")],
  });
  const delivered = await refreshed(model([experiment], db), store);
  expect(counts(delivered)).toEqual({ merges: 1, proofs: 1, unknown: 0 });
  expect(numbers(delivered)).toEqual([7]);
});

test("cached merges without declarations stay unknown after migration and refresh", async () => {
  const { db } = openModel(":memory:", migrationsBeforeDeclarations);
  model([experiment], db);
  const segment = JSON.stringify([4001, repo, "1"]);
  db.run("INSERT INTO surface_preparations VALUES (?, 'g0', ?, NULL, NULL, NULL)", [
    mergeFactsSurface,
    cut.to,
  ]);
  db.run(
    `INSERT INTO experiment_merge_reads
       (experiment_id, requested_since, requested_until, consistent, run_key, version, run_at)
     VALUES (?, ?, ?, 1, ?, 'v1', ?)`,
    [experiment, from, to, runKey, cut.to]
  );
  db.run(
    `INSERT INTO experiment_merge_coverage
       (experiment_id, requested_since, segment, repository_id, repo, covered_from, covered_until, state)
     VALUES (?, ?, ?, 4001, ?, ?, ?, 'complete')`,
    [experiment, from, segment, repo, from, to]
  );
  const evidence = ["complete", "declarations_complete"];
  const mergedAt = "2026-12-25T10:00:00Z";
  for (const [index, label] of evidence.entries()) {
    db.run(
      `INSERT INTO experiment_merge_facts
         (experiment_id, requested_since, segment, sha, kind, repository_id, repo, number,
          merged_at, attribution, evidence)
       VALUES (?, ?, ?, ?, 'merge', 4001, ?, ?, ?, 'matched', ?)`,
      [experiment, from, segment, `m${index}`, repo, index + 1, at(mergedAt), label]
    );
    db.run(
      `INSERT INTO experiment_merge_files
         (experiment_id, requested_since, segment, sha, kind, old_path, new_path, status,
          sorry_before, sorry_after, complete)
       VALUES (?, ?, ?, ?, 'merge', ?, ?, 'modified', 1, 0, 1)`,
      [experiment, from, segment, `m${index}`, proofFile.old_path, proofFile.new_path]
    );
  }
  migrate(db, migrations);
  const cached = readMerges(db, [experiment], from, to, "g0", project).delivered;
  const { store } = answering({
    [experiment]: [
      coverage(),
      ...evidence.map((label, index) =>
        mergeRow(`m${index}`, index + 1, mergedAt, { evidence: label, files: [proofFile] })
      ),
    ],
  });
  const reloaded = await refreshed(db, store);
  for (const delivered of [cached, reloaded]) {
    expect(delivered.pulls.map(({ number, kind }) => [number, kind])).toEqual([
      [1, "unknown"],
      [2, "unknown"],
    ]);
    expect({ ...counts(delivered), proofChanges: delivered.proofChanges }).toEqual({
      merges: 2,
      proofs: null,
      proofChanges: null,
      unknown: 2,
    });
  }
});
