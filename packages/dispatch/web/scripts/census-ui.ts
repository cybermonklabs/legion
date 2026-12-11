import { existsSync, mkdirSync, writeFileSync } from "node:fs";
import { dirname, isAbsolute, join, relative, resolve } from "node:path";
import { parseArgs } from "node:util";
import type { HeaderCardEntry } from "@legion/design/checks/design-app";
import {
  type ComponentRef,
  formatCensusReport,
  formatLintLines,
  runUiCensus,
  type UiCensusResult,
} from "@legion/design/checks/ui-census";
import { designApp } from "./design-app";

const DEFAULT_REPO_ROOT = resolve(import.meta.dir, "../../../..");
const CURRENT_WEB_SRC = resolve(import.meta.dir, "../src");
const USAGE = "usage: bun web/scripts/census-ui.ts [--repo <dir>] [--lint] [--json <file>]";

export interface DispatchCensusRun {
  readonly exitCode: number;
  readonly result?: UiCensusResult;
  readonly stdout: string;
  readonly stderr: string;
}

/** Rewrites Dispatch `headerCards` file paths from this checkout's `web/src` to `targetWebSrc`. */
export function remapHeaderCards(
  entries: readonly HeaderCardEntry[],
  targetWebSrc: string
): HeaderCardEntry[] {
  return entries.map((entry) => {
    const rel = relative(CURRENT_WEB_SRC, entry.file);
    if (rel.startsWith("..") || isAbsolute(rel)) return entry;
    return { ...entry, file: join(targetWebSrc, rel) };
  });
}

function formatComponentList(label: string, refs: readonly ComponentRef[]): string[] {
  return [
    `${label} (${refs.length}):`,
    ...refs.map(({ component, file }) => `  ${component} (${file})`),
  ];
}

/** Plain census output: counts, every item's file and line, plus header and tooltip inventories. */
export function formatFullCensusReport(result: UiCensusResult): string {
  return [
    formatCensusReport(result),
    ...formatComponentList("headerComponents", result.headerComponents),
    ...formatComponentList("tooltipComponents", result.tooltipComponents),
  ].join("\n");
}

function usageFailure(message: string): DispatchCensusRun {
  return { exitCode: 2, stdout: "", stderr: `census:ui: ${message}\n${USAGE}\n` };
}

/** Runs the Dispatch UI census over `packages/dispatch/web/src` and `packages/proof-editor/src`. */
export function runDispatchCensus(args: readonly string[]): DispatchCensusRun {
  let values: {
    repo?: string;
    lint?: boolean;
    json?: string;
  };
  try {
    ({ values } = parseArgs({
      args: [...args],
      options: {
        repo: { type: "string" },
        lint: { type: "boolean", default: false },
        json: { type: "string" },
      },
      strict: true,
      allowPositionals: false,
    }));
  } catch (error) {
    const message = error instanceof Error ? error.message : String(error);
    return usageFailure(message);
  }

  if (values.repo !== undefined && values.repo.trim() === "") {
    return usageFailure("Option '--repo <dir>' argument is empty");
  }
  if (values.json !== undefined && values.json.trim() === "") {
    return usageFailure("Option '--json <file>' argument is empty");
  }

  const repoRoot = resolve(values.repo ?? DEFAULT_REPO_ROOT);
  const dispatchWebSrc = join(repoRoot, "packages/dispatch/web/src");
  if (!existsSync(dispatchWebSrc)) {
    return usageFailure(`missing Dispatch source root: ${dispatchWebSrc}`);
  }

  const proofEditorSrc = join(repoRoot, "packages/proof-editor/src");
  const roots = existsSync(proofEditorSrc) ? [dispatchWebSrc, proofEditorSrc] : [dispatchWebSrc];
  const result = runUiCensus({
    roots,
    baseDir: repoRoot,
    stylesheet: join(dispatchWebSrc, "styles.css"),
    headerCards: remapHeaderCards(designApp.headerCards, dispatchWebSrc),
    designSourceDir: join(repoRoot, "packages/design/src"),
  });

  if (values.json !== undefined) {
    const jsonPath = resolve(values.json);
    mkdirSync(dirname(jsonPath), { recursive: true });
    writeFileSync(jsonPath, `${JSON.stringify(result, null, 2)}\n`, "utf8");
  }

  const hasViolations = result.counts.control + result.counts.value + result.counts.free > 0;
  let stdout = "";
  if (values.lint) {
    const lines = formatLintLines(result);
    if (lines.length > 0) stdout = `${lines.join("\n")}\n`;
  } else if (values.json === undefined) {
    stdout = `${formatFullCensusReport(result)}\n`;
  }

  return { exitCode: hasViolations ? 1 : 0, result, stdout, stderr: "" };
}

if (import.meta.main) {
  const outcome = runDispatchCensus(process.argv.slice(2));
  if (outcome.stdout.length > 0) process.stdout.write(outcome.stdout);
  if (outcome.stderr.length > 0) process.stderr.write(outcome.stderr);
  process.exit(outcome.exitCode);
}
