import type { BrowserContext } from "@playwright/test";

export async function withIssuePage(context: BrowserContext, login: string): Promise<void> {
  await context.addInitScript(
    ({ key }) => {
      try {
        window.localStorage.setItem(key, "outline");
      } catch {}
    },
    { key: `dispatch.issue.page:${login.toLowerCase()}` }
  );
}
