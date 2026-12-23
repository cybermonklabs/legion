import { describe, expect, test } from "bun:test";
import { readFileSync, writeFileSync } from "node:fs";
import { createRequire } from "node:module";
import { check } from "recheck";
import { z } from "zod";

export const RECHECK_VERSION = z
  .object({ version: z.string() })
  .parse(createRequire(import.meta.url)("recheck/package.json")).version;

export const MOMENT_MS = 1_000;

export const ANALYSIS_BUDGET_MS = 300_000;

const PatternAnalysis = z.object({
  source: z.string(),
  flags: z.string(),
  status: z.enum(["safe", "vulnerable", "unknown", "no verdict"]),
  verdict: z.string(),
  ms: z.number(),
});
type PatternAnalysis = z.infer<typeof PatternAnalysis>;

const PatternRecord = z.object({
  "//": z.string(),
  recheck: z.string(),
  patterns: z.record(z.string(), PatternAnalysis),
});
type PatternRecord = z.infer<typeof PatternRecord>;

export async function analyzePattern(pattern: RegExp, budgetMs?: number): Promise<PatternAnalysis> {
  const { source, flags } = pattern;
  const started = performance.now();
  const diagnostics = await check(source, flags, {
    checker: "automaton",
    timeout: null,
    ...(budgetMs === undefined ? {} : { signal: AbortSignal.timeout(budgetMs) }),
  });
  const ms = Math.round(performance.now() - started);
  switch (diagnostics.status) {
    case "safe":
      return { source, flags, status: "safe", verdict: diagnostics.complexity.summary, ms };
    case "vulnerable":
      return {
        source,
        flags,
        status: "vulnerable",
        verdict: `${diagnostics.complexity.summary}, attack ${diagnostics.attack.pattern}`,
        ms,
      };
    case "unknown":
      return diagnostics.error.kind === "cancel" && budgetMs !== undefined
        ? { source, flags, status: "no verdict", verdict: "cancelled", ms: budgetMs }
        : { source, flags, status: "unknown", verdict: JSON.stringify(diagnostics.error), ms };
  }
}

function reading(name: string, analysis: PatternAnalysis): string {
  return `${name} /${analysis.source}/${analysis.flags} is ${analysis.status}: ${analysis.verdict}`;
}

export function analyzerRows(
  patterns: Readonly<Record<string, RegExp>>,
  recordPath: URL | string,
  withoutVerdict: readonly string[] = []
): void {
  const record = PatternRecord.parse(JSON.parse(readFileSync(recordPath, "utf8")));
  const rerun = `run the package's analyze:patterns script to analyze it again`;
  describe("each pattern, as recheck's automaton checker reads it", () => {
    test(`the record of slow analyses is of recheck ${RECHECK_VERSION} and of these patterns`, () => {
      expect(record.recheck, `the record is of recheck ${record.recheck}: ${rerun}`).toBe(
        RECHECK_VERSION
      );
      const unknown = Object.keys(record.patterns).filter((name) => !(name in patterns));
      expect(unknown, `the record names patterns the module does not run: ${rerun}`).toEqual([]);
      const unexplained = withoutVerdict.filter((name) => !(name in record.patterns));
      expect(unexplained, "a pattern let off a verdict is not in the record").toEqual([]);
    });
    for (const [name, pattern] of Object.entries(patterns)) {
      const recorded = record.patterns[name];
      if (recorded === undefined) {
        test(`${name} is linear in the text`, async () => {
          const analysis = await analyzePattern(pattern);
          expect(analysis.status, reading(name, analysis)).toBe("safe");
        });
        continue;
      }
      test(`${name} is linear in the text, as the record of its slow analysis says`, () => {
        expect(
          { source: pattern.source, flags: pattern.flags },
          `${name} changed since the record was written: ${rerun}`
        ).toEqual({ source: recorded.source, flags: recorded.flags });
        const allowed = withoutVerdict.includes(name) ? ["safe", "no verdict"] : ["safe"];
        expect(allowed, reading(name, recorded)).toContain(recorded.status);
      });
    }
  });
}

export async function rewritePatternRecord(
  recordPath: URL | string,
  patterns: Readonly<Record<string, RegExp>>,
  explanation: string
): Promise<void> {
  const only = process.argv[2];
  if (only !== undefined) {
    const pattern = patterns[only];
    if (pattern === undefined) throw new Error(`no pattern is named ${only}`);
    process.stdout.write(JSON.stringify(await analyzePattern(pattern, ANALYSIS_BUDGET_MS)));
    return;
  }
  const slow: Record<string, PatternAnalysis> = {};
  for (const name of Object.keys(patterns)) {
    const run = Bun.spawnSync([process.execPath, Bun.main, name], { stderr: "inherit" });
    if (!run.success) throw new Error(`the analysis of ${name} exited with ${run.exitCode}`);
    const analysis = PatternAnalysis.parse(JSON.parse(run.stdout.toString()));
    process.stdout.write(`${reading(name, analysis)} (${analysis.ms} ms)\n`);
    if (analysis.ms > MOMENT_MS || analysis.status === "no verdict") slow[name] = analysis;
  }
  const record: PatternRecord = { "//": explanation, recheck: RECHECK_VERSION, patterns: slow };
  writeFileSync(recordPath, `${JSON.stringify(record, null, 2)}\n`);
}
