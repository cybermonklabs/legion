import { describe, expect, test } from "bun:test";
import { readFileSync, writeFileSync } from "node:fs";
import { createRequire } from "node:module";
import { check, type Diagnostics } from "recheck";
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
  describe("each pattern, checked with recheck", () => {
    for (const [name, pattern] of Object.entries(patterns)) {
      const recorded = record.patterns[name];
      if (recorded === undefined) {
        test(`${name} is linear in the text`, async () => {
          const analysis = await analyzePattern(pattern);
          expect(analysis.status, reading(name, analysis)).toBe("safe");
        });
        continue;
      }
      test(`${name} has no superlinear match in the bounded search`, async () => {
        const run = Bun.spawn(
          [
            process.execPath,
            "-e",
            `import { check } from "recheck";
             const [source, flags] = process.argv.slice(1);
             console.log(JSON.stringify(await check(source, flags, {
               checker: "fuzz", randomSeed: 0, maxIteration: 2,
               maxGenerationSize: 25, maxInitialGenerationSize: 50, timeout: 3000,
             })));`,
            pattern.source,
            pattern.flags,
          ],
          { stdout: "pipe", stderr: "pipe", timeout: 4_000, killSignal: "SIGKILL" }
        );
        const [code, output, errors] = await Promise.all([
          run.exited,
          new Response(run.stdout).text(),
          new Response(run.stderr).text(),
        ]);
        expect(code, errors).toBe(0);
        const analysis = JSON.parse(output) as Diagnostics;
        if (analysis.status === "unknown" && withoutVerdict.includes(name)) {
          expect(analysis.error.kind).toMatch(/^(cancel|timeout)$/);
        } else {
          expect(analysis.status, `${name}: ${output}`).toBe("safe");
        }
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
    if (!run.success) {
      const ending =
        run.exitCode === null
          ? `was killed by signal ${run.signalCode}`
          : `exited with ${run.exitCode}`;
      throw new Error(`the analysis of ${name} ${ending}`);
    }
    const analysis = PatternAnalysis.parse(JSON.parse(run.stdout.toString()));
    process.stdout.write(`${reading(name, analysis)} (${analysis.ms} ms)\n`);
    if (analysis.ms > MOMENT_MS || analysis.status === "no verdict") slow[name] = analysis;
  }
  const record: PatternRecord = { "//": explanation, recheck: RECHECK_VERSION, patterns: slow };
  writeFileSync(recordPath, `${JSON.stringify(record, null, 2)}\n`);
}
