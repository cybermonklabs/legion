import type { ShellMountContribution } from "../../contributions/mount";
import { DraftsNotKept } from "./DraftsNotKept";

export const contribution = {
  id: "drafts-not-kept",
  Mount: DraftsNotKept,
  order: 20,
  place: "status-corner",
} satisfies ShellMountContribution;
