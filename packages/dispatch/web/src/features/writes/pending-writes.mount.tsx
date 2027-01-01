import type { ShellMountContribution } from "../../contributions/mount";
import { PendingWritesIndicator } from "./PendingWritesIndicator";

export const contribution = {
  id: "pending-writes",
  order: 10,
  place: "status-corner",
  Mount: PendingWritesIndicator,
} satisfies ShellMountContribution;
