export function disarm(): void {
  document.body.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true }));
}
