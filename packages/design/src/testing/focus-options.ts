/**
 * Makes happy-dom's `focus` read its options, as every desktop browser does.
 *
 * happy-dom's `HTMLElement.prototype.focus` reads no option. Base UI's focus manager detects the
 * `preventScroll` option by whether `focus` reads it, and gives the focus back to an overlay's
 * trigger after a press outside the overlay only where it does. Without this, a unit test would
 * see the overlay keep the focus from its trigger as only a browser with no `preventScroll` does.
 * Call it once the DOM is registered, before any test runs.
 */
export function readFocusOptions(): void {
  const focus = HTMLElement.prototype.focus;
  HTMLElement.prototype.focus = function focusReadingOptions(
    this: HTMLElement,
    options?: FocusOptions
  ): void {
    void options?.preventScroll;
    focus.call(this, options);
  };
}
