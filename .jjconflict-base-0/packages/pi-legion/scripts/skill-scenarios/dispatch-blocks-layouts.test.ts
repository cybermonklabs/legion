import { expect, setDefaultTimeout, test } from "bun:test";
import {
  existsSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  realpathSync,
  rmSync,
  symlinkSync,
  writeFileSync,
} from "node:fs";
import path from "node:path";
import { captureEnvironment } from "@legion/test-fixtures/environment";
import { goOutputSync } from "@legion/test-fixtures/go-command";
import { spawnWithin } from "@legion/test-fixtures/row-clock";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { buildAskOracle } from "./ask-oracle";
import {
  envoyImportPrefix,
  goModuleFile,
  templateEnvoyImportPrefix,
} from "./dispatch-blocks-environment";
import { GO_MOD, plantedEnvoyModule } from "./dispatch-blocks-fixture";

const fresh = temporaryDirectories("skill-scenarios-dispatch-blocks-layouts");

setDefaultTimeout(60_000);

for (const layout of ["nested", "root"] as const) {
  test(`Go import prefixes decode the selected ${layout} module path and refuse control bytes`, () => {
    const root = fresh();
    const envoy = path.join(root, "packages/envoy");
    const module = layout === "nested" ? envoy : root;
    mkdirSync(envoy, { recursive: true });
    const metadata = path.join(module, "go.mod");
    const selectedPrefix =
      layout === "nested" ? "example.test/selected" : "example.test/selected/packages/envoy";
    writeFileSync(metadata, 'module "example.test/selected"\n\ngo 1.24.0\n');
    expect(envoyImportPrefix(envoy)).toBe(selectedPrefix);
    expect(templateEnvoyImportPrefix(root)).toBe(selectedPrefix);
    for (const control of ["\0", "\t", "\n", "\r", "\x1b", "\x7f", "\x85"]) {
      writeFileSync(
        metadata,
        `module ${JSON.stringify(`example.test/selected${control}injected`)}\n\ngo 1.24.0\n`
      );
      expect(() => envoyImportPrefix(envoy)).toThrow(/^Go module Path contains control bytes$/);
      expect(() => templateEnvoyImportPrefix(root)).toThrow(
        /^Go module Path contains control bytes$/
      );
    }
  });
}

for (const layout of ["nested", "root"] as const) {
  test(`Go import prefixes read a selected ${layout} module whose go.mod is a link out of its tree`, () => {
    const root = fresh();
    const envoy = path.join(root, "packages/envoy");
    const module = layout === "nested" ? envoy : root;
    mkdirSync(envoy, { recursive: true });
    const linked = path.join(fresh(), "go.mod");
    writeFileSync(linked, 'module "example.test/linked"\n\ngo 1.24.0\n');
    symlinkSync(linked, path.join(module, "go.mod"));
    const selectedPrefix =
      layout === "nested" ? "example.test/linked" : "example.test/linked/packages/envoy";
    expect(goModuleFile(envoy)).toBe(path.join(realpathSync(module), "go.mod"));
    expect(envoyImportPrefix(envoy)).toBe(selectedPrefix);
    expect(templateEnvoyImportPrefix(root)).toBe(selectedPrefix);
  });
}

const ORACLE_LAYOUTS = [
  {
    name: "old module",
    modulePath: ["github.com", "sjawhar", "envoy"].join("/"),
    moduleDirectory: "packages/envoy",
    packagePrefix: ["github.com", "sjawhar", "envoy"].join("/"),
  },
  {
    name: "root module",
    modulePath: "github.com/cybermonklabs/legion",
    moduleDirectory: ".",
    packagePrefix: "github.com/cybermonklabs/legion/packages/envoy",
  },
  {
    name: "differently named root module",
    modulePath: "example.invalid/parser-layout",
    moduleDirectory: ".",
    packagePrefix: "example.invalid/parser-layout/packages/envoy",
  },
] as const;

for (const layout of ORACLE_LAYOUTS) {
  for (const form of ["attributes", "nodes"] as const) {
    test(`ask-oracle overlays compile the selected ${layout.name} with ${form}`, () => {
      const root = fresh();
      const envoy = path.join(root, "packages/envoy");
      const module = path.join(root, layout.moduleDirectory);
      const dispatch = `${layout.packagePrefix}/internal/dispatch`;
      plantedEnvoyModule(
        {
          "internal/dispatch/pmdoc/oracle.go": [
            "package pmdoc",
            "",
            "type Node struct{ Type string; Attrs map[string]any }",
            'const BlockIDAttr = "id"',
            'func ParseRendering(markdown string) (*Node, error) { return &Node{Type: "ask", Attrs: map[string]any{BlockIDAttr: "a-selected", "markdown": markdown, "state": "open"}}, nil }',
            "func Walk(node *Node, visit func(*Node) bool) { visit(node) }",
            "func (node *Node) ID() string { return node.Attrs[BlockIDAttr].(string) }",
          ],
          "internal/dispatch/model/oracle.go": ["package model", "type Ask struct{ State string }"],
          "internal/dispatch/docs/oracle.go": [
            "package docs",
            "",
            `import (\n\t"${dispatch}/model"\n\t"${dispatch}/pmdoc"\n)`,
            ...(form === "nodes"
              ? [
                  "func keptAskState(ask model.Ask, copied string) func(*pmdoc.Node) bool {",
                  '\treturn func(node *pmdoc.Node) bool { node.Attrs["state"] = ask.State + "|" + copied; return true }',
                  "}",
                  "func servedAskTree(tree *pmdoc.Node, kept bool) (*pmdoc.Node, bool) {",
                  '\treturn &pmdoc.Node{Type: "served", Attrs: tree.Attrs}, true',
                  "}",
                ]
              : [
                  "func setAskServerAttributes(node *pmdoc.Node, ask model.Ask, copied string, kept bool) (changed, answered bool) {",
                  '\tnode.Attrs["state"] = ask.State + "|" + copied; return true, true',
                  "}",
                ]),
            "func documentBlocks(tree *pmdoc.Node) (string, []string, error) {",
            `\treturn ${JSON.stringify(`${layout.name}/${form}:`)} + tree.Type + ":" + tree.Attrs["markdown"].(string) + "|" + tree.Attrs["state"].(string), []string{tree.Type}, nil`,
            "}",
          ],
        },
        envoy
      );
      if (module !== envoy) {
        mkdirSync(module, { recursive: true });
        rmSync(path.join(envoy, "go.mod"));
      }
      writeFileSync(
        path.join(module, "go.mod"),
        [`module ${layout.modulePath}`, ...GO_MOD.slice(1), ""].join("\n")
      );
      const restore = captureEnvironment(["GOWORK", "GOTOOLCHAIN", "GOPROXY", "GOSUMDB"]);
      try {
        process.env.GOWORK = "off";
        process.env.GOTOOLCHAIN = "local";
        process.env.GOPROXY = "off";
        process.env.GOSUMDB = "off";
        const oracle = buildAskOracle(envoy, path.join(fresh(), "ask-oracle"), form);
        const identity = goOutputSync(["version", "-m", oracle], { cwd: root });
        expect(identity).toContain(`\tpath\t${layout.packagePrefix}/cmd/ask-oracle\n`);
        const called = Bun.spawnSync([oracle], {
          env: { PATH: process.env.PATH },
          stdin: new TextEncoder().encode(
            JSON.stringify({
              Markdown: "selected tree",
              ID: "a-selected",
              Copied: "source.md",
              Ask: { State: "answered" },
            })
          ),
          stdout: "pipe",
          stderr: "pipe",
        });
        expect(called.exitCode, called.stderr.toString()).toBe(0);
        const answer = JSON.parse(called.stdout.toString());
        expect(answer.markdown).toBe(`${layout.name}/${form}:ask:selected tree|answered|source.md`);
        expect(answer.blocks).toEqual(["ask"]);
        if (form === "nodes")
          expect(answer.read.markdown).toBe(
            `${layout.name}/${form}:served:selected tree|answered|source.md`
          );
        else expect(answer).not.toHaveProperty("read");
        const wrong = Bun.spawnSync([oracle], {
          env: { PATH: process.env.PATH },
          stdin: new TextEncoder().encode("{"),
          stdout: "pipe",
          stderr: "pipe",
        });
        expect(wrong.exitCode).not.toBe(0);
        expect(wrong.stdout.toString()).toBe("");
        expect(() =>
          buildAskOracle(
            envoy,
            path.join(fresh(), "wrong-ask-oracle"),
            form === "nodes" ? "attributes" : "nodes"
          )
        ).toThrow(
          form === "nodes" ? "undefined: setAskServerAttributes" : "undefined: keptAskState"
        );
      } finally {
        restore();
      }
    });
  }
}

const PINNED_SERVED_COMMIT = "36267ca7f326fe9dc622d65c27a76e24c028df27";

const BUN_CHECKOUT = path.resolve(import.meta.dir, "../../../../bazel/tools/bun-checkout.sh");

function servedShellFixture() {
  const directory = fresh();
  const checkout = path.join(directory, "checkout");
  const plugin = path.join(checkout, "packages/pi-legion");
  const scripts = path.join(plugin, "scripts/skill-scenarios");
  const install = path.join(directory, "install");
  const installed = path.join(install, "packages/pi-legion/node_modules/layout-probe");
  mkdirSync(scripts, { recursive: true });
  mkdirSync(installed, { recursive: true });
  writeFileSync(path.join(plugin, "package.json"), '{"type":"module"}\n');
  writeFileSync(
    path.join(installed, "package.json"),
    '{"name":"layout-probe","type":"module","exports":"./index.js"}\n'
  );
  writeFileSync(
    path.join(installed, "index.js"),
    [
      'import { mkdirSync, writeFileSync } from "node:fs";',
      'import path from "node:path";',
      "export function plan(out, name) {",
      '  const build = path.join(out, name, "layout-probe.build");',
      '  mkdirSync(path.join(build, "files"), { recursive: true });',
      '  writeFileSync(path.join(build, "overlay.json"), \'{"Replace":{}}\');',
      '  writeFileSync(path.join(build, "args"), "-trimpath\\n-buildvcs=false\\n./cmd/layout-probe\\n");',
      "}",
      "",
    ].join("\n")
  );
  writeFileSync(
    path.join(scripts, "served-parsers.ts"),
    [
      'import { plan } from "layout-probe";',
      "const [out, ...entries] = process.argv.slice(2);",
      'for (const entry of entries) plan(out, entry.split("=")[0]);',
      "",
    ].join("\n")
  );
  const archive = path.join(install, "install.tar");
  const archived = spawnWithin(
    { part: "archiving the shell fixture's declared Bun member", boundMs: 60_000 },
    ["tar", "-cf", archive, "-C", install, "packages/pi-legion/node_modules"],
    { env: { PATH: process.env.PATH } }
  );
  expect(archived.exitCode, archived.stderr.toString()).toBe(0);
  writeFileSync(path.join(install, "members.txt"), "packages/pi-legion/node_modules\n");
  writeFileSync(path.join(install, "workspaces.txt"), "packages/pi-legion\n");
  const proxy = path.join(directory, "proxy");
  mkdirSync(proxy);
  const go = Bun.which("go");
  if (go === null) throw new Error("the served parser fixture needs Go");
  const listing = () => {
    const files = path.join(directory, "files");
    writeFileSync(files, `${readdirSync(checkout).join("\n")}\n`);
    return files;
  };
  return {
    checkout,
    built: path.join(checkout, "built"),
    plan(...entries: string[]) {
      return spawnWithin(
        { part: "running the served parsers' plan action", boundMs: 60_000 },
        [
          "bash",
          path.join(import.meta.dir, "served-parsers.sh"),
          process.execPath,
          BUN_CHECKOUT,
          archive,
          go,
          "plan",
          listing(),
          ...entries,
        ],
        { cwd: checkout, env: { PATH: process.env.PATH } }
      );
    },
    build(...entries: string[]) {
      return spawnWithin(
        { part: "running the served parsers' build action", boundMs: 60_000 },
        [
          "bash",
          path.join(import.meta.dir, "served-parsers-build.sh"),
          go,
          proxy,
          "plan",
          "built",
          listing(),
          "",
          "",
          ...entries,
        ],
        { cwd: checkout, env: { PATH: process.env.PATH } }
      );
    },
  };
}

function plantedShellModule(directory: string, modulePath: string, identity: string): void {
  const main = path.join(directory, "cmd/layout-probe");
  mkdirSync(main, { recursive: true });
  writeFileSync(
    path.join(directory, "go.mod"),
    [`module ${modulePath}`, ...GO_MOD.slice(1), ""].join("\n")
  );
  writeFileSync(path.join(directory, "go.sum"), "");
  writeFileSync(
    path.join(main, "main.go"),
    ["package main", `func main() { println(${JSON.stringify(identity)}) }`, ""].join("\n")
  );
}

for (const layout of [
  {
    name: "old workspace",
    moduleDirectory: "packages/envoy",
    modulePath: "example.invalid/old-envoy",
    packagePath: "example.invalid/old-envoy/cmd/layout-probe",
  },
  {
    name: "root module",
    moduleDirectory: ".",
    modulePath: "example.invalid/root",
    packagePath: "example.invalid/root/packages/envoy/cmd/layout-probe",
  },
] as const) {
  test(`the served parser repository action builds the ${layout.name}`, () => {
    const fixture = servedShellFixture();
    const envoy = path.join(fixture.checkout, "packages/envoy");
    plantedShellModule(envoy, layout.modulePath, layout.name);
    if (layout.moduleDirectory === ".") {
      rmSync(path.join(envoy, "go.mod"));
      writeFileSync(
        path.join(fixture.checkout, "go.mod"),
        [`module ${layout.modulePath}`, ...GO_MOD.slice(1), ""].join("\n")
      );
    } else {
      writeFileSync(
        path.join(fixture.checkout, "go.work"),
        [...GO_MOD.slice(2), "", "use ./packages/envoy", ""].join("\n")
      );
    }
    const planned = fixture.plan("repository");
    expect(planned.exitCode, planned.stderr.toString()).toBe(0);
    const result = fixture.build("repository=");
    expect(result.exitCode, result.stderr.toString()).toBe(0);
    const binary = path.join(fixture.built, "repository/layout-probe");
    const identity = goOutputSync(["version", "-m", binary], { cwd: fixture.checkout });
    expect(identity).toContain(`\tpath\t${layout.packagePath}\n`);
    const called = spawnWithin(
      { part: "running the selected layout's Go binary", boundMs: 60_000 },
      [binary],
      { env: { PATH: process.env.PATH } }
    );
    expect(called.exitCode, called.stderr.toString()).toBe(0);
    expect(called.stdout.toString()).toBe("");
    expect(called.stderr.toString()).toBe(`${layout.name}\n`);
  });
}

test("the served parser repository action refuses a present broken workspace", () => {
  const fixture = servedShellFixture();
  plantedShellModule(
    path.join(fixture.checkout, "packages/envoy"),
    "example.invalid/old-envoy",
    "old workspace"
  );
  writeFileSync(
    path.join(fixture.checkout, "go.work"),
    [...GO_MOD.slice(2), "", "use ./missing-module", ""].join("\n")
  );
  const planned = fixture.plan("repository");
  expect(planned.exitCode, planned.stderr.toString()).toBe(0);
  const result = fixture.build("repository=");
  expect(result.exitCode).toBe(1);
  expect(existsSync(path.join(fixture.built, "repository/layout-probe"))).toBe(false);
});

test("the served parser action builds matching historical module bytes without a workspace", () => {
  const fixture = servedShellFixture();
  const source = path.join(fresh(), "source");
  const envoy = path.join(source, "packages/envoy");
  plantedShellModule(envoy, "example.invalid/served-envoy", "served module");
  const pinned = fresh();
  for (const file of ["go.mod", "go.sum"])
    writeFileSync(path.join(pinned, file), readFileSync(path.join(envoy, file)));
  writeFileSync(
    path.join(fixture.checkout, "go.work"),
    [...GO_MOD.slice(2), "", "use ./missing-module", ""].join("\n")
  );
  const planned = fixture.plan(`${PINNED_SERVED_COMMIT}=${source}=${pinned}`);
  expect(planned.exitCode, planned.stderr.toString()).toBe(0);
  const result = fixture.build(`${PINNED_SERVED_COMMIT}=${source}`);
  expect(result.exitCode, result.stderr.toString()).toBe(0);
  const binary = path.join(fixture.built, PINNED_SERVED_COMMIT, "layout-probe");
  const called = spawnWithin(
    { part: "running the selected served module's Go binary", boundMs: 60_000 },
    [binary],
    { env: { PATH: process.env.PATH } }
  );
  expect(called.exitCode, called.stderr.toString()).toBe(0);
  expect(called.stderr.toString()).toBe("served module\n");
});

for (const mismatched of ["go.mod", "go.sum"]) {
  test(`served parser plans refuse changed historical ${mismatched} bytes`, () => {
    const fixture = servedShellFixture();
    const source = path.join(fresh(), "source");
    const envoy = path.join(source, "packages/envoy");
    plantedShellModule(envoy, "example.invalid/served-envoy", "served module");
    const pinned = fresh();
    for (const file of ["go.mod", "go.sum"])
      writeFileSync(path.join(pinned, file), readFileSync(path.join(envoy, file)));
    writeFileSync(
      path.join(pinned, mismatched),
      `${readFileSync(path.join(envoy, mismatched), "utf8")}\n`
    );
    const result = fixture.plan(`${PINNED_SERVED_COMMIT}=${source}=${pinned}`);
    expect(result.exitCode).toBe(1);
    expect(result.stdout.toString()).toBe("");
    expect(readdirSync(path.join(fixture.checkout, "plan"))).toEqual([]);
  });
}
