import type { ReactNode } from "react";

import type { ShellMountContribution } from "../../contributions/mount";
import { RefPreviewHost } from "./RefPreview";

function ReferenceHoverCard(): ReactNode {
  return <RefPreviewHost surface="reference-hover-card" />;
}

export const contribution = {
  id: "ref-preview",
  order: 50,
  place: "overlay",
  Mount: ReferenceHoverCard,
} satisfies ShellMountContribution;
