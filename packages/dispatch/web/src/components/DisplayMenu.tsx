import { Radio, RadioGroup } from "@legion/design/ui";
import type { ReactNode } from "react";

import { inputMethodKey } from "../hooks/inputMethodKey";
import { CONTROL, type ControlSize } from "./control-names";
import { PanelTrigger, type PanelTriggerAppearance } from "./PanelTrigger";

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
  readonly role?: "menuitem";
  readonly sections: readonly DisplayMenuSection[];
  readonly size?: ControlSize;
  readonly trigger?: ReactNode;
  readonly triggerClassName?: string;
}

function Choice({
  chosen,
  close,
  onChoose,
  onChosenPress,
  option,
}: {
  chosen: boolean;
  close: (() => void) | undefined;
  onChoose: (value: string) => void;
  onChosenPress: ((value: string) => void) | undefined;
  option: DisplayMenuOption;
}): ReactNode {
  const { detail, label, value } = option;
  const pressChosen = () => {
    onChosenPress?.(value);
    close?.();
  };
  return (
    <Radio
      detail={detail}
      label={label}
      onClick={chosen ? pressChosen : undefined}
      onKeyDown={
        close === undefined
          ? undefined
          : (event) => {
              if (inputMethodKey(event)) return;
              if (event.key === "Enter") {
                if (chosen) pressChosen();
                else onChoose(value);
              } else if (event.key === " " && chosen) {
                event.preventDefault();
                pressChosen();
              }
            }
      }
      value={value}
    />
  );
}

export function DisplayMenu({
  appearance,
  closeOnChoice = false,
  label,
  onOpenChange,
  open,
  openOnArrow,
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
      role={role}
      size={size}
    >
      {(close) =>
        sections.map((section) => {
          const choose = (value: string) => {
            section.onChange(value);
            if (closeOnChoice) close();
          };
          return (
            <RadioGroup
              key={section.id}
              label={section.label ?? label}
              labelHidden={section.label === undefined}
              layout="list"
              onValueChange={choose}
              value={section.value}
            >
              {section.options.map((option) => (
                <Choice
                  chosen={option.value === section.value}
                  close={closeOnChoice ? close : undefined}
                  key={option.value}
                  onChoose={choose}
                  onChosenPress={section.onChosenPress}
                  option={option}
                />
              ))}
            </RadioGroup>
          );
        })
      }
    </PanelTrigger>
  );
}
