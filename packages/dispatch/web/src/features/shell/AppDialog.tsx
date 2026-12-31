import { type ReactNode, useContext, useState } from "react";

import { usePanelParts } from "../../components/panel-parts-store";
import { AppDialogBody, type AppDialogProps } from "./AppDialogBody";
import { PanelShown } from "./KeptPanel";
import { pressedControl } from "./useDialog";
import { WaitingDialog } from "./WaitingDialog";

export function AppDialog(props: AppDialogProps): ReactNode {
  const shown = useContext(PanelShown);
  const parts = usePanelParts();
  const [waiting, setWaiting] = useState(parts === undefined);
  const [opener] = useState(() => (waiting ? pressedControl() : null));
  if (parts !== undefined && !waiting) return <AppDialogBody {...props} parts={parts} />;
  if (!shown) return null;
  const { backdrop, label, onClose, placement, width } = props;
  return (
    <WaitingDialog
      backdrop={backdrop}
      label={label}
      onArrive={() => setWaiting(false)}
      onClose={onClose}
      opener={opener}
      placement={placement}
      width={width}
    />
  );
}
