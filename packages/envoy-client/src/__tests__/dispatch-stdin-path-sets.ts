import { type DispatchToolSpec, dispatchToolSchema, dispatchToolSpecs } from "@legion/contracts";
import { z } from "zod";
import { commandFlags, commandName, type ParsedCommand, parseCommand } from "../dispatch-command";
import { NotUtf8Error } from "../dispatch-file-text";
import { realZodSchemaApi } from "../zod-schema-api";

export const noFiles = {
  readText: (path: string): string => {
    throw new Error(`unexpected read ${path}`);
  },
};

export const STDIN_SPELLINGS = ["/dev/stdin", "/dev/fd/0", "/proc/self/fd/0"] as const;
export const STDIN_OPERANDS: readonly string[] = ["-", ...STDIN_SPELLINGS];
export const PLAIN_PATH = "/dev/zero";
export const PLAIN_WORD = "plainword";
export const PAIR_WORD = "pairword";
export const LOCAL_FILE = { command: "artifact", flag: "--path" } as const;

export const proses = STDIN_SPELLINGS.flatMap((path) => [
  `${path} held the question.`,
  `Agents pass ${path} to --question.`,
  `The question was in ${path}`,
]);
export const HELD_PATHS = new Map<string, string>(
  STDIN_SPELLINGS.map((path) => [`/holds${path}`, path])
);
export const UNKNOWN_FLAG = "--no-such-flag-in-this-test";
const BARE_REFERENCE = "dispatch://DSP-1";

export function positionalContexts(command: string): string[][] {
  switch (command) {
    case "search":
      return [["plain", "words"], ...proses.map((text) => [text])];
    case "read":
    case "doc-read":
      return [
        [BARE_REFERENCE],
        ["http://example.test/issues/DSP-1"],
        ["https://example.test/issues/DSP-1"],
      ];
    case "config":
      return [
        ["list"],
        ["get"],
        ["get", "key"],
        ["set"],
        ["set", "key"],
        ["set", "key", PLAIN_WORD],
        ["unset"],
        ["unset", "key"],
      ];
    default:
      return [];
  }
}

export function positionalPrefixes(command: string): string[][] {
  return command === "search" ? [["--dry-run"]] : [[], ["a"], ["a", "b"]];
}
export const HELD = ' \t{"quote": " held "}\r\n';
export const TAILED = ' \t{"quote": " Élan "}\r\n\n  \n';
export const READ_FAILURE = "stdin fixture read failed";
export const BAD_BYTES = new Uint8Array([0x61, 0xff]);

export interface Pair {
  readonly words: readonly string[];
  readonly flag: string;
  readonly twin: string;
}

export interface LivePair extends Pair {
  readonly tool: string;
}

const PAIRS_OF_THE_SPEC_AT_D9846D8FBDEE: Readonly<Record<string, string>> = {
  issue: "title spec project parent external assignee repo due-date",
  "issue-update":
    "reason title issue status folded-into assignee remove-external-link route parent repo due-date before after",
  "issue blocker add": "issue",
  "issue blocker remove": "issue",
  claim: "issue",
  ask: "question issue project artifact ref under after responds-to urgency",
  "edit-ask": "question ask urgency",
  "resolve-ask": "reason ask kind",
  answer: "text ask edited-at",
  "resolve-comment": "comment",
  "reopen-comment": "comment",
  follow: "ask comment",
  unfollow: "ask comment",
  followers: "comment issue",
  comment:
    "quote body issue project artifact ref under after responds-to reply-to reply-to-ask turn",
  suggest: "quote replace-with body issue project artifact ref",
  "accept-suggestion": "comment",
  "reject-suggestion": "comment",
  "edit-comment": "body comment",
  "delete-comment": "comment",
  message: "body issue in-reply-to",
  "edit-message": "body message",
  "delete-message": "message",
  "send-to-agent": "body session delivery in-reply-to",
  "doc-edit": "summary issue project artifact ref",
  "doc-read": "issue project artifact ref as-of",
  "spec-form": "issue project artifact root ref",
  "request-approval": "summary issue project artifact",
  "plan-approve": "issue artifact",
  "parent-approve": "issue",
  review: "reason issue artifact verdict",
  result:
    "observed negative-control reason issue project check role verdict commit carried-from surface run retract",
  deploy: "repo program commit deployed-at url",
  deploys: "repo",
  "merge-bot-shadow": "repo day",
  "merge-bot-staging": "repo day",
  results: "issue project commit check at as-of",
  artifact: "content summary issue project name",
  "artifact-delete": "issue project artifact",
  "artifact-restore": "issue project artifact",
  "artifact-rename": "issue project artifact name",
  read: "issue project artifact ref message comment view as-of",
  search: "query project as-of",
  related: "title text project",
  "next-issue": "project",
  "delivery-rank": "project",
  issues: "project status parent label updated-since route-status",
  project: "key name default-assignee",
  "architecture-sync": "project repo",
  "architecture-source": "action project",
  "spec-source": "action project",
  "open-asks": "project as-of",
  answers: "as-of",
  api: "body path method",
  "handoff-write": "body issue phase",
  "handoff-read": "issue phase",
  steps: "issue",
  plans: "project since until",
  inbox: "as-of",
  lens: "verdict issue on kind triggered-by visibility",
  finding: "text issue lens visibility",
  risk: "heading early-warning prevention issue lens prevented-by visibility",
  requirement:
    "text check-text check-negative-control issue under node revision check-when check-surface check-run check-ci-check check-ci-repo check-branches check-subject check-procedure check-program check-runner check-selector check-job check-time-limit check-statement check-base",
  check:
    "text negative-control issue under when surface run ci-check ci-repo branches subject procedure program runner selector job time-limit statement base node revision",
  constraint: "measurement taken-where issue standard reference value visibility",
  constraints: "issue",
  pointer: "issue node kind action to from",
  lenses: "on",
  state: "issue node state",
  settle: "issue node",
  proposed: "issue",
  "premortem-convert": "issue artifact",
};
export const specPairs: readonly Pair[] = Object.entries(PAIRS_OF_THE_SPEC_AT_D9846D8FBDEE).flatMap(
  ([command, names]) =>
    names.split(" ").map((name) => ({
      words: command.split(" "),
      flag: `--${name}`,
      twin: `--${name}-file`,
    }))
);
export const pairKey = (pair: Pair) => `${pair.words.join(" ")} ${pair.flag}`;

interface SchemaNode {
  readonly type?: string;
  readonly anyOf?: readonly SchemaNode[];
  readonly properties?: Readonly<Record<string, SchemaNode>>;
}

export function declaredTextFlags(spec: DispatchToolSpec): Set<string> {
  const schema = z.toJSONSchema(dispatchToolSchema(spec, realZodSchemaApi)) as SchemaNode;
  const texts = Object.entries(schema.properties ?? {}).filter(([, node]) => {
    const kinds = (node.anyOf ?? [node]).filter((member) => member.type !== "null");
    return kinds.length === 1 && kinds[0]?.type === "string";
  });
  return new Set(texts.map(([field]) => `--${field.replaceAll("_", "-")}`));
}

export function population(): { readonly rule: LivePair[]; readonly others: string[][] } {
  const rule: LivePair[] = [];
  const others: string[][] = [];
  for (const spec of dispatchToolSpecs) {
    const flags = commandFlags(spec.name);
    const words = commandName(spec.name).split(" ");
    const command = words.join(" ");
    const texts = declaredTextFlags(spec);
    for (const flag of flags) {
      const twin = `${flag}-file`;
      const local = command === LOCAL_FILE.command && flag === LOCAL_FILE.flag;
      if (texts.has(flag) && flags.includes(twin) && !local)
        rule.push({ tool: spec.name, words, flag, twin });
      else others.push([...words, flag]);
    }
    for (const prefix of positionalPrefixes(command)) others.push([...words, ...prefix]);
  }
  return { rule, others };
}

export const label = (pair: Pair, value: string) => `${pair.words.join(" ")} ${pair.flag} ${value}`;

export function problemsNaming(parsed: ParsedCommand | undefined, ...words: string[]): string[] {
  const problems = parsed?.kind === "refused" ? parsed.problems : [];
  return problems.filter((problem) => words.every((word) => problem.includes(word)));
}

export function outcome(argv: readonly string[], value: string, mask = value): string {
  const last = argv.at(-1) ?? "";
  const forms = [[...argv, value]];
  if (last.startsWith("--")) forms.push([...argv.slice(0, -1), `${last}=${value}`]);
  const results = forms.flatMap((form) =>
    [undefined, HELD].map((held) => {
      const reads: string[] = [];
      const parsed = parseCommand(form, {
        readText: (path) => {
          reads.push(path);
          if (held === undefined) throw new Error("the test gives no file");
          return held;
        },
      });
      return { parsed, reads };
    })
  );
  return JSON.stringify(results).replaceAll(mask, "<value>");
}
interface FileParse {
  readonly parsed: ParsedCommand;
  readonly reads: readonly string[];
}

export function parseWithFiles(
  argv: readonly string[],
  reader: (path: string) => string = (path) => {
    if (path === "/fails") throw new Error(READ_FAILURE);
    if (path === "/not-utf8") throw new NotUtf8Error(BAD_BYTES);
    return HELD_PATHS.get(path) ?? HELD;
  }
): FileParse {
  const reads: string[] = [];
  const parsed = parseCommand(argv, {
    readText: (path) => {
      reads.push(path);
      return reader(path);
    },
  });
  return { parsed, reads };
}
export const PLACINGS = [
  { before: true, inline: false },
  { before: true, inline: true },
  { before: false, inline: false },
  { before: false, inline: true },
] as const;

export function placed(
  words: readonly string[],
  beside: readonly string[],
  flag: string | undefined,
  value: string,
  { before, inline }: (typeof PLACINGS)[number]
): string[] {
  const given = flag === undefined ? [value] : inline ? [`${flag}=${value}`] : [flag, value];
  return before ? [...words, ...beside, ...given] : [...words, ...given, ...beside];
}

export function besideValue(beside: readonly string[]): { flag?: string; value?: string } {
  const [first, second] = beside;
  if (first === undefined) return {};
  const eq = first.indexOf("=");
  return eq === -1
    ? { flag: first, value: second }
    : { flag: first.slice(0, eq), value: first.slice(eq + 1) };
}

function swapped(json: string, from: string, to: string): string {
  return json.replaceAll(JSON.stringify(from).slice(1, -1), JSON.stringify(to).slice(1, -1));
}

function sameStrings(actual: readonly string[], expected: readonly string[]): boolean {
  return actual.length === expected.length && actual.every((word, i) => word === expected[i]);
}

export function keptDiffers(actual: FileParse, word: FileParse, value: string): boolean {
  if (!sameStrings(actual.reads, word.reads)) return true;
  const json = JSON.stringify(actual.parsed);
  const expected = swapped(JSON.stringify(word.parsed), PAIR_WORD, value);
  if (json === expected) return false;
  return actual.parsed.kind !== "refused" || swapped(json, `'${value}'`, value) !== expected;
}

export function refusalMismatch(
  literal: FileParse,
  word: FileParse,
  pair: Pair,
  path: string,
  repeated: boolean
): string | undefined {
  if (!sameStrings(literal.reads, word.reads)) {
    return `reads ${JSON.stringify(literal.reads)}, with a word ${JSON.stringify(word.reads)}`;
  }
  if (word.parsed.kind === "help") {
    return JSON.stringify(literal.parsed) === JSON.stringify(word.parsed)
      ? undefined
      : `${JSON.stringify(literal.parsed)} where a word gives help`;
  }
  if (literal.parsed.kind !== "refused" || literal.parsed.tool !== word.parsed.tool) {
    return `${JSON.stringify(literal.parsed)} is no refusal of ${word.parsed.tool}`;
  }
  const expected = word.parsed.kind === "refused" ? [...word.parsed.problems] : [];
  const remedy = `${pair.twin} -`;
  const earlier = repeated ? expected.findIndex((problem) => problem.includes(remedy)) : -1;
  const [companionRefusal] = earlier === -1 ? [] : expected.splice(earlier, 1);
  const actual = literal.parsed.problems;
  const refusal = actual.findIndex(
    (problem) =>
      problem.includes(remedy) && (problem.includes(path) || problem === companionRefusal)
  );
  if (refusal === -1 || actual.length !== expected.length + 1) {
    return `expected one refusal naming ${path} and ${remedy}, got ${JSON.stringify(actual)}`;
  }
  if (
    !actual.every(
      (problem, i) =>
        i === refusal || problem === expected[i < refusal ? i : i - 1]?.replaceAll(PAIR_WORD, path)
    )
  ) {
    return `other problems in ${JSON.stringify(actual)}, with a word ${JSON.stringify(expected)}`;
  }
  const about = word.parsed.kind === "refused" ? word.parsed.aboutAFlag : false;
  return literal.parsed.aboutAFlag === about
    ? undefined
    : `aboutAFlag ${literal.parsed.aboutAFlag}, expected ${about}`;
}
