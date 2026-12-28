// `bun install` exits 0 when an optional package fails to download, and leaves that package out.
// This fails when an installed package lacks an optional one that bun.lock gives for this machine.
import { existsSync, readFileSync } from "node:fs";
import { join } from "node:path";

const root = process.argv[2];
const lock = Bun.JSONC.parse(readFileSync(join(root, "bun.lock"), "utf8"));
const machine = { os: process.platform, cpu: process.arch, libc: "glibc" };

function allows(rule, value) {
  const names = [rule ?? []].flat();
  if (names.includes(`!${value}`)) return false;
  return names.includes(value) || names.every((name) => name.startsWith("!"));
}

const fitting = new Set();
for (const [path, entry] of Object.entries(lock.packages)) {
  const info = entry.find((part) => typeof part === "object") ?? {};
  if (Object.entries(machine).every(([field, value]) => allows(info[field], value))) {
    fitting.add(path.match(/(@[^/]+\/)?[^/]+$/)[0]);
  }
}

const installed = Object.entries(lock.workspaces).map(([path, manifest]) => ({
  directory: join(root, path, "node_modules"),
  manifest,
}));
const store = join(root, "node_modules/.bun");
const packages = ["*/node_modules/*/package.json", "*/node_modules/@*/*/package.json"].flatMap(
  (pattern) => [...new Bun.Glob(pattern).scanSync({ cwd: store })]
);
if (!packages.length) throw new Error(`check-optional-packages: ${store} holds no package`);
for (const path of packages) {
  installed.push({
    directory: join(store, path.split("/", 2).join("/")),
    manifest: JSON.parse(readFileSync(join(store, path), "utf8")),
  });
}

let checked = 0;
for (const { directory, manifest } of installed) {
  // A workspace that the install filters out has no node_modules.
  if (!existsSync(directory)) continue;
  for (const name of Object.keys(manifest.optionalDependencies ?? {})) {
    if (!fitting.has(name)) continue;
    checked++;
    if (existsSync(join(directory, name, "package.json"))) continue;
    console.error(
      `check-optional-packages: ${directory} lacks ${name}, which bun.lock gives for this machine`
    );
    process.exitCode = 1;
  }
}
console.error(`check-optional-packages: looked for ${checked} optional packages`);
