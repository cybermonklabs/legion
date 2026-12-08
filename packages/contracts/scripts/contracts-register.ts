// The contracts register: one YAML file per generated contract under contracts/register/. The
// command (scripts/contracts.ts and its modules under scripts/contracts/) reads it through this
// module, and so does the stamp's freshness check (contracts-stamp.ts#assertContractsFresh). The
// command's tests also read the fixture register (FIXTURE_REGISTER) through it, which no command
// reads. It uses only node: modules, `yaml` and zod, so it runs under Node (Vite) as well as Bun.
//
// The schema here holds a file's shape: an unknown or misspelled key, a value of the wrong type
// (an empty value is YAML's null), a `compatibility` that is no known method, or a row of a list
// it cannot type fails the load, naming the file and each such field with the row that holds it.
// A field the register requires (owner, release, ...) may be left out here, and
// `bun run contracts:check` names each one left out.
import { existsSync, readdirSync, readFileSync, statSync } from "node:fs";
import { basename, isAbsolute, join } from "node:path";
import { parse } from "yaml";
import { z } from "zod";

export const REGISTER_DIR = "contracts/register";

/** The roots of the fixture register, which the command's tests read and `bun run contracts` and
 * `bun run contracts:check` never do. */
export const FIXTURE_ROOTS = [
  "packages/contracts/scripts/testdata/register",
  "packages/envoy/contracttest/testdata/register",
] as const;

/** The directories a register is read from, in order. */
export type RegisterDirs = readonly string[];

/** The register the command reads: contracts/register alone. */
export const PRODUCTION_REGISTER: RegisterDirs = [REGISTER_DIR];

/** The fixture register: the production register's entries, then each entry of the fixture
 * roots, read by the same reader and held by the same checks. */
export const FIXTURE_REGISTER: RegisterDirs = [REGISTER_DIR, ...FIXTURE_ROOTS];

/** The children that end a gen-go.ts step, the one approved way to write Go from TypeScript. */
export const GEN_GO_CHILDREN = ["envelope", "closed-sets", "events", "cli-actions-go"] as const;
export const GEN_GO_SCRIPT = "packages/contracts/scripts/gen-go.ts";
export const SCRIPT_GENERATORS = [GEN_GO_SCRIPT, "packages/contracts/scripts/gen-api.ts"] as const;

/** The script that writes an entry's reader module (its types, its Ajv checks and its index):
 * the step of each entry that lists `checks` or a `values` output runs it. */
export const READER_SCRIPT = "packages/contracts/scripts/gen-reader.ts";

/** Text that holds more than blanks. */
const text = z.string().trim().min(1, "an empty value: write what it names");

const child = z.strictObject({ child: z.string() });
const reason = z.strictObject({ none: z.string() });

/** An output, and where it is one, its `values` kind: JSON data a step emits, whose type is the
 * schema of the entry's document it names, and which the entry's reader module exports. */
const OutputSchema = z
  .strictObject({
    path: z.string(),
    kind: z
      .literal("values", { error: "an output's one kind is values: JSON data of one schema" })
      .optional(),
    schema: text.optional(),
    tracked: z.strictObject({ reason: z.string(), child: z.string() }).optional(),
    exception: child.optional(),
    multiple_sources: child.optional(),
    sources: z.array(z.string()).optional(),
  })
  .superRefine((output, context) => {
    if (output.kind === "values" && output.schema === undefined) {
      context.addIssue({
        code: "custom",
        path: ["schema"],
        message: "a values output names the schema of the entry's document its data is",
      });
    }
    if (output.kind === undefined && output.schema !== undefined) {
      context.addIssue({
        code: "custom",
        path: ["schema"],
        message: "only a values output names a schema: write kind: values",
      });
    }
  });

/** A generator, and for an npm one, `with`: the other packages its script runs, each pinned in
 * the same package.json. */
const GeneratorSchema = z.strictObject({
  kind: z.enum(["npm", "go-tool", "go-library", "script"]),
  package: z.string().optional(),
  with: z.array(text).optional(),
  module: z.string().optional(),
  script: z.string().optional(),
  pin: z.string().optional(),
});

const stepShape = {
  id: z.string(),
  generator: GeneratorSchema,
  run: z.string(),
  cwd: z.string().optional(),
  env: z.record(z.string(), z.string()).optional(),
  inputs: z.strictObject({
    paths: z.array(z.string()).optional(),
    ts_closure: z.string().optional(),
    go_closure: z.string().optional(),
  }),
  outputs: z.array(OutputSchema),
};

// A generator's `list` prints every output it can write, one repository-relative path per line,
// whatever the step selects with its arguments: `bun run contracts:check` reads it to find an
// output that no entry names. It runs where `run` runs. An emitter writes the one document its
// `run` names, so `contracts:check` finds what else it writes in its scratch directory alone.
const StepSchema = z.discriminatedUnion("kind", [
  z.strictObject({ ...stepShape, kind: z.literal("emitter"), list: z.string().optional() }),
  z.strictObject({ ...stepShape, kind: z.literal("generator"), list: z.string() }),
]);

const PlaceSchema = z.strictObject({
  path: z.string(),
  repository: z.string().optional(),
  releases: z.array(z.string()).optional(),
});

/** The ways a contract's compatibility is judged, beside `{none: <reason>}`. */
const COMPATIBILITY = ["oasdiff", "corpus", "cases", "replay"] as const;

/** The three parts of the report `bun run contracts:check` makes of each schema an entry's
 * readers read, each on unless the entry turns it off with a written reason. */
export const REPORT_PARTS = ["closed-objects", "closed-sets", "unbounded-integers"] as const;

/** A case table is `<owner package dir>/testdata/cases/<rule>.json`, and its reader a Go or
 * TypeScript test file, repository-relative. */
const CASE_TABLE = /^(?:[^/]+\/)*testdata\/cases\/[^/]+\.json$/;
const CASE_READER = /^(?:[^/]+\/)*[^/]+(?:_test\.go|\.test\.ts)$/;

/** A case table both languages' tests read, with each test file that reads it. */
const CaseTableSchema = z.strictObject({
  path: z
    .string()
    .regex(CASE_TABLE, "a case table is <owner package dir>/testdata/cases/<rule>.json"),
  readers: z
    .array(
      z
        .string()
        .regex(CASE_READER, "a case table's reader is a Go _test.go or a TypeScript .test.ts file")
    )
    .min(1, "a case table names each test file that reads it"),
});

/** Where the copy scan finds a declaration: its file, its name (`Type.Method` for a Go method)
 * and, where the file declares that name more than once, the trimmed text of its first line. */
const declaration = { path: text, symbol: text, at: text.optional() };

const EntrySchema = z
  .strictObject({
    id: z.string().optional(),
    family: z.string().optional(),
    owner: z.string().optional(),
    release: z.array(z.string()).optional(),
    baseline_path: z.union([z.string(), reason]).optional(),
    source: z
      .strictObject({ symbol: z.string().optional(), paths: z.array(z.string()).optional() })
      .optional(),
    /** The name of the root of the entry's JSON Schema documents where the root carries no
     * `title`: the copy scan reads it as one of the entry's schema names. */
    root_name: text.optional(),
    steps: z.array(StepSchema).default([]),
    writers: z.array(PlaceSchema).optional(),
    readers: z.array(PlaceSchema).optional(),
    compatibility: z.union([z.enum(COMPATIBILITY), reason]).optional(),
    pin: text
      .refine(
        (path) => !isAbsolute(path) && !path.split("/").includes("..") && !path.includes("\\"),
        "a pin names a repository-relative file"
      )
      .optional(),
    record: text.optional(),
    /** The schemas of the entry's document a TypeScript reader checks: as an answer, opened, and
     * as a request, as the document states it. */
    checks: z
      .strictObject({ answers: z.array(text).default([]), requests: z.array(text).default([]) })
      .optional(),
    /** Each report part the entry turns off, with the reason it is off. */
    report_off: z
      .partialRecord(
        z.enum(REPORT_PARTS, {
          error:
            "no report part of that name: the parts are closed-objects, closed-sets and unbounded-integers",
        }),
        z
          .string({ error: "a report part is off with no reason: write why it is off" })
          .trim()
          .min(1, "a report part is off with no reason: write why it is off")
      )
      .default({}),
    cases: z.array(CaseTableSchema).default([]),
    /** The hand copies of the entry's schemas, each with the child that deletes it. */
    copies: z.array(z.strictObject({ ...declaration, schema: text, child: text })).default([]),
    /** The declarations that bear a schema's name and hold another concept. */
    kept_names: z.array(z.strictObject({ ...declaration, reason: text })).default([]),
    /** The declarations the structural rule matches that hold another contract, among them a
     * former released reader frozen with the provenance of the bytes it holds. */
    kept_matches: z
      .array(
        z.strictObject({
          ...declaration,
          schema: text,
          reason: text,
          frozen_reader: z
            .strictObject({
              release: text,
              provenance: z.union(
                [
                  z.strictObject({
                    commit: z
                      .string()
                      .regex(/^[0-9a-f]{40}$/, "a provenance commit is 40 hex digits"),
                  }),
                  z.strictObject({
                    sha256: z
                      .string()
                      .regex(/^[0-9a-f]{64}$/, "a provenance sha256 is 64 hex digits"),
                  }),
                ],
                {
                  error:
                    "a frozen reader names the provenance of the bytes it holds: {commit: <40 hex digits>} or {sha256: <64 hex digits>}",
                }
              ),
            })
            .optional(),
        })
      )
      .default([]),
    notes: z.string().optional(),
  })
  .superRefine((entry, context) => {
    for (const field of ["pin", "record"] as const) {
      if (entry.compatibility === "replay" && entry[field] === undefined) {
        context.addIssue({
          code: "custom",
          path: [field],
          message: `compatibility replay requires ${field}`,
        });
      } else if (entry.compatibility !== "replay" && entry[field] !== undefined) {
        context.addIssue({
          code: "custom",
          path: [field],
          message: `only compatibility replay names ${field}`,
        });
      }
    }
  });

export type Step = z.infer<typeof StepSchema>;
export type Place = z.infer<typeof PlaceSchema>;
/** One register file, with `file` its repository-relative path. */
export type Entry = z.infer<typeof EntrySchema> & { file: string };

/** The fields that locate an entry's schema documents, also read from an older register. */
export type SchemaEntry = Pick<Entry, "file" | "id" | "source" | "root_name"> & {
  steps: { outputs: { path: string; kind?: string | undefined }[] }[];
};

/** The lists whose rows a refusal names by what each row names. */
const ROW_LISTS: Record<string, true> = {
  cases: true,
  copies: true,
  kept_names: true,
  kept_matches: true,
};

/** The row of `document` that the field at `path` lies in, by what the row names: a case table
 * by its path, any other row by its `path#symbol`; none for a field of no such row. */
function rowName(document: unknown, path: readonly PropertyKey[]): string | undefined {
  const [list, index] = path;
  if (typeof list !== "string" || ROW_LISTS[list] !== true || typeof index !== "number") return;
  const rows = document !== null && typeof document === "object" ? Reflect.get(document, list) : [];
  const row: unknown = Array.isArray(rows) ? rows[index] : undefined;
  const named = (key: string) => {
    const value = row !== null && typeof row === "object" ? Reflect.get(row, key) : undefined;
    return typeof value === "string" && value.trim() !== "" ? value : `(no ${key})`;
  };
  return list === "cases" ? named("path") : `${named("path")}#${named("symbol")}`;
}

/** A line per issue, as z.prettifyError writes one, with the row it lies in where it lies in a
 * row of a list (rowName), and the reasons of a record key the record refuses. */
function issueLines(document: unknown, issues: readonly z.core.$ZodIssue[]): string {
  return issues
    .map((issue) => {
      const where = issue.path
        .map((key, at) =>
          typeof key === "number" ? `[${key}]` : `${at === 0 ? "" : "."}${String(key)}`
        )
        .join("");
      const row = rowName(document, issue.path);
      const message =
        issue.code === "invalid_key" && issue.issues.length > 0
          ? issue.issues.map((inner) => inner.message).join("; ")
          : issue.message;
      return where === ""
        ? `✖ ${message}`
        : `✖ ${message}\n  → at ${where}${row === undefined ? "" : ` (row ${row})`}`;
    })
    .join("\n");
}

/** Every register file of the register `dirs` names in the tree at `root`, a directory at a time
 * in that order and each in name order, parsed. A file that is not YAML, or whose shape is wrong,
 * throws, naming it. A register file is named `<id>.yaml`; another file is allowed only where a
 * replay entry names it as its pin. Two files of one id, a fixture's and a production entry's,
 * throw, naming both. contracts/register must exist; a fixture root the tree does not hold yet
 * holds no entry. */
export function loadRegister(root: string, dirs: RegisterDirs = PRODUCTION_REGISTER): Entry[] {
  const entries: Entry[] = [];
  const files = new Map<string, string>();
  const otherFiles: string[] = [];
  for (const dir of dirs) {
    const absolute = join(root, dir);
    if (!existsSync(absolute)) {
      if (dir === REGISTER_DIR) throw new Error(`no register directory ${REGISTER_DIR}`);
      continue;
    }
    for (const name of readdirSync(absolute).sort()) {
      const file = `${dir}/${name}`;
      if (!name.endsWith(".yaml")) {
        otherFiles.push(file);
        continue;
      }
      if (!statSync(join(root, file)).isFile()) {
        throw new Error(`${file} is not a register file: name each entry's file <id>.yaml`);
      }
      const id = basename(name, ".yaml");
      const other = files.get(id);
      if (other !== undefined) {
        throw new Error(`${file} takes the id ${id} of ${other}: each entry's id is its own`);
      }
      files.set(id, file);
      entries.push(parseRegisterFile(file, readFileSync(join(root, file), "utf8")));
    }
  }
  const pins = new Set(entries.flatMap((entry) => (entry.pin === undefined ? [] : [entry.pin])));
  for (const file of otherFiles) {
    if (!pins.has(file) || !isFile(root, file)) {
      throw new Error(`${file} is not a register file: name each entry's file <id>.yaml`);
    }
  }
  return entries;
}

/** The YAML document `file` holds in `text`; a text that is not YAML throws, naming the file. */
function yamlDocument(file: string, text: string): unknown {
  try {
    return parse(text);
  } catch (error) {
    throw new Error(
      `${file} is not YAML: ${error instanceof Error ? error.message : String(error)}`
    );
  }
}

/** The register file `file` holds `text`, parsed: a text that is not YAML, or whose shape is
 * wrong, throws, naming the file, and each field at fault with the row that holds it. gen-reader.ts
 * reads the one entry its step names through it. */
export function parseRegisterFile(file: string, text: string): Entry {
  const document = yamlDocument(file, text);
  const parsed = EntrySchema.safeParse(document);
  if (!parsed.success) {
    throw new Error(
      `${file} is not a register entry: ${issueLines(document, parsed.error.issues)}`
    );
  }
  return { ...parsed.data, file };
}

/** The fields the case, replay and copy rules read from the base register.
 * Key presence is kept before the current reader can default an absent list to []. */
export interface BaseEntry extends SchemaEntry {
  id: string;
  compatibility?: string;
  cases: { path: string }[];
  hasCopies: boolean;
  hasCopyLists: boolean;
  copies: { path: string; symbol: string; at?: string | undefined; schema: string }[];
}

/** Reads only the base fields the history rules use; unknown keys belong to the base's reader.
 * A malformed copies list cannot be treated as an empty inventory. */
export function parseBaseRegisterFile(file: string, contents: string): BaseEntry {
  const document = yamlDocument(file, contents);
  const field = (holder: unknown, key: string): unknown =>
    holder !== null && typeof holder === "object" ? Reflect.get(holder, key) : undefined;
  const list = (value: unknown): unknown[] => (Array.isArray(value) ? value : []);
  const id = field(document, "id");
  const has = (key: string) =>
    document !== null && typeof document === "object" && Object.hasOwn(document, key);
  const copies = z
    .array(z.object({ ...declaration, schema: text }))
    .safeParse(has("copies") ? field(document, "copies") : []);
  if (!copies.success)
    throw new Error(
      `${file}: its base copies list is unreadable: ${issueLines(document, copies.error.issues)}`
    );
  const source = field(document, "source");
  const symbol = field(source, "symbol");
  const rootName = field(document, "root_name");
  const compatibility = field(document, "compatibility");
  return {
    file,
    id: typeof id === "string" ? id : basename(file, ".yaml"),
    ...(typeof compatibility === "string" ? { compatibility } : {}),
    cases: list(field(document, "cases")).flatMap((row) => {
      const path = field(row, "path");
      return typeof path === "string" ? [{ path }] : [];
    }),
    hasCopies: has("copies"),
    hasCopyLists: ["copies", "kept_names", "kept_matches"].some(has),
    copies: copies.data,
    ...(typeof rootName === "string" ? { root_name: rootName } : {}),
    source: {
      ...(typeof symbol === "string" ? { symbol } : {}),
      paths: list(field(source, "paths")).filter(
        (path): path is string => typeof path === "string"
      ),
    },
    steps: list(field(document, "steps")).map((step) => ({
      outputs: list(field(step, "outputs")).flatMap((output) => {
        const path = field(output, "path");
        const kind = field(output, "kind");
        return typeof path === "string"
          ? [{ path, ...(typeof kind === "string" ? { kind } : {}) }]
          : [];
      }),
    })),
  };
}

/** The id an entry's file name gives it. */
export function fileId(entry: { file: string }): string {
  return basename(entry.file, ".yaml");
}

const GLOB = /[*?]/;

function globPattern(pattern: string): RegExp {
  let source = "";
  for (let i = 0; i < pattern.length; i++) {
    const char = pattern.charAt(i);
    if (char === "*" && pattern[i + 1] === "*") {
      const slash = pattern[i + 2] === "/";
      source += slash ? "(?:.*/)?" : ".*";
      i += slash ? 2 : 1;
    } else if (char === "*") source += "[^/]*";
    else if (char === "?") source += "[^/]";
    else source += char.replace(/[.+^${}()|[\]\\]/g, "\\$&");
  }
  return new RegExp(`^${source}$`);
}

function walk(root: string, dir: string, into: string[]) {
  let names: string[];
  try {
    names = readdirSync(join(root, dir));
  } catch {
    return;
  }
  for (const name of names) {
    if (name === "node_modules" || name === ".git") continue;
    const path = dir === "" ? name : `${dir}/${name}`;
    const stat = statSync(join(root, path), { throwIfNoEntry: false });
    if (stat?.isDirectory()) walk(root, path, into);
    else if (stat?.isFile()) into.push(path);
  }
}

/** Whether `pattern` names a glob rather than one path. */
export function isGlob(pattern: string): boolean {
  return GLOB.test(pattern);
}

/** Whether `path` names a regular file under `root`. */
export function isFile(root: string, path: string): boolean {
  return statSync(join(root, path), { throwIfNoEntry: false })?.isFile() ?? false;
}

/** The repository-relative files `pattern` matches (`**`, `*` and `?`), in order. A pattern with
 * no glob character matches itself when that file or directory exists: a source, a reader or a
 * writer may name a directory, and a step's input may not
 * (scripts/contracts/steps.ts#stepProblems). */
export function expandGlob(root: string, pattern: string): string[] {
  if (!isGlob(pattern)) return existsSync(join(root, pattern)) ? [pattern] : [];
  const parts = pattern.split("/");
  const base = parts
    .slice(
      0,
      parts.findIndex((part) => isGlob(part))
    )
    .join("/");
  const files: string[] = [];
  walk(root, base, files);
  const match = globPattern(pattern);
  return files.filter((file) => match.test(file)).sort();
}
