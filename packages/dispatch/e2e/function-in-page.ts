import type { JSHandle, Page } from "@playwright/test";

export function functionInPage<F>(page: Page, fn: F): Promise<JSHandle<F>> {
  return page.evaluateHandle<F>(`(${String(fn)})`);
}
