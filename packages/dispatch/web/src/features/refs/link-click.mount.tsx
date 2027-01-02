import type { ShellMountContribution } from "../../contributions/mount";
import { LinkClickHost } from "./link-open";

export const contribution = {
  id: "link-click",
  Mount: LinkClickHost,
  order: 40,
  place: "overlay",
} satisfies ShellMountContribution;
