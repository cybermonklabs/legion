// The key of the install a Bun test runs on: what bazel/bun/repositories.bzl's frozen install
// reads, less what it does not install from. A Bun test holds this key (//:bun_install_key) in
// place of the install's inputs, so a manifest edit that installs the same node_modules (a
// script, a version, a note) leaves every test's key as it was, and any edit an install reads
// changes it.
//
// bun install-key.ts <out> <file>...
//
// The files are the declared inputs (//:bun_install_inputs), paths from the root, which is the
// working directory. The key, canonical JSON, holds: the Bun version; bun.lock's SHA-256; of the
// root manifest and each workspace manifest it lists, the fields an install reads; the SHA-256 of
// each patch the root manifest's patchedDependencies names; and the SHA-256 of each file: tarball
// a workspace manifest installs. Reading a file no argument names fails, so the key rests on
// declared inputs alone.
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

/** The manifest fields an install reads (resolution, linking and bins); every other field, a
 *  script or a version or a note, leaves node_modules as it was. */
const INSTALL_FIELDS = [
  "bin",
  "catalog",
  "catalogs",
  "dependencies",
  "devDependencies",
  "name",
  "optionalDependencies",
  "overrides",
  "patchedDependencies",
  "peerDependencies",
  "peerDependenciesMeta",
  "resolutions",
  "trustedDependencies",
  "workspaces",
] as const;

type Manifest = Record<string, unknown>;

function manifest(path: string): Manifest {
  return JSON.parse(read(path).toString("utf8")) as Manifest;
}

function installed(fields: Manifest): Manifest {
  const kept: Manifest = {};
  for (const field of INSTALL_FIELDS) if (field in fields) kept[field] = fields[field];
  return kept;
}

/** Each value sorted by key, at every depth, so the key's bytes follow its content alone. */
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
