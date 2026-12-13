import { Tooltip as BaseTooltip } from "@base-ui/react/tooltip";
import {
  Children,
  cloneElement,
  type ReactElement,
  type ReactNode,
  useCallback,
  useEffect,
  useId,
  useLayoutEffect,
  useRef,
  useState,
} from "react";
import { usePopupLayerClass } from "./overlay-layer";
import { TOOLTIP_POPUP_CLASS } from "./recipes";
import { useTooltips } from "./surface";

export interface TooltipProps {
  children: ReactElement<{
    id?: string;
    "aria-describedby"?: string;
    tabIndex?: number;
    href?: string;
    disabled?: boolean;
  }>;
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

/** Whether the keyboard focus can land on the trigger element itself: a link with an address,
 *  an enabled native control, `summary`, or any element whose caller set its `tabIndex`. A
 *  component's own element keeps whatever focus contract that component gives it. */
function triggerTakesFocus(trigger: TooltipProps["children"]): boolean {
  const { type, props } = trigger;
  if (typeof type !== "string" || props.tabIndex !== undefined) return true;
  if (type === "a") return props.href !== undefined;
  if (type === "button" || type === "input" || type === "select" || type === "textarea")
    return props.disabled !== true;
  return type === "summary";
}

/** Control roles whose element takes the focus only where it holds a `tabindex`, roving or not:
 *  without one it is reached through `aria-activedescendant`, and the focus stays elsewhere. */
const OWNER_ROLES =
  '[role="button"], [role="link"], [role="option"], [role="menuitem"], [role="menuitemradio"], [role="menuitemcheckbox"], [role="tab"], [role="treeitem"]';

/** A control inside a trigger, whose focus reaches the trigger as it bubbles and opens the
 *  tooltip there. */
const FOCUSABLE_INSIDE =
  'a[href], button:not([disabled]), input:not([disabled]):not([type="hidden"]), select:not([disabled]), textarea:not([disabled]), summary, [tabindex]:not([tabindex="-1"])';

/** Whether the keyboard focus lands on `element` as a control of its own. A label takes none:
 *  its field does. Nothing inside an inert subtree takes it. */
function takesFocus(element: Element): boolean {
  if (element.closest("[inert]") !== null) return false;
  if (element.matches("a[href], button:not([disabled]), summary")) return true;
  return element.hasAttribute("tabindex") && element.matches(OWNER_ROLES);
}

/** The control that holds the keyboard focus for a trigger no key focuses: the nearest one it is
 *  drawn inside (`around`), whose focus the tooltip hears, or the first one it holds, whose focus
 *  Base UI hears as it bubbles to the trigger. */
type FocusOwner = { readonly element: HTMLElement; readonly around: boolean };

function focusOwnerOf(trigger: HTMLElement): FocusOwner | null {
  for (let at = trigger.parentElement; at !== null; at = at.parentElement) {
    if (takesFocus(at)) return { element: at, around: true };
  }
  const inside = trigger.querySelector(FOCUSABLE_INSIDE);
  return inside instanceof HTMLElement && inside.closest("[inert]") === null
    ? { element: inside, around: false }
    : null;
}

/** The triggers drawn inside each focus owner. Of several, the first in the document opens on
 *  the owner's focus, so one focus opens one tooltip. */
const ownerClaims = new Map<HTMLElement, Set<HTMLElement>>();

function firstClaim(claims: ReadonlySet<HTMLElement>): HTMLElement | undefined {
  let first: HTMLElement | undefined;
  for (const claim of claims) {
    if (
      first === undefined ||
      first.compareDocumentPosition(claim) & Node.DOCUMENT_POSITION_PRECEDING
    )
      first = claim;
  }
  return first;
}

/** Adds `id` to the element's description, or takes only `id` away, keeping whatever else the
 *  description holds at that moment. */
function describe(element: Element, id: string, on: boolean): void {
  const ids = (element.getAttribute("aria-describedby") ?? "")
    .split(/\s+/)
    .filter((one) => one !== "" && one !== id);
  if (on) ids.push(id);
  if (ids.length === 0) element.removeAttribute("aria-describedby");
  else element.setAttribute("aria-describedby", ids.join(" "));
}

/** A focus change of an owner, as Base UI's own focus opening reports one. */
function focusChange(event: FocusEvent, trigger: Element): BaseTooltip.Root.ChangeEventDetails {
  const details: BaseTooltip.Root.ChangeEventDetails = {
    reason: "trigger-focus",
    event,
    trigger,
    isCanceled: false,
    isPropagationAllowed: false,
    cancel: () => {
      details.isCanceled = true;
    },
    allowPropagation: () => {
      details.isPropagationAllowed = true;
    },
    preventUnmountOnClose: () => {},
  };
  return details;
}

/** Whether the focus on `element` came from the keyboard, as Base UI's own focus opening asks. */
function focusVisible(element: Element): boolean {
  try {
    return element.matches(":focus-visible");
  } catch {
    return true;
  }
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
  const changeOpen = (next: boolean, details: BaseTooltip.Root.ChangeEventDetails) => {
    onOpenChange?.(next, details);
    if (!details.isCanceled && controlledOpen === undefined) setOpen(next);
  };
  const changeOpenRef = useRef(changeOpen);
  changeOpenRef.current = changeOpen;
  // A tooltip opens where the keyboard focus already goes. A plain element no key focuses opens
  // its tooltip on the focus of the control it is drawn inside, or of the control it holds, and
  // the focused control is what the tooltip describes. It takes no Tab stop of its own.
  const plain = !triggerTakesFocus(trigger);
  const triggerRef = useRef<HTMLElement | null>(null);
  const attachTrigger = useCallback((node: HTMLElement | null) => {
    triggerRef.current = node;
  }, []);
  const [owner, setOwner] = useState<FocusOwner | null>(null);
  // Read at every commit: the trigger's node, and the control around or inside it, can change
  // while the trigger stays plain and live.
  useLayoutEffect(() => {
    const element = triggerRef.current;
    const next = plain && live && element !== null ? focusOwnerOf(element) : null;
    setOwner((previous) =>
      previous?.element === next?.element && previous?.around === next?.around ? previous : next
    );
  });
  useEffect(() => {
    const triggerElement = triggerRef.current;
    if (owner === null || !owner.around || triggerElement === null) return;
    const { element } = owner;
    const claims = ownerClaims.get(element) ?? new Set<HTMLElement>();
    claims.add(triggerElement);
    ownerClaims.set(element, claims);
    const show = (event: FocusEvent) => {
      if (focusVisible(element) && firstClaim(claims) === triggerElement)
        changeOpenRef.current(true, focusChange(event, element));
    };
    const hide = (event: FocusEvent) => {
      if (firstClaim(claims) === triggerElement)
        changeOpenRef.current(false, focusChange(event, element));
    };
    element.addEventListener("focus", show);
    element.addEventListener("blur", hide);
    return () => {
      element.removeEventListener("focus", show);
      element.removeEventListener("blur", hide);
      claims.delete(triggerElement);
      if (claims.size === 0) ownerClaims.delete(element);
    };
  }, [owner]);
  useLayoutEffect(() => {
    if (owner === null || !(open && live)) return;
    const active = document.activeElement;
    // Around the trigger, the owner holds the focus. Inside it, the control that holds the focus
    // now is described, and with none of them focused (a pointer opened it) the trigger is.
    const triggerElement = triggerRef.current;
    const described = owner.around
      ? owner.element
      : active instanceof HTMLElement &&
          active !== triggerElement &&
          triggerElement?.contains(active)
        ? active
        : triggerElement;
    if (described === null) return;
    describe(described, popupId, true);
    return () => describe(described, popupId, false);
  }, [owner, open, live, popupId]);
  const descriptions = (trigger.props["aria-describedby"] ?? "")
    .split(/\s+/)
    .filter((id) => id !== "" && id !== popupId);
  if (open && live && owner === null) descriptions.push(popupId);
  // Render-element props win Base UI's merge. A composed trigger can key its DOM by its id,
  // so the tooltip must not replace that identity when it becomes enabled or disabled.
  const children = cloneElement(trigger, {
    id: trigger.props.id,
    ...(live ? undefined : { "data-trigger-disabled": undefined }),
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
        onOpenChange={changeOpen}
      >
        <BaseTooltip.Trigger
          disabled={!live}
          id={triggerId}
          ref={attachTrigger}
          render={children}
          delay={delay}
        />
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
