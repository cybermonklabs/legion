import {
  type CensusGroup,
  type CensusHit,
  type CensusResult,
  FETCH_URL_NOT_READ,
  kindsForGroup,
  runCensus,
} from "./kinds";
import { buildCensusTree, DEFAULT_PACKAGE_DIR } from "./program";

export interface CliOptions {
  readonly group: CensusGroup;
  readonly json: boolean;
}

export type ParseCliResult =
  | { readonly ok: true; readonly options: CliOptions }
  | { readonly ok: false; readonly error: string };

export const USAGE = "usage: bun run census:data --group wire|reads [--json]";

/** What a breach is, which the report says right after the count of files it read. */
const BREACH = "a place where the web app reads server data in a way that INFRA-7103 removes";

/** Flags the command refuses, with or without a value, since no file keeps the counts. */
const GONE_FLAGS = ["--baseline", "--against"] as const;

export function parseCliArgs(argv: readonly string[]): ParseCliResult {
  let group: CensusGroup | undefined;
  let json = false;

  for (let i = 0; i < argv.length; i++) {
    const arg = argv[i];
    const gone = GONE_FLAGS.find((flag) => arg === flag || arg.startsWith(`${flag}=`));
    if (gone !== undefined) {
      return {
        error: `${gone} is gone: no file keeps the counts, and a pull request shows the counts of this same command run in a checkout of its base and in its head`,
        ok: false,
      };
    }
    if (arg === "--json") {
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
    } else {
      return { error: `unknown argument "${arg}"`, ok: false };
    }
  }

  if (group === undefined) {
    return { error: "--group wire|reads is required", ok: false };
  }

  return { ok: true, options: { group, json } };
}

export interface FormatReportOptions {
  readonly json: boolean;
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

/** The report of `result`: exit 1 when any breach kind is above 0, else 0, and 2 with UNKNOWN
 *  where the census read no file or could not complete. */
export function formatReport(result: CensusResult, options: FormatReportOptions): FormattedReport {
  const unknownReasons = [...result.unknownReasons];
  if (result.filesRead === 0) {
    unknownReasons.push("census read 0 files");
  }
  if (unknownReasons.length > 0) {
    return unknownReport(result.group, options.json, unknownReasons);
  }

  const kinds = kindsForGroup(result.group);
  const countOf = (id: string): number => result.counts[id] ?? 0;
  const exitCode = kinds.some((k) => k.role === "breach" && countOf(k.id) > 0) ? 1 : 0;

  if (options.json) {
    return {
      exitCode,
      lines: [
        JSON.stringify(
          {
            allPackageFilesCount: result.allPackageFilesCount,
            breach: BREACH,
            exitCode,
            fetchUrlNotRead: result.fetchUrlNotRead,
            filesRead: result.filesRead,
            group: result.group,
            hits: result.hits,
            kinds: kinds.map((kind) => ({
              count: countOf(kind.id),
              description: kind.description,
              id: kind.id,
              role: kind.role,
            })),
            productionFilesCount: result.productionFilesCount,
          },
          null,
          2
        ),
      ],
    };
  }

  const lines: string[] = [
    `files read: ${result.filesRead} (${result.productionFilesCount} production, ${result.allPackageFilesCount} package)`,
    `breach: ${BREACH}`,
  ];

  // Hits for breach kinds.
  for (const kind of kinds) {
    if (kind.role !== "breach") continue;
    for (const hit of result.hits[kind.id] ?? []) {
      lines.push(`${kind.id} ${hit.file}:${hit.line} ${hit.symbol}`);
    }
  }

  // One `count <kind> <n>: <sentence>` line per kind of the group.
  for (const kind of kinds) {
    lines.push(`count ${kind.id} ${countOf(kind.id)}: ${kind.description}`);
  }

  // Inventory listings (timer-read under reads, fetch-url-not-read under wire).
  const inventories: { id: string; description: string; hits: readonly CensusHit[] }[] = kinds
    .filter((kind) => kind.role === "inventory")
    .map(({ description, id }) => ({ description, hits: result.hits[id] ?? [], id }));
  if (result.group === "wire") {
    inventories.push({ ...FETCH_URL_NOT_READ, hits: result.fetchUrlNotRead });
  }
  for (const inventory of inventories) {
    lines.push(`inventory ${inventory.id} (${inventory.hits.length}): ${inventory.description}`);
    for (const hit of inventory.hits) {
      lines.push(`  ${hit.file}:${hit.line} ${hit.symbol}`);
    }
  }

  return { exitCode, lines };
}

/** Runs the command and returns its exit code: 2 for invalid arguments (with `error:` and the
 *  usage) or a census that could not complete (`UNKNOWN`), else what `formatReport` decides. */
export function runCli(argv: readonly string[], packageDir = DEFAULT_PACKAGE_DIR): number {
  const parsed = parseCliArgs(argv);
  if (!parsed.ok) {
    console.error(`error: ${parsed.error}\n${USAGE}`);
    return 2;
  }
  const { options } = parsed;

  let report: FormattedReport;
  try {
    // A project file the census cannot read or parse throws, naming it.
    report = formatReport(runCensus(buildCensusTree(packageDir), options.group), {
      json: options.json,
    });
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
  process.exitCode = runCli(process.argv.slice(2));
}
