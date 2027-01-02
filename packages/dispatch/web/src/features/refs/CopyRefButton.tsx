import { CopyButton } from "@legion/design/ui";
import type { ReactNode } from "react";

import { PagePalette } from "../../components/tooltips";
import { buildDispatchReference, type DispatchReferenceRoute } from "./routes";

export const COPY_REF_SELECTOR = "[data-copy-ref] button";

const MODIFIER =
  typeof navigator !== "undefined" && /Mac|iPhone|iPad/.test(navigator.platform) ? "⌘" : "Ctrl";

export function CopyRefButton({
  className,
  copiedMark,
  failureIn,
  primary,
  route,
}: {
  className?: string;
  copiedMark?: boolean;
  failureIn?: Element | null;
  primary?: { label: string; value: string };
  route: DispatchReferenceRoute;
}): ReactNode {
  const reference = buildDispatchReference(route);
  return (
    <span className="contents" data-copy-ref={reference}>
      <PagePalette>
        <CopyButton
          className={`size-(--copy-box) ${className ?? ""}`}
          copiedMark={copiedMark}
          failureIn={failureIn}
          label={
            primary === undefined
              ? `Copy reference ${reference}`
              : `Copy ${primary.label} · ${MODIFIER}-click copies the reference`
          }
          text={
            primary === undefined
              ? reference
              : (event) => (event.metaKey || event.ctrlKey ? reference : primary.value)
          }
        />
      </PagePalette>
    </span>
  );
}
