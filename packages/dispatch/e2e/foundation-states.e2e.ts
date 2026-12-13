/** @stack real Every declared header is driven on its seeded page; baseline mode reads the base build. */
import { readdirSync } from "node:fs";
import { resolve } from "node:path";
import { pathToFileURL } from "node:url";
import {
  baseRecordingProvenance,
  discoverHeaderCallers,
  HEADER_BASELINE_FILE,
  HeaderExecutionLedger,
  headerCallerKey,
  measureBaseScenario,
  measureBaseOriginalValue,
  OriginalValueExecutionLedger,
  readHeaderDeclarations,
  readMeasuredHeaderBaseline,
  type RecordedHeader,
  type RecordedOriginalValue,
  requireExactKeys,
  requireHeaderInventory,
  requireOriginalValueInventory,
  writeMeasuredBaseline,
} from "./foundation-state-baseline";
import {
  driveHeaderScenario,
  driveOriginalValueScenario,
  HEADER_WIDTHS,
  type HeaderScenario,
  type OriginalValueScenario,
} from "./foundation-state-driver";
import { nativeCases } from "./foundation-native";
import { expect, test } from "./test";

const slices = readdirSync(import.meta.dirname)
  .filter((file) => /^foundation-state-(?!baseline\.|driver\.).+\.ts$/u.test(file))
  .sort();
// Slice files are a runtime registry, so a separately added slice must join collection without a copied list.
const loadedSlices = await Promise.all(slices.map(async (file) => {
  const slice = (await import(pathToFileURL(resolve(import.meta.dirname, file)).href)) as {
    readonly scenarios: readonly HeaderScenario[];
    readonly originalValues?: readonly OriginalValueScenario[];
  };
  if (!Array.isArray(slice.scenarios) || slice.scenarios.length === 0) {
    throw new Error(`c-states: ${file} exports no seeded header scenarios`);
  }
  if (slice.originalValues !== undefined && !Array.isArray(slice.originalValues)) {
    throw new Error(`c-states: ${file} has invalid original-value scenarios`);
  }
  return slice;
}));
const scenarios = loadedSlices.flatMap((slice) => slice.scenarios);
const originalValues = loadedSlices.flatMap((slice) => slice.originalValues ?? []);
requireOriginalValueInventory(originalValues, scenarios);
if (scenarios.length === 0) throw new Error("c-states: seeded scenario list is empty");

const recording = process.env.DISPATCH_HEADER_RECORD_BASELINE;

if (recording !== undefined) {
  const provenance = baseRecordingProvenance();
  const callers = provenance.callers.map(headerCallerKey);
  const entries = new Map<string, RecordedHeader>();
  const valueEntries = new Map<string, RecordedOriginalValue>();
  for (const key of callers) {
    const matches = scenarios.filter((scenario) => (scenario.baseKeys ?? [scenario.key]).includes(key));
    const values = originalValues.filter((scenario) => scenario.key === key);
    if (matches.length + values.length !== 1)
      throw new Error(`Baseline ${key} idle 1440px: expected one seeded base executor, found ${matches.length + values.length}`);
    const value = values[0];
    if (value !== undefined) {
      for (const context of value.contexts) {
        for (const width of HEADER_WIDTHS) {
          // SLOW(>=2s): each original value is read in its actual merge-base host.
          test(`record merge-base original-value ${key} ${context} at ${width}px`, async ({ page }, testInfo) => {
            expect(testInfo.config.workers, "Base recording requires --workers=1").toBe(1);
            expect(testInfo.project.name, "Base recording requires --project=chromium").toBe("chromium");
            const measurement = await measureBaseOriginalValue(page, value, width, context);
            const id = `${key}@${context}`;
            const entry = valueEntries.get(id) ?? {
              classification: "original-value" as const,
              key, executor: value.key, context, measurements: [],
            };
            valueEntries.set(id, { ...entry, measurements: [...entry.measurements, measurement] });
            await testInfo.attach("merge-base-original-value", {
              body: JSON.stringify({ key, context, measurement }, null, 2),
              contentType: "application/json",
            });
            console.log(`c-states recorded original-value ${key} context=${context} width=${width}`);
          });
        }
      }
      continue;
    }
    const scenario = matches[0];
    if (scenario === undefined) throw new Error(`Baseline ${key}: missing executor`);
    for (const width of HEADER_WIDTHS) {
      // SLOW(>=2s): each row seeds and opens one legacy header on the actual merge-base build.
      test(`record merge-base ${key} at ${width}px`, async ({ page }, testInfo) => {
        expect(testInfo.config.workers, "Base recording requires --workers=1").toBe(1);
        expect(testInfo.project.name, "Base recording requires --project=chromium").toBe("chromium");
        const measurement = await measureBaseScenario(page, scenario, width, key);
        const entry = entries.get(key) ?? { classification: "header" as const, key, executor: scenario.key, measurements: [] };
        entries.set(key, { ...entry, measurements: [...entry.measurements, measurement] });
        await testInfo.attach("merge-base-header", {
          body: JSON.stringify({ key, measurement }, null, 2),
          contentType: "application/json",
        });
        console.log(`c-states recorded ${key} state=idle width=${width}`);
      });
    }
  }
  test.afterAll(() => {
    for (const entry of entries.values()) {
      requireExactKeys(
        entry.measurements.map((measurement) => String(measurement.width)),
        HEADER_WIDTHS.map(String),
        `Baseline ${entry.key} recorded widths`
      );
    }
    writeMeasuredBaseline(
      recording === "1" ? HEADER_BASELINE_FILE : resolve(recording),
      provenance,
      [...entries.values()],
      [...valueEntries.values()]
    );
    console.log(`c-states recorded baseline=[${[...entries.keys()].sort().join("; ")}]`);
  });
} else {
  const declared = readHeaderDeclarations();
  const discovered = discoverHeaderCallers();
  let ledger: HeaderExecutionLedger;
  let valueLedger: OriginalValueExecutionLedger;
  let coverageReported = false;
  test.beforeAll(() => {
    const baseline = readMeasuredHeaderBaseline();
    for (const entry of baseline.entries) {
      expect(
        scenarios.some((scenario) => scenario.key === entry.executor && (scenario.baseKeys ?? [scenario.key]).includes(entry.key)),
        `Baseline ${entry.key} idle 1440px: head seeded executor ${entry.executor} is missing`
      ).toBe(true);
    }
    ledger = new HeaderExecutionLedger(declared, baseline, scenarios);
    valueLedger = new OriginalValueExecutionLedger(baseline);
  });
  test("foundation header inventory matches the independent census", () => {
    requireHeaderInventory(declared, discovered, scenarios);
  });
  for (const scenario of scenarios) {
    for (const width of HEADER_WIDTHS) {
      for (const selected of nativeCases(scenario, width)) {
      for (const branch of scenario.completion?.mode === "removed" || scenario.completion?.mode === "transition" ? (["owned", "lost"] as const) : ([undefined] as const)) {
        // SLOW(>=2s): each branch needs the row fixture's clean database, not another seed in the preceding branch's database.
        test(`foundation header ${scenario.key} at ${width}px${selected === undefined ? "" : ` ${selected.id}`}${branch === "lost" ? " lost-ownership" : ""}`, async ({ page }, testInfo) => {
          test.setTimeout(90_000);
          expect(testInfo.config.workers, "Complete foundation evidence requires --workers=1").toBe(1);
          const observations: unknown[] = [];
          try {
            await driveHeaderScenario(page, scenario, width, async (execution) => {
              observations.push(execution);
              await ledger.observe(execution);
            }, branch, selected);
            ledger.finish(scenario.key, width, branch, selected?.id);
          } finally {
            await testInfo.attach("header-states", {
              body: JSON.stringify(observations, null, 2),
              contentType: "application/json",
            });
          }
        });
      }
      }
    }
  }
  for (const scenario of originalValues) {
    for (const context of scenario.contexts) {
      for (const width of HEADER_WIDTHS) {
        // SLOW(>=2s): a real claim is read, released/refused/retried and claimed again in its host.
        test(`foundation original-value ${scenario.key} ${context} at ${width}px`, async ({ page }, testInfo) => {
          test.setTimeout(90_000);
          const observations: unknown[] = [];
          await driveOriginalValueScenario(page, scenario, width, context, async (execution) => {
            observations.push(execution);
            await valueLedger.observe(execution);
          });
          valueLedger.finish(scenario.key, context, width);
          await testInfo.attach("original-value", {
            body: JSON.stringify(observations, null, 2),
            contentType: "application/json",
          });
        });
      }
    }
  }
  test("foundation header and original-value coverage is complete", () => {
    coverageReported = true;
    ledger.report();
    valueLedger.report();
  });
  test.afterAll(() => {
    if (ledger !== undefined && valueLedger !== undefined) {
      expect(coverageReported, "c-states: the complete coverage result must run; filtered rows cannot establish global coverage").toBe(true);
    }
  });
}
