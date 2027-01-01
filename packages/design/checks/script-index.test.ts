import { afterAll, expect, test } from "bun:test";
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import ts from "typescript";

import { ScriptIndex, sharingHost } from "./script-index";

// The parses of files on disk are shared by the whole process, so every row writes files of its
// own under a directory made for this run.
const root = mkdtempSync(join(tmpdir(), "script-index-"));
afterAll(() => rmSync(root, { recursive: true, force: true }));

// The rows ask only how a file is parsed, so their programs read no default library.
const OPTIONS: ts.CompilerOptions = {
  jsx: ts.JsxEmit.ReactJSX,
  module: ts.ModuleKind.ESNext,
  moduleResolution: ts.ModuleResolutionKind.Bundler,
  noEmit: true,
  noLib: true,
  target: ts.ScriptTarget.ES2022,
  types: [],
};

function onDisk(name: string, text: string): string {
  const path = join(root, name);
  writeFileSync(path, text);
  return path;
}

function parse(path: string, options: ts.CompilerOptions): ts.SourceFile {
  const file = ts.createProgram([path], options, sharingHost(options)).getSourceFile(path);
  if (file === undefined) throw new Error(`${path} was not parsed`);
  return file;
}

test("programs with the same settings share one parse of an unchanged file on disk", () => {
  const path = onDisk("shared.ts", "export const shared = 1;\n");
  expect(parse(path, { ...OPTIONS })).toBe(parse(path, { ...OPTIONS }));
});

test("a program for another target parses a file on disk for its own target", () => {
  const path = onDisk("target.ts", "export const target = 1;\n");
  expect(parse(path, OPTIONS).languageVersion).toBe(ts.ScriptTarget.ES2022);
  expect(parse(path, { ...OPTIONS, target: ts.ScriptTarget.ES2015 }).languageVersion).toBe(
    ts.ScriptTarget.ES2015
  );
});

test("the JSX and module detection settings decide whether a JSX file on disk is a module", () => {
  const path = onDisk("view.tsx", "const view = <div />;\n");
  const preserve = { ...OPTIONS, jsx: ts.JsxEmit.Preserve };
  expect(ts.isExternalModule(parse(path, OPTIONS))).toBe(true);
  expect(ts.isExternalModule(parse(path, preserve))).toBe(false);
  expect(
    ts.isExternalModule(parse(path, { ...preserve, moduleDetection: ts.ModuleDetectionKind.Force }))
  ).toBe(true);
});

test("a file on disk is parsed in the module format of its package's type as it is now", () => {
  mkdirSync(join(root, "format"));
  const node = {
    ...OPTIONS,
    module: ts.ModuleKind.NodeNext,
    moduleResolution: ts.ModuleResolutionKind.NodeNext,
  };
  const path = onDisk("format/plain.ts", "export const plain = 1;\n");
  onDisk("format/package.json", '{ "type": "module" }\n');
  expect(parse(path, node).impliedNodeFormat).toBe(ts.ModuleKind.ESNext);
  onDisk("format/package.json", '{ "type": "commonjs" }\n');
  expect(parse(path, node).impliedNodeFormat).toBe(ts.ModuleKind.CommonJS);
});

test("a program reads a module on disk as it is now, not as an earlier program parsed it", () => {
  const scanned = {
    path: "main.ts",
    text: 'import { value } from "./value";\nexport const copy = value;\n',
  };
  const typeOfCopy = () => {
    const program = new ScriptIndex([scanned]).program(root);
    const statement = program.getSourceFile(join(root, scanned.path))?.statements[1];
    if (statement === undefined || !ts.isVariableStatement(statement)) return undefined;
    const [copy] = statement.declarationList.declarations;
    const checker = program.getTypeChecker();
    return copy === undefined
      ? undefined
      : checker.typeToString(checker.getTypeAtLocation(copy.name));
  };
  onDisk("value.ts", "export const value = 1;\n");
  expect(typeOfCopy()).toBe("1");
  onDisk("value.ts", 'export const value = "two";\n');
  expect(typeOfCopy()).toBe('"two"');
});

test("a program reads TypeScript's own default library, not a library package in node_modules", () => {
  const dir = join(root, "library");
  mkdirSync(join(dir, "node_modules/@typescript/lib-dom"), { recursive: true });
  onDisk("library/node_modules/@typescript/lib-dom/package.json", '{ "types": "index.d.ts" }\n');
  onDisk(
    "library/node_modules/@typescript/lib-dom/index.d.ts",
    "declare const document: { title: 42 };\n"
  );
  const scanned = { path: "title.ts", text: "export const title = document.title;\n" };
  const program = new ScriptIndex([scanned]).program(dir);
  const statement = program.getSourceFile(join(dir, scanned.path))?.statements[0];
  if (statement === undefined || !ts.isVariableStatement(statement))
    throw new Error("no statement");
  const [title] = statement.declarationList.declarations;
  if (title === undefined) throw new Error("no declaration");
  const checker = program.getTypeChecker();
  expect(checker.typeToString(checker.getTypeAtLocation(title.name))).toBe("string");
});
