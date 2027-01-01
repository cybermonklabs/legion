import { afterAll, expect, test } from "bun:test";
import { queries } from "./queries";
import {
  fixtureQuery,
  verifyChangeSelection,
  verifyCutGuard,
  verifyIssueChanges,
  verifyNamedMembers,
  verifyRecoveryResets,
  verifyRevisionChanges,
  verifySessionMetadataAtCut,
  verifyVisibleProjects,
} from "./sql-controls";
import {
  type Recording,
  replaySql,
  type SqlReplay,
  type SqlWorkload,
  type SqlWorkloadStep,
  sqlCut,
  sqlWorkload,
  sqlWorkloadSteps,
} from "./sql-workload";

const recordingsFile = new URL("./testdata/recorded-sql.json", import.meta.url);

async function recordings(): Promise<Recording[]> {
  const file = Bun.file(recordingsFile);
  expect(await file.exists(), "the real ClickHouse fixture run must be recorded").toBe(true);
  return file.json();
}

// The workload's steps and the controls share one replay, so the last row can check that together
// they use every recording. A step row runs its own step after any earlier step that no row has
// run yet, so each row also passes or fails alone.
let replay: Promise<SqlReplay> | undefined;
const sharedReplay = () => {
  replay ??= recordings().then((rows) => replaySql(rows));
  return replay;
};

let workload: SqlWorkload | undefined;
const reached: SqlWorkloadStep[] = [];
let ended = false;
let failure: unknown;
let queue: Promise<unknown> = Promise.resolve();

function through(step: SqlWorkloadStep | "end") {
  const run = queue.then(async () => {
    while (step === "end" ? !ended : !reached.includes(step)) {
      if (failure !== undefined)
        throw new Error(`An earlier workload step failed, so the ${step} step did not run`, {
          cause: failure,
        });
      workload ??= sqlWorkload((await sharedReplay()).read);
      try {
        const next = await workload.next();
        if (next.done) ended = true;
        else reached.push(next.value);
        if (ended && step !== "end") throw new Error(`The workload ended before its ${step} step`);
      } catch (error) {
        failure = error;
        throw error;
      }
    }
  });
  queue = run.catch(() => undefined);
  return run;
}

afterAll(async () => {
  await queue;
  await workload?.[Symbol.asyncDispose]();
});

const controlRuns = new Map<(read: SqlReplay["read"]) => Promise<void>, Promise<void>>();
async function control(verify: (read: SqlReplay["read"]) => Promise<void>) {
  const { read } = await sharedReplay();
  const run = controlRuns.get(verify) ?? verify(read);
  controlRuns.set(verify, run);
  await run;
}

test("the revision read certifies work only after its native commit, and a retained proof only after its invalidation", () =>
  through("revision-cuts"));

test("a refresh without legacy trial settings publishes only the modern experiment members", () =>
  through("modern-only"));

test("a legacy trial's Timeline is empty and says legacy trials are not configured when the service has no legacy trial settings", () =>
  through("disabled-legacy"));

test("a refresh with legacy trial settings publishes legacy and late members, applies a committed replacement only after its load, and publishes no hostless claim", () =>
  through("configured"));

test("an issue's Timeline, summary and role sessions count the sessions observed at the cut, and a role outside the selected issue answers 404", () =>
  through("issue-pages"));

test("recovery in a new model gives old work its time and coverage, and counts each session that only its transcript span puts in the window", () =>
  through("recovered-work"));

test("an issue transcript's markers and entries page through in order, one entry at a time", () =>
  through("issue-transcript"));

test("a transcript that the cut cannot show refuses the read, and a wrong host reads no entries", () =>
  through("unavailable-transcripts"));

test("an experiment's Timeline, summary, roles, sessions and transcripts hold only its members, for modern and legacy trials", () =>
  through("experiment-pages"));

test("a transcript outside the selected corpus, experiment or issue answers 404 without a store read", () =>
  through("out-of-scope"));

test("issue, project and all-work scopes count their sessions, rank only valid issue keys and report rejected links, and an unknown root reads nothing", () =>
  through("scope-summaries"));

test("the membership read drops hostless claims, reads no other issue, and takes a stale link only by a transcript loaded before the observation", () =>
  through("memberships"));

test("the change, marker, stage and revision reads name exactly the sessions and rows of the cut", () =>
  through("changes"));

test("the coverage read reports host inputs only, and the receipt adds the session waiting for the classifier", () =>
  through("coverage"));

test("a refresh after the classifier's native commit gives the session its time by state and part", () =>
  through("after-commit"));

test("the recoverable-work reads give each reset session its newest revision, span and coverage", () =>
  control(verifyRecoveryResets));

test("the issue read after a refresh takes only the events that refresh did not read", () =>
  control(verifyIssueChanges));

test("the visibility read names each kept project by its kept issue and leaves out projects the store hid", () =>
  control(verifyVisibleProjects));

test("the session-change read names every session a store write since the last refresh can have moved, and none for old history", () =>
  control(verifyChangeSelection));

test("the classifier change read names each session a store write may have moved since the kept answers, and answers null when it cannot bound them", () =>
  control(verifyRevisionChanges));

test("a membership read of named sessions answers what a read of every link answers for them", () =>
  control(verifyNamedMembers));

test("committed link metadata and the skills readers' session labels replay at the cut, with their refusals", () =>
  control(verifySessionMetadataAtCut));

test("the cut guard refuses a read with an unloaded member host or a session changed after the cut, and no other", () =>
  control(verifyCutGuard));

test("replays exact ClickHouse responses without widening issue or experiment scopes: the workload and its controls use every recording", async () => {
  await through("end");
  expect(reached).toEqual([...sqlWorkloadSteps]);
  for (const verify of [
    verifyRecoveryResets,
    verifyIssueChanges,
    verifyVisibleProjects,
    verifyChangeSelection,
    verifyRevisionChanges,
    verifyNamedMembers,
    verifySessionMetadataAtCut,
    verifyCutGuard,
  ])
    await control(verify);
  (await sharedReplay()).assertUsed();
});

test("refuses an unrecorded SQL text or parameter value", async () => {
  const replay = replaySql(await recordings());
  const params = Object.entries({
    to: String(sqlCut.to),
    observedAt: String(sqlCut.observedAt),
    issueKeys: "[]",
    from: String(sqlCut.from),
  });
  expect(() => replay.read(`${queries.members} `, params)).toThrow("Unrecorded SQL request");
  expect(() => replay.read(queries.members, [...params, ["extra", "1"]])).toThrow(
    "Unrecorded SQL request"
  );
  expect(() =>
    replay.read(
      queries.members,
      params.map(([key, value]) => [key, key === "issueKeys" ? "['UNRECORDED-1']" : value])
    )
  ).toThrow("Unrecorded SQL request");
  expect(replay.read(queries.members, params)).toContain('"sessionId":"same-id"');
});

test("the recorder's adapter refuses reads outside the inline synthetic relations", () => {
  expect(() => fixtureQuery("SELECT * FROM events.unknown_table", [])).toThrow("fixture");
  expect(() => fixtureQuery("SELECT * FROM private_sessions", [])).toThrow("fixture");
  expect(() => fixtureQuery("SELECT * FROM numbers(5)", [])).toThrow("fixture");
  expect(() => fixtureQuery("SELECT * FROM (SELECT * FROM `system`.`query_log`)", [])).toThrow(
    "fixture"
  );
  expect(() => fixtureQuery("SELECT * FROM events.issue_sessions, private_sessions", [])).toThrow(
    "fixture"
  );
  expect(() => fixtureQuery("SELECT 1 IN private_sessions", [])).toThrow("fixture");
});

test("the recorder binds only the fixed legacy host and root", () => {
  const sql = "SELECT {legacyHost:String}, {legacyRoot:String}";
  expect(
    fixtureQuery(sql, [
      ["legacyHost", "fixture-legacy"],
      ["legacyRoot", "/fixture/legacy-trials"],
    ])
  ).toBe("SELECT CAST('fixture-legacy', 'String'), CAST('/fixture/legacy-trials', 'String')");
  expect(() =>
    fixtureQuery(sql, [
      ["legacyHost", "other-host"],
      ["legacyRoot", "/fixture/legacy-trials"],
    ])
  ).toThrow("fixture");
  expect(() =>
    fixtureQuery(sql, [
      ["legacyHost", "fixture-legacy"],
      ["legacyRoot", "/fixture/other-root"],
    ])
  ).toThrow("fixture");
  expect(() =>
    fixtureQuery("SELECT {other:String}", [["other", "/fixture/legacy-trials"]])
  ).toThrow("fixture");
});
