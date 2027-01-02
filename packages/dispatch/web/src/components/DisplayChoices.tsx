import { Radio, RadioGroup } from "@legion/design/ui";
import type { ReactNode } from "react";

import { inputMethodKey } from "../hooks/inputMethodKey";
import { CountSignal } from "./CountSignal";
import type { DisplayMenuOption, DisplayMenuSection } from "./DisplayMenu";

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
      detail={
        detail === undefined || typeof detail === "string" ? detail : <CountSignal {...detail} />
      }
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

export interface DisplayChoicesProps {
  readonly close: (() => void) | undefined;
  readonly label: string;
  readonly sections: readonly DisplayMenuSection[];
}

export function DisplayChoices({ close, label, sections }: DisplayChoicesProps): ReactNode {
  return sections.map((section) => {
    const choose = (value: string) => {
      section.onChange(value);
      close?.();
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
            close={close}
            key={option.value}
            onChoose={choose}
            onChosenPress={section.onChosenPress}
            option={option}
          />
        ))}
      </RadioGroup>
    );
  });
}
