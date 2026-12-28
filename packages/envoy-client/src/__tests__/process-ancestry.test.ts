import { describe, expect, test } from "bun:test";
import { isAncestor, nearestAncestorNamed } from "../process-ancestry";

test("isAncestor finds this process and its parent, and not a process outside its chain", () => {
  expect(isAncestor(String(process.pid))).toBe(true);
  expect(isAncestor("1")).toBe(false);
  const module = new URL("../process-ancestry.ts", import.meta.url).pathname;
  const grandchild = `import { isAncestor } from ${JSON.stringify(module)};
process.stdout.write(\`\${isAncestor(String(process.ppid))} \${process.ppid}\`);`;
  const child = `const run = Bun.spawnSync([process.execPath, "-e", ${JSON.stringify(grandchild)}]);
process.stdout.write(\`\${run.stdout.toString()} \${process.pid} \${run.stderr.toString()}\`);`;
  const chain = Bun.spawnSync([process.execPath, "-e", child]);
  const [answer, parent, childPid] = chain.stdout.toString().split(" ");
  expect({ parent, answer }).toEqual({ parent: childPid, answer: "true" });
  const stranger = Bun.spawnSync([
    process.execPath,
    "-e",
    "process.stdout.write(String(process.pid))",
  ]);
  const strangerPid = stranger.stdout.toString();
  expect({ exitCode: stranger.exitCode, strangerPid }).toEqual({
    exitCode: 0,
    strangerPid: expect.stringMatching(/^[1-9][0-9]*$/),
  });
  expect(isAncestor(strangerPid)).toBe(false);
});

describe("nearestAncestorNamed", () => {
  const table = new Map([
    [40, { command: "bash", parent: 30 }],
    [30, { command: "codex", parent: 20 }],
    [20, { command: "bash", parent: 10 }],
    [10, { command: "claude", parent: 1 }],
  ]);
  const reader = {
    command: (pid: number) => table.get(pid)?.command,
    parent: (pid: number) => table.get(pid)?.parent,
  };

  test("answers the nearest of the names, walking up from the process", () => {
    expect(nearestAncestorNamed(["codex", "claude"], 40, reader)).toBe("codex");
    expect(nearestAncestorNamed(["codex", "claude"], 20, reader)).toBe("claude");
    expect(nearestAncestorNamed(["claude"], 40, reader)).toBe("claude");
  });

  test("reads Claude Code's npm binary, claude.exe, as claude", () => {
    const npm = new Map([
      [3, { command: "bash", parent: 2 }],
      [2, { command: "claude.exe", parent: 5 }],
      [5, { command: "codex", parent: 1 }],
    ]);
    const npmReader = {
      command: (pid: number) => npm.get(pid)?.command,
      parent: (pid: number) => npm.get(pid)?.parent,
    };
    expect(nearestAncestorNamed(["codex", "claude"], 3, npmReader)).toBe("claude");
  });

  test("answers undefined when no ancestor runs as any of them", () => {
    expect(nearestAncestorNamed(["omp"], 40, reader)).toBeUndefined();
    expect(nearestAncestorNamed(["codex"], 999, reader)).toBeUndefined();
  });
});
