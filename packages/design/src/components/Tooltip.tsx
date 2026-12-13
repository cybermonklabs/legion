import { Tooltip as BaseTooltip } from "@base-ui/react/tooltip";
import {
  Children,
  cloneElement,
  createContext,
  type ReactElement,
  type ReactNode,
  type RefObject,
  useCallback,
  useContext,
  useEffect,
  useId,
  useLayoutEffect,
  useMemo,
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
  /** Identifies this caller's facts when it contributes to a virtual option's keyboard popup. */
  contributorId?: string;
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
  'a[href], button:not(:disabled), input:not(:disabled):not([type="hidden"]), select:not(:disabled), textarea:not(:disabled), summary, [tabindex]:not([tabindex="-1"]):not(:disabled)';

/** Whether the keyboard focus lands on `element` as a control of its own. A label takes none:
 *  its field does. Nothing inside an inert subtree takes it. */
function takesFocus(element: Element): boolean {
  if (element.closest("[inert]") !== null || element.matches(":disabled")) return false;
  if (element.matches("a[href], button:not(:disabled), summary")) return true;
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

type TooltipElement = HTMLElement | RefObject<HTMLElement | null> | null;

export interface VirtualOptionTooltipsProps {
  children: ReactNode;
  keyboardOwner: TooltipElement;
  option: TooltipElement;
  active: boolean;
}

type Contribution = {
  trigger: HTMLElement;
  content: ReactNode;
  contributorId: string;
  close: CloseClaim;
};

type VirtualOptionContext = {
  pointerSource: string | null;
  register: (source: string, contribution: Contribution | null) => void;
  claim: (source: string, event: OwnerChange<"trigger-hover">["event"]) => void;
  release: (source: string) => void;
};

const VirtualOptionContext = createContext<VirtualOptionContext | null>(null);
type SuspendVirtualOption = (event: OwnerChange<"trigger-hover">["event"], except?: string) => void;
const virtualOwners = new Map<HTMLElement, Map<string, SuspendVirtualOption>>();

/** An active descendant is not a DOM focus owner, even when its option has tabIndex=-1. */
export function VirtualOptionTooltips({
  children,
  keyboardOwner,
  option,
  active,
}: VirtualOptionTooltipsProps) {
  const allowed = useTooltips();
  const layer = usePopupLayerClass();
  const popupId = useId();
  const [contributions, setContributions] = useState<ReadonlyMap<string, Contribution>>(new Map());
  const contributionsRef = useRef(contributions);
  contributionsRef.current = contributions;
  const [binding, setBinding] = useState<{
    owner: HTMLElement | null;
    option: HTMLElement | null;
    optionId: string | undefined;
    ready: boolean;
  }>({ owner: null, option: null, optionId: undefined, ready: false });
  const [suppressed, setSuppressed] = useState(false);
  const [pointerSource, setPointerSource] = useState<string | null>(null);
  const [, refresh] = useState(0);
  const register = useCallback((source: string, next: Contribution | null) => {
    setContributions((current) => {
      const previous = current.get(source);
      if (
        next === null
          ? previous === undefined
          : previous?.trigger === next.trigger &&
            previous.content === next.content &&
            previous.contributorId === next.contributorId &&
            previous.close === next.close
      )
        return current;
      const updated = new Map(current);
      if (next === null) updated.delete(source);
      else updated.set(source, next);
      return updated;
    });
  }, []);
  const suspendRef = useRef<SuspendVirtualOption>(() => {});
  suspendRef.current = (event, except) => {
    setSuppressed(true);
    setPointerSource(except && contributionsRef.current.has(except) ? except : null);
    for (const [source, contribution] of contributionsRef.current) {
      if (source !== except) contribution.close(event);
    }
  };
  useLayoutEffect(() => {
    const owner =
      keyboardOwner && "current" in keyboardOwner ? keyboardOwner.current : keyboardOwner;
    const currentOption = option && "current" in option ? option.current : option;
    const sync = () => {
      const ready = Boolean(
        allowed &&
          active &&
          owner &&
          currentOption &&
          availableOwner(owner) &&
          availableOwner(currentOption) &&
          owner !== currentOption &&
          currentOption.getAttribute("aria-disabled") !== "true" &&
          owner.matches('input:not([type="hidden"]), textarea, [contenteditable="true"]') &&
          owner.ownerDocument.activeElement === owner &&
          currentOption.getAttribute("role") === "option" &&
          currentOption.tabIndex < 0 &&
          currentOption.id !== "" &&
          owner.getAttribute("aria-activedescendant") === currentOption.id &&
          owner.ownerDocument.getElementById(currentOption.id) === currentOption
      );
      setPointerSource((source) => {
        const trigger = source ? contributionsRef.current.get(source)?.trigger : null;
        return trigger && currentOption?.contains(trigger) && availableOwner(trigger)
          ? source
          : null;
      });
      setBinding((previous) =>
        previous.owner === owner &&
        previous.option === currentOption &&
        previous.optionId === currentOption?.id &&
        previous.ready === ready
          ? previous
          : { owner, option: currentOption, optionId: currentOption?.id, ready }
      );
    };
    const observer = new MutationObserver(() => {
      sync();
      refresh((current) => current + 1);
    });
    const observed = new Set<HTMLElement>();
    for (const element of [owner, currentOption]) {
      for (let at = element; at !== null; at = at.parentElement) {
        if (observed.has(at)) break;
        observed.add(at);
        observer.observe(at, {
          attributes: true,
          attributeFilter: [
            "aria-activedescendant",
            "aria-disabled",
            "contenteditable",
            "disabled",
            "inert",
            "id",
            "role",
            "tabindex",
          ],
          childList: true,
          subtree: at === currentOption,
        });
      }
    }
    owner?.addEventListener("focus", sync);
    owner?.addEventListener("blur", sync);
    sync();
    return () => {
      observer.disconnect();
      owner?.removeEventListener("focus", sync);
      owner?.removeEventListener("blur", sync);
    };
  });
  useLayoutEffect(() => {
    const owner = binding.owner;
    if (owner === null) return;
    const claims = virtualOwners.get(owner) ?? new Map<string, SuspendVirtualOption>();
    claims.set(popupId, (event, except) => suspendRef.current(event, except));
    virtualOwners.set(owner, claims);
    return () => {
      claims.delete(popupId);
      if (claims.size === 0) virtualOwners.delete(owner);
    };
  }, [binding.owner, popupId]);
  const claim = useCallback(
    (source: string, event: OwnerChange<"trigger-hover">["event"]) => {
      const claims = binding.owner === null ? undefined : virtualOwners.get(binding.owner);
      if (claims) {
        for (const suspend of claims.values()) suspend(event, source);
      } else suspendRef.current(event, source);
    },
    [binding.owner]
  );
  const release = useCallback((source: string) => {
    setPointerSource((current) => (current === source ? null : current));
  }, []);
  useLayoutEffect(() => {
    if (!binding.ready || binding.owner === null) return;
    const event = new MouseEvent("mouseleave");
    for (const suspend of virtualOwners.get(binding.owner)?.values() ?? []) suspend(event);
    setSuppressed(false);
  }, [binding.ready, binding.owner, binding.option, binding.optionId]);
  const current = [...contributions].filter(
    ([, contribution]) =>
      binding.option?.contains(contribution.trigger) &&
      contribution.trigger.closest('[role="option"]') === binding.option &&
      availableOwner(contribution.trigger)
  );
  current.sort(([, a], [, b]) =>
    a.trigger.compareDocumentPosition(b.trigger) & Node.DOCUMENT_POSITION_PRECEDING ? 1 : -1
  );
  const open = allowed && binding.ready && !suppressed && current.length > 0;
  useLayoutEffect(() => {
    if (!open || binding.option === null) return;
    const described = binding.option;
    describe(described, popupId, true);
    return () => describe(described, popupId, false);
  });
  const context = useMemo(
    () => ({ pointerSource, register, claim, release }),
    [pointerSource, register, claim, release]
  );
  return (
    <VirtualOptionContext.Provider value={context}>
      {children}
      <BaseTooltip.Root
        open={open}
        onOpenChange={(next, details) => {
          if (!next) setSuppressed(true);
          if (details.reason === "escape-key") {
            // Base UI must not consume the input/editor's existing Escape path.
            details.cancel();
            details.allowPropagation();
          }
        }}
      >
        <BaseTooltip.Portal>
          <BaseTooltip.Positioner anchor={binding.option} sideOffset={4} className={layer}>
            <BaseTooltip.Popup
              role="tooltip"
              id={popupId}
              data-anchored-panel=""
              data-tooltip-mode="keyboard"
              data-tooltip-option={binding.option?.id}
              className={`${TOOLTIP_POPUP_CLASS} ${layer}`}
            >
              <VirtualOptionContext.Provider value={null}>
                {current.map(([source, contribution]) => (
                  <div
                    key={source}
                    data-tooltip-contributor={contribution.contributorId}
                    data-tooltip-source={source}
                  >
                    {contribution.content}
                  </div>
                ))}
              </VirtualOptionContext.Provider>
            </BaseTooltip.Popup>
          </BaseTooltip.Positioner>
        </BaseTooltip.Portal>
      </BaseTooltip.Root>
    </VirtualOptionContext.Provider>
  );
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
  contributorId,
}: TooltipProps & { live: boolean }) {
  const layer = usePopupLayerClass();
  const virtualOption = useContext(VirtualOptionContext);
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
    if (virtualOption && next && details.reason === "trigger-focus") return;
    if (
      details.reason === "escape-key" &&
      ownerRef.current?.around &&
      keyboardTargetRef.current === ownerRef.current.element
    ) {
      // A description borrowed from a focus owner must not consume that owner's key route.
      details.cancel();
      details.allowPropagation();
      if (controlledOpen === undefined) setOpen(false);
      return;
    }
    if (virtualOption && details.reason === "escape-key") {
      details.cancel();
      details.allowPropagation();
      virtualOption.release(popupId);
      if (controlledOpen === undefined) setOpen(false);
      return;
    }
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
      const sharedOwner = requested ?? ownerRef.current?.element;
      if (sharedOwner && details.reason === "trigger-hover") {
        for (const [other, close] of ownerClaims.get(sharedOwner) ?? []) {
          if (other !== triggerRef.current) close(details.event);
        }
      }
    }
    if (virtualOption) {
      if (next && details.reason === "trigger-hover") virtualOption.claim(popupId, details.event);
      else if (!next) virtualOption.release(popupId);
    }
    if (controlledOpen === undefined) setOpen(next);
  };
  const changeOpenRef = useRef(changeOpen);
  changeOpenRef.current = changeOpen;
  // A tooltip opens where the keyboard focus already goes: a plain element no key focuses opens
  // on the focus of the control it is drawn inside or holds, or of the caller's explicit owner.
  // It takes no Tab stop of its own.
  const plain = !triggerTakesFocus(trigger);
  const explicitOwner = virtualOption !== null || keyboardOwner !== undefined;
  const triggerRef = useRef<HTMLElement | null>(null);
  const attachTrigger = useCallback((node: HTMLElement | null) => {
    triggerRef.current = node;
  }, []);
  const openRef = useRef(open);
  openRef.current = open;
  const closeContribution = useCallback((event: OwnerChange<"trigger-hover">["event"]) => {
    const element = triggerRef.current;
    if (openRef.current && element)
      changeOpenRef.current(false, ownerChange(event, element, "trigger-hover"));
  }, []);
  const register = virtualOption?.register;
  useLayoutEffect(() => {
    if (!register) return;
    register(
      popupId,
      live && triggerRef.current
        ? {
            trigger: triggerRef.current,
            content,
            contributorId: contributorId ?? popupId,
            close: closeContribution,
          }
        : null
    );
  });
  useLayoutEffect(() => {
    if (register) return () => register(popupId, null);
  }, [register, popupId]);
  const ownerRef = useRef<FocusOwner | null>(null);
  const ownerCleanupRef = useRef<(() => void) | null>(null);
  // Wire focus ownership imperatively after commit once all refs (including an explicit owner
  // around the trigger) are attached, without scheduling a React state update on every mount.
  useEffect(() => {
    const element = triggerRef.current;
    const requested =
      keyboardOwner && "current" in keyboardOwner ? keyboardOwner.current : keyboardOwner;
    let next: FocusOwner | null = null;
    if (live && element !== null) {
      if (explicitOwner) {
        if (!virtualOption && keyboardOwnerActive && requested && availableOwner(requested))
          next = { element: requested, around: true, trigger: element };
      } else if (plain) {
        const candidate = focusOwnerOf(element);
        if (candidate && availableOwner(candidate.element)) next = candidate;
      }
    }
    const previous = ownerRef.current;
    if (
      previous?.element === next?.element &&
      previous?.around === next?.around &&
      previous?.trigger === next?.trigger
    )
      return;
    if (
      live &&
      previous !== null &&
      previous.element !== next?.element &&
      keyboardTargetRef.current === previous.element
    ) {
      changeOpenRef.current(
        false,
        ownerChange(new FocusEvent("blur"), previous.element, "trigger-focus")
      );
    }
    ownerCleanupRef.current?.();
    ownerCleanupRef.current = null;
    ownerRef.current = next;
    if (next === null || !next.around) return;
    const { element: ownerElement, trigger: triggerElement } = next;
    const claims = ownerClaims.get(ownerElement) ?? new Map<HTMLElement, CloseClaim>();
    claims.set(triggerElement, (event) => {
      changeOpenRef.current(false, ownerChange(event, ownerElement, "trigger-hover"));
    });
    ownerClaims.set(ownerElement, claims);
    const show = (event: FocusEvent) => {
      if (
        availableOwner(ownerElement) &&
        focusVisible(ownerElement) &&
        firstClaim(claims) === triggerElement
      )
        changeOpenRef.current(true, ownerChange(event, ownerElement, "trigger-focus"));
    };
    const hide = (event: FocusEvent) => {
      if (firstClaim(claims) === triggerElement)
        changeOpenRef.current(false, ownerChange(event, ownerElement, "trigger-focus"));
    };
    ownerElement.addEventListener("focus", show);
    ownerElement.addEventListener("blur", hide);
    const detach = () => {
      ownerElement.removeEventListener("focus", show);
      ownerElement.removeEventListener("blur", hide);
      observer?.disconnect();
      claims.delete(triggerElement);
      if (claims.size === 0) ownerClaims.delete(ownerElement);
    };
    const invalidate = () => {
      if (availableOwner(ownerElement)) return;
      if (keyboardTargetRef.current === ownerElement)
        changeOpenRef.current(
          false,
          ownerChange(new FocusEvent("blur"), ownerElement, "trigger-focus")
        );
      if (ownerRef.current?.element === ownerElement) {
        detach();
        ownerCleanupRef.current = null;
        ownerRef.current = null;
      }
    };
    const observer = explicitOwner ? new MutationObserver(invalidate) : null;
    if (observer) {
      for (let at: HTMLElement | null = ownerElement; at !== null; at = at.parentElement) {
        observer.observe(at, {
          attributes: true,
          attributeFilter: ["disabled", "inert"],
          childList: true,
        });
      }
    }
    ownerCleanupRef.current = detach;
    if (explicitOwner && ownerElement.ownerDocument.activeElement === ownerElement)
      show(new FocusEvent("focus"));
  });
  useEffect(
    () => () => {
      ownerCleanupRef.current?.();
      ownerCleanupRef.current = null;
      ownerRef.current = null;
    },
    []
  );
  const currentOwner = ownerRef.current;
  const keyboardTargetAvailable =
    keyboardTarget === null ||
    (availableOwner(keyboardTarget) &&
      (explicitOwner
        ? currentOwner?.element === keyboardTarget
        : currentOwner?.around
          ? currentOwner.element === keyboardTarget
          : triggerRef.current?.contains(keyboardTarget) === true));
  const visible =
    open &&
    (!live || keyboardTargetAvailable) &&
    (virtualOption === null || virtualOption.pointerSource === popupId);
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
    ...(virtualOption && live
      ? {
          "data-tooltip-contributor": contributorId ?? popupId,
          "data-tooltip-source": popupId,
        }
      : undefined),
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
              data-tooltip-mode={virtualOption ? "pointer" : undefined}
              data-tooltip-contributor={virtualOption ? (contributorId ?? popupId) : undefined}
              data-tooltip-source={virtualOption ? popupId : undefined}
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
