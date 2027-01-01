import { existsSync, readdirSync, readFileSync } from "node:fs";
import { join, posix, relative } from "node:path";
import ts from "typescript";
import type { Row } from "./analyze";
import { type OverReach, type Pruned, placeFunctions, workerFile } from "./reach";

export type StartedBy = "code" | "person" | "release";
export interface Cite {
  file: string;
  line: number;
  why: string;
}
export interface Start extends Cite {
  started_by: StartedBy;
}
export interface Production {
  started_by: StartedBy;
  why: string;
  file: string;
  line: number;
  also?: Start[];
}
export interface PlacedProgram {
  id: string;
  name: string;
  kind: "ts-entry";
  entry: { file: string; line: number; symbol: string };
  outputs: string[];
  production: Production | null;
  built: Cite[];
}
export interface Entry {
  file: string;
  name: string;
  outputs: string[];
  built: Cite[];
  starts: Start[];
  calls?: "default" | "all";
}
export interface HtmlScript {
  src: string;
  type?: string;
  line: number;
}
export type HtmlScripts = (text: string) => HtmlScript[];
export interface Unresolved {
  file: string;
  line: number;
  what: string;
  why: string;
}
export interface Placement {
  programs: PlacedProgram[];
  by_file: Record<string, string[]>;
  by_function: Record<string, string[]>;
  over_reach: OverReach[];
  pruned: Record<string, Record<string, Pruned>>;
  not_production: { name: string; id: string; why: string }[];
  not_reached: string[];
  unresolved: Unresolved[];
  counts: {
    programs: number;
    production: number;
    files: number;
    placed: number;
    not_reached: number;
    functions: number;
    functions_placed: number;
    function_key_collisions: number;
    over_reach: number;
  };
}

export const programId = (file: string) => `prog:ts:${file}`;
const rank: Record<StartedBy, number> = { code: 0, person: 1, release: 2 };
const skipped = new Set([
  "node_modules",
  "dist",
  "test",
  "tests",
  "__tests__",
  "fixtures",
  "testdata",
  ".git",
]);

class Json {
  readonly source: ts.JsonSourceFile;
  constructor(
    readonly file: string,
    text: string
  ) {
    this.source = ts.parseJsonText(file, text);
  }
  static read(root: string, file: string): Json | undefined {
    const path = join(root, file);
    return existsSync(path) ? new Json(file, readFileSync(path, "utf8")) : undefined;
  }
  get top(): ts.Expression | undefined {
    return this.source.statements[0]?.expression;
  }
  line(node: ts.Node): number {
    return this.source.getLineAndCharacterOfPosition(node.getStart(this.source)).line + 1;
  }
}

function unwrap(node: ts.Expression | undefined): ts.Expression | undefined {
  while (
    node &&
    (ts.isAsExpression(node) ||
      ts.isSatisfiesExpression(node) ||
      ts.isParenthesizedExpression(node))
  ) {
    node = node.expression;
  }
  return node;
}
function members(node: ts.Node | undefined): [string, ts.Expression][] {
  const object = node && unwrap(node as ts.Expression);
  if (!object || !ts.isObjectLiteralExpression(object)) return [];
  return object.properties.flatMap((property): [string, ts.Expression][] =>
    ts.isPropertyAssignment(property) &&
    (ts.isStringLiteral(property.name) || ts.isIdentifier(property.name))
      ? [[property.name.text, property.initializer]]
      : []
  );
}
const member = (node: ts.Node | undefined, name: string) =>
  members(node).find(([key]) => key === name)?.[1];
function texts(node: ts.Node | undefined): ts.StringLiteral[] {
  const array = node && unwrap(node as ts.Expression);
  return array && ts.isArrayLiteralExpression(array)
    ? array.elements.filter(ts.isStringLiteral)
    : [];
}
const text = (node: ts.Node | undefined) =>
  node && ts.isStringLiteral(node) ? node.text : undefined;
const sourceLine = (source: ts.SourceFile, node: ts.Node) =>
  source.getLineAndCharacterOfPosition(node.getStart(source)).line + 1;

export function shellWords(command: string): string[] {
  const words: string[] = [];
  let word = "";
  let started = false;
  let quote: string | undefined;
  const end = () => {
    if (started) words.push(word);
    word = "";
    started = false;
  };
  for (let i = 0; i < command.length; i++) {
    const c = command[i];
    if (quote === "'") {
      if (c === "'") quote = undefined;
      else word += c;
      continue;
    }
    if (quote === '"') {
      if (c === '"') quote = undefined;
      else if (c === "\\" && '"\\$`'.includes(command[i + 1] ?? "")) word += command[++i];
      else word += c;
      continue;
    }
    if (c === "'" || c === '"') {
      quote = c;
      started = true;
      continue;
    }
    if (c === "\\" && i + 1 < command.length) {
      word += command[++i];
      started = true;
      continue;
    }
    if (/\s/.test(c)) {
      end();
      continue;
    }
    if (";&|".includes(c)) {
      end();
      const operator = command[i + 1] === c && c !== ";" ? c + command[++i] : c;
      words.push(operator);
      continue;
    }
    word += c;
    started = true;
  }
  end();
  return words;
}
const operators = new Set([";", "&", "&&", "|", "||"]);
const stem = (file: string) => posix.basename(file).replace(/\.[cm]?[jt]sx?$/, "");
const pluginRelative = (word: string) =>
  posix.normalize(word.replace(/^\$\{[A-Z_]*PLUGIN_ROOT\}\//, ""));

function workspacePackages(root: string): string[] {
  const out: string[] = [];
  for (const workspace of ["packages", "plugins"]) {
    const dir = join(root, workspace);
    if (!existsSync(dir)) continue;
    for (const entry of readdirSync(dir, { withFileTypes: true })) {
      if (entry.isDirectory() && existsSync(join(dir, entry.name, "package.json")))
        out.push(`${workspace}/${entry.name}`);
    }
  }
  return out.sort();
}

function pluginManifests(root: string, pkg: string, depth = 3): string[] {
  const out: string[] = [];
  const walk = (dir: string, left: number) => {
    for (const entry of readdirSync(join(root, dir), { withFileTypes: true })) {
      const path = `${dir}/${entry.name}`;
      if (entry.isDirectory()) {
        if (left > 0 && !skipped.has(entry.name)) walk(path, left - 1);
      } else if (
        entry.name === ".mcp.json" ||
        entry.name === "package.json" ||
        (entry.name === "hooks.json" && posix.basename(dir) === "hooks") ||
        (entry.name === "plugin.json" &&
          [".codex-plugin", ".claude-plugin"].includes(posix.basename(dir)))
      ) {
        out.push(path);
      }
    }
  };
  walk(pkg, depth);
  return out.sort();
}

interface Built {
  entry: string;
  output: string;
  cite: Cite;
}

function bundleBuilds(root: string, pkg: string): Built[] {
  const script = `${pkg}/scripts/build.ts`;
  if (!existsSync(join(root, script))) return [];
  const source = ts.createSourceFile(
    script,
    readFileSync(join(root, script), "utf8"),
    ts.ScriptTarget.Latest,
    true
  );
  const functions = new Map<string, ts.FunctionDeclaration>();
  const objects = new Map<string, ts.Expression>();
  const calls: ts.CallExpression[] = [];
  const visit = (node: ts.Node) => {
    if (ts.isFunctionDeclaration(node) && node.name) functions.set(node.name.text, node);
    if (ts.isVariableDeclaration(node) && ts.isIdentifier(node.name) && node.initializer)
      objects.set(node.name.text, node.initializer);
    if (ts.isCallExpression(node)) calls.push(node);
    ts.forEachChild(node, visit);
  };
  visit(source);
  const within = (call: ts.CallExpression) => {
    for (let node: ts.Node | undefined = call.parent; node; node = node.parent) {
      if (ts.isFunctionDeclaration(node) && node.name) return node.name.text;
    }
  };
  const callee = (call: ts.CallExpression) =>
    ts.isIdentifier(call.expression) ? call.expression.text : undefined;
  const bundlers = new Set<string>();
  for (const call of calls) {
    const expression = call.expression;
    if (
      ts.isPropertyAccessExpression(expression) &&
      ts.isIdentifier(expression.expression) &&
      expression.expression.text === "Bun" &&
      expression.name.text === "build"
    ) {
      const name = within(call);
      if (name) bundlers.add(name);
    }
  }
  for (let grew = true; grew; ) {
    grew = false;
    for (const call of calls) {
      const name = within(call);
      const target = callee(call);
      if (name && target && bundlers.has(target) && !bundlers.has(name)) {
        bundlers.add(name);
        grew = true;
      }
    }
  }
  const out: Built[] = [];
  for (const call of calls) {
    const name = callee(call);
    if (!name || !bundlers.has(name)) continue;
    const folder = unwrap(call.arguments[0]);
    if (
      !folder ||
      !ts.isCallExpression(folder) ||
      !ts.isIdentifier(folder.expression) ||
      folder.expression.text !== "join"
    )
      continue;
    const dir = text(folder.arguments.at(-1));
    if (dir === undefined) continue;
    let list: ts.StringLiteral[] = texts(call.arguments[1]);
    if (call.arguments.length < 2) {
      const fallback = unwrap(functions.get(name)?.parameters[1]?.initializer);
      if (
        fallback &&
        ts.isCallExpression(fallback) &&
        ts.isPropertyAccessExpression(fallback.expression) &&
        ts.isIdentifier(fallback.expression.expression) &&
        fallback.expression.expression.text === "Object" &&
        fallback.expression.name.text === "values" &&
        fallback.arguments[0] &&
        ts.isIdentifier(fallback.arguments[0])
      ) {
        list = members(objects.get(fallback.arguments[0].text))
          .map(([, value]) => value)
          .filter(ts.isStringLiteral);
      }
    }
    for (const literal of list) {
      const output = posix.join(dir, `${stem(literal.text)}.js`);
      out.push({
        entry: posix.normalize(posix.join(pkg, literal.text)),
        output,
        cite: {
          file: script,
          line: sourceLine(source, literal),
          why: `${script} bundles it into ${output}`,
        },
      });
    }
  }
  return out;
}

function scriptBuilds(manifest: Json, pkg: string): Built[] {
  const out: Built[] = [];
  for (const [name, value] of members(member(manifest.top, "scripts"))) {
    const command = text(value);
    if (command === undefined) continue;
    const words = shellWords(command);
    for (let i = 0; i + 1 < words.length; i++) {
      if (words[i] !== "bun" || words[i + 1] !== "build") continue;
      const entries: string[] = [];
      let outdir: string | undefined;
      let outfile: string | undefined;
      for (let j = i + 2; j < words.length && !operators.has(words[j]); j++) {
        const word = words[j];
        if (word === "--outdir" || word === "--outfile") {
          word === "--outdir" ? (outdir = words[++j]) : (outfile = words[++j]);
          continue;
        }
        if (word.startsWith("--outdir=")) outdir = word.slice(9);
        else if (word.startsWith("--outfile=")) outfile = word.slice(10);
        else if (word.startsWith("-")) {
          if (["--target", "--format", "--external", "--sourcemap"].includes(word)) j++;
        } else if (/\.[cm]?tsx?$/.test(word)) entries.push(word);
      }
      for (const entry of entries) {
        const output =
          outfile && entries.length === 1
            ? posix.normalize(outfile)
            : outdir
              ? posix.join(outdir, `${stem(entry)}.js`)
              : undefined;
        if (!output) continue;
        out.push({
          entry: posix.normalize(posix.join(pkg, entry)),
          output,
          cite: {
            file: manifest.file,
            line: manifest.line(value),
            why: `${manifest.file} script "${name}" bundles it into ${output}`,
          },
        });
      }
    }
  }
  return out;
}

class Entries {
  readonly map = new Map<string, Entry>();
  constructor(readonly root: string) {}
  add(file: string, name: string): Entry | undefined {
    if (!existsSync(join(this.root, file))) return undefined;
    let entry = this.map.get(file);
    if (!entry) this.map.set(file, (entry = { file, name, outputs: [], built: [], starts: [] }));
    return entry;
  }
}

export function findEntries(
  root: string,
  htmlScripts: HtmlScripts,
  unresolved: Unresolved[] = []
): Entry[] {
  const entries = new Entries(root);
  for (const pkg of workspacePackages(root)) {
    const manifest = Json.read(root, `${pkg}/package.json`)!;
    const pkgName = text(member(manifest.top, "name")) ?? pkg;
    for (const literal of texts(member(member(manifest.top, "omp"), "extensions"))) {
      const entry = entries.add(
        posix.normalize(posix.join(pkg, literal.text)),
        `${pkgName} Oh My Pi extension`
      );
      if (entry) entry.calls = "default";
      entry?.starts.push({
        started_by: "code",
        file: manifest.file,
        line: manifest.line(literal),
        why: `Oh My Pi loads the extensions that omp.extensions of ${pkgName} lists`,
      });
    }
    const builds = [
      ...bundleBuilds(root, pkg).map((built) => ({ built, makes: true })),
      ...scriptBuilds(manifest, pkg).map((built) => ({ built, makes: false })),
    ];
    const outputs = new Map<string, Built>();
    for (const { built, makes } of builds) {
      const entry = makes
        ? entries.add(built.entry, `${pkgName} bundle ${built.output}`)
        : entries.map.get(built.entry);
      if (!entry) continue;
      outputs.set(built.output, built);
      if (!entry.outputs.includes(built.output)) entry.outputs.push(built.output);
      if (
        !entry.built.some((cite) => cite.file === built.cite.file && cite.line === built.cite.line)
      )
        entry.built.push(built.cite);
    }
    for (const file of pluginManifests(root, pkg)) {
      const json = Json.read(root, file)!;
      const host = file.split("/").some((part) => part === "codex" || part === ".codex-plugin")
        ? "Codex"
        : "Claude Code";
      const startsWith = (words: { word: string; node: ts.Node }[], what: string) => {
        for (const { word, node } of words) {
          const built = outputs.get(pluginRelative(word));
          if (!built) continue;
          entries.map.get(built.entry)?.starts.push({
            started_by: "code",
            file,
            line: json.line(node),
            why: `${host} starts ${what}: ${words.map((w) => w.word).join(" ")}`,
          });
        }
      };
      const command = (object: ts.Expression) => {
        const words: { word: string; node: ts.Node }[] = [];
        const run = member(object, "command");
        if (run && text(run) !== undefined)
          for (const word of shellWords(text(run)!)) words.push({ word, node: run });
        for (const arg of texts(member(object, "args"))) words.push({ word: arg.text, node: arg });
        return words;
      };
      for (const [server, object] of members(member(json.top, "mcpServers"))) {
        startsWith(command(object), `the MCP server "${server}" that ${file} names`);
      }
      for (const [event, list] of members(member(json.top, "hooks"))) {
        const groups = unwrap(list);
        if (!groups || !ts.isArrayLiteralExpression(groups)) continue;
        for (const group of groups.elements) {
          const hooks = unwrap(member(group, "hooks"));
          if (!hooks || !ts.isArrayLiteralExpression(hooks)) continue;
          for (const hook of hooks.elements)
            startsWith(command(hook), `the ${event} hook in ${file}`);
        }
      }
      if (posix.basename(file) === "hooks.json") {
        for (const literal of texts(member(json.top, "modules"))) {
          const entry = entries.add(
            posix.normalize(posix.join(posix.dirname(file), literal.text)),
            `${pkgName} hook module ${literal.text}`
          );
          if (entry) entry.calls = "all";
          entry?.starts.push({
            started_by: "code",
            file,
            line: json.line(literal),
            why: `${host} loads the hook modules that ${file} lists`,
          });
        }
      }
      const named: { name: string; node: ts.Node; via: string }[] = [];
      if (posix.basename(file) === "package.json") {
        for (const [name, value] of members(member(json.top, "bin")))
          named.push({ name, node: value, via: "bin" });
        for (const literal of texts(member(member(json.top, "omp"), "bin"))) {
          const dir = join(root, posix.dirname(file), literal.text);
          if (!existsSync(dir)) continue;
          for (const name of readdirSync(dir)) named.push({ name, node: literal, via: "omp.bin" });
        }
      }
      for (const { name, node, via } of named) {
        for (const built of outputs.values()) {
          if (posix.basename(built.output) !== `${name}.js`) continue;
          const entry = entries.map.get(built.entry)!;
          entry.name = `${name} command`;
          entry.starts.push({
            started_by: "person",
            file,
            line: json.line(node),
            why: `a person or agent runs the ${name} command that ${via} of ${file} names; ${built.cite.why}`,
          });
        }
      }
    }
    for (const [script, value] of members(member(manifest.top, "scripts"))) {
      const words = shellWords(text(value) ?? "");
      const at = words.findIndex(
        (word, i) => posix.basename(word) === "vite" && words[i + 1] === "build"
      );
      if (at < 0) continue;
      let config: string | undefined;
      for (let j = at + 2; j < words.length && !operators.has(words[j]); j++) {
        if (words[j] === "--config" || words[j] === "-c") config = words[j + 1];
        else if (words[j].startsWith("--config=")) config = words[j].slice(9);
      }
      const configFile = posix.normalize(posix.join(pkg, config ?? "vite.config.ts"));
      if (!existsSync(join(root, configFile))) continue;
      const source = ts.createSourceFile(
        configFile,
        readFileSync(join(root, configFile), "utf8"),
        ts.ScriptTarget.Latest,
        true
      );
      let options: ts.Expression | undefined;
      for (const statement of source.statements) {
        if (!ts.isExportAssignment(statement)) continue;
        const value = unwrap(statement.expression);
        options = value && ts.isCallExpression(value) ? value.arguments[0] : value;
      }
      if (!options) continue;
      if (member(member(member(options, "build"), "rollupOptions"), "input")) {
        unresolved.push({
          file: configFile,
          line: sourceLine(source, options),
          what: "Vite build input",
          why: "build.rollupOptions.input is set; only the default index.html input is read",
        });
        continue;
      }
      const viteRoot = posix.normalize(posix.join(pkg, text(member(options, "root")) ?? "."));
      const html = posix.join(viteRoot, "index.html");
      if (!existsSync(join(root, html))) continue;
      for (const tag of htmlScripts(readFileSync(join(root, html), "utf8"))) {
        if (tag.type !== "module" || !tag.src.startsWith("/")) continue;
        const entry = entries.add(
          posix.normalize(posix.join(viteRoot, tag.src.slice(1))),
          `${pkgName} web app (${html})`
        );
        entry?.starts.push({
          started_by: "person",
          file: html,
          line: tag.line,
          why: `a browser loads the module script of ${html}, which ${manifest.file} script "${script}" builds with Vite`,
        });
        entry?.built.push({
          file: manifest.file,
          line: manifest.line(value),
          why: `${manifest.file} script "${script}" builds it with ${configFile}`,
        });
      }
    }
  }
  return [...entries.map.values()].sort((a, b) => a.file.localeCompare(b.file));
}

export function workerTargets(source: ts.SourceFile): { file: string; node: ts.Node }[] {
  const out: { file: string; node: ts.Node }[] = [];
  const visit = (node: ts.Node) => {
    const file = workerFile(node, source.fileName);
    if (file) out.push({ file, node });
    ts.forEachChild(node, visit);
  };
  visit(source);
  return out;
}

export function placementProgram(
  rootNames: readonly string[],
  options: ts.CompilerOptions,
  host: ts.CompilerHost,
  root: string
): ts.Program {
  let program = ts.createProgram([...rootNames].sort(), options, host);
  for (let round = 0; round < 5; round++) {
    const missing = new Set(
      program
        .getSourceFiles()
        .filter(
          (source) =>
            !relative(root, source.fileName).startsWith("..") &&
            !source.fileName.includes("/node_modules/")
        )
        .flatMap(workerTargets)
        .map((target) => target.file)
        .filter((file) => existsSync(file) && !program.getSourceFile(file))
    );
    if (!missing.size) break;
    program = ts.createProgram([...program.getRootFileNames(), ...missing], options, host, program);
  }
  return program;
}

function typePosition(node: ts.Node): boolean {
  for (let child = node, parent = node.parent; parent; child = parent, parent = parent.parent) {
    if (ts.isExpressionWithTypeArguments(parent)) {
      const clause = parent.parent;
      return !(
        ts.isHeritageClause(clause) &&
        clause.token === ts.SyntaxKind.ExtendsKeyword &&
        (ts.isClassDeclaration(clause.parent) || ts.isClassExpression(clause.parent))
      );
    }
    if (
      ts.isTypeNode(parent) ||
      ts.isTypeAliasDeclaration(parent) ||
      ts.isInterfaceDeclaration(parent)
    )
      return true;
    void child;
  }
  return false;
}

export interface ModuleGraph {
  repoFile(file: string): string | undefined;
  edges(source: ts.SourceFile, live: boolean): { files: Set<string>; live: Set<string> };
}

export function moduleGraph(
  program: ts.Program,
  root: string,
  resolved: ReadonlyMap<string, ReadonlyMap<string, string>>,
  unresolved: Unresolved[] = []
): ModuleGraph {
  const checker = program.getTypeChecker();
  const repoFile = (file: string) => {
    const path = relative(root, file);
    return path.startsWith("..") ||
      path.split("/").includes("node_modules") ||
      /\.d\.[cm]?ts$/.test(path) ||
      path.endsWith(".json")
      ? undefined
      : path;
  };
  const identifiers = new Map<ts.SourceFile, Map<string, ts.Identifier[]>>();
  const named = (source: ts.SourceFile) => {
    let map = identifiers.get(source);
    if (map) return map;
    identifiers.set(source, (map = new Map()));
    const visit = (node: ts.Node) => {
      if (ts.isIdentifier(node)) {
        const list = map!.get(node.text);
        if (list) list.push(node);
        else map!.set(node.text, [node]);
      }
      ts.forEachChild(node, visit);
    };
    visit(source);
    return map;
  };
  const isValue = (symbol: ts.Symbol) => {
    const target = symbol.flags & ts.SymbolFlags.Alias ? checker.getAliasedSymbol(symbol) : symbol;
    return (
      (target.flags & (ts.SymbolFlags.Value | ts.SymbolFlags.ValueModule)) !== 0 ||
      target.flags === ts.SymbolFlags.None
    );
  };
  const usedAsValue = (source: ts.SourceFile, name: ts.Identifier) => {
    const symbol = checker.getSymbolAtLocation(name);
    if (!symbol) return true;
    if (!isValue(symbol)) return false;
    for (const id of named(source).get(name.text) ?? []) {
      if (id === name) continue;
      const parent = id.parent;
      const found =
        ts.isShorthandPropertyAssignment(parent) && parent.name === id
          ? checker.getShorthandAssignmentValueSymbol(parent)
          : ts.isExportSpecifier(parent)
            ? checker.getExportSpecifierLocalTargetSymbol(parent)
            : checker.getSymbolAtLocation(id);
      if (found === symbol && !typePosition(id)) return true;
    }
    return false;
  };
  const declarationFiles = (symbol: ts.Symbol | undefined): string[] => {
    if (!symbol) return [];
    const target = symbol.flags & ts.SymbolFlags.Alias ? checker.getAliasedSymbol(symbol) : symbol;
    return (target.declarations ?? []).map((declaration) => declaration.getSourceFile().fileName);
  };
  const exportFiles = (moduleFile: string | undefined): string[] => {
    const source = moduleFile ? program.getSourceFile(moduleFile) : undefined;
    const symbol = source && checker.getSymbolAtLocation(source);
    return symbol ? checker.getExportsOfModule(symbol).flatMap(declarationFiles) : [];
  };
  const memo = new Map<string, { files: Set<string>; live: Set<string> }>();
  const edges = (source: ts.SourceFile, live: boolean) => {
    const key = `${live}:${source.fileName}`;
    const known = memo.get(key);
    if (known) return known;
    const files = new Set<string>();
    const lives = new Set<string>();
    const moduleOf = (specifier: ts.Expression) => {
      if (!ts.isStringLiteralLike(specifier)) return undefined;
      const file = resolved.get(source.fileName)?.get(specifier.text);
      if (!file && (specifier.text.startsWith(".") || specifier.text.startsWith("@legion/"))) {
        unresolved.push({
          file: repoFile(source.fileName) ?? source.fileName,
          line: sourceLine(source, specifier),
          what: `import ${specifier.text}`,
          why: "the compiler did not resolve this module",
        });
      }
      return file;
    };
    for (const statement of source.statements) {
      if (ts.isImportDeclaration(statement)) {
        const clause = statement.importClause;
        const file = moduleOf(statement.moduleSpecifier);
        if (!clause) {
          if (file) files.add(file);
          continue;
        }
        if (clause.isTypeOnly) continue;
        const bindings: ts.Identifier[] = [];
        if (clause.name) bindings.push(clause.name);
        const namespace = clause.namedBindings && ts.isNamespaceImport(clause.namedBindings);
        if (clause.namedBindings) {
          if (ts.isNamespaceImport(clause.namedBindings)) bindings.push(clause.namedBindings.name);
          else
            for (const element of clause.namedBindings.elements)
              if (!element.isTypeOnly) bindings.push(element.name);
        }
        for (const binding of bindings) {
          if (!usedAsValue(source, binding)) continue;
          if (file) files.add(file);
          if (namespace) for (const target of exportFiles(file)) files.add(target);
          else
            for (const target of declarationFiles(checker.getSymbolAtLocation(binding)))
              files.add(target);
        }
      } else if (
        ts.isImportEqualsDeclaration(statement) &&
        !statement.isTypeOnly &&
        ts.isExternalModuleReference(statement.moduleReference)
      ) {
        const file = moduleOf(statement.moduleReference.expression);
        if (file && usedAsValue(source, statement.name)) files.add(file);
      } else if (
        live &&
        ts.isExportDeclaration(statement) &&
        statement.moduleSpecifier &&
        !statement.isTypeOnly
      ) {
        const file = moduleOf(statement.moduleSpecifier);
        if (file) files.add(file);
        const clause = statement.exportClause;
        if (!clause || ts.isNamespaceExport(clause))
          for (const target of exportFiles(file)) files.add(target);
        else
          for (const element of clause.elements) {
            if (!element.isTypeOnly)
              for (const target of declarationFiles(checker.getSymbolAtLocation(element.name)))
                files.add(target);
          }
      }
    }
    const visit = (node: ts.Node) => {
      if (
        ts.isCallExpression(node) &&
        node.expression.kind === ts.SyntaxKind.ImportKeyword &&
        node.arguments[0]
      ) {
        const file = moduleOf(node.arguments[0]);
        if (file) lives.add(file);
      }
      ts.forEachChild(node, visit);
    };
    visit(source);
    for (const { file } of workerTargets(source)) lives.add(file);
    const result = { files, live: lives };
    memo.set(key, result);
    return result;
  };
  return { repoFile, edges };
}

export function placeFiles(
  program: ts.Program,
  root: string,
  resolved: ReadonlyMap<string, ReadonlyMap<string, string>>,
  entries: readonly Entry[],
  unresolved: Unresolved[] = [],
  graph = moduleGraph(program, root, resolved, unresolved)
): Record<string, string[]> {
  const { repoFile, edges } = graph;
  const byFile: Record<string, string[]> = {};
  for (const source of program.getSourceFiles()) {
    const file = repoFile(source.fileName);
    if (file) byFile[file] = [];
  }
  for (const entry of entries) {
    const start = program.getSourceFile(join(root, entry.file));
    if (!start) continue;
    const id = programId(entry.file);
    const seen = new Map<string, boolean>();
    const queue: [ts.SourceFile, boolean][] = [[start, true]];
    while (queue.length) {
      const [source, live] = queue.shift()!;
      if (seen.get(source.fileName) === true || seen.get(source.fileName) === live) continue;
      seen.set(source.fileName, live);
      const file = repoFile(source.fileName);
      if (!file) continue;
      if (!byFile[file].includes(id)) byFile[file].push(id);
      const next = edges(source, live);
      for (const target of next.files) {
        const found = program.getSourceFile(target);
        if (found) queue.push([found, false]);
      }
      for (const target of next.live) {
        const found = program.getSourceFile(target);
        if (found) queue.push([found, true]);
      }
    }
  }
  for (const ids of Object.values(byFile)) ids.sort();
  return Object.fromEntries(Object.entries(byFile).sort(([a], [b]) => a.localeCompare(b)));
}

export function placement(
  program: ts.Program,
  root: string,
  resolved: ReadonlyMap<string, ReadonlyMap<string, string>>,
  entries: readonly Entry[],
  unresolved: Unresolved[] = []
): Placement {
  const graph = moduleGraph(program, root, resolved, unresolved);
  const byFile = placeFiles(program, root, resolved, entries, unresolved, graph);
  const { byFunction, overReach, collisions, pruned } = placeFunctions(
    program,
    root,
    resolved,
    entries,
    graph.edges,
    programId
  );
  const programs: PlacedProgram[] = entries.map((entry) => {
    const starts = [...entry.starts].sort(
      (a, b) =>
        rank[a.started_by] - rank[b.started_by] || a.file.localeCompare(b.file) || a.line - b.line
    );
    let production: Production | null = null;
    if (starts.length) {
      const [first, ...rest] = starts;
      production = {
        started_by: first.started_by,
        why: first.why,
        file: first.file,
        line: first.line,
      };
      if (rest.length) production.also = rest;
    }
    return {
      id: programId(entry.file),
      name: entry.name,
      kind: "ts-entry",
      entry: { file: entry.file, line: 1, symbol: "(module)" },
      outputs: entry.outputs,
      production,
      built: entry.built,
    };
  });
  const notProduction = programs
    .filter((p) => !p.production)
    .map((p) => ({
      name: p.id,
      id: p.id,
      why: p.built.length
        ? `built and shipped (${p.built.map((c) => `${c.file}:${c.line}`).join(", ")}); no start found`
        : "no start found",
    }));
  const notReached = Object.entries(byFile)
    .filter(([, ids]) => ids.length === 0)
    .map(([file]) => file);
  const seen = new Set<string>();
  const problems = unresolved.filter((u) => {
    const key = `${u.file}:${u.line}:${u.what}`;
    return !seen.has(key) && !!seen.add(key);
  });
  return {
    programs,
    by_file: byFile,
    by_function: byFunction,
    over_reach: overReach,
    pruned,
    not_production: notProduction,
    not_reached: notReached,
    unresolved: problems,
    counts: {
      programs: programs.length,
      production: programs.filter((p) => p.production).length,
      files: Object.keys(byFile).length,
      placed: Object.keys(byFile).length - notReached.length,
      not_reached: notReached.length,
      functions: Object.keys(byFunction).length,
      functions_placed: Object.values(byFunction).filter((ids) => ids.length).length,
      function_key_collisions: collisions,
      over_reach: overReach.length,
    },
  };
}

export async function parse5Scripts(
  dependencies: string
): Promise<{ scripts: HtmlScripts; version: string }> {
  const store = join(dependencies, ".bun");
  const dir = readdirSync(store)
    .filter((name) => name.startsWith("parse5@"))
    .sort()
    .at(-1);
  if (!dir) throw new Error(`no parse5 in ${store}`);
  const parse5 = await import(join(store, dir, "node_modules", "parse5", "dist", "index.js"));
  interface Node {
    nodeName: string;
    attrs?: { name: string; value: string }[];
    childNodes?: Node[];
    content?: Node;
    sourceCodeLocation?: { startLine: number };
  }
  const scripts: HtmlScripts = (html) => {
    const out: HtmlScript[] = [];
    const walk = (node: Node) => {
      if (node.nodeName === "script") {
        const attr = (name: string) => node.attrs?.find((a) => a.name === name)?.value;
        const src = attr("src");
        if (src !== undefined)
          out.push({ src, type: attr("type"), line: node.sourceCodeLocation?.startLine ?? 0 });
      }
      for (const child of node.childNodes ?? []) walk(child);
    };
    walk(parse5.parse(html, { sourceCodeLocationInfo: true }));
    return out;
  };
  return { scripts, version: dir.slice("parse5@".length) };
}

export function markedEnds(marks: Placement["pruned"], rows: readonly Row[]): Placement["pruned"] {
  const ends = new Map<string, Set<number>>();
  for (const row of rows) {
    for (const end of [...row.from, ...(Array.isArray(row.to) ? row.to : [])]) {
      const lines = ends.get(`${end.file}#${end.symbol}`) ?? new Set<number>();
      ends.set(`${end.file}#${end.symbol}`, lines.add(end.line));
    }
  }
  const out: Placement["pruned"] = {};
  for (const [key, byProgram] of Object.entries(marks)) {
    const lines = [...(ends.get(key) ?? [])].sort((a, b) => a - b);
    if (!lines.length) continue;
    for (const [program, mark] of Object.entries(byProgram)) {
      const { ranges, ...whole } = mark;
      if (!ranges) {
        (out[key] ??= {})[program] = whole;
        continue;
      }
      const inside = lines.filter((line) =>
        ranges.some((range) => range.start <= line && line <= range.end)
      );
      if (!inside.length) continue;
      const parts = new Map<
        string,
        { why: Omit<(typeof ranges)[number], "start" | "end">; lines: number[] }
      >();
      for (const line of inside) {
        const {
          start: _start,
          end: _end,
          ...why
        } = ranges.find((range) => range.start <= line && line <= range.end)!;
        const part = parts.get(why.settled_why) ?? { why, lines: [] };
        parts.set(why.settled_why, part);
        part.lines.push(line);
      }
      const [first, ...others] = parts.values();
      (out[key] ??= {})[program] = {
        ...first.why,
        lines: inside,
        ...(others.length
          ? {
              settled_why: [...parts.values()]
                .map((part) => `line ${part.lines.join(", ")}: ${part.why.settled_why}`)
                .join("; "),
            }
          : {}),
      };
    }
  }
  return out;
}
