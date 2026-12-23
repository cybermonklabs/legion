const ellipsized = new WeakSet<HTMLElement>();
const withoutStop = new WeakSet<Text>();

export function writeReferenceText(node: Text, authored: string): boolean {
  const previous = node.previousSibling;
  const suppress =
    /^\.(?!\.)/u.test(authored) && previous instanceof HTMLElement && ellipsized.has(previous);
  if (suppress) withoutStop.add(node);
  else withoutStop.delete(node);
  const visible = suppress ? authored.slice(1) : authored;
  if (node.data === visible) return false;
  node.data = visible;
  return true;
}

export function showReferenceEllipsis(anchor: HTMLElement, active: boolean): void {
  if (active) ellipsized.add(anchor);
  else ellipsized.delete(anchor);
  const after = anchor.nextSibling;
  if (after instanceof Text) {
    writeReferenceText(after, withoutStop.has(after) ? `.${after.data}` : after.data);
  }
}
