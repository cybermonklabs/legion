import { expect, type Locator } from "@playwright/test";

/** The attribute of the page's root that says where the focus was as the click of the last
 *  `safariPress` began: `walked` where Safari's press puts it, else the tag of the element it was
 *  on and of the one it belonged on, as `on button, not on main`. */
const FOCUS_AT_CLICK = "data-safari-press-focus";

/**
 * A pointer press of `button` as Safari makes it. Safari focuses no button a pointer press lands
 * on: WebKit's press walks up from the element pressed to the first element above it that takes a
 * mouse focus and focuses that, and leaves the focus on the page's body only where there is none.
 * An element with a `tabindex` takes one, and so does the root of an editable area, and a form
 * control does not, on macOS and iOS. So the press takes the focus to the nearest element above
 * the button that takes a mouse focus - one with a `tabindex`, such as the page's main element, an
 * Agents row, the history's box or Details' phone sheet, or the root of an editable area, such as
 * the document editor - or to the page's body where none takes one; in the rows of a form that
 * closes under the press, that element is outside the form. Playwright's WebKit on Linux focuses
 * the button pressed, as Chromium does, so no engine this suite runs makes that press by itself.
 * The press here is therefore a real click whose `mousedown` default - the move of the focus to
 * the button - is prevented, and whose `mousedown` then makes the walk: it focuses the closest
 * element above the button with a `tabindex`, and takes the focus off to the body only where no
 * element has one. It makes only that walk, since no row presses a button inside an editable
 * area. It checks that the focus was on that element, or on the body, as the click began, so a
 * press that did not reach Safari's state fails here rather than passing. The click is read at
 * the document, which it passes before any element: a held fieldset's capture stops a click bound
 * for a control in it, the composer's while its send is out, and the press is still made and
 * checked there.
 *
 * `force` presses a control that Playwright reads as disabled, as it reads one inside a held
 * fieldset (`aria-disabled`), which a reader can still press: Playwright would wait for it to be
 * enabled.
 */
export async function safariPress(
  button: Locator,
  options: { readonly force?: boolean } = {}
): Promise<void> {
  const page = button.page();
  await button.evaluate((element, mark) => {
    let walkedTo: HTMLElement | null = null;
    element.addEventListener(
      "mousedown",
      (event) => {
        event.preventDefault();
        walkedTo = element.parentElement?.closest<HTMLElement>("[tabindex]") ?? null;
        if (walkedTo !== null) walkedTo.focus({ preventScroll: true });
        else if (document.activeElement instanceof HTMLElement) document.activeElement.blur();
      },
      { once: true }
    );
    const recording = new AbortController();
    document.addEventListener(
      "click",
      (event) => {
        if (!(event.target instanceof Node) || !element.contains(event.target)) return;
        recording.abort();
        const belongs = walkedTo ?? document.body;
        const active = document.activeElement ?? document.body;
        document.documentElement.setAttribute(
          mark,
          active === belongs
            ? "walked"
            : `on ${active.tagName.toLowerCase()}, not on ${belongs.tagName.toLowerCase()}`
        );
      },
      { capture: true, signal: recording.signal }
    );
  }, FOCUS_AT_CLICK);
  await button.click({ force: options.force === true });
  const root = page.locator("html");
  await expect(
    root,
    "the press did not leave the focus where Safari's walk puts it as its click began: on the closest element above the button with a `tabindex`, or on the page's body where none has one"
  ).toHaveAttribute(FOCUS_AT_CLICK, "walked");
  await root.evaluate((element, mark) => element.removeAttribute(mark), FOCUS_AT_CLICK);
}
