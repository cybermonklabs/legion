import { expect, type Locator } from "@playwright/test";

/** The attribute of the page's root that says where the focus was as the click of the last
 *  `safariPress` began: `body` for the page's body, else the focused element's tag. */
const FOCUS_AT_CLICK = "data-safari-press-focus";

/**
 * A pointer press of `button` as Safari makes it. Safari focuses no button a pointer press lands
 * on, and the press takes the focus out of the field it was in to no control at all, so the page
 * finds the focus on its body from the press on: a form that closes under the press sees no
 * focus inside it. Playwright's WebKit on Linux focuses the button pressed, as Chromium does, so
 * no engine this suite runs makes that press by itself: a plain `click` in the `webkit` project
 * left the focus inside the form, and its row passed at a head that hands on only a focus inside
 * the form (dispatch://INFRA-5611, the test handoff of f964d36261df). So the press here is a real
 * click whose `mousedown` default - the move of the focus to the button - is prevented, with the
 * focus taken off the field first, and it checks that the focus was on the page's body as the
 * click began, so a press that did not reach Safari's state fails here rather than passing.
 */
export async function safariPress(button: Locator): Promise<void> {
  const page = button.page();
  await button.evaluate((element, mark) => {
    element.addEventListener(
      "mousedown",
      (event) => {
        event.preventDefault();
        if (document.activeElement instanceof HTMLElement) document.activeElement.blur();
      },
      { once: true }
    );
    element.addEventListener(
      "click",
      () => {
        const active = document.activeElement;
        document.documentElement.setAttribute(
          mark,
          active === null || active === document.body ? "body" : active.tagName.toLowerCase()
        );
      },
      { capture: true, once: true }
    );
  }, FOCUS_AT_CLICK);
  await button.click();
  const root = page.locator("html");
  await expect(
    root,
    "the press did not leave the focus on the page's body as its click began, as Safari's does"
  ).toHaveAttribute(FOCUS_AT_CLICK, "body");
  await root.evaluate((element, mark) => element.removeAttribute(mark), FOCUS_AT_CLICK);
}
