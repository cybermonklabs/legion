import { type ReactNode, useContext, useState } from "react";

import { usePanelParts } from "../../components/panel-parts-store";
import { AppDialogBody, type AppDialogProps } from "./AppDialogBody";
import { PanelShown } from "./KeptPanel";
import { WaitingDialog } from "./WaitingDialog";

export function AppDialog(props: AppDialogProps): ReactNode {
  const { open = true } = props;
  const shown = useContext(PanelShown);
  const parts = usePanelParts();
  const [waiting, setWaiting] = useState(parts === undefined);
  if (parts !== undefined && !waiting) return <AppDialogBody {...props} parts={parts} />;
  if (!open || !shown) return null;
  return (
    <WaitingDialog label={props.label} onArrive={() => setWaiting(false)} onClose={props.onClose} />
  );
}
