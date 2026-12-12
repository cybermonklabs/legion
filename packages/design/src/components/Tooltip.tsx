import { Tooltip as BaseTooltip } from "@base-ui/react/tooltip";
import { Children, cloneElement, type ReactElement, type ReactNode, useId, useState } from "react";
import { usePopupLayerClass } from "./overlay-layer";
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
  /** Keeps the trigger's element, ref and focus while the content comes and goes: with no
   *  content, or `disabled`, the trigger stays inside a disabled Base UI tooltip, which opens
   *  nothing and adds no attribute to it, rather than being drawn bare. */
  keepTrigger?: boolean;
}

/** A surface that forbids tooltips receives the original trigger, with no added attributes. */
export function Tooltip(props: TooltipProps) {
  const tooltipsAllowed = useTooltips();
  const { content } = props;
  if (!tooltipsAllowed) return props.children;
  const live = !(
    props.disabled ||
    content === false ||
    content === null ||
    content === undefined ||
    (typeof content === "string" && content.trim() === "") ||
    Children.count(content) === 0
  );
  if (!live && !props.keepTrigger) return props.children;
  return <AllowedTooltip {...props} live={live} />;
}

function AllowedTooltip({
  children: trigger,
  content,
  delay = 300,
  live,
  open: controlledOpen,
  defaultOpen = false,
  onOpenChange,
}: TooltipProps & { live: boolean }) {
  const layer = usePopupLayerClass();
  const popupId = useId();
  const triggerId = trigger.props.id ?? `${popupId}-trigger`;
  const [uncontrolledOpen, setOpen] = useState(defaultOpen);
  const open = controlledOpen ?? uncontrolledOpen;
  const descriptions = (trigger.props["aria-describedby"] ?? "")
    .split(/\s+/)
    .filter((id) => id !== "" && id !== popupId);
  if (open && live) descriptions.push(popupId);
  // Render-element props win Base UI's merge, so put the complete description on that element.
  // A disabled trigger also keeps its own id there and drops Base UI's disabled marker.
  const children = cloneElement(trigger, {
    ...(live ? undefined : { id: trigger.props.id, "data-trigger-disabled": undefined }),
    "aria-describedby": descriptions.join(" ") || undefined,
  });
  // `open` stays as it is while disabled: Base UI then closes an open tooltip through
  // `onOpenChange`, so an uncontrolled tooltip does not open again when its content returns.
  // The trigger takes `disabled` too: Root passes its own on in a layout effect, after the
  // render that changes it.
  return (
    <BaseTooltip.Provider delay={delay}>
      <BaseTooltip.Root
        disabled={!live}
        open={open}
        triggerId={triggerId}
        onOpenChange={(next, details) => {
          onOpenChange?.(next, details);
          if (!details.isCanceled && controlledOpen === undefined) setOpen(next);
        }}
      >
        <BaseTooltip.Trigger disabled={!live} id={triggerId} render={children} delay={delay} />
        <BaseTooltip.Portal>
          <BaseTooltip.Positioner sideOffset={4} className={layer}>
            <BaseTooltip.Popup
              role="tooltip"
              id={popupId}
              data-anchored-panel=""
              className={`${TOOLTIP_POPUP_CLASS} ${layer}`}
            >
              {content}
            </BaseTooltip.Popup>
          </BaseTooltip.Positioner>
        </BaseTooltip.Portal>
      </BaseTooltip.Root>
    </BaseTooltip.Provider>
  );
}
