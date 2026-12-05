// The contracts register: one YAML file per generated contract under contracts/register/. The
// command (scripts/contracts.ts) and the stamp (contracts-stamp.ts) read it through this module
// alone. It uses only node: modules, `yaml` and zod, so it runs under Node (Vite) as well as Bun.
//
// The schema here holds a file's shape: an unknown or misspelled key, a value of the wrong type
// (an empty value is YAML's null) or a `compatibility` that is no known method fails the load,
// naming the file and each such field. A field the register requires (owner, release, ...) may be
// left out here, and `bun run contracts:check` names each one left out.
import { existsSync, readdirSync, readFileSync, statSync } from "node:fs";
import { basename, join } from "node:path";
import { parse } from "yaml";
import { z } from "zod";

export const REGISTER_DIR = "contracts/register";

/** The children that end a gen-go.ts step, the one approved way to write Go from TypeScript. */
export const GEN_GO_CHILDREN = ["envelope", "closed-sets", "events"] as const;
export const GEN_GO_SCRIPT = "packages/contracts/scripts/gen-go.ts";
export const SCRIPT_GENERATORS = [GEN_GO_SCRIPT, "packages/contracts/scripts/gen-api.ts"] as const;

const child = z.strictObject({ child: z.string() });
const reason = z.strictObject({ none: z.string() });

const OutputSchema = z.strictObject({
  path: z.string(),
  tracked: z.strictObject({ reason: z.string(), child: z.string() }).optional(),
  exception: child.optional(),
  multiple_sources: child.optional(),
  sources: z.array(z.string()).optional(),
});

const GeneratorSchema = z.strictObject({
  kind: z.enum(["npm", "go-tool", "go-library", "script", "toolchain"]),
  package: z.string().optional(),
  module: z.string().optional(),
  script: z.string().optional(),
  name: z.string().optional(),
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
export const COMPATIBILITY = ["oasdiff", "corpus", "cases", "replay"] as const;

const EntrySchema = z.strictObject({
  id: z.string().optional(),
  family: z.string().optional(),
  owner: z.string().optional(),
  release: z.array(z.string()).optional(),
  baseline_path: z.union([z.string(), reason]).optional(),
  source: z
    .strictObject({ symbol: z.string().optional(), paths: z.array(z.string()).optional() })
    .optional(),
  steps: z.array(StepSchema).default([]),
  writers: z.array(PlaceSchema).optional(),
  readers: z.array(PlaceSchema).optional(),
  compatibility: z.union([z.enum(COMPATIBILITY), reason]).optional(),
  notes: z.string().optional(),
});

export type Output = z.infer<typeof OutputSchema>;
export type Generator = z.infer<typeof GeneratorSchema>;
export type Step = z.infer<typeof StepSchema>;
export type Place = z.infer<typeof PlaceSchema>;
/** One register file, with `file` its repository-relative path. */
export type Entry = z.infer<typeof EntrySchema> & { file: string };

/** Every register file under each of `dirs`, in name order, parsed. A file that is not YAML, or
 * whose shape is wrong, throws, naming it. Every other entry of the directory throws too, naming
 * it, except a Markdown guide: a register file is named `<id>.yaml`. */
export function loadRegister(root: string, dirs: string[] = [REGISTER_DIR]): Entry[] {
  const entries: Entry[] = [];
  for (const dir of dirs) {
    const absolute = join(root, dir);
    if (!existsSync(absolute)) throw new Error(`no register directory ${dir}`);
    for (const name of readdirSync(absolute).sort()) {
      const file = `${dir}/${name}`;
      const isFile = statSync(join(root, file)).isFile();
      if (isFile && name.endsWith(".md")) continue;
      if (!isFile || !name.endsWith(".yaml")) {
        throw new Error(`${file} is not a register file: name each entry's file <id>.yaml`);
      }
      let document: unknown;
      try {
        document = parse(readFileSync(join(root, file), "utf8"));
      } catch (error) {
        throw new Error(
          `${file} is not YAML: ${error instanceof Error ? error.message : String(error)}`
        );
      }
      const parsed = EntrySchema.safeParse(document);
      if (!parsed.success) {
        throw new Error(`${file} is not a register entry: ${z.prettifyError(parsed.error)}`);
      }
      entries.push({ ...parsed.data, file });
    }
  }
  return entries;
}

/** The id an entry's file name gives it. */
export function fileId(entry: Entry): string {
  return basename(entry.file, ".yaml");
}

const GLOB = /[*?[]/;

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
 * writer may name a directory, and a step's input may not (scripts/contracts.ts). */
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
