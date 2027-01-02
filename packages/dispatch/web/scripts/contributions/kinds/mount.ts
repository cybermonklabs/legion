import { type Contribution, type ContributionKind, importPath, stringField } from "../kind";

const MODULE = "web/src/mounts.generated.ts";

function nameOf(contribution: Contribution): string {
  const words = stringField(contribution, "id").split("-");
  return `${words.map((word, at) => (at === 0 ? word : word.charAt(0).toUpperCase() + word.slice(1))).join("")}Mount`;
}

export const kind: ContributionKind = {
  name: "mount",
  find: { roots: ["web/src"], suffix: ".mount.tsx" },
  fields: { id: "required", order: "required", place: "required" },
  render: (contributions) => [
    {
      body: `export type ShellMountId =${contributions
        .map((contribution) => `\n  | ${JSON.stringify(stringField(contribution, "id"))}`)
        .join("")};\n`,
      imports: [],
      module: "web/src/contributions/ids.generated.ts",
    },
    {
      body:
        "export const MOUNTS: readonly ShellMountContribution[] = [\n" +
        contributions.map((contribution) => `  ${nameOf(contribution)},\n`).join("") +
        "];\n",
      imports: [
        'import type { ShellMountContribution } from "./contributions/mount";',
        ...contributions.map(
          (contribution) =>
            `import { contribution as ${nameOf(contribution)} } from "${importPath(MODULE, contribution.file)}";`
        ),
      ],
      module: MODULE,
    },
  ],
  sets: async (contributions) =>
    contributions.map(
      (contribution) =>
        `mount ${stringField(contribution, "place")} ${stringField(contribution, "id")}`
    ),
};
