import { expect, test } from "bun:test";
import { existsSync, readFileSync, writeFileSync } from "node:fs";
import { join, resolve } from "node:path";
import { fileURLToPath } from "node:url";

import { bunModuleRoot } from "@legion/test-fixtures/bun-module-root";
import { hostTool } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

import { rowLimit, runBounded } from "./bounded-subprocess";

const packageDirectory = fileURLToPath(new URL("../..", import.meta.url));
const writer = resolve(packageDirectory, "../../.github/scripts/ci-log-command");
const node = hostTool("node");
const scratch = temporaryDirectories("ci-log-command-", { root: bunModuleRoot() });
const token = "0123456789abcdef0123456789abcdef";
const command = {
  name: "error",
  properties: { file: "some:path,100%.ts", title: "line\r\nbreak" },
  message: "not-a-real-secret%\r\n::warning::planted\n",
};
const adapter = join(packageDirectory, "scripts/ci-log-command.ts");
const escaped =
  "::error file=some%3Apath%2C100%25.ts,title=line%0D%0Abreak::" +
  "not-a-real-secret%25%0D%0A::warning::planted%0A\n";

function environment(): NodeJS.ProcessEnv {
  const env: NodeJS.ProcessEnv = { ...process.env, BUN_RUNTIME_TRANSPILER_CACHE_PATH: "0" };
  delete env.CI_LOG_STEP_TOKEN_FILE;
  delete env.CI_LOG_STEP_SINK;
  delete env.CI_LOG_STEP_WRITER;
  return env;
}

function guard(dir: string): NodeJS.ProcessEnv {
  const tokenFile = join(dir, "token");
  writeFileSync(tokenFile, token);
  return {
    CI_LOG_STEP_TOKEN_FILE: tokenFile,
    CI_LOG_STEP_SINK: join(dir, "sink"),
    CI_LOG_STEP_WRITER: writer,
  };
}

function runAdapter(dir: string, env: NodeJS.ProcessEnv, stream = "stderr") {
  const probe = join(dir, "probe.ts");
  const input = join(dir, "command.json");
  writeFileSync(input, JSON.stringify(command));
  writeFileSync(
    probe,
    `import { readFileSync, writeFileSync } from "node:fs";\n` +
      `import { writeCiLogCommand } from ${JSON.stringify(adapter)};\n` +
      `writeCiLogCommand(JSON.parse(readFileSync(${JSON.stringify(input)}, "utf8")), ${JSON.stringify(stream)});\n` +
      `writeFileSync(${JSON.stringify(join(dir, "continued"))}, "yes");\n`
  );
  return runBounded({
    argv: [process.execPath, probe],
    env: { ...environment(), ...env },
    bound: "short",
    from: import.meta.url,
  });
}

test(
  "plain commands escape untrusted text on the producer's existing stream",
  async () => {
    for (const stream of ["stdout", "stderr"] as const) {
      const done = await runAdapter(scratch(stream), {}, stream);
      expect(done.code).toBe(0);
      expect(done[stream]).toBe(escaped);
      expect(done[stream === "stdout" ? "stderr" : "stdout"]).toBe("");
    }
  },
  rowLimit("short", "short")
);

test(
  "guarded commands use the absolute writer and never relay its resume window",
  async () => {
    const dir = scratch("guarded");
    const done = await runAdapter(dir, { ...guard(dir), PATH: "/usr/bin:/bin" }, "stdout");
    expect(done.code).toBe(0);
    expect(done.stdout).toBe("");
    expect(done.stderr).toBe("");
    expect(readFileSync(join(dir, "sink"), "utf8")).toBe(
      `\n::${token}::\n${escaped}::stop-commands::${token}\n`
    );
    expect(existsSync(join(dir, "continued"))).toBe(true);
  },
  rowLimit("short")
);

test(
  "a missing or relative guarded writer fails before any command or continuation",
  async () => {
    for (const configured of [undefined, "ci-log-command", "/no-such-ci-log-command"]) {
      const dir = scratch("missing");
      const done = await runAdapter(dir, { ...guard(dir), CI_LOG_STEP_WRITER: configured });
      expect(done.code).not.toBe(0);
      expect(done.stderr).toContain("CI_LOG_STEP_WRITER");
      expect(done.stderr).not.toContain("not-a-real-secret");
      expect(done.stdout).toBe("");
      expect(existsSync(join(dir, "sink"))).toBe(false);
      expect(existsSync(join(dir, "continued"))).toBe(false);
    }
  },
  rowLimit("short", "short", "short")
);

test(
  "writer rejection and sink failure never fall back to a plain command",
  async () => {
    for (const fault of ["token", "sink"]) {
      const dir = scratch(fault);
      const env = guard(dir);
      if (fault === "token") writeFileSync(join(dir, "token"), "invalid-token");
      else env.CI_LOG_STEP_SINK = join(dir, "absent", "sink");
      const done = await runAdapter(dir, env);
      expect(done.code).not.toBe(0);
      expect(done.stderr).toContain(
        fault === "token" ? "CI_LOG_STEP_TOKEN_FILE" : "CI_LOG_STEP_SINK"
      );
      expect(done.stderr).not.toContain("not-a-real-secret");
      expect(done.stdout).toBe("");
      expect(existsSync(join(dir, "continued"))).toBe(false);
    }
  },
  rowLimit("short", "short")
);

test(
  "Node loads the adapter without Bun and keeps a planted message inside one command",
  async () => {
    if (node === null) throw new Error("this host has no node");
    const dir = scratch("node");
    const module = join(dir, "ci-log-command.mjs");
    const input = join(dir, "command.json");
    writeFileSync(input, JSON.stringify(command));
    writeFileSync(
      module,
      new Bun.Transpiler({ loader: "ts", target: "node" }).transformSync(
        readFileSync(adapter, "utf8")
      )
    );
    const done = await runBounded({
      argv: [
        node,
        "--input-type=module",
        "-e",
        `import { readFileSync } from "node:fs"; import { writeCiLogCommand } from ${JSON.stringify(module)}; writeCiLogCommand(JSON.parse(readFileSync(${JSON.stringify(input)}, "utf8")));`,
      ],
      env: { ...environment(), ...guard(dir) },
      bound: "short",
      from: import.meta.url,
    });
    expect(done.code).toBe(0);
    expect(done.stdout).toBe("");
    expect(done.stderr).toBe("");
    expect(readFileSync(join(dir, "sink"), "utf8")).toBe(
      `\n::${token}::\n${escaped}::stop-commands::${token}\n`
    );
  },
  rowLimit("short")
);
