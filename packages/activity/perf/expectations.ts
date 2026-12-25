import assert from "node:assert/strict";
import type { Timeline } from "../shared/timeline";
import type { Fixture } from "./support";

export const largeQuery = "project=LINUX&hours=168";
export const missingQuery = "root=DEMO-999999&hours=24";

function verifyReceipt(data: Timeline, fixture: Fixture) {
  const { receipt, bucketMs, density } = data;
  assert.equal(receipt.generation, fixture.generation);
  assert.equal(receipt.publishedAt, fixture.publishedAt);
  assert.equal(Date.parse(receipt.window.to), fixture.to);
  const span = fixture.to - Date.parse(receipt.window.from);
  assert.ok(
    span > (density.length - 1) * bucketMs && span <= density.length * bucketMs,
    "The bucket grid must span the reported window"
  );
  for (const host of ["fixture-east", "fixture-west"]) {
    assert.ok(
      receipt.coverage.some(
        (row) =>
          row.source === "intervals" &&
          row.host === host &&
          row.state === "complete" &&
          row.through === receipt.window.to
      ),
      `Missing interval coverage for ${host}`
    );
  }
}

export function verifyLarge(data: Timeline, fixture: Fixture) {
  verifyReceipt(data, fixture);
  assert.deepEqual(data.receipt.scope, { kind: "project", project: "LINUX" });
  assert.equal(data.receipt.label, "LINUX");
  assert.deepEqual(data.totals, { issues: 169, sessions: 25_583, work: { working: 25_583_000 } });
  assert.equal(data.bucketMs, 3_600_000);
  assert.deepEqual(data.density, [...Array<number>(47).fill(153), ...Array<number>(121).fill(152)]);
  assert.deepEqual(
    data.issues.rows.map(({ key }) => key).sort(),
    Array.from({ length: 50 }, (_, n) => `LINUX-${1000 + n}`)
  );
  assert.equal(data.issues.rows.find(({ key }) => key === "LINUX-1000")?.sessions, 152);
  assert.equal(data.issues.rows.find(({ key }) => key === "LINUX-1001")?.sessions, 153);
  assert.ok(data.issues.next, "The 169 issues must not fit in one 50-issue page");
}

export function verifyMissing(data: Timeline, fixture: Fixture) {
  verifyReceipt(data, fixture);
  assert.deepEqual(data.receipt.scope, { kind: "roots", roots: ["DEMO-999999"] });
  assert.equal(data.receipt.label, "DEMO-999999");
  assert.deepEqual(data.totals, { issues: 0, sessions: 0, work: null });
  assert.ok(data.density.length > 0 && data.density.every((count) => count === 0));
  assert.deepEqual(data.issues, { rows: [], next: null });
}
