// A shortcut scope: each `*.scope.ts` file exports `contribution`, one scope of the keymap with the
// label and the order of its section in the `?` help (web/src/contributions/scope.ts). The kind
// writes SCOPES, in that order, and the type KeymapScope into web/src/contributions/ids.generated.ts,
// which features/shell/keymap.ts and features/shell/ShortcutHelp.tsx read.

import { type ContributionKind, stringField } from "../kind";

const MODULE = "web/src/contributions/ids.generated.ts";

const ID = /^[a-z][a-z0-9-]*$/;

export const kind: ContributionKind = {
  name: "scope",
  find: { roots: ["web/src"], suffix: ".scope.ts" },
  fields: { id: "required", label: "required", order: "required" },
  unique: ["order"],
  refuseImport: ({ typeOnly }) =>
    typeOnly
      ? undefined
      : "a scope file imports only types: the index reads its literals, and no code loads it",
  check: (contributions) => {
    const errors: string[] = [];
    for (const contribution of contributions) {
      const { id, label, order } = contribution.fields;
      if (typeof id !== "string" || !ID.test(id)) {
        errors.push(
          `${contribution.file}: id ${JSON.stringify(id)} is not a lowercase-dashed name`
        );
      }
      if (typeof label !== "string" || label.trim() === "") {
        errors.push(`${contribution.file}: label is not a string literal with words`);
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
        "export const SCOPES = [\n" +
        contributions
          .map(
            (contribution) =>
              `  { id: ${JSON.stringify(stringField(contribution, "id"))}, label: ${JSON.stringify(stringField(contribution, "label"))} },\n`
          )
          .join("") +
        "] as const;\n\n" +
        'export type KeymapScope = (typeof SCOPES)[number]["id"];\n',
      imports: [],
      module: MODULE,
    },
  ],
  sets: async (contributions) =>
    contributions.map(
      (contribution, rank) =>
        `scope ${rank + 1} ${stringField(contribution, "id")} ${stringField(contribution, "label")}`
    ),
};
