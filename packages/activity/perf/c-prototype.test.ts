import { afterEach, expect, test } from "bun:test";
import { registerDom } from "../web/test/dom";
import { pageState } from "./c-prototype";

await registerDom("http://activity.test/timeline?related=TEST-2&hours=24");
afterEach(() => {
  document.body.innerHTML = "";
});

/** What c-prototype's page state reads in the page now, as the browser evaluates it. */
function state(): unknown {
  return Function(`return ${pageState}`)();
}

// The control: in this DOM the state can say a page is drawn, so a page it does not call drawn is
// not drawn for want of a layout.
test("a page that shows its data is drawn", () => {
  document.body.innerHTML = `<main><header><h1>Overview</h1></header>
    <section aria-label="Sessions"><p>12 sessions in the last 24 hours</p></section></main>`;
  expect(state()).toBe("content");
});

// The shell's page for an address it cannot show (web/src/app.tsx: `main.shell-empty`, with its
// title, Dispatch's empty state and a link home) holds text, but none of the page's data.
test.each(["Invalid selection", "Page not found"])(
  "the shell's %s page is not drawn, and is final",
  (title) => {
    document.body.innerHTML = `<main class="shell-empty"><h1>${title}</h1>
    <section aria-label="Activity view unavailable"><p>Choose one experiment.</p></section>
    <a class="text-link" href="/">Open Activity</a></main>`;
    expect(state()).not.toBe("content");
    // Null would mean "still loading", and the pictures would wait 30 s for it.
    expect(state()).not.toBeNull();
  }
);
