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

const stdinHolds = (text: string) => ({
  readText: (path: string): string => {
    if (path === "-" || path === "/dev/stdin") return text;
    throw new Error(`unexpected read ${path}`);
  },
});

const STDIN_SPELLINGS = ["/dev/stdin", "/dev/fd/0", "/proc/self/fd/0"] as const;
const PLAIN_PATH = "/dev/zero";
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
      if (flag.endsWith("-file")) continue;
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
  const reads: string[] = [];
  const parsed = parseCommand([...argv, value], {
    readText: (path) => {
      reads.push(path);
      throw new Error("the test gives no file");
    },
  });
  return JSON.stringify({ parsed, reads }).split(value).join("<value>");
}

describe("a text flag whose whole value is a stdin path", () => {
  const { rule } = population();

  test("every text pair refuses every spelling with one problem that names the path and its own twin", () => {
    expect(rule.length).toBeGreaterThan(100);
    for (const pair of rule) {
      for (const path of STDIN_SPELLINGS) {
        const parsed = parseCommand([...pair.words, pair.flag, path], noFiles);
        expect(parsed.kind, label(pair, path)).toBe("refused");
        expect(problemsNaming(parsed, path, `${pair.twin} -`), label(pair, path)).toHaveLength(1);
      }
    }
  });

  test("the flag=value form is refused like the separate value", () => {
    for (const argv of [
      ["ask", "--question=/dev/stdin"],
      ["comment", "--body=/dev/fd/0"],
      ["request-approval", "--summary=/proc/self/fd/0"],
    ]) {
      const parsed = parseCommand(argv, noFiles);
      expect(parsed.kind, argv.join(" ")).toBe("refused");
      expect(problemsNaming(parsed, "-file -"), argv.join(" ")).toHaveLength(1);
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
  test("its text pair gets the rule, its other flags treat a stdin path as a path, and both file twins read stdin", () => {
    const values = [...STDIN_SPELLINGS, PLAIN_PATH];
    const others = ["--shape-json", "--tag", "--count"];
    const script = `
      import { dispatchToolSpecs } from ${JSON.stringify(Bun.resolveSync("@legion/contracts", import.meta.dir))};
      import { commandFlags, parseCommand } from ${JSON.stringify(join(import.meta.dir, "..", "dispatch-command.ts"))};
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
      cases["--note-file -"] = run(["planted", "--note-file", "-"], "/dev/stdin");
      cases["--shape-json-file -"] = run(["planted", "--shape-json-file", "-"], '{"quote":"/dev/stdin"}');
      process.stdout.write(JSON.stringify({ flags: commandFlags("dispatch_planted"), cases }));
    `;
    const child = Bun.spawnSync([process.execPath, "-e", script], {
      env: { PATH: process.env.PATH ?? "", ...bunCacheOff },
      timeout: 30_000,
    });
    expect(child.stderr.toString()).toBe("");
    expect(child.exitCode).toBe(0);
    const { flags, cases } = JSON.parse(child.stdout.toString()) as {
      flags: string[];
      cases: Record<string, { parsed: ParsedCommand; reads: string[] }>;
    };
    expect(flags).toEqual(expect.arrayContaining(["--note-file", "--shape-json-file"]));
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
  test("a file twin reads stdin and sends its bytes unchanged, even bytes that name stdin", () => {
    for (const held of [`${prose}\n\nThe options follow.\n`, "/dev/stdin"]) {
      for (const path of ["-", "/dev/stdin"]) {
        for (const [command, flag, field] of [
          ["ask", "--question-file", "question"],
          ["comment", "--body-file", "body"],
        ] as const) {
          expect(
            parseCommand([command, "--issue", "DSP-1", flag, path], stdinHolds(held)),
            `${command} ${flag} ${path} holding ${JSON.stringify(held)}`
          ).toEqual({
            kind: "call",
            tool: `dispatch_${command}`,
            args: { issue: "DSP-1", [field]: held },
            dryRun: false,
          });
        }
      }
    }
  });

  test("a request-approval summary in prose is sent as written", () => {
    expect(
      parseCommand(["request-approval", "--issue", "DSP-1", "--summary", prose], noFiles)
    ).toEqual({
      kind: "call",
      tool: "dispatch_request_approval",
      args: { issue: "DSP-1", summary: prose },
      dryRun: false,
    });
  });
});

const makeDirectory = temporaryDirectories("dispatch-stdin-path-text");
const TOKEN = fixtureSecret("dsp");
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
  const ask = (value: string) => [
    "ask",
    "--issue",
    "INFRA-6037",
    "--question",
    value,
    "--option",
    "A",
    "--option",
    "B",
  ];
  const comment = (value: string) => ["comment", "--issue", "INFRA-6037", "--body", value];
  const message = (value: string) => ["message", "--issue", "INFRA-6037", "--body", value];
  const search = (value: string) => ["search", "--query", value];
  const approval = (value: string) => [
    "request-approval",
    "--issue",
    "INFRA-6037",
    "--summary",
    value,
  ];

  test("a stdin path exits 2 before any request and names the flag's file twin", async () => {
    for (const [twin, argv] of [
      ["--question-file", ask],
      ["--body-file", comment],
      ["--body-file", message],
      ["--query-file", search],
      ["--summary-file", approval],
    ] as const) {
      const refused = await run(argv("/dev/stdin"));
      expect(refused.code, refused.stdout).toBe(2);
      expect(refused.stdout).toContain(`${twin} -`);
      expect(requests, argv("/dev/stdin").join(" ")).toEqual([]);
    }
  });

  test("the same call with prose sends the prose to the server", async () => {
    for (const argv of [ask, comment, message, search]) {
      requests.length = 0;
      await run(argv(prose));
      expect(requests.join("\n"), argv(prose).join(" ")).toContain(prose);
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
});
