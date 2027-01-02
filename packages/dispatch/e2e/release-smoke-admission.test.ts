import { describe, expect, test } from "bun:test";
import { mkdtempSync, symlinkSync } from "node:fs";
import { dirname, join } from "node:path";
import {
  differing,
  earlierInstance,
  earlierRow,
  type FixtureFleet,
  image,
  manifest,
  psqlRows,
  releaseSmokeFixture,
  replacementInstance,
  socketAnnotation,
  sourceManifest,
  tag,
  tagDigest,
  tagInstance,
  tagWithoutManifest,
  verdict,
} from "./release-smoke.fixture";

describe.concurrent("release-smoke.sh", () => {
  const { earlier, earlierWithoutManifest, fixtures, readOnlyPair, release, smoke, writablePair } =
    releaseSmokeFixture();

  test("with --earlier, a passing row records Dispatch B's build and the writable schema pair", async () => {
    const held = await smoke([tag, earlierRow, "--earlier", earlier]);
    expect(verdict(held), held.stderr).toMatchObject({
      code: 0,
      digest_served: tagDigest,
      result: "PASS",
      rows: [`${earlierRow} PASS`],
    });
    expect(held.record?.rows[0]?.schema_pair).toEqual(writablePair());
    expect(held.record?.earlier_commit).toBe(release.earlierCommit);
    expect(held.record?.earlier_served).toMatchObject({
      exe_sha256: held.record?.earlier_files?.exe_sha256,
      healthz_commit: release.earlierCommit,
      entry_chunk: "/assets/index-earlier.js",
    });
    expect(differing(held.record?.earlier_served, held.record?.earlier_files)).toEqual({
      binary: false,
      commit: false,
      web: false,
    });
    expect(held.preconditions).toEqual([
      [
        join(earlier, "web"),
        earlier,
        release.tagCommit,
        tagInstance,
        earlierInstance,
        release.earlierManifestSha256,
      ].join("\t"),
    ]);
    expect(held.harness).toMatchObject({
      DISPATCH_E2E_BINARY_B: join(earlier, "envoy-dispatch"),
      DISPATCH_E2E_PROCESSES: "2",
      DISPATCH_E2E_WEB_DIST_B: join(earlier, "web"),
    });
    expect(held.fleetReads).toBe(1);
    expect(held.preconditionManifest?.text).toBe(release.tagManifest);
    expect(held.rowManifest).toEqual(held.preconditionManifest);
    expect(dirname(held.preconditionManifest?.path ?? "")).toBe(
      dirname(held.harness?.DISPATCH_E2E_RELEASE_LOG_DIR ?? "")
    );
  });

  test("a valid read-only pair runs the smoke row and preserves its reading", async () => {
    const pair = readOnlyPair();
    const result = await smoke([tag, earlierRow, "--earlier", earlier], {
      schemaPairs: [JSON.stringify(pair)],
      freshLive: psqlRows(pair.live),
    });
    expect(verdict(result), result.stderr).toMatchObject({
      code: 0,
      result: "PASS",
      rows: [`${earlierRow} PASS`],
    });
    expect(result.record?.rows[0]?.schema_pair).toEqual(pair);
    expect(result.rowsRun).toHaveLength(1);
    expect(result.rowsRun[0]).toContain(earlierRow.split(":")[0] ?? "");
  });

  test("safe-delete smoke requires a valid socket receipt in each required phase", async () => {
    const rowTitle = "safe delete: release smoke: page delete and restore";
    const scopeRow = `e2e/cross-build-safe-delete.multiprocess.e2e.ts:${rowTitle}`;
    const pair = readOnlyPair();
    const reading = (phase: string) => ({
      phase,
      document: "00000000-0000-4000-8000-000000000019",
      pageBuild: "a",
      server: "a",
      servingCommit: release.tagCommit,
      servingInstance: tagInstance,
      page: { version: 25, creatable: 25 },
      live: pair.live,
      expected: "readonly",
      observed: { kind: "authenticated", scope: "readonly" },
    });
    const before = reading("before delete");
    const after = reading("after restore");
    const annotation = socketAnnotation;
    const missed = await smoke([tag, scopeRow], {
      rowTitle,
      rowAnnotations: [annotation(before)],
    });
    expect(missed.code).toBe(2);
    expect(missed.record?.rows[0]?.detail).toContain("missing socket readings for after restore");

    const invalid = await smoke([tag, scopeRow], {
      rowTitle,
      rowAnnotations: [annotation(before), annotation({ ...after, page: {}, live: [null] })],
    });
    expect(invalid.code).toBe(2);
    expect(invalid.record?.rows[0]?.detail).toContain("invalid socket reading");

    const mixed = await smoke([tag, scopeRow], {
      rowTitle,
      rowAnnotations: [
        annotation(before),
        annotation({ ...after, document: "00000000-0000-4000-8000-000000000020" }),
      ],
    });
    expect(mixed.code).toBe(2);
    expect(mixed.record?.rows[0]?.detail).toContain("invalid socket reading");

    const passed = await smoke([tag, scopeRow], {
      rowTitle,
      rowAnnotations: [annotation(before), annotation(after)],
    });
    expect(passed.code, passed.stderr).toBe(0);
    expect(passed.rowManifest?.text).toBe(release.tagManifest);
    expect(passed.record?.rows[0]?.socket_schema).toEqual([before, after]);
  });

  test("a row whose socket readings do not decide its writable phase is UNKNOWN", async () => {
    const rowTitle = "safe delete: earlier page keeps its rows: a page of the earlier build";
    const scopeRow = `e2e/cross-build-safe-delete.multiprocess.e2e.ts:${rowTitle}`;
    const reading = (phase: string, pageBuild: string, expected: string) =>
      socketAnnotation({
        phase,
        document: "00000000-0000-4000-8000-000000000019",
        pageBuild,
        server: "a",
        servingCommit: release.tagCommit,
        servingInstance: tagInstance,
        page: { version: 23, creatable: 18 },
        live: [writablePair().live[0]],
        expected,
        observed: { kind: "authenticated", scope: expected },
      });
    const reload = reading("earlier input current reload", "a", "read-write");
    const undecided = await smoke([tag, scopeRow], {
      rowTitle,
      rowAnnotations: [
        reading("earlier input initial", "b", "read-write"),
        reading("earlier input initial", "b", "readonly"),
        reload,
      ],
    });
    expect(undecided.code, undecided.stderr).toBe(2);
    expect(undecided.record?.rows[0]?.detail).toContain(
      'give the scopes ["read-write","readonly"], not one read-write or readonly scope'
    );
    const decided = await smoke([tag, scopeRow], {
      rowTitle,
      rowAnnotations: [reading("earlier input initial", "b", "read-write"), reload],
    });
    expect(decided.code, decided.stderr).toBe(0);
  });

  test("a failed precondition with an unreadable schema annotation still writes the row", async () => {
    const refused = await smoke([tag, earlierRow, "--earlier", earlier], {
      precondition: "unexpected",
      schemaPairs: ["{"],
    });
    expect(verdict(refused), refused.stderr).toMatchObject({
      code: 2,
      result: "UNKNOWN",
      rows: [`${earlierRow} UNKNOWN`],
    });
    expect(refused.record?.rows[0]?.schema_pair).toBe("UNKNOWN");
    expect(refused.rowsRun).toEqual([]);
  });

  const incompletePair = JSON.stringify({ verdict: "writable", reason: "no readings supplied" });

  for (const { name, annotations, reason } of [
    {
      name: "no schema annotation",
      annotations: () => [],
      reason: "holds 0 schema-pair annotations",
    },
    {
      name: "a writable annotation without live and page readings",
      annotations: () => [incompletePair],
      reason: "does not hold two valid live readings and a valid page",
    },
    {
      name: "conflicting schema annotations",
      annotations: () => [JSON.stringify(writablePair()), JSON.stringify(readOnlyPair())],
      reason: "holds 2 schema-pair annotations",
    },
    {
      name: "a complete annotation alongside an incomplete annotation",
      annotations: () => [JSON.stringify(writablePair()), incompletePair],
      reason: "holds 2 schema-pair annotations",
    },
    { name: "an unreadable schema annotation", annotations: () => ["{"], reason: "is no JSON" },
  ]) {
    test(`passing precondition tests with ${name} leave the row unrun and UNKNOWN`, async () => {
      const missing = await smoke([tag, earlierRow, "--earlier", earlier], {
        precondition: "expected",
        schemaPairs: annotations(),
      });
      expect(verdict(missing), missing.stderr).toMatchObject({
        code: 2,
        result: "UNKNOWN",
        rows: [`${earlierRow} UNKNOWN`],
      });
      expect(missing.record?.rows[0]?.schema_pair).toBe("UNKNOWN");
      expect(missing.record?.rows[0]?.detail).toContain("usable schema-pair annotation");
      expect(missing.record?.rows[0]?.detail).toContain(reason);
      expect(missing.rowsRun).toEqual([]);
    });
  }

  test("a valid schema row with another Dispatch A instance cannot start the row", async () => {
    const pair = writablePair();
    const refused = await smoke([tag, earlierRow, "--earlier", earlier], {
      schemaPairs: [
        JSON.stringify({
          ...pair,
          live: [{ ...pair.live[0], instance: replacementInstance }, pair.live[1]],
        }),
      ],
    });
    expect(verdict(refused), refused.stderr).toMatchObject({
      code: 2,
      result: "UNKNOWN",
      rows: [`${earlierRow} UNKNOWN`],
    });
    expect(refused.record?.rows[0]?.schema_pair).toBe("UNKNOWN");
    expect(refused.rowsRun).toEqual([]);
  });

  test("a passing writable report missing the named page precondition cannot start the row", async () => {
    const refused = await smoke([tag, earlierRow, "--earlier", earlier], {
      omitPagePrecondition: true,
    });
    expect(verdict(refused), refused.stderr).toMatchObject({
      code: 2,
      result: "UNKNOWN",
      rows: [`${earlierRow} UNKNOWN`],
    });
    expect(refused.record?.rows[0]?.schema_pair).toBe("UNKNOWN");
    expect(refused.record?.rows[0]?.detail).toContain("the page of Dispatch B");
    expect(refused.rowsRun).toEqual([]);
  });

  test("a writable report is rejected when its matching live numbers cannot admit the page", async () => {
    const pair = writablePair();
    pair.live[0] = { ...pair.live[0], schema_version: 17, schema_creatable: 17 };
    const refused = await smoke([tag, earlierRow, "--earlier", earlier], {
      freshLive: psqlRows(pair.live),
      schemaPairs: [JSON.stringify(pair)],
    });
    expect(verdict(refused), refused.stderr).toMatchObject({
      code: 2,
      result: "UNKNOWN",
      rows: [`${earlierRow} UNKNOWN`],
    });
    expect(refused.record?.rows[0]?.schema_pair).toBe("UNKNOWN");
    expect(refused.record?.rows[0]?.detail).toMatch(/writable.*read-only|does not admit/);
    expect(refused.rowsRun).toEqual([]);
  });

  for (const { name, change } of [
    { name: "a live row disappears", change: ([, b]: FixtureFleet) => [b] },
    {
      name: "Dispatch A has a new instance",
      change: ([a, b]: FixtureFleet) => [{ ...a, instance: replacementInstance }, b],
    },
    {
      name: "Dispatch A's schema numbers change without making the page read-only",
      change: ([a, b]: FixtureFleet) => [{ ...a, schema_version: 24 }, b],
    },
  ]) {
    test(`a bound writable report cannot start a row if ${name} after the precondition`, async () => {
      const refused = await smoke([tag, earlierRow, "--earlier", earlier], {
        freshLive: psqlRows(change(writablePair().live)),
      });
      expect(verdict(refused), refused.stderr).toMatchObject({
        code: 2,
        result: "UNKNOWN",
        rows: [`${earlierRow} UNKNOWN`],
      });
      expect(refused.record?.rows[0]?.schema_pair).toBe("UNKNOWN");
      expect(refused.record?.rows[0]?.detail).toMatch(/live fleet|live process/);
      expect(refused.rowsRun).toEqual([]);
    });
  }

  test("a failed Playwright report cannot preserve a read-only verdict contradicted by its numbers", async () => {
    const pair = { ...writablePair(), verdict: "read-only" };
    const refused = await smoke([tag, earlierRow, "--earlier", earlier], {
      schemaPairs: [JSON.stringify(pair)],
      precondition: "unexpected",
    });
    expect(verdict(refused), refused.stderr).toMatchObject({
      code: 2,
      result: "UNKNOWN",
      rows: [`${earlierRow} UNKNOWN`],
    });
    expect(refused.record?.rows[0]?.schema_pair).toBe("UNKNOWN");
    expect(refused.record?.rows[0]?.detail).toMatch(/read-only.*writable/);
    expect(refused.rowsRun).toEqual([]);
  });

  test("an earlier build without its schema manifest is refused before starting the stack", async () => {
    const refused = await smoke([tag, earlierRow, "--earlier", earlierWithoutManifest]);
    expect(refused.code, refused.stderr).toBe(2);
    expect(refused.stdout).toBe("");
    expect(refused.stderr).toContain(
      `git show ${release.earlierCommit}:packages/envoy/internal/dispatch/${manifest} > ${join(earlierWithoutManifest, manifest)}`
    );
    expect(refused.contractBuilds).toBe(0);
    expect(refused.harness).toBeUndefined();
  });

  test("a tag commit without its schema manifest is refused before starting the stack", async () => {
    const refused = await smoke([tagWithoutManifest, earlierRow, "--earlier", earlier], {
      tags: { [`${image}:9.9.8`]: tagDigest, [`${image}:${release.rowsCommit}`]: tagDigest },
    });
    expect(refused.code, refused.stderr).toBe(2);
    expect(refused.harness).toBeUndefined();
    expect(refused.contractBuilds).toBe(0);
    expect(refused.stderr).toContain(sourceManifest);
    expect(refused.rowsRun).toEqual([]);
  });

  test("with --earlier, a machine without Go is refused before any read, unless a bus is given", async () => {
    const withoutGo = mkdtempSync(join(fixtures, "without-go-"));
    const tools =
      "awk bash cat cmp curl dirname git grep jq mkdir mktemp rm sha256sum tar timeout tr";
    for (const name of tools.split(" ")) {
      const found = Bun.which(name);
      if (found === null) throw new Error(`this row needs ${name} on PATH`);
      symlinkSync(found, join(withoutGo, name));
    }
    const refusal = "the command go is needed";
    const args = [tag, earlierRow, "--earlier", earlier];
    const noGo = { hostPath: withoutGo, omitStandIns: ["go"] };
    const refused = await smoke(args, noGo);
    expect(refused).toMatchObject({
      code: 2,
      stdout: "",
      stderr: expect.stringContaining(refusal),
    });
    const buses: Record<string, string>[] = [
      { DISPATCH_E2E_BROKER_BIN_DIR: withoutGo },
      { DISPATCH_E2E_NATS_URLS: "nats://127.0.0.1:4222" },
    ];
    for (const bus of buses) {
      const given = await smoke(args, { ...noGo, inherited: bus });
      expect(given.stderr).not.toContain(refusal);
    }
  }, 50_000);

  test("an unreadable row result is UNKNOWN but keeps its separate schema reading", async () => {
    const second = "e2e/two-builds.multiprocess.e2e.ts:a second row";
    const damaged = await smoke([tag, earlierRow, second, "--earlier", earlier], {
      damage: true,
    });
    expect(verdict(damaged), damaged.stderr).toMatchObject({
      code: 2,
      result: "UNKNOWN",
      rows: [`${earlierRow} UNKNOWN`, `${second} PASS`],
    });
    expect(damaged.record?.rows.map((each) => each.schema_pair)).toEqual([
      writablePair(),
      writablePair(),
    ]);
  });
});
