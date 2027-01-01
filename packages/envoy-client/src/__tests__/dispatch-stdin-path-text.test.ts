import { afterAll, beforeAll, beforeEach, describe, expect, test } from "bun:test";
import { join } from "node:path";
import { type DispatchToolSpec, dispatchToolSchema, dispatchToolSpecs } from "@legion/contracts";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { z } from "zod";
import { runDispatchCli } from "../dispatch-cli";
import {
  commandFlags,
  commandFlagTable,
  commandName,
  type ParsedCommand,
  parseCommand,
  toolForCommand,
} from "../dispatch-command";
import { realZodSchemaApi } from "../zod-schema-api";
import { asksWhoami, WHOAMI_NO_CUT } from "./whoami-stand-in";

const noFiles = {
  readText: (path: string): string => {
    throw new Error(`unexpected read ${path}`);
  },
};

const STDIN_SPELLINGS = ["/dev/stdin", "/dev/fd/0", "/proc/self/fd/0"] as const;
const STDIN_OPERANDS: readonly string[] = ["-", ...STDIN_SPELLINGS];
const PLAIN_PATH = "/dev/zero";
const PLAIN_WORD = "plainword";
const PAIR_WORD = "pairword";
const KEPT_BESIDE = STDIN_SPELLINGS.flatMap((path) => [
  `${path} appears in this text.`,
  `The text was in ${path}`,
  JSON.stringify(path),
]);
const LOCAL_FILE = { command: "artifact", flag: "--path" } as const;

const prose =
  "Agents pass /dev/stdin to --question and the Inbox shows the path. Should dispatch ask refuse it?";
const proses = STDIN_SPELLINGS.flatMap((path) => [
  `${path} held the question.`,
  `Agents pass ${path} to --question.`,
  `The question was in ${path}`,
]);
const HELD_PATHS = new Map<string, string>(STDIN_SPELLINGS.map((path) => [`/holds${path}`, path]));
const UNKNOWN_FLAG = "--no-such-flag-in-this-test";
const BARE_REFERENCE = "dispatch://DSP-1";

function positionalContexts(command: string): string[][] {
  switch (command) {
    case "search":
      return [[PLAIN_WORD], ["plain", "words"], ...proses.map((text) => [text])];
    case "read":
    case "doc-read":
      return [[BARE_REFERENCE], ["https://example.test/issues/DSP-1"]];
    case "config":
      return [["set"], ["set", "key"], ["set", "key", PLAIN_WORD]];
    default:
      return [];
  }
}

function positionalPrefixes(command: string): string[][] {
  return command === "search" ? [["--dry-run"]] : [[], ["a"], ["a", "b"]];
}
const HELD = '{"quote": " held "}\n';
const TAILED = '{"quote": " Élan "}\r\n\n  \n';

interface Pair {
  readonly words: readonly string[];
  readonly flag: string;
  readonly twin: string;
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
const specPairs: readonly Pair[] = Object.entries(PAIRS_OF_THE_SPEC_AT_D9846D8FBDEE).flatMap(
  ([command, names]) =>
    names.split(" ").map((name) => ({
      words: command.split(" "),
      flag: `--${name}`,
      twin: `--${name}-file`,
    }))
);
const pairKey = (pair: Pair) => `${pair.words.join(" ")} ${pair.flag}`;

interface SchemaNode {
  readonly type?: string;
  readonly anyOf?: readonly SchemaNode[];
  readonly properties?: Readonly<Record<string, SchemaNode>>;
}

function declaredTextFlags(spec: DispatchToolSpec): Set<string> {
  const schema = z.toJSONSchema(dispatchToolSchema(spec, realZodSchemaApi)) as SchemaNode;
  const texts = Object.entries(schema.properties ?? {}).filter(([, node]) => {
    const kinds = (node.anyOf ?? [node]).filter((member) => member.type !== "null");
    return kinds.length === 1 && kinds[0]?.type === "string";
  });
  return new Set(texts.map(([field]) => `--${field.replaceAll("_", "-")}`));
}

function population(): { readonly rule: Pair[]; readonly others: string[][] } {
  const rule: Pair[] = [];
  const others: string[][] = [];
  for (const spec of dispatchToolSpecs) {
    const flags = commandFlags(spec.name);
    const words = commandName(spec.name).split(" ");
    const command = words.join(" ");
    const texts = declaredTextFlags(spec);
    for (const flag of flags) {
      const twin = `${flag}-file`;
      const local = command === LOCAL_FILE.command && flag === LOCAL_FILE.flag;
      if (texts.has(flag) && flags.includes(twin) && !local) rule.push({ words, flag, twin });
      else others.push([...words, flag]);
    }
    for (const prefix of positionalPrefixes(command)) others.push([...words, ...prefix]);
  }
  return { rule, others };
}

const label = (pair: Pair, value: string) => `${pair.words.join(" ")} ${pair.flag} ${value}`;

function problemsNaming(parsed: ParsedCommand | undefined, ...words: string[]): string[] {
  const problems = parsed?.kind === "refused" ? parsed.problems : [];
  return problems.filter((problem) => words.every((word) => problem.includes(word)));
}

function outcome(argv: readonly string[], value: string, mask = value): string {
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

function parseWithFiles(argv: readonly string[]): FileParse {
  const reads: string[] = [];
  const parsed = parseCommand(argv, {
    readText: (path) => {
      reads.push(path);
      return HELD_PATHS.get(path) ?? HELD;
    },
  });
  return { parsed, reads };
}

function oneArgumentBeside(words: readonly string[], proseTurn?: number): string[][] {
  const command = words.join(" ");
  const tool = toolForCommand(command);
  const values = [PLAIN_WORD, ...STDIN_OPERANDS, ...HELD_PATHS.keys()];
  return [
    [],
    ["DSP-1"],
    [UNKNOWN_FLAG],
    [UNKNOWN_FLAG, "x"],
    [`${UNKNOWN_FLAG}=x`],
    ...positionalContexts(command),
    ...(tool === undefined ? ["--dry-run"] : commandFlags(tool)).flatMap((flag, flagIndex) => {
      const proseValues =
        proseTurn === undefined
          ? proses
          : [0, 1, 2].map((position) => {
              const spelling = (proseTurn + flagIndex + position) % STDIN_SPELLINGS.length;
              return proses[spelling * 3 + position] as string;
            });
      return [
        [flag],
        ...[...values, ...proseValues].flatMap((value) => [[flag, value], [`${flag}=${value}`]]),
      ];
    }),
  ];
}

const PLACINGS = [
  { before: true, inline: false },
  { before: true, inline: true },
  { before: false, inline: false },
  { before: false, inline: true },
] as const;

function placed(
  words: readonly string[],
  beside: readonly string[],
  flag: string | undefined,
  value: string,
  { before, inline }: (typeof PLACINGS)[number]
): string[] {
  const given = flag === undefined ? [value] : inline ? [`${flag}=${value}`] : [flag, value];
  return before ? [...words, ...beside, ...given] : [...words, ...given, ...beside];
}

function besideValue(beside: readonly string[]): { flag?: string; value?: string } {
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

function keptDiffers(actual: FileParse, word: FileParse, value: string): boolean {
  if (!sameStrings(actual.reads, word.reads)) return true;
  const json = JSON.stringify(actual.parsed);
  const normalized = actual.parsed.kind === "refused" ? swapped(json, `'${value}'`, value) : json;
  return normalized !== swapped(JSON.stringify(word.parsed), PAIR_WORD, value);
}

function refusalMismatch(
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

function pairsBeside(pairs: readonly Pair[], placings: readonly (typeof PLACINGS)[number][]) {
  let refused = 0;
  let kept = 0;
  for (const [pairIndex, pair] of pairs.entries()) {
    for (const [index, beside] of oneArgumentBeside(pair.words, pairIndex).entries()) {
      const given = besideValue(beside);
      const repeated =
        given.flag === pair.flag &&
        given.value !== undefined &&
        STDIN_OPERANDS.includes(given.value);
      for (const placing of placings) {
        const word = parseWithFiles(placed(pair.words, beside, pair.flag, PAIR_WORD, placing));
        for (const path of STDIN_SPELLINGS) {
          const argv = placed(pair.words, beside, pair.flag, path, placing);
          const mismatch = refusalMismatch(parseWithFiles(argv), word, pair, path, repeated);
          if (mismatch !== undefined) throw new Error(`${JSON.stringify(argv)}: ${mismatch}`);
          refused += 1;
        }
        const turn = PLACINGS.indexOf(placing);
        const rotated = KEPT_BESIDE[(pairIndex + index + turn) % KEPT_BESIDE.length] as string;
        for (const value of beside.length === 0 ? KEPT_BESIDE : [rotated]) {
          const argv = placed(pair.words, beside, pair.flag, value, placing);
          const actual = parseWithFiles(argv);
          if (keptDiffers(actual, word, value)) {
            throw new Error(`${JSON.stringify(argv)}: ${JSON.stringify(actual)}`);
          }
          kept += 1;
        }
      }
    }
  }
  return { refused, kept };
}

describe("a text flag whose whole value is a stdin path", () => {
  const { rule } = population();

  test("every text pair refuses every spelling, as a separate value and after =, with and without a later --dry-run, with one problem that names the path and its own twin", () => {
    expect(rule.length).toBeGreaterThan(100);
    for (const pair of rule) {
      for (const path of STDIN_SPELLINGS) {
        for (const argv of [[pair.flag, path], [`${pair.flag}=${path}`]].flatMap((given) => [
          [...pair.words, ...given],
          [...pair.words, ...given, "--dry-run"],
        ])) {
          const reads: string[] = [];
          const parsed = parseCommand(argv, {
            readText: (path) => {
              reads.push(path);
              throw new Error("the test gives no file");
            },
          });
          expect(reads, argv.join(" ")).toEqual([]);
          const problems = parsed.kind === "refused" ? parsed.problems : [];
          expect(parsed, argv.join(" ")).toMatchObject({ kind: "refused", aboutAFlag: false });
          expect(problems, argv.join(" ")).toHaveLength(1);
          expect(problemsNaming(parsed, path, `${pair.twin} -`), argv.join(" ")).toEqual(problems);
        }
      }
    }
  });

  test("a stdin path as the only word of search is refused as its --query is", () => {
    for (const path of STDIN_SPELLINGS) {
      const parsed = parseCommand(["search", path], noFiles);
      expect(parsed).toMatchObject({ kind: "refused", aboutAFlag: false });
      expect(problemsNaming(parsed, path, "--query-file -")).toHaveLength(1);
      expect(parsed).toEqual(parseCommand(["search", "--query", path], noFiles));
    }
  });

  test("search's leading words follow the query pair beside flags and stay text when another leading word joins them", () => {
    const pair = rule.find(({ words, flag }) => words[0] === "search" && flag === "--query");
    if (pair === undefined) throw new Error("search --query is missing from the text pairs");
    for (const beside of oneArgumentBeside(pair.words)) {
      if (beside.length === 0 || beside[0]?.startsWith("--")) {
        const word = parseWithFiles([...pair.words, PAIR_WORD, ...beside]);
        const given = besideValue(beside);
        const repeated = given.flag === pair.flag && STDIN_OPERANDS.includes(given.value ?? "");
        for (const path of STDIN_SPELLINGS) {
          const argv = [...pair.words, path, ...beside];
          expect(
            refusalMismatch(parseWithFiles(argv), word, pair, path, repeated),
            argv.join(" ")
          ).toBeUndefined();
        }
        for (const value of KEPT_BESIDE) {
          const argv = [...pair.words, value, ...beside];
          expect(keptDiffers(parseWithFiles(argv), word, value), argv.join(" ")).toBe(false);
        }
      } else {
        for (const path of STDIN_SPELLINGS) {
          for (const queryWords of [
            [path, ...beside],
            [...beside, path],
          ]) {
            const argv = [...pair.words, ...queryWords];
            expect(parseWithFiles(argv), argv.join(" ")).toEqual({
              parsed: {
                kind: "call",
                tool: "dispatch_search",
                args: { query: queryWords.join(" ") },
                dryRun: false,
              },
              reads: [],
            });
          }
        }
      }
    }
  });

  test("read and doc-read take a leading reference as their --ref", () => {
    for (const command of ["read", "doc-read"]) {
      for (const reference of positionalContexts(command)) {
        const explicit = parseWithFiles([command, "--ref", ...reference]);
        expect(explicit).toMatchObject({
          parsed: { kind: "call", args: { ref: reference[0] }, dryRun: false },
          reads: [],
        });
        expect(parseWithFiles([command, ...reference])).toEqual(explicit);
      }
    }
  });

  test("both text pairs of a command are refused, each naming its own twin, when both take a stdin path", () => {
    let checked = 0;
    for (const pair of rule) {
      const other = rule.find(
        (candidate) =>
          candidate.words.join(" ") === pair.words.join(" ") && candidate.flag !== pair.flag
      );
      if (other === undefined) continue;
      for (const path of STDIN_SPELLINGS) {
        const both = [...pair.words, other.flag, path, pair.flag, path];
        const parsed = parseCommand(both, noFiles);
        expect(parsed.kind === "refused" ? parsed.problems : [], both.join(" ")).toHaveLength(2);
        for (const twin of [other.twin, pair.twin]) {
          expect(problemsNaming(parsed, path, `${twin} -`), both.join(" ")).toHaveLength(1);
        }
        checked += 1;
      }
    }
    expect(checked).toBeGreaterThan(100);
  });

  test("every declared text flag whose bare - refusal names a -file twin declares that twin, so its pair is tested", () => {
    let pointed = 0;
    for (const spec of dispatchToolSpecs) {
      const flags = commandFlags(spec.name);
      const words = commandName(spec.name).split(" ");
      for (const flag of declaredTextFlags(spec)) {
        if (!flags.includes(flag)) continue;
        const parsed = parseCommand([...words, flag, "-"], noFiles);
        if (problemsNaming(parsed, `${flag}-file -`).length === 0) continue;
        pointed += 1;
        expect(flags, `${words.join(" ")} ${flag}`).toContain(`${flag}-file`);
      }
    }
    expect(pointed).toBe(rule.length);
  });

  test("every pair of the spec's table at d9846d8fbdee is a text pair of this head", () => {
    expect(specPairs).toHaveLength(284);
    const found = new Set(rule.map(pairKey));
    expect(
      specPairs.map(pairKey).filter((key) => !found.has(key)),
      "pairs of the spec that this head lacks"
    ).toEqual([]);
  });

  test("any two arguments of a command that would each read stdin, the same flag twice among them, are refused, with one problem that names both where they set different fields, and stdin is read at most once, in either order, as a separate value or after =", () => {
    let checked = 0;
    for (const spec of dispatchToolSpecs) {
      const words = commandName(spec.name).split(" ");
      const flags = commandFlags(spec.name);
      const uploads = flags.filter(
        (flag) =>
          flag === "--image" || (words.join(" ") === LOCAL_FILE.command && flag === LOCAL_FILE.flag)
      );
      const readers = [
        ...flags
          .filter((flag) => flag.endsWith("-file"))
          .flatMap((flag) => STDIN_OPERANDS.map((value) => [flag, value] as const)),
        ...uploads.flatMap((flag) => STDIN_SPELLINGS.map((path) => [flag, path] as const)),
        ...(flags.includes(`${LOCAL_FILE.flag}-file`) && words.join(" ") === LOCAL_FILE.command
          ? [...HELD_PATHS.keys()].map((path) => [`${LOCAL_FILE.flag}-file`, path] as const)
          : []),
      ].map(([flag, value]) => {
        const argv = [...words, flag, value];
        const { parsed } = parseWithFiles(argv);
        if (parsed.kind !== "call" || Object.keys(parsed.args).length !== 1) {
          throw new Error(
            `${JSON.stringify(argv)} did not set one field: ${JSON.stringify(parsed)}`
          );
        }
        return { flag, value, field: Object.keys(parsed.args)[0] };
      });
      for (const { flag: first, value: one, field: firstField } of readers) {
        for (const { flag: second, value: other, field: secondField } of readers) {
          for (const turn of [0, 1, 2, 3]) {
            const argv = [
              ...words,
              ...(turn % 2 === 0 ? [first, one] : [`${first}=${one}`]),
              ...(turn < 2 ? [second, other] : [`${second}=${other}`]),
            ];
            const { parsed, reads } = parseWithFiles(argv);
            const names = [`${first} ${one}`, `${second} ${other}`];
            const both =
              parsed.kind === "refused"
                ? parsed.problems.filter((problem) => names.every((name) => problem.includes(name)))
                : [];
            const stdinReads = reads.filter((path) => STDIN_OPERANDS.includes(path));
            const same = firstField === secondField;
            if (stdinReads.length > 1 || (same ? parsed.kind !== "refused" : both.length !== 1)) {
              throw new Error(`${JSON.stringify(argv)}: ${JSON.stringify({ parsed, reads })}`);
            }
            checked += 1;
          }
        }
      }
    }
    expect(checked).toBeGreaterThan(120_000);
  });
});

describe("outside the text pairs, a stdin path parses like any other path", () => {
  const { rule, others } = population();
  const asking = ["ask", "--issue", "INFRA-6037", "--question", "What next?", "--dry-run"];

  test("every other flag and every positional slot treats each stdin spelling as it treats /dev/zero", () => {
    expect(others.length).toBeGreaterThan(100);
    for (const argv of others) {
      const plain = outcome(argv, PLAIN_PATH);
      for (const path of STDIN_SPELLINGS) {
        expect(outcome(argv, path), `${argv.join(" ")} ${path}`).toBe(plain);
      }
    }
  });

  test("a plain path parses like a plain word, and inline JSON flags require paths to be quoted strings", () => {
    const jsonFlags = new Set(
      dispatchToolSpecs.flatMap((spec) =>
        commandFlagTable(spec.name).flatMap(({ flag }) => {
          const [name, operand] = flag.split(" ");
          return operand !== undefined && /^--.+-json$/.test(name ?? "")
            ? [`${commandName(spec.name)} ${name}`]
            : [];
        })
      )
    );
    expect(jsonFlags.has("ask --anchor-json")).toBe(true);
    for (const argv of others) {
      const flag = argv.at(-1) ?? "";
      const json = jsonFlags.has(argv.join(" "));
      const path = json ? JSON.stringify(PLAIN_PATH) : PLAIN_PATH;
      const word = json ? JSON.stringify(PLAIN_WORD) : PLAIN_WORD;
      expect(outcome(argv, path, PLAIN_PATH), argv.join(" ")).toBe(outcome(argv, word, PLAIN_WORD));
      if (!json) continue;

      const prefix = argv.slice(0, -1);
      for (const spelling of [PLAIN_PATH, ...STDIN_SPELLINGS]) {
        for (const form of [
          (value: string) => [...argv, value],
          (value: string) => [...prefix, `${flag}=${value}`],
        ]) {
          const bare = form(spelling);
          const refused = parseWithFiles(bare);
          const invalidJson = problemsNaming(refused.parsed, flag).some((problem) =>
            /\bjson\b/i.test(problem.replaceAll(flag, ""))
          );
          expect(invalidJson, JSON.stringify({ bare, parsed: refused.parsed })).toBe(true);
          expect(refused.reads, JSON.stringify(bare)).toEqual([]);

          const quoted = form(JSON.stringify(spelling));
          const kept = parseWithFiles(quoted);
          const values =
            kept.parsed.kind === "call" ? Object.values(kept.parsed.args) : kept.parsed;
          expect(values, JSON.stringify(quoted)).toEqual([spelling]);
          expect(kept.reads, JSON.stringify(quoted)).toEqual([]);
        }
      }
    }
  });

  test("ask --option given a stdin path, before or after --question-file -, is a call that reads stdin once", () => {
    for (const path of STDIN_SPELLINGS) {
      for (const argv of [
        ["ask", "--issue", "DSP-1", "--option", path, "--question-file", "-"],
        ["ask", "--issue", "DSP-1", "--question-file", "-", "--option", path],
      ]) {
        const reads: string[] = [];
        const parsed = parseCommand(argv, {
          readText: (file) => {
            reads.push(file);
            return "Which option?";
          },
        });
        expect(reads, argv.join(" ")).toEqual(["-"]);
        expect(parsed, argv.join(" ")).toEqual({
          kind: "call",
          tool: "dispatch_ask",
          args: { issue: "DSP-1", options: [{ label: path }], question: "Which option?" },
          dryRun: false,
        });
      }
    }
  });

  test("control: the same comparison tells every text pair apart", () => {
    for (const pair of rule) {
      const argv = [...pair.words, pair.flag];
      expect(outcome(argv, "/dev/stdin"), label(pair, "")).not.toBe(outcome(argv, PLAIN_PATH));
    }
  });

  test("artifact --path /dev/stdin is a call that uploads stdin", () => {
    expect(
      parseCommand(
        ["artifact", "--issue", "DSP-1", "--name", "notes", "--path", "/dev/stdin"],
        noFiles
      )
    ).toEqual({
      kind: "call",
      tool: "dispatch_artifact",
      args: { issue: "DSP-1", name: "notes", path: "/dev/stdin" },
      dryRun: false,
    });
  });

  test("ask --option keeps a word, a plain path and each stdin spelling as its last label, as a separate value and after =", () => {
    for (const last of ["C", PLAIN_PATH, ...STDIN_SPELLINGS]) {
      for (const given of [["--option", last], [`--option=${last}`]]) {
        const argv = [...asking, "--option", "A", "--option", "B", ...given];
        expect(parseCommand(argv, noFiles), argv.join(" ")).toEqual({
          kind: "call",
          tool: "dispatch_ask",
          args: {
            issue: "INFRA-6037",
            question: "What next?",
            options: [{ label: "A" }, { label: "B" }, { label: last }],
          },
          dryRun: true,
        });
      }
    }
  });

  test("ask --anchor-json-file decodes what it reads through - and each stdin spelling, as a separate value and after =", () => {
    for (const path of STDIN_OPERANDS) {
      for (const given of [["--anchor-json-file", path], [`--anchor-json-file=${path}`]]) {
        const argv = [...asking, ...given];
        const reads: string[] = [];
        const parsed = parseCommand(argv, {
          readText: (file) => {
            reads.push(file);
            return '{"artifact":"design","quote":"keep"}\n';
          },
        });
        expect(reads, argv.join(" ")).toEqual([path]);
        expect(parsed, argv.join(" ")).toEqual({
          kind: "call",
          tool: "dispatch_ask",
          args: {
            issue: "INFRA-6037",
            question: "What next?",
            anchor: { artifact: "design", quote: "keep" },
          },
          dryRun: true,
        });
      }
    }
  });
});

describe("a planted spec built from fresh schemas, parsed by the real parser in a fresh process", () => {
  test("its text pair gets the rule, its other flags take a valid value and treat a stdin path as a path, and both file twins read stdin", () => {
    const values = [...STDIN_SPELLINGS, PLAIN_PATH];
    const others = ["--shape-json", "--shape-json-file", "--tag", "--count"];
    const beside = ["--shape-json", "--tag", "--count"];
    const script = `
      import { dispatchToolSpecs } from ${JSON.stringify(Bun.resolveSync("@legion/contracts", import.meta.dir))};
      import { parseCommand } from ${JSON.stringify(join(import.meta.dir, "..", "dispatch-command.ts"))};
      dispatchToolSpecs.push({
        name: "dispatch_planted",
        order: 1e9,
        description: "A planted command.",
        example: {},
        arguments: (z) => ({
          note: z.string().describe("A planted note."),
          note_json: z.string().describe("A planted text whose name ends in json."),
          shape: z.object({ quote: z.string() }).describe("A planted shape."),
          tags: z.array(z.string()).describe("Planted tags."),
          count: z.number().describe("A planted count."),
        }),
      });
      const run = (argv, held) => {
        const reads = [];
        const parsed = parseCommand(argv, {
          readText: (path) => {
            reads.push(path);
            if (path === "-" && held !== undefined) return held;
            throw new Error("the test gives no file");
          },
        });
        return { parsed, reads };
      };
      const cases = {};
      for (const value of ${JSON.stringify(values)}) {
        for (const flag of ["--note", "--note-json", ...${JSON.stringify(others)}]) cases[flag + " " + value] = run(["planted", flag, value]);
      }
      for (const value of ${JSON.stringify(values)}) {
        for (const flag of ${JSON.stringify(beside)}) {
          cases["before " + flag + " " + value] = run(["planted", flag, value, "--note-file", "-"], "held");
          cases["after " + flag + " " + value] = run(["planted", "--note-file", "-", flag, value], "held");
        }
      }
      cases.valid = run(["planted", "--shape-json", '{"quote":"x"}', "--tag", "x", "--count", "1"]);
      cases["--note-file -"] = run(["planted", "--note-file", "-"], "/dev/stdin");
      cases["--note-json-file -"] = run(["planted", "--note-json-file", "-"], "/dev/stdin");
      cases["--shape-json-file -"] = run(["planted", "--shape-json-file", "-"], '{"quote":"/dev/stdin"}');
      process.stdout.write(JSON.stringify(cases));
    `;
    const child = Bun.spawnSync([process.execPath, "-e", script], {
      env: { PATH: process.env.PATH ?? "", ...bunCacheOff },
      timeout: 30_000,
    });
    expect(child.stderr.toString()).toBe("");
    expect(child.exitCode).toBe(0);
    const cases = JSON.parse(child.stdout.toString()) as Record<
      string,
      { parsed: ParsedCommand; reads: string[] }
    >;
    expect(cases.valid?.parsed).toEqual({
      kind: "call",
      tool: "dispatch_planted",
      args: { shape: { quote: "x" }, tags: ["x"], count: 1 },
      dryRun: false,
    });
    const masked = (flag: string, value: string) =>
      JSON.stringify(cases[`${flag} ${value}`]).split(value).join("<value>");
    for (const path of STDIN_SPELLINGS) {
      for (const flag of ["--note", "--note-json"]) {
        const refused = cases[`${flag} ${path}`]?.parsed;
        expect(refused?.kind, `${flag} ${path}`).toBe("refused");
        expect(problemsNaming(refused, path, `${flag}-file -`), `${flag} ${path}`).toHaveLength(1);
      }
      for (const flag of others) {
        expect(masked(flag, path), `${flag} ${path}`).toBe(masked(flag, PLAIN_PATH));
      }
      for (const flag of beside) {
        for (const order of ["before", "after"]) {
          expect(masked(`${order} ${flag}`, path), `${flag} ${path} ${order} --note-file -`).toBe(
            masked(`${order} ${flag}`, PLAIN_PATH)
          );
        }
      }
      for (const order of ["before", "after"]) {
        expect(cases[`${order} --tag ${path}`], `--tag ${path} ${order} --note-file -`).toEqual({
          parsed: {
            kind: "call",
            tool: "dispatch_planted",
            args: { tags: [path], note: "held" },
            dryRun: false,
          },
          reads: ["-"],
        });
      }
    }
    expect(cases["--note-file -"]?.parsed).toEqual({
      kind: "call",
      tool: "dispatch_planted",
      args: { note: "/dev/stdin" },
      dryRun: false,
    });
    expect(cases["--note-json-file -"]?.parsed).toEqual({
      kind: "call",
      tool: "dispatch_planted",
      args: { note_json: "/dev/stdin" },
      dryRun: false,
    });
    expect(cases["--shape-json-file -"]?.parsed).toEqual({
      kind: "call",
      tool: "dispatch_planted",
      args: { shape: { quote: "/dev/stdin" } },
      dryRun: false,
    });
  });
});

describe("values that still pass", () => {
  const { rule } = population();

  test("every text pair keeps prose that starts, holds or ends with a stdin path, as a separate value and after =", () => {
    for (const pair of rule) {
      for (const text of proses) {
        for (const argv of [
          [...pair.words, pair.flag, text],
          [...pair.words, `${pair.flag}=${text}`],
        ]) {
          const parsed = parseCommand(argv, noFiles);
          expect(
            parsed.kind === "call" ? Object.values(parsed.args) : parsed,
            argv.join(" ")
          ).toEqual([text]);
        }
      }
    }
  });

  test("every text pair keeps a whole value that is another path, a stdin spelling with space around it, a near spelling, or lines of prose with a stdin path on one of them, as a separate value and after =", () => {
    const values = [PLAIN_PATH, "/dev/fd/3", "/proc/self/fd/1", "/dev/stdout", "/dev/stderr"];
    values.push(" /dev/stdin", "/dev/fd/0 ", "/proc/self/fd/0\n");
    values.push("/DEV/STDIN", "/dev//stdin", "/dev/stdin/", "dev/stdin", "internal/stdin");
    values.push("/dev/fd/00", "/proc/thread-self/fd/0", "Run this:\n/dev/stdin\nthen stop.");
    for (const pair of rule) {
      for (const text of values) {
        for (const argv of [
          [...pair.words, pair.flag, text],
          [...pair.words, `${pair.flag}=${text}`],
        ]) {
          const parsed = parseCommand(argv, noFiles);
          expect(
            parsed.kind === "call" ? Object.values(parsed.args) : parsed,
            JSON.stringify(argv)
          ).toEqual([text]);
        }
      }
    }
  });

  test("every text pair's file twin reads stdin once through - and through each stdin spelling, and sends what it holds, even a stdin path", () => {
    for (const pair of rule) {
      for (const value of ["-", ...STDIN_SPELLINGS]) {
        for (const argv of [
          [...pair.words, pair.twin, value],
          [...pair.words, `${pair.twin}=${value}`],
        ]) {
          const reads: string[] = [];
          const parsed = parseCommand(argv, {
            readText: (path) => {
              reads.push(path);
              return "/dev/stdin";
            },
          });
          expect(reads, argv.join(" ")).toEqual([value]);
          expect(
            parsed.kind === "call" ? Object.values(parsed.args) : parsed,
            argv.join(" ")
          ).toEqual(["/dev/stdin"]);
        }
      }
    }
  });

  test("every -file flag reads each stdin spelling as it reads -, and keeps what it read", () => {
    let flags = 0;
    for (const spec of dispatchToolSpecs) {
      const words = commandName(spec.name).split(" ");
      for (const flag of commandFlags(spec.name).filter((name) => name.endsWith("-file"))) {
        flags += 1;
        const given = (value: string) => {
          const reads: string[] = [];
          const parsed = parseCommand([...words, flag, value], {
            readText: (path) => {
              reads.push(path);
              return HELD;
            },
          });
          return { parsed, reads };
        };
        const dash = given("-");
        expect(dash.reads, `${words.join(" ")} ${flag} -`).toEqual(["-"]);
        for (const path of STDIN_SPELLINGS) {
          const named = given(path);
          expect(named.reads, `${words.join(" ")} ${flag} ${path}`).toEqual([path]);
          expect(named.parsed, `${words.join(" ")} ${flag} ${path}`).toEqual(dash.parsed);
        }
      }
    }
    expect(flags).toBeGreaterThan(100);
  });

  test("every -file flag keeps a payload that ends in two spaces and a newline, read through - and each stdin spelling, as a separate value and after =", () => {
    const sendable: unknown[][] = [[TAILED], [{ quote: " Élan " }]];
    const kept = { text: 0, json: 0 };
    for (const spec of dispatchToolSpecs) {
      const words = commandName(spec.name).split(" ");
      for (const flag of commandFlags(spec.name).filter((name) => name.endsWith("-file"))) {
        for (const path of STDIN_OPERANDS) {
          for (const argv of [
            [...words, flag, path],
            [...words, `${flag}=${path}`],
          ]) {
            const reads: string[] = [];
            const parsed = parseCommand(argv, {
              readText: (file) => {
                reads.push(file);
                return TAILED;
              },
            });
            expect(reads, argv.join(" ")).toEqual([path]);
            const values = parsed.kind === "call" ? Object.values(parsed.args) : [parsed];
            expect(sendable, JSON.stringify(argv)).toContainEqual(values);
            if (values[0] === TAILED) kept.text += 1;
            else kept.json += 1;
          }
        }
      }
    }
    expect(kept.text).toBeGreaterThan(800);
    expect(kept.json).toBeGreaterThan(0);
  });
});

const makeDirectory = temporaryDirectories("dispatch-stdin-path-text");
const TOKEN = fixtureSecret("dsp");
const ASK_ID = "11111111-1111-4111-8111-111111111111";
const ARTIFACT_ID = "22222222-2222-4222-8222-222222222222";
const lookups: Record<string, unknown> = {
  [`/api/v1/asks/${ASK_ID}`]: {
    ask: { id: ASK_ID, issue_key: "INFRA-6037", kind: "question" },
    replies: [],
    edits: [],
    answers: [],
    followers: [],
  },
  "/api/v1/issues/INFRA-6037": {
    key: "INFRA-6037",
    primary_artifact_id: ARTIFACT_ID,
    artifacts: [{ id: ARTIFACT_ID, name: "spec.md", slug: "spec", kind: "doc", primary: true }],
  },
};
interface Recorded {
  readonly line: string;
  readonly fields: Readonly<Record<string, unknown>>;
}
function bodyFields(text: string): Record<string, unknown> {
  if (text === "") return {};
  try {
    const value: unknown = JSON.parse(text);
    return typeof value === "object" && value !== null
      ? (value as Record<string, unknown>)
      : { "<raw body>": text };
  } catch {
    return { "<raw body>": text };
  }
}
const requests: Recorded[] = [];
let serverPort = 0;
let stopServer = (): void => {};
beforeAll(() => {
  const server = Bun.serve({
    port: 0,
    fetch: async (request: Request) => {
      const url = new URL(request.url);
      requests.push({
        line: `${request.method} ${url.pathname}`,
        fields: { ...Object.fromEntries(url.searchParams), ...bodyFields(await request.text()) },
      });
      if (asksWhoami(url.pathname)) return Response.json(WHOAMI_NO_CUT);
      const answer = request.method === "GET" ? lookups[url.pathname] : undefined;
      if (answer !== undefined) return Response.json(answer);
      return Response.json(
        { code: "TEST_REFUSED", error: "the test server takes no write" },
        { status: 400 }
      );
    },
  });
  serverPort = server.port ?? 0;
  stopServer = () => server.stop(true);
});
afterAll(() => stopServer());

let stateDir = "";
beforeEach(() => {
  requests.length = 0;
  stateDir = makeDirectory();
});

async function run(argv: readonly string[], stdin?: string) {
  let stdout = "";
  let stderr = "";
  const code = await runDispatchCli(
    argv,
    {
      HOME: stateDir,
      DISPATCH_URL: `http://127.0.0.1:${serverPort}`,
      DISPATCH_TOKEN: TOKEN,
      DISPATCH_STATE_DIR: stateDir,
      DISPATCH_HOST: "omp",
      DISPATCH_SESSION_ID: "ses-1",
    },
    {
      stdout: (text) => {
        stdout += text;
      },
      stderr: (text) => {
        stderr += text;
      },
      readText: (path) => {
        if (stdin !== undefined && STDIN_OPERANDS.includes(path)) return stdin;
        throw new Error(`unexpected read ${path}`);
      },
      cwd: stateDir,
    }
  );
  return { code, stdout, stderr };
}

describe("the command against a server that records every request", () => {
  test("every text pair given each stdin path, as a separate value and after =, exits 2 before any request and names its file twin", async () => {
    const { rule } = population();
    const wrong: string[] = [];
    let checked = 0;
    for (const pair of rule) {
      for (const path of STDIN_SPELLINGS) {
        for (const argv of [
          [...pair.words, pair.flag, path],
          [...pair.words, `${pair.flag}=${path}`],
        ]) {
          requests.length = 0;
          const refused = await run(argv);
          if (refused.code !== 2 || !refused.stdout.includes(`${pair.twin} -`) || requests.length) {
            wrong.push(`${argv.join(" ")}: ${JSON.stringify({ refused, requests })}`);
          }
          checked += 1;
        }
      }
    }
    expect(wrong.slice(0, 20)).toEqual([]);
    expect(wrong).toHaveLength(0);
    expect(checked).toBeGreaterThanOrEqual(specPairs.length * STDIN_SPELLINGS.length * 2);
  });

  test("a refusal that holds another problem beside a stdin path lists the command's flags, every file twin of the spec's table for it among them, and a refusal that holds only the stdin path lists no other twin", async () => {
    const wrong: string[] = [];
    for (const pair of specPairs) {
      const twins = specPairs
        .filter((other) => other.words.join(" ") === pair.words.join(" "))
        .map((other) => other.twin);
      const both = await run([
        ...pair.words,
        pair.flag,
        "/dev/stdin",
        "--no-such-flag-in-this-test",
      ]);
      const missing = twins.filter((twin) => !both.stdout.includes(twin));
      if (both.code !== 2 || missing.length > 0) {
        wrong.push(`${pairKey(pair)} beside an unknown flag: ${both.code}, missing ${missing}`);
      }
      const only = await run([...pair.words, pair.flag, "/dev/stdin"]);
      const listed = twins.filter((twin) => twin !== pair.twin && only.stdout.includes(twin));
      if (only.code !== 2 || listed.length > 0) {
        wrong.push(`${pairKey(pair)} alone: ${only.code}, lists ${listed}`);
      }
    }
    expect(wrong.slice(0, 20)).toEqual([]);
    expect(wrong).toHaveLength(0);
  });

  test("prose that mentions a stdin path reaches the server once, in the field of the request that carries it, and the same command with only a stdin path sends nothing, as a separate value and after =", async () => {
    for (const [target, field, argv] of [
      [
        "POST /api/v2/issues/INFRA-6037/asks",
        "question",
        ["ask", "--issue", "INFRA-6037", "--question", prose, "--option", "A", "--option", "B"],
      ],
      [
        `PATCH /api/v2/asks/${ASK_ID}`,
        "question",
        ["edit-ask", "--ask", ASK_ID, "--question", prose],
      ],
      [
        "POST /api/v1/issues/INFRA-6037/comments",
        "body",
        ["comment", "--issue", "INFRA-6037", "--body", prose],
      ],
      [
        "POST /api/v2/issues/INFRA-6037/messages",
        "body",
        ["message", "--issue", "INFRA-6037", "--body", prose],
      ],
      ["GET /api/v1/search", "q", ["search", "--query", prose]],
      [
        `POST /api/v1/artifacts/${ARTIFACT_ID}/approval-requests`,
        "summary",
        ["request-approval", "--issue", "INFRA-6037", "--summary", prose],
      ],
    ] as const) {
      const at = argv.indexOf(prose);
      const flag = argv[at - 1] as string;
      const forms = [
        (value: string) => argv.map((word) => (word === prose ? value : word)),
        (value: string) => [...argv.slice(0, at - 1), `${flag}=${value}`, ...argv.slice(at + 1)],
      ];
      for (const form of forms) {
        requests.length = 0;
        await run(form(prose));
        const given = form(prose).join(" ");
        const carriers = requests.filter((request) => JSON.stringify(request).includes(prose));
        expect(
          carriers.map(
            ({ line, fields }) =>
              `${line} ${
                Object.keys(fields)
                  .filter((key) => fields[key] === prose)
                  .join(",") || "?"
              }`
          ),
          given
        ).toEqual([`${target} ${field}`]);
        for (const path of STDIN_SPELLINGS) {
          requests.length = 0;
          const refused = await run(form(path));
          expect(refused.code, form(path).join(" ")).toBe(2);
          expect(refused.stdout, form(path).join(" ")).toContain(`${flag}-file -`);
          expect(requests, form(path).join(" ")).toEqual([]);
        }
      }
    }
  });

  test("a later --dry-run still refuses a comment body or a question that is only /dev/stdin, before any request", async () => {
    for (const [argv, twin] of [
      [["comment", "--issue", "INFRA-3469", "--body", "/dev/stdin", "--dry-run"], "--body-file -"],
      [
        ["ask", "--issue", "INFRA-3469", "--question", "/dev/stdin", "--dry-run"],
        "--question-file -",
      ],
    ] as const) {
      requests.length = 0;
      const refused = await run(argv);
      expect(refused.code, argv.join(" ")).toBe(2);
      expect(refused.stdout, argv.join(" ")).toContain(twin);
      expect(requests, argv.join(" ")).toEqual([]);
    }
  });

  test("--dry-run before or after a comment body or a question that is only a stdin path, as a separate value or after =, still exits 2 before any request, while prose in its place exits 0", async () => {
    for (const [words, flag, field, rest] of [
      [["comment", "--issue", "INFRA-6037"], "--body", "body", []],
      [
        ["ask", "--issue", "INFRA-6037"],
        "--question",
        "question",
        ["--option", "A", "--option", "B"],
      ],
    ] as const) {
      for (const value of [prose, ...STDIN_SPELLINGS]) {
        for (const given of [[flag, value], [`${flag}=${value}`]]) {
          for (const argv of [
            [words[0], "--dry-run", ...words.slice(1), ...given, ...rest],
            [...words, ...given, ...rest, "--dry-run"],
          ]) {
            requests.length = 0;
            const result = await run(argv);
            expect(requests, argv.join(" ")).toEqual([]);
            if (value === prose) {
              expect(result.code, argv.join(" ")).toBe(0);
              expect(JSON.parse(result.stdout), argv.join(" ")).toMatchObject({ [field]: prose });
              continue;
            }
            expect(result.code, argv.join(" ")).toBe(2);
            expect(result.stdout, argv.join(" ")).toContain(`${flag}-file -`);
          }
        }
      }
    }
  });

  test("comment --body given a stdin path before or after --issue-file has read the issue through - or a stdin spelling exits 2 before any request, while prose in its place sends one comment", async () => {
    for (const reader of STDIN_OPERANDS) {
      requests.length = 0;
      await run(["comment", "--issue-file", reader, "--body", prose], "INFRA-6037");
      expect(
        requests.filter(({ fields: { body } }) => body === prose).map(({ line }) => line),
        `--issue-file ${reader}`
      ).toEqual(["POST /api/v1/issues/INFRA-6037/comments"]);
      for (const path of STDIN_SPELLINGS) {
        for (const argv of [
          ["comment", "--issue-file", reader, "--body", path],
          ["comment", `--issue-file=${reader}`, `--body=${path}`],
          ["comment", "--body", path, "--issue-file", reader],
          ["comment", `--body=${path}`, `--issue-file=${reader}`],
        ]) {
          requests.length = 0;
          const refused = await run(argv, "INFRA-6037");
          expect(refused.code, argv.join(" ")).toBe(2);
          expect(refused.stdout, argv.join(" ")).toContain("--body-file -");
          expect(requests, argv.join(" ")).toEqual([]);
        }
      }
    }
  });
});

describe("dispatch ask, the control of dispatch://INFRA-6971", () => {
  const ask = ["ask", "--dry-run", "--issue", "INFRA-6037"];
  const options = ["--option", "A", "--option", "B"];
  const sent = (question: string) => ({
    issue: "INFRA-6037",
    question,
    options: [{ label: "A" }, { label: "B" }],
  });

  test("the dry run of a question that is only /dev/stdin exits 2 before any request and names --question-file -", async () => {
    const refused = await run([...ask, "--question", "/dev/stdin", ...options]);
    expect(refused.code, refused.stdout).toBe(2);
    expect(refused.stdout).toContain("--question-file -");
    expect(requests).toEqual([]);
  });

  test("prose that mentions /dev/stdin passes", async () => {
    const passed = await run([...ask, "--question", prose, ...options]);
    expect(passed.code, passed.stdout).toBe(0);
    expect(JSON.parse(passed.stdout)).toEqual(sent(prose));
  });

  test("--question-file - keeps the question on stdin", async () => {
    const held = `${prose}\n`;
    const passed = await run([...ask, "--question-file", "-", ...options], held);
    expect(passed.code, passed.stdout).toBe(0);
    expect(JSON.parse(passed.stdout)).toEqual(sent(held));
  });

  test("--question-file keeps a question that ends in two spaces and a newline byte for byte, read through - and each stdin spelling, as a separate value and after =", async () => {
    const held = "  Élan from stdin\r\n\nTail spaces.  \n";
    for (const path of STDIN_OPERANDS) {
      for (const given of [["--question-file", path], [`--question-file=${path}`]]) {
        const passed = await run([...ask, ...given, ...options], held);
        expect(passed.code, `${given.join(" ")} ${passed.stdout}`).toBe(0);
        expect(JSON.parse(passed.stdout), given.join(" ")).toEqual(
          sent("  Élan from stdin\r\n\nTail spaces.  \n")
        );
      }
    }
  });
});

describe("stdin paths beside one other argument", () => {
  const { rule } = population();

  const known = new Set(specPairs.map(pairKey));
  const textPairs = [...specPairs, ...rule.filter((pair) => !known.has(pairKey(pair)))];
  const pairKeys = new Set(textPairs.map(pairKey));

  for (const [where, placings] of [
    ["after", PLACINGS.filter(({ before }) => before)],
    ["before", PLACINGS.filter(({ before }) => !before)],
  ] as const) {
    // SLOW(>=2s): Covers the spec and declared pairs across the generated argument contexts.
    test(`every pair of the spec's table and of this head, given each stdin path ${where} any one other argument of its command, as a separate value and after =, parses as with a word in its place plus one problem that names the path and the twin, or as the same help; prose that starts or ends with a stdin path, or a quoted one, parses as the word does`, () => {
      const { refused, kept } = pairsBeside(textPairs, placings);
      expect(refused).toBeGreaterThan(400_000);
      expect(kept).toBeGreaterThan(refused / STDIN_SPELLINGS.length);
    });
  }

  for (const quoted of [false, true]) {
    // SLOW(>=2s): Compares the flags and positional slots of every tool command.
    test(`outside the text pairs and -file flags, ${quoted ? "quoted" : "literal"} stdin paths parse like other paths beside flags and positional arguments`, () => {
      const shape = (path: string) => (quoted ? JSON.stringify(path) : path);
      const plain = shape(PLAIN_PATH);
      let checked = 0;
      for (const spec of dispatchToolSpecs) {
        const words = commandName(spec.name).split(" ");
        const command = words.join(" ");
        const bareFlagsWithOperands = new Set(
          commandFlagTable(spec.name).flatMap(({ flag }) => {
            const space = flag.indexOf(" ");
            return space === -1 ? [] : [flag.slice(0, space)];
          })
        );
        const outside = commandFlags(spec.name)
          .filter((flag) => !flag.endsWith("-file") && !pairKeys.has(`${command} ${flag}`))
          .map((flag) => ({ prefix: words, flag: flag as string | undefined }));
        for (const prefix of positionalPrefixes(command)) {
          outside.push({ prefix: [...words, ...prefix], flag: undefined });
        }
        for (const [operandIndex, { prefix, flag }] of outside.entries()) {
          const upload =
            flag === "--image" || (command === LOCAL_FILE.command && flag === LOCAL_FILE.flag);
          for (const [index, beside] of oneArgumentBeside(words, operandIndex).entries()) {
            const { flag: other, value } = besideValue(beside);
            const read =
              value !== undefined &&
              ((STDIN_OPERANDS.includes(value) &&
                (other?.endsWith("-file") ||
                  other === "--image" ||
                  (command === LOCAL_FILE.command && other === LOCAL_FILE.flag))) ||
                (command === LOCAL_FILE.command &&
                  other === "--path-file" &&
                  HELD_PATHS.has(value)));
            if (!quoted && upload && read) continue;
            const placings =
              flag === undefined ? PLACINGS.filter(({ inline }) => !inline) : PLACINGS;
            for (const [turn, placing] of placings.entries()) {
              if (
                flag === undefined &&
                placing.before &&
                value === undefined &&
                (other === UNKNOWN_FLAG || bareFlagsWithOperands.has(other ?? ""))
              )
                continue;
              if (
                flag !== undefined &&
                quoted &&
                beside.length > 0 &&
                placing.inline !== ((operandIndex + index) % 2 === 0)
              )
                continue;
              const control = JSON.stringify(
                parseWithFiles(placed(prefix, beside, flag, plain, placing))
              );
              if (flag === undefined) {
                const argv = placed(prefix, beside, flag, shape(PLAIN_WORD), placing);
                const word = JSON.stringify(parseWithFiles(argv));
                if (word !== control.replaceAll(PLAIN_PATH, PLAIN_WORD)) {
                  throw new Error(`${JSON.stringify(argv)}: ${word}, with a plain path ${control}`);
                }
              }
              const rotated = STDIN_SPELLINGS[
                (operandIndex + index + turn) % STDIN_SPELLINGS.length
              ] as string;
              const allSpellings = beside.length === 0 || flag === undefined || (!quoted && read);
              for (const path of allSpellings ? STDIN_SPELLINGS : [rotated]) {
                const argv = placed(prefix, beside, flag, shape(path), placing);
                const actual = JSON.stringify(parseWithFiles(argv));
                const expected = control.replaceAll(PLAIN_PATH, path);
                if (actual !== expected) {
                  throw new Error(
                    `${JSON.stringify(argv)}: ${actual}, with a plain path ${expected}`
                  );
                }
                checked += 1;
              }
            }
          }
        }
      }
      expect(checked).toBeGreaterThan(100_000);
    });
  }
});
