import { Tooltip as BaseTooltip } from "@base-ui/react/tooltip";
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
  import("./TooltipPopup").then(({ TooltipPopup }) => ({ default: TooltipPopup }))
);
const OPEN_DELAY_MS = 300;
const CLOSE_DELAY_MS = 150;

/** A tooltip on a plain, focusable span. Keep the trigger mounted while its popup loads. */
export function DeferredTooltip({
  children,
  label,
}: {
  readonly children: ReactElement<ComponentPropsWithRef<"span">>;
  readonly label: string;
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
        onBlur: dismiss,
        onClick: dismiss,
        onFocus: (event) => {
          if (!event.currentTarget.matches(":focus-visible")) return;
          focused.current = true;
          enter(event.currentTarget, 0);
        },
        onKeyDown: (event) => {
          if (event.key !== "Escape" || !open || event.nativeEvent.isComposing) return;
          // The first Escape belongs to the tooltip, before the Inbox's list shortcut.
          event.preventDefault();
          event.stopPropagation();
          dismiss();
        },
        onPointerEnter: (event) => {
          if (event.pointerType === "mouse" || event.pointerType === "pen") {
            enter(event.currentTarget, OPEN_DELAY_MS);
          }
        },
        onPointerLeave: leave,
      })}
      {anchor === undefined ? null : (
        <BaseTooltip.Root
          onOpenChange={(next) => {
            if (!next) dismiss();
          }}
          open={open}
        >
          <Suspense fallback={null}>
            <Popup
              anchor={anchor}
              id={id}
              label={label}
              onPointerEnter={() => window.clearTimeout(timer.current)}
              onPointerLeave={leave}
            />
          </Suspense>
        </BaseTooltip.Root>
      )}
    </>
  );
}
