const PACKAGE_DIALOG = '[aria-modal="true"][class~="z-(--layer-modal)"]';

const ON_PAGE = {
  // biome-ignore lint/plugin: on the page the panel stays where main draws it, under every open menu
  define: "z-50",
  // biome-ignore lint/plugin: on the page the preview stays where main draws it, over the Define panel
  preview: "z-[60]",
  // biome-ignore lint/plugin: on the page the bar stays where main draws it, beside the editor's own bar
  selection: "z-[190]",
};

/**
 * The layer of a small floating part that the shell draws in a portal at the end of the body.
 * Over words inside a dialog of the design package it stands on the layer above that dialog;
 * elsewhere it keeps the layer it has on the page, so an open menu still covers it.
 */
export function floatLayer(part: keyof typeof ON_PAGE, of: Node | null): string {
  const element = of instanceof Element ? of : of?.parentElement;
  return element?.closest(PACKAGE_DIALOG) ? "z-(--layer-popup-in-modal)" : ON_PAGE[part];
}
