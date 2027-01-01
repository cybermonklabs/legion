// A shell mount: each `*.mount.tsx` file exports `contribution`, a feature's drawer, dialog, host or
// key bindings with its `id`, `order` and `place` as literals and `Mount`, a component with no props
// (web/src/contributions/mount.ts). The kind writes web/src/mounts.generated.ts, which app.tsx
// alone imports: MOUNTS, each place's mounts in the order of `order`. It also writes
// SHELL_MOUNT_IDS and the type ShellMountId into web/src/contributions/ids.generated.ts, which
// `useShellMount` takes.

import { type Contribution, type ContributionKind, importPath, stringField } from "../kind";

const MODULE = "web/src/mounts.generated.ts";

const IDS = "web/src/contributions/ids.generated.ts";

const TYPES = "web/src/contributions/mount";

// The places, as ShellMountPlace of web/src/contributions/mount.ts names them.
const PLACES = ["status-corner", "overlay", "signed-in", "signed-out"] as const;

const ID = /^[a-z][a-z0-9-]*$/;

function aliasOf(contribution: Contribution): string {
  const id = stringField(contribution, "id");
  return `${id.replace(/-([a-z0-9])/g, (_, next: string) => next.toUpperCase())}Mount`;
}

export const kind: ContributionKind = {
  name: "mount",
  find: { roots: ["web/src"], suffix: ".mount.tsx" },
  fields: { id: "required", order: "required", place: "required" },
  check: (contributions) => {
    const errors: string[] = [];
    const taken = new Map<string, string>();
    for (const contribution of contributions) {
      const { id, order, place } = contribution.fields;
      if (contribution.index !== undefined) {
        errors.push(`${contribution.file}: a mount file exports one contribution, not a list`);
      }
      if (typeof id !== "string" || !ID.test(id)) {
        errors.push(
          `${contribution.file}: id ${JSON.stringify(id)} is not a lowercase-dashed name`
        );
      }
      if (typeof place !== "string" || !(PLACES as readonly string[]).includes(place)) {
        errors.push(
          `${contribution.file}: place ${JSON.stringify(place)} is not one of ${PLACES.join(", ")}`
        );
      }
      if (typeof order !== "number" || !Number.isFinite(order)) {
        errors.push(`${contribution.file}: order is not a number literal`);
        continue;
      }
      const slot = `${String(place)} ${order}`;
      const other = taken.get(slot);
      if (other !== undefined) {
        errors.push(
          `two mounts of the place ${String(place)} have the order ${order}: ${other} and ${contribution.file}`
        );
      }
      taken.set(slot, contribution.file);
    }
    return errors;
  },
  render: (contributions) => {
    const byPlace = PLACES.map(
      (place) =>
        `  ${JSON.stringify(place)}: [${contributions
          .filter((contribution) => contribution.fields.place === place)
          .map(aliasOf)
          .join(", ")}],\n`
    );
    return [
      {
        body:
          "export const SHELL_MOUNT_IDS = [\n" +
          contributions
            .map((contribution) => `  ${JSON.stringify(stringField(contribution, "id"))},\n`)
            .join("") +
          "] as const;\n\n" +
          "export type ShellMountId = (typeof SHELL_MOUNT_IDS)[number];\n",
        imports: [],
        module: IDS,
      },
      {
        body:
          "export const MOUNTS: Readonly<\n" +
          "  Record<ShellMountPlace, readonly ShellMountContribution[]>\n" +
          "> = {\n" +
          byPlace.join("") +
          "};\n",
        imports: [
          `import type { ShellMountContribution, ShellMountPlace } from "${importPath(MODULE, TYPES)}";`,
          ...contributions.map(
            (contribution) =>
              `import { ${contribution.exportName} as ${aliasOf(contribution)} } from "${importPath(MODULE, contribution.file)}";`
          ),
        ],
        module: MODULE,
      },
    ];
  },
  sets: async (contributions) =>
    contributions.map(
      (contribution) =>
        `mount ${stringField(contribution, "place")} ${stringField(contribution, "id")}`
    ),
};
