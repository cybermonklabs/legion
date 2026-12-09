import type { ReactNode } from "react";

import { CopyButton } from "../../components/CopyButton";
import { buildDispatchReference, type DispatchReferenceRoute } from "./routes";

/** Matches the copy-reference control inside a row or card, for a keymap that clicks it. */
export const COPY_REF_SELECTOR = "[data-copy-ref] button";

const MODIFIER =
  typeof navigator !== "undefined" && /Mac|iPhone|iPad/.test(navigator.platform) ? "⌘" : "Ctrl";

/** The one copy control for a node's `dispatch://` reference, shown wherever the node is. A click
 *  copies the reference. When the surface has a shorter identifier worth keeping one click away
 *  — the issue header's key — `primary` names it: a click copies `primary.value` and a
 *  Ctrl/Cmd-click copies the reference, and the button's name says so. `copiedMark`,
 *  `failureIn` and `statusIn` are `CopyButton`'s own: a copy confirmed in the button's box, where
 *  the host draws a failed copy's words, and where it draws the status while the button is out
 *  of sight. `look="design"` draws it in the design language's control box (`CopyButton`'s
 *  `design`), for a host among that language's controls; without it the box is `main`'s. */
export function CopyRefButton({
  className,
  copiedMark,
  failureIn,
  look,
  primary,
  route,
  statusIn,
}: {
  className?: string;
  copiedMark?: boolean;
  failureIn?: Element | null;
  look?: "design";
  primary?: { label: string; value: string };
  route: DispatchReferenceRoute;
  statusIn?: Element | null;
}): ReactNode {
  const reference = buildDispatchReference(route);
  return (
    <span className="contents" data-copy-ref="">
      <CopyButton
        className={className}
        copiedMark={copiedMark}
        failureIn={failureIn}
        look={look}
        label={
          primary === undefined
            ? undefined
            : `Copy ${primary.label} · ${MODIFIER}-click copies the reference`
        }
        statusIn={statusIn}
        value={
          primary === undefined
            ? reference
            : (event) => (event.metaKey || event.ctrlKey ? reference : primary.value)
        }
        what="reference"
      />
    </span>
  );
}
