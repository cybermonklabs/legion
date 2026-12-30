// `bun install` exits 0 when an optional package fails to download, and leaves that package out.
// This fails when an installed package lacks an optional one that bun.lock gives for this machine.
import { existsSync, readFileSync } from "node:fs";
import { join } from "node:path";

const root = process.argv[2];
const lock = Bun.JSONC.parse(readFileSync(join(root, "bun.lock"), "utf8"));
const machine = { os: process.platform, cpu: process.arch, libc: "glibc" };
const modules = join(root, "node_modules");
const store = join(modules, ".bun");
let checked = 0;

function allows(rule, value) {
  const names = [rule ?? []].flat();
  if (names.includes(`!${value}`)) return false;
  return names.includes(value) || names.every((name) => name.startsWith("!"));
}

function details(path) {
  return lock.packages[path].find((part) => typeof part === "object") ?? {};
}

function fits(path) {
  const info = details(path);
  return Object.entries(machine).every(([field, value]) => allows(info[field], value));
}

function names(path) {
  return path.match(/(@[^/]+\/)?[^/]+/g) ?? [];
}

function requirePackage(directory, name) {
  checked++;
  if (existsSync(join(directory, name, "package.json"))) return;
  console.error(
    `check-optional-packages: ${directory} lacks ${name}, which bun.lock gives for this machine`
  );
  process.exitCode = 1;
}

const fitting = new Set(
  Object.keys(lock.packages)
    .filter(fits)
    .map((path) => names(path).at(-1))
);

function optionalNames(manifest) {
  return Object.keys(manifest.optionalDependencies ?? {});
}

// Each package of the store has its dependencies beside it.
function checkStore() {
  const installed = Object.entries(lock.workspaces).map(([path, manifest]) => ({
    directory: join(root, path, "node_modules"),
    manifest,
  }));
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
  for (const { directory, manifest } of installed) {
    // A workspace that the install filters out has no node_modules.
    if (!existsSync(directory)) continue;
    for (const name of optionalNames(manifest)) {
      if (fitting.has(name)) requirePackage(directory, name);
    }
  }
}

// Without a store, the path of a package in the lock is its place in node_modules.
function checkHoisted() {
  if (!existsSync(modules)) throw new Error(`check-optional-packages: ${modules} does not exist`);
  const directory = (owners) => join(modules, ...owners.flatMap((name) => [name, "node_modules"]));
  const installed = Object.keys(lock.packages)
    .map((path) => ({ owners: names(path), manifest: details(path) }))
    .filter(({ owners }) => existsSync(join(directory(owners), "..", "package.json")));
  installed.push({ owners: [], manifest: lock.workspaces[""] });
  for (const { owners, manifest } of installed) {
    for (const name of optionalNames(manifest)) {
      let depth = owners.length;
      while (depth >= 0 && !lock.packages[[...owners.slice(0, depth), name].join("/")]) depth--;
      if (depth < 0 || !fits([...owners.slice(0, depth), name].join("/"))) continue;
      requirePackage(directory(owners.slice(0, depth)), name);
    }
  }
}

if (existsSync(store)) checkStore();
else checkHoisted();
console.error(`check-optional-packages: looked for ${checked} optional packages`);

// An install that Bun lays out in a new way must not pass because nothing in it was recognised.
const manifests = [...Object.values(lock.workspaces), ...Object.keys(lock.packages).map(details)];
if (!checked && manifests.flatMap(optionalNames).some((name) => fitting.has(name))) {
  throw new Error(
    `check-optional-packages: bun.lock gives optional packages for this machine, and no package in ${root} needs one`
  );
}
