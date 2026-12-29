import { type ReactNode, useState } from "react";

import { barButton } from "./bar-look";
import { CONTROL, type ControlSize } from "./control-names";
import { heldPress } from "./held-press";
import type { PanelTriggerAppearance } from "./PanelTrigger";
import { ViewPanel, type ViewPanelProps } from "./ViewPanel";

export interface BarActionRefusal {
  readonly id: string;
  readonly words: string;
}

export interface BarActionProps {
  readonly checked?: boolean;
  readonly icon: ReactNode;
  readonly label: string;
  readonly more?: boolean;
  readonly onPress: (opener?: HTMLElement) => void;
  readonly panel?: ViewPanelProps["children"];
  readonly refusal?: BarActionRefusal;
}

function face(icon: ReactNode, label: string, iconOnly: boolean): ReactNode {
  if (iconOnly) return icon;
  return (
    <>
      {icon}
      {label}
    </>
  );
}

export function PanelAction({
  action: { label, onPress, refusal },
  appearance,
  panel,
  role,
  shown,
  size,
}: {
  readonly action: BarActionProps;
  readonly appearance: PanelTriggerAppearance;
  readonly panel: ViewPanelProps["children"];
  readonly role?: ViewPanelProps["role"];
  readonly shown: ReactNode;
  readonly size?: ControlSize;
}): ReactNode {
  const [open, setOpen] = useState(false);
  return (
    <ViewPanel
      align="right"
      appearance={appearance}
      ariaDisabled={refusal !== undefined}
      describedBy={refusal?.id}
      label={shown}
      onOpenChange={(next) => {
        if (next) onPress();
        setOpen(next);
      }}
      open={open}
      role={role}
      size={size}
      title={label}
      tooltip={refusal?.words}
    >
      {panel}
    </ViewPanel>
  );
}

export function BarAction({
  filled = false,
  iconOnly = false,
  size = "comfortable",
  ...action
}: BarActionProps & {
  readonly filled?: boolean;
  readonly iconOnly?: boolean;
  readonly size?: ControlSize;
}): ReactNode {
  const { icon, label, onPress, panel, refusal } = action;
  if (panel !== undefined) {
    return (
      <PanelAction
        action={action}
        appearance={{ kind: "bar", look: { filled, icon: iconOnly ? icon : undefined } }}
        panel={panel}
        shown={face(icon, label, iconOnly)}
        size={size}
      />
    );
  }
  return (
    <button
      aria-describedby={refusal?.id}
      aria-label={iconOnly ? label : undefined}
      aria-pressed={action.checked}
      className={barButton(size, filled ? "filled" : "quiet", iconOnly)}
      data-control={CONTROL.barAction}
      title={refusal?.words ?? (iconOnly ? label : undefined)}
      type="button"
      {...heldPress(refusal !== undefined, onPress)}
    >
      {face(icon, label, iconOnly)}
    </button>
  );
}
