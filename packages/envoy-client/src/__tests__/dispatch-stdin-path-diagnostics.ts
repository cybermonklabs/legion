import type { ParsedCommand } from "../dispatch-command";
import { READ_FAILURE } from "./dispatch-stdin-path-sets";

type Reason =
  | "literal"
  | "duplicate"
  | "sameField"
  | "collision"
  | "read"
  | "json"
  | "number"
  | "noValue"
  | "missing"
  | "retired"
  | "unknown"
  | "stray"
  | "identifier"
  | "prefix"
  | "config";

export interface Diagnostic {
  readonly reason: Reason;
  readonly flags: readonly string[];
  readonly operands: readonly string[];
  readonly ordered?: readonly string[];
  readonly field?: string;
  readonly literal?: { readonly subject: string; readonly operand: string; readonly twin?: string };
  readonly fixture?: string;
}

interface Atom {
  readonly text: string;
  readonly structured: boolean;
  readonly start: number;
  readonly end: number;
}

const pathStart = /(?:[a-z][a-z\d+.-]*:\/\/|(?:[\w.~%+-]+:?\/)+|\/)/;
const spans = new RegExp(
  [
    /"(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*'/,
    /<[\w-]+>|--[\w.-]*(?:=[^\s"'(),;<>]+)?|-[a-z][\w.-]*(?:=[^\s"'(),;<>]+)?|-(?![\w-])/,
    new RegExp(`${pathStart.source}${/[^\s"'(),;<>]*/.source}`),
    /[\w][\w.-]*(?::[\w.:-]+)?(?:'[\w]+)?/,
  ]
    .map(({ source }) => source)
    .join("|"),
  "giu"
);
const pathAtStart = new RegExp(`^${pathStart.source}`, "i");
const structured = new RegExp(`^(?:-|<|${pathStart.source})|^[A-Z][A-Z0-9]*-\\d+$`);
const cachedAtoms = new Map<string, readonly Atom[]>();

function atoms(message: string): readonly Atom[] {
  let result = cachedAtoms.get(message);
  if (result) return result;
  result = [...message.matchAll(spans)].map((match) => {
    const raw = match[0];
    const start = match.index ?? 0;
    const quoted = raw.startsWith('"') || raw.startsWith("'");
    const text = raw.startsWith('"')
      ? (JSON.parse(raw) as string)
      : raw.startsWith("'")
        ? raw.slice(1, -1)
        : raw.endsWith(":")
          ? raw.slice(0, -1)
          : pathAtStart.test(raw)
            ? raw
            : raw.replace(/\.$/, "");
    return { text, structured: quoted || structured.test(text), start, end: start + raw.length };
  });
  cachedAtoms.set(message, result);
  return result;
}

export function diagnostic(
  reason: Reason,
  flags: readonly string[],
  ...operands: string[]
): Diagnostic {
  return { reason, flags, operands };
}

export function literal(flag: string, operand: string, twin: string | undefined): Diagnostic {
  return {
    ...diagnostic("literal", [flag, ...(twin ? [twin] : [])], operand),
    literal: { subject: flag, operand, twin },
  };
}

export function conflict(first: string, second: string, field: string): Diagnostic {
  if (first === second) return diagnostic("duplicate", [second]);
  return { ...diagnostic("sameField", []), ordered: [...(first ? [first] : []), second], field };
}

export function collision(
  first: string,
  second: string,
  held: readonly [string | undefined, string | undefined] = [undefined, undefined]
): Diagnostic {
  return {
    ...diagnostic("collision", []),
    ordered: [
      ...first.split(" "),
      ...(held[0] ? [held[0]] : []),
      ...second.split(" "),
      ...(held[1] ? [held[1]] : []),
    ],
  };
}

export function readFailure(flag: string, path: string): Diagnostic {
  return { ...diagnostic("read", [flag], path === "-" ? "stdin" : path), fixture: READ_FAILURE };
}

export function unexpected(value: string): Diagnostic {
  return diagnostic("stray", [], value);
}

function same(left: readonly string[], right: readonly string[]): boolean {
  return left.length === right.length && left.every((text, index) => text === right[index]);
}

function adjacent(message: string, tokens: readonly Atom[], left: string, right: string): boolean {
  return tokens.some((token, index) => {
    const next = tokens[index + 1];
    return (
      token.text === left &&
      next?.text === right &&
      /^\s+$/.test(message.slice(token.end, next.start))
    );
  });
}

function literalMatches(
  message: string,
  tokens: readonly Atom[],
  expected: NonNullable<Diagnostic["literal"]>
): boolean {
  const { subject, operand, twin } = expected;
  const actual = tokens.filter((token) => token.structured).map(({ text }) => text);
  if (operand === "-") {
    if (!adjacent(message, tokens, subject, operand)) return false;
    if (twin === undefined) return same(actual, [subject, "-", subject]);
    if (!adjacent(message, tokens, twin, "-")) return false;
    if (!adjacent(message, tokens, twin, "<path>")) return false;
    const subjectCount = actual.filter((token) => token === subject).length;
    const wanted = [
      subject,
      "-",
      "-",
      twin,
      "<path>",
      twin,
      "-",
      ...(subjectCount === 2 ? [subject] : []),
    ];
    return same(actual.sort(), wanted.sort());
  }
  if (twin === undefined || !adjacent(message, tokens, twin, "-")) return false;
  const at = actual.indexOf(twin);
  if (at < 0) return false;
  const opening = actual.slice(0, at);
  const closing = actual.slice(at + 2);
  return (
    (same(opening, [subject, operand]) ||
      same(opening, [operand, subject]) ||
      same(opening, [subject, operand, operand])) &&
    (closing.length === 0 || same(closing, [subject]))
  );
}

function match(message: string, expected: Diagnostic): boolean {
  let projection = message;
  if (expected.fixture !== undefined) {
    const start = message.length - expected.fixture.length;
    if (!message.endsWith(expected.fixture) || !/[:\s]$/.test(message.slice(0, start)))
      return false;
    projection = message.slice(0, start);
    if (projection.includes(expected.fixture)) return false;
  }
  const tokens = atoms(projection);
  if (expected.literal) return literalMatches(projection, tokens, expected.literal);
  if (expected.ordered) {
    const claims = tokens
      .filter(({ structured, text }) => structured || expected.ordered?.includes(text))
      .map(({ text }) => text);
    if (!same(claims, expected.ordered)) return false;
    if (expected.field === undefined) return true;
    const field = expected.field;
    const fieldCount = tokens.filter(({ text }) => text === field).length;
    const positionalClaim = expected.ordered.length === 2 && !expected.ordered[0]?.startsWith("--");
    return fieldCount === 1 || (positionalClaim && fieldCount === 2);
  }
  const wanted = [...expected.flags, ...expected.operands].sort();
  const actual = tokens
    .filter(({ structured, text }) => structured || wanted.includes(text))
    .map(({ text }) => text)
    .sort();
  return same(actual, wanted);
}

const cachedMatches = new WeakMap<Diagnostic, Map<string, boolean>>();
export function matchesDiagnostic(message: string, expected: Diagnostic): boolean {
  let results = cachedMatches.get(expected);
  if (!results) {
    results = new Map();
    cachedMatches.set(expected, results);
  }
  const previous = results.get(message);
  if (previous !== undefined) return previous;
  const matched = match(message, expected);
  results.set(message, matched);
  return matched;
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
  if (!matchesParse || !same(reads, expected.reads)) {
    throw new Error(
      `${JSON.stringify(argv)}\nexpected ${JSON.stringify(expected)}\nreceived ${JSON.stringify({ parsed, reads })}`
    );
  }
}

export const configUsage = diagnostic("config", ["--project"], "<setting>", "<value>");
