import { createHash } from "node:crypto";
import { skillGuideName } from "../shared/skills";

export type SkillToolCall = {
  /** Recorded transcripts.tool_calls fields. A null flag is an unobserved result. */
  tool: string | null;
  command: string | null;
  ended_at: string | null;
  is_error: boolean | null;
  exit_code: number | null;
  isAsync: boolean | null;
  resultAt: number | null;
  resultKind: "output" | "file-error" | "launch" | "truncated" | null;
  resultHeader?: string | null;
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

const skillScheme = "skill://";
const skillFilename = "/SKILL.md";
const nativeHeader = "Skill file: ";
const nativeFailure = `Could not read ${skillScheme}`;
const nativeSkillName = /^[A-Za-z0-9][A-Za-z0-9_.-]*$/;
const readSelectors = /(?::(?:raw|[0-9,+-]+))+$/u;
const wholeSelectorItem = /^\s*:?[0-9+-]+(?::(?:raw|[0-9+-]+))*(?=[;,\s]|$)/;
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
  if (row.isAsync === true) {
    if (row.resultAt === null) return { state: "unknown", reason: "result-missing" };
    if (!(Date.parse(row.ended_at) > row.resultAt))
      return { state: "unknown", reason: "async-completion-unproven" };
  }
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
  if (row.resultAt === null || row.resultKind === null)
    return { state: "unknown", reason: "result-missing" };
  if (row.resultKind === "truncated") return { state: "unknown", reason: "partial-read" };
  if (row.resultKind === "launch")
    return {
      state: "unknown",
      reason: shellOperands > 0 ? "shell-output-unverified" : "reader-not-supported",
    };
  return { state: "loaded", reason: null };
}

function splitReadPaths(
  path: string,
  separators: string,
  selectorContinuation = /^\s*:?[0-9+-]/
): string[] {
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
      if (
        char === "," &&
        /:[0-9,+-]+$/.test(left) &&
        selectorContinuation.test(path.slice(index + 1))
      )
        continue;
      if (left) parts.push(left);
      start = index + 1;
    }
  }
  const last = path.slice(start).trim();
  if (last) parts.push(last);
  return parts;
}

type ReadOperand = {
  part: string;
  selectors: string | undefined;
  file: string;
  nativePath: string | undefined;
  skill: string | undefined;
  name: string | undefined;
};

function readOperand(part: string): ReadOperand {
  const selectors = readSelectors.exec(part)?.[0];
  const file = part.replace(readSelectors, "");
  const nativePath = file.startsWith(skillScheme) ? file.slice(skillScheme.length) : undefined;
  const skill = nativePath === undefined ? undefined : skillGuideName(nativePath);
  const name = /^[A-Za-z][A-Za-z0-9+.-]*:\/\//.test(file) ? skill : skillFile.exec(file)?.[1];
  return { part, selectors, file, nativePath, skill, name };
}

function guideHeader(skill: string, header: string | null | undefined): boolean {
  if (!header) return false;
  const separator = skill.indexOf("/");
  if (separator < 0) return header.endsWith(`/${skill}${skillFilename}`);
  const namespace = skill.slice(0, separator);
  const leaf = skill.slice(separator + 1);
  return (
    header.endsWith(`/${namespace}/skills/${leaf}${skillFilename}`) ||
    header.endsWith(`/${namespace}/dist/skills/${leaf}${skillFilename}`)
  );
}

function companionHeader(path: string, header: string | null | undefined): boolean {
  return !!header && !header.endsWith(skillFilename) && header.endsWith(`/${path}`);
}

function encodedReferenceHeader(path: string, header: string): boolean {
  if (!path.includes("%")) return false;
  try {
    const segments = decodeURIComponent(path)
      .split("/")
      .filter((segment) => segment !== ".");
    return (
      segments.length > 2 &&
      segments.every((segment) => skillGuideName(segment) !== undefined) &&
      header.endsWith(`/${segments.join("/")}`)
    );
  } catch {
    return false;
  }
}

type MemberEvidence = "guide" | "companion" | "failed";

function bundleSkillHeaders(operands: readonly ReadOperand[], headers: readonly string[]) {
  const requests = operands.flatMap((operand, index) =>
    operand.nativePath === undefined ? [] : [{ index, operand, path: operand.nativePath }]
  );
  const items = headers.filter(
    (item) => item.startsWith(nativeHeader) || item.startsWith(nativeFailure)
  );
  const confirmed = new Map<number, MemberEvidence>();
  if (items.length > requests.length) return confirmed;
  const allPresent = items.length === requests.length;
  let pending = new Map<number, MemberEvidence>();
  for (const [position, { index, operand, path }] of requests.entries()) {
    const item = items[position];
    if (item === undefined) return confirmed;
    if (item.startsWith(nativeFailure)) {
      if (item !== `Could not read ${operand.part}`) return confirmed;
      confirmed.set(index, "failed");
      for (const [slot, evidence] of pending) confirmed.set(slot, evidence);
      pending = new Map();
      continue;
    }
    if (operand.selectors?.includes(":raw")) return confirmed;
    const header = item.slice(nativeHeader.length);
    if (operand.skill) {
      if (guideHeader(operand.skill, header)) pending.set(index, "guide");
      else if (path === operand.skill && path.includes("/") && companionHeader(path, header))
        pending.set(index, "companion");
      else return confirmed;
      continue;
    }
    const segments = path.split("/");
    const stem = path.endsWith(skillFilename) ? path.slice(0, -skillFilename.length) : path;
    if (encodedReferenceHeader(path, header)) continue;
    if (segments.length <= 2 || !segments.every((segment) => skillGuideName(segment) !== undefined))
      return confirmed;
    if (companionHeader(stem, header)) continue;
    const linkedGuide =
      allPresent &&
      !path.endsWith(skillFilename) &&
      header.includes(`/${segments[0]}/`) &&
      requests.some(
        ({ operand: { skill } }, other) =>
          other !== position &&
          skill &&
          !skill.includes("/") &&
          skill !== segments.at(-1) &&
          items[other] === item &&
          guideHeader(skill, header)
      );
    if (!linkedGuide) return confirmed;
  }
  for (const [slot, evidence] of pending) confirmed.set(slot, evidence);
  return confirmed;
}

function nativeRead(row: SkillToolCall, command: string): SkillLoad[] {
  const parameters = args(command);
  if (row.tool === "Skill") {
    const name = parameters?.skill;
    if (typeof name !== "string" || !nativeSkillName.test(name) || /[\r\n]/.test(name)) return [];
    const result = outcome(row, 0);
    const read: Outcome =
      result.state === "loaded" ? { state: "unknown", reason: "reader-not-supported" } : result;
    return [{ name, method: "skill-uri", file: null, ...read }];
  }
  const path = parameters?.path ?? parameters?.file_path;
  if (typeof path !== "string" || path.includes("\0")) return [];
  const members = row.members;
  const verified =
    row.tool === "read" &&
    members &&
    [";", ",", " \t\r\n", ", \t\r\n"]
      .map((separators) => splitReadPaths(path, separators))
      .find(
        (parts) =>
          parts.length > 1 &&
          createHash("sha256")
            .update(`${parts.length} paths: ${parts.join(", ")}`)
            .digest("hex")
            .toUpperCase() === members.listHash
      );
  const inferred =
    row.tool === "read" && !verified
      ? splitReadPaths(path, ";, \t\r\n", wholeSelectorItem).map(readOperand)
      : [];
  const isList =
    inferred.length > 1 &&
    (inferred.some(({ nativePath }) => nativePath !== undefined) ||
      inferred.filter(({ name }) => name !== undefined).length > 1);
  const operands = verified ? verified.map(readOperand) : isList ? inferred : [readOperand(path)];
  const bundled = operands.length > 1 || !!members?.listHash;
  const headers = members?.loaded ?? [];
  const receipts = verified ? bundleSkillHeaders(operands, headers) : undefined;
  const result = outcome(row, 0);
  const reads: SkillLoad[] = [];
  for (const [index, { part, selectors, file, nativePath, skill, name }] of operands.entries()) {
    if (!name) continue;
    const partial =
      (selectors !== undefined && /\d/.test(selectors)) ||
      (row.tool === "Read" &&
        (typeof parameters?.limit === "number" ||
          (typeof parameters?.offset === "number" && parameters.offset > 1)));
    const raw = selectors?.includes(":raw");
    let read = result;
    if (bundled) {
      if (
        row.ended_at !== null &&
        result.reason !== "async-completion-unproven" &&
        !(row.isAsync && row.resultAt === null)
      ) {
        const receipt = receipts?.get(index);
        if (
          receipt === "companion" &&
          (result.state === "loaded" || result.reason === "partial-read")
        )
          continue;
        const hasHeader = skill ? receipt === "guide" : verified && headers.includes(file);
        const namedFailure =
          verified &&
          members?.failed.includes(part) &&
          (!skill || operands.filter((operand) => operand.part === part).length === 1);
        const conflictingHeader =
          hasHeader ||
          (namedFailure &&
            skill &&
            headers.some(
              (header) =>
                header.startsWith(nativeHeader) &&
                guideHeader(skill, header.slice(nativeHeader.length))
            ));
        if (receipt === "failed" || (namedFailure && !conflictingHeader))
          read = { state: "failed", reason: "tool-error" };
        else if (
          result.reason !== "result-missing" &&
          result.reason !== "partial-read" &&
          !(result.state === "loaded" && hasHeader && !namedFailure)
        )
          read = { state: "unknown", reason: "bundle-result-unattributed" };
      }
    } else if (
      skill &&
      nativePath === skill &&
      skill.includes("/") &&
      !raw &&
      (result.state === "loaded" || result.reason === "partial-read") &&
      companionHeader(skill, row.resultHeader)
    ) {
      continue;
    }
    if (read.state === "loaded") {
      if (partial) read = { state: "unknown", reason: "partial-read" };
      else if (skill && (raw || (!bundled && !guideHeader(skill, row.resultHeader))))
        read = { state: "unknown", reason: "reader-not-supported" };
    }
    reads.push({
      name,
      method: skill ? "skill-uri" : "file-path",
      file: skill || (bundled && !verified) ? null : file,
      ...read,
    });
  }
  return reads;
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
