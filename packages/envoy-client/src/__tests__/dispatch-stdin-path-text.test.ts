import { afterAll, beforeEach, describe, expect, test } from "bun:test";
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
const LOCAL_FILE = { command: "artifact", flag: "--path" } as const;

const prose =
  "Agents pass /dev/stdin to --question and the Inbox shows the path. Should dispatch ask refuse it?";

interface Pair {
  readonly command: string;
  readonly flag: string;
  readonly twin: string;
}

function namedPairs(): { readonly text: Pair[]; readonly json: Pair[] } {
  const text: Pair[] = [];
  const json: Pair[] = [];
  for (const spec of dispatchToolSpecs) {
    const flags = commandFlags(spec.name);
    const command = commandName(spec.name);
    for (const flag of flags) {
      const twin = `${flag}-file`;
      if (!flags.includes(twin)) continue;
      const pair = { command, flag, twin };
      if (flag.endsWith("-json")) json.push(pair);
      else if (command !== LOCAL_FILE.command || flag !== LOCAL_FILE.flag) text.push(pair);
    }
  }
  return { text, json };
}

const label = (pair: Pair, value: string) => `${pair.command} ${pair.flag} ${value}`;

function problemsNaming(parsed: ParsedCommand, ...words: string[]): string[] {
  const problems = parsed.kind === "refused" ? parsed.problems : [];
  return problems.filter((problem) => words.every((word) => problem.includes(word)));
}

describe("a text flag whose whole value is a stdin path", () => {
  const { text } = namedPairs();

  test("every text pair refuses every spelling with one problem that names the path and its own twin", () => {
    expect(text.length).toBeGreaterThan(100);
    for (const pair of text) {
      for (const path of STDIN_SPELLINGS) {
        const parsed = parseCommand([...pair.command.split(" "), pair.flag, path], noFiles);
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

describe("a planted spec, parsed by the real parser in a fresh process", () => {
  test("its text pair gets the rule and its JSON pair keeps the value, each with a working file twin", () => {
    const cases = [
      [["planted", "--planted-note", "/dev/stdin"], ""],
      [["planted", "--planted-note", prose], ""],
      [["planted", "--planted-note-file", "-"], "/dev/stdin"],
      [["planted", "--planted-shape-json", "/dev/stdin"], ""],
      [["planted", "--planted-shape-json", '"/dev/stdin"'], ""],
      [["planted", "--planted-shape-json-file", "-"], '"/dev/stdin"'],
    ];
    const script = `
      import { dispatchToolSpecs } from ${JSON.stringify(Bun.resolveSync("@legion/contracts", import.meta.dir))};
      import { parseCommand } from ${JSON.stringify(join(import.meta.dir, "..", "dispatch-command.ts"))};
      const ask = dispatchToolSpecs.find((spec) => spec.name === "dispatch_ask");
      dispatchToolSpecs.push({
        name: "dispatch_planted",
        order: ask.order + 100000,
        description: ask.description,
        example: {},
        arguments: (z) => {
          const real = ask.arguments(z);
          return { planted_note: real.question, planted_shape: real.anchor };
        },
      });
      const stdinHolds = (text) => ({
        readText: (path) => {
          if (path === "-") return text;
          throw new Error("unexpected read " + path);
        },
      });
      process.stdout.write(JSON.stringify(${JSON.stringify(cases)}.map(([argv, text]) => parseCommand(argv, stdinHolds(text)))));
    `;
    const child = Bun.spawnSync([process.execPath, "-e", script], {
      env: { PATH: process.env.PATH ?? "", ...bunCacheOff },
    });
    expect(child.stderr.toString()).toBe("");
    const [path, words, noteFile, jsonPath, jsonText, jsonFile] = JSON.parse(
      child.stdout.toString()
    ) as ParsedCommand[];
    const planted = (args: Record<string, unknown>) => ({
      kind: "call",
      tool: "dispatch_planted",
      args,
      dryRun: false,
    });
    expect(words).toEqual(planted({ planted_note: prose }));
    expect(path?.kind).toBe("refused");
    expect(
      problemsNaming(path as ParsedCommand, "/dev/stdin", "--planted-note-file -")
    ).toHaveLength(1);
    expect(noteFile).toEqual(planted({ planted_note: "/dev/stdin" }));
    expect(jsonPath?.kind).toBe("refused");
    expect(problemsNaming(jsonPath as ParsedCommand, "--planted-shape-json-file -")).toEqual([]);
    expect(jsonText).toEqual(planted({ planted_shape: "/dev/stdin" }));
    expect(jsonFile).toEqual(planted({ planted_shape: "/dev/stdin" }));
  });
});

describe("values that still pass", () => {
  test("JSON pairs never name their file twin for a stdin path", () => {
    const { json } = namedPairs();
    expect(json.length).toBeGreaterThan(0);
    for (const pair of json) {
      const parsed = parseCommand([...pair.command.split(" "), pair.flag, "/dev/stdin"], noFiles);
      expect(problemsNaming(parsed, `${pair.twin} -`), label(pair, "/dev/stdin")).toEqual([]);
    }
  });

  test("artifact --path still reads the file it names, stdin included", () => {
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

  test("a text flag with no file twin keeps the value", () => {
    expect(commandFlags("dispatch_config")).not.toContain("--project-file");
    expect(parseCommand(["config", "list", "--project", "/dev/stdin"], noFiles)).toMatchObject({
      kind: "call",
      args: { project: "/dev/stdin" },
    });
  });

  test("prose that mentions /dev/stdin is sent as written", () => {
    expect(parseCommand(["ask", "--issue", "DSP-1", "--question", prose], noFiles)).toEqual({
      kind: "call",
      tool: "dispatch_ask",
      args: { issue: "DSP-1", question: prose },
      dryRun: false,
    });
  });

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
});

const makeDirectory = temporaryDirectories("dispatch-stdin-path-text");
const TOKEN = fixtureSecret("dsp");
const requests: string[] = [];
const server = Bun.serve({
  port: 0,
  fetch: (request: Request) => {
    const { pathname } = new URL(request.url);
    requests.push(`${request.method} ${pathname}`);
    if (asksWhoami(pathname)) return Response.json(WHOAMI_NO_CUT);
    return Response.json(
      { code: "TEST_REFUSED", error: "the test server takes no write" },
      { status: 400 }
    );
  },
});
afterAll(() => server.stop(true));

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
      DISPATCH_URL: `http://127.0.0.1:${server.port}`,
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
  const calls: readonly (readonly [string, (value: string) => string[]])[] = [
    [
      "--question-file",
      (value) => [
        "ask",
        "--issue",
        "INFRA-6037",
        "--question",
        value,
        "--option",
        "A",
        "--option",
        "B",
      ],
    ],
    ["--body-file", (value) => ["comment", "--issue", "INFRA-6037", "--body", value]],
    ["--body-file", (value) => ["message", "--issue", "INFRA-6037", "--body", value]],
    [
      "--summary-file",
      (value) => ["request-approval", "--issue", "INFRA-6037", "--summary", value],
    ],
    ["--query-file", (value) => ["search", "--query", value]],
  ];

  test("a stdin path exits 2 before any request and names the flag's file twin", async () => {
    for (const [twin, argv] of calls) {
      const refused = await run(argv("/dev/stdin"));
      expect(refused.code, refused.stdout).toBe(2);
      expect(refused.stdout).toContain(`${twin} -`);
      expect(requests, argv("/dev/stdin").join(" ")).toEqual([]);
    }
  });

  test("the same call with prose reaches the server", async () => {
    for (const [, argv] of calls) {
      requests.length = 0;
      await run(argv(prose));
      const sent = requests.filter((request) => !asksWhoami(request.split(" ")[1] ?? ""));
      expect(sent.length, argv(prose).join(" ")).toBeGreaterThan(0);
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
