import { useLayoutEffect, useRef } from "react";

export function focusLost(): boolean {
  const focused = document.activeElement;
  return focused === null || focused === document.body || !focused.isConnected;
}

export function removalOf(
  element: Node,
  records: readonly MutationRecord[]
): MutationRecord | undefined {
  let left = element;
  let removal: MutationRecord | undefined;
  for (const record of records) {
    for (const removed of record.removedNodes) {
      if (!removed.contains(element) && !removed.contains(left)) continue;
      left = record.target;
      removal = record;
      break;
    }
  }
  return removal;
}

export type FocusLossReader = () => boolean;
const focusLossOwners = new WeakMap<Element, FocusLossReader>();

export function useFocusLossOwner(
  container: { readonly current: Element | null },
  read: FocusLossReader
): void {
  const registered = useRef<Element | null>(null);
  useLayoutEffect(() => {
    const element = container.current;
    if (registered.current !== null && registered.current !== element) {
      focusLossOwners.delete(registered.current);
    }
    registered.current = element;
    if (element !== null) focusLossOwners.set(element, read);
  });
  useLayoutEffect(
    () => () => {
      if (registered.current !== null) focusLossOwners.delete(registered.current);
      registered.current = null;
    },
    []
  );
}

export function focusLossOwnerOf(control: Element): FocusLossReader | null {
  let owners: Element[] | null = null;
  for (let element: Element | null = control; element !== null; element = element.parentElement) {
    if (!focusLossOwners.has(element)) continue;
    owners ??= [];
    owners.push(element);
  }
  if (owners === null) return null;
  return () =>
    !control.isConnected && owners.some((owner) => focusLossOwners.get(owner)?.() === true);
}
