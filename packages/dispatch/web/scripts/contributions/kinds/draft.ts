// A draft store: a top-level `export const` whose value is a `defineDraftStore({ … })` call
// (web/src/contributions/draft.ts), with `id` and `names` as literals. The kind fails on a store
// name that two stores give. It writes DRAFT_STORE_NAMES and the type DraftStoreName into
// web/src/contributions/ids.generated.ts, which features/writes/draft-store.ts reads, and
// web/src/drafts.generated.ts, which exports DRAFT_STORES for AuthGate (app.tsx) and the tests.

import { type Contribution, type ContributionKind, importPath } from "../kind";

const MODULE = "web/src/drafts.generated.ts";

const IDS = "web/src/contributions/ids.generated.ts";

// A store name is part of each tab entry's name (`dispatch.draft:<name>:<key>`).
const NAME = /^[a-z][a-z0-9-]*$/;

function namesOf(contribution: Contribution): readonly string[] {
  const names = contribution.fields.names;
  return Array.isArray(names)
    ? names.filter((name): name is string => typeof name === "string")
    : [];
}

function aliases(contributions: readonly Contribution[]): Map<Contribution, string> {
  const names = new Map<Contribution, string>();
  const taken = new Set<string>();
  for (const contribution of contributions) {
    let name = contribution.exportName;
    for (let suffix = 2; taken.has(name); suffix += 1) name = `${contribution.exportName}${suffix}`;
    taken.add(name);
    names.set(contribution, name);
  }
  return names;
}

export const kind: ContributionKind = {
  name: "draft-store",
  find: { call: "defineDraftStore", roots: ["web/src"] },
  fields: { id: "required", names: "required" },
  unique: ["names"],
  check: (contributions) => {
    const errors: string[] = [];
    for (const contribution of contributions) {
      const where = `${contribution.file}: ${contribution.exportName}`;
      const names = contribution.fields.names;
      if (
        !Array.isArray(names) ||
        names.length === 0 ||
        names.some((name) => typeof name !== "string" || !NAME.test(name))
      ) {
        errors.push(`${where}: names is not a list of one or more lowercase-dashed store names`);
      }
    }
    return errors;
  },
  render: (contributions) => {
    const alias = aliases(contributions);
    return [
      {
        body:
          "export const DRAFT_STORE_NAMES = [\n" +
          contributions
            .flatMap(namesOf)
            .map((name) => `  ${JSON.stringify(name)},\n`)
            .join("") +
          "] as const;\n\n" +
          "export type DraftStoreName = (typeof DRAFT_STORE_NAMES)[number];\n",
        imports: [],
        module: IDS,
      },
      {
        body:
          "export const DRAFT_STORES = [\n" +
          contributions.map((contribution) => `  ${alias.get(contribution)},\n`).join("") +
          "] as const;\n",
        imports: contributions.map((contribution) => {
          const name = alias.get(contribution);
          const imported =
            name === contribution.exportName ? name : `${contribution.exportName} as ${name}`;
          return `import { ${imported} } from "${importPath(MODULE, contribution.file)}";`;
        }),
        module: MODULE,
      },
    ];
  },
  sets: async (contributions) =>
    contributions.flatMap((contribution) =>
      namesOf(contribution).map((name) => `draft-store ${name}`)
    ),
};
