const languages = {
  lean: "lean4",
  lean4: "lean4",
  c: "c",
  cpp: "cpp",
  "c++": "cpp",
  rust: "rust",
  rs: "rust",
  go: "go",
  python: "python",
  py: "python",
  typescript: "typescript",
  ts: "typescript",
  javascript: "javascript",
  js: "javascript",
  json: "json",
  yaml: "yaml",
  yml: "yaml",
  toml: "toml",
  bash: "bash",
  sh: "bash",
  shell: "bash",
  diff: "diff",
  patch: "diff",
  sql: "sql",
  markdown: "markdown",
  md: "markdown",
  coq: "coq",
} as const;

export type CodeLanguage = (typeof languages)[keyof typeof languages];

export function codeLanguage(info: unknown): CodeLanguage | undefined {
  if (typeof info !== "string") return undefined;
  const name = info.trim().toLowerCase().split(/\s+/, 1)[0];
  return Object.hasOwn(languages, name) ? languages[name as keyof typeof languages] : undefined;
}

/** The extensions whose language the highlighter names otherwise, by the language it reads them
 *  as; every other extension is read as itself (`codeLanguage`), and one it does not know draws
 *  the lines plain, as a code block of an unknown language draws. */
const EXTENSION_LANGUAGES: Readonly<Record<string, string>> = {
  cc: "cpp",
  cjs: "javascript",
  cxx: "cpp",
  h: "c",
  hh: "cpp",
  hpp: "cpp",
  jsx: "javascript",
  mjs: "javascript",
  mts: "typescript",
  tsx: "typescript",
  v: "coq",
};

/** The language a code block of the file at `path` is written in, for the highlighter, or "" for
 *  a file whose language it does not highlight. */
export function fileLanguage(path: string): string {
  const name = path.slice(path.lastIndexOf("/") + 1);
  const dot = name.lastIndexOf(".");
  if (dot <= 0) return "";
  const extension = name.slice(dot + 1).toLowerCase();
  const language = EXTENSION_LANGUAGES[extension] ?? extension;
  return codeLanguage(language) === undefined ? "" : language;
}
