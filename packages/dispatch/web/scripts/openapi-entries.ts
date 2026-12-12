/**
 * The reader of the Dispatch API's two OpenAPI documents as they are committed: one directory per
 * document under `packages/contracts/schemas/`, whose `paths/` holds one file per path and whose
 * `components/<section>/` holds one file per member of that section, each file named by its key,
 * percent-encoded, and `.json`.
 *
 * `packages/contracts/scripts/gen-api.ts` assembles the documents themselves
 * (`dispatch-openapi.json` and `dispatch-openapi-v2.json`) from these entries, and git ignores
 * them. A run whose install skipped the postinstall that runs it, as an install with
 * `--ignore-scripts` does, has no document to read, so the tab-work measure and the data census
 * read the entries.
 *
 * Its file rules are those of `openAPISource` (`packages/contracts/scripts/openapi-files.ts`),
 * which assembles the documents: the layout, the decoding of each key and the order of the keys.
 * So where `openAPISource` assembles a document, this reader answers the paths and the component
 * members that document holds. Unlike it, this reader does not read `metadata.json`, so it
 * neither needs that file nor refuses a component section the file does not list, and it leaves
 * out an empty section.
 */

import { readdirSync, readFileSync } from "node:fs";
import { join, relative, sep } from "node:path";
import { fileURLToPath } from "node:url";

/** `packages/contracts/schemas/`, which holds each document's entry directory. */
export const CONTRACT_SCHEMAS = fileURLToPath(
  new URL("../../../contracts/schemas/", import.meta.url)
);

/** The two documents, `/api/v1`'s then `/api/v2`'s, by the name of their entry directory under
 *  `CONTRACT_SCHEMAS`: the assembled document's name without `.json`. */
export const OPENAPI_DOCUMENTS = ["dispatch-openapi", "dispatch-openapi-v2"] as const;

/** One document's entries, the keys of each object in the order the assembled document holds
 *  them. */
export interface OpenApiEntries {
  /** Each path's item, by its template. */
  readonly paths: Readonly<Record<string, unknown>>;
  /** The members of each component section by name, by the section's name (`schemas`). */
  readonly components: Readonly<Record<string, Readonly<Record<string, unknown>>>>;
}

type Entry = [key: string, value: unknown];

/** Plain string comparison of two entries' keys, the order `openAPISource` writes. */
const byKey = ([a]: Entry, [b]: Entry): number => (a < b ? -1 : a > b ? 1 : 0);

/** The entry `file` holds: `decodeURIComponent` of `name` without `.json`, and its text parsed as
 *  JSON. A name that does not decode or a text that does not parse throws, naming the file. */
function entryOf(file: string, name: string): Entry {
  const text = readFileSync(file, "utf8");
  try {
    return [decodeURIComponent(name.slice(0, -".json".length)), JSON.parse(text)];
  } catch (error) {
    const message = error instanceof Error ? error.message : String(error);
    throw new Error(`OpenAPI entry ${file} does not parse: ${message}`);
  }
}

/**
 * The entries of the document whose entry directory is `directory`. A file of `paths/` is a path
 * and a file of `components/<section>/` a member of that section; the top-level `metadata.json`
 * is no entry. Any other file throws, naming it, and a directory that cannot be read throws as
 * `readdirSync` does. A document with no entry answers no path and no component. With
 * `components: false` it answers no component: it still lists every file and refuses one that is
 * no entry, but reads and parses no component file.
 */
export function readOpenApiEntries(
  directory: string,
  { components: withComponents = true }: { readonly components?: boolean } = {}
): OpenApiEntries {
  const paths: Entry[] = [];
  const components = new Map<string, Entry[]>();
  for (const listed of readdirSync(directory, { recursive: true, withFileTypes: true })) {
    if (listed.isDirectory()) continue;
    const file = join(listed.parentPath, listed.name);
    const names = relative(directory, file).split(sep);
    if (names.length === 1 && names[0] === "metadata.json") continue;
    if (!listed.name.endsWith(".json")) throw new Error(`unexpected OpenAPI entry ${file}`);
    if (names.length === 2 && names[0] === "paths") {
      paths.push(entryOf(file, listed.name));
    } else if (names.length === 3 && names[0] === "components") {
      if (!withComponents) continue;
      const entry = entryOf(file, listed.name);
      const section = decodeURIComponent(names[1] ?? "");
      const members = components.get(section);
      if (members === undefined) components.set(section, [entry]);
      else members.push(entry);
    } else {
      throw new Error(`unexpected OpenAPI entry ${file}`);
    }
  }
  const sections: Record<string, Readonly<Record<string, unknown>>> = {};
  for (const [section, members] of [...components].sort(byKey)) {
    sections[section] = Object.fromEntries(members.sort(byKey));
  }
  return { components: sections, paths: Object.fromEntries(paths.sort(byKey)) };
}
