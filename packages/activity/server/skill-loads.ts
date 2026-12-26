import { createHash } from "node:crypto";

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
  members?: { listHash: string; loaded: readonly string[]; failed: readonly string[] };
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
        | "shell-output-unverified"
        | "partial-read";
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

function splitReadPaths(path: string, separators: string): string[] {
  const parts: string[] = [];
  let start = 0;
  let depth = 0;
  for (let index = 0; index < path.length; index++) {
    const char = path.charAt(index);
    if (char === "\\") index++;
    else if (char === "{") depth++;
    else if (char === "}") depth = Math.max(0, depth - 1);
    else if (depth === 0 && separators.includes(char)) {
      const left = path.slice(start, index).trim();
      if (char === "," && /:[0-9,+-]+$/.test(left) && /^\s*:?[0-9+-]/.test(path.slice(index + 1)))
        continue;
      if (left) parts.push(left);
      start = index + 1;
    }
  }
  const last = path.slice(start).trim();
  if (last) parts.push(last);
  return parts;
}

function confirmedSkillHeaders(parts: readonly string[], headers: readonly string[]): Set<string> {
  const requests = parts.filter((part) => part.startsWith("skill://"));
  const items = headers.filter(
    (item) => item.startsWith("Skill file: ") || item.startsWith("Could not read skill://")
  );
  const confirmed = new Set<string>();
  if (
    items.length > requests.length ||
    requests.some((part) => readSelectors.exec(part)?.[0]?.includes(":raw"))
  )
    return confirmed;

  // Reference files consume result slots too. A named error can anchor a preceding run
  // when the rest of the tool result was omitted.
  let pending: string[] = [];
  for (const [index, part] of requests.entries()) {
    const item = items[index];
    if (item === undefined) break;
    if (item.startsWith("Could not read ")) {
      if (item !== `Could not read ${part}`) return confirmed;
      for (const read of pending) confirmed.add(read);
      pending = [];
      continue;
    }
    const skill = uri.exec(part.replace(readSelectors, ""))?.[1];
    if (!skill) continue;
    const name = skill.slice(skill.lastIndexOf("/") + 1);
    if (!item.endsWith(`/${name}/SKILL.md`)) return confirmed;
    pending.push(part);
  }
  if (items.length === requests.length) {
    for (const read of pending) confirmed.add(read);
  }
  return confirmed;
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
  if (typeof path !== "string" || path.includes("\0")) return [];
  const splitPaths =
    row.tool === "read"
      ? [";", ",", " \t\r\n", ", \t\r\n"].map((separators) => splitReadPaths(path, separators))
      : [];
  const verified = splitPaths.find(
    (parts) =>
      parts.length > 1 &&
      row.members &&
      createHash("sha256")
        .update(`${parts.length} paths: ${parts.join(", ")}`)
        .digest("hex")
        .toUpperCase() === row.members.listHash
  );
  const identify = (part: string) => {
    const selectors = readSelectors.exec(part)?.[0];
    const file = part.replace(readSelectors, "");
    const skill = uri.exec(file)?.[1];
    if (!skill && /^[A-Za-z][A-Za-z0-9+.-]*:\/\//.test(file)) return [];
    const name = skill ?? skillFile.exec(file)?.[1];
    return name ? [{ part, selectors, file, skill, name }] : [];
  };
  const suspected = splitPaths.find(
    (parts) =>
      parts.length > 1 &&
      (parts.some((part) => uri.test(part.replace(readSelectors, ""))) ||
        parts.flatMap(identify).length > 1)
  );
  const parts = verified ?? suspected ?? [path];
  const candidates = parts.flatMap(identify);
  const headers = row.members?.loaded ?? [];
  const confirmed = verified ? confirmedSkillHeaders(verified, headers) : new Set<string>();
  return candidates.map(({ part, selectors, file, skill, name }) => {
    const partial =
      (selectors !== undefined && /\d/.test(selectors)) ||
      (row.tool === "Read" &&
        (typeof parameters?.limit === "number" ||
          (typeof parameters?.offset === "number" && parameters.offset > 1)));
    let read = outcome(row, 0);
    if (
      (parts.length > 1 || row.members?.listHash) &&
      row.ended_at !== null &&
      read.reason !== "async-completion-unproven"
    ) {
      const basename = name.slice(name.lastIndexOf("/") + 1);
      const unique =
        candidates.filter((entry) => entry.name.slice(entry.name.lastIndexOf("/") + 1) === basename)
          .length === 1;
      const failed = verified && row.members?.failed.includes(part);
      const hasHeader = skill ? unique && confirmed.has(part) : headers.includes(file);
      const conflictingHeader = skill
        ? headers.some(
            (header) =>
              header.startsWith("Skill file: ") && header.endsWith(`/${basename}/SKILL.md`)
          )
        : hasHeader;
      if (verified && failed && !conflictingHeader)
        read = { state: "failed", reason: "tool-error" };
      else if (
        verified &&
        hasHeader &&
        !failed &&
        read.state === "loaded" &&
        row.resultKind === "output"
      )
        read = { state: "loaded", reason: null };
      else read = { state: "unknown", reason: "bundle-result-unattributed" };
    }
    if (partial && read.state === "loaded") read = { state: "unknown", reason: "partial-read" };
    return {
      name,
      method: skill ? "skill-uri" : "file-path",
      file: skill || (parts.length > 1 && !verified) ? null : file,
      ...read,
    };
  });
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
