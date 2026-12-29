import { Dialog, DialogPopup } from "@legion/design/ui";
import { type ReactNode, useState } from "react";

import { usePackageDialog } from "../features/shell/useDialog";

export function OuterDialog({ children }: { children: ReactNode }): ReactNode {
  const [open, setOpen] = useState(true);
  const dialog = usePackageDialog({ onClose: () => setOpen(false), open });
  return (
    <Dialog {...dialog.root}>
      <DialogPopup {...dialog.popup} aria-label="Inbox" placement="right">
        {children}
      </DialogPopup>
    </Dialog>
  );
}

const CONTROL = 'a[href], button, input, select, textarea, [tabindex]:not([tabindex="-1"])';
const NOT_READ = '[aria-hidden="true"], [inert], [aria-live], [data-base-ui-focus-guard]';

export function readableBeside(dialog: HTMLElement): string[] {
  const readable: string[] = [];
  for (const element of document.body.querySelectorAll<HTMLElement>("*")) {
    if (dialog.contains(element) || element.closest(NOT_READ) !== null) continue;
    const ownText = [...element.childNodes].some(
      (node) => node.nodeType === Node.TEXT_NODE && (node.textContent ?? "").trim() !== ""
    );
    const control = !element.contains(dialog) && element.matches(CONTROL);
    if (ownText || control) readable.push(element.outerHTML.slice(0, 120));
  }
  return readable;
}
