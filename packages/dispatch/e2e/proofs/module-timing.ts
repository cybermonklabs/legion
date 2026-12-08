/** The collector's quantitative experiment: four importer-order runs and two planted-await heads,
 *  each with a fresh transform cache. It is a plain Bun program, not a test file, so `bun test`
 *  never collects it beside other work: its wall-clock contrasts hold only on a machine that runs
 *  nothing else. `bun run proof:module-timing <empty-output-directory>` runs it.
 *
 *  Each run's raw output, witnesses and metadata are written as the run ends; every comparison,
 *  the verdict and the source and runtime it ran on are written whether the experiment passes or
 *  fails. Any failed check, a single base/head pair included, exits non-zero. */
import assert from "node:assert/strict";
import { createHash } from "node:crypto";
import { existsSync, mkdirSync, readdirSync, readFileSync, writeFileSync } from "node:fs";
import { arch, cpus, platform, release, totalmem } from "node:os";
import { join, relative, resolve } from "node:path";
import { fileURLToPath, pathToFileURL } from "node:url";
import {
  block,
  containing,
  dispatchPackage,
  eventsOf,
  type FixtureRun,
  fixtureRuns,
  fixtures,
  milliseconds,
  testSpans,
} from "../__tests__/module-timing-fixtures";

const requested = process.argv[2];
if (!requested) throw new Error("Usage: bun run proof:module-timing <empty-output-directory>");
const output = resolve(requested);
if (existsSync(output) && readdirSync(output).length > 0)
  throw new Error(`The proof's output directory must be empty: ${output}`);
const evidence = join(output, "evidence");
const work = join(output, "work");
mkdirSync(evidence, { recursive: true });
mkdirSync(work, { recursive: true });
const preload = fileURLToPath(new URL("../tools/module-timing-preload.cjs", import.meta.url));
const runs = fixtureRuns({
  group: "proof",
  root: work,
  preload,
  from: import.meta.url,
  retained: evidence,
});
const startedAt = new Date().toISOString();

function digestOf(file: string): string {
  return createHash("sha256").update(readFileSync(file)).digest("hex");
}
const repository = resolve(dispatchPackage, "../..");
const sources = [
  join(repository, "bun.lock"),
  join(dispatchPackage, "package.json"),
  join(dispatchPackage, "e2e/module-timing.ts"),
  join(dispatchPackage, "e2e/playwright-argv.ts"),
  join(dispatchPackage, "e2e/proofs/module-timing.ts"),
  join(dispatchPackage, "e2e/tools/module-timing-preload.cjs"),
  join(dispatchPackage, "e2e/tools/module-timing-records.ts"),
  join(dispatchPackage, "e2e/__tests__/bounded-subprocess.ts"),
  join(dispatchPackage, "e2e/__tests__/module-timing-fixtures.ts"),
  ...readdirSync(fixtures)
    .sort()
    .map((name) => join(fixtures, name)),
];
const playwrightPackage: unknown = JSON.parse(
  readFileSync(join(dispatchPackage, "node_modules/@playwright/test/package.json"), "utf8")
);
const playwrightVersion =
  playwrightPackage !== null &&
  typeof playwrightPackage === "object" &&
  "version" in playwrightPackage
    ? playwrightPackage.version
    : null;
writeFileSync(
  join(output, "metadata.json"),
  JSON.stringify(
    {
      command: process.argv,
      startedAt,
      orchestrator: { bun: Bun.version, versions: process.versions },
      machine: {
        platform: platform(),
        arch: arch(),
        release: release(),
        cpus: cpus().length,
        totalmem: totalmem(),
      },
      playwright: playwrightVersion,
      sources: Object.fromEntries(
        sources.map((file) => [relative(repository, file), digestOf(file)])
      ),
    },
    null,
    2
  )
);

/** Billable time of one cost bucket, summed over the invocation's top-level spans. */
function phaseTotal(run: FixtureRun, bucket: "setup" | "teardown"): number {
  return block(run)
    .records.filter((item) => item.billable && item.bucket === bucket)
    .reduce((total, item) => total + milliseconds(item), 0);
}
function noise(a: FixtureRun, b: FixtureRun): number {
  const [left, right] = [a, b].map((run) =>
    block(run)
      .records.filter((item) => item.billable)
      .map((item) => `${item.role}:${item.phase}:${item.testFile}:${item.call}`)
      .sort((x, y) => x.localeCompare(y))
  );
  assert.deepEqual(left, right, `${a.name} and ${b.name} differ in their billable spans`);
  return (
    Math.abs(phaseTotal(a, "setup") - phaseTotal(b, "setup")) +
    Math.abs(phaseTotal(a, "teardown") - phaseTotal(b, "teardown"))
  );
}

const checks: { name: string; passed: boolean; error?: string }[] = [];
function check(name: string, assertions: () => void): void {
  try {
    assertions();
    checks.push({ name, passed: true });
  } catch (error) {
    checks.push({
      name,
      passed: false,
      error: error instanceof Error ? error.message : String(error),
    });
  }
}
/** Writes `facts` as `<name>`, however far the assertions that fill it got. */
function retaining(name: string, assertions: (facts: Record<string, unknown>) => void): () => void {
  return () => {
    const facts: Record<string, unknown> = {};
    try {
      assertions(facts);
    } finally {
      runs.retain(name, JSON.stringify(facts, null, 2));
    }
  };
}

const orderRuns: FixtureRun[] = [];
const plantedRuns: FixtureRun[] = [];
let failure: string | undefined;
try {
  // Same paths, worker placement, call counts and cache state. Only importer order changes.
  const orderRoot = join(work, "order");
  mkdirSync(orderRoot);
  const source = join(orderRoot, "entry.mts");
  const witnessURL = pathToFileURL(join(fixtures, "witness.ts")).href;
  writeFileSync(
    join(orderRoot, "shared.mts"),
    `import { witness } from ${JSON.stringify(witnessURL)};\nexport const shared = await witness("order-shared", () => 42);\n`
  );
  for (const name of ["a", "b"])
    writeFileSync(
      join(orderRoot, `${name}.mts`),
      `import { shared } from "./shared.mts";\nimport { event } from ${JSON.stringify(witnessURL)};\nevent("importer-${name}", process.hrtime.bigint().toString());\nexport { shared };\n`
    );
  const first = 'await import("./a.mts");\nawait import("./b.mts");\n';
  const second = 'await import("./b.mts");\nawait import("./a.mts");\n';
  const planted = `${first}await import("./added.mts");\n`;
  for (const [index, content] of [first, first, second, second].entries()) {
    // These dynamic imports intentionally change first-importer ownership, not module membership.
    writeFileSync(source, content);
    orderRuns.push(
      await runs.run(`order-${index}`, {
        sourceRoot: orderRoot,
        env: {
          MODULE_TIMING_ORDER_SOURCE: pathToFileURL(source).href,
          PWTEST_CACHE_DIR: join(orderRoot, `cache-${index}`),
        },
      })
    );
  }
  // A real monotonic import contrast cannot be proved with a fake clock.
  writeFileSync(
    join(orderRoot, "added.mts"),
    `import { setTimeout } from "node:timers/promises";\nimport { witness } from ${JSON.stringify(witnessURL)};\nawait witness("planted-await-750ms", () => setTimeout(750));\n`
  );
  writeFileSync(source, planted);
  for (let index = 0; index < 2; index++) {
    plantedRuns.push(
      await runs.run(`planted-${index}`, {
        sourceRoot: orderRoot,
        env: {
          MODULE_TIMING_ORDER_SOURCE: pathToFileURL(source).href,
          PWTEST_CACHE_DIR: join(orderRoot, `cache-planted-${index}`),
        },
      })
    );
  }
  runs.retain(
    "contrast-sources.json",
    JSON.stringify(
      {
        first,
        second,
        planted,
        shared: readFileSync(join(orderRoot, "shared.mts"), "utf8"),
        added: readFileSync(join(orderRoot, "added.mts"), "utf8"),
      },
      null,
      2
    )
  );

  check(
    "changing only a shared module's first importer has no contrast beyond observed baseline noise",
    retaining("order-contrast.json", (facts) => {
      const [a1, a2, b1, b2] = orderRuns;
      if (!a1 || !a2 || !b1 || !b2) throw new Error("Missing importer-order samples");
      const firstImporters: string[] = [];
      facts.firstImporters = firstImporters;
      for (const run of orderRuns) {
        assert.equal(run.code, 0, `${run.name} exit status`);
        const observed = block(run);
        for (const pid of new Set(testSpans(run).map((item) => item.pid))) {
          const shared = eventsOf(observed, "resolve").filter(
            (item) => item.pid === pid && item.url.endsWith("/order/shared.mts")
          );
          assert.ok(shared.length > 0, `${run.name} ${pid} resolves the shared module`);
          firstImporters.push(shared[0]?.parentURL ?? "");
          assert.equal(
            eventsOf(observed, "load-start").filter(
              (item) => item.pid === pid && item.url.endsWith("/order/shared.mts")
            ).length,
            1,
            `${run.name} ${pid} loads the shared module once`
          );
          assert.equal(
            run.events.filter((item) => item.pid === pid && item.name === "order-shared").length,
            1,
            `${run.name} ${pid} evaluates the shared module once`
          );
        }
      }
      facts.totals = orderRuns.map((run) => ({
        run: run.name,
        setup: phaseTotal(run, "setup"),
        teardown: phaseTotal(run, "teardown"),
      }));
      assert.ok(firstImporters.slice(0, 4).every((url) => url.endsWith("/a.mts")));
      assert.ok(firstImporters.slice(4).every((url) => url.endsWith("/b.mts")));
      const baselineNoise = noise(a1, a2) + noise(b1, b2);
      const contrast = Math.abs(
        (phaseTotal(a1, "setup") +
          phaseTotal(a2, "setup") -
          phaseTotal(b1, "setup") -
          phaseTotal(b2, "setup")) /
          2
      );
      facts.baselineNoise = baselineNoise;
      facts.contrast = contrast;
      assert.ok(
        contrast <= baselineNoise,
        `importer-order contrast ${contrast} ms exceeds baseline noise ${baselineNoise} ms`
      );
    })
  );

  check(
    "a planted awaited dependency adds its witnessed cost to the same total boundaries",
    retaining("planted-contrast.json", (facts) => {
      const base = orderRuns[0];
      const repeat = orderRuns[1];
      if (!base || !repeat) throw new Error("Missing planted base");
      assert.equal(plantedRuns.length, 2);
      const baselineNoise = noise(base, repeat);
      const comparisons: Record<string, unknown>[] = [];
      const failed: string[] = [];
      facts.comparisons = comparisons;
      for (const head of plantedRuns) {
        assert.equal(head.code, 0, `${head.name} exit status`);
        const witnesses = head.events.filter((item) => item.name === "planted-await-750ms");
        assert.equal(witnesses.length, 2, `${head.name} has one planted await per process`);
        for (const event of witnesses) {
          assert.ok(milliseconds(event) >= 740, `${head.name} planted await lasted 740 ms`);
          containing(testSpans(head), event);
        }
        const added = witnesses.reduce((sum, item) => sum + milliseconds(item), 0);
        for (const baseline of [base, repeat]) {
          const contrast = phaseTotal(head, "setup") - phaseTotal(baseline, "setup");
          const passed = contrast > added - baselineNoise;
          comparisons.push({
            base: baseline.name,
            head: head.name,
            baseSetup: phaseTotal(baseline, "setup"),
            baseTeardown: phaseTotal(baseline, "teardown"),
            headSetup: phaseTotal(head, "setup"),
            headTeardown: phaseTotal(head, "teardown"),
            contrast,
            baselineNoise,
            added,
            passed,
          });
          if (!passed)
            failed.push(
              `${baseline.name} -> ${head.name}: ${contrast} <= ${added - baselineNoise}`
            );
        }
      }
      // Keep all four comparisons; an average must not hide any failing base/head pair.
      assert.equal(comparisons.length, 4);
      assert.deepEqual(failed, [], `failed planted comparisons: ${failed.join("; ")}`);
    })
  );

  check(
    "contrast invocations start fresh and preserve the runner-to-worker cache transfer",
    retaining("contrast-caches.json", (facts) => {
      const profiles = new Map<FixtureRun, Map<string, string[]>>();
      const recorded: Record<string, unknown>[] = [];
      facts.runs = recorded;
      for (const run of [...orderRuns, ...plantedRuns]) {
        const observed = block(run);
        const starts = eventsOf(observed, "process-start");
        const transfers = eventsOf(observed, "cache-transfer");
        const profile = new Map(
          eventsOf(observed, "load-end").map((item) => [
            `${item.role}:${item.url}`,
            item.cache.map((entry) => entry.state),
          ])
        );
        recorded.push({ run: run.name, starts, transfers, profile: [...profile] });
        const runners = starts.filter((item) => item.role === "runner");
        assert.equal(runners.length, 1, `${run.name} has one runner`);
        assert.deepEqual(runners[0]?.cacheEntries, [], `${run.name} starts from an empty cache`);
        const worker = starts.find((item) => item.role === "worker");
        assert.ok(
          worker?.cacheEntries.every((item) => item.valid),
          `${run.name} worker cache`
        );
        assert.ok(transfers.length > 0, `${run.name} transfers compiled entries`);
        for (const transfer of transfers)
          assert.ok(
            worker?.cacheEntries.some((item) => item.path === transfer.codePath),
            `${run.name} worker holds transferred ${transfer.codePath}`
          );
        profiles.set(run, profile);
      }
      for (const base of orderRuns.slice(0, 2))
        for (const head of plantedRuns)
          for (const [url, states] of profiles.get(base) ?? [])
            assert.deepEqual(
              profiles.get(head)?.get(url),
              states,
              `${base.name} and ${head.name} cache results for ${url}`
            );
    })
  );
} catch (error) {
  failure = error instanceof Error ? (error.stack ?? error.message) : String(error);
} finally {
  const passed =
    failure === undefined && checks.length === 3 && checks.every((item) => item.passed);
  writeFileSync(
    join(output, "verdict.json"),
    JSON.stringify(
      {
        passed,
        startedAt,
        finishedAt: new Date().toISOString(),
        failure,
        checks,
        runs: [...orderRuns, ...plantedRuns].map((run) => ({
          name: run.name,
          code: run.code,
          refusal: run.refusal,
          nodeVersions: [
            ...new Set(
              run.blocks.flatMap((item) => [
                item.nodeVersion,
                ...item.observations.map((observation) => observation.nodeVersion),
              ])
            ),
          ],
        })),
      },
      null,
      2
    )
  );
  console.log(`${passed ? "passed" : "FAILED"}: ${join(output, "verdict.json")}`);
  if (!passed) process.exitCode = 1;
}
