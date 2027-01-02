import catalogue from "./dispatch-catalogue.json" with { type: "json" };

export interface CatalogueArgument {
  readonly name: string;
  readonly binding: string;
  readonly required: boolean;
}

export interface CatalogueCommand {
  readonly path: readonly string[];
  readonly source: string;
  readonly arguments: readonly CatalogueArgument[];
  readonly targets?: readonly string[];
  readonly fixed?: Readonly<Record<string, unknown>>;
}

export interface CatalogueMigrationRow {
  readonly old: string;
  readonly class: string;
  readonly new: readonly string[];
  readonly note?: string;
}

export const CATALOGUE_SCHEMA = "legion-cli-catalogue/v1";

const document = catalogue as {
  readonly schema: string;
  readonly program: string;
  readonly commands: readonly CatalogueCommand[];
  readonly migration: readonly CatalogueMigrationRow[];
};

if (document.schema !== CATALOGUE_SCHEMA || document.program !== "dispatch") {
  throw new Error(`dispatch-catalogue.json is not the ${CATALOGUE_SCHEMA} document of dispatch`);
}

export function catalogueCommands(): readonly CatalogueCommand[] {
  return document.commands;
}

export function catalogueMigration(): readonly CatalogueMigrationRow[] {
  return document.migration;
}

export function commandPath(command: CatalogueCommand): string {
  return command.path.join(" ");
}

export function commandPaths(): readonly string[] {
  return [...new Set(document.commands.map(commandPath))];
}

export function toolCommands(tool: string): readonly CatalogueCommand[] {
  return document.commands.filter((command) => command.source === tool);
}

export function pathTool(path: string): string | undefined {
  const sharing = document.commands.filter(
    (command) => command.source !== "" && commandPath(command) === path
  );
  return (sharing.find((command) => (command.targets ?? []).length === 0) ?? sharing[0])?.source;
}

export function pathAt(
  argv: readonly (string | undefined)[]
): { readonly path: string; readonly words: number } | undefined {
  let found: { readonly path: string; readonly words: number } | undefined;
  for (const path of commandPaths()) {
    const words = path.split(" ");
    if (words.length <= (found?.words ?? 0)) continue;
    if (words.every((word, index) => argv[index] === word)) found = { path, words: words.length };
  }
  return found;
}

export function migrationRowFor(argv: readonly string[]): CatalogueMigrationRow | undefined {
  const [first] = argv;
  if (first === undefined) return undefined;
  return document.migration.find(
    (row) => row.class !== "unchanged" && row.old.split(" ")[1] === first
  );
}
