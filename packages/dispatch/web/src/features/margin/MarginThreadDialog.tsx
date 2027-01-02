import { Button } from "@legion/design/ui";
import { type ReactNode, useRef } from "react";
import { AppDialog } from "../../components/AppDialog";
import { useCloseOnLink } from "../../hooks/useCloseOnLink";
import { NO_HOVER_PREVIEW_ATTRIBUTE } from "../../lib/ref-preview-card";
import { PHONE_THREAD_ATTRIBUTE } from "../../lib/timing-contract";
import { borderDefault } from "../../theme/shell-classes";
import type { MarginDrawer } from "../issue-page/margin-slot";
import { useDetailsFocusKeeper } from "./details-focus-keeper";

interface MarginThreadDialogProps {
  readonly children: ReactNode;
  readonly drawer: MarginDrawer | undefined;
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
      label="Thread"
      onClose={onClose}
      open={open}
      placement="full"
      restoreFocusTo={restoreFocusTo}
      {...{ [PHONE_THREAD_ATTRIBUTE]: "" }}
      {...(drawer === undefined ? {} : { [NO_HOVER_PREVIEW_ATTRIBUTE]: "" })}
    >
      {open ? (
        <>
          <header className={`flex items-center border-b px-4 py-3 ${borderDefault}`}>
            <Button onClick={onClose} pending={replySending} variant="ghost">
              Back
            </Button>
          </header>
          <ThreadBox drawer={drawer}>{children}</ThreadBox>
        </>
      ) : null}
    </AppDialog>
  );
}

function ThreadBox({
  children,
  drawer,
}: {
  children: ReactNode;
  drawer: MarginDrawer | undefined;
}): ReactNode {
  const box = useRef<HTMLDivElement>(null);
  useDetailsFocusKeeper(box, drawer !== undefined);
  useCloseOnLink(box, drawer !== undefined, () => drawer?.setOpen(false, "reader"));
  return (
    <div className="min-h-0 flex-1 overflow-y-auto px-4" ref={box} tabIndex={-1}>
      {children}
    </div>
  );
}
