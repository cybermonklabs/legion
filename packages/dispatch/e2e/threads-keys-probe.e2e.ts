/** @stack real
 *  A probe, not a row of the suite: on the Inbox and on an issue's Threads tab, how long after j
 *  the opened thread's reply box stands in the page, how long after r its caret comes, and where
 *  letters typed at once after r end. */

import { setTimeout as sleep } from "node:timers/promises";

import { buildIssuePath } from "../web/src/features/refs/page-routes";
import { setLiveSessions } from "./agents";
import { createIssue, createProject, getIssue, patchIssue } from "./api";
import { holdReadMarks, OTHER_SESSION, seedCommentThread, THREAD_SESSION } from "./inbox-threads";
import { expect, test } from "./test";
import { asUser } from "./users";

declare global {
  interface Window {
    probeMarks?: Record<string, number>;
  }
}

const ROOT = "Probe root: does the reply box take the letters typed at once?";
const DRAFT = "half a reply";
const REPLY_BOX = ":is([data-inbox-thread-body], [data-held-foot]) textarea";

const PAGES = {
  inbox: {
    address: () => "/",
    pane: "[data-testid='inbox-reading-view'], [data-testid='inbox-pane']",
    root: "#main-content",
  },
  threads: {
    address: (key: string) => `${buildIssuePath({ key, kind: "threads" })}?threads=1`,
    pane: "#issue-threads-panel [data-testid='inbox-pane']",
    root: "#issue-threads-panel",
  },
} as const;

const SPEEDS = ["no delay", "60 ms a key", "60 ms a key, read held 400 ms"] as const;

for (const [surface, place] of Object.entries(PAGES)) {
  for (const speed of SPEEDS) {
    test(`probe: ${surface}, ${speed}`, async ({ browser }) => {
      test.setTimeout(240_000);
      await setLiveSessions([THREAD_SESSION, OTHER_SESSION]);
      await createProject({ key: "CORE", name: "Core" });
      const issue = await createIssue({ project: "CORE", title: "Probe of typing after r" });
      await patchIssue(issue.key, { assignee: "alice", priority: 3 });
      await seedCommentThread(issue.key, ROOT, "Probe reply from the session.");
      for (let repeat = 1; repeat <= 5; repeat++) {
        const context = await asUser(browser, "alice");
        try {
          const page = await context.newPage();
          await page.setViewportSize({ height: 900, width: 1440 });
          await holdReadMarks(page);
          if (speed.endsWith("400 ms")) {
            await page.route(/\/api\/v1\/comments\//, async (route) => {
              if (route.request().method() === "GET") await sleep(400);
              await route.fallback();
            });
          }
          await page.addInitScript(
            ({ box, pane }) => {
              const marks: Record<string, number> = {};
              window.probeMarks = marks;
              const replyBox = () => document.querySelector(pane)?.querySelector(box) ?? null;
              document.addEventListener(
                "keydown",
                (event) => {
                  if ((event.key === "j" || event.key === "r") && marks[event.key] === undefined) {
                    marks[event.key] = performance.now();
                  }
                },
                true
              );
              document.addEventListener(
                "focusin",
                (event) => {
                  if (marks.focus === undefined && event.target === replyBox()) {
                    marks.focus = performance.now();
                  }
                },
                true
              );
              new MutationObserver(() => {
                if (marks.box === undefined && marks.j !== undefined && replyBox() !== null) {
                  marks.box = performance.now();
                }
              }).observe(document, { childList: true, subtree: true });
            },
            { box: REPLY_BOX, pane: place.pane }
          );
          await page.goto(place.address(issue.key));
          await expect(page.locator("[data-inbox-row]").first()).toBeVisible();
          await page.keyboard.press("j");
          let words = true;
          try {
            await expect(page.locator(place.pane).getByText(ROOT).first()).toBeVisible({
              timeout: 10_000,
            });
          } catch {
            words = false;
          }
          await page.keyboard.press("r");
          if (speed === "no delay") {
            await page.keyboard.type(DRAFT);
          } else {
            await sleep(60);
            await page.keyboard.type(DRAFT, { delay: 60 });
          }
          await sleep(800);
          const seen = await page.evaluate(
            ({ box, pane, root }) => {
              const marks = window.probeMarks ?? {};
              const reply = document.querySelector(pane)?.querySelector<HTMLTextAreaElement>(box);
              const search = document
                .querySelector(root)
                ?.querySelector<HTMLInputElement>("[data-control='search-box']");
              const open = [
                ...document.querySelectorAll(
                  "[role='dialog'], [role='alertdialog'], [role='menu'], [role='listbox']"
                ),
              ]
                .filter((element) => element.getClientRects().length > 0)
                .map(
                  (element) =>
                    `${element.getAttribute("role")} ${(element.getAttribute("aria-label") ?? "").trim()}`
                );
              const active = document.activeElement;
              const at = (from: string, to: string) =>
                marks[from] === undefined || marks[to] === undefined
                  ? null
                  : Math.round(marks[to] - marks[from]);
              return {
                focus:
                  active === null || active === document.body
                    ? "nothing"
                    : `${active.tagName.toLowerCase()} ${(active.getAttribute("aria-label") ?? "").slice(0, 30)}`,
                jToBox: at("j", "box"),
                open,
                path: location.pathname,
                reply: reply?.value ?? null,
                rToFocus: at("r", "focus"),
                search: search?.value ?? null,
              };
            },
            { box: REPLY_BOX, pane: place.pane, root: place.root }
          );
          const priority = (await getIssue(issue.key)).priority;
          console.log(
            `probe-row ${JSON.stringify({ priority, repeat, speed, surface, words, ...seen })}`
          );
        } finally {
          await context.close();
        }
      }
    });
  }
}
