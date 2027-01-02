export function backdropOf(popup: HTMLElement): HTMLElement {
  const backdrop = [...(popup.parentElement?.children ?? [])].find(
    (element): element is HTMLElement =>
      element instanceof HTMLElement &&
      [...element.classList].some((name) => name.startsWith("bg-backdrop/"))
  );
  if (backdrop === undefined) throw new Error("the dialog draws no backdrop");
  return backdrop;
}
