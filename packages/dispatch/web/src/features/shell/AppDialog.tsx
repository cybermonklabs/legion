import { type ReactNode, useContext, useState } from "react";

import { usePanelParts } from "../../components/panel-parts-store";
import { AppDialogBody, type AppDialogProps } from "./AppDialogBody";
import { PanelShown } from "./KeptPanel";
import { pressedControl } from "./useDialog";
import { type FailedDialogProps, WaitingDialog } from "./WaitingDialog";

export function AppDialog(props: AppDialogProps): ReactNode {
  const { backdrop, label, onClose, open = true, placement, width } = props;
  const parts = usePanelParts();
  const [waiting, setWaiting] = useState(parts === undefined);
  if (parts !== undefined && waiting && !open) setWaiting(false);
  if (parts !== undefined && !waiting) return <AppDialogBody {...props} parts={parts} />;
  if (!open) return null;
  return (
    <OneWait
      backdrop={backdrop}
      label={label}
      onArrive={() => setWaiting(false)}
      onClose={onClose}
      placement={placement}
      width={width}
    />
  );
}

function OneWait(props: FailedDialogProps & { onArrive: () => void }): ReactNode {
  const shown = useContext(PanelShown);
  const [opener] = useState(pressedControl);
  const [tabCameBack, setTabCameBack] = useState(false);
  if (!shown && !tabCameBack) setTabCameBack(true);
  return shown ? <WaitingDialog {...props} opener={opener} tabCameBack={tabCameBack} /> : null;
}
