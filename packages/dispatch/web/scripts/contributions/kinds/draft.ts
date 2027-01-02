import { type ContributionKind, importPath } from "../kind";

const MODULE = "web/src/drafts.generated.ts";

export const kind: ContributionKind = {
  name: "draft-store",
  find: { call: "defineDraftStore", roots: ["web/src"] },
  fields: { id: "required", names: "required" },
  unique: ["names"],
  render: (contributions) => [
    {
      body:
        `export const DRAFT_STORE_NAMES = ${JSON.stringify(contributions.flatMap(({ fields }) => fields.names))} as const;\n\n` +
        "export type DraftStoreName = (typeof DRAFT_STORE_NAMES)[number];\n",
      imports: [],
      module: "web/src/contributions/ids.generated.ts",
    },
    {
      body:
        "export const DRAFT_STORES: readonly DraftStoreContribution[] = [\n" +
        contributions.map(({ exportName }) => `  ${exportName},\n`).join("") +
        "];\n",
      imports: [
        'import type { DraftStoreContribution } from "./contributions/draft";',
        ...contributions.map(
          ({ exportName, file }) => `import { ${exportName} } from "${importPath(MODULE, file)}";`
        ),
      ],
      module: MODULE,
    },
  ],
  sets: async (contributions) =>
    contributions.map(({ fields }) => `draft-store ${fields.id} ${fields.names}`.trimEnd()),
};
