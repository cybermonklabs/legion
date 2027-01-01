import type { ShellMountContribution } from "../../contributions/mount";
import { LinkClickHost } from "./link-open";

export const contribution = {
  id: "link-click",
  order: 40,
  place: "overlay",
  Mount: LinkClickHost,
} satisfies ShellMountContribution;
