import type { FormEvent, ReactNode, RefObject } from "react";

import { textPrimaryOnSurface } from "../../theme/classes";
import { AppDialog } from "./AppDialog";

export function ModalForm({
  children,
  initialFocusRef,
  noValidate,
  onCancel,
  onSubmit,
  title,
}: {
  children: ReactNode;
  initialFocusRef?: RefObject<HTMLElement | null>;
  noValidate?: boolean;
  onCancel: () => void;
  onSubmit: (event: FormEvent<HTMLFormElement>) => void;
  title: string;
}): ReactNode {
  return (
    <AppDialog
      backdrop={50}
      className="space-y-3"
      initialFocusRef={initialFocusRef}
      label={title}
      onClose={onCancel}
      placement="top"
      render={<form noValidate={noValidate} onSubmit={onSubmit} />}
      width="lg"
    >
      <h2 className={`text-xl font-semibold [overflow-wrap:anywhere] ${textPrimaryOnSurface}`}>
        {title}
      </h2>
      {children}
    </AppDialog>
  );
}
