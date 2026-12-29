const PACKAGE_DIALOG = '[aria-modal="true"][class~="z-(--layer-modal)"]';

const OVER_A_DIALOG = [
  `${PACKAGE_DIALOG}:not([data-closed])`,
  '[class~="z-(--layer-popup-in-modal)"]',
  '[style*="--layer-popup-in-modal"]',
].join(",");

const ON_PAGE = {
  // biome-ignore lint/plugin: on the page the indicator stays where main draws it, under a hand-drawn window
  chord: "z-40",
  // biome-ignore lint/plugin: on the page the panel stays where main draws it, under every open menu
  define: "z-50",
  // biome-ignore lint/plugin: on the page the preview stays where main draws it, over the Define panel
  preview: "z-[60]",
  // biome-ignore lint/plugin: on the page the bar stays where main draws it, beside the editor's own bar
  selection: "z-[190]",
};

export function floatLayer(part: keyof typeof ON_PAGE, of: Node | null): string {
  const element = of instanceof Element ? of : of?.parentElement;
  return element?.closest(OVER_A_DIALOG) ? "z-(--layer-popup-in-modal)" : ON_PAGE[part];
}

export function openPackageDialog(): Element | null {
  for (const dialog of document.querySelectorAll(PACKAGE_DIALOG)) {
    if (dialog.closest("[data-closed]") === null) return dialog;
  }
  return null;
}
