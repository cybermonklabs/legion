import { readFileSync, writeFileSync } from "node:fs";
import { dirname, join, normalize } from "node:path";

const [out, ...declared] = process.argv.slice(2);
if (!out || declared.length === 0) throw new Error("usage: install-key.ts <out> <file>...");
const inputs = new Set(declared.map((path) => normalize(path)));

function read(path: string): Buffer {
  const name = normalize(path);
  if (!inputs.has(name))
    throw new Error(`install-key: ${name} is no declared input (//:bun_install_inputs)`);
  return readFileSync(name);
}

function sha256(path: string): string {
  return new Bun.CryptoHasher("sha256").update(read(path)).digest("hex");
}

const NOT_INSTALLED: Record<string, true> = {
  "//": true,
  author: true,
  bugs: true,
  contributors: true,
  cpu: true,
  description: true,
  engines: true,
  exports: true,
  files: true,
  funding: true,
  homepage: true,
  imports: true,
  keywords: true,
  legion: true,
  libc: true,
  license: true,
  main: true,
  module: true,
  omp: true,
  os: true,
  private: true,
  publishConfig: true,
  repository: true,
  scripts: true,
  sideEffects: true,
  type: true,
  types: true,
  version: true,
};

type Manifest = Record<string, unknown>;

function manifest(path: string): Manifest {
  return JSON.parse(read(path).toString("utf8")) as Manifest;
}

function installed(fields: Manifest): Manifest {
  return Object.fromEntries(
    Object.entries(fields).filter(([field]) => !Object.hasOwn(NOT_INSTALLED, field))
  );
}

function canonical(value: unknown): unknown {
  if (Array.isArray(value)) return value.map(canonical);
  if (value && typeof value === "object") {
    return Object.fromEntries(
      Object.keys(value as Manifest)
        .sort()
        .map((key) => [key, canonical((value as Manifest)[key])])
    );
  }
  return value;
}

const root = manifest("package.json");
const workspaces = Array.isArray(root.workspaces)
  ? (root.workspaces as string[])
  : ((root.workspaces as { packages?: string[] } | undefined)?.packages ?? []);
const manifests: Record<string, Manifest> = { "package.json": installed(root) };
const tarballs: Record<string, string> = {};
for (const workspace of workspaces) {
  const path = join(workspace, "package.json");
  const fields = manifest(path);
  manifests[path] = installed(fields);
  for (const field of ["dependencies", "devDependencies", "optionalDependencies"]) {
    for (const spec of Object.values((fields[field] as Record<string, string> | undefined) ?? {})) {
      if (typeof spec === "string" && spec.startsWith("file:")) {
        const tarball = normalize(join(dirname(path), spec.slice("file:".length)));
        tarballs[tarball] = sha256(tarball);
      }
    }
  }
}
const patches: Record<string, string> = {};
for (const patch of Object.values(
  (root.patchedDependencies as Record<string, string> | undefined) ?? {}
)) {
  patches[normalize(patch)] = sha256(patch);
}

const key = canonical({
  bun: read(".bun-version").toString("utf8").trim(),
  lock: sha256("bun.lock"),
  manifests,
  patches,
  tarballs,
});
writeFileSync(out, `${JSON.stringify(key, null, 1)}\n`);
