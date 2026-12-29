import type { ReactNode } from "react";

import { CONTROL, type ControlSize } from "./control-names";
import type { DisplayChoicesProps } from "./DisplayChoices";
import { PanelTrigger, type PanelTriggerAppearance, type PanelTriggerProps } from "./PanelTrigger";
import { usePanelParts } from "./panel-parts-store";

export interface DisplayMenuOption {
  readonly detail?: ReactNode;
  readonly label: string;
  readonly value: string;
}

export interface DisplayMenuSection {
  readonly id: string;
  readonly label?: string;
  readonly onChange: (value: string) => void;
  readonly onChosenPress?: (value: string) => void;
  readonly options: readonly DisplayMenuOption[];
  readonly value: string;
}

export interface DisplayMenuProps {
  readonly appearance?: PanelTriggerAppearance;
  readonly closeOnChoice?: boolean;
  readonly label: string;
  readonly onOpenChange: (open: boolean) => void;
  readonly open: boolean;
  readonly openOnArrow?: boolean;
  readonly returnFocusRef?: PanelTriggerProps["returnFocusRef"];
  readonly role?: "menuitem";
  readonly sections: readonly DisplayMenuSection[];
  readonly size?: ControlSize;
  readonly trigger?: ReactNode;
  readonly triggerClassName?: string;
}

function LoadedChoices(props: DisplayChoicesProps): ReactNode {
  const parts = usePanelParts();
  return parts === undefined ? null : <parts.DisplayChoices {...props} />;
}

export function DisplayMenu({
  appearance,
  closeOnChoice = false,
  label,
  onOpenChange,
  open,
  openOnArrow,
  returnFocusRef,
  role,
  sections,
  size,
  trigger,
  triggerClassName,
}: DisplayMenuProps): ReactNode {
  const face =
    appearance?.kind === "bar"
      ? { appearance, label }
      : {
          appearance:
            appearance ??
            (triggerClassName === undefined
              ? undefined
              : ({ className: triggerClassName, kind: "class" } as const)),
          label: trigger ?? label,
        };
  return (
    <PanelTrigger
      align={role === undefined ? "left" : "right"}
      {...face}
      control={CONTROL.displayMenu}
      handOffOnPress={!closeOnChoice}
      onOpenChange={onOpenChange}
      open={open}
      openOnArrow={openOnArrow}
      panelLabel={label}
      returnFocusRef={returnFocusRef}
      role={role}
      size={size}
    >
      {(close) => (
        <LoadedChoices
          close={closeOnChoice ? close : undefined}
          label={label}
          sections={sections}
        />
      )}
    </PanelTrigger>
  );
}
