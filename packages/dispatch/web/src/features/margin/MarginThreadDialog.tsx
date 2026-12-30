import { Button } from "@legion/design/ui";
import { type ReactNode, useRef } from "react";

import { borderDefault } from "../../theme/shell-classes";
import { useMarginDrawer } from "../issue-page/margin-slot";
import { NO_HOVER_PREVIEW_ATTRIBUTE } from "../refs/ref-preview-card";
import { AppDialog } from "../shell/AppDialog";
import { useDetailsFocusKeeper } from "./details-focus-keeper";
import { useCloseOnLink } from "./details-links";

interface MarginThreadDialogProps {
  readonly children: ReactNode;
  readonly drawer: boolean;
  readonly onClose: () => void;
  readonly open: boolean;
  readonly replySending: boolean;
  readonly restoreFocusTo: () => HTMLElement | null | undefined;
}

export function MarginThreadDialog({
  children,
  drawer,
  onClose,
  open,
  replySending,
  restoreFocusTo,
}: MarginThreadDialogProps): ReactNode {
  return (
    <AppDialog
      className="flex flex-col p-0!"
      data-margin-sheet=""
      {...(drawer ? { [NO_HOVER_PREVIEW_ATTRIBUTE]: "" } : {})}
      label="Thread"
      onClose={onClose}
      open={open}
      placement="full"
      restoreFocusTo={restoreFocusTo}
    >
      {open ? (
        <ThreadBox drawer={drawer}>
          <header className={`flex items-center border-b px-4 py-3 ${borderDefault}`}>
            <Button onClick={onClose} pending={replySending} variant="ghost">
              Back
            </Button>
          </header>
          <div className="min-h-0 flex-1 overflow-y-auto px-4" tabIndex={-1}>
            {children}
          </div>
        </ThreadBox>
      ) : null}
    </AppDialog>
  );
}

function ThreadBox({ children, drawer }: { children: ReactNode; drawer: boolean }): ReactNode {
  const box = useRef<HTMLDivElement>(null);
  const details = useMarginDrawer();
  useDetailsFocusKeeper(box, drawer);
  useCloseOnLink(box, drawer, () => details?.setOpen(false, "reader"));
  return (
    <div className="flex min-h-0 flex-1 flex-col" ref={box}>
      {children}
    </div>
  );
}
