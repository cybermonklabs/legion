import { type ContributionKind, stringField } from "../kind";

export const kind: ContributionKind = {
  name: "scope",
  find: { roots: ["web/src"], suffix: ".scope.ts" },
  fields: { id: "required", label: "required", order: "required" },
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
      module: "web/src/contributions/ids.generated.ts",
    },
  ],
  sets: async (contributions) =>
    contributions.map(
      (contribution) =>
        `scope ${contribution.fields.order} ${stringField(contribution, "id")} ${stringField(contribution, "label")}`
    ),
};
