import type { ShellMountContribution } from "../../contributions/mount";
import { DraftsNotKept } from "./DraftsNotKept";

export const contribution = {
  id: "drafts-not-kept",
  order: 20,
  place: "status-corner",
  Mount: DraftsNotKept,
} satisfies ShellMountContribution;
