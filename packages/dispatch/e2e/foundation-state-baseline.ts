import { execFileSync } from "node:child_process";
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { expect, type Page } from "@playwright/test";
import {
  assertDriverRemovedExecution,
  assertOriginalValueReading,
  HEADER_WIDTHS,
  type HeaderExecution,
  type HeaderReading,
  type HeaderScenario,
  type HeaderState,
  type MountedHeaderExecution,
  type OriginalValueExecution,
  type OriginalValueReading,
  type OriginalValueScenario,
  readOriginalValueSurface,
  readHeaderSurface,
} from "./foundation-state-driver";
import { distCommit } from "./two-builds-pair";
import { assertPublishedCompletionRecord, type CompletionBranch, completionProvenance } from "./foundation-completion";
import { COMPLETION_ANCHORS } from "./foundation-completion-data";
import { assertDriverNativeExecution, nativeCases, type NativeExecution } from "./foundation-native";

export const HEADER_MERGE_BASE = "5db63392d6bc885353cf42b1ee9e8aabbc9b494f";
export const HEADER_BASELINE_FILE = resolve(import.meta.dirname, "header-baseline.json");

const BASE_HEADER_EXCLUSIONS: Readonly<Record<string, string>> = {
  "features/refs/PostMarks.tsx::DeletedBody": "Inline deleted-post body replacement, not a header",
};

export const ORIGINAL_VALUE_DECLARATIONS = [{
  key: "features/issue/ClaimChip.tsx::ClaimChip",
  contexts: ["issue-state", "details", "issues-table", "claimed-board"],
}] as const;

export interface HeaderCaller {
  readonly file: string;
  readonly component: string;
}

export interface DeclaredHeader extends HeaderCaller {
  readonly states: readonly string[];
  readonly places: readonly string[];
}

export interface BaselineMeasurement {
  readonly width: number;
  readonly reading: HeaderReading;
  readonly aliases: Readonly<Record<string, string>>;
}

export interface RecordedHeader {
  readonly key: string;
  readonly classification: "header";
  readonly executor: string;
  readonly measurements: readonly BaselineMeasurement[];
}

export interface OriginalValueMeasurement {
  readonly width: number;
  readonly reading: OriginalValueReading;
  readonly aliases: Readonly<Record<string, string>>;
}

export interface RecordedOriginalValue {
  readonly classification: "original-value";
  readonly key: string;
  readonly executor: string;
  readonly context: string;
  readonly measurements: readonly OriginalValueMeasurement[];
}

export interface RecordedHeaderBaseline {
  readonly version: 3;
  readonly mergeBase: string;
  readonly sourceCommit: string;
  readonly webCommit: string;
  readonly recorderCommit: string;
  readonly discovered: readonly string[];
  readonly entries: readonly RecordedHeader[];
  readonly originalValues: readonly RecordedOriginalValue[];
}

export function headerCallerKey(caller: HeaderCaller): string {
  const path = caller.file.replaceAll("\\", "/");
  const marker = "packages/dispatch/web/src/";
  const index = path.indexOf(marker);
  return `${index < 0 ? path : path.slice(index + marker.length)}::${caller.component}`;
}

export function readHeaderDeclarations(): readonly DeclaredHeader[] {
  return JSON.parse(
    execFileSync(
      "bun",
      [
        "-e",
        'import { designApp } from "./web/scripts/design-app"; console.log(JSON.stringify(designApp.headerCards));',
      ],
      { cwd: resolve(import.meta.dirname, ".."), encoding: "utf8" }
    )
  ) as DeclaredHeader[];
}

export function discoverHeaderCallers(repo?: string): readonly HeaderCaller[] {
  const scratch = mkdtempSync(join(tmpdir(), "foundation-state-census-"));
  const output = join(scratch, "census.json");
  try {
    try {
      execFileSync(
        "bun",
        [
          "web/scripts/census-ui.ts",
          ...(repo === undefined ? [] : ["--repo", repo]),
          "--json",
          output,
        ],
        {
          cwd: resolve(import.meta.dirname, ".."),
          stdio: "pipe",
        }
      );
    } catch (error) {
      // Legacy controls are census violations; its inventory is still the discovery input.
      if ((error as NodeJS.ErrnoException).code === "ENOENT") throw error;
    }
    const parsed = JSON.parse(readFileSync(output, "utf8")) as { headerComponents: HeaderCaller[] };
    expect(
      Array.isArray(parsed.headerComponents),
      "c-states: census must return headerComponents"
    ).toBe(true);
    expect(
      parsed.headerComponents.length,
      `c-states: ${repo ?? "head"} census header inventory is empty`
    ).toBeGreaterThan(0);
    return parsed.headerComponents;
  } finally {
    rmSync(scratch, { recursive: true, force: true });
  }
}

export function requireExactKeys(
  actual: readonly string[],
  expected: readonly string[],
  label: string
): void {
  expect(new Set(actual).size, `${label}: duplicate keys`).toBe(actual.length);
  expect(new Set(expected).size, `${label}: duplicate expected keys`).toBe(expected.length);
  const have = new Set(actual);
  const need = new Set(expected);
  const missing = expected.filter((key) => !have.has(key));
  const stale = actual.filter((key) => !need.has(key));
  expect(
    { missing, stale },
    `${label}: missing [${missing.join(", ")}]; stale [${stale.join(", ")}]`
  ).toEqual({ missing: [], stale: [] });
}

export function requireHeaderInventory(
  declared: readonly DeclaredHeader[],
  discovered: readonly HeaderCaller[],
  scenarios: readonly HeaderScenario[]
): void {
  expect(declared.length, "c-states: DesignApp.headerCards is empty").toBeGreaterThan(0);
  expect(discovered.length, "c-states: census headerComponents is empty").toBeGreaterThan(0);
  expect(scenarios.length, "c-states: seeded scenario list is empty").toBeGreaterThan(0);
  for (const declaration of declared) {
    const key = headerCallerKey(declaration);
    expect(declaration.states?.length, `${key}: declares no states`).toBeGreaterThan(0);
    if (!scenarios.some((scenario) => scenario.key === key))
      throw new Error(
        `${key} state=${declaration.states[0]} width=${HEADER_WIDTHS[0]}: no seeded scenario`
      );
  }
  requireExactKeys(
    declared.map(headerCallerKey),
    discovered.map(headerCallerKey),
    "DesignApp.headerCards versus independent census"
  );
  requireExactKeys(
    scenarios.map((scenario) => scenario.key),
    declared.map(headerCallerKey),
    "seeded executors versus DesignApp.headerCards"
  );
  const writers = declared.filter((caller) => caller.states.includes("pending")).map(headerCallerKey);
  requireExactKeys(
    scenarios.filter((scenario) => scenario.completion !== undefined).map((scenario) => scenario.key),
    writers,
    "every writer's explicit completion declaration"
  );
  requireExactKeys(Object.keys(COMPLETION_ANCHORS), writers, "independent merge-base completion anchor inventory");
}

export function requireOriginalValueInventory(
  scenarios: readonly OriginalValueScenario[],
  headers: readonly HeaderScenario[]
): void {
  requireExactKeys(scenarios.map((scenario) => scenario.key),
    ORIGINAL_VALUE_DECLARATIONS.map((entry) => entry.key), "registered original-value executors");
  for (const declaration of ORIGINAL_VALUE_DECLARATIONS) {
    const scenario = scenarios.find((candidate) => candidate.key === declaration.key);
    if (scenario === undefined) throw new Error(`No original-value executor for ${declaration.key}`);
    requireExactKeys(scenario.contexts, declaration.contexts, `${scenario.key} original-value contexts`);
    expect(headers.some((header) => header.key === scenario.key),
      `${scenario.key}: original value is not a header executor`).toBe(false);
  }
}

function validateOriginalValues(baseline: RecordedHeaderBaseline): void {
  const expected = ORIGINAL_VALUE_DECLARATIONS.flatMap((entry) =>
    entry.contexts.map((context) => `${entry.key}@${context}`));
  requireExactKeys(baseline.originalValues.map((entry) => `${entry.key}@${entry.context}`),
    expected, "original-value baseline contexts");
  const sources = [...new Set(baseline.originalValues.map((entry) => entry.key))];
  requireExactKeys([...baseline.entries.map((entry) => entry.key), ...sources],
    baseline.discovered, "classified baseline versus merge-base census");
  for (const entry of baseline.originalValues) {
    expect(entry.classification, `${entry.key}: value record classification`).toBe("original-value");
    expect(entry.executor, `${entry.key}: original source mapping`).toBe(entry.key);
    requireExactKeys(entry.measurements.map((measurement) => String(measurement.width)),
      HEADER_WIDTHS.map(String), `${entry.key} ${entry.context} original-value widths`);
    for (const { width, reading } of entry.measurements) {
      const label = `${entry.key} ${entry.context} ${width}px original-value baseline`;
      expect(reading.classification, `${label}: reading classification`).toBe("original-value");
      expect(reading.sourceKey, `${label}: source provenance`).toBe(entry.key);
      expect(reading.context, `${label}: context provenance`).toBe(entry.context);
      expect(reading.width, `${label}: width provenance`).toBe(width);
      expect(reading.rootTag, `${label}: actual native claim span`).toBe("span");
      expect(reading.fields.length, `${label}: fields present`).toBeGreaterThan(0);
      requireExactKeys(reading.fields.map((field) => field.id),
        entry.measurements[0]?.reading.fields.map((field) => field.id) ?? [],
        `${label}: fields at every width`);
      for (const box of [reading.root, ...reading.fields.map((field) => field.box)]) {
        for (const dimension of ["x", "y", "width", "height"] as const) {
          expect(Number.isFinite(box[dimension]), `${label}: finite ${dimension}`).toBe(true);
        }
        expect(box.width, `${label}: positive width`).toBeGreaterThan(0);
        expect(box.height, `${label}: positive height`).toBeGreaterThan(0);
      }
    }
  }
}

export function readMeasuredHeaderBaseline(): RecordedHeaderBaseline {
  const baseline = JSON.parse(readFileSync(HEADER_BASELINE_FILE, "utf8")) as RecordedHeaderBaseline;
  expect(HEADER_MERGE_BASE, "header-baseline.json: actual merge base of tested head and approved base").toBe(completionProvenance().mergeBase);
  expect(
    baseline.version,
    "header-baseline.json: measured merge-base record version (run the base recorder)"
  ).toBe(3);
  expect(baseline.mergeBase, "header-baseline.json: approved merge base").toBe(HEADER_MERGE_BASE);
  expect(baseline.sourceCommit, "header-baseline.json: actual source commit").toBe(
    HEADER_MERGE_BASE
  );
  expect(baseline.webCommit, "header-baseline.json: actual built web commit").toBe(
    HEADER_MERGE_BASE
  );
  expect(baseline.recorderCommit, "header-baseline.json: recorder provenance").toMatch(
    /^[0-9a-f]{40}$/u
  );
  expect(
    baseline.discovered?.length,
    "header-baseline.json: independently discovered base callers"
  ).toBeGreaterThan(0);
  expect(Array.isArray(baseline.originalValues), "classified original-value measurements").toBe(true);
  validateOriginalValues(baseline);
  for (const entry of baseline.entries) {
    expect(entry.classification, `${entry.key}: header record classification`).toBe("header");
    requireExactKeys(
      entry.measurements.map((measurement) => String(measurement.width)),
      HEADER_WIDTHS.map(String),
      `Baseline ${entry.key} widths`
    );
    for (const measurement of entry.measurements) {
      expect(
        measurement.reading.viewportWidth,
        `Baseline ${entry.key} ${measurement.width}px: actual browser viewport`
      ).toBe(measurement.width);
      expect(
        measurement.reading.fields.length,
        `Baseline ${entry.key} idle ${measurement.width}px: fields are empty`
      ).toBeGreaterThan(0);
    }
  }
  return baseline;
}

function normalized(words: string, aliases: Readonly<Record<string, string>>): string {
  let value = words;
  for (const [original, token] of Object.entries(aliases).sort(
    ([left], [right]) => right.length - left.length
  )) {
    if (original === "" || token === "")
      throw new Error("Baseline aliases must have non-empty values");
    value = value.replaceAll(original, token);
  }
  return value.replace(/\s+/gu, " ").trim();
}

export function compareMeasuredHeader(entry: RecordedHeader, execution: MountedHeaderExecution): void {
  const label = `${entry.key} idle ${execution.width}px baseline`;
  const measured = entry.measurements.find((measurement) => measurement.width === execution.width);
  if (measured === undefined) throw new Error(`${label}: missing merge-base width`);
  const before = measured.reading.fields;
  const after = execution.reading.fields;
  for (const field of before) {
    expect(
      after.some((replacement) => replacement.id === field.id),
      `${label}: missing field ${field.id} in ${field.place}`
    ).toBe(true);
  }
  for (const field of before) {
    const replacement = after.find((candidate) => candidate.id === field.id);
    if (replacement === undefined) throw new Error(`${label}: missing field ${field.id}`);
    expect(replacement.place, `${label}: field ${field.id} belongs in ${field.place}`).toBe(
      field.place
    );
    expect(
      normalized(replacement.words, execution.aliases),
      `${label}: field ${field.id} (${field.place}) changed words; merge-base words ${JSON.stringify(field.words)}`
    ).toBe(normalized(field.words, measured.aliases));
    if (field.datetime !== null) {
      expect(replacement.datetime, `${label}: field ${field.id} lost its datetime`).not.toBeNull();
      expect(
        normalized(replacement.datetime ?? "", execution.aliases),
        `${label}: field ${field.id} changed its time`
      ).toBe(normalized(field.datetime, measured.aliases));
    }
  }
  const places = new Set(before.map((field) => field.place));
  for (const place of places) {
    const expected = before.filter((field) => field.place === place).map((field) => field.id);
    const actual = after
      .filter((field) => field.place === place && expected.includes(field.id))
      .map((field) => field.id);
    expect(actual, `${label}: fields inside ${place} changed merge-base order`).toEqual(expected);
  }
}

export function compareOriginalValue(
  entry: RecordedOriginalValue,
  execution: OriginalValueExecution
): void {
  const label = `${execution.key} ${execution.context} ${execution.width}px original-value`;
  assertOriginalValueReading(execution.reading);
  expect(execution.classification, `${label}: execution classification`).toBe("original-value");
  expect(execution.reading.classification, `${label}: reading classification`).toBe("original-value");
  expect(execution.reading.sourceKey, `${label}: source provenance`).toBe(entry.key);
  expect(execution.key, `${label}: executor provenance`).toBe(entry.executor);
  expect(execution.context, `${label}: context provenance`).toBe(entry.context);
  expect(execution.reading.context, `${label}: reading context`).toBe(entry.context);
  expect(execution.reading.width, `${label}: reading width`).toBe(execution.width);
  const measured = entry.measurements.find((item) => item.width === execution.width);
  if (measured === undefined) throw new Error(`${label}: missing original merge-base reading`);
  expect(execution.reading.rootTag, `${label}: original native root`).toBe(measured.reading.rootTag);
  expect(execution.reading.fields.map((field) => field.id),
    `${label}: complete original native field order`).toEqual(measured.reading.fields.map((field) => field.id));
  for (const before of measured.reading.fields) {
    const after = execution.reading.fields.find((field) => field.id === before.id);
    if (after === undefined) throw new Error(`${label}: missing original field ${before.id}`);
    for (const part of ["words", "tag", "role", "ariaLabel", "datetime"] as const) {
      const original = before[part];
      const actual = after[part];
      expect(actual === null ? null : normalized(actual, execution.aliases),
        `${label}: ${before.id} preserves ${part}`).toBe(
          original === null ? null : normalized(original, measured.aliases));
    }
  }
}

export class OriginalValueExecutionLedger {
  private readonly executions = new Set<string>();

  constructor(private readonly baseline: RecordedHeaderBaseline) {}

  async observe(execution: OriginalValueExecution): Promise<void> {
    const label = `${execution.key}@${execution.context}:${execution.width}`;
    const declaration = ORIGINAL_VALUE_DECLARATIONS.find((entry) => entry.key === execution.key);
    if (declaration === undefined || !declaration.contexts.some((context) => context === execution.context)) {
      throw new Error(`Undeclared original-value observation ${label}`);
    }
    expect(HEADER_WIDTHS.some((width) => width === execution.width),
      `${label}: declared width`).toBe(true);
    if (this.executions.has(label)) throw new Error(`Duplicate original-value observation ${label}`);
    const entry = this.baseline.originalValues.find((item) =>
      item.key === execution.key && item.context === execution.context);
    if (entry === undefined) throw new Error(`Missing original-value base mapping ${label}`);
    compareOriginalValue(entry, execution);
    this.executions.add(label);
    console.log(`c-states original-value ${execution.key} context=${execution.context} width=${execution.width} fields=${execution.reading.fields.map((field) => field.id).join(",")}`);
  }

  finish(key: string, context: string, width: number): void {
    expect(this.executions.has(`${key}@${context}:${width}`),
      `${key} ${context} ${width}px: no original-value observation`).toBe(true);
  }

  report(): void {
    requireExactKeys([...this.executions], ORIGINAL_VALUE_DECLARATIONS.flatMap((entry) =>
      entry.contexts.flatMap((context) => HEADER_WIDTHS.map((width) => `${entry.key}@${context}:${width}`))),
      "complete original-value observations");
    console.log(`c-states original-values=[${[...this.executions].sort().join("; ")}]`);
  }
}

export class HeaderExecutionLedger {
  private readonly executions = new Map<string, HeaderExecution>();
  private readonly nativeExecutions = new Map<string, NativeExecution>();

  constructor(
    private readonly declared: readonly DeclaredHeader[],
    private readonly baseline: RecordedHeaderBaseline,
    private readonly scenarios: readonly HeaderScenario[]
  ) {}

  private slot(key: string, width: number, state: string, branch?: CompletionBranch, variant?: string): string {
    return `${key}@${width}:${branch === undefined ? "" : `${branch}:`}${variant === undefined ? state : `variant:${variant}`}`;
  }

  async observe(execution: HeaderExecution): Promise<void> {
    if (execution.completion === "transition") {
      this.observeNative(execution);
      return;
    }
    const declaration = this.declared.find((caller) => headerCallerKey(caller) === execution.key);
    const scenario = this.scenarios.find((candidate) => candidate.key === execution.key);
    if (declaration === undefined || scenario === undefined) {
      throw new Error(`c-states: undeclared observation ${execution.key}`);
    }
    expect(HEADER_WIDTHS.some((width) => width === execution.width), `${execution.key}: declared width`).toBe(true);
    expect(declaration.states, `${execution.key}: declared observed state`).toContain(execution.state);
    expect(execution.completionRecord === undefined, `${execution.key}: completion record accompanies every writer observation`).toBe(scenario.completion === undefined);
    if (execution.completionRecord !== undefined) {
      assertPublishedCompletionRecord(execution.completionRecord);
      expect(execution.completionRecord.caller, `${execution.key}: completion-record caller consistency`).toBe(execution.key);
      expect(execution.completionRecord.declared, `${execution.key}: completion declaration consistency`).toEqual(scenario.completion);
    }
    if (scenario.completion?.mode === "removed") {
      expect(["owned", "lost"], `${execution.key}: independently driven completion branch`).toContain(execution.branch);
    } else {
      expect(execution.branch, `${execution.key}: mounted callers have no removal branch`).toBeUndefined();
    }
    const variant = execution.completion === "mounted" ? execution.variant : undefined;
    const key = this.slot(execution.key, execution.width, execution.state, execution.branch, variant);
    if (this.executions.has(key)) throw new Error(`c-states: duplicate observation ${key}`);
    if (execution.completion === "mounted") {
      expect(execution.reading.viewportWidth, `${key}: actual browser viewport`).toBe(execution.width);
    }
    if (variant !== undefined && execution.completion === "mounted") {
      expect(scenario.variantIds ?? [], `${key}: declared real variant`).toContain(variant);
      expect(execution.state, `${key}: variant is an independent idle reading`).toBe("idle");
      expect(execution.lifecycle, `${key}: variant is not a terminal completion`).toBe("mounted");
      expect(execution.reading.headerless, `${key}: actual content/header ownership matches declared places`).toBe(declaration.places.length === 0);
      this.executions.set(key, execution);
      console.log(`c-states variant ${key} fields=${execution.reading.fields.map((field) => `${field.place}/${field.id}`).join(",")}`);
      return;
    }
    if (execution.completion === "removed") {
      assertDriverRemovedExecution(execution);
      expect(scenario.completion?.mode, `${key}: removed observation matches declared mode`).toBe("removed");
      expect(declaration.states, `${key}: declared terminal state`).toContain("done");
      for (const state of ["idle", "pending", "failed"] as const) {
        const before = this.executions.get(this.slot(execution.key, execution.width, state, execution.branch));
        expect(before?.completion, `${key}: ${state} was measured in this branch while mounted`).toBe("mounted");
        if (before?.completion !== "mounted") throw new Error(`${key}: missing mounted ${state}`);
        expect(before.lifecycle, `${key}: removed lifecycle declared before ${state}`).toBe("removed");
        expect(before.completionRecord, `${key}: immutable completion record does not change`).toEqual(execution.completionRecord);
      }
      this.executions.set(key, execution);
      console.log(`c-states executed ${key} completion=removed candidate-receipt=${JSON.stringify(execution.receipt)}`);
      return;
    }
    expect(execution.lifecycle, `${key}: observed lifecycle matches its declaration`).toBe(scenario.completion?.mode ?? "mounted");
    const idle = this.executions.get(this.slot(execution.key, execution.width, "idle", execution.branch));
    if (execution.state !== "idle") {
      if (idle?.completion !== "mounted") throw new Error(`${key}: missing initial header reading`);
      expect(execution.lifecycle, `${key}: declared lifecycle does not change`).toBe(idle.lifecycle);
    }
    if (execution.state === "done") {
      expect(execution.lifecycle, `${key}: a removed lifecycle requires its driver receipt`).toBe("mounted");
    }
    expect(execution.reading.headerless, `${key}: actual content/header ownership matches declared places`).toBe(declaration.places.length === 0);
    this.executions.set(key, execution);
    console.log(`c-states executed ${key} fields=${execution.reading.fields.map((field) => `${field.place}/${field.id}`).join(",")}`);
    if (execution.state !== "idle") return;
    if (execution.completionRecord !== undefined) {
      console.log(`c-states completion ${key} candidate-record=${JSON.stringify(execution.completionRecord)}`);
    }
    for (const entry of this.baseline.entries.filter((candidate) => candidate.executor === execution.key)) {
      compareMeasuredHeader(entry, execution);
      console.log(`c-states baseline ${entry.key} executor=${execution.key} state=idle width=${execution.width} branch=${execution.branch ?? "mounted"}`);
    }
  }

  private observeNative(execution: NativeExecution): void {
    const scenario = this.scenarios.find((candidate) => candidate.key === execution.key);
    const declaration = this.declared.find((caller) => headerCallerKey(caller) === execution.key);
    if (scenario === undefined || declaration === undefined)
      throw new Error(`c-states: undeclared observation ${execution.key}`);
    const selected = nativeCases(scenario, execution.width).find((entry) => entry?.id === execution.caseId);
    if (selected === undefined) throw new Error(`${execution.key}: no explicitly applicable native case ${execution.caseId}`);
    expect(declaration.states, `${execution.key}: declared observed state`).toContain(execution.state);
    expect(["owned", "lost"], `${execution.key}: independently driven native branch`).toContain(execution.branch);
    expect(execution.completionRecord.declared, `${execution.key}: exact tuple declaration consistency`).toEqual(selected.completion);
    assertDriverNativeExecution(execution);
    const key = `${execution.key}@${execution.width}:${execution.caseId}:${execution.branch}:${execution.variant === undefined ? execution.checkpoint : `variant:${execution.variant}`}`;
    if (this.nativeExecutions.has(key)) throw new Error(`c-states: duplicate observation ${key}`);
    if (execution.observation === "extant" || execution.observation === "variant") {
      expect(execution.reading.viewportWidth, `${key}: actual browser viewport`).toBe(execution.width);
      expect(execution.reading.headerless, `${key}: actual header ownership`).toBe(declaration.places.length === 0);
      if (execution.observation === "variant") {
        expect(scenario.variantIds ?? [], `${key}: declared real variant`).toContain(execution.variant);
        expect(execution.checkpoint, `${key}: variants are independent idle readings`).toBe("idle");
      }
      if (execution.variant === undefined && execution.checkpoint === "idle") {
        for (const entry of this.baseline.entries.filter((candidate) => candidate.executor === execution.key))
          compareMeasuredHeader(entry, {
            completion: "mounted", lifecycle: "mounted", key: execution.key, width: execution.width,
            state: "idle", reading: execution.reading, aliases: execution.aliases,
          });
      }
    }
    this.nativeExecutions.set(key, execution);
    console.log(`c-states candidate-native ${key} observation=${execution.observation} evidence=${JSON.stringify(execution)}`);
  }

  private finishNative(key: string, width: number, branch: CompletionBranch, caseId: string): void {
    const scenario = this.scenarios.find((candidate) => candidate.key === key);
    const declaration = this.declared.find((caller) => headerCallerKey(caller) === key);
    if (scenario === undefined || declaration === undefined) throw new Error(`c-states: undeclared observation ${key}`);
    const prefix = `${key}@${width}:${caseId}:${branch}:`;
    for (const checkpoint of ["idle", "pending", "failed", "rollback", "retry", "done"]) {
      expect(this.nativeExecutions.has(`${prefix}${checkpoint}`),
        `${prefix}${checkpoint}: no executed real-page source-bound observation`).toBe(true);
    }
    for (const variant of scenario.variantIds ?? [])
      expect(this.nativeExecutions.has(`${prefix}variant:${variant}`), `${prefix}${variant}: missing independent real variant`).toBe(true);
    const observations = [...this.nativeExecutions.entries()].filter(([id]) => id.startsWith(prefix)).map(([, execution]) => execution);
    for (const state of declaration.states)
      expect(observations.some((execution) => execution.state === state && execution.variant === undefined),
        `${prefix}${state}: missing declared state`).toBe(true);
    const places = new Set(observations.flatMap((execution) =>
      execution.observation === "extant" || execution.observation === "variant" ? execution.reading.fields.flatMap((field) => field.place === "content" ? [] : [field.place]) : []
    ));
    requireExactKeys([...places], declaration.places, `${prefix}: actual fields cover every declared place`);
  }

  finish(key: string, width: number, branch?: CompletionBranch, caseId?: string): void {
    const declaration = this.declared.find((caller) => headerCallerKey(caller) === key);
    const scenario = this.scenarios.find((candidate) => candidate.key === key);
    if (declaration === undefined || scenario === undefined) throw new Error(`c-states: undeclared observation ${key}`);
    if (scenario.completion?.mode === "transition") {
      if (caseId === undefined || branch === undefined) throw new Error(`${key}: native coverage requires its own case and branch`);
      this.finishNative(key, width, branch, caseId);
      return;
    }
    const completionBranch = scenario.completion?.mode === "removed" ? branch ?? "owned" : undefined;
    for (const state of declaration.states) {
      expect(this.executions.has(this.slot(key, width, state, completionBranch)),
        `${key} state=${state} width=${width} branch=${completionBranch ?? "mounted"}: no executed real-page seeded observation`).toBe(true);
    }
    for (const variant of scenario.variantIds ?? []) {
      expect(this.executions.has(this.slot(key, width, "idle", completionBranch, variant)),
        `${key} variant=${variant} width=${width} branch=${completionBranch ?? "mounted"}: no executed real-page seeded observation`).toBe(true);
    }
    const places = new Set([...this.executions.values()].flatMap((execution) =>
      execution.key === key && execution.width === width && execution.branch === completionBranch && execution.completion === "mounted"
        ? execution.reading.fields.flatMap((field) => field.place === "content" ? [] : [field.place])
        : []
    ));
    requireExactKeys([...places], declaration.places, `${key} ${width}px ${completionBranch ?? "mounted"}: independently measured fields cover the declared places`);
    for (const entry of this.baseline.entries.filter((candidate) => candidate.executor === key)) {
      expect(this.executions.has(this.slot(key, width, "idle", completionBranch)), `Baseline ${entry.key} idle ${width}px: no head seeded card`).toBe(true);
    }
  }

  report(): void {
    for (const declaration of this.declared) {
      const key = headerCallerKey(declaration);
      const scenario = this.scenarios.find((candidate) => candidate.key === key);
      for (const width of HEADER_WIDTHS) {
        if (scenario?.completion?.mode === "transition") {
          for (const selected of nativeCases(scenario, width)) {
            if (selected === undefined) throw new Error(`${key}: missing native coverage case`);
            this.finishNative(key, width, "owned", selected.id);
            this.finishNative(key, width, "lost", selected.id);
          }
          continue;
        }
        if (scenario?.completion?.mode === "removed") {
          this.finish(key, width, "owned");
          this.finish(key, width, "lost");
        } else this.finish(key, width);
      }
    }
    const driven = [...this.executions.keys()].sort();
    const baseline = this.baseline.entries.flatMap((entry) =>
      HEADER_WIDTHS.filter((width) => [...this.executions.values()].some((execution) =>
        execution.key === entry.executor && execution.width === width && execution.state === "idle" &&
        execution.completion === "mounted" && execution.variant === undefined
      )).map((width) => `${entry.key}@${width}`)
    );
    console.log(`c-states declared=${this.declared.length} driven=[${driven.join("; ")}] baseline=[${baseline.join("; ")}]`);
  }
}

export function baseRecordingProvenance(): {
  sourceCommit: string;
  webCommit: string;
  recorderCommit: string;
  callers: readonly HeaderCaller[];
} {
  const repo = process.env.DISPATCH_HEADER_BASE_REPO;
  const dist = process.env.DISPATCH_E2E_SERVER_WEB_DIST;
  if (!repo || !dist)
    throw new Error(
      "Base recording requires DISPATCH_HEADER_BASE_REPO and DISPATCH_E2E_SERVER_WEB_DIST"
    );
  const sourceCommit = execFileSync("git", ["rev-parse", "HEAD"], {
    cwd: repo,
    encoding: "utf8",
  }).trim();
  expect(sourceCommit, "Base recorder source checkout commit").toBe(HEADER_MERGE_BASE);
  expect(sourceCommit, "Base recorder actual tested-head/approved-base merge base").toBe(completionProvenance().mergeBase);
  const webCommit = distCommit(dist);
  expect(webCommit, "Base recorder web dist COMMIT provenance").toBe(HEADER_MERGE_BASE);
  const recorderCommit = execFileSync("git", ["rev-parse", "HEAD"], {
    cwd: resolve(import.meta.dirname, "../../.."),
    encoding: "utf8",
  }).trim();
  return {
    sourceCommit,
    webCommit: webCommit as string,
    recorderCommit,
    callers: discoverHeaderCallers(repo).filter(
      (caller) => !Object.hasOwn(BASE_HEADER_EXCLUSIONS, headerCallerKey(caller))
    ),
  };
}

export async function measureBaseScenario(
  page: Page,
  scenario: HeaderScenario,
  width: number,
  baseKey = scenario.key
): Promise<BaselineMeasurement> {
  await page.setViewportSize({ width, height: 900 });
  const mounted = await scenario.mount(page, width, "base");
  const surface = mounted.baseSurfaces?.[baseKey] ?? mounted.base;
  if (surface === undefined)
    throw new Error(`${baseKey} idle ${width}px: no real merge-base header locator`);
  const reading = await readHeaderSurface(surface, `${baseKey} idle ${width}px merge-base`, "base");
  return { width, reading, aliases: mounted.aliases ?? {} };
}

export async function measureBaseOriginalValue(
  page: Page,
  scenario: OriginalValueScenario,
  width: number,
  context: string
): Promise<OriginalValueMeasurement> {
  await page.setViewportSize({ width, height: 900 });
  const mounted = await scenario.mount(page, width, "base", context);
  const reading = await readOriginalValueSurface(mounted, scenario.key, context, width);
  return { width, reading, aliases: mounted.aliases ?? {} };
}

export function writeMeasuredBaseline(
  output: string,
  provenance: ReturnType<typeof baseRecordingProvenance>,
  entries: readonly RecordedHeader[],
  originalValues: readonly RecordedOriginalValue[]
): void {
  const discovered = provenance.callers.map(headerCallerKey).sort();
  for (const entry of originalValues) {
    for (const measurement of entry.measurements) assertOriginalValueReading(measurement.reading);
  }
  for (const entry of entries) {
    expect(entry.classification, `${entry.key}: recorded header classification`).toBe("header");
    requireExactKeys(entry.measurements.map((measurement) => String(measurement.width)),
      HEADER_WIDTHS.map(String), `${entry.key}: recorded header widths`);
  }
  requireExactKeys(
    [...entries.map((entry) => entry.key), ...new Set(originalValues.map((entry) => entry.key))],
    discovered,
    "base recording measured caller inventory"
  );
  const record: RecordedHeaderBaseline = {
    version: 3,
    mergeBase: HEADER_MERGE_BASE,
    sourceCommit: provenance.sourceCommit,
    webCommit: provenance.webCommit,
    recorderCommit: provenance.recorderCommit,
    discovered,
    entries: [...entries].sort((left, right) => left.key.localeCompare(right.key)),
    originalValues: [...originalValues].sort((left, right) =>
      `${left.key}@${left.context}`.localeCompare(`${right.key}@${right.context}`)),
  };
  validateOriginalValues(record);
  writeFileSync(output, `${JSON.stringify(record, null, 2)}\n`);
}
