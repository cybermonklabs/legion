export type CensusFile = { readonly path: string; readonly text: string };

export type Item = { readonly file: string; readonly content: string };

export type Reading = { readonly file: string; readonly reading: string };

export type Population = "e2e";

export type Rule = {
  readonly id: string;
  readonly summary: string;
  readonly reads: readonly Population[];
  readonly find: (files: readonly CensusFile[]) => readonly Item[];
  readonly listing?: (files: readonly CensusFile[]) => readonly Reading[];
};

export function compareCodeUnit(a: string, b: string): number {
  return a < b ? -1 : a > b ? 1 : 0;
}

const codeExtensions = new Set(["ts", "tsx", "js", "jsx", "mjs", "cjs", "mts", "cts"]);

export function isCodeFile(path: string): boolean {
  const name = path.slice(path.lastIndexOf("/") + 1);
  const dot = name.lastIndexOf(".");
  return dot !== -1 && codeExtensions.has(name.slice(dot + 1).toLowerCase());
}
