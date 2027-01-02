import type { ShellMountContribution } from "../../contributions/mount";
import { PictureViewerHost } from "./PictureViewer";

export const contribution = {
  id: "picture-viewer",
  Mount: PictureViewerHost,
  order: 60,
  place: "overlay",
} satisfies ShellMountContribution;
