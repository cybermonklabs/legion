import { expect, test } from "bun:test";
import { mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join } from "node:path";
import { type DispatchToolSpec, dispatchToolSpecs, personToolSpecs } from "../src/dispatch-tools";
import { renderDispatchTools } from "./gen-go-tools";

test("the default successor chain keeps CLI order followed by person-only tools", () => {
  const specs = [...dispatchToolSpecs, ...personToolSpecs];
  const files = renderDispatchTools();
  expect(Object.keys(files)).toEqual([
    ...specs.map((spec) => `dispatch_tool_${spec.name}_generated.go`),
    "dispatch_tools_head_generated.go",
  ]);
  for (const [index, spec] of specs.entries()) {
    const next = specs[index + 1];
    expect(files[`dispatch_tool_${spec.name}_generated.go`]).toContain(
      `next: ${next ? `&tool_${next.name}` : "nil"},`
    );
  }
  const first = specs[0];
  if (!first) throw new Error("no tool at the head");
  expect(files["dispatch_tools_head_generated.go"]).toContain(
    `collectDispatchTools(&tool_${first.name})`
  );
  const cli = renderDispatchTools(dispatchToolSpecs);
  for (const spec of personToolSpecs) {
    expect(cli[`dispatch_tool_${spec.name}_generated.go`]).toBeUndefined();
  }
});

test("a split entry retains narrowing, bounds, route bindings, validation and labels", () => {
  const template = dispatchToolSpecs[0];
  if (!template) throw new Error("no tool template");
  const spec: DispatchToolSpec = {
    ...template,
    name: "dispatch_contract_probe",
    arguments: (api) => ({
      issue: api.string({ min: 1, max: 32 }).describe("The issue key."),
      filter: api.string().optional(),
      limit: api.number({ min: 1, max: 25 }).optional(),
    }),
    narrows: { filter: "filter", limit: "page" },
    validation: { check: () => true, message: "Keep the cross-field rule." },
    routes: [
      {
        method: "POST",
        path: "/api/v1/issues/{key}",
        params: { key: "issue" },
        query: ["filter"],
        body: ["limit"],
      },
    ],
    printsETag: true,
    example: { issue: "DSP-1", limit: 1 },
    label: {
      kind: "read",
      verb: "read",
      present: "Reading {issue}",
      past: "Read {issue}",
      count: "issues",
    },
  };
  const source = renderDispatchTools([spec])["dispatch_tool_dispatch_contract_probe_generated.go"];
  expect(source).toContain(
    '{Name: "issue", Kind: ToolFieldString, Required: true, Description: "The issue key.", Min: new(float64(1)), Max: new(float64(32))}'
  );
  expect(source).toContain(
    '{Name: "filter", Kind: ToolFieldString, Narrows: ToolFieldNarrowsFilter}'
  );
  expect(source).toContain(
    '{Name: "limit", Kind: ToolFieldNumber, Min: new(float64(1)), Max: new(float64(25)), Narrows: ToolFieldNarrowsPage}'
  );
  expect(source).toContain('Validation: "Keep the cross-field rule."');
  expect(source).toContain(
    '{Method: "POST", Pattern: "/api/v1/issues/{key}", Path: map[string]string{"key": "issue"}, Query: []string{"filter"}, Body: []string{"limit"}}'
  );
  expect(source).toContain(
    'Label: ToolLabel{Kind: "read", Verb: "read", Present: "Reading {issue}", Past: "Read {issue}", Count: "issues"}'
  );
  expect(source).toContain("PrintsETag: true");
});

test("a tool that does not print its route's ETag names no PrintsETag", () => {
  const template = dispatchToolSpecs[0];
  if (!template) throw new Error("no tool template");
  const source = renderDispatchTools([{ ...template, name: "dispatch_etag_probe" }])[
    "dispatch_tool_dispatch_etag_probe_generated.go"
  ];
  expect(source).not.toContain("PrintsETag");
});

test("a required argument cannot narrow a read because a caller cannot omit it", () => {
  const template = dispatchToolSpecs[0];
  if (!template) throw new Error("no tool template");
  const spec: DispatchToolSpec = {
    ...template,
    name: "dispatch_required_narrowing_probe",
    description: "Read issues matching the required filter.",
    arguments: (api) => ({ filter: api.string() }),
    narrows: { filter: "filter" },
    example: { filter: "open" },
    label: {
      kind: "read",
      verb: "read",
      present: "Reading issues",
      past: "Read issues",
    },
  };
  expect(() => renderDispatchTools([spec])).toThrow();
});

// A description edit must not rewrite any other tool or a shared aggregate.
test("a tool edit changes only that tool's generated file", () => {
  const before = renderDispatchTools(dispatchToolSpecs);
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
  const a = [...dispatchToolSpecs];
  a.splice(1, 0, left);
  const b = [...dispatchToolSpecs];
  b.splice(4, 0, right);
  const both = [...a];
  both.splice(5, 0, right);
  mergeOutputs(
    renderDispatchTools(dispatchToolSpecs),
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
    renderDispatchTools(dispatchToolSpecs),
    changed("left control"),
    changed("right control"),
    (_root, status) => {
      expect(status).not.toBe(0);
    }
  );
}, 60_000);
