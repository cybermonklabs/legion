import { expect, test } from "bun:test";
import { openModel } from "../../model";
import { migrate } from "../../model/schema";
import { migrations } from "./index";
import {
  answering,
  at,
  coverage,
  experiment,
  from,
  mergeRow,
  model,
  project,
  refreshed,
  repo,
  to,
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
    const merged = await publish(candidates);
    expect(merged.merges).toBeNull();
    expect([merged.days, merged.pulls]).toEqual([[], []]);
    expect(merged.reason).toContain(`${repo}#7`);
  });
}

test("disjoint candidates keep two merges and leave the ambiguous pull number unknown", async () => {
  const merged = await publish([8, 9]);
  expect(merged.merges).toBe(2);
  expect(merged.pulls.map(({ sha, number }) => [sha, number])).toEqual([
    ["m1", null],
    ["m2", 7],
  ]);
  expect(merged.reason).toBe("the facts do not settle the pull request of 1 merge");
});

test("two unambiguous pull requests in one segment are two merges", async () => {
  expect((await publish([8])).merges).toBe(2);
});

test("the same pull number in two repositories is independent even when the names match", async () => {
  const merged = await publish([7, 8], undefined, { separateRepository: true });
  expect(merged.merges).toBe(2);
  expect(merged.pulls.map(({ repositoryId, number }) => [repositoryId, number])).toEqual([
    [4001, null],
    [4002, 7],
  ]);
});

test("two revisions at the exclusive end do not make the window's merge count unknown", async () => {
  const outside = await publish([7, 8], undefined, { firstAt: end, secondAt: end });
  expect(outside.merges).toBe(0);
  const crossing = await publish([7, 8], undefined, { secondAt: end });
  expect(crossing.merges).toBeNull();
});

// A model saved before experiment.010, migrated up to experiment.025: experiment.025 empties the
// merge reads, so a model that has it reads unknown until its next refresh.
const before025 = migrations.filter(({ id }) => id < "experiment.025");

function previousModel(firstNumber: number | null, secondRepositoryId = 4001) {
  const { db } = openModel(
    ":memory:",
    before025.filter(({ id }) => id !== "experiment.010")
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
  migrate(db, before025);
  return db;
}

test("an older model with two unambiguous rows keeps its merge count and publication", () => {
  const db = previousModel(8);
  const { mergedPulls: merged, source } = readMerges(db, [experiment], from, to, "g0", project);
  expect(merged.merges).toBe(2);
  expect(merged.reason).toBeNull();
  expect(merged.pulls.map(({ number }) => number)).toEqual([8, 7]);
  expect([source.version, source.publishedAt]).toEqual(["v1", "2026-12-27T00:00:00.000Z"]);
});

test("a saved ambiguous revision cannot certify a count until a refresh supplies its candidates", async () => {
  const db = previousModel(null);
  const { mergedPulls: merged, source } = readMerges(db, [experiment], from, to, "g0", project);
  expect(merged.merges).toBeNull();
  expect(merged.reason).toContain(repo);
  expect([source.version, source.publishedAt]).toEqual(["v1", "2026-12-27T00:00:00.000Z"]);
  migrate(db, migrations);
  expect((await publish([8, 9], db)).merges).toBe(2);
});

test("a saved ambiguous revision cannot affect a pull request of a different repository", () => {
  const db = previousModel(null, 4002);
  const { mergedPulls: merged } = readMerges(db, [experiment], from, to, "g0", project);
  expect(merged.merges).toBe(2);
  expect(merged.pulls.map(({ repositoryId, number }) => [repositoryId, number])).toEqual([
    [4001, null],
    [4002, 7],
  ]);
});
