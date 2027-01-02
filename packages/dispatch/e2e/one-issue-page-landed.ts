import { expect, type Page } from "@playwright/test";

const LANDED = "landed";

export async function expectPageLanded(page: Page, { timeout = 30_000 } = {}): Promise<void> {
  await expect
    .poll(
      () =>
        page.evaluate(async (landed) => {
          if (document.querySelector("[data-issue-page]") === null) return "no [data-issue-page]";
          const panels = [
            ...document.querySelectorAll<HTMLElement>('[id^="issue-"][id$="-panel"]'),
          ].filter((panel) => panel.checkVisibility());
          if (panels.length === 0) return "no tab's panel is drawn";
          const conversation = panels.find((panel) => panel.id === "issue-conversation-panel");
          if (conversation === undefined) return landed;
          const tree = conversation.querySelector('[data-testid="tree-tab"]');
          if (tree === null) {
            return conversation.querySelector('[role="tree"], textarea') === null
              ? "the conversation is not drawn"
              : landed;
          }
          const frames = Promise.withResolvers<void>();
          requestAnimationFrame(() => requestAnimationFrame(() => frames.resolve()));
          await frames.promise;
          const active = document.activeElement;
          if (active !== null && tree.contains(active)) return landed;
          if (tree.querySelector('[role="treeitem"], [data-tree-line]') === null) return landed;
          const label = active?.getAttribute("aria-label") ?? active?.textContent ?? "";
          return `the tree holds rows and the focus is on ${active?.tagName.toLowerCase() ?? "nothing"} "${label.trim().slice(0, 40)}"`;
        }, LANDED),
      { message: "the one issue page's opening took no focus onto its tree", timeout }
    )
    .toBe(LANDED);
}
