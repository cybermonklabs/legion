import { Tooltip as BaseTooltip } from "@base-ui/react/tooltip";
import {
  type ComponentPropsWithRef,
  type ComponentType,
  cloneElement,
  lazy,
  type ReactElement,
  Suspense,
  useEffect,
  useId,
  useRef,
  useState,
} from "react";
import type { TooltipPopupProps } from "./TooltipPopup";
import { useTooltipsOn } from "./TooltipsOff";
import { importTooltipPopup } from "./tooltip-popup-loader";

const Popup = lazy<ComponentType<TooltipPopupProps>>(async () => {
  const module = await importTooltipPopup().catch(() => undefined);
  return { default: module?.TooltipPopup ?? (() => null) };
});
const OPEN_DELAY_MS = 300;
const CLOSE_DELAY_MS = 150;

/** Keep the focusable trigger mounted while the popup loads. */
export function DeferredTooltip({
  children,
  label,
  shortcut,
}: {
  readonly children: ReactElement<ComponentPropsWithRef<"span">>;
  readonly label: string;
  readonly shortcut?: string;
}) {
  const enabled = useTooltipsOn();
  const id = useId();
  const [anchor, setAnchor] = useState<HTMLSpanElement>();
  const [open, setOpen] = useState(false);
  const [popup, setPopup] = useState<HTMLDivElement | null>(null);
  const shown = open && popup !== null;
  const timer = useRef<number | undefined>(undefined);
  const focused = useRef(false);
  useEffect(() => () => window.clearTimeout(timer.current), []);

  function dismiss() {
    window.clearTimeout(timer.current);
    focused.current = false;
    setOpen(false);
    setAnchor(undefined);
  }

  function enter(target: HTMLSpanElement, delay: number) {
    window.clearTimeout(timer.current);
    setAnchor(target);
    if (delay === 0) setOpen(true);
    else timer.current = window.setTimeout(() => setOpen(true), delay);
  }

  function leave() {
    if (focused.current) return;
    window.clearTimeout(timer.current);
    timer.current = window.setTimeout(dismiss, CLOSE_DELAY_MS);
  }

  if (!enabled) return children;
  const describedBy = children.props["aria-describedby"];
  return (
    <>
      {cloneElement(children, {
        "aria-describedby": shown ? [describedBy, id].filter(Boolean).join(" ") : describedBy,
        onBlur: (event) => {
          dismiss();
          children.props.onBlur?.(event);
        },
        onClick: (event) => {
          dismiss();
          children.props.onClick?.(event);
        },
        onFocus: (event) => {
          children.props.onFocus?.(event);
          if (!event.currentTarget.matches(":focus-visible")) return;
          focused.current = true;
          enter(event.currentTarget, 0);
        },
        onKeyDown: (event) => {
          children.props.onKeyDown?.(event);
          if (event.defaultPrevented) return;
          if (event.key !== "Escape" || event.nativeEvent.isComposing) return;
          // Cancel a pending load too, but only a mounted popup owns Escape.
          dismiss();
          if (shown) {
            event.preventDefault();
            event.stopPropagation();
          }
        },
        onPointerEnter: (event) => {
          children.props.onPointerEnter?.(event);
          if (!focused.current && (event.pointerType === "mouse" || event.pointerType === "pen")) {
            enter(event.currentTarget, OPEN_DELAY_MS);
          }
        },
        onPointerLeave: (event) => {
          leave();
          children.props.onPointerLeave?.(event);
        },
      })}
      {anchor === undefined ? null : (
        <BaseTooltip.Root
          onOpenChange={(next, details) => {
            if (next) return;
            if (details.reason === "escape-key" && !shown) {
              details.cancel();
              details.allowPropagation();
            }
            dismiss();
          }}
          open={open}
        >
          <Suspense fallback={null}>
            <Popup
              anchor={anchor}
              popupRef={setPopup}
              id={id}
              label={label}
              shortcut={shortcut}
              onPointerEnter={() => window.clearTimeout(timer.current)}
              onPointerLeave={leave}
            />
          </Suspense>
        </BaseTooltip.Root>
      )}
    </>
  );
}
