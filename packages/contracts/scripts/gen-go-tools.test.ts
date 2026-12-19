import { expect, test } from "bun:test";
import { mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join } from "node:path";
import { type DispatchToolSpec, dispatchToolSpecs } from "../src/dispatch-tools";
import { renderDispatchTools } from "./gen-go-tools";

// A description edit must not rewrite any other tool or a shared aggregate.
test("a tool edit changes only that tool's generated file", () => {
  const before = renderDispatchTools();
  const spec = dispatchToolSpecs[1];
  if (!spec) throw new Error("no second tool to edit");
  const after = renderDispatchTools(
    dispatchToolSpecs.map((item, index) =>
      index === 1 ? { ...item, description: `${item.description} Isolation control.` } : item
    )
  );
  expect(Object.keys(before).filter((name) => before[name] !== after[name])).toEqual([
    `dispatch_tool_${spec.name}_generated.go`,
  ]);
});

function mergeOutputs(
  base: Record<string, string>,
  left: Record<string, string>,
  right: Record<string, string>,
  check: (root: string, status: number) => void
) {
  const root = mkdtempSync(join(tmpdir(), "tool-merge-"));
  const run = (...args: string[]) =>
    Bun.spawnSync(["git", ...args], {
      cwd: root,
      env: {
        ...process.env,
        GIT_AUTHOR_NAME: "test",
        GIT_AUTHOR_EMAIL: "test@example.invalid",
        GIT_COMMITTER_NAME: "test",
        GIT_COMMITTER_EMAIL: "test@example.invalid",
      },
      stdout: "pipe",
      stderr: "pipe",
    });
  const must = (...args: string[]) => {
    const result = run(...args);
    if (result.exitCode !== 0) throw new Error(`${args.join(" ")}: ${result.stderr}`);
  };
  const write = (files: Record<string, string>) => {
    for (const [name, source] of Object.entries(files)) {
      const file = join(root, name);
      mkdirSync(dirname(file), { recursive: true });
      writeFileSync(file, source);
    }
    must("add", "-A");
  };
  try {
    must("init", "-q", "-b", "base");
    write(base);
    must("commit", "-qm", "base");
    must("checkout", "-qb", "left");
    write(left);
    must("commit", "-qm", "left");
    must("checkout", "-qb", "right", "base");
    write(right);
    must("commit", "-qm", "right");
    check(root, run("merge", "--no-edit", "left").exitCode);
  } finally {
    rmSync(root, { recursive: true, force: true });
  }
}

test("two scratch commits adding different tools merge to the exact combined render", () => {
  const template = dispatchToolSpecs[0];
  if (!template) throw new Error("no tool template");
  const left = { ...template, name: "dispatch_hotspot_left" };
  const right = { ...template, name: "dispatch_hotspot_right" };
  const a: DispatchToolSpec[] = [...dispatchToolSpecs];
  a.splice(1, 0, left);
  const b: DispatchToolSpec[] = [...dispatchToolSpecs];
  b.splice(4, 0, right);
  const both = [...a];
  both.splice(5, 0, right);
  mergeOutputs(
    renderDispatchTools(),
    renderDispatchTools(a),
    renderDispatchTools(b),
    (root, status) => {
      expect(status).toBe(0);
      for (const [name, source] of Object.entries(renderDispatchTools(both))) {
        expect(readFileSync(join(root, name), "utf8")).toBe(source);
      }
    }
  );
}, 60_000);

test("the merge probe detects conflicting edits of the same tool", () => {
  const changed = (description: string) =>
    renderDispatchTools(
      dispatchToolSpecs.map((item, index) => (index === 1 ? { ...item, description } : item))
    );
  mergeOutputs(
    renderDispatchTools(),
    changed("left control"),
    changed("right control"),
    (_root, status) => {
      expect(status).not.toBe(0);
    }
  );
}, 60_000);
