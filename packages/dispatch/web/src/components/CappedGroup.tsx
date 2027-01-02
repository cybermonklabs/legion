import { Button } from "@legion/design/ui";
import { Children, isValidElement, type ReactNode, useId, useMemo, useState } from "react";

export const LAYOUT_GROUP_MAX = 10;

export type CappedGroupOpenState =
  | { open: boolean; onOpenChange: (open: boolean) => void }
  | { open?: never; onOpenChange?: never };

export interface OpenedGroups {
  readonly stateFor: (key: string) => { open: boolean; onOpenChange: (open: boolean) => void };
}

export function useOpenedGroups(): OpenedGroups {
  const [opened, setOpened] = useState<ReadonlySet<string>>(() => new Set());
  return useMemo(
    () => ({
      stateFor: (key: string) => ({
        onOpenChange: (open: boolean) =>
          setOpened((current) => {
            const next = new Set(current);
            if (open) next.add(key);
            else next.delete(key);
            return next;
          }),
        open: opened.has(key),
      }),
    }),
    [opened]
  );
}

export function CappedGroup({
  children,
  className = "",
  label,
  list,
  max = LAYOUT_GROUP_MAX,
  name,
  onOpenChange,
  open: heldOpen,
  title,
  ...marks
}: {
  children: ReactNode;
  className?: string;
  "data-list-part"?: string;
  "data-list-form"?: string;
  label: string;
  list?: string;
  max?: number;
  name: string;
  title?: string;
} & CappedGroupOpenState): ReactNode {
  const [ownOpen, setOwnOpen] = useState(false);
  const open = heldOpen ?? ownOpen;
  const setOpen = (next: boolean) => {
    if (heldOpen === undefined) setOwnOpen(next);
    onOpenChange?.(next);
  };
  const groupId = useId();
  const entries = Children.toArray(children);
  const hidden = entries.length - max;
  const shown = open || hidden <= 0 ? entries : entries.slice(0, max);
  const more =
    hidden <= 0 ? null : (
      <Button
        aria-controls={groupId}
        aria-expanded={open}
        aria-label={
          open ? `Show fewer ${label}` : `+${hidden}, show all ${entries.length} ${label}`
        }
        data-layout-more={list === undefined ? "" : undefined}
        onClick={() => setOpen(!open)}
        title={title}
        variant="secondary-compact"
      >
        {open ? "Show fewer" : `+${hidden}`}
      </Button>
    );
  const attributes = {
    ...marks,
    className,
    "data-layout-group": name,
    "data-layout-max": max === LAYOUT_GROUP_MAX ? undefined : max,
    "data-layout-open": open && hidden > 0 ? "" : undefined,
    id: groupId,
    title,
  };
  if (list === undefined) {
    return (
      <div {...attributes}>
        {shown}
        {more}
      </div>
    );
  }
  return (
    <ul aria-label={list} {...attributes}>
      {shown.map((entry, index) => (
        <li key={isValidElement(entry) && entry.key !== null ? entry.key : index}>{entry}</li>
      ))}
      {more === null ? null : <li data-layout-more="">{more}</li>}
    </ul>
  );
}
