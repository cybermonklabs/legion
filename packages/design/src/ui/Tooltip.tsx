import { Tooltip as BaseTooltip } from "@base-ui/react/tooltip";
import { cloneElement, type ReactElement, useId, useState } from "react";
import { TooltipPopup } from "./TooltipPopup";
import { useTooltipsOn } from "./TooltipsOff";

type Trigger = ReactElement<{
  "aria-describedby"?: string | undefined;
  "aria-label"?: string | undefined;
  "aria-labelledby"?: string | undefined;
  label?: string | undefined;
}>;

export interface TooltipProps {
  readonly label: string;
  readonly shortcut?: string;
  readonly children: Trigger;
}

export function Tooltip({ label, shortcut, children }: TooltipProps) {
  const on = useTooltipsOn();
  const popupId = useId();
  const [open, setOpen] = useState(false);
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
      <TooltipPopup id={popupId} label={label} shortcut={shortcut} />
    </BaseTooltip.Root>
  );
}
