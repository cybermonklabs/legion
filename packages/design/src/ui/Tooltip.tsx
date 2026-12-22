import { Tooltip as BaseTooltip } from "@base-ui/react/tooltip";
import { cloneElement, type ReactElement, useId, useState } from "react";
import { Kbd } from "./Kbd";
import { usePopupLayer } from "./layers";
import { useTooltipsOn } from "./TooltipsOff";

/** The trigger's props Tooltip reads: its own description, and its own name, which an
 *  `IconButton` gives as `label`. */
type Trigger = ReactElement<{
  "aria-describedby"?: string | undefined;
  "aria-label"?: string | undefined;
  "aria-labelledby"?: string | undefined;
  label?: string | undefined;
}>;

export interface TooltipProps {
  readonly label: string;
  /** The key that does what the trigger does, drawn beside the label. */
  readonly shortcut?: string;
  /** One control that takes the focus, such as a `Button` or an `IconButton`. */
  readonly children: Trigger;
}

/** Opens on a fine pointer's hover and on keyboard focus. The open popup is a `tooltip`, and the
 *  trigger's description names it. Inside `TooltipsOff` only the trigger is drawn, and a trigger
 *  with no name of its own (`aria-label`, `aria-labelledby` or an `IconButton`'s `label`) takes
 *  the label as its name. */
export function Tooltip({ label, shortcut, children }: TooltipProps) {
  const on = useTooltipsOn();
  const popupId = useId();
  const [open, setOpen] = useState(false);
  const placement = usePopupLayer();
  const trigger = children.props;
  if (!on) {
    const named =
      trigger["aria-label"] !== undefined ||
      trigger["aria-labelledby"] !== undefined ||
      trigger.label !== undefined;
    return named ? children : cloneElement(children, { "aria-label": label });
  }
  const description = [trigger["aria-describedby"], open ? popupId : undefined]
    .filter((id) => id !== undefined)
    .join(" ");
  return (
    <BaseTooltip.Root onOpenChange={setOpen} open={open}>
      <BaseTooltip.Trigger
        delay={300}
        render={cloneElement(children, {
          "aria-describedby": description === "" ? undefined : description,
        })}
      />
      <BaseTooltip.Portal container={placement.container}>
        <BaseTooltip.Positioner className={placement.layer} sideOffset={4}>
          <BaseTooltip.Popup
            className="flex items-center gap-2 rounded-lg border border-border bg-surface px-2 py-1 text-xs text-text"
            id={popupId}
            role="tooltip"
          >
            {label}
            {shortcut === undefined ? null : <Kbd>{shortcut}</Kbd>}
          </BaseTooltip.Popup>
        </BaseTooltip.Positioner>
      </BaseTooltip.Portal>
    </BaseTooltip.Root>
  );
}
