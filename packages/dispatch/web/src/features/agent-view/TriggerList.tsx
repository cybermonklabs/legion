import {
  ComposerPrimitive,
  type Unstable_TriggerItem,
  unstable_useTriggerPopoverScopeContext,
} from "@assistant-ui/react";
import { LISTBOX_ROOM, ListboxRow } from "@legion/design/ui";
import { type ReactNode, useEffect, useRef } from "react";

import { roomOver } from "../../components/focus-place";
import { card } from "../../theme/shell-classes";
import { placeInView } from "../doc/readers-place";
import { showInList } from "../refs/list-under-field";

const EDGE_PX = 8;

export const TRIGGER_LIST = `absolute right-0 bottom-full left-0 z-(--layer-popup) mb-2 max-h-[min(18rem,var(--available-height))] overflow-y-auto rounded-lg border p-1 shadow-lg ${LISTBOX_ROOM} ${card}`;

function isSeenIn(list: HTMLElement, row: HTMLElement): boolean {
  const { bottom, top } = list.getBoundingClientRect();
  const at = row.getBoundingClientRect();
  return at.bottom > top && at.top < bottom;
}

export function keepInSight(list: HTMLElement | null): (() => void) | undefined {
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

export function TriggerRow({
  children,
  index,
  item,
  kind,
  title,
}: {
  children: ReactNode;
  index: number;
  item: Unstable_TriggerItem;
  kind?: string | undefined;
  title?: string | undefined;
}): ReactNode {
  const highlighted = unstable_useTriggerPopoverScopeContext().highlightedIndex === index;
  const shownAt = highlighted ? index : undefined;
  const element = useRef<HTMLDivElement>(null);
  useEffect(() => {
    const row = element.current;
    if (shownAt !== undefined && row !== null) placeInView(row, { block: "nearest" });
  }, [shownAt]);
  return (
    <ComposerPrimitive.Unstable_TriggerPopoverItem
      asChild
      index={index}
      item={item}
      onMouseDown={(event) => event.preventDefault()}
    >
      <ListboxRow active={highlighted} data-ref-kind={kind} ref={element} title={title}>
        {children}
      </ListboxRow>
    </ComposerPrimitive.Unstable_TriggerPopoverItem>
  );
}
