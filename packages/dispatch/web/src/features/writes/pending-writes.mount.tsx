import type { ShellMountContribution } from "../../contributions/mount";
import { PendingWritesIndicator } from "./PendingWritesIndicator";

export const contribution = {
  id: "pending-writes",
  Mount: PendingWritesIndicator,
  order: 10,
  place: "status-corner",
} satisfies ShellMountContribution;
