import type { JSHandle, Page } from "@playwright/test";

/** `fn` in `page`, as a handle a page function takes in its argument and calls: Playwright sends a
 *  page function's own source and nothing it closes over, so a helper the page function calls goes
 *  in this way. The handle lives as long as the page's document: a navigation takes it away, so a
 *  row makes it again after each one.
 *
 *  No page function builds a function from a string, with the `Function` constructor or `eval`:
 *  Dispatch's Content-Security-Policy allows no `'unsafe-eval'`, so a page under the enforced
 *  policy refuses it, and under the report-only policy each one is reported to `/api/csp-reports`
 *  as if the app had made it. Playwright evaluates `fn`'s source through its own protocol, which no
 *  page policy governs. */
export function functionInPage<F>(page: Page, fn: F): Promise<JSHandle<F>> {
  return page.evaluateHandle<F>(`(${String(fn)})`);
}
