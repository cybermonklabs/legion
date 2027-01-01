import type { ParsedCommand } from "../dispatch-command";
import { READ_FAILURE, STDIN_SPELLINGS } from "./dispatch-stdin-path-sets";

const reasons = {
  literal: /stdin|\bstandard input\b/,
  duplicate: /\b(?:twice|duplicate|repeated)\b/,
  sameField: /\b(?:both|conflict|duplicate)\b/,
  collision: /\b(?:both read stdin|cannot share stdin|only one)\b/,
  read: /\bread\b/,
  json: /\bJSON\b/,
  number: /\bnumber\b/,
  noValue: /\bno value\b/,
  missing: /\b(?:needs|requires|missing)\b.*\bvalue\b/,
  retired: /\b(?:any more|retired|removed)\b/,
  unknown: /\b(?:unknown|unrecognized)\b/,
  stray: /\bunexpected\b/,
  identifier: /\b(?:empty|white space|dots and slashes)\b/,
  prefix: /\b(?:alone|empty value)\b/,
  config: /\bdispatch config\b/,
} as const;

type Reason = keyof typeof reasons;

export interface Diagnostic {
  readonly reason: Reason;
  readonly flags: readonly string[];
  readonly names: readonly string[];
  readonly operands?: readonly string[];
  readonly ordered?: readonly [string, string];
  readonly held?: readonly [string | undefined, string | undefined];
}

const mentionedFlags = (text: string): string[] => text.match(/(?<![\w-])--[a-z][\w-]*/g) ?? [];
const stdinTokens = STDIN_SPELLINGS.map(
  (path) => [path, new RegExp(String.raw`(?:^|[\s"'(),;:])${path}(?=$|[\s"'(),;:])`)] as const
);

export function diagnostic(
  reason: Reason,
  flags: readonly string[],
  ...names: string[]
): Diagnostic {
  return { reason, flags: [...new Set([...flags, ...names.flatMap(mentionedFlags)])], names };
}

export function literal(flag: string, operand: string, twin: string | undefined): Diagnostic {
  return {
    ...diagnostic(
      "literal",
      mentionedFlags(flag),
      operand === "-" ? `${flag} -` : operand,
      ...(twin ? [`${twin} -`] : [])
    ),
    operands: operand === "-" ? [] : [operand],
  };
}

export function conflict(first: string, second: string, field: string): Diagnostic {
  if (first === second) return { ...diagnostic("duplicate", [second]), operands: [] };
  return {
    ...diagnostic("sameField", [...mentionedFlags(first), ...mentionedFlags(second)], field),
    operands: STDIN_SPELLINGS.filter((path) => first.includes(path) || second.includes(path)),
    ordered: [first, second],
  };
}

export function collision(
  first: string,
  second: string,
  held?: readonly [string | undefined, string | undefined]
): Diagnostic {
  return {
    ...diagnostic("collision", [...mentionedFlags(first), ...mentionedFlags(second)]),
    operands: STDIN_SPELLINGS.filter((path) => first.includes(path) || second.includes(path)),
    ordered: [first, second],
    held,
  };
}

export function readFailure(flag: string, path: string): Diagnostic {
  return diagnostic("read", [flag], path === "-" ? "stdin" : path, READ_FAILURE);
}

export function unexpected(value: string): Diagnostic {
  return diagnostic("stray", mentionedFlags(value), value);
}

export function matchesDiagnostic(message: string, expected: Diagnostic): boolean {
  if (!reasons[expected.reason].test(message)) return false;
  const flags = mentionedFlags(message);
  if (flags.some((flag) => !expected.flags.includes(flag))) return false;
  if (expected.flags.some((flag) => !flags.includes(flag))) return false;
  if (
    expected.names.some(
      (name) => !message.includes(name) && !message.includes(JSON.stringify(name))
    )
  )
    return false;
  const operands = expected.operands;
  if (
    operands &&
    stdinTokens.some(([path, pattern]) => pattern.test(message) !== operands.includes(path))
  )
    return false;
  if (expected.ordered) {
    const [first, second] = expected.ordered;
    const start = message.indexOf(first);
    const end = message.indexOf(second, start + first.length);
    if (start < 0 || end < 0) return false;
    if (expected.reason === "sameField") {
      const description = `${message.slice(0, start)} ${message.slice(start + first.length, end)} ${message.slice(end + second.length)}`;
      return description.split(/[^\w-]+/).includes(expected.names[0] ?? "");
    }
    const [firstHeld, secondHeld] = expected.held ?? [];
    if (
      firstHeld &&
      !message
        .slice(start + first.length, end)
        .split(/[\s"'(),;:]+/)
        .includes(firstHeld)
    )
      return false;
    if (
      secondHeld &&
      !message
        .slice(end + second.length)
        .split(/[\s"'(),;:]+/)
        .includes(secondHeld)
    )
      return false;
  }
  return true;
}

type Refused = Extract<ParsedCommand, { kind: "refused" }>;
type ExpectedParse =
  | Exclude<ParsedCommand, Refused>
  | (Omit<Refused, "problems"> & { readonly problems: readonly Diagnostic[] });

export interface Observation {
  readonly parsed: ExpectedParse;
  readonly reads: readonly string[];
}

export function refused(
  tool: string,
  problems: readonly Diagnostic[],
  reads: readonly string[] = []
): Observation {
  return {
    parsed: problems.every(({ reason }) => reason === "literal")
      ? { kind: "refused", tool, problems, aboutAFlag: false }
      : { kind: "refused", tool, problems },
    reads,
  };
}

export function assertObservation(
  argv: readonly string[],
  { parsed, reads }: { readonly parsed: ParsedCommand; readonly reads: readonly string[] },
  expected: Observation
): void {
  const want = expected.parsed;
  const matchesParse =
    want.kind === "refused" && parsed.kind === "refused"
      ? parsed.tool === want.tool &&
        Object.keys(parsed).length === Object.keys(want).length &&
        Object.hasOwn(parsed, "aboutAFlag") === Object.hasOwn(want, "aboutAFlag") &&
        parsed.aboutAFlag === want.aboutAFlag &&
        parsed.problems.length === want.problems.length &&
        want.problems.every((problem, index) =>
          matchesDiagnostic(parsed.problems[index] ?? "", problem)
        )
      : Bun.deepEquals(parsed, want, true);
  if (
    !matchesParse ||
    reads.length !== expected.reads.length ||
    expected.reads.some((path, index) => reads[index] !== path)
  ) {
    throw new Error(
      `${JSON.stringify(argv)}\nexpected ${JSON.stringify(expected)}\nreceived ${JSON.stringify({ parsed, reads })}`
    );
  }
}

export function isolatedDiagnostic(
  message: string,
  flag: string,
  operand: string | undefined
): Diagnostic {
  if (reasons.retired.test(message)) return diagnostic("retired", mentionedFlags(message));
  if (reasons.unknown.test(message)) return diagnostic("unknown", mentionedFlags(flag), flag);
  if (reasons.noValue.test(message)) return diagnostic("noValue", [flag]);
  if (reasons.identifier.test(message) && message.includes("names no")) {
    const reason = message.match(reasons.identifier)?.[0] ?? "";
    const noun = message.match(/\bnames no ([^:]+)(?:$|:)/)?.[1] ?? "";
    return diagnostic(
      "identifier",
      [flag],
      reason,
      noun,
      ...(reason === "dots and slashes" && operand ? [operand] : [])
    );
  }
  if (reasons.prefix.test(message)) {
    return diagnostic(
      "prefix",
      mentionedFlags(message),
      ...(operand?.trim() ? [operand] : ["empty"])
    );
  }
  if (reasons.missing.test(message)) return diagnostic("missing", [flag]);
  if (reasons.json.test(message)) return diagnostic("json", [flag]);
  if (reasons.number.test(message)) return diagnostic("number", [flag], operand ?? "");
  throw new Error(
    `Unclassified isolated diagnostic for ${flag} ${JSON.stringify(operand)}: ${message}`
  );
}

export const configUsage = diagnostic("config", ["--project"], "<setting>", "<value>");
