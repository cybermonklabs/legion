import { test as base, expect } from "./test";

export type { CDPSession, Locator, Page, Response } from "./test";
export { expect } from "./test";

export const test = base.extend<{ pageErrors: undefined }>({
  pageErrors: [
    async ({ page }, use) => {
      const errors: string[] = [];
      const record = (error: Error) => errors.push(`${error.name}: ${error.message}`);
      page.on("pageerror", record);
      try {
        await use(undefined);
      } finally {
        page.off("pageerror", record);
        expect(errors, "uncaught page errors during this row").toEqual([]);
      }
    },
    { auto: true },
  ],
});
