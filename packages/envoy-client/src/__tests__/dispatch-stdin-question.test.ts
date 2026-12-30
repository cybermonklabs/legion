import { afterAll, beforeEach, describe, expect, test } from "bun:test";
import { dispatchToolSpecs } from "@legion/contracts";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { runDispatchCli } from "../dispatch-cli";
import { commandHelp, commandName, parseCommand } from "../dispatch-command";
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

describe("a question that is only a stdin path", () => {
  // If this test fails because it is brittle, delete it.
  test("dispatch ask refuses --question /dev/stdin, names --question-file - and lists no flags", () => {
    expect(parseCommand(["ask", "--issue", "DSP-1", "--question", "/dev/stdin"], noFiles)).toEqual({
      kind: "refused",
      tool: "dispatch_ask",
      problems: [
        '--question /dev/stdin sends the text "/dev/stdin" as the question, not what stdin holds. --question-file - reads the question from stdin.',
      ],
      aboutAFlag: false,
    });
  });

  test("each spelling of stdin is refused, also after =", () => {
    for (const [given, path] of [
      [["--question", "/dev/fd/0"], "/dev/fd/0"],
      [["--question", "/proc/self/fd/0"], "/proc/self/fd/0"],
      [["--question=/dev/stdin"], "/dev/stdin"],
    ] as const) {
      expect(parseCommand(["ask", "--issue", "DSP-1", ...given], noFiles), given.join(" ")).toEqual(
        {
          kind: "refused",
          tool: "dispatch_ask",
          problems: [
            `--question ${path} sends the text "${path}" as the question, not what stdin holds. --question-file - reads the question from stdin.`,
          ],
          aboutAFlag: false,
        }
      );
    }
  });

  test("every command that offers --question refuses it", () => {
    const commands = dispatchToolSpecs
      .filter((spec) => commandHelp(spec.name).split("\n").includes("  --question <text>"))
      .map((spec) => commandName(spec.name));
    expect(commands).toEqual(expect.arrayContaining(["ask", "edit-ask"]));
    for (const command of commands) {
      expect(
        parseCommand([...command.split(" "), "--question", "/dev/stdin"], noFiles),
        command
      ).toMatchObject({
        kind: "refused",
        problems: [expect.stringContaining("--question-file - reads the question from stdin")],
      });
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

  test("--question-file reads stdin and sends its bytes unchanged", () => {
    const held = `${prose}\n\nThe options follow.\n`;
    for (const path of ["-", "/dev/stdin"]) {
      expect(
        parseCommand(["ask", "--issue", "DSP-1", "--question-file", path], stdinHolds(held)),
        path
      ).toEqual({
        kind: "call",
        tool: "dispatch_ask",
        args: { issue: "DSP-1", question: held },
        dryRun: false,
      });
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
    return Response.json({ error: `unexpected ${request.method} ${pathname}` }, { status: 500 });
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

describe("dispatch ask --dry-run, the control of dispatch://INFRA-6971", () => {
  const ask = ["ask", "--dry-run", "--issue", "INFRA-6037"];
  const options = ["--option", "A", "--option", "B"];

  test("a question that is only /dev/stdin exits 2 before any request and names --question-file -", async () => {
    const refused = await run([...ask, "--question", "/dev/stdin", ...options]);
    expect(refused.code, refused.stdout).toBe(2);
    expect(refused.stdout).toContain("--question-file -");
    expect(requests).toEqual([]);
  });

  test("prose that mentions /dev/stdin passes", async () => {
    const passed = await run([...ask, "--question", prose, ...options]);
    expect(passed.code, passed.stdout).toBe(0);
    expect(JSON.parse(passed.stdout)).toMatchObject({ issue: "INFRA-6037", question: prose });
  });

  test("--question-file - keeps the question on stdin", async () => {
    const held = `${prose}\n`;
    const passed = await run([...ask, "--question-file", "-", ...options], held);
    expect(passed.code, passed.stdout).toBe(0);
    expect(JSON.parse(passed.stdout)).toMatchObject({ issue: "INFRA-6037", question: held });
  });
});
