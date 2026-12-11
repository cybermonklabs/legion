import { Tooltip as BaseTooltip } from "@base-ui/react/tooltip";
import { Children, cloneElement, type ReactElement, type ReactNode, useId, useState } from "react";
import { TOOLTIP_POPUP_CLASS } from "./recipes";
import { useTooltips } from "./surface";

export interface TooltipProps {
  children: ReactElement<{ id?: string; "aria-describedby"?: string }>;
  content: ReactNode;
  disabled?: boolean;
  delay?: number;
  open?: boolean;
  defaultOpen?: boolean;
  onOpenChange?: BaseTooltip.Root.Props["onOpenChange"];
}

/** A surface that forbids tooltips receives the original trigger, with no added attributes. */
export function Tooltip(props: TooltipProps) {
  const tooltipsAllowed = useTooltips();
  const { content } = props;
  if (
    !tooltipsAllowed ||
    props.disabled ||
    content === false ||
    content === null ||
    content === undefined ||
    (typeof content === "string" && content.trim() === "") ||
    Children.count(content) === 0
  )
    return props.children;
  return <AllowedTooltip {...props} />;
}

function AllowedTooltip({
  children: trigger,
  content,
  delay = 300,
  open: controlledOpen,
  defaultOpen = false,
  onOpenChange,
}: TooltipProps) {
  const popupId = useId();
  const triggerId = trigger.props.id ?? `${popupId}-trigger`;
  const [uncontrolledOpen, setOpen] = useState(defaultOpen);
  const open = controlledOpen ?? uncontrolledOpen;
  const descriptions = (trigger.props["aria-describedby"] ?? "")
    .split(/\s+/)
    .filter((id) => id !== "" && id !== popupId);
  if (open) descriptions.push(popupId);
  // Render-element props win Base UI's merge, so put the complete description on that element.
  const children = cloneElement(trigger, {
    "aria-describedby": descriptions.join(" ") || undefined,
  });
  return (
    <BaseTooltip.Provider delay={delay}>
      <BaseTooltip.Root
        open={open}
        triggerId={triggerId}
        onOpenChange={(next, details) => {
          onOpenChange?.(next, details);
          if (!details.isCanceled && controlledOpen === undefined) setOpen(next);
        }}
      >
        <BaseTooltip.Trigger id={triggerId} render={children} delay={delay} />
        <BaseTooltip.Portal>
          <BaseTooltip.Positioner sideOffset={4} className="z-popup">
            <BaseTooltip.Popup
              role="tooltip"
              id={popupId}
              data-anchored-panel=""
              className={`${TOOLTIP_POPUP_CLASS} z-popup`}
            >
              {content}
            </BaseTooltip.Popup>
          </BaseTooltip.Positioner>
        </BaseTooltip.Portal>
      </BaseTooltip.Root>
    </BaseTooltip.Provider>
  );
}
