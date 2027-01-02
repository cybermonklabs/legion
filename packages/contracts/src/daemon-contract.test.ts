import { afterAll, expect, test } from "bun:test";
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { daemonContract } from "./daemon-contract";

const scratch = mkdtempSync(join(tmpdir(), "daemon-contract-"));
afterAll(() => rmSync(scratch, { force: true, recursive: true }));

const NO_FIELD = { name: "@sjawhar/pi-legion" };

function checkout(name: string, version: string) {
  const root = join(scratch, name);
  const api = join(root, "packages", "daemon", "internal", "api");
  mkdirSync(api, { recursive: true });
  const versionFile = join(api, "version.go");
  writeFileSync(versionFile, version);
  const plugin = join(root, "packages", "pi-legion", "extensions");
  mkdirSync(plugin, { recursive: true });
  return { plugin, versionFile };
}

test("the manifest's field is the contract, wherever the code runs", () => {
  const { plugin } = checkout("declared", "package api\n\nconst DaemonAPIVersion = 232\n");
  expect(daemonContract({ legion: { daemonApiVersion: 240 } }, plugin)).toBe(240);
  const installed = join(scratch, "declared-install", "pi-legion", "dist");
  mkdirSync(installed, { recursive: true });
  expect(daemonContract({ legion: { daemonApiVersion: 240 } }, installed)).toBe(240);
});

test("in a checkout a manifest with no field speaks the number of the checkout's daemon", () => {
  const source = "package api\n\nconst DaemonAPIFloor = 481\n\nconst DaemonAPIVersion = 496\n";
  expect(daemonContract(NO_FIELD, checkout("no-field", source).plugin)).toBe(496);
});

test("a directory that is no checkout, with a manifest that holds no field, refuses", () => {
  const installed = join(scratch, "install", "node_modules", "@sjawhar", "pi-legion", "dist");
  mkdirSync(installed, { recursive: true });
  expect(() => daemonContract(NO_FIELD, installed)).toThrow(
    `the plugin's package.json holds no legion.daemonApiVersion, which every pack writes, and ${installed} is in no checkout: no directory from it up holds packages/daemon/internal/api/version.go`
  );
});

test("a version.go that states no number refuses, naming it", () => {
  for (const [name, source] of [
    ["empty", ""],
    ["computed", "package api\n\nvar DaemonAPIVersion = last + 1\n"],
    ["indented", "const (\n\tDaemonAPIVersion = 496\n)\n"],
  ] as const) {
    const { plugin, versionFile } = checkout(`version-${name}`, source);
    expect(() => daemonContract(NO_FIELD, plugin)).toThrow(
      `${versionFile} holds no line \`const DaemonAPIVersion = <n>\``
    );
  }
});
