import type { ReactNode } from "react";

import { useTooltips } from "../../components/tooltips";
import { pagePaperBg, textPrimaryOnSurface } from "../../theme/classes";
import { pageInkText, surfaceBg } from "../../theme/shell-classes";

export const DISPATCH_BUSY =
  "Dispatch is busy right now. This page will connect on its own, so you don't need to reload it.";

export function DocumentNotification({ children }: { children: ReactNode }): ReactNode {
  const tooltips = useTooltips();
  return (
    <p
      className={`sticky top-[var(--document-line-top,max(var(--issue-identity-height,0px),var(--issue-view-row-height,0px)))] z-(--layer-document-line) py-2 text-sm ${tooltips ? `${surfaceBg} ${textPrimaryOnSurface}` : `${pagePaperBg} ${pageInkText}`}`}
      role="status"
    >
      {children}
    </p>
  );
}

export function DispatchBusy(): ReactNode {
  return <DocumentNotification>{DISPATCH_BUSY}</DocumentNotification>;
}
