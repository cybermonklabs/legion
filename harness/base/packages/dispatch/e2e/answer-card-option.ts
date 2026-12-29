import type { BrowserContext } from "@playwright/test";

export async function withAnswerCard(context: BrowserContext, login: string): Promise<void> {
  await context.addInitScript(
    ({ key }) => {
      try {
        window.localStorage.setItem(key, "on");
      } catch {}
    },
    { key: `dispatch.search.answer-card:${login.toLowerCase()}` }
  );
}
