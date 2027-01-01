import { existsSync, readdirSync, readFileSync } from "node:fs";
import { join, relative } from "node:path";
import ts from "typescript";

const packages = new Set([
  "envoy-client",
  "pi-envoy",
  "pi-legion",
  "claude-envoy",
  "cipher-client",
  "pi-shared",
  "contracts",
  "design",
  "proof-editor",
]);
const production = new Set(["src", "extensions", "bin", "hooks", "preload", "codex"]);
const excluded = new Set([
  "__tests__",
  "test",
  "tests",
  "fixtures",
  "testdata",
  "node_modules",
  "dist",
]);
const webApp = ["packages", "dispatch", "web", "src"];

function below(parts: string[]): string[] | undefined {
  const [workspace, pkg, entry, ...rest] = parts;
  if (workspace === "packages" && packages.has(pkg) && production.has(entry)) return rest;
  if (webApp.every((part, index) => parts[index] === part)) return parts.slice(webApp.length);
  if (workspace === "plugins" && pkg !== undefined && entry === "src") return rest;
  return undefined;
}

export function inScope(file: string): boolean {
  const parts = below(file.split("/"));
  return (
    parts !== undefined &&
    !parts.some((part) => excluded.has(part)) &&
    /\.[cm]?tsx?$/.test(file) &&
    !/\.(?:test|spec|e2e|d)\.[cm]?tsx?$/.test(file)
  );
}

export const checks: ts.CompilerOptions = { strict: true };

export interface Setup {
  options: ts.CompilerOptions;
  host: ts.CompilerHost;
  resolved: Map<string, Map<string, string>>;
}

export function compilerSetup(root: string, dependencies: string): Setup {
  const paths: Record<string, string[]> = {};
  const installVersions: Record<string, string> = {};
  const workspaces = ["packages", "plugins"].filter((dir) => existsSync(join(root, dir)));
  for (const dir of workspaces.flatMap((workspace) =>
    readdirSync(join(root, workspace), { withFileTypes: true }).map((entry) =>
      Object.assign(entry, { workspace })
    )
  )) {
    if (!dir.isDirectory()) continue;
    const pkg = join(root, dir.workspace, dir.name);
    const manifest = join(pkg, "package.json");
    if (!existsSync(manifest)) continue;
    const data = JSON.parse(readFileSync(manifest, "utf8"));
    if (typeof data.name !== "string") continue;
    const target = data.types ?? data.module ?? data.main;
    if (typeof target === "string") paths[data.name] = [join(pkg, target)];
    const exports = typeof data.exports === "string" ? { ".": data.exports } : (data.exports ?? {});
    for (const [key, entry] of Object.entries(exports)) {
      const target =
        typeof entry === "string" ? entry : (entry as { types?: string } | null)?.types;
      if (typeof target === "string") {
        paths[key === "." ? data.name : data.name + key.slice(1)] = [join(pkg, target)];
      }
    }
    if (dir.workspace !== "packages" || !packages.has(dir.name)) continue;
    Object.assign(installVersions, data.devDependencies, data.dependencies);
  }
  const options: ts.CompilerOptions = {
    target: ts.ScriptTarget.ES2024,
    module: ts.ModuleKind.Preserve,
    moduleResolution: ts.ModuleResolutionKind.Bundler,
    paths,
    typeRoots: [join(dependencies, "@types")],
    types: ["bun"],
    allowImportingTsExtensions: true,
    resolveJsonModule: true,
    jsx: ts.JsxEmit.Preserve,
    noEmit: true,
    skipLibCheck: true,
    ...checks,
  };
  const host = ts.createCompilerHost(options);
  const resolve = ts.createModuleResolutionCache(root, host.getCanonicalFileName, options);
  const offlineDeclarations = new Map<string, ts.ResolvedModuleFull | undefined>();
  const store = join(dependencies, ".bun");
  const installed = existsSync(store) ? readdirSync(store) : [];
  const resolved = new Map<string, Map<string, string>>();
  const resolveOne = (
    specifier: string,
    containingFile: string
  ): ts.ResolvedModuleWithFailedLookupLocations => {
    const fromSource = ts.resolveModuleName(specifier, containingFile, options, host, resolve);
    if (fromSource.resolvedModule || specifier.startsWith(".") || specifier.startsWith("@legion/"))
      return fromSource;
    if (!offlineDeclarations.has(specifier)) {
      const name = specifier
        .split("/")
        .slice(0, specifier.startsWith("@") ? 2 : 1)
        .join("/");
      const prefix = name.replace("/", "+") + "@";
      const wanted = prefix + installVersions[name];
      const dirs = installed.filter((entry) => entry.startsWith(prefix));
      const pinned = dirs.find((entry) => entry === wanted || entry.startsWith(wanted + "+"));
      const cached = pinned ?? (dirs.length === 1 ? dirs[0] : undefined);
      const anchor =
        cached === undefined ? join(dependencies, "_source.ts") : join(store, cached, "_source.ts");
      offlineDeclarations.set(
        specifier,
        ts.resolveModuleName(specifier, anchor, options, host, resolve).resolvedModule
      );
    }
    return { resolvedModule: offlineDeclarations.get(specifier) };
  };
  host.resolveModuleNameLiterals = (literals, containingFile) =>
    literals.map(({ text: specifier }) => {
      const result = resolveOne(specifier, containingFile);
      const file = result.resolvedModule?.resolvedFileName;
      if (file) {
        const from = resolved.get(containingFile) ?? new Map<string, string>();
        from.set(specifier, file);
        resolved.set(containingFile, from);
      }
      return result;
    });
  return { options, host, resolved };
}

export function rowRoots(root: string): string[] {
  const rootNames: string[] = [];
  const plugins = existsSync(join(root, "plugins"))
    ? readdirSync(join(root, "plugins")).map((name) => join(root, "plugins", name))
    : [];
  for (const dir of [
    ...[...packages].map((pkg) => join(root, "packages", pkg)),
    join(root, ...webApp),
    ...plugins,
  ]) {
    if (!existsSync(dir)) continue;
    for (const file of ts.sys.readDirectory(dir, [".ts", ".tsx", ".mts", ".cts"])) {
      if (inScope(relative(root, file))) rootNames.push(file);
    }
  }
  if (rootNames.length === 0) throw new Error(`No plugin sources in ${root}`);
  return rootNames.sort();
}

export function loadProject(root: string, dependencies: string): ts.Program {
  const { options, host } = compilerSetup(root, dependencies);
  return ts.createProgram(rowRoots(root), options, host);
}
