import { Toggle } from "@base-ui/react/toggle";
import { ToggleGroup } from "@base-ui/react/toggle-group";
import { SEGMENTED_ITEM_CLASS, SEGMENTED_LIST_CLASS } from "./recipes";

export type SegmentedProps<Value extends string = string> = Omit<
  ToggleGroup.Props<Value>,
  "value" | "defaultValue" | "onValueChange" | "multiple" | "className"
> & {
  value?: Value;
  defaultValue?: Value;
  onValueChange?: (value: Value, details: ToggleGroup.ChangeEventDetails) => void;
  className?: string;
};
export type SegmentedItemProps<Value extends string = string> = Omit<
  Toggle.Props<Value>,
  "className" | "pressed" | "defaultPressed" | "onPressedChange" | "value"
> & {
  value: Value;
  className?: string;
};

/** Base UI's single-selection toggle group supplies roving arrows, Home and End. */
export function Segmented<Value extends string = string>({
  value,
  defaultValue,
  onValueChange,
  className,
  ...props
}: SegmentedProps<Value>) {
  return (
    <ToggleGroup
      {...props}
      multiple={false}
      value={value === undefined ? undefined : [value]}
      defaultValue={defaultValue === undefined ? undefined : [defaultValue]}
      onValueChange={(next, details) => {
        const selected = next[0];
        if (selected === undefined) details.cancel();
        else onValueChange?.(selected, details);
      }}
      className={[SEGMENTED_LIST_CLASS, className].filter(Boolean).join(" ")}
    />
  );
}

export function SegmentedItem<Value extends string = string>({
  className,
  ...props
}: SegmentedItemProps<Value>) {
  return (
    <Toggle {...props} className={[SEGMENTED_ITEM_CLASS, className].filter(Boolean).join(" ")} />
  );
}
