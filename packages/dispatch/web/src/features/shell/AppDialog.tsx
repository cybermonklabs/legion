import { type ReactNode, useState } from "react";

import { usePanelParts } from "../../components/panel-parts-store";
import type { AppDialogProps } from "./AppDialogBody";
import { WaitingDialog } from "./WaitingDialog";

export function AppDialog(props: AppDialogProps): ReactNode {
  const parts = usePanelParts();
  const [waiting, setWaiting] = useState(parts === undefined);
  if (parts !== undefined && !waiting) return <parts.AppDialogBody {...props} />;
  return (
    <WaitingDialog label={props.label} onArrive={() => setWaiting(false)} onClose={props.onClose} />
  );
}
