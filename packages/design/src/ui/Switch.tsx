import { Switch as BaseSwitch } from "@base-ui/react/switch";
import { useId } from "react";
import { CHOICE } from "./control-size";
import { heldEnter } from "./held-enter";
import { usePaletteMark } from "./PaletteScope";
import { passSendKey } from "./send-key";

export type SwitchProps = Omit<
  BaseSwitch.Root.Props,
  "children" | "className" | "nativeButton" | "render" | "style"
> & {
  readonly label: string;
};

export function Switch({ label, id, onKeyDown, ...props }: SwitchProps) {
  const ownId = useId();
  const controlId = id ?? ownId;
  const palette = usePaletteMark();
  return (
    <label {...palette} className={CHOICE} htmlFor={controlId}>
      <BaseSwitch.Root
        {...props}
        {...palette}
        className="relative inline-flex h-5 w-8 shrink-0 items-center rounded-full border border-border-strong bg-surface p-px data-[checked]:border-primary data-[checked]:bg-primary"
        data-design-focus=""
        id={controlId}
        nativeButton
        onKeyDown={passSendKey((event) => {
          onKeyDown?.(event);
          if (heldEnter(event)) event.preventDefault();
        })}
        render={<button type="button" />}
      >
        <BaseSwitch.Thumb
          {...palette}
          className="block size-4 rounded-full bg-text-muted data-[checked]:translate-x-3 data-[checked]:bg-on-primary forced-colors:bg-[CanvasText] forced-colors:data-[checked]:bg-[CanvasText]"
        />
      </BaseSwitch.Root>
      {label}
    </label>
  );
}
