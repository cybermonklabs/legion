import {
  ComposerPrimitive,
  type Unstable_TriggerItem,
  unstable_useTriggerPopoverScopeContext,
} from "@assistant-ui/react";
import { Listbox, ListboxRow, type ListboxRowProps, POPUP_SURFACE } from "@legion/design/ui";
import { type ComponentProps, type ReactNode, useEffect, useRef } from "react";

import { roomOver } from "../../components/focus-place";
import { showInList } from "../refs/list-under-field";

const EDGE_PX = 8;

const SURFACE = (
  <Listbox
    className={`absolute right-0 bottom-full left-0 z-(--layer-popup) mb-2 max-h-[min(18rem,var(--available-height))] overflow-y-auto ${POPUP_SURFACE}`}
  />
);

function isSeenIn(list: HTMLElement, row: HTMLElement): boolean {
  const { bottom, top } = list.getBoundingClientRect();
  const at = row.getBoundingClientRect();
  return at.bottom > top && at.top < bottom;
}

function keepInSight(list: HTMLElement | null): (() => void) | undefined {
  if (list === null) return undefined;
  const fit = () => {
    const chosen = list.querySelector<HTMLElement>('[role="option"][aria-selected="true"]');
    const seen = chosen !== null && isSeenIn(list, chosen);
    list.style.setProperty("--available-height", `${roomOver(list) - EDGE_PX}px`);
    if (seen) showInList(chosen);
  };
  fit();
  const sizes = new ResizeObserver(fit);
  if (list.offsetParent !== null) sizes.observe(list.offsetParent);
  window.addEventListener("resize", fit);
  return () => {
    sizes.disconnect();
    window.removeEventListener("resize", fit);
  };
}

export function TriggerList(
  props: Omit<
    ComponentProps<typeof ComposerPrimitive.Unstable_TriggerPopover>,
    "asChild" | "className" | "ref" | "render"
  >
): ReactNode {
  const { children, ...rest } = props;
  return (
    <ComposerPrimitive.Unstable_TriggerPopover {...rest} asChild ref={keepInSight}>
      <Listbox {...SURFACE.props}>{children}</Listbox>
    </ComposerPrimitive.Unstable_TriggerPopover>
  );
}

export function TriggerRow({
  index,
  item,
  ...row
}: Omit<ListboxRowProps, "active" | "ref"> & {
  index: number;
  item: Unstable_TriggerItem;
}): ReactNode {
  const highlighted = unstable_useTriggerPopoverScopeContext().highlightedIndex === index;
  const shownAt = highlighted ? index : undefined;
  const element = useRef<HTMLDivElement>(null);
  useEffect(() => {
    if (shownAt !== undefined && element.current !== null) showInList(element.current);
  }, [shownAt]);
  return (
    <ComposerPrimitive.Unstable_TriggerPopoverItem
      asChild
      index={index}
      item={item}
      onMouseDown={(event) => event.preventDefault()}
    >
      <ListboxRow {...row} active={highlighted} ref={element} />
    </ComposerPrimitive.Unstable_TriggerPopoverItem>
  );
}
