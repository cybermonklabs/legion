import { readFileSync } from "node:fs";
import { join } from "node:path";
import { packageRoot } from "./third-party-notices";

function names(manifest: Record<string, unknown>, field: string): string[] {
  const value = manifest[field];
  if (Array.isArray(value))
    return value.filter((entry): entry is string => typeof entry === "string");
  if (typeof value === "object" && value !== null) return Object.keys(value);
  return [];
}

export function bundledDependencyRoots(packageDir: string): string[] {
  const manifest = JSON.parse(readFileSync(join(packageDir, "package.json"), "utf8"));
  const found: string[] = [];
  const visit = (name: string, from: string): void => {
    const root = packageRoot(name, from);
    if (found.includes(root)) return;
    found.push(root);
    const own = JSON.parse(readFileSync(join(root, "package.json"), "utf8"));
    for (const dependency of [
      ...names(own, "dependencies"),
      ...names(own, "optionalDependencies"),
    ]) {
      visit(dependency, root);
    }
  };
  for (const name of [
    ...names(manifest, "bundledDependencies"),
    ...names(manifest, "bundleDependencies"),
  ]) {
    visit(name, packageDir);
  }
  return found;
}

if (import.meta.main) {
  const [packageDir, ...rest] = process.argv.slice(2);
  if (packageDir === undefined || rest.length > 0) {
    process.stderr.write("usage: bun scripts/bundled-dependencies.ts <package dir>\n");
    process.exit(2);
  }
  for (const root of bundledDependencyRoots(packageDir)) process.stdout.write(`${root}\0`);
}
