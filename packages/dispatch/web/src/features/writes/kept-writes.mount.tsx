import type { ShellMountContribution } from "../../contributions/mount";
import { KeptWrites } from "./KeptWrites";

export const contribution = {
  id: "kept-writes",
  Mount: KeptWrites,
  order: 10,
  place: "signed-out",
} satisfies ShellMountContribution;
