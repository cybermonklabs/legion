import { mkdtempSync, readFileSync, rmSync, statSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join, resolve } from "node:path";
import { parseArgs } from "node:util";

type ToolInput = Record<string, unknown>;
type HookInput = {
  cwd: string;
  tool_name: string;
  tool_use_id: string;
  tool_input: ToolInput;
  legion_tools?: string[];
  legion_tool_env?: Record<string, string>;
  legion_tool_scripts?: HeldScript[];
};
type HeldScript = { pid: number; exe: string; cwd: string; path: string; dev: string; ino: string };
type Call = { toolName: string; input: ToolInput };
type GuardDecision = { block?: boolean; reason?: string } | undefined;
type GuardHandler = (
  event: Call & { type: "tool_call"; toolCallId: string },
  context: { cwd: string }
) => GuardDecision | Promise<GuardDecision>;
type Pi = {
  on(event: string, handler: GuardHandler): void;
  logger: { debug(): void; warn(): void };
};

function toolCall({ tool_name, tool_input: args }: HookInput): Call {
  switch (tool_name) {
    case "Bash":
      return { toolName: "bash", input: { command: args.command } };
    case "Write":
      return { toolName: "write", input: { path: args.file_path, content: args.content } };
    case "Edit":
      return {
        toolName: "edit",
        input: {
          path: args.file_path,
          old_string: args.old_string,
          new_string: args.new_string,
          replace_all: args.replace_all,
        },
      };
    case "apply_patch":
      return { toolName: "edit", input: { input: args.patch } };
    case "Read":
      return { toolName: "read", input: { path: args.file_path } };
    default:
      throw new Error(`Unexpected hook tool ${tool_name}`);
  }
}

const PATCH_HEADERS = ["*** Add File: ", "*** Update File: ", "*** Delete File: ", "*** Move to: "];

// In omp, native editInspect exposes the paths in patch headers to both guards.
function editTargets(_tool: string, input: ToolInput): string[] {
  if (typeof input.path === "string") return [input.path];
  if (typeof input.input !== "string") return [];
  return input.input.split("\n").flatMap((line) => {
    const header = PATCH_HEADERS.find((candidate) => line.startsWith(candidate));
    return header === undefined ? [] : [line.slice(header.length).trim()];
  });
}

function toolScriptRefusal(hook: HookInput, call: Call): string | undefined {
  const held = hook.legion_tool_scripts;
  if (!Array.isArray(held)) throw new Error("the executor did not supply a tool script snapshot");
  if (held.length === 0) return undefined;
  for (const target of editTargets(call.toolName, call.input)) {
    const file = statSync(resolve(hook.cwd, target), { bigint: true, throwIfNoEntry: false });
    if (!file) continue;
    const dev = String(file.dev);
    const ino = String(file.ino);
    const script = held.find((entry) => entry.dev === dev && entry.ino === ino);
    if (script) {
      return `Running-script guard: ${script.path} is being run by pid ${script.pid} (${script.exe}). Wait for it to finish before editing it.`;
    }
  }
  return undefined;
}

function virtualModule(name: string, exports: Record<string, unknown>) {
  Bun.plugin({
    name,
    setup(build) {
      build.module(name, () => ({ loader: "object", exports }));
    },
  });
}

function locateOmpSource(guards: string): string {
  const mise = resolve(guards, "../../mise.toml");
  const pin = /^"github:sjawhar\/oh-my-pi" = "(\d+\.\d+\.\d+)(?:-[^"]*)?"/m.exec(
    readFileSync(mise, "utf8")
  );
  if (!pin) throw new Error(`No Oh My Pi pin in ${mise}`);
  const interceptor = Bun.resolveSync(
    `@oh-my-pi/pi-coding-agent@${pin[1]}/tools/bash-interceptor`,
    guards
  );
  return dirname(dirname(interceptor));
}

async function runGuard(
  guard: string,
  guards: string,
  hook: HookInput,
  allowWrite: string | undefined,
  ompSource: string | undefined
): Promise<string | undefined> {
  const call = toolCall(hook);
  // The dotfiles checkout and the pinned npm package are both selected at runtime.
  if (guard === "bash-gate") {
    if (!Array.isArray(hook.legion_tools)) throw new Error("the hook input has no legion_tools");
    const { intercept } = await import(join(guards, "experiments/bash-gate-core.ts"));
    const src = ompSource ?? locateOmpSource(guards);
    // The settings registry uses only these pi-utils exports; it does not need the native addon.
    virtualModule("@oh-my-pi/pi-utils", {
      logger: { debug() {}, warn() {}, error() {} },
      parseFlag: (value: string) => ["1", "y", "yes", "true"].includes(value.toLowerCase()),
    });
    const { checkBashInterception } = await import(join(src, "tools/bash-interceptor.ts"));
    const { extractFlatShellCommandSegments, extractLeadingCdTarget } = await import(
      join(src, "tools/shell-tokenize.ts")
    );
    const { DEFAULT_BASH_INTERCEPTOR_RULES } = await import(join(src, "exec/settings.ts"));
    const omp = {
      check: checkBashInterception,
      segments: extractFlatShellCommandSegments,
      leadingCd: extractLeadingCdTarget,
    };
    return intercept(omp, call.input, DEFAULT_BASH_INTERCEPTOR_RULES, hook.legion_tools, false);
  }

  let handler: GuardHandler | undefined;
  const pi: Pi = {
    on(event, callback) {
      if (event === "tool_call") handler = callback;
    },
    logger: { debug() {}, warn() {} },
  };
  async function fire(): Promise<string | undefined> {
    if (!handler) throw new Error(`${guard} never registered a tool_call handler`);
    const decision = await handler(
      { ...call, type: "tool_call", toolCallId: hook.tool_use_id },
      { cwd: hook.cwd }
    );
    return decision?.block ? (decision.reason ?? "") : undefined;
  }

  switch (guard) {
    case "path-guard": {
      const { createPathGuard } = await import(join(guards, "path-guard-core.ts"));
      const env = hook.legion_tool_env ?? process.env;
      createPathGuard({ ...env, SCHED_ALLOW_WRITE: allowWrite }, editTargets, hook.cwd)(pi);
      return fire();
    }
    case "running-script-guard": {
      virtualModule("@oh-my-pi/pi-natives", {
        editInspect: (mode: string, json: string) => ({
          paths:
            mode === "replace" || mode === "apply_patch"
              ? editTargets("edit", JSON.parse(json))
              : [],
        }),
      });
      const { createRunningScriptGuard } = await import(join(guards, "running-script-guard.ts"));
      const refusal = toolScriptRefusal(hook, call);
      if (refusal !== undefined) return refusal;
      const stateDir = mkdtempSync(join(tmpdir(), "legion-running-script-"));
      try {
        createRunningScriptGuard({ stateDir, passIntervalMs: 2000, passWaitMs: 0 })(pi);
        return await fire();
      } finally {
        rmSync(stateDir, { recursive: true, force: true });
      }
    }
    default:
      throw new Error(`Unknown guard ${guard}`);
  }
}

const { values, positionals } = parseArgs({
  args: Bun.argv.slice(2),
  allowPositionals: true,
  options: {
    guards: { type: "string" },
    "allow-write": { type: "string" },
    "resolve-omp": { type: "boolean" },
    "omp-source": { type: "string" },
    sleep: { type: "string" },
    print: { type: "string" },
  },
});
if (!values.guards) throw new Error("--guards must name the dev-box extensions directory");
const guards = resolve(values.guards);
if (values["resolve-omp"]) {
  console.log(locateOmpSource(guards));
} else if (values.sleep !== undefined) {
  await Bun.sleep(Number(values.sleep) * 1000);
} else if (values.print !== undefined) {
  console.log(values.print);
} else {
  const hook: HookInput = JSON.parse(await Bun.stdin.text());
  const reason = await runGuard(
    positionals[0],
    guards,
    hook,
    values["allow-write"],
    values["omp-source"]
  );
  if (reason !== undefined) {
    console.log(
      JSON.stringify({
        hookSpecificOutput: {
          hookEventName: "PreToolUse",
          permissionDecision: "deny",
          permissionDecisionReason: reason,
        },
      })
    );
  }
}
