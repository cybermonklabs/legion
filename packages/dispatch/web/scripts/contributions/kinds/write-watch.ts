import { type ContributionKind, stringField } from "../kind";
import { loadedWithTheShell } from "./write";

export const kind: ContributionKind = {
  name: "write-watch",
  find: { call: "watchWriteStores", roots: ["web/src"] },
  fields: { name: "required" },
  idField: "name",
  render: loadedWithTheShell,
  sets: async (contributions) =>
    contributions.map((contribution) => `write-watch ${stringField(contribution, "name")}`),
};
