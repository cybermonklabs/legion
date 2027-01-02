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

interface Span {
  readonly raw: string;
  readonly text: string;
  readonly start: number;
  readonly end: number;
  readonly structured: boolean;
}

const LEADING = new Set(["'", '"', "`", "(", "[", "{"]);
const TRAILING = new Set(["'", '"', "`", ":", ",", ".", ";", ")", "]", "}"]);
const cachedSpans = new Map<string, readonly Span[]>();

function core(raw: string): string {
  let start = 0;
  let end = raw.length;
  while (start < end && LEADING.has(raw[start] as string)) start++;
  while (end > start && TRAILING.has(raw[end - 1] as string)) end--;
  return raw.slice(start, end);
}

function isStructured(raw: string, text: string): boolean {
  const bare = raw.replace(/[:,.;)\]}]+$/, "");
  const quoted = bare.length > 1 && /^["'`]/.test(bare) && bare.endsWith(bare[0] as string);
  const word = text || raw;
  return (
    quoted ||
    /^[^\w\s]*[-<]/.test(word) ||
    word.includes("--") ||
    word.includes("/") ||
    /^[A-Z][A-Z0-9]*-\d+$/.test(word)
  );
}

function spansOf(message: string): readonly Span[] {
  let result = cachedSpans.get(message);
  if (result) return result;
  result = [...message.matchAll(/\S+/g)].map((match) => {
    const raw = match[0];
    const start = match.index ?? 0;
    const text = core(raw);
    return { raw, text, start, end: start + raw.length, structured: isStructured(raw, text) };
  });
  cachedSpans.set(message, result);
  return result;
}

function renderings(text: string): string[] {
  const forms = [text, JSON.stringify(text), `'${text}'`];
  return forms.filter(
    (form, index) => form !== "" && form.trim() === form && forms.indexOf(form) === index
  );
}

function holds(span: Span, text: string): boolean {
  for (let at = 0; at + text.length <= span.raw.length; at++) {
    if (at > 0 && !LEADING.has(span.raw[at - 1] as string)) return false;
    if (
      span.raw.startsWith(text, at) &&
      [...span.raw.slice(at + text.length)].every((character) => TRAILING.has(character))
    )
      return true;
  }
  return false;
}

function holdsAny(span: Span, text: string): boolean {
  return renderings(text).some((form) => !/\s/.test(form) && holds(span, form));
}

function locate(
  message: string,
  spans: readonly Span[],
  text: string,
  used: ReadonlySet<number>
): number[] | undefined {
  for (const form of renderings(text)) {
    if (!/\s/.test(form)) continue;
    for (let first = 0; first < spans.length; first++) {
      const opening = spans[first] as Span;
      for (let at = opening.start; at < opening.end; at++) {
        if (at > opening.start && !LEADING.has(message[at - 1] as string)) break;
        if (!message.startsWith(form, at)) continue;
        const stop = at + form.length;
        const last = spans.findIndex(({ start, end }) => start < stop && stop <= end);
        const closing = spans[last];
        if (closing === undefined) continue;
        const tail = message.slice(stop, closing.end);
        const covered = Array.from({ length: last - first + 1 }, (_, index) => first + index);
        if (
          [...tail].every((character) => TRAILING.has(character)) &&
          covered.every((index) => !used.has(index))
        )
          return covered;
      }
    }
  }
  return undefined;
}

function consumes(message: string, spans: readonly Span[], wanted: readonly string[]): boolean {
  const used = new Set<number>();
  const single: string[] = [];
  for (const text of wanted) {
    if (renderings(text).some((form) => !/\s/.test(form))) {
      single.push(text);
      continue;
    }
    const covered = locate(message, spans, text, used);
    if (covered === undefined) return false;
    for (const index of covered) used.add(index);
  }
  const owner = new Map<number, number>();
  const assign = (item: number, seen: Set<number>): boolean => {
    for (let index = 0; index < spans.length; index++) {
      if (
        used.has(index) ||
        seen.has(index) ||
        !holdsAny(spans[index] as Span, single[item] as string)
      )
        continue;
      seen.add(index);
      const previous = owner.get(index);
      if (previous === undefined || assign(previous, seen)) {
        owner.set(index, item);
        return true;
      }
    }
    return false;
  };
  if (!single.every((_, item) => assign(item, new Set()))) return false;
  return spans.every(
    (span, index) =>
      used.has(index) ||
      owner.has(index) ||
      (!span.structured && !wanted.some((text) => holdsAny(span, text)))
  );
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

function adjacent(spans: readonly Span[], left: string, right: string): boolean {
  return spans.some((span, index) => span.text === left && spans[index + 1]?.text === right);
}

function literalMatches(
  spans: readonly Span[],
  expected: NonNullable<Diagnostic["literal"]>
): boolean {
  const { subject, operand, twin } = expected;
  const actual = spans.filter((span) => span.structured).map(({ text }) => text);
  if (operand === "-") {
    if (!adjacent(spans, subject, operand)) return false;
    if (twin === undefined) return same(actual, [subject, "-", subject]);
    if (!adjacent(spans, twin, "-")) return false;
    if (!adjacent(spans, twin, "<path>")) return false;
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
  if (twin === undefined || !adjacent(spans, twin, "-")) return false;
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
  const spans = spansOf(projection);
  if (expected.literal) return literalMatches(spans, expected.literal);
  if (expected.ordered) {
    const ordered = expected.ordered;
    const claims = spans
      .filter(({ structured, text }) => structured || ordered.includes(text))
      .map(({ text }) => text);
    if (!same(claims, ordered)) return false;
    if (expected.field === undefined) return true;
    const field = expected.field;
    const fieldCount = spans.filter(({ text }) => text === field).length;
    const positionalClaim = ordered.length === 2 && !ordered[0]?.startsWith("--");
    return fieldCount === 1 || (positionalClaim && fieldCount === 2);
  }
  return consumes(projection, spans, [...expected.flags, ...expected.operands]);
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
