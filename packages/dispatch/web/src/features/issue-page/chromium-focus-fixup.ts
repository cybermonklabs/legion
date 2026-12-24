export function emulateChromiumFocusFixup(): () => void {
  const observer = new MutationObserver(() => {
    const active = document.activeElement;
    if (!(active instanceof HTMLElement)) return;
    if (!active.matches(":disabled")) {
      const fieldset = active.closest("fieldset[disabled]");
      const legend = fieldset?.querySelector(":scope > legend");
      if (fieldset !== null && legend?.contains(active) !== true) active.blur();
      return;
    }
    const disabled = active.getAttribute("disabled") ?? "";
    active.removeAttribute("disabled");
    active.blur();
    active.setAttribute("disabled", disabled);
  });
  observer.observe(document, { attributeFilter: ["disabled"], attributes: true, subtree: true });
  return () => observer.disconnect();
}
