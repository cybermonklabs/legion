import { Dialog, DialogPopup } from "@legion/design/ui";
import type { FormEvent, ReactNode, RefObject } from "react";

import { textPrimaryOnSurface } from "../../theme/classes";
import { usePackageDialog } from "./useDialog";

export function ModalForm({
  children,
  initialFocusRef,
  onCancel,
  onSubmit,
  title,
}: {
  children: ReactNode;
  initialFocusRef?: RefObject<HTMLElement | null>;
  onCancel: () => void;
  onSubmit: (event: FormEvent<HTMLFormElement>) => void;
  title: string;
}): ReactNode {
  const dialog = usePackageDialog({ initialFocusRef, onClose: onCancel });
  return (
    <Dialog {...dialog.root}>
      <DialogPopup
        {...dialog.popup}
        aria-label={title}
        backdrop={50}
        className="space-y-3"
        placement="top"
        render={<form onSubmit={onSubmit} />}
        width="lg"
      >
        {/* biome-ignore lint/plugin: the titles of the app's dialogs are 16 px, a step the scale does not have */}
        <h2 className={`text-base font-semibold [overflow-wrap:anywhere] ${textPrimaryOnSurface}`}>
          {title}
        </h2>
        {children}
      </DialogPopup>
    </Dialog>
  );
}
