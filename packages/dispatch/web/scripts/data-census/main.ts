import {
  type AgainstRunResult,
  type BaselineComparison,
  baselineFilePath,
  compareWithBaseline,
  readBaselineFile,
  runAgainstRef,
  verifyRef,
} from "./against";
import { type CensusGroup, type CensusResult, kindsForGroup, runCensus } from "./kinds";
import { buildCensusTree, DEFAULT_PACKAGE_DIR } from "./program";

export interface CliOptions {
  readonly group: CensusGroup;
  readonly baseline: boolean;
  readonly against: string | undefined;
  readonly json: boolean;
}

export type ParseCliResult =
  | { readonly ok: true; readonly options: CliOptions }
  | { readonly ok: false; readonly error: string };

export const USAGE =
  "usage: bun run census:data --group wire|reads [--baseline] [--against <ref>] [--json]";

export function parseCliArgs(argv: readonly string[]): ParseCliResult {
  let group: CensusGroup | undefined;
  let baseline = false;
  let against: string | undefined;
  let json = false;

  for (let i = 0; i < argv.length; i++) {
    const arg = argv[i];
    if (arg === "--baseline") {
      baseline = true;
    } else if (arg === "--json") {
      json = true;
    } else if (arg === "--group") {
      const next = argv[++i];
      if (next !== "wire" && next !== "reads") {
        return { error: `invalid --group "${next ?? ""}" (expected wire or reads)`, ok: false };
      }
      group = next;
    } else if (arg.startsWith("--group=")) {
      const val = arg.slice("--group=".length);
      if (val !== "wire" && val !== "reads") {
        return { error: `invalid --group "${val}" (expected wire or reads)`, ok: false };
      }
      group = val;
    } else if (arg === "--against") {
      const next = argv[++i];
      if (next === undefined || next.length === 0 || next.startsWith("--")) {
        return { error: "--against requires a git ref", ok: false };
      }
      against = next;
    } else if (arg.startsWith("--against=")) {
      const val = arg.slice("--against=".length);
      if (val.length === 0) {
        return { error: "--against requires a git ref", ok: false };
      }
      against = val;
    } else {
      return { error: `unknown argument "${arg}"`, ok: false };
    }
  }

  if (group === undefined) {
    return { error: "--group wire|reads is required", ok: false };
  }

  return { ok: true, options: { against, baseline, group, json } };
}

export interface FormatReportOptions {
  readonly json: boolean;
  /** Set under `--baseline`. With it, or with `againstResult`, the exit code reads the
   *  comparisons instead of the breach counts. */
  readonly baselineComparison?: BaselineComparison;
  readonly againstResult?: AgainstRunResult;
}

export interface FormattedReport {
  readonly lines: readonly string[];
  readonly exitCode: 0 | 1 | 2;
}

/** The report of a census that could not complete, with each reason it could not. */
function unknownReport(
  group: CensusGroup,
  json: boolean,
  unknownReasons: readonly string[]
): FormattedReport {
  if (json) {
    return {
      exitCode: 2,
      lines: [JSON.stringify({ group, status: "UNKNOWN", unknownReasons }, null, 2)],
    };
  }
  return {
    exitCode: 2,
    lines: [
      `UNKNOWN: data census (${group}) could not complete`,
      ...unknownReasons.map((r) => `  ${r}`),
    ],
  };
}

export function formatReport(result: CensusResult, options: FormatReportOptions): FormattedReport {
  const unknownReasons = [...result.unknownReasons];
  if (result.filesRead === 0) {
    unknownReasons.push("census read 0 files");
  }
  if (options.againstResult !== undefined) {
    const refRes = options.againstResult.refCensus;
    if (refRes.filesRead === 0) {
      unknownReasons.push(`census at ${options.againstResult.ref} read 0 files`);
    }
    for (const reason of refRes.unknownReasons) {
      unknownReasons.push(`at ${options.againstResult.ref}: ${reason}`);
    }
  }

  if (unknownReasons.length > 0) {
    return unknownReport(result.group, options.json, unknownReasons);
  }

  const kinds = kindsForGroup(result.group);
  const breachKinds = kinds.filter((k) => k.role === "breach");
  const inventoryKinds = kinds.filter((k) => k.role === "inventory");
  const hasBreachAboveZero = breachKinds.some((k) => (result.counts[k.id] ?? 0) > 0);
  const baselineFailed =
    options.baselineComparison !== undefined && !options.baselineComparison.passesBaselineFlag;
  const againstFailed =
    options.againstResult !== undefined && options.againstResult.comparison.raised.length > 0;

  let exitCode: 0 | 1;
  if (options.baselineComparison !== undefined || options.againstResult !== undefined) {
    exitCode = baselineFailed || againstFailed ? 1 : 0;
  } else {
    exitCode = hasBreachAboveZero ? 1 : 0;
  }

  if (options.json) {
    return {
      exitCode,
      lines: [
        JSON.stringify(
          {
            against:
              options.againstResult === undefined
                ? undefined
                : {
                    raised: options.againstResult.comparison.raised,
                    ref: options.againstResult.ref,
                    refCounts: options.againstResult.refCensus.counts,
                    source: options.againstResult.comparison.source,
                  },
            allPackageFilesCount: result.allPackageFilesCount,
            baseline: options.baselineComparison,
            counts: result.counts,
            exitCode,
            fetchUrlNotRead: result.fetchUrlNotRead,
            filesRead: result.filesRead,
            group: result.group,
            hits: result.hits,
            productionFilesCount: result.productionFilesCount,
          },
          null,
          2
        ),
      ],
    };
  }

  const lines: string[] = [];
  lines.push(
    `files read: ${result.filesRead} (${result.productionFilesCount} production, ${result.allPackageFilesCount} package)`
  );

  // Hits for breach kinds.
  for (const kind of breachKinds) {
    const kindHits = result.hits[kind.id] ?? [];
    for (const hit of kindHits) {
      lines.push(`${kind.id} ${hit.file}:${hit.line} ${hit.symbol}`);
    }
  }

  // One `count <kind> <n>` line per kind of the group.
  for (const kind of kinds) {
    lines.push(`count ${kind.id} ${result.counts[kind.id] ?? 0}`);
  }

  // Inventory listings (timer-read under reads, fetch-url-not-read under wire).
  for (const kind of inventoryKinds) {
    const kindHits = result.hits[kind.id] ?? [];
    lines.push(`inventory ${kind.id} (${kindHits.length})`);
    for (const hit of kindHits) {
      lines.push(`  ${hit.file}:${hit.line} ${hit.symbol}`);
    }
  }
  if (result.group === "wire") {
    lines.push(`inventory fetch-url-not-read (${result.fetchUrlNotRead.length})`);
    for (const hit of result.fetchUrlNotRead) {
      lines.push(`  ${hit.file}:${hit.line} ${hit.symbol}`);
    }
  }

  // Baseline comparison details (when `--baseline`).
  for (const entry of options.baselineComparison?.above ?? []) {
    lines.push(
      entry.baseline === undefined
        ? `baseline exceeded: ${entry.kind} count=${entry.count} (missing from baseline)`
        : `baseline exceeded: ${entry.kind} count=${entry.count} baseline=${entry.baseline}`
    );
  }

  // `--against <ref>` output.
  if (options.againstResult !== undefined) {
    const { comparison, ref, refCensus } = options.againstResult;
    for (const kind of kinds) {
      lines.push(`at ${ref} ${kind.id} ${refCensus.counts[kind.id] ?? 0}`);
    }
    for (const raised of comparison.raised) {
      lines.push(
        `raised ${raised.kind}: head baseline=${raised.headBaseline} > ${comparison.source}=${raised.refValue}`
      );
    }
  }

  return { exitCode, lines };
}

/** Runs the census `options` asks for. Throws when it cannot: a baseline file that cannot be
 *  read, a ref git cannot resolve, a tsconfig that does not parse, or a failed `--against` step. */
async function runCensusFor(options: CliOptions, packageDir: string): Promise<FormattedReport> {
  // What fails cheaply is read before the typed build of the whole package.
  const headBaseline =
    options.baseline || options.against !== undefined
      ? readBaselineFile(baselineFilePath(packageDir))
      : undefined;
  if (options.against !== undefined) verifyRef(options.against, packageDir);

  const headResult = runCensus(buildCensusTree(packageDir), options.group);

  const baselineComparison =
    options.baseline && headBaseline !== undefined
      ? compareWithBaseline(options.group, headResult.counts, headBaseline)
      : undefined;

  let againstResult: AgainstRunResult | undefined;
  if (options.against !== undefined && headBaseline !== undefined) {
    // Let the head's TypeScript program go before the ref checkout's program is built, so peak
    // memory stays well below 2 GiB even during `--against`.
    Bun.gc(true);
    againstResult = await runAgainstRef(options.against, options.group, headBaseline, packageDir);
  }

  return formatReport(headResult, { againstResult, baselineComparison, json: options.json });
}

/** Runs the command and returns its exit code: 2 for invalid arguments (with `error:` and the
 *  usage) or a census that could not complete (`UNKNOWN`), else what `formatReport` decides. */
export async function runCli(
  argv: readonly string[],
  packageDir = DEFAULT_PACKAGE_DIR
): Promise<number> {
  const parsed = parseCliArgs(argv);
  if (!parsed.ok) {
    console.error(`error: ${parsed.error}\n${USAGE}`);
    return 2;
  }
  const { options } = parsed;

  let report: FormattedReport;
  try {
    report = await runCensusFor(options, packageDir);
  } catch (error) {
    const message = error instanceof Error ? error.message : String(error);
    report = unknownReport(options.group, options.json, [message]);
  }
  for (const line of report.lines) {
    console.log(line);
  }
  return report.exitCode;
}

if (import.meta.main) {
  process.exitCode = await runCli(process.argv.slice(2));
}
