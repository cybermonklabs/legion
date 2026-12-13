import { Tooltip as BaseTooltip } from "@base-ui/react/tooltip";
import {
  Children,
  cloneElement,
  type ReactElement,
  type ReactNode,
  type RefObject,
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
  /** Uses the caller's existing focus owner, without adding a keyboard stop. Refs are read
   *  after every commit so replacing their node does not leave a tooltip on the old owner. */
  keyboardOwner?: HTMLElement | RefObject<HTMLElement | null> | null;
  /** An active-descendant item claims its shared keyboard owner only while it is current. */
  keyboardOwnerActive?: boolean;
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
type FocusOwner = {
  readonly element: HTMLElement;
  readonly around: boolean;
  readonly trigger: HTMLElement;
};

function focusOwnerOf(trigger: HTMLElement): FocusOwner | null {
  for (let at = trigger.parentElement; at !== null; at = at.parentElement) {
    if (takesFocus(at)) return { element: at, around: true, trigger };
  }
  const inside = trigger.querySelector(FOCUSABLE_INSIDE);
  return inside instanceof HTMLElement && inside.closest("[inert]") === null
    ? { element: inside, around: false, trigger }
    : null;
}

/** An owner that left the page, went inert or was disabled holds no focus to describe. */
function availableOwner(element: HTMLElement): boolean {
  return (
    element.isConnected && element.closest("[inert]") === null && !element.matches(":disabled")
  );
}

/** The triggers drawn inside each focus owner, each with its close. Of several, the first in the
 *  document opens on the owner's focus, so one focus opens one tooltip; a pointer opening one
 *  closes the others. */
type OwnerReason = "trigger-focus" | "trigger-hover";
type OwnerChange<R extends OwnerReason> = Extract<
  BaseTooltip.Root.ChangeEventDetails,
  { reason: R }
>;
type CloseClaim = (event: OwnerChange<"trigger-hover">["event"]) => void;
const ownerClaims = new Map<HTMLElement, Map<HTMLElement, CloseClaim>>();

function firstClaim(claims: ReadonlyMap<HTMLElement, unknown>): HTMLElement | undefined {
  let first: HTMLElement | undefined;
  for (const claim of claims.keys()) {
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

/** A change of an owner, as Base UI's own focus or hover opening reports one. */
function ownerChange<R extends OwnerReason>(
  event: OwnerChange<R>["event"],
  trigger: Element,
  reason: R
): OwnerChange<R> {
  const details = {
    reason,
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
  return details as OwnerChange<R>;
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
  keyboardOwner,
  keyboardOwnerActive = true,
}: TooltipProps & { live: boolean }) {
  const layer = usePopupLayerClass();
  const popupId = useId();
  const triggerId = trigger.props.id ?? `${popupId}-trigger`;
  const [uncontrolledOpen, setOpen] = useState(defaultOpen);
  const [keyboardTarget, setKeyboardTarget] = useState<HTMLElement | null>(null);
  const keyboardTargetRef = useRef(keyboardTarget);
  keyboardTargetRef.current = keyboardTarget;
  const open = controlledOpen ?? uncontrolledOpen;
  const changeOpen = (next: boolean, details: BaseTooltip.Root.ChangeEventDetails) => {
    onOpenChange?.(next, details);
    if (details.isCanceled) return;
    if (next) {
      const target = details.event.target;
      setKeyboardTarget(
        details.reason === "trigger-focus"
          ? target instanceof HTMLElement
            ? target
            : details.trigger instanceof HTMLElement
              ? details.trigger
              : null
          : null
      );
      const requested =
        keyboardOwner && "current" in keyboardOwner ? keyboardOwner.current : keyboardOwner;
      const sharedOwner = requested ?? owner?.element;
      if (sharedOwner && details.reason === "trigger-hover") {
        for (const [other, close] of ownerClaims.get(sharedOwner) ?? []) {
          if (other !== triggerRef.current) close(details.event);
        }
      }
    }
    if (controlledOpen === undefined) setOpen(next);
  };
  const changeOpenRef = useRef(changeOpen);
  changeOpenRef.current = changeOpen;
  // A tooltip opens where the keyboard focus already goes: a plain element no key focuses opens
  // on the focus of the control it is drawn inside or holds, or of the caller's explicit owner.
  // It takes no Tab stop of its own.
  const plain = !triggerTakesFocus(trigger);
  const explicitOwner = keyboardOwner !== undefined;
  const triggerRef = useRef<HTMLElement | null>(null);
  const attachTrigger = useCallback((node: HTMLElement | null) => {
    triggerRef.current = node;
  }, []);
  const [owner, setOwner] = useState<FocusOwner | null>(null);
  // Read after every commit, once each ref in the tree is attached: an explicit owner drawn around
  // the trigger gets its ref after the trigger's own effects. The trigger's node, the control
  // around or inside it, and an explicit owner's ref can each change while the trigger stays live.
  useEffect(() => {
    const element = triggerRef.current;
    const requested =
      keyboardOwner && "current" in keyboardOwner ? keyboardOwner.current : keyboardOwner;
    let next: FocusOwner | null = null;
    if (live && element !== null) {
      if (explicitOwner) {
        if (keyboardOwnerActive && requested && availableOwner(requested))
          next = { element: requested, around: true, trigger: element };
      } else if (plain) {
        const candidate = focusOwnerOf(element);
        if (candidate && availableOwner(candidate.element)) next = candidate;
      }
    }
    if (
      live &&
      owner !== null &&
      owner.element !== next?.element &&
      keyboardTarget === owner.element
    ) {
      changeOpenRef.current(
        false,
        ownerChange(new FocusEvent("blur"), owner.element, "trigger-focus")
      );
    }
    setOwner((previous) =>
      previous?.element === next?.element &&
      previous?.around === next?.around &&
      previous?.trigger === next?.trigger
        ? previous
        : next
    );
  });
  useLayoutEffect(() => {
    if (owner === null || !owner.around) return;
    const { element, trigger: triggerElement } = owner;
    const claims = ownerClaims.get(element) ?? new Map<HTMLElement, CloseClaim>();
    claims.set(triggerElement, (event) => {
      changeOpenRef.current(false, ownerChange(event, element, "trigger-hover"));
    });
    ownerClaims.set(element, claims);
    const show = (event: FocusEvent) => {
      if (availableOwner(element) && focusVisible(element) && firstClaim(claims) === triggerElement)
        changeOpenRef.current(true, ownerChange(event, element, "trigger-focus"));
    };
    const hide = (event: FocusEvent) => {
      if (firstClaim(claims) === triggerElement)
        changeOpenRef.current(false, ownerChange(event, element, "trigger-focus"));
    };
    element.addEventListener("focus", show);
    element.addEventListener("blur", hide);
    const invalidate = () => {
      if (availableOwner(element)) return;
      if (keyboardTargetRef.current === element)
        changeOpenRef.current(false, ownerChange(new FocusEvent("blur"), element, "trigger-focus"));
      setOwner((current) => (current?.element === element ? null : current));
    };
    const observer = explicitOwner ? new MutationObserver(invalidate) : null;
    if (observer) {
      for (let at: HTMLElement | null = element; at !== null; at = at.parentElement) {
        observer.observe(at, {
          attributes: true,
          attributeFilter: ["disabled", "inert"],
          childList: true,
        });
      }
    }
    if (explicitOwner && element.ownerDocument.activeElement === element)
      show(new FocusEvent("focus"));
    return () => {
      element.removeEventListener("focus", show);
      element.removeEventListener("blur", hide);
      observer?.disconnect();
      claims.delete(triggerElement);
      if (claims.size === 0) ownerClaims.delete(element);
    };
  }, [owner, explicitOwner]);
  const keyboardTargetAvailable =
    keyboardTarget === null ||
    (availableOwner(keyboardTarget) &&
      (explicitOwner
        ? owner?.element === keyboardTarget
        : owner?.around
          ? owner.element === keyboardTarget
          : triggerRef.current?.contains(keyboardTarget) === true));
  const visible = open && (!live || keyboardTargetAvailable);
  // A pointer's opening describes the hovered trigger; a keyboard opening describes the element
  // that holds the focus.
  useLayoutEffect(() => {
    if (!(visible && live)) return;
    const described = keyboardTarget ?? triggerRef.current;
    if (described === null) return;
    describe(described, popupId, true);
    return () => describe(described, popupId, false);
  });
  // Render-element props win Base UI's merge. A composed trigger can key its DOM by its id,
  // so the tooltip must not replace that identity when it becomes enabled or disabled.
  const children = cloneElement(trigger, {
    id: trigger.props.id,
    ...(live ? undefined : { "data-trigger-disabled": undefined }),
    "aria-describedby": trigger.props["aria-describedby"],
  });
  // `open` stays as it is while disabled: Base UI then closes an open tooltip through
  // `onOpenChange`, so an uncontrolled tooltip does not open again when its content returns.
  // The trigger takes `disabled` too: Root passes its own on in a layout effect, after the
  // render that changes it.
  return (
    <BaseTooltip.Provider delay={delay}>
      <BaseTooltip.Root
        disabled={!live}
        open={visible}
        triggerId={triggerId}
        onOpenChange={changeOpen}
      >
        <BaseTooltip.Trigger
          disabled={!live}
          id={triggerId}
          ref={attachTrigger}
          render={children}
          delay={delay}
          onMouseEnter={() => {
            if (open && live) setKeyboardTarget(null);
          }}
          onFocus={(event) => {
            if (explicitOwner) event.preventBaseUIHandler();
          }}
          onBlur={(event) => {
            if (explicitOwner) event.preventBaseUIHandler();
          }}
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
