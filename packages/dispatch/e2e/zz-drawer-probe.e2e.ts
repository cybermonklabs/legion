import { gotoIssue, viewportAt } from "./issue-page";
import { drawer, seedConversation } from "./issue-page-drawer";
import { nodeRow } from "./issue-page-g";
import { withIssuePage } from "./issue-page-option";
import { test as dispatchTest, expect } from "./test";

const test = dispatchTest.extend({
  context: async ({ context, signedIn }, use) => {
    if (signedIn !== false) await withIssuePage(context, signedIn);
    await use(context);
  },
});

test("probe: at 1024 px the row's focus after arrival", async ({ page }) => {
  const scene = await seedConversation();
  await page.addInitScript(() => {
    const t0 = performance.now();
    const log: string[] = [];
    (window as unknown as { __focusLog: string[] }).__focusLog = log;
    const name = (node: EventTarget | null) => {
      if (!(node instanceof Element)) return String(node);
      const label = node.getAttribute("aria-label") ?? "";
      const id = node.getAttribute("data-node-id") ?? "";
      const text = (node.textContent ?? "").trim().slice(0, 30);
      return `${node.tagName}[${label}|${id}|${text}]`;
    };
    document.addEventListener(
      "focusin",
      (event) => {
        log.push(
          `${Math.round(performance.now() - t0)} focusin ${name(event.target)}\n${new Error().stack?.split("\n").slice(2, 14).join("\n")}`
        );
      },
      true
    );
    document.addEventListener(
      "focusout",
      (event) => {
        log.push(
          `${Math.round(performance.now() - t0)} focusout ${name(event.target)} -> ${name((event as FocusEvent).relatedTarget)}`
        );
      },
      true
    );
    const watch = () => {
      const shown = document.querySelector('[data-testid="desktop-margin-shell"]');
      log.push(`${Math.round(performance.now() - t0)} dialog? ${shown === null ? "none" : name(shown)}`);
    };
    new MutationObserver(() => {
      const open = document.querySelector('[data-testid="desktop-margin-shell"]');
      const now = open === null ? "no" : "yes";
      if ((window as unknown as { __drawn?: string }).__drawn !== now) {
        (window as unknown as { __drawn?: string }).__drawn = now;
        watch();
      }
    }).observe(document, { childList: true, subtree: true });
    const push = history.pushState.bind(history);
    history.pushState = (...args) => {
      log.push(`${Math.round(performance.now() - t0)} pushState ${String(args[2])}`);
      push(...args);
    };
    const replace = history.replaceState.bind(history);
    history.replaceState = (...args) => {
      log.push(`${Math.round(performance.now() - t0)} replaceState ${String(args[2])}`);
      replace(...args);
    };
  });
  await page.setViewportSize(viewportAt(1024));
  await gotoIssue(page, scene.path);
  const card = drawer(page).locator(`[data-margin-item="${scene.comment}"]`);
  const visible = await card.isVisible();
  const drawerShown = await drawer(page).isVisible();
  const mark = (what: string) =>
    page.evaluate((w) => {
      (window as unknown as { __focusLog: string[] }).__focusLog.push(`-- ${w}`);
    }, what);
  await mark(`card visible ${visible}, drawer visible ${drawerShown}`);
  const row = nodeRow(page, scene.row).first();
  await mark("row.focus()");
  await row.focus();
  await mark("row.focus() returned");
  let focused = "yes";
  try {
    await expect(row).toBeFocused({ timeout: 5000 });
  } catch {
    focused = "no";
  }
  const log = await page.evaluate(() => (window as unknown as { __focusLog: string[] }).__focusLog);
  const active = await page.evaluate(() => {
    const a = document.activeElement;
    return a === null ? "null" : `${a.tagName}[${a.getAttribute("aria-label") ?? ""}|${(a.textContent ?? "").trim().slice(0, 30)}]`;
  });
  console.log(
    `PROBE2 focused=${focused} cardVisible=${visible} drawerVisible=${drawerShown} active=${active} url=${page.url()}\n${log.join("\n")}\nPROBE2-END`
  );
  expect(focused).toBe("yes");
});
