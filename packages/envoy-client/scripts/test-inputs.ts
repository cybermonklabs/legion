import { copyFileSync, cpSync, mkdirSync, readFileSync } from "node:fs";
import { dirname, extname, posix } from "node:path";

interface Request {
  files: Record<string, string>;
  generated: string[];
  out: string;
  packagePath: string;
  packages: Record<string, string>;
  reads: Record<string, string[]>;
  roots: string[];
}

const spec = process.argv[2];
if (spec === undefined) throw new Error("missing the Envoy client test input request");
const { files, generated, out, packagePath, packages, reads, roots } = JSON.parse(
  readFileSync(spec, "utf8")
) as Request;
const readers = new Map(
  Object.entries(reads).map(([reader, paths]) => [posix.normalize(reader), paths])
);
const directories = [packagePath, ...Object.values(packages)];
const transpiler = new Bun.Transpiler({ loader: "ts" });
const seen = new Set<string>();
const pending = [...roots];
mkdirSync(out, { recursive: true });
for (const tree of generated) cpSync(tree, out, { recursive: true });

function exported(name: string, specifier: string): string | undefined {
  const pkg = Object.keys(packages).find(
    (candidate) => specifier === candidate || specifier.startsWith(`${candidate}/`)
  );
  const directory = pkg === undefined ? undefined : packages[pkg];
  if (pkg === undefined || directory === undefined) return undefined;
  const manifest = `${directory}/package.json`;
  const file = files[manifest];
  if (file === undefined) throw new Error(`missing declared input ${manifest}`);
  const declared = JSON.parse(readFileSync(file, "utf8")) as {
    exports?: Record<string, string | { bun?: string }>;
  };
  const entry = declared.exports?.[`.${specifier.slice(pkg.length)}`];
  const target = typeof entry === "string" ? entry : entry?.bun;
  if (target === undefined)
    throw new Error(`${name} imports ${specifier}, which ${manifest} does not export to Bun`);
  pending.push(manifest);
  const settings = `${directory}/tsconfig.json`;
  if (Object.hasOwn(files, settings)) pending.push(settings);
  return posix.join(directory, target);
}

while (pending.length > 0) {
  const name = pending.pop();
  if (name === undefined || seen.has(name)) continue;
  seen.add(name);
  const file = files[name];
  if (file === undefined) throw new Error(`missing declared input ${name}`);
  const dest = posix.join(out, name);
  mkdirSync(dirname(dest), { recursive: true });
  copyFileSync(file, dest);
  pending.push(...(readers.get(name) ?? []));
  const directory = directories.find((candidate) => name.startsWith(`${candidate}/`));
  if (directory === undefined || !name.endsWith(".ts")) continue;
  for (const link of transpiler.scanImports(readFileSync(file, "utf8"))) {
    let target: string | undefined;
    if (link.path.startsWith("./") || link.path.startsWith("../")) {
      target = posix.join(dirname(name), link.path);
      if (!target.startsWith(`${directory}/`)) continue;
    } else {
      target = exported(name, link.path);
      if (target === undefined) continue;
    }
    const candidates = [target, `${target}.ts`, `${target}/index.ts`];
    if (extname(target) === ".js") candidates.push(`${target.slice(0, -3)}.ts`);
    const input = candidates.find((candidate) => Object.hasOwn(files, candidate));
    if (input === undefined) throw new Error(`${name} imports undeclared ${link.path}`);
    pending.push(input);
  }
}
