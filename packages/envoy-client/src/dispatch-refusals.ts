import { commandNamePattern } from "./dispatch-command";
import { DISPATCH_WARNING_PREFIX } from "./dispatch-warning";

export const STATE_WRITE_FAILED = "dispatch: Dispatch took the call, but this session's state";

const NOT_CALLED = new RegExp(`^dispatch (${commandNamePattern(" ")}) was not called: `);
const NOT_A_REFUSAL = [
  DISPATCH_WARNING_PREFIX,
  STATE_WRITE_FAILED,
  /^dispatch: \/.+? is not read: mkdir -p .*\/\.envoy\/envoy\.json'?$/,
  /^dispatch: \/.+? is not read, and is on another filesystem than .* on the machine that owns it$/,
  /^dispatch: \d+ pictures? of this result (?:is|are) not written to a file: /,
];

export interface CliProblem {
  readonly type: string;
  readonly title: string;
  readonly status?: number;
  readonly detail: string;
  readonly code: string;
}

export interface CliRefusal {
  readonly line: string;
  readonly command: string | null;
  readonly problem?: CliProblem;
}

export function isUsageRefusal(refusal: CliRefusal): boolean {
  return refusal.problem === undefined
    ? refusal.command === null
    : refusal.problem.code === "USAGE";
}

export function cliProblem(line: string): CliProblem | undefined {
  if (!line.startsWith("{")) return undefined;
  let value: unknown;
  try {
    value = JSON.parse(line);
  } catch {
    return undefined;
  }
  if (typeof value !== "object" || value === null || Array.isArray(value)) return undefined;
  const { type, title, status, detail, code } = value as Record<string, unknown>;
  if (
    typeof type !== "string" ||
    typeof title !== "string" ||
    typeof detail !== "string" ||
    typeof code !== "string"
  ) {
    return undefined;
  }
  if (status === undefined) return { type, title, detail, code };
  if (typeof status !== "number" || !Number.isInteger(status) || status < 100 || status > 599) {
    return undefined;
  }
  return { type, title, status, detail, code };
}

export function cliRefusals(text: string): CliRefusal[] {
  const found: CliRefusal[] = [];
  for (const line of text.split("\n")) {
    const problem = cliProblem(line);
    if (problem !== undefined) {
      found.push({ line, command: null, problem });
      continue;
    }
    const command = NOT_CALLED.exec(line)?.[1];
    if (command !== undefined) {
      found.push({ line, command });
      continue;
    }
    if (!line.startsWith("dispatch: ")) continue;
    if (NOT_A_REFUSAL.some((ok) => (typeof ok === "string" ? line.startsWith(ok) : ok.test(line))))
      continue;
    found.push({ line, command: null });
  }
  return found;
}
