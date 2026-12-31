const copies = new WeakMap<Element, Element>();

export function focusCopy(copy: HTMLElement, of: Element): void {
  copies.set(copy, of);
  try {
    copy.focus({ preventScroll: true });
  } finally {
    copies.delete(copy);
  }
}

export function focusedCopyOf(node: Element): Element | undefined {
  return copies.get(node);
}
