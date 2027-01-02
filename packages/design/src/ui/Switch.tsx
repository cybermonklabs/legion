import { Switch as BaseSwitch } from "@base-ui/react/switch";
import { useId } from "react";
import { ON_PAPER } from "./choice-look";
import { SWITCH_CHOICE } from "./control-size";
import { isHeld } from "./held";
import { usePaletteMark } from "./PaletteScope";
import { pressOnce } from "./press-once";
import { passSendKey } from "./send-key";

export type SwitchProps = Omit<
  BaseSwitch.Root.Props,
  "children" | "className" | "nativeButton" | "render" | "style"
> & {
  readonly label: string;
};

export function Switch({ label, id, onClick, onKeyDown, ...props }: SwitchProps) {
  const ownId = useId();
  const controlId = id ?? ownId;
  const palette = usePaletteMark();
  const held = isHeld(props);
  return (
    <label {...palette} className={SWITCH_CHOICE} htmlFor={controlId}>
      <BaseSwitch.Root
        {...props}
        {...palette}
        className={`${ON_PAPER} relative inline-flex h-5 w-8 shrink-0 items-center before:invisible before:w-0 before:overflow-hidden before:content-['x'] rounded-full border border-border-strong bg-surface p-px disabled:cursor-default disabled:opacity-60 aria-disabled:cursor-default aria-disabled:opacity-60 data-[checked]:border-primary data-[checked]:bg-primary`}
        data-design-choice=""
        data-design-focus=""
        id={controlId}
        nativeButton
        onClick={held ? undefined : onClick}
        onKeyDown={passSendKey(pressOnce(onKeyDown))}
        readOnly={held}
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
