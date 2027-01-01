// A settings section: each `*.settings.tsx` file exports `contribution`, one section of the
// Settings page with its `id` and `order` as literals and `Section`, a component with no props
// (web/src/contributions/settings.ts). The kind writes
// web/src/features/settings/sections.generated.ts, inside the Settings feature, so the sections
// load in the Settings page's lazy chunk: SETTINGS_SECTIONS, in the order of `order`.

import { type Contribution, type ContributionKind, importPath, stringField } from "../kind";

const MODULE = "web/src/features/settings/sections.generated.ts";

const TYPES = "web/src/contributions/settings";

const ID = /^[a-z][a-z0-9-]*$/;

function aliasOf(contribution: Contribution): string {
  const id = stringField(contribution, "id");
  return `${id.replace(/-([a-z0-9])/g, (_, next: string) => next.toUpperCase())}Section`;
}

export const kind: ContributionKind = {
  name: "settings-section",
  find: { roots: ["web/src"], suffix: ".settings.tsx" },
  fields: { id: "required", order: "required" },
  unique: ["order"],
  check: (contributions) => {
    const errors: string[] = [];
    for (const contribution of contributions) {
      const { id, order } = contribution.fields;
      if (contribution.index !== undefined) {
        errors.push(`${contribution.file}: a section file exports one contribution, not a list`);
      }
      if (typeof id !== "string" || !ID.test(id)) {
        errors.push(
          `${contribution.file}: id ${JSON.stringify(id)} is not a lowercase-dashed name`
        );
      }
      if (typeof order !== "number" || !Number.isFinite(order)) {
        errors.push(`${contribution.file}: order is not a number literal`);
      }
    }
    return errors;
  },
  render: (contributions) => [
    {
      body:
        "export const SETTINGS_SECTIONS: readonly SettingsSectionContribution[] = [\n" +
        contributions.map((contribution) => `  ${aliasOf(contribution)},\n`).join("") +
        "];\n",
      imports: [
        `import type { SettingsSectionContribution } from "${importPath(MODULE, TYPES)}";`,
        ...contributions.map(
          (contribution) =>
            `import { ${contribution.exportName} as ${aliasOf(contribution)} } from "${importPath(MODULE, contribution.file)}";`
        ),
      ],
      module: MODULE,
    },
  ],
  sets: async (contributions) =>
    contributions.map(
      (contribution, rank) => `settings-section ${rank + 1} ${stringField(contribution, "id")}`
    ),
};
