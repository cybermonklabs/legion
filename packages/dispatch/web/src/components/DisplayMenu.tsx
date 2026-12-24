import { type ComponentType, type ReactNode, useEffect, useId, useRef } from "react";

import { inputMethodKey } from "../hooks/inputMethodKey";
import { selectedCardBg, textMutedOnCanvas } from "../theme/classes";
import {
  focusVisibleRing,
  textSecondaryOnCanvas,
  textSecondaryOnSurface,
} from "../theme/shell-classes";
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
  readonly optionClassName?: string;
  readonly renderPanel?: ComponentType<Omit<DisplayMenuProps, "renderPanel">>;
  readonly role?: "menuitem";
  readonly sections: readonly DisplayMenuSection[];
  readonly size?: ControlSize;
  readonly trigger?: ReactNode;
  readonly triggerClassName?: string;
}

function Choice({
  chosen,
  close,
  detail,
  group,
  height,
  label,
  onChoose,
  onChosenPress,
  value,
}: {
  chosen: boolean;
  close: (() => void) | undefined;
  detail: ReactNode;
  group: string;
  height: string;
  label: string;
  onChoose: (value: string) => void;
  onChosenPress: ((value: string) => void) | undefined;
  value: string;
}): ReactNode {
  const radio = useRef<HTMLInputElement>(null);
  const opensHere = close !== undefined && chosen;
  useEffect(() => {
    if (opensHere) radio.current?.focus();
  }, [opensHere]);
  const pressChosen = () => {
    onChosenPress?.(value);
    close?.();
  };
  const choose = () => {
    onChoose(value);
    close?.();
  };
  return (
    <label
      className={`flex ${height} w-full cursor-pointer items-center gap-2 rounded px-2 text-left text-sm ${
        chosen ? `font-semibold ${selectedCardBg} ${textSecondaryOnSurface}` : textSecondaryOnCanvas
      }`}
    >
      <input
        checked={chosen}
        className={`size-4 shrink-0 outline-none focus-visible:ring-2 ${focusVisibleRing}`}
        name={group}
        onChange={choose}
        onClick={chosen ? pressChosen : undefined}
        onKeyDown={
          close === undefined
            ? undefined
            : (event) => {
                if (inputMethodKey(event)) return;
                if (event.key === "Enter") {
                  event.preventDefault();
                  if (chosen) pressChosen();
                  else choose();
                } else if (event.key === " " && chosen) {
                  event.preventDefault();
                  pressChosen();
                }
              }
        }
        ref={radio}
        type="radio"
        value={value}
      />
      {label}
      {detail === undefined ? null : <> {detail}</>}
    </label>
  );
}

export function DisplayMenu({ renderPanel: Panel, ...props }: DisplayMenuProps): ReactNode {
  return Panel === undefined ? <RadioDisplayMenu {...props} /> : <Panel {...props} />;
}

function RadioDisplayMenu({
  appearance,
  closeOnChoice = false,
  label,
  onOpenChange,
  open,
  openOnArrow,
  optionClassName = "min-h-11",
  role,
  sections,
  size,
  trigger,
  triggerClassName,
}: DisplayMenuProps): ReactNode {
  const id = useId();
  const triggerAppearance: PanelTriggerAppearance | undefined =
    appearance ??
    (triggerClassName === undefined ? undefined : { className: triggerClassName, kind: "class" });
  return (
    <PanelTrigger
      align={role === undefined ? "left" : "right"}
      appearance={triggerAppearance}
      control={CONTROL.displayMenu}
      handOffOnPress={!closeOnChoice}
      label={trigger ?? label}
      onOpenChange={onOpenChange}
      open={open}
      openOnArrow={openOnArrow}
      panelLabel={label}
      pressClosesToTrigger={closeOnChoice}
      role={role}
      size={size}
    >
      {(close) =>
        sections.map((section) => (
          <fieldset className="py-1" key={section.id}>
            {section.label === undefined ? null : (
              <legend className={`px-2 pb-1 text-xs font-semibold ${textMutedOnCanvas}`}>
                {section.label}
              </legend>
            )}
            {section.options.map((option) => (
              <Choice
                chosen={option.value === section.value}
                close={closeOnChoice ? close : undefined}
                detail={option.detail}
                group={`${id}-${section.id}`}
                height={optionClassName}
                key={option.value}
                label={option.label}
                onChoose={section.onChange}
                onChosenPress={section.onChosenPress}
                value={option.value}
              />
            ))}
          </fieldset>
        ))
      }
    </PanelTrigger>
  );
}
