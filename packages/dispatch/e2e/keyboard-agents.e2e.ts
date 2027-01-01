/** @stack real a probe that is never committed: who moves the window when a send lands */
import {
  agentRow,
  openAgents,
  plannerSession,
  pollAgentListEvery,
  reviewerSession,
  seedAgents,
  setSessionRecord,
} from "./agents";
import { onBody } from "./keyboard-issue";
import { holdPosts } from "./sends";
import { expect, test } from "./test";
import { asUser } from "./users";

const LOOKS = {
  asis: "",
  noneanywhere: "html { overflow-anchor: none !important }",
  nonelist: "[data-agents-list] { overflow-anchor: none !important }",
};

const HEIGHTS = Array.from({ length: 16 }, (_, index) => 700 + index * 4);

const CASES = [
  ...Object.entries(LOOKS).map(([look, css]) => ({ css, height: 720, look })),
  ...HEIGHTS.map((height) => ({ css: "", height, look: `sweep-${height}` })),
];

for (const { css, height, look } of CASES) {
  // SLOW(>=2s): a probe.
  test(`PROBE jump ${look}`, async ({ browser }) => {
    test.setTimeout(120_000);
    await seedAgents();
    const context = await asUser(browser, "alice", { viewport: { height, width: 1280 } });
    await pollAgentListEvery(context, 500);
    const page = await context.newPage();
    await openAgents(page);
    if (css !== "") await page.addStyleTag({ content: css });
    const planner = agentRow(page, plannerSession.session_id);
    const reviewer = agentRow(page, reviewerSession.session_id);
    await page.evaluate(() => {
      const log: string[] = [];
      Reflect.set(window, "__log", log);
      const start = performance.now();
      const at = () => `${Math.round(performance.now() - start)}ms`;
      for (const name of ["scrollBy", "scrollTo", "scroll"] as const) {
        const held = window[name].bind(window) as (...args: unknown[]) => void;
        Reflect.set(window, name, (...args: unknown[]) => {
          log.push(`${at()} CALL window.${name}(${JSON.stringify(args)}) from y=${window.scrollY}`);
          held(...args);
        });
      }
      const into = Element.prototype.scrollIntoView;
      Element.prototype.scrollIntoView = function (...args) {
        log.push(`${at()} CALL scrollIntoView on ${this.tagName}`);
        into.apply(this, args);
      };
      const focus = HTMLElement.prototype.focus;
      HTMLElement.prototype.focus = function (options) {
        log.push(
          `${at()} CALL focus on ${this.tagName} ${this.getAttribute("aria-label") ?? ""} ${JSON.stringify(options ?? null)}`
        );
        focus.call(this, options);
      };
      window.addEventListener("scroll", () => log.push(`${at()} EVENT scroll y=${window.scrollY}`), true);
      let last = "";
      const read = () => {
        const list = document.querySelector<HTMLElement>("[data-agents-list]");
        const items = [...(list?.querySelectorAll<HTMLElement>("[data-row-key]") ?? [])].map(
          (item) => {
            const box = item.getBoundingClientRect();
            const words = (item.textContent ?? "").slice(0, 10);
            return `${words}@${Math.round(box.top)}+${Math.round(box.height)}`;
          }
        );
        const field = document.querySelector<HTMLElement>("[data-agents-list] textarea");
        const now = `y=${window.scrollY} doc=${document.documentElement.scrollHeight} max=${document.documentElement.scrollHeight - document.documentElement.clientHeight} list=${list?.style.height} field=${Math.round(field?.getBoundingClientRect().height ?? 0)} ${items.join(" | ")}`;
        if (now !== last) log.push(`${at()} FRAME ${now}`);
        last = now;
        requestAnimationFrame(read);
      };
      requestAnimationFrame(read);
    });
    const send = await holdPosts(page, "**/api/v1/agents/*/messages");
    await page.keyboard.press("j");
    await expect(planner).toBeFocused();
    await page.keyboard.press("Enter");
    const composer = planner.getByRole("textbox", { name: "Comment" });
    await expect(composer).toBeFocused();
    await page.keyboard.type("Status please");
    await composer.evaluate((field) => {
      field.dispatchEvent(
        new KeyboardEvent("keydown", {
          bubbles: true,
          cancelable: true,
          code: "Enter",
          ctrlKey: true,
          key: "Enter",
        })
      );
      document
        .querySelector<HTMLElement>('[aria-label="Select Reviewer for broadcast"]')
        ?.focus();
    });
    await expect.poll(send.posts).toBe(1);
    await expect(planner.getByRole("button", { name: "Choose issue" })).toBeDisabled();
    await setSessionRecord(reviewerSession.session_id, "absent");
    await expect(reviewer).toHaveCount(0);
    await expect.poll(() => onBody(page)).toBe(true);
    const before = await page.evaluate(() => {
      (Reflect.get(window, "__log") as string[]).push("=== the send is let go");
      return window.scrollY;
    });
    send.release();
    await expect(composer).toHaveValue("");
    await page.waitForTimeout(1_500);
    const after = await page.evaluate(() => ({
      log: Reflect.get(window, "__log") as string[],
      y: window.scrollY,
    }));
    console.log(
      `JUMP ${look} before=${before} after=${after.y}\n${after.log.map((line) => `JUMPLOG ${look} ${line}`).join("\n")}`
    );
    await context.close();
  });
}
