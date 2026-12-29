import { expect, test } from "bun:test";
import { openModel } from "../../model";
import { migrate } from "../../model/schema";
import { migrations } from "./index";
import {
  answering,
  at,
  counts,
  coverage,
  experiment,
  from,
  mergeRow,
  model,
  project,
  refreshed,
  repo,
  to,
  unknownCounts,
} from "./merge-facts.fixture";
import { readMerges } from "./merges";
import { covered, prepared } from "./merges.fixture";

const first = "2026-12-25 00:00:00.000";
const second = "2026-12-25 11:00:00.000";
const end = "2026-12-27 00:00:00.000";

async function publish(
  candidates: readonly (number | null)[],
  db = model(),
  { separateRepository = false, firstAt = first, secondAt = second } = {}
) {
  const other = separateRepository ? { repositoryId: 4002 } : {};
  const { store } = answering({
    [experiment]: [
      coverage(),
      ...(separateRepository ? [coverage(other)] : []),
      ...candidates.map((number) => mergeRow("m1", number, firstAt)),
      mergeRow("m2", 7, secondAt, other),
    ],
  });
  return refreshed(db, store);
}

for (const candidates of [
  [7, 8],
  [8, 7],
  [8, 7, 9],
  [7, null],
] as const) {
  test(`pull request 7 has two revisions in one segment with ${JSON.stringify(candidates)} on one revision`, async () => {
    const delivered = await publish(candidates);
    expect(counts(delivered)).toEqual(unknownCounts);
    expect([delivered.days, delivered.pulls]).toEqual([[], []]);
    expect(delivered.reason).toContain(`${repo}#7`);
  });
}

test("disjoint candidates keep two merges and leave the ambiguous pull number unknown", async () => {
  const delivered = await publish([8, 9]);
  expect(counts(delivered)).toEqual({ merges: 2, proofs: null, unknown: 1 });
  expect(delivered.pulls.map(({ sha, number, kind }) => [sha, number, kind])).toEqual([
    ["m1", null, "unknown"],
    ["m2", 7, "proof"],
  ]);
});

test("two unambiguous pull requests in one segment are two delivered proofs", async () => {
  expect(counts(await publish([8]))).toEqual({ merges: 2, proofs: 2, unknown: 0 });
});

test("the same pull number in two repositories is independent even when the names match", async () => {
  const delivered = await publish([7, 8], undefined, { separateRepository: true });
  expect(counts(delivered)).toEqual({ merges: 2, proofs: null, unknown: 1 });
  expect(delivered.pulls.map(({ repositoryId, number }) => [repositoryId, number])).toEqual([
    [4001, null],
    [4002, 7],
  ]);
});

test("two revisions at the exclusive end do not make the window's merge count unknown", async () => {
  const outside = await publish([7, 8], undefined, { firstAt: end, secondAt: end });
  expect(counts(outside)).toEqual({ merges: 0, proofs: 0, unknown: 0 });
  const crossing = await publish([7, 8], undefined, { secondAt: end });
  expect(counts(crossing)).toEqual(unknownCounts);
});

function previousModel(firstNumber: number | null, secondRepositoryId = 4001) {
  const { db } = openModel(
    ":memory:",
    migrations.filter(({ id }) => id !== "experiment.010")
  );
  model([experiment], db);
  const since = from - 3_600_000;
  covered(db, { experiment, since });
  if (secondRepositoryId !== 4001)
    covered(db, { experiment, since, repositoryId: secondRepositoryId });
  db.run(
    `UPDATE experiment_merge_coverage SET segment = json_remove(segment, '$[3]')
     WHERE experiment_id = ? AND requested_since = ?`,
    [experiment, since]
  );
  prepared(db, "g0", to);
  const insert = db.query(
    `INSERT INTO experiment_merge_facts
       (experiment_id, requested_since, segment, sha, kind, repository_id, repo, number,
        merged_at, attribution, evidence)
     VALUES (?, ?, ?, ?, 'merge', ?, ?, ?, ?, ?, 'no_proof_path')`
  );
  insert.run(
    experiment,
    since,
    JSON.stringify([4001, repo, "1"]),
    "m1",
    4001,
    repo,
    firstNumber,
    from,
    firstNumber === null ? "unattributed" : "matched"
  );
  insert.run(
    experiment,
    since,
    JSON.stringify([secondRepositoryId, repo, "1"]),
    "m2",
    secondRepositoryId,
    repo,
    7,
    at("2026-12-25T11:00:00Z"),
    "matched"
  );
  migrate(db, migrations);
  return db;
}

test("an older model with two unambiguous rows keeps its merge count and publication", () => {
  const db = previousModel(8);
  const { delivered, source } = readMerges(db, [experiment], from, to, "g0", project);
  expect(counts(delivered)).toEqual({ merges: 2, proofs: null, unknown: 2 });
  expect(delivered.pulls.map(({ changedPaths }) => changedPaths)).toEqual([null, null]);
  expect(delivered.reason?.trim()).toBeTruthy();
  expect(delivered.pulls.map(({ number }) => number)).toEqual([8, 7]);
  expect([source.version, source.publishedAt]).toEqual(["v1", "2026-12-27T00:00:00.000Z"]);
});

test("a saved ambiguous revision cannot certify a count until a refresh supplies its candidates", async () => {
  const db = previousModel(null);
  const { delivered, source } = readMerges(db, [experiment], from, to, "g0", project);
  expect(counts(delivered)).toEqual(unknownCounts);
  expect(delivered.reason).toContain(repo);
  expect([source.version, source.publishedAt]).toEqual(["v1", "2026-12-27T00:00:00.000Z"]);
  expect(counts(await publish([8, 9], db))).toEqual({ merges: 2, proofs: null, unknown: 1 });
});

test("a saved ambiguous revision cannot affect a pull request of a different repository", () => {
  const db = previousModel(null, 4002);
  const { delivered } = readMerges(db, [experiment], from, to, "g0", project);
  expect(counts(delivered)).toEqual({ merges: 2, proofs: null, unknown: 2 });
  expect(delivered.pulls.map(({ repositoryId, number }) => [repositoryId, number])).toEqual([
    [4001, null],
    [4002, 7],
  ]);
});
