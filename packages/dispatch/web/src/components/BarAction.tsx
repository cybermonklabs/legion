import { ToolbarButton, type ToolbarGlyphValue } from "@legion/design/ui";
import { type ReactNode, useState } from "react";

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
  readonly icon?: ToolbarGlyphValue;
  readonly label: string;
  readonly more?: boolean;
  readonly onPress: (opener?: HTMLElement) => void;
  readonly panel?: ViewPanelProps["children"];
  readonly refusal?: BarActionRefusal;
}

export function PanelAction({
  action: { label, onPress, refusal },
  appearance,
  children,
  panel,
  role,
  size,
}: {
  readonly action: BarActionProps;
  readonly panel: ViewPanelProps["children"];
  readonly role?: ViewPanelProps["role"];
  readonly size?: ControlSize;
} & (
  | {
      readonly appearance: Extract<PanelTriggerAppearance, { readonly kind: "bar" }>;
      readonly children?: never;
    }
  | {
      readonly appearance: Extract<PanelTriggerAppearance, { readonly kind: "class" }>;
      readonly children: ReactNode;
    }
)): ReactNode {
  const [open, setOpen] = useState(false);
  return (
    <ViewPanel
      align="right"
      {...(appearance.kind === "bar" ? { appearance, label } : { appearance, label: children })}
      ariaDisabled={refusal !== undefined}
      describedBy={refusal?.id}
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
        appearance={{
          kind: "bar",
          look: { filled, icon: iconOnly ? icon : undefined, lead: icon },
        }}
        panel={panel}
        size={size}
      />
    );
  }
  return (
    <ToolbarButton
      aria-describedby={refusal?.id}
      aria-pressed={action.checked}
      data-control={CONTROL.barAction}
      glyph={icon}
      glyphOnly={iconOnly}
      label={label}
      size={size}
      title={refusal?.words}
      tone={filled ? "filled" : "quiet"}
      {...heldPress(refusal !== undefined, onPress)}
    />
  );
}
