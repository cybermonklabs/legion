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
 *  Ctrl/Cmd-click copies the reference, and the button's name says so. `copiedMark`, `failureIn`
 *  and `statusIn` select the shared copy control's feedback placement. */
export function CopyRefButton({
  className,
  copiedMark,
  failureIn,
  look,
  primary,
  role,
  route,
  statusIn,
}: {
  className?: string;
  copiedMark?: boolean;
  failureIn?: Element | null;
  look?: "design";
  statusIn?: Element | null;
  primary?: { label: string; value: string };
  role?: "menuitem";
  route: DispatchReferenceRoute;
}): ReactNode {
  const reference = buildDispatchReference(route);
  return (
    <span className="contents" data-copy-ref="">
      <CopyButton
        className={className}
        copiedMark={copiedMark}
        failureIn={failureIn}
        look={look}
        role={role}
        statusIn={statusIn}
        label={
          primary === undefined
            ? undefined
            : `Copy ${primary.label} · ${MODIFIER}-click copies the reference`
        }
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
