import { afterAll, beforeAll, beforeEach, describe, expect, test } from "bun:test";
import { join } from "node:path";
import { dispatchToolSpecs } from "@legion/contracts";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { runDispatchCli } from "../dispatch-cli";
import { commandFlags, commandName, type ParsedCommand, parseCommand } from "../dispatch-command";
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

interface Pair {
  readonly words: readonly string[];
  readonly flag: string;
  readonly twin: string;
}

function population(): { readonly rule: Pair[]; readonly others: string[][] } {
  const rule: Pair[] = [];
  const others: string[][] = [];
  for (const spec of dispatchToolSpecs) {
    const flags = commandFlags(spec.name);
    const words = commandName(spec.name).split(" ");
    const command = words.join(" ");
    for (const flag of flags) {
      const twin = `${flag}-file`;
      const local = command === LOCAL_FILE.command && flag === LOCAL_FILE.flag;
      if (flags.includes(twin) && !flag.endsWith("-json") && !local)
        rule.push({ words, flag, twin });
      else others.push([...words, flag]);
    }
    for (const filler of [[], ["a"], ["a", "b"]]) others.push([...words, ...filler]);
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
  const results = forms.map((form) => {
    const reads: string[] = [];
    const parsed = parseCommand(form, {
      readText: (path) => {
        reads.push(path);
        throw new Error("the test gives no file");
      },
    });
    return { parsed, reads };
  });
  return JSON.stringify(results).split(value).join("<value>");
}

describe("a text flag whose whole value is a stdin path", () => {
  const { rule } = population();

  test("every text pair refuses every spelling, as a separate value and after =, with one problem that names the path and its own twin", () => {
    expect(rule.length).toBeGreaterThan(100);
    for (const pair of rule) {
      for (const path of STDIN_SPELLINGS) {
        for (const argv of [
          [...pair.words, pair.flag, path],
          [...pair.words, `${pair.flag}=${path}`],
        ]) {
          const parsed = parseCommand(argv, noFiles);
          expect(parsed.kind, argv.join(" ")).toBe("refused");
          expect(problemsNaming(parsed, path, `${pair.twin} -`), argv.join(" ")).toHaveLength(1);
        }
      }
    }
  });

  test("an ask refused for its question lists no flags", () => {
    expect(
      parseCommand(["ask", "--issue", "DSP-1", "--question", "/dev/stdin"], noFiles)
    ).toMatchObject({ kind: "refused", tool: "dispatch_ask", aboutAFlag: false });
  });

  test("a repeated flag reports the stdin path once", () => {
    const parsed = parseCommand(
      ["comment", "--body", "/dev/stdin", "--body", "/dev/stdin"],
      noFiles
    );
    expect(parsed.kind).toBe("refused");
    expect(problemsNaming(parsed, "/dev/stdin", "--body-file -")).toHaveLength(1);
  });
});

describe("outside the text pairs, a stdin path parses like any other path", () => {
  const { rule, others } = population();

  test("every other flag and every positional slot treats each stdin spelling as it treats /dev/zero", () => {
    expect(others.length).toBeGreaterThan(100);
    for (const argv of others) {
      for (const path of STDIN_SPELLINGS) {
        expect(outcome(argv, path), `${argv.join(" ")} ${path}`).toBe(outcome(argv, PLAIN_PATH));
      }
    }
  });

  test("every one of them but a JSON flag treats /dev/zero as it treats a word", () => {
    const plain = others.filter((argv) => !argv.at(-1)?.endsWith("-json"));
    expect(plain.length).toBeGreaterThan(100);
    for (const argv of plain) {
      expect(outcome(argv, PLAIN_PATH), argv.join(" ")).toBe(outcome(argv, PLAIN_WORD));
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
        for (const flag of ["--note", ...${JSON.stringify(others)}]) cases[flag + " " + value] = run(["planted", flag, value]);
      }
      cases.valid = run(["planted", "--shape-json", '{"quote":"x"}', "--tag", "x", "--count", "1"]);
      cases["--note-file -"] = run(["planted", "--note-file", "-"], "/dev/stdin");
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
      const refused = cases[`--note ${path}`]?.parsed;
      expect(refused?.kind, path).toBe("refused");
      expect(problemsNaming(refused, path, "--note-file -"), path).toHaveLength(1);
      for (const flag of others) {
        expect(masked(flag, path), `${flag} ${path}`).toBe(masked(flag, PLAIN_PATH));
      }
    }
    expect(cases["--note-file -"]?.parsed).toEqual({
      kind: "call",
      tool: "dispatch_planted",
      args: { note: "/dev/stdin" },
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

  test("every text pair keeps prose that mentions a stdin path", () => {
    for (const pair of rule) {
      const parsed = parseCommand([...pair.words, pair.flag, prose], noFiles);
      expect(parsed.kind === "call" ? Object.values(parsed.args) : parsed, label(pair, "")).toEqual(
        [prose]
      );
    }
  });

  test("every text pair's file twin reads stdin once and sends what it holds, even a stdin path", () => {
    for (const pair of rule) {
      const reads: string[] = [];
      const parsed = parseCommand([...pair.words, pair.twin, "-"], {
        readText: (path) => {
          reads.push(path);
          return "/dev/stdin";
        },
      });
      expect(reads, label(pair, "")).toEqual(["-"]);
      expect(parsed.kind === "call" ? Object.values(parsed.args) : parsed, label(pair, "")).toEqual(
        ["/dev/stdin"]
      );
    }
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
const requests: string[] = [];
let serverPort = 0;
let stopServer = (): void => {};
beforeAll(() => {
  const server = Bun.serve({
    port: 0,
    fetch: async (request: Request) => {
      const url = new URL(request.url);
      const query = [...url.searchParams.values()].join(" ");
      requests.push(`${request.method} ${url.pathname} ${query} ${await request.text()}`);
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
        if (stdin !== undefined && path === "-") return stdin;
        throw new Error(`unexpected read ${path}`);
      },
      cwd: stateDir,
    }
  );
  return { code, stdout, stderr };
}

describe("the command against a server that records every request", () => {
  test("every text pair given a stdin path exits 2 before any request and names its file twin", async () => {
    const { rule } = population();
    for (const [index, pair] of rule.entries()) {
      const path = STDIN_SPELLINGS[index % STDIN_SPELLINGS.length] as string;
      requests.length = 0;
      const refused = await run([...pair.words, pair.flag, path]);
      expect(refused.code, label(pair, path)).toBe(2);
      expect(refused.stdout, label(pair, path)).toContain(`${pair.twin} -`);
      expect(requests, label(pair, path)).toEqual([]);
    }
  });

  test("prose that mentions a stdin path reaches the server once, after the lookups each command makes", async () => {
    for (const argv of [
      ["ask", "--issue", "INFRA-6037", "--question", prose, "--option", "A", "--option", "B"],
      ["edit-ask", "--ask", ASK_ID, "--question", prose],
      ["comment", "--issue", "INFRA-6037", "--body", prose],
      ["message", "--issue", "INFRA-6037", "--body", prose],
      ["search", "--query", prose],
      ["request-approval", "--issue", "INFRA-6037", "--summary", prose],
    ]) {
      requests.length = 0;
      await run(argv);
      expect(
        requests.filter((line) => line.includes(prose)),
        argv.join(" ")
      ).toHaveLength(1);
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
