import assert from "node:assert/strict";
import { selectionFrom } from "../shared/contract";
import { type Timeline, workTimeClassification } from "../shared/timeline";
import { activityAddress } from "../web/src/address";
import { timelineFirstRead } from "../web/src/surfaces/timeline/first-read";
import { intervalMs, issueCount, sessionCount } from "./fixture";
import type { Fixture } from "./support";

export const largeQuery = "project=PERF&hours=168";
export const missingQuery = "root=DEMO-999999&hours=24";
const hosts = ["fixture-east", "fixture-west"];
const hour = 3_600_000;

/** The Timeline API address for a fixture selection. */
export function timelineRead(query: string | URLSearchParams): string {
  const selection = selectionFrom(new URLSearchParams(query));
  return activityAddress(timelineFirstRead.read(selection));
}

/** Every issue of the fixture's large project, by the fixture's rule (perf/fixture.ts). */
export const fixtureIssues = Array.from({ length: issueCount }, (_, n) => ({
  key: `PERF-${1000 + n}`,
  // Session n belongs to issue n % issueCount; session 0 also belongs to the second issue.
  sessions:
    Math.floor(sessionCount / issueCount) +
    (n < sessionCount % issueCount ? 1 : 0) +
    (n === 1 ? 1 : 0),
}));

function work(sessions: number) {
  return {
    timeByState: { model: sessions * intervalMs },
    timeByPart: {
      work: sessions * intervalMs,
      waiting: 0,
      stalled: 0,
      interrupted: 0,
      outsideClassifier: 0,
      residualGap: 0,
      unknown: 0,
    },
  };
}

// A rolling window ends at the generation's cut, so the fixture fixes both bounds.
function verifyReceipt(data: Timeline, fixture: Fixture, hours: number, scopeHosts: string[]) {
  const { receipt, bucketMs, density } = data;
  const to = new Date(fixture.to).toISOString();
  assert.equal(receipt.generation, fixture.generation);
  assert.equal(receipt.publishedAt, fixture.publishedAt);
  assert.equal(receipt.refreshError, null, "The writer recorded a refresh failure");
  assert.deepEqual(receipt.window, {
    from: new Date(fixture.to - hours * hour).toISOString(),
    to,
  });
  const span = hours * hour;
  assert.ok(
    span > (density.length - 1) * bucketMs && span <= density.length * bucketMs,
    "The bucket grid must span the reported window"
  );
  assert.deepEqual(
    receipt.coverage.find(({ source }) => source === "read model"),
    { source: "read model", host: null, through: to, state: "complete", detail: null },
    "The window must not be clipped to the read model"
  );
  const hostRows = receipt.coverage
    .filter(({ host }) => host !== null)
    .map(({ source, host, through, state, classifierVersions }) => ({
      source,
      host,
      through,
      state,
      classifierVersions,
    }));
  // Coverage names only the hosts whose sessions are in scope.
  assert.deepEqual(
    hostRows,
    ["intervals", "transcripts"].flatMap((source) =>
      scopeHosts.map((host) => ({
        source,
        host,
        through: to,
        state: "complete",
        classifierVersions:
          source === "intervals" ? [workTimeClassification.classifierVersion] : undefined,
      }))
    )
  );
}

export function verifyLarge(data: Timeline, fixture: Fixture) {
  verifyReceipt(data, fixture, 168, hosts);
  assert.deepEqual(data.receipt.scope, { kind: "project", project: "PERF" });
  assert.equal(data.receipt.label, "PERF");
  assert.deepEqual(data.totals, {
    issues: issueCount,
    sessions: sessionCount,
    ...work(sessionCount),
    partialWorkSessions: 0,
    activityThrough: new Date(fixture.to).toISOString(),
  });
  assert.equal(data.bucketMs, hour);
  // Session n is active in hour n % 168 of the window.
  assert.deepEqual(
    data.density,
    Array.from(
      { length: 168 },
      (_, h) => Math.floor(sessionCount / 168) + (h < sessionCount % 168 ? 1 : 0)
    )
  );
  // Issues come by active effort, then by key. Each session holds one second of model work: the
  // second issue holds one session more than its neighbours (session 0 also belongs to it), and
  // the first page's other issues hold the same number each, so they follow by key.
  const firstPage = fixtureIssues
    .toSorted((a, b) => b.sessions - a.sessions || a.key.localeCompare(b.key))
    .slice(0, 50);
  assert.ok(
    new Set(firstPage.map(({ sessions }) => sessions)).size < firstPage.length,
    "The fixture's sizes must give the first page issues of equal effort, so it tests their order"
  );
  assert.deepEqual(
    data.issues.rows.map(({ key }) => key),
    firstPage.map(({ key }) => key)
  );
  for (const { key, sessions } of fixtureIssues.slice(0, 2)) {
    const row = data.issues.rows.find((issue) => issue.key === key);
    assert.ok(row, `${key} is not on the first page`);
    assert.deepEqual(
      { sessions: row.sessions, timeByState: row.timeByState, timeByPart: row.timeByPart },
      { sessions, ...work(sessions) },
      key
    );
  }
  assert.ok(data.issues.next, `The ${issueCount} issues must not fit in one 50-issue page`);
}

export function verifyMissing(data: Timeline, fixture: Fixture) {
  verifyReceipt(data, fixture, 24, []);
  assert.deepEqual(data.receipt.scope, { kind: "roots", roots: ["DEMO-999999"] });
  assert.equal(data.receipt.label, "DEMO-999999");
  assert.deepEqual(data.totals, {
    issues: 0,
    sessions: 0,
    timeByState: null,
    timeByPart: null,
    partialWorkSessions: 0,
    activityThrough: new Date(fixture.to).toISOString(),
  });
  assert.ok(data.density.length > 0 && data.density.every((count) => count === 0));
  assert.deepEqual(data.issues, { rows: [], next: null });
}
