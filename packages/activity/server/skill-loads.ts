export type SkillToolCall = {
  /** Recorded transcripts.tool_calls fields. A null flag is an unobserved result. */
  tool: string | null;
  command: string | null;
  ended_at: string | null;
  is_error: boolean | null;
  exit_code: number | null;
  isAsync: boolean | null;
  resultAt: number | null;
  resultKind: "output" | "file-error" | "launch" | null;
};

type Outcome =
  | { state: "loaded"; reason: null }
  | { state: "failed"; reason: "tool-error" | "nonzero-exit" }
  | {
      state: "unknown";
      reason:
        | "completion-missing"
        | "result-missing"
        | "exit-status-missing"
        | "bundle-result-unattributed"
        | "setup-result-unattributed"
        | "reader-not-supported"
        | "async-completion-unproven"
        | "shell-output-unverified";
    };

export type SkillLoad = {
  name: string;
  method: "skill-uri" | "file-path" | "bundled-shell";
  file: string | null;
} & Outcome;

const uri =
  /^skill:\/\/((?:(?:agent-infra|pi-envoy)\/)?[A-Za-z0-9_-][A-Za-z0-9_.-]*)(?:\/SKILL\.md)?$/;
const nativeSkillName = /^[A-Za-z0-9][A-Za-z0-9_.-]*$/;
const readSelectors = /(?::(?:raw|[0-9,+-]+))+$/u;
const skillFile = /(?:^|\/)([A-Za-z0-9_-][A-Za-z0-9_.-]*)\/SKILL\.md$/;
const literalShellPath = /^(?!-)[A-Za-z0-9_./-]+$/;
const bracePath =
  /^((?!-)[A-Za-z0-9_./-]*\/|)\{([A-Za-z0-9_][A-Za-z0-9_.-]*(?:,[A-Za-z0-9_][A-Za-z0-9_.-]*)+)\}(\/[A-Za-z0-9_./-]+)$/;
const changeDir = /^cd[ \t]+(?:--[ \t]+)?(\/[A-Za-z0-9_./-]*)[ \t]+&&[ \t]+(.+)$/;
const readers: Record<string, "cat" | "partial"> = {
  cat: "cat",
  "/bin/cat": "cat",
  "/usr/bin/cat": "cat",
  head: "partial",
  tail: "partial",
};

function args(command: string): Record<string, unknown> | null {
  try {
    const value: unknown = JSON.parse(command);
    return value !== null && typeof value === "object" && !Array.isArray(value)
      ? (value as Record<string, unknown>)
      : null;
  } catch {
    return null;
  }
}

function outcome(row: SkillToolCall, shellOperands: number, hasSetup = false): Outcome {
  if (row.ended_at === null) return { state: "unknown", reason: "completion-missing" };
  if (row.is_error === null) return { state: "unknown", reason: "result-missing" };
  if (shellOperands > 0 && row.exit_code === null)
    return { state: "unknown", reason: "exit-status-missing" };
  if (row.isAsync === true && (row.resultAt === null || !(Date.parse(row.ended_at) > row.resultAt)))
    return { state: "unknown", reason: "async-completion-unproven" };
  if (
    row.resultKind === "file-error" ||
    row.is_error ||
    (row.exit_code !== null && row.exit_code !== 0)
  ) {
    if (hasSetup) return { state: "unknown", reason: "setup-result-unattributed" };
    if (shellOperands > 1) return { state: "unknown", reason: "bundle-result-unattributed" };
    return {
      state: "failed",
      reason: row.is_error || row.resultKind === "file-error" ? "tool-error" : "nonzero-exit",
    };
  }
  if (
    shellOperands > 0 &&
    row.resultKind !== "output" &&
    !(shellOperands === 1 && row.isAsync && row.resultKind === "launch")
  )
    return { state: "unknown", reason: "shell-output-unverified" };
  return { state: "loaded", reason: null };
}

function nativeRead(row: SkillToolCall, command: string): SkillLoad[] {
  const parameters = args(command);
  if (row.tool === "Skill") {
    const name = parameters?.skill;
    return typeof name === "string" && nativeSkillName.test(name) && !/[\r\n]/.test(name)
      ? [{ name, method: "skill-uri", file: null, ...outcome(row, 0) }]
      : [];
  }
  const path = parameters?.path ?? parameters?.file_path;
  if (typeof path !== "string" || /[\r\n\0]/.test(path)) return [];
  const file = path.replace(readSelectors, "");
  const skill = uri.exec(file)?.[1];
  if (skill) return [{ name: skill, method: "skill-uri", file: null, ...outcome(row, 0) }];
  if (/^[A-Za-z][A-Za-z0-9+.-]*:\/\//.test(file)) return [];
  const name = skillFile.exec(file)?.[1];
  return name ? [{ name, method: "file-path", file, ...outcome(row, 0) }] : [];
}

function shellRead(row: SkillToolCall, command: string): SkillLoad[] {
  if (command.trimStart().startsWith("{")) {
    const parameters = args(command);
    const shell =
      row.tool === "exec_command" ? (parameters?.cmd ?? parameters?.command) : parameters?.command;
    if (typeof shell !== "string") return [];
    command = shell;
  }
  if (/[\r\n]/.test(command)) return [];
  const trimmed = command.replace(/^[ \t]+|[ \t]+$/g, "");
  const prefix = changeDir.exec(trimmed);
  const directory = prefix?.[1];
  const [verb = "", ...operands] = (prefix?.[2] ?? trimmed).split(/[ \t]+/);
  const reader = Object.hasOwn(readers, verb) ? readers[verb] : undefined;
  if (!reader) return [];
  if (operands[0] === "--") operands.shift();
  const files: string[] = [];
  for (const operand of operands) {
    if (literalShellPath.test(operand)) {
      files.push(operand);
      continue;
    }
    const brace = bracePath.exec(operand);
    const alternatives = brace?.[2];
    if (!brace || alternatives === undefined) return [];
    for (const name of new Set(alternatives.split(",")))
      files.push(`${brace[1]}${name}${brace[3]}`);
  }
  const result: Outcome =
    reader === "cat"
      ? outcome(row, files.length, directory !== undefined)
      : { state: "unknown", reason: "reader-not-supported" };
  return files.flatMap((operand) => {
    const file =
      directory && !operand.startsWith("/")
        ? `${directory.replace(/\/$/, "")}/${operand}`
        : operand;
    const name = skillFile.exec(file)?.[1];
    return name ? [{ name, file, method: "bundled-shell", ...result }] : [];
  });
}

/** Identify literal skill file reads from tool arguments without executing those arguments. */
export function parseSkillLoads(row: SkillToolCall): SkillLoad[] {
  if (!row.command) return [];
  switch (row.tool) {
    case "read":
    case "Read":
    case "Skill":
      return nativeRead(row, row.command);
    case "bash":
    case "Bash":
    case "shell":
    case "exec_command":
      return shellRead(row, row.command);
    default:
      return [];
  }
}

/** Read the catalog in one captured, JSON-encoded system prompt block. */
export function parseSkillOffers(payload: string): string[] | null {
  let text: unknown;
  try {
    text = JSON.parse(payload);
  } catch {
    return null;
  }
  if (typeof text !== "string") return null;
  const lines = text.split(/\r?\n/);
  const start = lines.indexOf("<skills>");
  const end = lines.indexOf("</skills>");
  if (
    start < 0 ||
    end <= start ||
    start !== lines.lastIndexOf("<skills>") ||
    end !== lines.lastIndexOf("</skills>")
  )
    return null;
  const names = new Set<string>();
  for (const line of lines.slice(start + 1, end)) {
    if (line.trim() === "") continue;
    const match = /^- ([A-Za-z0-9_-][A-Za-z0-9_./-]*):[ \t]+.+$/.exec(line);
    if (!match?.[1]) return null;
    names.add(match[1]);
  }
  return [...names].sort();
}
