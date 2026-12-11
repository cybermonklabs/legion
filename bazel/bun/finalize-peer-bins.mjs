// Usage: bun finalize-peer-bins.mjs INSTALL_ROOT
// Only the creator of a fresh frozen install runs this pass. Bun can attempt a cyclic
// peer's bins before its files exist; once installation ends, the resolved package links
// and bin metadata suffice to finish those links without resolving dependencies again.
import {
  lstatSync,
  mkdirSync,
  readFileSync,
  readdirSync,
  readlinkSync,
  realpathSync,
  statSync,
  symlinkSync,
} from "node:fs";
import { isAbsolute, join, relative, resolve } from "node:path";

function packageEntries(directory) {
  const packages = [];
  for (const entry of readdirSync(directory, { withFileTypes: true })) {
    if (entry.name.startsWith(".")) continue;
    const path = join(directory, entry.name);
    if (entry.name.startsWith("@") && entry.isDirectory()) {
      for (const child of readdirSync(path, { withFileTypes: true })) {
        packages.push({
          name: `${entry.name}/${child.name}`,
          path: join(path, child.name),
          link: child.isSymbolicLink(),
        });
      }
    } else {
      packages.push({ name: entry.name, path, link: entry.isSymbolicLink() });
    }
  }
  return packages.sort((a, b) => (a.name < b.name ? -1 : a.name > b.name ? 1 : 0));
}

function reaches(start, goal) {
  const seen = new Set();
  const pending = [start];
  while (pending.length) {
    const node = pending.pop();
    if (node === goal) return true;
    if (seen.has(node)) continue;
    seen.add(node);
    for (const dependency of node.packages) {
      if (dependency.link && dependency.node) pending.push(dependency.node);
    }
  }
  return false;
}

function finalize(root) {
  const storePath = join(root, "node_modules/.bun");
  // A workspace with no installed dependencies has no isolated store.
  if (!lstatSync(storePath, { throwIfNoEntry: false })) return;
  const store = realpathSync(storePath);
  const nodes = new Map();
  const manifests = new Map();
  const manifest = (pkg) => {
    if (!manifests.has(pkg.real)) {
      manifests.set(pkg.real, JSON.parse(readFileSync(join(pkg.real, "package.json"), "utf8")));
    }
    return manifests.get(pkg.real);
  };

  for (const entry of readdirSync(store, { withFileTypes: true }).sort((a, b) =>
    a.name < b.name ? -1 : a.name > b.name ? 1 : 0
  )) {
    if (!entry.isDirectory()) continue;
    const directory = join(store, entry.name, "node_modules");
    if (!lstatSync(directory, { throwIfNoEntry: false })) continue;
    const packages = packageEntries(directory);
    const owners = packages.filter((pkg) => !pkg.link);
    if (owners.length !== 1) {
      throw new Error(
        `${directory}: expected one installed package directory, found ${owners.map((pkg) => pkg.name).join(", ") || "none"}`
      );
    }
    const owner = owners[0];
    owner.real = realpathSync(owner.path);
    nodes.set(owner.real, { directory, owner, packages });
  }
  for (const node of nodes.values()) {
    for (const pkg of node.packages) {
      pkg.real = realpathSync(pkg.path);
      pkg.node = nodes.get(pkg.real);
    }
  }

  function bins(pkg) {
    const bin = manifest(pkg).bin;
    if (bin == null) return [];
    if (typeof bin !== "string" && (typeof bin !== "object" || Array.isArray(bin))) {
      throw new Error(`${pkg.path}/package.json: unsupported bin metadata ${JSON.stringify(bin)}`);
    }
    const entries = typeof bin === "string" ? [[pkg.name, bin]] : Object.entries(bin);
    return entries.flatMap(([name, file]) => {
      if (typeof file !== "string") {
        throw new Error(
          `${pkg.path}/package.json: bin ${JSON.stringify(name)} is not a path string`
        );
      }
      // Bun uses the unscoped package name for string bins, and the last path
      // component for map keys (including scoped command names).
      const command = name.split(/[/\\:]/).pop();
      if (!command || !file) return [];
      const target = resolve(pkg.path, file);
      const within = relative(pkg.path, target);
      if (
        command === "." ||
        command === ".." ||
        isAbsolute(file) ||
        within === ".." ||
        within.startsWith("../")
      ) {
        throw new Error(
          `${pkg.path}/package.json: bin ${JSON.stringify(name)} has an unsupported name or target ${JSON.stringify(file)}`
        );
      }
      return [{ command, target }];
    });
  }

  // Validate every proposed addition before writing any of them. Other bins, including
  // non-cyclic peers' bins and missing bins of ordinary dependencies, stay untouched.
  const additions = [];
  for (const node of nodes.values()) {
    const metadata = manifest(node.owner);
    const commands = new Set();
    for (const name of Object.keys(metadata.peerDependencies ?? {}).sort()) {
      const peer = node.packages.find((pkg) => pkg.name === name);
      // An absent peer, including an optional peer, supplies no resolved bin.
      // This pass never chooses or installs a package for it.
      if (!peer || !peer.link) continue;
      const peerBins = bins(peer);
      if (!peerBins.length) continue;
      if (!peer.node) {
        throw new Error(
          `${peer.path}: resolved peer with bins is outside the isolated store; cannot determine its cycle`
        );
      }
      if (!reaches(peer.node, node)) continue;
      for (const { command } of peerBins) commands.add(command);
    }
    if (!commands.size) continue;

    const binDirectory = join(node.directory, ".bin");
    const binStat = lstatSync(binDirectory, { throwIfNoEntry: false });
    if (binStat && !binStat.isDirectory()) {
      throw new Error(`${binDirectory}: expected a directory, refusing to follow or replace it`);
    }
    const candidates = new Map();
    // Own and ordinary dependency bins can collide with a peer's bin too. Include
    // them as evidence, never as additional repair targets or a precedence policy.
    for (const pkg of node.packages) {
      for (const { command, target } of bins(pkg)) {
        if (!commands.has(command)) continue;
        if (!candidates.has(command)) candidates.set(command, new Map());
        candidates.get(command).set(relative(binDirectory, target), pkg.name);
      }
    }
    for (const command of [...commands].sort()) {
      const link = join(binDirectory, command);
      const choices = candidates.get(command);
      if (choices.size !== 1) {
        throw new Error(
          `${link}: conflicting bin candidates: ${[...choices].map(([target, name]) => `${name} -> ${target}`).join(", ")}`
        );
      }
      const target = choices.keys().next().value;
      const absoluteTarget = resolve(binDirectory, target);
      if (!statSync(absoluteTarget).isFile()) {
        throw new Error(`${link}: declared bin target ${absoluteTarget} is not a file`);
      }
      const existing = lstatSync(link, { throwIfNoEntry: false });
      if (existing) {
        if (!existing.isSymbolicLink() || realpathSync(link) !== realpathSync(absoluteTarget)) {
          const actual = existing.isSymbolicLink()
            ? ` -> ${readlinkSync(link)}`
            : " (not a symlink)";
          throw new Error(
            `${link}${actual}: conflicts with declared bin target ${target}; refusing to replace it`
          );
        }
      } else {
        additions.push({ binDirectory, link, target });
      }
    }
  }
  for (const { binDirectory, link, target } of additions) {
    mkdirSync(binDirectory, { recursive: true });
    symlinkSync(target, link);
    console.error(`finalize-peer-bins: added ${relative(root, link)} -> ${target}`);
  }
  console.error(`finalize-peer-bins: added ${additions.length} missing cyclic peer bin link(s)`);
}

try {
  if (process.argv.length !== 3) throw new Error("usage: bun finalize-peer-bins.mjs INSTALL_ROOT");
  finalize(resolve(process.argv[2]));
} catch (error) {
  console.error(`finalize-peer-bins: ${error.message}`);
  process.exitCode = 1;
}
