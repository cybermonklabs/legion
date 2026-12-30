import { afterAll, beforeEach, describe, expect, test } from "bun:test";
import { dispatchToolSpecs } from "@legion/contracts";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { runDispatchCli } from "../dispatch-cli";
import { commandFlags, commandName, parseCommand } from "../dispatch-command";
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

const prose =
  "Agents pass /dev/stdin to --question and the Inbox shows the path. Should dispatch ask refuse it?";

const spellings = [
  [["--question", "/dev/stdin"], "/dev/stdin"],
  [["--question", "/dev/fd/0"], "/dev/fd/0"],
  [["--question", "/proc/self/fd/0"], "/proc/self/fd/0"],
  [["--question=/dev/stdin"], "/dev/stdin"],
] as const;

describe("a question that is only a stdin path", () => {
  test("each spelling of stdin is refused with one problem that names it and --question-file -, listing no flags", () => {
    for (const [given, path] of spellings) {
      const label = given.join(" ");
      const parsed = parseCommand(["ask", "--issue", "DSP-1", ...given], noFiles);
      expect(parsed, label).toMatchObject({
        kind: "refused",
        tool: "dispatch_ask",
        aboutAFlag: false,
      });
      const problems = parsed.kind === "refused" ? parsed.problems : [];
      expect(problems, label).toHaveLength(1);
      expect(problems[0], label).toContain("--question-file -");
      expect(problems[0], label).toContain(path);
    }
  });

  test("every command that offers --question refuses each spelling", () => {
    const commands = dispatchToolSpecs
      .filter((spec) => commandFlags(spec.name).includes("--question"))
      .map((spec) => commandName(spec.name));
    expect(commands).toEqual(expect.arrayContaining(["ask", "edit-ask"]));
    for (const command of commands) {
      for (const [given] of spellings) {
        expect(
          parseCommand([...command.split(" "), ...given], noFiles),
          `${command} ${given.join(" ")}`
        ).toMatchObject({
          kind: "refused",
          problems: [expect.stringContaining("--question-file -")],
        });
      }
    }
  });
});

describe("questions that still pass", () => {
  test("prose that mentions /dev/stdin is sent as written", () => {
    expect(parseCommand(["ask", "--issue", "DSP-1", "--question", prose], noFiles)).toEqual({
      kind: "call",
      tool: "dispatch_ask",
      args: { issue: "DSP-1", question: prose },
      dryRun: false,
    });
  });

  test("--question-file reads stdin and sends its bytes unchanged, even bytes that name stdin", () => {
    for (const held of [`${prose}\n\nThe options follow.\n`, "/dev/stdin"]) {
      for (const path of ["-", "/dev/stdin"]) {
        expect(
          parseCommand(["ask", "--issue", "DSP-1", "--question-file", path], stdinHolds(held)),
          `${path} holding ${JSON.stringify(held)}`
        ).toEqual({
          kind: "call",
          tool: "dispatch_ask",
          args: { issue: "DSP-1", question: held },
          dryRun: false,
        });
      }
    }
  });

  test("a stdin path given to a flag that takes no question is sent as text", () => {
    expect(parseCommand(["search", "--query", "/dev/stdin"], noFiles)).toEqual({
      kind: "call",
      tool: "dispatch_search",
      args: { query: "/dev/stdin" },
      dryRun: false,
    });
  });
});

const makeDirectory = temporaryDirectories("dispatch-stdin-question");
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

describe("dispatch ask, the control of dispatch://INFRA-6971", () => {
  const ask = ["ask", "--dry-run", "--issue", "INFRA-6037"];
  const options = ["--option", "A", "--option", "B"];
  const sent = (question: string) => ({
    issue: "INFRA-6037",
    question,
    options: [{ label: "A" }, { label: "B" }],
  });

  test("a question that is only /dev/stdin exits 2 before any request and names --question-file -", async () => {
    for (const argv of [
      [...ask, "--question", "/dev/stdin", ...options],
      [...ask.filter((word) => word !== "--dry-run"), "--question", "/dev/stdin", ...options],
    ]) {
      const refused = await run(argv);
      expect(refused.code, refused.stdout).toBe(2);
      expect(refused.stdout).toContain("--question-file -");
      expect(requests, argv.join(" ")).toEqual([]);
    }
  });

  test("the recorder sees the same ask when its question is prose", async () => {
    await run(["ask", "--issue", "INFRA-6037", "--question", prose, ...options]);
    expect(requests).toContainEqual(expect.stringMatching(/^POST .*\/asks$/));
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
