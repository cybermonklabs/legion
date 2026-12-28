import type { ReactNode } from "react";

import { CopyButton } from "../../components/CopyButton";
import { buildDispatchReference, type DispatchReferenceRoute } from "./routes";

export const COPY_REF_SELECTOR = "[data-copy-ref] button";

const MODIFIER =
  typeof navigator !== "undefined" && /Mac|iPhone|iPad/.test(navigator.platform) ? "⌘" : "Ctrl";

export function CopyRefButton({
  className,
  copiedMark,
  failureIn,
  look,
  primary,
  role,
  route,
  showLabel = false,
  statusIn,
}: {
  className?: string;
  copiedMark?: boolean;
  failureIn?: Element | null;
  look?: "design";
  primary?: { label: string; value: string };
  role?: "menuitem";
  route: DispatchReferenceRoute;
  showLabel?: boolean;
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
        role={role}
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
      >
        {showLabel ? "Copy reference" : undefined}
      </CopyButton>
    </span>
  );
}
