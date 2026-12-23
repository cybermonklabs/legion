export function observeStrip(
  strip: HTMLElement,
  changed: () => void,
  watch: MutationObserverInit
): () => void {
  const sizes = typeof ResizeObserver === "undefined" ? undefined : new ResizeObserver(changed);
  const observeAll = () => {
    sizes?.observe(strip);
    for (const child of strip.children) {
      sizes?.observe(child);
    }
  };
  observeAll();
  const contents = new MutationObserver(() => {
    observeAll();
    changed();
  });
  contents.observe(strip, watch);
  return () => {
    sizes?.disconnect();
    contents.disconnect();
  };
}
