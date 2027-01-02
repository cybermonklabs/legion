import { Database } from "bun:sqlite";
import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { type ChildProcessWithoutNullStreams, spawn, spawnSync } from "node:child_process";
import { once } from "node:events";
import {
  closeSync,
  cpSync,
  existsSync,
  mkdirSync,
  mkdtempSync,
  openSync,
  readFileSync,
  realpathSync,
  rmSync,
  statSync,
  symlinkSync,
  utimesSync,
  writeFileSync,
  writeSync,
} from "node:fs";
import { homedir, tmpdir } from "node:os";
import { dirname, join, relative } from "node:path";
import {
  BUILD_RUNNING,
  CHANGED_FILE,
  CHANGED_FILES,
  CHANGED_STATUS,
  EMPTY_INDEX,
  EXCLUDED_REPOS,
  FROZEN_INDEX,
  findForbiddenMatches,
  INCOMPLETE_INDEX,
  LEGION_CODEGRAPH_RULE,
  MAINTENANCE_ONLY,
  NO_INDEX,
  OVERSIZED_WAL,
} from "./codegraph-text-forbidden.ts";

const plugin = process.env.CODEGRAPH_PLUGIN;
if (!plugin)
  throw new Error("Set CODEGRAPH_PLUGIN to the installed @bopstack/pi-codegraph directory.");
const pluginSrc = join(plugin, "src");
const cliRoot = process.env.CODEGRAPH_CLI_ROOT || "/opt/codegraph";
const cliBin = join(cliRoot, "bin");
const cli = join(cliBin, "codegraph");
const node = join(cliRoot, "node");
const { default: register } = await import(join(pluginSrc, "index.ts"));
const {
  route_action: route,
}: {
  route_action: (params: Params, signal?: AbortSignal) => Promise<Result>;
} = await import(join(pluginSrc, "router.ts"));
const { format_output: format } = await import(join(pluginSrc, "output.ts"));
const { render_result: render } = await import(join(pluginSrc, "render.ts"));
const { UNSUPPORTED } = await import(join(pluginSrc, "unsupported.ts"));
const { BUILD_GATE } = await import(join(pluginSrc, "build_gate.ts"));
// A full build passes the plugin's build gate. Text rows must not wait on the runner's free memory, as in the session
// image's check, and the gate runs flock(1) from PATH: the rows that set PATH link the flock(1) on this test's own.
BUILD_GATE.headroom_bytes = 0;
const flock = Bun.which("flock");
if (!flock)
  throw new Error("flock(1) is not on this test's PATH, and the plugin's build gate runs it.");
// init and index refuse a project_path that is not an existing directory.
const projectDir = mkdtempSync(join(process.env.TMPDIR || tmpdir(), "cg-project."));

type Params = Record<string, unknown>;
type Result = { content: { text: string }[]; details: Record<string, unknown> };
type Prompt = string | string[];
type PromptHook = (event: { systemPrompt: Prompt }) => { systemPrompt: Prompt } | undefined;
const marker = "Use `codegraph`";
const maintenance = ["init", "index", "sync", "unlock"];
const actions = [
  "help",
  "search",
  "explore",
  "node",
  "callers",
  "callees",
  "files",
  "status",
  "impact",
  "affected",
  ...maintenance,
];
const textOf = (result: Result) => result.content.map(({ text }) => text).join("\n");

function clean(text: string, where: string) {
  const matches = findForbiddenMatches(text);
  expect(
    matches,
    `${where} contains forbidden advice: ${matches.map((m) => `F${m.id} on line ${m.lineNumber}: ${m.match}`).join("; ")}`
  ).toEqual([]);
}

function includes(text: string, fact: string, where: string) {
  expect(text, `${where} is missing ${JSON.stringify(fact)}`).toContain(fact);
}

function registration() {
  type Tool = { promptGuidelines: string[] };
  const captured: { tool?: Tool; hook?: PromptHook } = {};
  register({
    registerTool(value: Tool) {
      captured.tool = value;
    },
    on(event: string, handler: PromptHook) {
      if (event === "before_agent_start") captured.hook = handler;
    },
  });
  const { tool, hook } = captured;
  if (!tool || !hook) throw new Error("Plugin did not register its CodeGraph tool and prompt hook");
  return { tool, hook };
}

function* strings(
  value: unknown,
  path: string,
  seen = new Set<object>()
): Generator<[string, string]> {
  if (typeof value === "string") yield [path, value];
  else if (value && typeof value === "object" && !seen.has(value)) {
    seen.add(value);
    for (const key of Reflect.ownKeys(value)) {
      const property = Object.getOwnPropertyDescriptor(value, key);
      if (property && "value" in property)
        yield* strings(property.value, `${path}.${String(key)}`, seen);
    }
  }
}

describe("F rules catch the plugin's own maintenance advice", () => {
  // Planted control: each line names maintenance a session must not run, and the rule beside it must catch it.
  for (const [line, id] of [
    [
      "Error: CodeGraph is not initialized in linked worktree /w. Run the CodeGraph tool's init action for this worktree.",
      6,
    ],
    ["CodeGraph found a stale index lock. Run its unlock action, then retry.", 6],
    ["CodeGraph found a stale index lock. Run its unlock action, then retry.", 7],
    [
      "CodeGraph did not start the index: another build holds the lock. Retry once that build ends.",
      7,
    ],
    ["Retry (once the lock is free).", 7],
    ['Use the "unlock" action.', 6],
    [
      "Waiting for the pod's CodeGraph build lock /l: PID 42 has run codegraph index of /w for 5 s.",
      1,
    ],
    [
      "CodeGraph's build lock /l was replaced during this init: another build may have run at the same time. Re-run index if the results look wrong.",
      3,
    ],
    ["Use init on this project first.", 8],
    ["Run the CodeGraph tool's init action in this worktree.", 8],
    ["Call initialize before you query the graph.", 8],
    ["If it is stale, delete /p/.codegraph/codegraph.lock.", 9],
    ["rm -f /p/.codegraph/codegraph.lock", 9],
    ["CodeGraph found a stale index lock. Run its unlock action.", 9],
    ["Delete /p/.codegraph/writer.pid, then start the index.", 9],
  ] as const)
    test(`F${id} fires on: ${line}`, () => {
      expect(findForbiddenMatches(line).map(({ id }) => id)).toContain(id);
    });
  // Each rule reads an instruction, not a report of what a process did or could not do, a word inside a path, or a
  // word in the next sentence.
  for (const [line, id] of [
    ["PID 42 has run CodeGraph's init action on /p/fix-init-race for 2 min.", 8],
    ["PID 42 has already run init on /p.", 8],
    ["Run the tests in /p/fix-init-race.", 8],
    ["Use the file init.py in /p.", 8],
    ["CodeGraph not initialized in /w/run init.", 8],
    ['The runner prints "Run finished." Init was skipped.', 8],
    ["The warm-up has run unlock on /p.", 9],
    ["Delete nothing. The index holds a lock while it builds.", 9],
    ["Lock file: /work/remove-lock/.codegraph/codegraph.lock.", 9],
    ["CodeGraph could not remove the lock file: Permission denied.", 9],
  ] as const)
    test(`F${id} does not fire on: ${line}`, () => {
      expect(findForbiddenMatches(line).map(({ id }) => id)).not.toContain(id);
    });
  for (const line of [
    LEGION_CODEGRAPH_RULE,
    NO_INDEX,
    BUILD_RUNNING,
    MAINTENANCE_ONLY,
    "CodeGraph index busy: PID 1, action index, age 1.0s.",
    "CodeGraph index is not initialized in this project.",
    "Removed stale lock file from the CodeGraph index.",
    "Waiting for the pod's CodeGraph build lock /l: PID 42 has been building the CodeGraph index of /w for 5 s.",
    "3\texport function retry() { return 1; }",
  ])
    test(`no rule fires on: ${line.slice(0, 60)}`, () => {
      expect(findForbiddenMatches(line)).toEqual([]);
    });
});

describe("A — registered tool and prompt", () => {
  // If this test fails because it is brittle, delete it.
  test("A1 — all registered strings pass F and guidelines contain the rule", () => {
    const { tool } = registration();
    clean(
      [...strings(tool, "tool")].map(([path, value]) => `${path}\n${value}`).join("\n"),
      "registration"
    );
    expect(tool.promptGuidelines).toContain(LEGION_CODEGRAPH_RULE);
  });
  test("A2 — string prompt appends the rule once", () => {
    const { hook } = registration();
    const result = hook({ systemPrompt: "original" });
    expect(typeof result?.systemPrompt).toBe("string");
    const text = String(result?.systemPrompt);
    clean(text, "string prompt");
    expect(text.startsWith("original\n\n")).toBe(true);
    expect(text.split(LEGION_CODEGRAPH_RULE)).toHaveLength(2);
    expect(hook({ systemPrompt: text })).toBeUndefined();
  });
  test("A3 — array prompt appends one rule block separated by a blank line", () => {
    const { hook } = registration();
    const result = hook({ systemPrompt: ["original", "second"] });
    expect(result?.systemPrompt).toEqual(["original", "second", expect.any(String)]);
    const block = result?.systemPrompt[2] ?? "";
    clean(block, "array prompt block");
    expect(block).toMatch(/^\n\n/);
    expect(block.split(LEGION_CODEGRAPH_RULE)).toHaveLength(2);
  });
  test("A4 — existing marker in string or array suppresses insertion", () => {
    const { hook } = registration();
    expect(hook({ systemPrompt: `original\n\n${marker}` })).toBeUndefined();
    expect(hook({ systemPrompt: ["original", marker, "last"] })).toBeUndefined();
  });
  test("A5 — the warm-up rule stops only local calls; a call with a nonempty repo or ref stays allowed", async () => {
    const { tool } = registration();
    const help = textOf(await route({ action: "help" }));
    for (const [where, text] of [
      ["guidelines", tool.promptGuidelines.join("\n")],
      ["help", help],
    ] as const) {
      expect(text, where).toContain("make no local `codegraph` call");
      expect(text, where).toContain(
        "A call with a nonempty `repo` or `ref` asks the hosted CodeGraph service, not this index, so the warm-up does not stop it."
      );
      expect(text, where).not.toContain("make no `codegraph` call");
    }
  });
});

// If this test fails because it is brittle, delete it.
test("B — help documents all 14 actions without maintenance examples", async () => {
  const help = textOf(await route({ action: "help" }));
  clean(help, "help");
  includes(help, LEGION_CODEGRAPH_RULE, "help");
  for (const action of actions) {
    const rows = help.split("\n").filter((line) => line.startsWith(`| \`${action}\` |`));
    expect(rows, `help table rows for ${action}`).toHaveLength(1);
    if (maintenance.includes(action))
      includes(rows.join(""), "the launcher's warm-up only", `${action} help row`);
  }
});

let scratch: string;
let stubDir: string;
let toolDir: string;
let argvLog: string;

beforeAll(() => {
  scratch = mkdtempSync(join(process.env.TMPDIR || tmpdir(), "cg-text."));
  stubDir = join(scratch, "stub");
  mkdirSync(stubDir);
  argvLog = join(stubDir, "argv");
  writeFileSync(
    join(stubDir, "codegraph"),
    `#!/bin/sh
printf '%s\\n' "$@" >> "$CG_TEST_ARGV"
[ -z "$CG_TEST_HANDOFF" ] || printf '%s\\n%s\\n' "\${CODEGRAPH_BUILD_LOCK_FD-unset}" "$("$CG_TEST_STAT" -L -c 3:%d:%i /proc/self/fd/3 2>/dev/null || echo 'no descriptor 3')" > "$CG_TEST_HANDOFF"
printf '%s' "$CG_TEST_STDOUT"
printf '%s' "$CG_TEST_STDERR" >&2
exit "\${CG_TEST_EXIT:-0}"
`,
    { mode: 0o755 }
  );
  symlinkSync(flock, join(stubDir, "flock"));
  toolDir = join(scratch, "tools");
  mkdirSync(toolDir);
  symlinkSync(flock, join(toolDir, "flock"));
});

async function withEnv<T>(
  env: Record<string, string | undefined>,
  work: () => Promise<T>
): Promise<T> {
  const prior = Object.entries(env).map(([key, value]) => {
    const previous = process.env[key];
    if (value === undefined) delete process.env[key];
    else process.env[key] = value;
    return [key, previous] as const;
  });
  try {
    return await work();
  } finally {
    for (const [key, value] of prior) {
      if (value === undefined) delete process.env[key];
      else process.env[key] = value;
    }
  }
}

async function stub(
  params: Params,
  {
    stdout = "",
    stderr = "",
    exit = 0,
    signal,
  }: {
    stdout?: string;
    stderr?: string;
    exit?: number;
    signal?: AbortSignal;
  } = {}
): Promise<{ result: Result; argv: string[] }> {
  rmSync(argvLog, { force: true });
  const result = await withEnv(
    {
      PATH: stubDir,
      TMPDIR: scratch,
      CG_TEST_ARGV: argvLog,
      CG_TEST_STDOUT: stdout,
      CG_TEST_STDERR: stderr,
      CG_TEST_EXIT: String(exit),
    },
    () => route(params, signal)
  );
  return {
    result,
    argv: existsSync(argvLog) ? readFileSync(argvLog, "utf8").trimEnd().split("\n") : [],
  };
}

describe("C — guards refuse without invoking the CLI", () => {
  for (const action of ["init", "index"]) {
    for (const [label, project_path] of [
      ["missing", undefined],
      ["root", "/"],
      ["home", homedir()],
    ] as const) {
      test(`${action} --force with ${label} path`, async () => {
        const { result, argv } = await stub({ action, force: true, project_path });
        expect(argv).toEqual([]);
        const text = textOf(result);
        clean(text, `${action} force guard`);
        expect(text).toMatch(/--force (is not supported|requires)/);
      });
    }
    test(`${action} missing project_path without force`, async () => {
      const { result, argv } = await stub({ action });
      expect(argv).toEqual([]);
      const text = textOf(result);
      clean(text, `${action} missing-parameter guard`);
      includes(text, 'missing the required "project_path" parameter', action);
      expect(text).not.toContain("Example:");
    });
  }
  const guards: [string, Params, string][] = [
    ["search no query", { action: "search" }, 'missing the required "query" parameter'],
    [
      "unlock without an index",
      { action: "unlock", project_path: projectDir },
      "CodeGraph index is not initialized in this project.",
    ],
    ["node no file or symbol", { action: "node" }, 'requires at least one of "file" or "symbol"'],
    ["unknown action", { action: "not-an-action" }, 'Unknown codegraph action: "not-an-action"'],
    ["missing action", {}, 'Unknown codegraph action: "(missing action)"'],
    ...Object.keys(UNSUPPORTED).map((action): [string, Params, string] => [
      action,
      { action },
      "not supported through this tool",
    ]),
  ];
  for (const [label, params, refusal] of guards)
    test(label, async () => {
      const { result, argv } = await stub(params);
      expect(argv).toEqual([]);
      const text = textOf(result);
      clean(text, label);
      includes(text, refusal, label);
    });
});

describe("D — CLI argv remains unchanged", () => {
  const cases: [string, Params, string[]][] = [
    [
      "search",
      { query: "auth session", limit: 8, kind: "function", project_path: "/p" },
      ["query", "auth session", "--limit", "8", "--kind", "function", "--path", "/p"],
    ],
    [
      "explore",
      { query: "auth session", max_files: 5, project_path: "/p" },
      ["explore", "auth session", "--max-files", "5", "--path", "/p"],
    ],
    [
      "node",
      { file: "src/a.ts", offset: 3, limit: 8, symbols_only: true, project_path: "/p" },
      [
        "node",
        "--file",
        "src/a.ts",
        "--offset",
        "3",
        "--limit",
        "8",
        "--symbols-only",
        "--path",
        "/p",
      ],
    ],
    [
      "callers",
      { symbol: "target", limit: 2, project_path: "/p" },
      ["callers", "target", "--limit", "2", "--path", "/p"],
    ],
    [
      "callees",
      { symbol: "target", limit: 2, project_path: "/p" },
      ["callees", "target", "--limit", "2", "--path", "/p"],
    ],
    [
      "files",
      {
        filter: "src/",
        format: "flat",
        max_depth: 2,
        pattern: "*.ts",
        no_metadata: true,
        project_path: "/p",
      },
      [
        "files",
        "--filter",
        "src/",
        "--format",
        "flat",
        "--max-depth",
        "2",
        "--pattern",
        "*.ts",
        "--no-metadata",
        "--path",
        "/p",
      ],
    ],
    ["status", { project_path: "/p" }, ["status", "/p"]],
    [
      "impact",
      { symbol: "target", depth: 3, project_path: "/p" },
      ["impact", "target", "--depth", "3", "--path", "/p"],
    ],
    [
      "affected",
      {
        files: ["src/a.ts", "src/b.ts"],
        depth: 2,
        filter: "*.test.ts",
        project_path: "/p",
        quiet: true,
      },
      [
        "affected",
        "src/a.ts",
        "src/b.ts",
        "--depth",
        "2",
        "--filter",
        "*.test.ts",
        "--path",
        "/p",
        "--quiet",
      ],
    ],
    ["init", { project_path: projectDir, verbose: true }, ["init", projectDir, "-v"]],
    ["index", { project_path: projectDir, force: true }, ["index", projectDir, "-f"]],
    // The plugin drops a write action's quiet flag (the quiet sync row below); unlock runs no CLI (C).
    ["sync", { project_path: "/p" }, ["sync", "/p"]],
  ];
  for (const [action, params, args] of cases)
    test(action, async () => {
      const { result, argv } = await stub({ action, ...params }, { stdout: "stub ran" });
      expect(argv).toEqual(args);
      expect(textOf(result)).toBe("stub ran");
    });
  test("sync with quiet", async () => {
    const { result, argv } = await stub(
      { action: "sync", project_path: "/p", quiet: true },
      { stdout: "stub ran" }
    );
    expect(argv).toEqual(["sync", "/p"]);
    expect(textOf(result)).toBe("");
    expect(result.details.exit_code).toBe(0);
  });
});

describe("D — a full build names its lock descriptor for the image's codegraph", () => {
  // gVisor lists no flock(2) lock in fdinfo, so the image's codegraph takes its caller's lock only on the descriptor
  // that CODEGRAPH_BUILD_LOCK_FD names, as FD:DEVICE:INODE. The stub records the variable beside the device and inode
  // of its own descriptor 3. A stale variable in the plugin's environment does not reach the CLI.
  const stat = Bun.which("stat");
  for (const [action, params, holds] of [
    ["index", { action: "index", project_path: projectDir, force: true }, true],
    ["status", { action: "status", project_path: "/p" }, false],
  ] as const)
    test(`${action} ${holds ? "names the lock on descriptor 3" : "names none"}`, async () => {
      if (!stat)
        throw new Error("stat(1) is not on this test's PATH; the stub reads its descriptor 3.");
      // The gate reads its lock path when the plugin loads.
      const lock = BUILD_GATE.lock_path;
      const seen = join(scratch, "handoff-seen");
      rmSync(seen, { force: true });
      const { result } = await withEnv(
        { CODEGRAPH_BUILD_LOCK_FD: "9:1:1", CG_TEST_HANDOFF: seen, CG_TEST_STAT: stat },
        () => stub(params, { stdout: "stub ran" })
      );
      expect(textOf(result)).toBe("stub ran");
      const [named, held] = readFileSync(seen, "utf8").trimEnd().split("\n");
      if (holds) {
        const { dev, ino } = statSync(lock, { bigint: true });
        expect(named).toBe(`3:${dev}:${ino}`);
        expect(held).toBe(named);
      } else {
        expect(named).toBe("unset");
      }
    });
});

function formatted({
  stdout = "",
  stderr = "",
  exit = 0,
  action = "status",
}: {
  stdout?: string;
  stderr?: string;
  exit?: number;
  action?: string;
}) {
  return textOf(
    format({ stdout_head: stdout, stderr, exit_code: exit, temp_file_path: "" }, { action })
  );
}

const rebuildNotice =
  'An index rebuild ("codegraph index") is running in another process — this answer comes from the part of the index it has rebuilt so far.';
const rebuiltPart = "This answer comes from the part of the index it has rebuilt so far.";
const fileRecord = "  CodeGraph not initialized in /example.ts";
const fileParams = { action: "files", format: "flat", no_metadata: true };
// The F rows name the empty project: without it the plugin reads the
// cwd, and from a linked worktree with no index it refuses before the
// stub CLI runs.
const streamArgs = { ...fileParams, project_path: projectDir };
const theme = { fg: (_style: string, text: string) => text };

function truncationPath(result: Result, kind: string) {
  expect(result.details.truncated).toBe(true);
  expect(result.details.truncatedBy).toBe(kind);
  const path = String(result.details.output_path);
  expect(dirname(path)).toBe(scratch);
  expect(textOf(result)).toEndWith(
    `\n\n[output truncated — full output saved to: ${path}]\n[size: ${(Number(result.details.totalBytes) / 1024).toFixed(1)}KB, lines: ${result.details.totalLines}]\n`
  );
  return path;
}

describe("F — streams and saved output", () => {
  for (const row of [
    {
      label: "stdout only",
      stdout: "normal output",
      stderr: "",
      exit: 0,
      expected: "normal output",
    },
    {
      label: "stderr only on failure",
      stdout: "",
      stderr: "plain error",
      exit: 1,
      expected: "plain error",
    },
    {
      label: "both on failure",
      stdout: "normal output",
      stderr: "✗ CodeGraph not initialized in /proj",
      exit: 1,
      expected: `normal output\n\n[stderr]\n✗ CodeGraph not initialized in /proj. ${NO_INDEX}`,
    },
    {
      label: "other stderr omitted on success",
      stdout: "normal output",
      stderr: "debug detail",
      exit: 0,
      expected: "normal output",
    },
  ])
    test(row.label, async () => {
      const { result } = await stub(streamArgs, row);
      expect(textOf(result)).toBe(row.expected);
      expect(formatted({ ...row, action: "files" })).toBe(row.expected);
    });
  for (const glyph of ["⚠", "[!]"])
    test(`success puts filtered ${glyph} stderr before stdout`, async () => {
      const { result } = await stub(streamArgs, {
        stdout: "normal output",
        stderr: `${glyph} ${rebuildNotice}`,
      });
      const text = textOf(result);
      clean(text, "visible success warning");
      includes(text, BUILD_RUNNING, "visible success warning");
      expect(text).toStartWith(`${glyph} `);
      expect(text).toEndWith("normal output");
    });
  test("cancellation via AbortSignal", async () => {
    const controller = new AbortController();
    const pending = stub(streamArgs, { signal: controller.signal });
    controller.abort();
    const { result } = await pending;
    expect(textOf(result)).toBe("CodeGraph execution was cancelled.");
  });
  test("CLI unavailable on PATH", async () => {
    const missing = join(scratch, "no-cli");
    mkdirSync(missing);
    const result = await withEnv({ PATH: missing, TMPDIR: scratch }, () => route(streamArgs));
    expect(textOf(result)).toStartWith("CodeGraph CLI is unavailable on PATH:");
  });
  for (const [kind, lines] of [
    ["lines", Array.from({ length: 3100 }, (_, i) => `file${i}.ts`)],
    ["bytes", Array.from({ length: 600 }, (_, i) => `${i}-${"x".repeat(95)}.ts`)],
  ] as const) {
    const stdout = ["stdout-start.ts", fileRecord, ...lines, "stdout-end.ts", ""].join("\n");
    test(`${kind} truncation saves all stdout and rewrites stderr`, async () => {
      const { result } = await stub(streamArgs, {
        stdout,
        stderr: `✗ CodeGraph not initialized in /proj\n⚠ ${rebuildNotice}\n`,
        exit: 1,
      });
      const path = truncationPath(result, kind);
      const rendered = render(result, { expanded: true }, theme, streamArgs).render(256).join("\n");
      const saved = readFileSync(path, "utf8");
      clean(saved, "saved output");
      expect(saved).toEndWith(stdout);
      includes(saved, `/proj. ${NO_INDEX}`, "saved error");
      includes(saved, BUILD_RUNNING, "saved warning");
      for (const base of [path, path.slice(0, -4)])
        for (const ext of [".out", ".err"]) expect(existsSync(`${base}${ext}`)).toBe(false);
      expect(rendered).toContain(path);
      includes(rendered, fileRecord, "rendered file path");
    });
    for (const glyph of ["⚠", "[!]"])
      test(`${kind} truncation keeps ${glyph} warning at the front`, async () => {
        const { result } = await stub(streamArgs, {
          stdout,
          stderr: `${glyph} ${rebuildNotice}\n`,
        });
        const text = textOf(result);
        clean(text, "truncated success warning");
        includes(text, BUILD_RUNNING, "visible truncated warning");
        expect(text).toStartWith(`${glyph} `);
        const note = text.indexOf("\n\n[output truncated");
        const head = text.indexOf("stdout-start.ts");
        expect(head).toBeGreaterThan(0);
        includes(text.slice(0, head), BUILD_RUNNING, "warning before stdout head");
        expect(note).toBeGreaterThan(head);
        expect(text).not.toContain("stdout-end.ts");
        truncationPath(result, kind);
      });
  }
});

describe("G — returned data is not advice", () => {
  const rows = [
    ["numbered source", "node", '12\t// Run "codegraph sync" to update the index'],
    ["fenced source", "explore", '```ts\n⚠ Run "codegraph sync" to update the index\n```'],
    [
      "echo of missing-index query",
      "search",
      'No results found for "CodeGraph not initialized in /p"',
    ],
    [
      "echo of command query",
      "search",
      'No results found for "Run \\"codegraph sync\\" to update the index"',
    ],
    ["bare-space-indented record inside flat output", "files", `src/index.ts\n${fileRecord}`],
    ["ordinary path", "files", "src/index.ts"],
    ["affected --quiet with no answer", "affected", ""],
    ["error without advice", "node", '✗ Symbol "target" not found'],
  ];
  for (const [label, action, stdout] of rows)
    test(label, () => {
      expect(formatted({ action, stdout })).toBe(stdout);
    });
});

describe("I — hosted answers and refusals carry no maintenance advice", () => {
  // repo and ref send a read action to the hosted query service. A local server stands in for the service and the
  // plugin's credential seam gives a fixed token, so these rows run no git and reach no network.
  const repo = "github.com/cybermonklabs/legion";
  const ref = "pr:1";
  const commit = "a".repeat(40);
  const hostedArgs = { action: "callers", symbol: "main", repo: "cybermonklabs/legion", ref };
  const header = `Hosted CodeGraph answer for ${repo} at ${commit.slice(0, 12)} (ref ${ref}).`;
  const stderr = `✗ CodeGraph not initialized in /proj\n⚠ ${rebuildNotice}\n`;
  let reply: { status: number; body: Record<string, unknown> } = { status: 500, body: {} };
  let url = "";
  let stopServer = () => {};
  beforeAll(async () => {
    // The plugin's path comes from CODEGRAPH_PLUGIN at run time, as for every plugin module here.
    const { HOSTED } = await import(join(pluginSrc, "hosted.ts"));
    HOSTED.read_token = async () => "hosted-test-token";
    const server = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      fetch: () => Response.json(reply.body, { status: reply.status }),
    });
    url = `http://127.0.0.1:${server.port}`;
    stopServer = () => void server.stop(true);
  });
  afterAll(() => stopServer());
  function ask(status: number, body: Record<string, unknown>) {
    reply = { status, body };
    return withEnv(
      {
        CODEGRAPH_QUERY_URL: url,
        TMPDIR: scratch,
        HTTP_PROXY: undefined,
        http_proxy: undefined,
      },
      () => route(hostedArgs)
    );
  }
  const answered = (fields: Record<string, unknown>) => ({
    state: "answered",
    repo,
    ref,
    commit,
    requestedCommit: commit,
    stdout: "",
    stderr: "",
    exitCode: 0,
    ...fields,
  });
  test("an answer rewrites the CLI's advice as a local run does", async () => {
    const text = textOf(
      await ask(200, answered({ stdout: "main  src/main.ts:1", stderr, exitCode: 1 }))
    );
    clean(text, "hosted answer");
    expect(text).toStartWith(`${header}\nmain  src/main.ts:1`);
    includes(text, `/proj. ${NO_INDEX}`, "hosted answer");
    includes(text, BUILD_RUNNING, "hosted answer");
    // The build stops only local calls: a hosted answer must not tell the agent to stop hosted calls too.
    includes(text, "make no local `codegraph` call until it ends", "hosted answer");
    expect(text).not.toContain("make no `codegraph` call");
  });
  test("a truncated answer saves filtered output", async () => {
    const stdout = Array.from({ length: 3100 }, (_, i) => `caller${i}  src/c${i}.ts:1`).join("\n");
    const result = await ask(200, answered({ stdout, stderr, exitCode: 1 }));
    clean(textOf(result), "truncated hosted answer");
    const path = String(result.details.output_path);
    expect(dirname(path)).toBe(scratch);
    const saved = readFileSync(path, "utf8");
    clean(saved, "hosted saved output");
    expect(saved).toStartWith("caller0  src/c0.ts:1\n");
    includes(saved, "caller3099  src/c3099.ts:1", "hosted saved output");
    includes(saved, `/proj. ${NO_INDEX}`, "hosted saved error");
    includes(saved, BUILD_RUNNING, "hosted saved warning");
  });
  for (const [label, status, body, expected] of [
    [
      "preparing",
      202,
      { state: "preparing", requestedCommit: commit, etaSeconds: 30 },
      `The hosted CodeGraph service is indexing ${repo} at ${commit.slice(0, 12)} (ref ${ref}); ask again in about 30 seconds.`,
    ],
    [
      "no credential",
      401,
      { state: "refused", reason: "no credential" },
      `The hosted CodeGraph service refused to answer about ${repo}: no credential.`,
    ],
    [
      "refused",
      403,
      { state: "refused", reason: `the caller's GitHub credential cannot clone ${repo}` },
      `The hosted CodeGraph service refused to answer about ${repo}: the caller's GitHub credential cannot clone ${repo}.`,
    ],
    [
      "missing ref",
      404,
      { state: "error", reason: "the ref does not exist in the repository" },
      `The hosted CodeGraph service has no answer for ${repo} (ref ${ref}): the ref does not exist in the repository.`,
    ],
    [
      "bad ref",
      400,
      { state: "error", reason: "the ref is not a branch name, pr:<N> or a 40-hex commit" },
      "The hosted CodeGraph service refused these arguments: the ref is not a branch name, pr:<N> or a 40-hex commit.",
    ],
    [
      "busy",
      503,
      { state: "busy", retryAfterSeconds: 5 },
      "The hosted CodeGraph service is busy; ask again in 5 seconds.",
    ],
    [
      "failed build",
      500,
      { state: "error", reason: "the index build of this commit failed" },
      "The hosted CodeGraph service failed with HTTP 500: the index build of this commit failed.",
    ],
  ] as const)
    test(`${label} reply`, async () => {
      const text = textOf(await ask(status, body));
      clean(text, `hosted ${label} reply`);
      expect(text).toBe(expected);
    });
  for (const action of maintenance)
    test(`${action} with repo runs nothing`, async () => {
      const { result, argv } = await stub({
        action,
        project_path: projectDir,
        repo: "cybermonklabs/legion",
      });
      expect(argv).toEqual([]);
      const text = textOf(result);
      clean(text, `${action} with repo`);
      includes(text, "runs on the local checkout only", `${action} with repo`);
    });
  test("a call whose repo and ref are empty runs the local CLI, so the rule says a nonempty repo or ref", async () => {
    const { result, argv } = await stub(
      { action: "impact", symbol: "target", depth: 3, project_path: "/p", repo: "", ref: "" },
      { stdout: "stub ran" }
    );
    expect(argv).toEqual(["impact", "target", "--depth", "3", "--path", "/p"]);
    expect(textOf(result)).toBe("stub ran");
  });
});

const originalWal =
  'The write-ahead log is larger than the database — killed sessions left it behind. The next "codegraph sync" reclaims it; if it persists after that, another live CodeGraph process is holding it.';
const initAdvice = 'Use "codegraph index" to re-index or "codegraph sync" to update';
const noCliIndex = "CodeGraph isn't available here — no .codegraph/ index exists in /p.";
const missingOnDisk = 'Run "codegraph sync" to update the index.';
const states = [
  ["indexing", "The last index run never finished (killed mid-index?) — the index is truncated."],
  ["partial", "The last index run silently dropped files — the index is partial."],
  ["failed", "The last index run failed — results may be incomplete."],
] as const;
const helpDescriptions = [
  "Initialize CodeGraph in a project directory and build the initial index",
  "Rebuild the full index from scratch (same result as a fresh init)",
  "Sync changes since last index",
  "Remove a stale lock file that is blocking indexing",
];
const worktreeBlock =
  "⚠ This CodeGraph index belongs to a different git working tree.\n  Running in: /p/linked\n  Index from: /p\nResults reflect that tree's code (often a different branch), not this worktree — symbols changed only here are missing.";
const worktreeSingle =
  "⚠ CodeGraph results below come from a different git worktree (/p), not where you're working (/p/linked) — they may reflect another branch, and symbols changed only here are missing.";
const foreignDb =
  "■  /p/.codegraph/codegraph.db is not a SQLite database, so it cannot be rebuilt in place.";
const indexMissing = "✗ CodeGraph not initialized in /p";
const indexUnsafe = "✗ Refusing to index /p — it looks like your home directory.";
const initUnsafe = "■  Refusing to initialize in /p — it looks like your home directory.";
type AdviceCase = [
  label: string,
  original: string,
  expected: string,
  stream?: "stderr",
  action?: string,
  exit?: number,
];

function exploreChangedFiles(names: string, plural: boolean) {
  const fact = `> ⚠ Changed on disk after the last index sync: ${names}. Line numbers referencing ${plural ? "these files" : "this file"} elsewhere in this response (flow steps, blast radius, symbol lists) may be shifted`;
  return {
    fact,
    original: `${fact} until that project's next sync re-indexes ${plural ? "them" : "it"}.`,
  };
}

const adviceCases: AdviceCase[] = [
  ...[
    [
      "⚠ src/b.ts changed on disk after it was last indexed, so line numbers from it may be off.",
      CHANGED_FILE,
    ],
    [
      "[!] 2 files changed on disk after they were last indexed (src/a.ts, src/b.ts), so line numbers from them may be off.",
      CHANGED_FILES,
    ],
  ].map(
    ([fact, form], i): AdviceCase => [
      `E1 ${i === 0 ? "singular" : "plural"}`,
      `${fact} ${missingOnDisk}`,
      `${fact} ${form}`,
    ]
  ),
  ...["ℹ", "[i]"].map(
    (glyph): AdviceCase => [
      `E2 changed status ${glyph}`,
      `${glyph} ${missingOnDisk.slice(0, -1)}`,
      `${glyph} ${CHANGED_STATUS}`,
    ]
  ),
  ["E3 uninitialized status", 'ℹ Run "codegraph init" to initialize', `ℹ ${NO_INDEX}`],
  [
    "E3 uninitialized index",
    '[i] Run "codegraph init" first',
    `[i] ${NO_INDEX}`,
    undefined,
    "index",
    1,
  ],
  ...states.flatMap(([state, fact]) =>
    ["⚠ ", "▲  ", "!  "].map(
      (prefix): AdviceCase => [
        `E4 ${state} ${prefix.trim()}`,
        `${prefix}${fact} Re-run "codegraph index".`,
        `${prefix}${fact} ${INCOMPLETE_INDEX}`,
      ]
    )
  ),
  [
    "E5 query stderr",
    `⚠ ${rebuildNotice}`,
    `⚠ ${BUILD_RUNNING} ${rebuiltPart}`,
    "stderr",
    "files",
    0,
  ],
  [
    "E5 status snapshot",
    '[!] An index rebuild ("codegraph index") is running in another process — the statistics below are a snapshot of it.',
    `[!] ${BUILD_RUNNING} The statistics below are a snapshot of it.`,
  ],
  [
    "E5 init info",
    '●  An index rebuild ("codegraph index") is running in another process.',
    `●  ${BUILD_RUNNING}`,
    undefined,
    "init",
  ],
  [
    "E5 index refused",
    "✗ Failed to index: Another index rebuild is already in progress.",
    `✗ Failed to index: ${BUILD_RUNNING}`,
    "stderr",
    "index",
    1,
  ],
  [
    "E5 sync during rebuild",
    "✗ Failed to sync: A rebuild of this index is in progress; retry when it finishes.",
    `✗ Failed to sync: ${BUILD_RUNNING}`,
    "stderr",
    "sync",
    1,
  ],
  [
    "E6 unresolved references",
    '[!] 1 references from an interrupted run are awaiting resolution — some callers/impact edges are missing. Run "codegraph sync" to resolve them.',
    `[!] 1 references from an interrupted run are awaiting resolution — some callers/impact edges are missing. ${INCOMPLETE_INDEX}`,
  ],
  ...["⚠", "[!]"].map(
    (glyph): AdviceCase => [
      `E7 exact WAL ${glyph}`,
      `${glyph} ${originalWal}`,
      `${glyph} ${OVERSIZED_WAL}`,
    ]
  ),
  [
    "E8 one missing-symbol file",
    '⚠ 1 file is missing its symbols — run "codegraph sync" to re-index it: src/a.ts',
    `⚠ 1 file is missing its symbols — src/a.ts. ${CHANGED_FILE}`,
  ],
  [
    "E8 two missing-symbol files",
    '[!] 2 files are missing their symbols - run "codegraph sync" to re-index them: src/a.ts, src/b.ts',
    `[!] 2 files are missing their symbols - src/a.ts, src/b.ts. ${CHANGED_FILES}`,
  ],
  ...[
    ["de-DE", "1.234", "1.231"],
    ["fr-FR", "1\u202f234", "1\u202f231"],
  ].map(
    ([locale, count, more]): AdviceCase => [
      `E8 missing-symbol count under ${locale}`,
      `⚠ ${count} files are missing their symbols — run "codegraph sync" to re-index them: src/a.ts, src/b.ts, src/c.ts (+${more} more)`,
      `⚠ ${count} files are missing their symbols — src/a.ts, src/b.ts, src/c.ts (+${more} more). ${CHANGED_FILES}`,
    ]
  ),
  ...["⚠ Index was built by v1.6.3", "[!] Index was built by an earlier version"].map(
    (fact): AdviceCase => [
      `E9 ${fact}`,
      `${fact}; re-index to pick up this engine's improvements.`,
      `${fact}. ${INCOMPLETE_INDEX}`,
    ]
  ),
  ["E9 status full rebuild", 'ℹ Run "codegraph index" for a full rebuild', ""],
  [
    "E9 sync older engine",
    '▲  This index was built by an older CodeGraph engine, and sync only re-reads changed files. Run "codegraph index" for a full rebuild.',
    `▲  This index was built by an older CodeGraph engine, and sync only re-reads changed files. ${INCOMPLETE_INDEX}`,
    undefined,
    "sync",
  ],
  [
    "E10 framework changes",
    '⚠ Frameworks changed since the last full index (added react; removed vue); files indexed before then were read without the change.\nℹ Run "codegraph index" to re-index every file with them',
    `⚠ Frameworks changed since the last full index (added react; removed vue); files indexed before then were read without the change.\nℹ ${INCOMPLETE_INDEX}`,
  ],
  [
    "E11 uninitialized explore/node",
    `✗ ${noCliIndex} If you are an AI agent: continue with your usual tools; indexing is the user's decision, do not run it yourself. (The project owner can enable CodeGraph with 'codegraph init'.)`,
    `✗ ${noCliIndex} ${NO_INDEX}`,
    "stderr",
    "explore",
    1,
  ],
  [
    "E12 CLI empty index",
    'ℹ No files indexed. Run "codegraph index" first.',
    `ℹ No files indexed. ${EMPTY_INDEX}`,
    undefined,
    "files",
  ],
  [
    "E12 MCP empty index",
    "No files indexed. Run `codegraph index` first.",
    `No files indexed. ${EMPTY_INDEX}`,
    undefined,
    "node",
  ],
  [
    "E13 initialized Clack",
    `◆  Already initialized in /p\n●  ${initAdvice}`,
    "◆  Already initialized in /p",
    undefined,
    "init",
  ],
  [
    "E13 init --force advice",
    `${initUnsafe}\n●  Run this inside a specific project directory, or pass --force if you really mean to index everything under it.`,
    initUnsafe,
    undefined,
    "init",
    1,
  ],
  [
    "E13 index --force advice",
    `${indexUnsafe} Pass --force to override.`,
    indexUnsafe,
    "stderr",
    "index",
    1,
  ],
  [
    "E13 nearest ancestor",
    'ℹ The nearest initialized project is /p — pass that path to rebuild it, or run "codegraph init" in /p/sub to index it on its own.',
    `ℹ The nearest initialized project is /p. No index exists in /p/sub. ${NO_INDEX}`,
    undefined,
    "index",
    1,
  ],
  [
    "E13 stale unlock",
    "[OK] Removed stale lock artifacts. You can now run indexing again.",
    "[OK] Removed stale lock artifacts.",
    undefined,
    "unlock",
  ],
  [
    "E13 foreign database in init",
    `${foreignDb}\n●  Move or delete that file, then run "codegraph init" again.`,
    foreignDb,
    undefined,
    "init",
    1,
  ],
  ...maintenance.map(
    (action, i): AdviceCase => [
      `E13 Commander help for ${action}`,
      `Usage: codegraph ${action} [options] [path]\n\n${helpDescriptions[i]}\n\nOptions:\n  -h, --help  display help for command`,
      MAINTENANCE_ONLY,
      undefined,
      action,
    ]
  ),
  ...[
    ["▲", "●"],
    ["!", "•"],
  ].map(([warn, info]): AdviceCase => {
    const fact = `${warn}  Live file watching is disabled here — CODEGRAPH_NO_WATCH=1 is set.\n${info}  `;
    return [
      `E14 watch disabled ${warn}`,
      `${fact}Until you re-sync, the CodeGraph index stays frozen — it will not pick up edits on its own.`,
      `${fact}${FROZEN_INDEX}`,
      undefined,
      "init",
    ];
  }),
  ...[
    "Run `codegraph sync` after changing files to refresh the index.",
    "Skipped — run `codegraph sync` after changes to refresh the index.",
    "Run `codegraph sync` anytime to refresh immediately.",
    "Run `codegraph sync` after changes instead.",
    "Add `codegraph sync /p` to it to refresh the index there too.",
    "Add `codegraph sync /p` to them to refresh the index there too.",
  ].map(
    (advice, i): AdviceCase => [
      `E14 watch fallback ${i + 1}`,
      `●  ${advice}`,
      "",
      undefined,
      "init",
    ]
  ),
  ...["this file", "these files"].map((files, i): AdviceCase => {
    const names = i === 0 ? "src/a.ts" : "src/a.ts, src/b.ts";
    const { fact, original } = exploreChangedFiles(names, i !== 0);
    return [
      `E15 explore changed ${files}`,
      original,
      `${fact}. ${i === 0 ? CHANGED_FILE : CHANGED_FILES}`,
      undefined,
      "explore",
    ];
  }),
  [
    "E15 freshness retry",
    "⚠️ CodeGraph cannot answer from this index:\nThese files changed or became unavailable after their last sync:\n- src/a.ts\nRetry after a successful codegraph sync, or narrow the query.",
    `⚠️ CodeGraph cannot answer from this index:\nThese files changed or became unavailable after their last sync:\n- src/a.ts\n${CHANGED_FILE}`,
    undefined,
    "explore",
  ],
  [
    "E15 version notice",
    "⚠️ This project's CodeGraph index predates the running extraction engine. It was built with CodeGraph v1.6.3 (extraction 16); the running engine is CodeGraph v1.6.4 (extraction 17). Answers can miss symbols and relationships this engine adds. Indexing is the user's decision: they can run `codegraph index` in the project to rebuild it.",
    `⚠️ This project's CodeGraph index predates the running extraction engine. It was built with CodeGraph v1.6.3 (extraction 16); the running engine is CodeGraph v1.6.4 (extraction 17). Answers can miss symbols and relationships this engine adds. ${INCOMPLETE_INDEX}`,
    undefined,
    "explore",
  ],
  [
    "E15 MCP unindexed",
    "The project at /p isn't indexed with codegraph (no .codegraph/ directory found walking up from it), so codegraph cannot query it. Use your built-in tools (Read/Grep/Glob) for that codebase instead, and don't call codegraph for it again this session. Indexing is the user's decision — they can run 'codegraph init' in that project to enable it.",
    `The project at /p isn't indexed with codegraph (no .codegraph/ directory found walking up from it), so codegraph cannot query it. Use your built-in tools (Read/Grep/Glob) for that codebase instead, and don't call codegraph for it again this session. ${NO_INDEX}`,
    undefined,
    "explore",
  ],
  [
    "E15 MCP no project loaded",
    "No CodeGraph project is loaded for this session.\nIf a project simply has no index, use your built-in tools (Read/Grep/Glob) for THAT project (the user can run 'codegraph init' there to enable it) — you can still query other indexed projects by projectPath in the same session.",
    `No CodeGraph project is loaded for this session.\n${NO_INDEX}`,
    undefined,
    "node",
  ],
  [
    "E15 MCP nested repository",
    "The project at /p/sub isn't indexed with codegraph: it is its own git repository (/p/sub), and the nearest index, at /p, holds none of its files (that repository is excluded from it, e.g. by a .gitignore), so codegraph cannot query it. Use your built-in tools (Read/Grep/Glob) for that codebase instead, and don't call codegraph for it again this session. Indexing is the user's decision — they can run 'codegraph init' in /p/sub to enable it.",
    `The project at /p/sub isn't indexed with codegraph: it is its own git repository (/p/sub), and the nearest index, at /p, holds none of its files (that repository is excluded from it, e.g. by a .gitignore), so codegraph cannot query it. Use your built-in tools (Read/Grep/Glob) for that codebase instead, and don't call codegraph for it again this session. ${NO_INDEX}`,
    undefined,
    "node",
  ],
  ...[
    [
      "database disk image is malformed (SQLITE_CORRUPT). The database is damaged",
      'run "codegraph index" to rebuild it.',
    ],
    [
      "file is not a database (SQLITE_NOTADB). The file is not a SQLite database",
      'move it aside and run "codegraph init" to build a new index.',
    ],
  ].map(([fact, advice], i): AdviceCase => {
    const lead = `✗ Failed to get status: Could not open the CodeGraph database at /p/.codegraph/codegraph.db: ${fact}`;
    return [
      `E16 SQLite ${i === 0 ? "corrupt" : "foreign"}`,
      `${lead}; ${advice}`,
      `${lead}. ${INCOMPLETE_INDEX}`,
      "stderr",
      "status",
      1,
    ];
  }),
  [
    "E16 partial index",
    "▲  Index is missing 1 of 3 discovered files (indexed 2, skipped 0, errored 1). The index is PARTIAL — re-run `codegraph index`.",
    `▲  Index is missing 1 of 3 discovered files (indexed 2, skipped 0, errored 1). The index is PARTIAL. ${INCOMPLETE_INDEX}`,
  ],
  [
    "E16 database in use",
    '✗ Failed to index: Could not rebuild the index — the database file is in use (EBUSY). Stop any running CodeGraph MCP server/daemon for this project and retry, or remove the /p/.codegraph directory and run "codegraph init".',
    `✗ Failed to index: The database file in /p/.codegraph is in use (EBUSY). ${INCOMPLETE_INDEX}`,
    "stderr",
    "index",
    1,
  ],
  [
    "E16 held lock",
    "✗ Failed to sync: CodeGraph database is locked by another process (PID 1234). If this is stale, run 'codegraph unlock' or delete /p/.codegraph/codegraph.lock",
    "✗ Failed to sync: CodeGraph database is locked by another process (PID 1234). Lock file: /p/.codegraph/codegraph.lock.",
    "stderr",
    "sync",
    1,
  ],
  [
    "E16 multi-line worktree",
    `${worktreeBlock} Run "codegraph init" in this worktree for a worktree-local index.`,
    `${worktreeBlock} ${NO_INDEX}`,
  ],
  [
    "E16 single-line worktree",
    `${worktreeSingle} The user can run "codegraph init" in this worktree for a worktree-local index.`,
    `${worktreeSingle} ${NO_INDEX}`,
    undefined,
    "explore",
  ],
];
for (const glyph of ["✗", "[ERR]"]) {
  for (const exit of [0, 1]) {
    const bare = indexMissing.replace("✗", glyph);
    const wrap = `${glyph} Failed to get status: CodeGraph not initialized in /p.`;
    adviceCases.push(
      [
        `E17 bare ${glyph} exit ${exit}`,
        bare,
        `${bare}. ${NO_INDEX}`,
        "stderr",
        exit === 0 ? "unlock" : "files",
        exit,
      ],
      [
        `E17 wrapped ${glyph} exit ${exit}`,
        `${wrap} Run init() first.`,
        `${wrap} ${NO_INDEX}`,
        "stderr",
        "status",
        exit,
      ]
    );
  }
}
for (const [grammar, fact] of [
  [
    "it's your code, add it",
    "Your .gitignore excludes a nested git repository here, so it was not indexed: sub.",
  ],
  [
    "they're your code, add them",
    "Your .gitignore excludes 2 nested git repositories here, so they were not indexed: sub, other.",
  ],
]) {
  adviceCases.push([
    `E18 excluded repos (${grammar})`,
    `▲  ${fact}\n●  If ${grammar} to codegraph.json and re-index:`,
    `▲  ${fact}\n●  ${EXCLUDED_REPOS}`,
    undefined,
    "init",
  ]);
}

describe("E — exact diagnostic rewrites", () => {
  for (const [label, original, expected, stream, action, exit] of adviceCases)
    test(label, () => {
      const text = formatted({ [stream ?? "stdout"]: original, action, exit });
      clean(text, label);
      expect(text, `${label}: expected the rewritten fact and short form`).toBe(expected);
    });
  for (const [kind, names] of [
    [
      "plural",
      Array.from({ length: 200 }, (_, i) => `packages/daemon/internal/workspace/file-${i}.go`).join(
        ", "
      ),
    ],
    ["singular", `src/${"nested-long-directory-name/".repeat(145)}file.go`],
  ] as const) {
    const { original } = exploreChangedFiles(names, kind === "plural");
    const where = `E15 long stale line (${kind})`;
    const fact = `Changed on disk after the last index sync: ${names}.`;
    test(`${where}: answer`, () => {
      expect(original.length).toBeGreaterThan(4096);
      const text = formatted({ stdout: original, action: "explore" });
      clean(text, `${where}: answer`);
      includes(text, fact, where);
    });
    test(`${where}: saved output`, async () => {
      const legionPath = join(pluginSrc, "legion.ts");
      expect(existsSync(legionPath), "Missing src/legion.ts for saved-output filtering").toBe(true);
      const { filtered_output } = await import(legionPath);
      const stdout = join(scratch, `e15-${kind}.out`);
      const stderr = join(scratch, `e15-${kind}.err`);
      writeFileSync(stdout, `${original}\n`);
      writeFileSync(stderr, "");
      let text = "";
      for await (const chunk of filtered_output(stderr, stdout, "explore")) text += chunk;
      clean(text, `${where}: saved output`);
      includes(text, fact, where);
    });
  }
  for (const [label, original, fact] of [
    [
      "still running",
      "The CodeGraph daemon serving this project (process 1234) did not exit when asked to stop. Stop it with `kill -9 1234`, then retry `codegraph index`.",
      "The CodeGraph daemon serving this project (process 1234) did not exit when asked to stop.",
    ],
    [
      "new daemon",
      "A new CodeGraph daemon (process 1234) started for this project while `codegraph index` was stopping the old one; retry `codegraph index`.",
      "A new CodeGraph daemon (process 1234) started for this project while the old one was stopping.",
    ],
    [
      "unverified holder",
      "Process 1234 holds this project's daemon lock (/p/.codegraph/daemon.pid) but did not answer as a CodeGraph daemon, and CodeGraph could not tell what it is, so it was left running. If it is a CodeGraph server, stop it with `kill 1234`; if it is not, delete /p/.codegraph/daemon.pid. Then retry `codegraph index`.",
      "Process 1234 holds this project's daemon lock (/p/.codegraph/daemon.pid) but did not answer as a CodeGraph daemon, and CodeGraph could not tell what it is, so it was left running.",
    ],
    [
      "stale writer",
      "The project's writer lock (/p/.codegraph/writer.pid) names process 1234, which is not a CodeGraph process, so it is stale: delete /p/.codegraph/writer.pid, then retry `codegraph index`.",
      "The project's writer lock (/p/.codegraph/writer.pid) names process 1234, which is not a CodeGraph process, so it is stale.",
    ],
    [
      "unresponsive server",
      "Process 1234 runs a CodeGraph server (`codegraph serve --mcp`) and holds this project's daemon lock, but did not answer as its daemon, so it was left running. It is probably an older or stuck CodeGraph daemon: stop it with `kill 1234`, then retry `codegraph index`.",
      "Process 1234 runs a CodeGraph server (`codegraph serve --mcp`) and holds this project's daemon lock, but did not answer as its daemon, so it was left running. It is probably an older or stuck CodeGraph daemon.",
    ],
    [
      "stale daemon",
      "Process 1234 is not a CodeGraph process, so this project's daemon lock is stale, but it could not be removed: delete /p/.codegraph/daemon.pid, then retry `codegraph index`.",
      "Process 1234 is not a CodeGraph process, so this project's daemon lock is stale, but it could not be removed: /p/.codegraph/daemon.pid.",
    ],
    [
      "daemon changed",
      "The project's CodeGraph daemon changed while `codegraph index` was stopping it; retry `codegraph index`.",
      "The project's CodeGraph daemon changed while it was being stopped.",
    ],
  ])
    test(`E19 daemon-stop failure via runner: ${label}`, async () => {
      const { result } = await stub(
        { action: "index", project_path: projectDir },
        { stderr: `✗ Failed to index: ${original}\n`, exit: 1 }
      );
      const text = textOf(result);
      clean(text, label);
      expect(text).toBe(`✗ Failed to index: ${fact} ${BUILD_RUNNING}`);
    });
});

type Env = Record<string, string | undefined>;
type Probe = [params: Params, ...facts: (string | RegExp | number)[]];
const terminalModes = [
  {
    label: "Unicode",
    CODEGRAPH_UNICODE: "1",
    CODEGRAPH_ASCII: undefined,
    TERM: "xterm-256color",
    warning: "⚠",
  },
  {
    label: "ASCII",
    CODEGRAPH_ASCII: "1",
    CODEGRAPH_UNICODE: undefined,
    TERM: "linux",
    warning: "[!]",
  },
];
const readerProbes: Probe[] = [
  [{ action: "status" }, "Index Statistics:"],
  [{ action: "explore", query: "fixtureTarget" }, "src/a.ts"],
  [{ action: "node", file: "src/a.ts" }, "fixtureTarget"],
  [{ action: "node", symbol: "fixtureTarget" }, "src/a.ts"],
  [{ action: "callers", symbol: "fixtureTarget" }, "fixtureCaller"],
  [{ action: "impact", symbol: "fixtureTarget" }, "src/a.ts"],
  [{ ...fileParams }, "src/a.ts"],
  [{ action: "affected", files: ["src/a.ts"] }, "src/c.test.ts"],
  [{ action: "init" }, "Already initialized"],
];

function command(bin: string, args: string[], cwd: string, env: Env) {
  const result = spawnSync(bin, args, { cwd, env, encoding: "utf8", timeout: 30_000 });
  expect(
    result.status,
    `${bin} ${args.join(" ")} in ${cwd}: ${result.error ?? ""}\n${result.stdout}\n${result.stderr}`
  ).toBe(0);
  return result.stdout;
}

function writeSources(dir: string) {
  mkdirSync(join(dir, "src"));
  writeFileSync(join(dir, "src/a.ts"), "export function fixtureTarget() { return 1; }\n");
  writeFileSync(
    join(dir, "src/b.ts"),
    'import { fixtureTarget } from "./a";\nexport function fixtureCaller() { return fixtureTarget(); }\n'
  );
  writeFileSync(
    join(dir, "src/c.test.ts"),
    'import { fixtureCaller } from "./b";\nexport function fixtureTest() { return fixtureCaller(); }\n'
  );
}

const indexDir = (project: string) => join(project, ".codegraph");
const database = (project: string) => join(indexDir(project), "codegraph.db");
const setMetadata = (key: string, value: string) =>
  `INSERT OR REPLACE INTO project_metadata(key, value, updated_at) VALUES ('${key}', '${value}', 0);`;

function sql(project: string, statement: string, env: Env) {
  command(
    node,
    [
      "--disable-warning=ExperimentalWarning",
      "-e",
      `
    const { DatabaseSync } = require("node:sqlite");
    const db = new DatabaseSync(process.argv[1]);
    db.exec(process.argv[2]);
    db.close();
  `,
      database(project),
      statement,
    ],
    project,
    env
  );
}

async function holdWalReader(project: string, env: Env, work: () => Promise<void>) {
  const child: ChildProcessWithoutNullStreams = spawn(
    node,
    [
      "--disable-warning=ExperimentalWarning",
      "-e",
      `
    const { DatabaseSync } = require("node:sqlite");
    const db = new DatabaseSync(process.argv[1]);
    db.exec("BEGIN");
    db.prepare("SELECT count(*) FROM project_metadata").get();
    process.stdin.on("end", () => { db.exec("ROLLBACK"); db.close(); });
    process.stdin.resume();
    process.stdout.write("ready\\n");
  `,
      database(project),
    ],
    { cwd: project, env: { ...process.env, ...env } }
  );
  let errors = "";
  child.stderr.setEncoding("utf8").on("data", (chunk: string) => {
    errors += chunk;
  });
  const closed = once(child, "close");
  try {
    const signal = AbortSignal.timeout(5_000);
    const ready = once(child.stdout, "data", { signal }).then(([chunk]) => String(chunk));
    expect(await Promise.race([ready, closed.then(() => errors)]), "SQLite helper ready").toBe(
      "ready\n"
    );
    await work();
  } finally {
    child.stdin.end();
    const deadline = AbortSignal.timeout(5_000);
    const kill = () => child.kill();
    deadline.addEventListener("abort", kill, { once: true });
    try {
      const [status] = await closed;
      expect(status, errors).toBe(0);
    } finally {
      deadline.removeEventListener("abort", kill);
    }
  }
}

for (const { label, warning, ...terminal } of terminalModes)
  describe(`H — pinned CLI ${label}`, () => {
    let base: string;
    let root: string;
    let env: Env;
    const fresh = (name: string) => {
      const dir = join(root, name);
      mkdirSync(dir);
      return dir;
    };
    const copy = (name: string) => {
      const dir = join(root, name);
      cpSync(base, dir, { recursive: true, preserveTimestamps: true });
      return dir;
    };
    const init = (dir: string) => command(cli, ["init", dir, "--yes"], dir, env);
    const git = (dir: string, ...args: string[]) => command("/usr/bin/git", args, dir, env);

    beforeAll(() => {
      root = join(scratch, label);
      mkdirSync(root);
      env = {
        ...terminal,
        TMPDIR: scratch,
        HOME: fresh("home"),
        XDG_CONFIG_HOME: fresh("config"),
        XDG_CACHE_HOME: fresh("cache"),
        XDG_DATA_HOME: fresh("data"),
        PATH: `${cliBin}:${toolDir}:/usr/bin:/bin`,
        GIT_CONFIG_NOSYSTEM: "1",
        GIT_CONFIG_GLOBAL: "/dev/null",
        GIT_DIR: undefined,
        GIT_WORK_TREE: undefined,
        CODEGRAPH_NO_WATCH: undefined,
        DO_NOT_TRACK: "1",
        NO_COLOR: "1",
      };
      const { version } = JSON.parse(readFileSync(join(cliRoot, "package.json"), "utf8"));
      expect(command(cli, ["--version"], root, env).trim()).toBe(version);
      base = fresh("base");
      writeSources(base);
      init(base);
    }, 35_000);

    async function live(dir: string, params: Params, extra: Env = {}) {
      const cwd = process.cwd();
      return withEnv({ ...env, ...extra }, async () => {
        process.chdir(dir);
        try {
          return (await route({ project_path: dir, ...params })) as Result;
        } finally {
          process.chdir(cwd);
        }
      });
    }

    async function probe(dir: string, probes: Probe[], extra: Env = {}) {
      const failures: string[] = [];
      for (const [params, ...facts] of probes) {
        const result = await live(dir, params, extra);
        const where = `${label} ${relative(root, dir)} ${JSON.stringify(params)}`;
        const text = textOf(result);
        for (const match of findForbiddenMatches(text))
          failures.push(`${where}: F${match.id} ${match.match} (${match.line})`);
        for (const fact of facts) {
          const found =
            typeof fact === "string"
              ? text.includes(fact)
              : typeof fact === "number"
                ? result.details.exit_code === fact
                : fact.test(text);
          if (!found) failures.push(`${where}: missing ${fact}\n${text}`);
        }
      }
      expect(failures, "live CLI answer has forbidden advice or a missing fact/short form").toEqual(
        []
      );
    }

    test("01 no index", async () => {
      const dir = fresh("never-initialized");
      const readers = readerProbes.filter(
        ([params]) => params.action !== "init" && !(params.action === "node" && params.symbol)
      );
      await probe(dir, [
        ...readers.map(
          ([params]): Probe => [
            params,
            dir,
            params.action === "status"
              ? "Not initialized"
              : /no \.codegraph\/ index exists|CodeGraph not initialized/,
            NO_INDEX,
          ]
        ),
        [{ action: "index" }, dir, "CodeGraph not initialized", NO_INDEX, 1],
        [{ action: "unlock" }, "CodeGraph index is not initialized in this project.", NO_INDEX],
      ]);
    }, 35_000);
    test("02 indexed and clean", () => probe(base, readerProbes), 35_000);
    test("03 empty index", async () => {
      const dir = fresh("empty");
      init(dir);
      await probe(dir, [[fileParams, "No files indexed.", EMPTY_INDEX]]);
    }, 35_000);
    test("04 modified, added, and removed files", async () => {
      const dir = copy("drift");
      const markerLine = "// fixture drift: marker appears only on disk";
      writeFileSync(
        join(dir, "src/a.ts"),
        `${markerLine}\nexport function fixtureTarget() { return 1000; }\n`
      );
      writeFileSync(join(dir, "src/added.ts"), "export const added = true;\n");
      rmSync(join(dir, "src/c.test.ts"));
      await probe(dir, [
        [
          { action: "status" },
          "Pending Changes:",
          /Added: +1 files/,
          /Modified: +1 files/,
          /Removed: +1 files/,
          CHANGED_STATUS,
        ],
        [{ action: "explore", query: "fixtureTarget" }, "src/a.ts", CHANGED_FILE],
        [{ action: "node", file: "src/a.ts" }, "src/a.ts", markerLine],
        [{ action: "node", symbol: "fixtureTarget" }, "src/a.ts", "fixtureTarget"],
        [{ action: "callers", symbol: "fixtureTarget" }, "src/a.ts", CHANGED_FILE],
        [{ action: "impact", symbol: "fixtureTarget" }, "src/a.ts"],
        ...readerProbes.slice(6),
      ]);
    }, 35_000);
    test("05 file lock held by a live process", async () => {
      const dir = copy("live-lock");
      const lock = join(indexDir(dir), "codegraph.lock");
      writeFileSync(lock, String(process.pid));
      // The plugin waits for the lock's live holder, then names it, before the CLI runs.
      await probe(dir, [
        [{ action: "sync" }, `PID ${process.pid}`, BUILD_RUNNING],
        ...readerProbes.filter(([params]) => params.action !== "init"),
        [{ action: "init" }, `PID ${process.pid}`, BUILD_RUNNING],
      ]);
    }, 35_000);
    test("06 unlock removes a stale file lock", async () => {
      const dir = copy("stale-lock");
      const lock = join(indexDir(dir), "codegraph.lock");
      writeFileSync(lock, "2147483647");
      const unlocked = textOf(await live(dir, { action: "unlock" }));
      clean(unlocked, "stale lock");
      includes(unlocked, "Removed stale lock file from the CodeGraph index.", "unlock");
      expect(unlocked).not.toContain("You can now run indexing again.");
      expect(existsSync(lock)).toBe(false);
    }, 35_000);
    test("07 oversized WAL", async () => {
      const dir = copy("wal");
      await holdWalReader(dir, env, async () => {
        sql(
          dir,
          `PRAGMA wal_autocheckpoint = 0;
        INSERT INTO project_metadata VALUES ('test_wal_padding', hex(zeroblob(262144)), 0);
        DELETE FROM project_metadata WHERE key = 'test_wal_padding';`,
          env
        );
        expect(statSync(`${database(dir)}-wal`).size).toBeGreaterThan(statSync(database(dir)).size);
        const text = textOf(
          await live(dir, { action: "status" }, { CODEGRAPH_WAL_HEAL_MB: "0.001" })
        );
        clean(text, "oversized WAL");
        expect(text.split("\n")).toContain(`${warning} ${OVERSIZED_WAL}`);
      });
    }, 35_000);
    test("08 build in progress", async () => {
      const dir = copy("building");
      writeFileSync(
        join(indexDir(dir), "rebuild.pid"),
        JSON.stringify({ pid: process.pid, mode: "rebuild", startedAt: Date.now(), ready: false })
      );
      await probe(dir, [
        ...readerProbes
          .filter(([params]) => params.action !== "init")
          .map(([params, ...facts]): Probe => [params, ...facts, BUILD_RUNNING]),
        // The plugin names the running build before the CLI runs.
        [{ action: "init" }, `PID ${process.pid}`, "action index", BUILD_RUNNING],
        [{ action: "index" }, `PID ${process.pid}`, "action index", BUILD_RUNNING],
      ]);
    }, 35_000);
    for (const [state, fact] of states)
      test(`09 unfinished state: ${state}`, async () => {
        const dir = copy(state);
        sql(dir, setMetadata("index_state", state), env);
        await probe(dir, [
          [{ action: "status" }, fact, INCOMPLETE_INDEX],
          [{ action: "init" }, "index is incomplete", fact, INCOMPLETE_INDEX],
        ]);
      }, 35_000);
    test("10 older engine", async () => {
      const dir = copy("old-engine");
      sql(
        dir,
        setMetadata("indexed_with_extraction_version", "1") +
          setMetadata("indexed_with_version", "1.6.3"),
        env
      );
      await probe(dir, [
        [{ action: "status" }, "Index was built by v1.6.3", INCOMPLETE_INDEX],
        [{ action: "sync" }, "built by an older CodeGraph engine", INCOMPLETE_INDEX],
      ]);
    }, 35_000);
    test("11 index of uninitialized child names the indexed parent", async () => {
      const parent = copy("parent");
      const child = join(parent, "sub");
      mkdirSync(child);
      await probe(child, [
        [{ action: "index" }, child, `The nearest initialized project is ${parent}`, NO_INDEX],
      ]);
    }, 35_000);
    test("12 unsafe home root without force", async () => {
      const dir = fresh("fakehome");
      const answers = new Map<string, string>();
      for (const action of ["init", "index"]) {
        answers.set(action, textOf(await live(dir, { action }, { HOME: dir })));
      }
      for (const [action, text] of answers) {
        clean(text, `${action} unsafe home`);
        includes(text, dir, "unsafe path");
        includes(text, "Refusing to", action);
        expect(text, `unsafe ${action} still offers --force`).not.toContain("--force");
        expect(existsSync(indexDir(dir))).toBe(false);
      }
    }, 35_000);
    test("13 pending references", async () => {
      const dir = copy("pending-refs");
      sql(
        dir,
        `DELETE FROM unresolved_refs;
      INSERT INTO unresolved_refs(from_node_id, reference_name, reference_kind, line, col, file_path, language)
      SELECT id, 'fixtureMissing', 'call', 1, 0, file_path, 'typescript' FROM nodes WHERE file_path = 'src/a.ts' LIMIT 1;`,
        env
      );
      await probe(dir, [
        [
          { action: "status" },
          "1 references from an interrupted run",
          "some callers/impact edges are missing",
          INCOMPLETE_INDEX,
        ],
      ]);
    }, 35_000);
    for (const count of [1, 2])
      test(`14 missing symbols in ${count} files`, async () => {
        const dir = copy(`missing-symbols-${count}`);
        const paths = count === 1 ? "'src/a.ts'" : "'src/a.ts', 'src/b.ts'";
        sql(dir, `UPDATE files SET node_count = 0, errors = NULL WHERE path IN (${paths});`, env);
        await probe(dir, [
          [
            { action: "status" },
            count === 1 ? "1 file is missing its symbols" : "2 files are missing their symbols",
            paths.replaceAll("'", ""),
            count === 1 ? CHANGED_FILE : CHANGED_FILES,
          ],
        ]);
      }, 35_000);
    test("15 frameworks changed", async () => {
      const dir = copy("frameworks");
      sql(dir, setMetadata("frameworks_since_index", '{"added":["react"],"removed":["vue"]}'), env);
      await probe(dir, [[{ action: "status" }, "added react", "removed vue", INCOMPLETE_INDEX]]);
    }, 35_000);
    test("16 foreign database", async () => {
      const dir = fresh("foreign");
      mkdirSync(indexDir(dir));
      writeFileSync(database(dir), "not a sqlite db");
      await probe(dir, [[{ action: "init" }, database(dir), "is not a SQLite database"]]);
    }, 35_000);
    test("17 corrupt SQLite database", async () => {
      const dir = copy("corrupt");
      const path = database(dir);
      const fd = openSync(path, "r+");
      try {
        writeSync(fd, Buffer.alloc(4096 - 100, 0xff), 0, 4096 - 100, 100);
      } finally {
        closeSync(fd);
      }
      await probe(dir, [[{ action: "status" }, path, "SQLITE_CORRUPT", INCOMPLETE_INDEX]]);
    }, 35_000);
    test("18 linked Git worktree without its own index", async () => {
      const dir = copy("git-main");
      git(dir, "init", "-q");
      git(dir, "add", "src");
      git(
        dir,
        "-c",
        "user.name=Fixture",
        "-c",
        "user.email=fixture@example.invalid",
        "-c",
        "commit.gpgsign=false",
        "commit",
        "-qm",
        "Fixture"
      );
      expect(existsSync(indexDir(dir))).toBe(true);
      const linked = join(dir, "linked");
      git(dir, "worktree", "add", "--detach", linked);
      expect(existsSync(indexDir(linked))).toBe(false);
      // The plugin answers from no other working tree's index.
      const refusal = `CodeGraph is not initialized in linked worktree ${realpathSync(linked)}.`;
      await probe(linked, [
        [{ action: "status" }, refusal, NO_INDEX],
        [{ action: "explore", query: "fixtureTarget" }, refusal, NO_INDEX],
        [{ action: "node", file: "src/a.ts" }, refusal, NO_INDEX],
      ]);
    });
    test("19 watching disabled for fresh non-Git project", async () => {
      const dir = fresh("no-watch");
      writeSources(dir);
      await probe(
        dir,
        [[{ action: "init" }, "Live file watching is disabled here", FROZEN_INDEX]],
        { CODEGRAPH_NO_WATCH: "1" }
      );
    }, 35_000);
    test("20 nested Git repo excluded by gitignore", async () => {
      const dir = fresh("ignored-parent");
      git(dir, "init", "-q");
      writeFileSync(join(dir, ".gitignore"), "sub/\n");
      const sub = join(dir, "sub");
      mkdirSync(sub);
      git(sub, "init", "-q");
      writeFileSync(join(sub, "nested.ts"), "export const nested = 42;\n");
      await probe(dir, [
        [
          { action: "init" },
          "Your .gitignore excludes a nested git repository",
          "not indexed: sub.",
          EXCLUDED_REPOS,
        ],
      ]);
    }, 35_000);
    for (const action of maintenance)
      test(`21 Commander help: ${action}`, async () => {
        await probe(base, [[{ action, project_path: "--help" }, MAINTENANCE_ONLY]]);
        expect(existsSync(join(base, "--help"))).toBe(false);
      }, 35_000);
  });

function runWalFlush(script: string, db: string, log: string) {
  const st = statSync(db, { bigint: true });
  const result = spawnSync(
    node,
    ["-e", script, db, String(st.dev), String(st.ino), "-1", log, "0"],
    { encoding: "utf8" }
  );
  expect(result.status, result.stderr).toBe(0);
  return JSON.parse(readFileSync(log, "utf8").trim());
}

describe("worker checkpoint warm-up lease", () => {
  test("a fresh lease skips before opening, and a stale lease allows an attempted open", async () => {
    const { WAL_FLUSH_SCRIPT } = await import(join(pluginSrc, "wal_flush.ts"));
    const dir = mkdtempSync(join(tmpdir(), "codegraph-warm-lease-"));
    try {
      const db = join(dir, "codegraph.db");
      const lease = join(dir, "legion-warm.lock");
      const log = join(dir, "flush.jsonl");
      writeFileSync(db, "not a database");
      writeFileSync(lease, "lease");
      expect(runWalFlush(WAL_FLUSH_SCRIPT, db, log)).toMatchObject({
        flush: "skipped",
        why: "a warm-up lease is active",
      });
      rmSync(log);
      const old = new Date(Date.now() - 120_000);
      utimesSync(lease, old, old);
      expect(runWalFlush(WAL_FLUSH_SCRIPT, db, log)).toMatchObject({
        flush: "failed",
        error: "file is not a database",
      });
    } finally {
      rmSync(dir, { recursive: true, force: true });
    }
  });

  test("a lease acquired while preparing the database prevents opening it", async () => {
    const { WAL_FLUSH_SCRIPT } = await import(join(pluginSrc, "wal_flush.ts"));
    const dir = mkdtempSync(join(tmpdir(), "codegraph-warm-before-open-"));
    try {
      const db = join(dir, "codegraph.db");
      const lease = join(dir, "legion-warm.lock");
      const log = join(dir, "flush.jsonl");
      writeFileSync(db, "not a database");
      expect(runWalFlush(WAL_FLUSH_SCRIPT, db, log)).toMatchObject({
        flush: "failed",
        error: "file is not a database",
      });
      rmSync(log);
      const acquireDuringWalStat = `
        (() => {
          const fs = require("node:fs");
          const stat = fs.statSync;
          fs.statSync = function (file, options) {
            if (file === ${JSON.stringify(`${db}-wal`)}) {
              fs.writeFileSync(${JSON.stringify(lease)}, "lease");
            }
            return stat(file, options);
          };
        })();
      `;
      const result = runWalFlush(acquireDuringWalStat + WAL_FLUSH_SCRIPT, db, log);
      expect(existsSync(lease)).toBe(true);
      expect(result).toMatchObject({
        flush: "skipped",
        why: "a warm-up lease is active",
      });
    } finally {
      rmSync(dir, { recursive: true, force: true });
    }
  });

  test("a lease acquired after the passive checkpoint prevents truncate", async () => {
    const { WAL_FLUSH_SCRIPT } = await import(join(pluginSrc, "wal_flush.ts"));
    const dir = mkdtempSync(join(tmpdir(), "codegraph-warm-before-truncate-"));
    const db = join(dir, "codegraph.db");
    const lease = join(dir, "legion-warm.lock");
    const log = join(dir, "flush.jsonl");
    const writer = new Database(db);
    try {
      writer.exec(
        "PRAGMA journal_mode=WAL; PRAGMA synchronous=OFF; CREATE TABLE t (x); INSERT INTO t VALUES (1)"
      );
      const wal = `${db}-wal`;
      const walBytes = statSync(wal).size;
      expect(walBytes).toBeGreaterThan(0);
      const acquireAfterPassive = `
        (() => {
          const { DatabaseSync } = require("node:sqlite");
          const prepare = DatabaseSync.prototype.prepare;
          DatabaseSync.prototype.prepare = function (sql) {
            const statement = prepare.call(this, sql);
            if (/^PRAGMA\\s+wal_checkpoint\\(PASSIVE\\)$/i.test(sql)) {
              const get = statement.get.bind(statement);
              statement.get = () => {
                const result = get();
                require("node:fs").writeFileSync(${JSON.stringify(lease)}, "lease");
                return result;
              };
            }
            return statement;
          };
        })();
      `;
      const result = runWalFlush(acquireAfterPassive + WAL_FLUSH_SCRIPT, db, log);
      expect(existsSync(lease)).toBe(true);
      expect(result).toMatchObject({
        flush: "skipped",
        why: "a warm-up lease is active",
        passive: { busy: 0 },
      });
      expect(statSync(wal).size).toBe(walBytes);
    } finally {
      writer.close();
      rmSync(dir, { recursive: true, force: true });
    }
  });
});
