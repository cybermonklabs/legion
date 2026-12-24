import { expect, type Locator } from "@playwright/test";

const FOCUS_AT_CLICK = "data-safari-press-focus";

export async function safariPress(
  button: Locator,
  options: { readonly force?: boolean; readonly honoursPage?: boolean } = {}
): Promise<void> {
  const page = button.page();
  await button.evaluate(
    (element, { honoursPage, mark }) => {
      let walkedTo: HTMLElement | null = null;
      let keptOn: Element | null = null;
      const walk = (event: Event) => {
        const before = document.activeElement;
        const pageKept = honoursPage && event.defaultPrevented;
        event.preventDefault();
        if (pageKept) {
          keptOn = before;
          return;
        }
        walkedTo = element.parentElement?.closest<HTMLElement>("[tabindex]") ?? null;
        if (walkedTo !== null) walkedTo.focus({ preventScroll: true });
        else if (document.activeElement instanceof HTMLElement) document.activeElement.blur();
      };
      if (honoursPage) {
        window.addEventListener(
          "mousedown",
          (event) => {
            if (event.target instanceof Node && element.contains(event.target)) walk(event);
          },
          { once: true }
        );
      } else {
        element.addEventListener("mousedown", walk, { once: true });
      }
      const recording = new AbortController();
      document.addEventListener(
        "click",
        (event) => {
          if (!(event.target instanceof Node) || !element.contains(event.target)) return;
          recording.abort();
          const belongs = keptOn ?? walkedTo ?? document.body;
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
    },
    { honoursPage: options.honoursPage === true, mark: FOCUS_AT_CLICK }
  );
  await button.click({ force: options.force === true });
  const root = page.locator("html");
  await expect(
    root,
    "the press did not leave the focus where Safari's walk puts it as its click began: on the closest element above the button with a `tabindex`, or on the page's body where none has one"
  ).toHaveAttribute(FOCUS_AT_CLICK, "walked");
  await root.evaluate((element, mark) => element.removeAttribute(mark), FOCUS_AT_CLICK);
}
