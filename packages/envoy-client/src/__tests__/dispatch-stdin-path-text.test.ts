import { afterAll, beforeAll, beforeEach, describe, expect, test } from "bun:test";
import { join } from "node:path";
import { type DispatchToolSpec, dispatchToolSchema, dispatchToolSpecs } from "@legion/contracts";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { z } from "zod";
import { runDispatchCli } from "../dispatch-cli";
import { commandFlags, commandName, type ParsedCommand, parseCommand } from "../dispatch-command";
import { realZodSchemaApi } from "../zod-schema-api";
import { asksWhoami, WHOAMI_NO_CUT } from "./whoami-stand-in";

const noFiles = {
  readText: (path: string): string => {
    throw new Error(`unexpected read ${path}`);
  },
};

const STDIN_SPELLINGS = ["/dev/stdin", "/dev/fd/0", "/proc/self/fd/0"] as const;
const PLAIN_PATH = "/dev/zero";
const PLAIN_WORD = "plainword";
const LOCAL_FILE = { command: "artifact", flag: "--path" } as const;

const prose =
  "Agents pass /dev/stdin to --question and the Inbox shows the path. Should dispatch ask refuse it?";
const proses = STDIN_SPELLINGS.flatMap((path) => [
  `${path} held the question.`,
  `Agents pass ${path} to --question.`,
  `The question was in ${path}`,
]);
const HELD = '{"quote": " held "}\n';

interface Pair {
  readonly words: readonly string[];
  readonly flag: string;
  readonly twin: string;
}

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

function commandWords(spec: DispatchToolSpec): string[] {
  const words = commandName(spec.name).split(" ");
  if (spec.name === "dispatch_milestone") words.push("set");
  return words;
}

function textArgs(pair: Pair, text: string): Record<string, string> {
  const field = pair.flag.slice(2).replaceAll("-", "_");
  return pair.words[0] === "milestone" ? { action: "set", [field]: text } : { [field]: text };
}

function population(): { readonly rule: Pair[]; readonly others: string[][] } {
  const rule: Pair[] = [];
  const others: string[][] = [];
  for (const spec of dispatchToolSpecs) {
    const flags = commandFlags(spec.name);
    const words = commandWords(spec);
    const command = commandName(spec.name);
    const texts = declaredTextFlags(spec);
    for (const flag of flags) {
      const twin = `${flag}-file`;
      const local = command === LOCAL_FILE.command && flag === LOCAL_FILE.flag;
      if (texts.has(flag) && flags.includes(twin) && !local) rule.push({ words, flag, twin });
      else others.push([...words, flag]);
    }
    for (const filler of [[], ["a"], ["a", "b"]]) {
      const nextWordIsTheWholeQuery = command === "search" && filler.length === 0;
      if (nextWordIsTheWholeQuery) continue;
      others.push([...words, ...filler]);
    }
  }
  return { rule, others };
}

const label = (pair: Pair, value: string) => `${pair.words.join(" ")} ${pair.flag} ${value}`;

function problemsNaming(parsed: ParsedCommand | undefined, ...words: string[]): string[] {
  const problems = parsed?.kind === "refused" ? parsed.problems : [];
  return problems.filter((problem) => words.every((word) => problem.includes(word)));
}

function outcome(argv: readonly string[], value: string): string {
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
  return JSON.stringify(results).split(value).join("<value>");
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

  test("a repeated flag reports the stdin path once", () => {
    const parsed = parseCommand(
      ["comment", "--body", "/dev/stdin", "--body", "/dev/stdin"],
      noFiles
    );
    expect(parsed.kind).toBe("refused");
    expect(problemsNaming(parsed, "/dev/stdin", "--body-file -")).toHaveLength(1);
  });

  test("every text pair refuses every spelling beside another text pair of its command that reads stdin, in either order, and both pairs are refused when both take a stdin path", () => {
    let checked = 0;
    for (const pair of rule) {
      const other = rule.find(
        (candidate) =>
          candidate.words.join(" ") === pair.words.join(" ") && candidate.flag !== pair.flag
      );
      if (other === undefined) continue;
      for (const path of STDIN_SPELLINGS) {
        for (const argv of [
          [...pair.words, other.twin, "-", pair.flag, path],
          [...pair.words, pair.flag, path, other.twin, "-"],
        ]) {
          const reads: string[] = [];
          const parsed = parseCommand(argv, {
            readText: (file) => {
              reads.push(file);
              return PLAIN_WORD;
            },
          });
          expect(reads, argv.join(" ")).toEqual(["-"]);
          const problems = parsed.kind === "refused" ? parsed.problems : [];
          expect(parsed, argv.join(" ")).toMatchObject({ kind: "refused", aboutAFlag: false });
          expect(problems, argv.join(" ")).toHaveLength(1);
          expect(problemsNaming(parsed, path, ` ${pair.twin} -`), argv.join(" ")).toEqual(problems);
        }
        const both = [...pair.words, other.flag, path, pair.flag, path];
        const parsed = parseCommand(both, noFiles);
        expect(parsed.kind === "refused" ? parsed.problems : [], both.join(" ")).toHaveLength(2);
        for (const twin of [other.twin, pair.twin]) {
          expect(problemsNaming(parsed, path, ` ${twin} -`), both.join(" ")).toHaveLength(1);
        }
        checked += 1;
      }
    }
    expect(checked).toBeGreaterThan(100);
  });

  test("every text pair refuses every spelling when an unknown flag comes first", () => {
    for (const pair of rule) {
      for (const path of STDIN_SPELLINGS) {
        const argv = [...pair.words, "--no-such-flag-in-this-test=x", pair.flag, path];
        const parsed = parseCommand(argv, noFiles);
        expect(problemsNaming(parsed, path, ` ${pair.twin} -`), argv.join(" ")).toHaveLength(1);
      }
    }
  });

  test("every declared text flag whose bare - refusal names a -file twin declares that twin, so its pair is tested", () => {
    let pointed = 0;
    for (const spec of dispatchToolSpecs) {
      const flags = commandFlags(spec.name);
      const words = commandWords(spec);
      for (const flag of declaredTextFlags(spec)) {
        if (!flags.includes(flag)) continue;
        const parsed = parseCommand([...words, flag, "-"], noFiles);
        if (problemsNaming(parsed, ` ${flag}-file -`).length === 0) continue;
        pointed += 1;
        expect(flags, `${words.join(" ")} ${flag}`).toContain(`${flag}-file`);
      }
    }
    expect(pointed).toBe(rule.length);
  });
});

describe("outside the text pairs, a stdin path parses like any other path", () => {
  const { rule, others } = population();

  test("every other flag and every positional slot treats each stdin spelling as it treats /dev/zero", () => {
    expect(others.length).toBeGreaterThan(100);
    for (const argv of others) {
      const plain = outcome(argv, PLAIN_PATH);
      for (const path of STDIN_SPELLINGS) {
        expect(outcome(argv, path), `${argv.join(" ")} ${path}`).toBe(plain);
      }
    }
  });

  test("every one of them treats /dev/zero as it treats a word, apart from the JSON parser's detail", () => {
    const detail = (text: string) => text.replace(/ is not JSON: (?:[^"\\]|\\.)*/g, " is not JSON");
    for (const argv of others) {
      expect(detail(outcome(argv, PLAIN_PATH)), argv.join(" ")).toBe(
        detail(outcome(argv, PLAIN_WORD))
      );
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
      env: { PATH: process.env["PATH"] ?? "", ...bunCacheOff },
      timeout: 30_000,
    });
    expect(child.stderr.toString()).toBe("");
    expect(child.exitCode).toBe(0);
    const cases = JSON.parse(child.stdout.toString()) as Record<
      string,
      { parsed: ParsedCommand; reads: string[] }
    >;
    expect(cases["valid"]?.parsed).toEqual({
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
          expect(parsed.kind === "call" ? parsed.args : parsed, argv.join(" ")).toEqual(
            textArgs(pair, text)
          );
        }
      }
    }
  });

  test("every text pair keeps a whole value that is another path, or a stdin spelling with space around it, as a separate value and after =", () => {
    const values = [PLAIN_PATH, "/dev/fd/3", "/proc/self/fd/1", "/dev/stdout", "/dev/stderr"];
    values.push(" /dev/stdin", "/dev/fd/0 ", "/proc/self/fd/0\n");
    for (const pair of rule) {
      for (const text of values) {
        for (const argv of [
          [...pair.words, pair.flag, text],
          [...pair.words, `${pair.flag}=${text}`],
        ]) {
          const parsed = parseCommand(argv, noFiles);
          expect(parsed.kind === "call" ? parsed.args : parsed, JSON.stringify(argv)).toEqual(
            textArgs(pair, text)
          );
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
          expect(parsed.kind === "call" ? parsed.args : parsed, argv.join(" ")).toEqual(
            textArgs(pair, "/dev/stdin")
          );
        }
      }
    }
  });

  test("every -file flag reads each stdin spelling as it reads -, and keeps what it read", () => {
    let flags = 0;
    for (const spec of dispatchToolSpecs) {
      const words = commandWords(spec);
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
  "/api/v2/issues/INFRA-6037": {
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
      const fields: Record<string, unknown> = {
        ...Object.fromEntries(url.searchParams),
        ...bodyFields(await request.text()),
      };
      requests.push({ line: `${request.method} ${url.pathname}`, fields });
      if (asksWhoami(url.pathname)) return Response.json(WHOAMI_NO_CUT);
      const answer = request.method === "GET" ? lookups[url.pathname] : undefined;
      if (answer !== undefined) return Response.json(answer);
      // The dry run of a new ask writes nothing: the server compares the question and passes it.
      const dryRun = fields["dry_run"] === "true";
      if (dryRun && request.method === "POST" && url.pathname.endsWith("/asks")) {
        return Response.json({ id: fields["comparison"], outcome: "passed" });
      }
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
        if (stdin !== undefined && path === "-") return stdin;
        throw new Error(`unexpected read ${path}`);
      },
      cwd: stateDir,
    }
  );
  return { code, stdout, stderr };
}

describe("the command against a server that records every request", () => {
  test("every text pair given a stdin path, as a separate value or after =, exits 2 before any request and names its file twin", async () => {
    const { rule } = population();
    for (const [index, pair] of rule.entries()) {
      const path = STDIN_SPELLINGS[index % STDIN_SPELLINGS.length] as string;
      const argv =
        index % 2 === 0
          ? [...pair.words, pair.flag, path]
          : [...pair.words, `${pair.flag}=${path}`];
      requests.length = 0;
      const refused = await run(argv);
      expect(refused.code, argv.join(" ")).toBe(2);
      expect(refused.stdout, argv.join(" ")).toContain(`${pair.twin} -`);
      expect(requests, argv.join(" ")).toEqual([]);
    }
  });

  test("prose that mentions a stdin path reaches the server once in each request that carries it, in its field, and the same command with only a stdin path sends nothing, as a separate value and after =", async () => {
    for (const [targets, field, argv] of [
      // A new ask sends its wording as the question an older server stores and as the authored
      // question a current server keeps apart from what it renders, in the create's dry run and in
      // the create.
      [
        ["POST /api/v2/issues/INFRA-6037/asks", "POST /api/v2/issues/INFRA-6037/asks"],
        "question,authored_question",
        ["ask", "--issue", "INFRA-6037", "--question", prose, "--option", "A", "--option", "B"],
      ],
      [
        [`PATCH /api/v2/asks/${ASK_ID}`],
        "question",
        ["edit-ask", "--ask", ASK_ID, "--question", prose],
      ],
      [
        ["POST /api/v1/issues/INFRA-6037/comments"],
        "body",
        ["comment", "--issue", "INFRA-6037", "--body", prose],
      ],
      [
        ["POST /api/v2/issues/INFRA-6037/messages"],
        "body",
        ["message", "--issue", "INFRA-6037", "--body", prose],
      ],
      [["GET /api/v1/search"], "q", ["search", "--query", prose]],
      [
        [`POST /api/v2/artifacts/${ARTIFACT_ID}/approval-requests`],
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
        ).toEqual(targets.map((target) => `${target} ${field}`));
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
});

describe("dispatch ask, the control of dispatch://INFRA-6971", () => {
  const ask = ["ask", "--dry-run", "--issue", "INFRA-6037"];
  const options = ["--option", "A", "--option", "B"];
  const sent = (question: string) => ({
    issue: "INFRA-6037",
    question,
    options: [{ label: "A" }, { label: "B" }],
  });

  test("the dry run of a question that is only /dev/stdin exits 2 and names --question-file -", async () => {
    const refused = await run([...ask, "--question", "/dev/stdin", ...options]);
    expect(refused.code, refused.stdout).toBe(2);
    expect(refused.stdout).toContain("--question-file -");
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
});
