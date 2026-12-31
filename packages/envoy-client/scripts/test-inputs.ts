import { copyFileSync, cpSync, mkdirSync, readFileSync } from "node:fs";
import { dirname, extname, posix } from "node:path";

interface Request {
  files: Record<string, string>;
  generated: string[];
  out: string;
  packagePath: string;
  reads: Record<string, string[]>;
  roots: string[];
}

const spec = process.argv[2];
if (spec === undefined) throw new Error("missing the Envoy client test input request");
const { files, generated, out, packagePath, reads, roots } = JSON.parse(
  readFileSync(spec, "utf8")
) as Request;
const transpiler = new Bun.Transpiler({ loader: "ts" });
const seen = new Set<string>();
const pending = [...roots];
mkdirSync(out, { recursive: true });

while (pending.length > 0) {
  const name = pending.pop();
  if (name === undefined || seen.has(name)) continue;
  seen.add(name);
  const file = files[name];
  if (file === undefined) throw new Error(`missing declared input ${name}`);
  const dest = posix.join(out, name);
  mkdirSync(dirname(dest), { recursive: true });
  copyFileSync(file, dest);
  pending.push(...(reads[name] ?? []));
  if (!name.startsWith(`${packagePath}/`) || !name.endsWith(".ts")) continue;
  for (const link of transpiler.scanImports(readFileSync(file, "utf8"))) {
    if (!link.path.startsWith("./") && !link.path.startsWith("../")) continue;
    const target = posix.join(dirname(name), link.path);
    if (!target.startsWith(`${packagePath}/`)) continue;
    const candidates = [target, `${target}.ts`, `${target}/index.ts`];
    if (extname(target) === ".js") candidates.push(`${target.slice(0, -3)}.ts`);
    const input = candidates.find((candidate) => Object.hasOwn(files, candidate));
    if (input === undefined) throw new Error(`${name} imports undeclared ${link.path}`);
    pending.push(input);
  }
}

for (const tree of generated) cpSync(tree, out, { recursive: true });
