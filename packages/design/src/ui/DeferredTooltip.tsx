import {
  type ComponentPropsWithRef,
  cloneElement,
  lazy,
  type ReactElement,
  Suspense,
  useEffect,
  useId,
  useRef,
  useState,
} from "react";
import { useTooltipsOn } from "./TooltipsOff";

const Popup = lazy(() =>
  import("./TooltipPopup").then(({ AnchoredTooltip }) => ({ default: AnchoredTooltip }))
);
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
        "aria-describedby": open ? [describedBy, id].filter(Boolean).join(" ") : describedBy,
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
          if (event.key !== "Escape" || !open || event.nativeEvent.isComposing) return;
          // The first Escape belongs to the tooltip, before the Inbox's list shortcut.
          event.preventDefault();
          event.stopPropagation();
          dismiss();
        },
        onPointerEnter: (event) => {
          children.props.onPointerEnter?.(event);
          if (event.pointerType === "mouse" || event.pointerType === "pen") {
            enter(event.currentTarget, OPEN_DELAY_MS);
          }
        },
        onPointerLeave: (event) => {
          leave();
          children.props.onPointerLeave?.(event);
        },
      })}
      {anchor === undefined ? null : (
        <Suspense fallback={null}>
          <Popup
            anchor={anchor}
            id={id}
            label={label}
            shortcut={shortcut}
            onDismiss={dismiss}
            onPointerEnter={() => window.clearTimeout(timer.current)}
            onPointerLeave={leave}
            open={open}
          />
        </Suspense>
      )}
    </>
  );
}
