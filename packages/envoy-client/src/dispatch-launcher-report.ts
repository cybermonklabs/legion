import type { WorkflowRunReportInput } from "@legion/contracts/dispatch-api-v2";
import { cutText } from "@legion/contracts/text-cut";
import { OK, REFUSED, USAGE } from "./dispatch-commands/exit-codes";
import { oneLineJson } from "./dispatch-commands/one-line-json";
import { type LauncherCliIo, validateArgv } from "./dispatch-launcher-cli-shared";
import { readBody, submit } from "./dispatch-launcher-submit";

const KNOWN_REPORT_FLAGS = new Set(["--body", "--body-file", "--help", "--dry-run"]);
const reportFields = {
  summary: true,
  verdict: true,
  commit: true,
  body: true,
  return_to: true,
  failed_tasks: true,
  pull_request: true,
  rating: true,
  rating_reason: true,
  after_receipt: true,
  launch: true,
  binding_id: true,
} satisfies Record<keyof Omit<WorkflowRunReportInput, "session" | "saved_at">, true>;
const pullFields = {
  repository: true,
  number: true,
  repository_id: true,
  pull_id: true,
  merge_commit: true,
} satisfies Record<keyof NonNullable<WorkflowRunReportInput["pull_request"]>, true>;
function fieldName(key: string): string {
  return oneLineJson(cutText(key, 200));
}

function isObject(value: unknown): value is Record<string, unknown> {
  return !!value && typeof value === "object" && !Array.isArray(value);
}

export async function runReportCommand(
  argv: readonly string[],
  env: Readonly<Record<string, string | undefined>>,
  io: LauncherCliIo
): Promise<number> {
  if (argv.length === 0 || argv.includes("--help")) {
    io.stdout(
      `${[
        "dispatch report --body <json>",
        "dispatch report --body-file <path | ->",
        "",
        "Save a report and send it to Dispatch once. --body-file: read body from file (- for stdin).",
      ].join("\n")}\n`
    );
    return argv.includes("--help") ? OK : USAGE;
  }

  const bad = validateArgv(argv, KNOWN_REPORT_FLAGS);
  if (bad.length > 0) {
    io.stderr(`dispatch report: invalid arguments: ${bad.join("; ")}\n`);
    return USAGE;
  }

  if (argv.includes("--dry-run")) {
    io.stdout("dispatch report: dry run, no action taken\n");
    return OK;
  }

  let rawBody: string | undefined;
  let bodyFile: string | undefined;
  for (let i = 0; i < argv.length; i++) {
    if (argv[i] === "--body" && i + 1 < argv.length) {
      rawBody = argv[++i];
    } else if (argv[i] === "--body-file" && i + 1 < argv.length) {
      bodyFile = argv[++i];
    }
  }

  const result = readBody(rawBody, bodyFile, io);
  if ("error" in result) {
    io.stderr(`dispatch report: ${result.error}\n`);
    return USAGE;
  }
  const facts = result.value;
  if (!isObject(facts)) {
    io.stderr("dispatch report: body must be a JSON object\n");
    return USAGE;
  }
  if ("session" in facts) {
    io.stderr("dispatch report: body must not contain a session field\n");
    return REFUSED;
  }
  const unknownReportField = Object.keys(facts).find((key) => !Object.hasOwn(reportFields, key));
  if (unknownReportField !== undefined) {
    io.stderr(`dispatch report: unknown report field ${fieldName(unknownReportField)}\n`);
    return USAGE;
  }
  const pull = facts["pull_request"];
  if (pull !== undefined) {
    if (!isObject(pull)) {
      io.stderr("dispatch report: pull_request must be a JSON object\n");
      return USAGE;
    }
    const unknownPullField = Object.keys(pull).find((key) => !Object.hasOwn(pullFields, key));
    if (unknownPullField !== undefined) {
      io.stderr(`dispatch report: unknown pull_request field ${fieldName(unknownPullField)}\n`);
      return USAGE;
    }
  }
  return submit({ kind: "report", body: facts }, env, io);
}
