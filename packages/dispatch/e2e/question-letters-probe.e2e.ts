/** @stack real
 *  A probe, not a row of the suite: on the Inbox and on an issue's Threads tab, where the letters
 *  typed at 60 ms a key end after Enter or after the digit that picks Other on an open question,
 *  for a question in no document and for a decision whose document read is held. */

import { setTimeout as sleep } from "node:timers/promises";

import { buildIssuePath } from "../web/src/features/refs/page-routes";
import { setLiveSessions } from "./agents";
import { createAsk, createIssue, createProject, getIssue, patchIssue } from "./api";
import { indexedBlockAsk } from "./editor";
import { asSession, holdReadMarks, OTHER_SESSION, THREAD_SESSION } from "./inbox-threads";
import { expect, test } from "./test";
import { asUser } from "./users";

const DRAFT = "half a reply";
const QUESTION = "Probe question: ship the writer today?";
const DECISION = "Probe decision: which writer ships first?";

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

const QUESTIONS = ["ordinary question", "decision, document read held"] as const;
const KEYS = ["Enter", "3"] as const;

for (const [surface, place] of Object.entries(PAGES)) {
  for (const question of QUESTIONS) {
    for (const key of KEYS) {
      for (const repeat of [1, 2, 3]) {
        test(`probe: ${surface}, ${question}, ${key === "3" ? "3 picks Other" : key}, run ${repeat}`, async ({
          browser,
        }) => {
          test.setTimeout(120_000);
          {
            await setLiveSessions([THREAD_SESSION, OTHER_SESSION]);
            await createProject({ key: `P${repeat}`, name: `Probe ${repeat}` });
            const held = question !== "ordinary question";
            const issue = await createIssue(
              held
                ? {
                    project: `P${repeat}`,
                    spec: `Intro.\n\n:::ask{#writer urgency="med"}\n${DECISION}\n\n- Ship\n- Hold\n:::\n\nAfter.\n`,
                    title: "Probe of a decision",
                  }
                : { project: `P${repeat}`, title: "Probe of a question" }
            );
            await patchIssue(issue.key, { assignee: "alice", priority: 3 });
            if (held) await indexedBlockAsk(issue.key, "writer");
            else {
              await createAsk(
                issue.key,
                { options: [{ label: "Ship" }, { label: "Hold" }], question: QUESTION },
                asSession()
              );
            }
            const context = await asUser(browser, "alice");
            try {
              const page = await context.newPage();
              await page.setViewportSize({ height: 900, width: 1440 });
              await holdReadMarks(page);
              const open = Promise.withResolvers<void>();
              let heldReads = 0;
              if (held) {
                await page.route(/\/api\/v1\/artifacts\//, async (route) => {
                  if (route.request().method() === "GET") {
                    heldReads += 1;
                    await open.promise;
                  }
                  await route.fallback();
                });
              }
              await page.addInitScript(() => {
                const marks: Record<string, number> = {};
                (window as unknown as { probeMarks: Record<string, number> }).probeMarks = marks;
                document.addEventListener(
                  "keydown",
                  (event) => {
                    if (marks.key === undefined && (event.key === "Enter" || event.key === "3")) {
                      marks.key = performance.now();
                    }
                  },
                  true
                );
                document.addEventListener(
                  "focusin",
                  (event) => {
                    const target = event.target;
                    if (
                      marks.answer === undefined &&
                      target instanceof Element &&
                      target.matches("[data-ask-answer], [data-ask-answer] textarea")
                    ) {
                      marks.answer = performance.now();
                    }
                  },
                  true
                );
              });
              await page.goto(place.address(issue.key));
              let row = true;
              try {
                await expect(
                  page.locator(place.root).locator("[data-inbox-row]").first()
                ).toBeVisible({ timeout: 15_000 });
              } catch {
                row = false;
              }
              await page.keyboard.press("j");
              let words = true;
              try {
                await expect(
                  page
                    .locator(place.pane)
                    .getByText(held ? DECISION : QUESTION)
                    .filter({ visible: true })
                    .first()
                ).toBeVisible({ timeout: 10_000 });
              } catch {
                words = false;
              }
              const atKey = await page.evaluate((pane) => {
                const box = document.querySelector(pane);
                const active = document.activeElement;
                return {
                  answerAtKey: (box?.querySelectorAll("[data-ask-answer]").length ?? 0) > 0,
                  focusAtKey:
                    active === null || active === document.body
                      ? "nothing"
                      : `${active.tagName.toLowerCase()} ${active.getAttribute("data-inbox-row") === null ? "" : "row "}${(active.getAttribute("aria-label") ?? "").slice(0, 30)}`,
                  loadingAtKey:
                    (box?.querySelectorAll("[data-ask-options-pending]").length ?? 0) > 0,
                };
              }, place.pane);
              await page.keyboard.press(key);
              await sleep(60);
              await page.keyboard.type(DRAFT, { delay: 60 });
              open.resolve();
              await sleep(1_500);
              const seen = await page.evaluate(
                ({ pane, root }) => {
                  const marks =
                    (window as unknown as { probeMarks?: Record<string, number> }).probeMarks ?? {};
                  const paneBox = document.querySelector(pane);
                  const answer = [
                    ...(paneBox?.querySelectorAll<HTMLTextAreaElement>(
                      "textarea[data-ask-answer], [data-ask-answer] textarea"
                    ) ?? []),
                  ].map((box) => box.value);
                  const other = [
                    ...(paneBox?.querySelectorAll<HTMLInputElement>("input:checked") ?? []),
                  ]
                    .map((choice) => (choice.closest("label")?.textContent ?? "").trim())
                    .join(" and ");
                  const search =
                    document
                      .querySelector(root)
                      ?.querySelector<HTMLInputElement>("[data-control='search-box']")?.value ??
                    null;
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
                  return {
                    answer,
                    focus:
                      active === null || active === document.body
                        ? "nothing"
                        : `${active.tagName.toLowerCase()} ${(active.getAttribute("aria-label") ?? active.getAttribute("data-control") ?? "").slice(0, 30)}`,
                    keyToAnswerFocus:
                      marks.key === undefined || marks.answer === undefined
                        ? null
                        : Math.round(marks.answer - marks.key),
                    open,
                    path: location.pathname + location.search,
                    picked: other,
                    search,
                  };
                },
                { pane: place.pane, root: place.root }
              );
              const priority = (await getIssue(issue.key)).priority;
              console.log(
                `probe-row ${JSON.stringify({ heldReads, key, ...atKey, priority, question, repeat, row, surface, words, ...seen })}`
              );
            } finally {
              await context.close();
            }
          }
        });
      }
    }
  }
}
