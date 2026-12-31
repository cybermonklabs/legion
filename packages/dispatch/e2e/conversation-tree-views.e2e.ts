/** @stack real scratch: prints where the Spec view of the tree draws its parts */
import { createHash } from "node:crypto";

import {
  answerAsk,
  baseUrl,
  createAsk,
  createIssue,
  createProject,
  e2eAgentToken,
  userHeaders,
} from "./api";
import { sessionIds } from "./session-ids";
import { expect, test } from "./test";

const SESSION = { id: sessionIds.planner, kind: "session" as const };

async function post(key: string, body: string): Promise<string> {
  const response = await fetch(new URL(`/api/v2/issues/${key}/comments`, baseUrl), {
    body: JSON.stringify({ body, under: `dispatch://${key}` }),
    headers: { ...(await userHeaders("alice")), "Content-Type": "application/json" },
    method: "POST",
  });
  expect(response.ok, await response.clone().text()).toBe(true);
  const written: { readonly id: string } = await response.json();
  return `dispatch://${key}/comment/${written.id}`;
}

async function propose(key: string, under: string, text: string): Promise<void> {
  const response = await fetch(new URL(`/api/v2/issues/${key}/node-operations`, baseUrl), {
    body: JSON.stringify({
      actor: SESSION,
      ops: [{ kind: "requirement", op: "create", text, under }],
    }),
    headers: { Authorization: `Bearer ${e2eAgentToken}`, "Content-Type": "application/json" },
    method: "POST",
  });
  expect(response.status, await response.clone().text()).toBe(200);
}

const LONG = Array.from(
  { length: 9 },
  (_, at) => `Sentence ${at + 1} says why a write that fails must stay in the log for its reader.`
).join(" ");

for (const written of [false, true]) {
test(`scratch: where the Spec draws its parts, ${written ? "with" : "without"} a written spec @webkit @firefox`, async ({ page }, testInfo) => {
  test.setTimeout(180_000);
  await createProject({ key: "PLACE", name: "Places" });
  const { key } = await createIssue({ project: "PLACE", title: "Read the places", ...(written ? { spec: `# The log\n\n${LONG}\n\n${LONG}` } : {}) });
  const why = await post(key, LONG);
  await propose(key, why, "A write that fails stays.");
  await propose(key, why, "A reader sees it.");
  const { id } = await createAsk(key, {
    options: [{ label: "The log" }, { label: "The store" }],
    question: "Where does a write go first?",
  });
  await answerAsk(id, { expected_edited_at: null, selected: ["The log"] });
  const under = `dispatch://${key}/ask/${id}`;
  await propose(key, under, `${LONG}\n\n${LONG}\n\nThe last paragraph is short.`);
  await propose(key, under, "The store never holds what the log does not.");
  const further = await createAsk(key, {
    options: [{ label: "Yes" }, { label: "No" }],
    question: "Does a failed write stay?",
    under,
  });
  await answerAsk(further.id, { expected_edited_at: null, selected: ["Yes"] });
  await propose(key, `dispatch://${key}/ask/${further.id}`, "A failed write stays in the log.");
  await propose(key, under, "Each write goes to the log before the store.");

  const told: string[] = [];
  for (const width of [390, 800, 1280, 1440, 1600, 1920]) {
    await page.setViewportSize({ height: 900, width });
    await page.goto(`/issues/${key}/spec?conversation=tree`);
    const view = page.locator('[data-tree-view="spec"]');
    await expect(view.locator("[data-view-requirement]")).toHaveCount(6);
    if (written) await expect(page.locator('#issue-spec-panel article[aria-label="Document"]')).toContainText("Sentence 9");
    await page.addStyleTag({ content: "[data-tree-view] time { visibility: hidden }" });
    await page.evaluate(() => document.fonts.ready.then(() => {}));
    await page.waitForTimeout(1500);
    const places = await view.evaluate((root) => {
      const from = root.getBoundingClientRect();
      const box = (each: Element) => {
        const at = each.getBoundingClientRect();
        return [at.x - from.x, at.y - from.y, at.width, at.height].map(
          (value) => Math.round(value * 1000) / 1000
        );
      };
      return {
        lines: [...root.querySelectorAll("*")]
          .filter((each) => {
            const style = getComputedStyle(each);
            return style.borderTopWidth !== "0px" && style.borderLeftWidth === "0px";
          })
          .map((each) => box(each).slice(0, 3)),
        parts: [...root.querySelectorAll("[data-view-requirement], [data-view-source]")].map(
          (each) => [each.hasAttribute("data-view-source") ? "source" : "rule", ...box(each)]
        ),
        view: [from.width, from.height],
      };
    });
    const text = JSON.stringify(places);
    await page.screenshot({ path: testInfo.outputPath(`look-${written ? "written" : "plain"}-${width}.png`) });
    const picture = await view.screenshot({ animations: "disabled", caret: "hide" });
    const digest = (value: string | Buffer) =>
      createHash("sha256").update(value).digest("hex").slice(0, 16);
    told.push(
      `TOLD ${testInfo.project.name}${written ? "Written" : ""} ${width} places ${digest(text)} picture ${digest(picture)} ${text}`
    );
  }
  throw new Error(`\n${told.join("\n")}`);
});
}
