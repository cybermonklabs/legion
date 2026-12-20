/** Collector behaviour without browsers, servers or databases. Each describe starts only the runs
 *  its own rows read, one after another. Independent witnesses establish entry-to-settlement
 *  coverage; hook membership is never a second billable timer. */
import { beforeAll, describe, expect, test } from "bun:test";
import {
  chmodSync,
  existsSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  writeFileSync,
} from "node:fs";
import { delimiter, join } from "node:path";
import { fileURLToPath, pathToFileURL } from "node:url";
import { hostTool, skipWithout } from "@legion/test-fixtures/host-tools";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { shellQuote } from "../../scripts/shell-quote";
import { ciKeys, readModuleTimingRecords } from "../tools/module-timing-records";
import { rowLimit } from "./bounded-subprocess";
import {
  block,
  cacheEvidence,
  containing,
  dispatchPackage,
  eventsOf,
  type FixtureRun,
  fixtureCI,
  fixtureRuns,
  fixtures,
  milliseconds,
  preload,
  type ReportSuite,
  reportedRows,
  testSpans,
} from "./module-timing-fixtures";
import { framedLines, readWire, type WireItem, writeBlock } from "./module-timing-wire";

const root = temporaryDirectory("module-timing-collector");
const runs = fixtureRuns({ group: "collector", root, from: import.meta.url });
const hostGit = hostTool("git") as string;
const withoutGit = skipWithout("git");

describe("a run with global hooks, a reporter and awaited module work", () => {
  let standard: FixtureRun;
  beforeAll(async () => {
    standard = await runs.run("standard", {
      env: { MODULE_TIMING_SLEEPS: "1", MODULE_TIMING_LIFECYCLE: "1" },
    });
  }, rowLimit("short"));

  test(
    "records runner collection and every worker with execution and CI identities",
    () => {
      expect(standard.code).toBe(0);
      const observed = block(standard);
      const records = testSpans(standard);
      expect(new Set(records.map((item) => item.pid)).size).toBe(2);
      expect(records.filter((item) => item.role === "runner")).toHaveLength(2);
      expect(records.filter((item) => item.role === "worker")).toHaveLength(2);
      for (const item of records) {
        expect(item.workerIndex).toBe(item.role === "runner" ? null : 0);
        expect(item.parallelIndex).toBe(item.role === "runner" ? null : 0);
        expect(item.nodeVersion).toMatch(/^v\d+\.\d+\.\d+/);
        expect(item.outcome).toBe("settled");
      }
      expect(observed.provenance).toBe("ci");
      expect(observed.ci).toEqual(fixtureCI);
      // Each process records the invocation and CI identity it observed itself; the reader binds
      // them to the header rather than trusting a worker's inherited handoff.
      const wire = readWire(standard.stderr);
      expect(new Set(wire.contexts.map((item) => item.pid))).toEqual(
        new Set(records.map((item) => item.pid))
      );
      for (const context of wire.contexts) {
        expect(context.invocationId).toBe(observed.invocationId);
        expect(context.ci).toEqual(fixtureCI);
        expect(context.provenance).toBe("ci");
      }
    },
    rowLimit()
  );

  test(
    "the wire writes invocation identity once and keeps each worker's index transition",
    () => {
      const observed = block(standard);
      const wire = readWire(standard.stderr);
      expect(wire.header.argv).toEqual(observed.argv);
      for (const item of [...wire.records, ...wire.observations])
        for (const key of ["argv", "ci", "provenance", "invocationId", "role", "pid"])
          expect(Object.keys(item)).not.toContain(key);
      expect(new Set(wire.contexts.map((item) => item.id)).size).toBe(wire.contexts.length);
      const workerContexts = wire.contexts.filter((item) => item.role === "worker");
      expect(workerContexts.map((item) => [item.workerIndex, item.parallelIndex])).toEqual([
        [null, null],
        [0, 0],
      ]);
      const workerStart = eventsOf(observed, "process-start").find(
        (item) => item.role === "worker"
      );
      expect(workerStart?.workerIndex).toBeNull();
      expect(workerStart?.parallelIndex).toBeNull();
      const manifests = wire.observations
        .filter((item) => item.event === "process-start")
        .map((item) => item.cacheManifest);
      expect(wire.manifests.map((item) => item.id).sort()).toEqual([...new Set(manifests)].sort());
    },
    rowLimit()
  );

  test(
    "the config and its earlier static dependency appear inside each complete config span",
    () => {
      const observed = block(standard);
      const witnesses = standard.events.filter((item) => item.name === "config-static-dependency");
      expect(witnesses).toHaveLength(2);
      for (const witness of witnesses) {
        const span = containing(
          observed.records.filter((item) => item.phase === "config"),
          witness
        );
        for (const name of ["playwright.config.ts", "config-dependency.ts"]) {
          const load = eventsOf(observed, "load-start").find(
            (item) => item.pid === witness.pid && item.url.endsWith(`/${name}`)
          );
          expect(load?.spanId).toBe(span.spanId);
          expect(load?.classification).toBe("measured");
        }
      }
    },
    rowLimit()
  );

  test(
    "awaited evaluation and a cached import stay inside each process's test-file call",
    () => {
      const observed = block(standard);
      const awaited = standard.events.filter((item) => item.name === "shared-await");
      expect(awaited).toHaveLength(2);
      for (const event of awaited) {
        expect(milliseconds(event)).toBeGreaterThanOrEqual(200);
        expect(containing(testSpans(standard), event).testFile).toEndWith("first.fixture.ts");
      }
      const hits = standard.events.filter((item) => item.name === "cache-hit");
      expect(hits).toHaveLength(2);
      for (const event of hits) {
        const span = containing(testSpans(standard), event);
        expect(span.testFile).toEndWith("second.fixture.ts");
        // The repeated import is a cached call: its module is not loaded again inside it.
        expect(
          eventsOf(observed, "load-start").filter(
            (item) => item.spanId === span.spanId && item.url.endsWith("/shared.ts")
          )
        ).toEqual([]);
      }
    },
    rowLimit()
  );

  test(
    "a shared module loads and evaluates once in each process",
    () => {
      for (const pid of new Set(testSpans(standard).map((item) => item.pid))) {
        const events = standard.events.filter(
          (item) => item.pid === pid && item.name === "shared-await"
        );
        expect(events).toHaveLength(1);
        const [event] = events;
        if (!event) throw new Error("No shared evaluation witness");
        expect(containing(testSpans(standard), event).testFile).toEndWith("first.fixture.ts");
        expect(
          eventsOf(block(standard), "load-start").filter(
            (item) => item.pid === pid && item.url.endsWith("/shared.ts")
          )
        ).toHaveLength(1);
      }
    },
    rowLimit()
  );

  test(
    "setup, teardown and reporter imports and execution retain separate measured phases",
    () => {
      const observed = block(standard);
      for (const [name, phase, bucket] of [
        ["global-setup", "global-setup", "setup"],
        ["global-cleanup", "global-setup-cleanup", "teardown"],
        ["global-teardown", "global-teardown", "teardown"],
        ["reporter-end", "reporter-onEnd", "teardown"],
      ] as const) {
        const event = standard.events.find((item) => item.name === name);
        if (!event) throw new Error(`Missing phase witness ${name}`);
        const span = containing(
          observed.records.filter((item) => item.phase === phase),
          event
        );
        expect(span.bucket).toBe(bucket);
        expect(span.billable).toBe(true);
      }
      for (const phase of [
        "global-setup-import",
        "global-teardown-import",
        "reporter-import",
        "worker-fixture-teardown",
      ])
        expect(observed.records.some((item) => item.phase === phase)).toBe(true);
    },
    rowLimit()
  );

  test(
    "top-level work stays outside rows, and row-time dynamic imports are never double charged",
    () => {
      const observed = block(standard);
      const records = testSpans(standard);
      const rowSpans = observed.records.filter((item) => item.phase === "row");
      const rows = standard.events.filter((item) => item.name.endsWith("-row"));
      expect(rows).toHaveLength(3);
      for (const row of rows) {
        for (const span of records.filter((item) => item.pid === row.pid))
          expect(
            BigInt(span.exitNs) <= BigInt(row.entryNs) || BigInt(span.entryNs) >= BigInt(row.exitNs)
          ).toBe(true);
        expect(containing(rowSpans, row).billable).toBe(false);
      }
      const work = standard.events.filter((item) => item.name === "top-level-300ms");
      expect(work).toHaveLength(2);
      for (const event of work) {
        containing(records, event);
        expect(milliseconds(event)).toBeGreaterThanOrEqual(290);
        expect(
          rowSpans.some(
            (span) =>
              span.pid === event.pid &&
              BigInt(span.entryNs) <= BigInt(event.entryNs) &&
              BigInt(span.exitNs) >= BigInt(event.exitNs)
          )
        ).toBe(false);
      }
      const rowImport = standard.events.find((item) => item.name === "row-import");
      if (!rowImport) throw new Error("No row import witness");
      expect(milliseconds(rowImport)).toBeGreaterThanOrEqual(200);
      const row = containing(rowSpans, rowImport);
      expect(row.billable).toBe(false);
      const load = eventsOf(observed, "load-start").find((item) =>
        item.url.endsWith("/row-dependency.ts")
      );
      expect(load?.spanId).toBe(row.spanId);
      expect(load?.classification).toBe("row");
    },
    rowLimit()
  );
});

describe("runs over one transform cache: fresh, primed, warm and corrupted", () => {
  let fresh: FixtureRun;
  let warm: FixtureRun;
  let corrupt: FixtureRun;
  let coldCache: Record<string, string>;
  let primedCache: Record<string, string>;
  let warmCache: Record<string, string>;
  beforeAll(
    async () => {
      const sourceRoot = join(root, "transform");
      const cache = join(sourceRoot, "transform-cache");
      fresh = await runs.run("fresh", { sourceRoot });
      coldCache = cacheEvidence(cache);
      // Prime the worker's distinct path through a REAL runner import; the observer never warms caches.
      await runs.run("primed", {
        sourceRoot,
        env: { MODULE_TIMING_HEAVY: join(sourceRoot, "worker-heavy.mts") },
      });
      primedCache = cacheEvidence(cache);
      warm = await runs.run("warm", { sourceRoot });
      warmCache = cacheEvidence(cache);
      const entry = Object.keys(coldCache)[0];
      if (!entry) throw new Error("No real transform entry to corrupt");
      // A fixture fault, not collector behavior: keep the valid header but corrupt its payload.
      writeFileSync(entry, `${readFileSync(entry, "utf8")}\n// deliberately corrupted payload\n`);
      corrupt = await runs.run("corrupt", { sourceRoot });
    },
    rowLimit("short", "short", "short", "short")
  );

  test(
    "real transformation of a heavy source stays inside each process's test-file call",
    () => {
      for (const run of [fresh, warm]) {
        expect(run.code).toBe(0);
        const transforms = run.events.filter((item) => item.name === "transform-load");
        expect(transforms).toHaveLength(2);
        for (const event of transforms) {
          expect(event.typesStripped).toBe(true);
          expect(event.sourceLength).toBeGreaterThan(100_000);
          containing(testSpans(run), event);
        }
      }
    },
    rowLimit()
  );

  test(
    "fresh, warm and corrupt controls record actual integrity-checked transform-cache results",
    () => {
      expect(Object.keys(coldCache)).toHaveLength(1);
      expect(Object.keys(primedCache)).toHaveLength(2);
      expect(warmCache).toEqual(primedCache);
      for (const [run, state] of [
        [fresh, "miss"],
        [warm, "valid-hit"],
        [corrupt, "invalid"],
      ] as const) {
        expect(run.code).toBe(0);
        const observed = block(run);
        const heavy = eventsOf(observed, "load-end").filter((item) =>
          item.url.endsWith("-heavy.mts")
        );
        expect(heavy).toHaveLength(2);
        expect(heavy.flatMap((item) => item.cache).some((item) => item.state === state)).toBe(true);
        expect(eventsOf(observed, "process-start")).toHaveLength(2);
      }
      expect(
        eventsOf(block(corrupt), "process-start").some((item) =>
          item.cacheEntries.some((entry) => !entry.valid)
        )
      ).toBe(true);
    },
    rowLimit()
  );

  test(
    "processes that start from one cache state share the one manifest the wire writes for it",
    () => {
      const starts = eventsOf(block(warm), "process-start");
      expect(starts.map((item) => item.role).sort()).toEqual(["runner", "worker"]);
      expect(starts[0]?.cacheEntries.length).toBeGreaterThan(0);
      expect(starts[1]?.cacheEntries).toEqual(starts[0]?.cacheEntries);
      const wire = readWire(warm.stderr);
      expect(wire.manifests).toHaveLength(1);
      expect(
        wire.observations
          .filter((item) => item.event === "process-start")
          .map((item) => item.cacheManifest)
      ).toEqual([wire.manifests[0]?.id, wire.manifests[0]?.id]);
    },
    rowLimit()
  );
});

describe("worker replacement and worker reuse", () => {
  let replacement: FixtureRun;
  let grouped: FixtureRun;
  beforeAll(
    async () => {
      replacement = await runs.run("replacement", { env: { MODULE_TIMING_FAIL: "1" } });
      grouped = await runs.run("grouped", { env: { MODULE_TIMING_GROUPS: "1" } });
    },
    rowLimit("short", "short")
  );

  test(
    "replacement workers have complete records, distinct pids and actual worker indexes",
    () => {
      expect(replacement.code).toBe(1);
      const workers = testSpans(replacement).filter(
        (item) => item.role === "worker" && item.testFile.endsWith("first.fixture.ts")
      );
      expect(workers).toHaveLength(2);
      expect(new Set(workers.map((item) => item.pid)).size).toBe(2);
      expect(workers.map((item) => item.workerIndex).sort()).toEqual([0, 1]);
      expect(workers.every((item) => item.parallelIndex === 0)).toBe(true);
      expect(
        reportedRows(replacement.report).filter((item) => item.status === "failed")
      ).toHaveLength(1);
      expect(
        reportedRows(replacement.report).filter((item) => item.status === "passed")
      ).toHaveLength(2);
    },
    rowLimit()
  );

  test(
    "a reused worker loads a test file once and still counts each cached test-file call",
    () => {
      const workerCalls = testSpans(grouped).filter(
        (item) => item.role === "worker" && item.testFile.endsWith("first.fixture.ts")
      );
      expect(workerCalls.length).toBeGreaterThan(1);
      expect(new Set(workerCalls.map((item) => item.pid)).size).toBe(1);
      expect(workerCalls.map((item) => item.call)).toEqual(
        workerCalls.map((_, index) => index + 1)
      );
      const loads = eventsOf(block(grouped), "load-start").filter(
        (item) => item.pid === workerCalls[0]?.pid && item.url.endsWith("/first.fixture.ts")
      );
      expect(loads).toHaveLength(1);
    },
    rowLimit()
  );
});

describe("a worker killed while it imports a test file", () => {
  let killed: FixtureRun;
  beforeAll(async () => {
    killed = await runs.run("killed", { env: { MODULE_TIMING_KILL: "1" } });
  }, rowLimit("short"));

  test(
    "a killed worker's persisted start cannot become complete or empty evidence",
    () => {
      expect(killed.code).not.toBe(0);
      expect(killed.events.some((item) => item.name === "worker-mid-import")).toBe(true);
      expect(killed.stderr).toContain('"event":"span-start"');
      expect(killed.stderr).toContain('"event":"worker-fork"');
      expect(killed.refusal).toContain("missing process completion");
      expect(() => readModuleTimingRecords(killed.stderr)).toThrow("missing process completion");
    },
    rowLimit()
  );
});

describe("a worker whose test-file import throws", () => {
  let failedImport: FixtureRun;
  beforeAll(async () => {
    failedImport = await runs.run("failed-import", { env: { MODULE_TIMING_BROKEN: "1" } });
  }, rowLimit("short"));

  test(
    "a rejected test-file evaluation records a failed complete worker call",
    () => {
      expect(failedImport.code).toBe(1);
      const records = testSpans(failedImport);
      expect(records).toHaveLength(2);
      expect(records.find((item) => item.role === "runner")?.outcome).toBe("settled");
      expect(records.find((item) => item.role === "worker")?.outcome).toBe("failed");
    },
    rowLimit()
  );
});

describe("one module configured for both global setup and global teardown", () => {
  let ambiguous: FixtureRun;
  beforeAll(async () => {
    ambiguous = await runs.run("ambiguous-lifecycle", { env: { MODULE_TIMING_AMBIGUOUS: "1" } });
  }, rowLimit("short"));

  test(
    "an overlapping setup and teardown module executes but its lifecycle cost remains unknown",
    () => {
      expect(ambiguous.code).toBe(0);
      expect(reportedRows(ambiguous.report).map((item) => item.status)).toEqual([
        "passed",
        "passed",
        "passed",
      ]);
      expect(ambiguous.events.filter((item) => item.name === "global-setup")).toHaveLength(2);
      expect(ambiguous.events.filter((item) => item.name === "global-cleanup")).toHaveLength(1);
      const file = join(fixtures, "global-setup.ts");
      const reason = `ambiguous lifecycle roles: ${file} is configured for both global setup and global teardown`;
      const wire = readWire(ambiguous.stderr);
      const gapsOf = (item: WireItem): unknown[] => (Array.isArray(item.gaps) ? item.gaps : []);
      expect(
        wire.observations.some(
          (item) => item.event === "process-end" && gapsOf(item).includes(reason)
        )
      ).toBe(true);
      expect(new Set(wire.observations.flatMap(gapsOf))).toEqual(new Set([reason]));
      expect(ambiguous.refusal).toContain("unobserved boundary/runtime");
      expect(() => readModuleTimingRecords(ambiguous.stderr)).toThrow(
        "unobserved boundary/runtime"
      );
      // Remove only this gap to isolate the refusal's cause, not to produce qualifying evidence.
      const diagnostic = readModuleTimingRecords(
        writeBlock({
          ...wire,
          observations: wire.observations.map((item) =>
            Array.isArray(item.gaps)
              ? { ...item, gaps: item.gaps.filter((gap) => gap !== reason) }
              : item
          ),
        })
      )[0];
      if (!diagnostic) throw new Error("No diagnostic lifecycle block");
      expect(
        diagnostic.records.some(
          (item) => item.testFile === file && item.phase.startsWith("global-")
        )
      ).toBe(false);
      expect(
        eventsOf(diagnostic, "load-start").find((item) => item.url === pathToFileURL(file).href)
          ?.classification
      ).toBe("outside");
    },
    rowLimit()
  );
});

describe("disabled, listing and JSON-reporter runs", () => {
  let off: FixtureRun;
  let unset: FixtureRun;
  let listing: FixtureRun;
  let jsonStdout: FixtureRun;
  beforeAll(
    async () => {
      off = await runs.run("off", {
        env: { DISPATCH_E2E_MODULE_TIMING: "0" },
        args: ["--reporter=json"],
      });
      unset = await runs.run("unset", {
        env: { DISPATCH_E2E_MODULE_TIMING: undefined },
        args: ["--reporter=json"],
      });
      listing = await runs.run("listing", {
        env: { GITHUB_ACTIONS: "true" },
        args: ["--list", "--reporter=json"],
      });
      jsonStdout = await runs.run("json-stdout", {
        env: { GITHUB_ACTIONS: "true" },
        args: ["--reporter=json"],
      });
    },
    rowLimit("short", "short", "short", "short")
  );

  test(
    "off, unset and option-aware listings emit no timing evidence and preserve reporter stdout",
    () => {
      for (const run of [off, unset, listing]) {
        expect(run.code).toBe(0);
        expect(framedLines(run.stdout)).toEqual([]);
        expect(framedLines(run.stderr)).toEqual([]);
        expect((JSON.parse(run.stdout) as ReportSuite).suites).toHaveLength(2);
        expect(() => readModuleTimingRecords(run.stdout)).toThrow("no timing block");
        expect(() => readModuleTimingRecords(run.stderr)).toThrow("no timing block");
      }
      expect(reportedRows(listing.report)).toEqual([]);
      for (const run of [off, unset, jsonStdout]) {
        expect(run.code).toBe(0);
        expect(framedLines(run.stdout)).toEqual([]);
        expect(() => readModuleTimingRecords(run.stdout)).toThrow("no timing block");
        const rows = reportedRows(JSON.parse(run.stdout) as ReportSuite);
        expect(rows.map((item) => item.title).sort()).toEqual(
          [
            "first row excludes module loading",
            "a row still runs after the failed row replaces its worker",
            "second file reuses the shared module (--list)",
          ].sort()
        );
        expect(rows.map((item) => item.status)).toEqual(["passed", "passed", "passed"]);
      }
    },
    rowLimit()
  );

  test(
    "the same frame detection finds an enabled run's actual records on stderr",
    () => {
      const kinds = framedLines(jsonStdout.stderr).map((item) => item.kind);
      for (const kind of ["BEGIN", "CONTEXT", "MANIFEST", "RECORD", "OBSERVATION", "END"])
        expect(kinds).toContain(kind);
      expect(readModuleTimingRecords(jsonStdout.stderr)).toHaveLength(1);
      expect(testSpans(jsonStdout).some((item) => item.role === "worker")).toBe(true);
    },
    rowLimit()
  );
});

describe.skipIf(withoutGit)("a fixture run under GitHub Actions whose git is slow", () => {
  const slowGit = join(root, "slow-git");
  const calls = join(slowGit, "plugin-calls.log");
  let slow: FixtureRun | undefined;
  let slowError: unknown;
  beforeAll(async () => {
    mkdirSync(slowGit);
    const stand = join(slowGit, "git");
    // The git-commit-info plugin's own calls (`git -c credential.interactive=false ...`) sleep
    // past its 3000 ms limit, since only a call that exceeds it prints to stdout; at the limit
    // the plugin kills the call, which `exec` makes the sleep itself. Every other call runs the
    // host's git.
    writeFileSync(
      stand,
      [
        "#!/bin/sh",
        'if [ "$1" = -c ] && [ "$2" = credential.interactive=false ]; then',
        `  printf '%s\\n' "$*" >>"$MODULE_TIMING_GIT_CALLS"`,
        "  exec sleep 10",
        "fi",
        `exec ${shellQuote(hostGit)} "$@"`,
        "",
      ].join("\n")
    );
    chmodSync(stand, 0o755);
    // The row reads the run or the error it threw, so a stdout that is no JSON report fails the
    // row by name and not this hook.
    try {
      slow = await runs.run("git-slow", {
        env: {
          GITHUB_ACTIONS: "true",
          // No pull-request event means no base fetch, so without captureGitInfo this exercises
          // one 3-second git call rather than several.
          GITHUB_EVENT_PATH: undefined,
          PATH: `${slowGit}${delimiter}${process.env.PATH}`,
          MODULE_TIMING_GIT_CALLS: calls,
        },
        args: ["--reporter=json"],
      });
    } catch (error) {
      slowError = error;
    }
  }, rowLimit("short"));

  test(
    "a fixture run under GitHub Actions makes no git-commit-info call and keeps its JSON report on stdout",
    () => {
      expect(String(slowError ?? "")).toBe("");
      expect(existsSync(calls)).toBe(false);
      expect(slow?.code).toBe(0);
      expect((JSON.parse(slow?.stdout ?? "") as ReportSuite).suites).toHaveLength(2);
    },
    rowLimit()
  );
});

describe("activation by GitHub Actions and by the config import alone", () => {
  let actions: FixtureRun;
  let action: FixtureRun;
  let late: FixtureRun;
  beforeAll(
    async () => {
      actions = await runs.run("actions", {
        env: { GITHUB_ACTIONS: "true", DISPATCH_E2E_MODULE_TIMING: undefined },
      });
      // The five identity fields are in its environment (fixtureCI), as a run's would be.
      action = await runs.run("action", {
        env: {
          GITHUB_ACTIONS: "true",
          DISPATCH_E2E_MODULE_TIMING: undefined,
          DISPATCH_E2E_MODULE_TIMING_PROVENANCE: "action",
        },
      });
      late = await runs.run("late", { env: { GITHUB_ACTIONS: "true" }, early: false });
    },
    rowLimit("short", "short", "short")
  );

  test(
    "GitHub Actions alone enables a complete CI-provenance block",
    () => {
      expect(actions.code).toBe(0);
      expect(block(actions).provenance).toBe("ci");
      expect(block(actions).ci).toEqual(fixtureCI);
    },
    rowLimit()
  );

  test(
    "a cached action's block records action provenance and no run identity, whatever the environment names",
    () => {
      expect(action.code).toBe(0);
      const observed = block(action);
      expect(observed.provenance).toBe("action");
      expect(observed.ci).toEqual({
        GITHUB_RUN_ID: null,
        GITHUB_RUN_ATTEMPT: null,
        GITHUB_JOB: null,
        RUNNER_NAME: null,
        GITHUB_SHA: null,
      });
      const wire = readWire(action.stderr);
      expect(wire.contexts.length).toBeGreaterThan(1);
      for (const context of wire.contexts) {
        expect(context.provenance).toBe("action");
        expect(Object.values(context.ci as Record<string, unknown>)).toEqual([
          null,
          null,
          null,
          null,
          null,
        ]);
      }
    },
    rowLimit()
  );

  test(
    "late inline activation explicitly refuses pre-registration config and call-count gaps",
    () => {
      expect(late.code).toBe(0);
      expect(late.stderr).toContain('"mode":"late"');
      expect(late.stderr).toContain(
        "config static graph and complete loadTestFile call counts unobserved"
      );
      expect(late.refusal).toContain("incomplete late observation");
    },
    rowLimit()
  );
});

describe("--list as an option value and after --", () => {
  let grepList: FixtureRun;
  let afterSeparator: FixtureRun;
  beforeAll(
    async () => {
      grepList = await runs.run("grep-list", { args: ["--grep", "--list"] });
      afterSeparator = await runs.run("after-separator", {
        args: ["--", "first.fixture.ts", "--list"],
      });
    },
    rowLimit("short", "short")
  );

  test(
    "--list as an option value or after -- does not disable a row run",
    () => {
      expect(grepList.code).toBe(0);
      expect(reportedRows(grepList.report)).toHaveLength(1);
      expect(testSpans(grepList).some((item) => item.role === "worker")).toBe(true);
      expect(afterSeparator.code).toBe(0);
      expect(testSpans(afterSeparator).some((item) => item.role === "worker")).toBe(true);
    },
    rowLimit()
  );
});

describe("processes that are no Playwright run", () => {
  let configImport: { code: number; stdout: string; stderr: string };
  let unrelated: { code: number; stdout: string; stderr: string };
  const configOnly = join(root, "config-only");
  beforeAll(
    async () => {
      mkdirSync(configOnly);
      configImport = await runs.probe(
        "config-import",
        [
          "bun",
          "--eval",
          // Dynamic import is the subject: it lets the probe count hooks before config evaluation.
          `const hooks = process.listenerCount("exit"); await import(${JSON.stringify(join(dispatchPackage, "e2e/playwright.config.ts"))}); console.log(JSON.stringify({ handoff: process.env.DISPATCH_E2E_MODULE_TIMING_HANDOFF ?? null, exitHooks: process.listenerCount("exit") - hooks }));`,
        ],
        {
          ...process.env,
          GITHUB_ACTIONS: "true",
          TEST_WORKER_INDEX: undefined,
          DISPATCH_E2E_MODULE_TIMING_HANDOFF: undefined,
          TMPDIR: configOnly,
        }
      );
      unrelated = await runs.probe(
        "unrelated",
        [
          "node",
          "--eval",
          'console.log(JSON.stringify({ handoff: process.env.DISPATCH_E2E_MODULE_TIMING_HANDOFF ?? null, hooks: process.listenerCount("exit") }));',
        ],
        {
          ...process.env,
          GITHUB_ACTIONS: "true",
          DISPATCH_E2E_MODULE_TIMING_HANDOFF: undefined,
          NODE_OPTIONS: `--no-warnings --require ${JSON.stringify(preload)}`,
          TMPDIR: configOnly,
        }
      );
    },
    rowLimit("short", "short")
  );

  test(
    "config-only imports and unrelated preloaded processes create no invocation or exit hook",
    () => {
      expect(configImport.code).toBe(0);
      expect(JSON.parse(configImport.stdout)).toEqual({ handoff: null, exitHooks: 0 });
      expect(framedLines(configImport.stderr)).toEqual([]);
      expect(unrelated.code).toBe(0);
      expect(JSON.parse(unrelated.stdout)).toEqual({ handoff: null, hooks: 0 });
      expect(framedLines(unrelated.stderr)).toEqual([]);
      expect(readdirSync(configOnly)).toEqual([]);
    },
    rowLimit()
  );
});

describe("the worker-exit fixture of the browser-free Playwright suite", () => {
  let workerExit: { code: number; stdout: string; stderr: string };
  const workerExitRoot = join(root, "worker-exit");
  const callerLastRun = join(workerExitRoot, "caller-last-run.json");
  beforeAll(async () => {
    mkdirSync(workerExitRoot);
    workerExit = await runs.probe(
      "worker-exit",
      [
        join(dispatchPackage, "node_modules/.bin/playwright"),
        "test",
        "--config",
        fileURLToPath(new URL("./fixtures/worker-exit.config.ts", import.meta.url)),
      ],
      {
        ...process.env,
        // A last-run path the caller's own environment holds, which the probe must not pass on.
        PLAYWRIGHT_LAST_RUN_OUTPUT_FILE: callerLastRun,
        ...Object.fromEntries(ciKeys.map((key) => [key, undefined])),
        CI: undefined,
        JEST_WORKER_ID: undefined,
        GITHUB_ACTIONS: undefined,
        DISPATCH_E2E_MODULE_TIMING: "1",
        DISPATCH_E2E_MODULE_TIMING_CI: undefined,
        DISPATCH_E2E_MODULE_TIMING_HANDOFF: undefined,
        NODE_OPTIONS: `--require ${JSON.stringify(preload)}`,
        TMPDIR: workerExitRoot,
        PWTEST_CACHE_DIR: join(workerExitRoot, "cache"),
        WORKER_EXIT_OUTPUT: join(workerExitRoot, "output"),
      }
    );
  }, rowLimit("short"));

  test(
    "the worker-exit fixture proves driver and worker loader boundaries",
    () => {
      expect(workerExit.code).toBe(0);
      const observed = readModuleTimingRecords(workerExit.stderr)[0];
      expect(observed?.provenance).toBe("local");
      expect(
        observed?.records
          .filter((item) => item.phase === "loadTestFile")
          .map((item) => item.role)
          .sort()
      ).toEqual(["runner", "worker"]);
    },
    rowLimit()
  );

  test(
    "the worker-exit probe writes no caller last-run report",
    () => {
      expect(existsSync(callerLastRun)).toBe(false);
    },
    rowLimit()
  );
});
