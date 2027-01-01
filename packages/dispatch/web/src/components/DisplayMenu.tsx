import type { ReactNode } from "react";

import type { CountSignalLine } from "./CountSignal";
import { CONTROL, type ControlSize } from "./control-names";
import type { DisplayChoicesProps } from "./DisplayChoices";
import { PanelTrigger, type PanelTriggerAppearance } from "./PanelTrigger";
import { usePanelParts } from "./panel-parts-store";

export interface DisplayMenuOption {
  readonly detail?: CountSignalLine | string;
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
  readonly children?: ReactNode;
  readonly closeOnChoice?: boolean;
  readonly footer?: ReactNode;
  readonly label: string;
  readonly onOpenChange: (open: boolean) => void;
  readonly open: boolean;
  readonly openOnArrow?: boolean;
  readonly sections: readonly DisplayMenuSection[];
  readonly size?: ControlSize;
  readonly triggerClassName?: string;
}

function LoadedChoices(props: DisplayChoicesProps): ReactNode {
  const parts = usePanelParts();
  return parts === undefined ? null : <parts.DisplayChoices {...props} />;
}

export function DisplayMenu({
  appearance,
  children,
  closeOnChoice = false,
  footer,
  label,
  onOpenChange,
  open,
  openOnArrow,
  sections,
  size,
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
          label: children ?? label,
        };
  return (
    <PanelTrigger
      align={appearance?.kind === "item" ? "right" : "left"}
      {...face}
      control={CONTROL.displayMenu}
      handOffOnPress={!closeOnChoice}
      onOpenChange={onOpenChange}
      open={open}
      openOnArrow={openOnArrow}
      panelLabel={label}
      size={size}
    >
      {(close) => (
        <>
          <LoadedChoices
            close={closeOnChoice ? close : undefined}
            label={label}
            sections={sections}
          />
          {footer}
        </>
      )}
    </PanelTrigger>
  );
}
