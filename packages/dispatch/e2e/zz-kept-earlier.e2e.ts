/** @stack real the server's own key store decides whether an earlier address used the key */
import { randomUUID } from "node:crypto";

import { createPriority, dashboardOrigin, listPriorities, listPriorityActs } from "./api";
import { pendingWrites, tabEntries } from "./keyed-writes";
import { expect, type Page, test } from "./test";

interface Write {
  readonly body: Record<string, unknown>;
  readonly detail: unknown;
  readonly kind: string;
  readonly label: string;
  readonly method: "PATCH" | "POST";
  readonly path: string;
}

async function keep(page: Page, key: string, write: Write): Promise<void> {
  const { body, detail, kind, label, method, path } = write;
  const entry = {
    carried: method,
    detail,
    key,
    keyed: true,
    kind,
    label,
    login: "alice",
    made: "saved",
    presentation: "indicator",
    pressedAt: Date.now(),
    request: { body, method, path: `/api/v1${path}` },
    sent: true,
    state: { status: "sending" },
    target: null,
    version: 1,
  };
  await page.goto("/priorities");
  await expect(page.getByRole("heading", { level: 1 }).first()).toBeVisible();
  await page.evaluate(
    ({ entry, key }) => {
      window.sessionStorage.setItem(`dispatch.write:${key}`, JSON.stringify(entry));
    },
    { entry, key }
  );
}

function sends(page: Page): string[] {
  const seen: string[] = [];
  page.on("response", (response) => {
    const { pathname } = new URL(response.url());
    const method = response.request().method();
    if (method !== "GET" && pathname.includes("/priorities")) {
      seen.push(`${method} ${pathname} ${response.status()}`);
    }
  });
  return seen;
}

async function rename(): Promise<Write & { id: string }> {
  const { id } = await createPriority({ title: "One" });
  return {
    body: { expected: { title: "One" }, title: "Mine" },
    detail: { attribute: "title", expected: "One", id, text: "Mine" },
    id,
    kind: "priority-text",
    label: "Rename the priority “One” to “Mine”",
    method: "PATCH",
    path: `/priorities/${id}`,
  };
}

const NEW: Write = {
  body: { title: "Mine" },
  detail: "Mine",
  kind: "priority-new",
  label: "New priority “Mine”",
  method: "POST",
  path: "/priorities",
};

async function titles(): Promise<string[]> {
  return (await listPriorities()).map(({ title }) => title).sort();
}

for (const kind of ["title", "new"] as const) {
  for (const landed of [false, true]) {
    test(`a kept ${kind} whose first try ${landed ? "landed" : "never arrived"}`, async ({ page }) => {
      const write = kind === "title" ? await rename() : NEW;
      const key = randomUUID();
      await keep(page, key, write);
      const seen = sends(page);
      if (landed) {
        const first = await page.request.fetch(`${dashboardOrigin}/api/v1${write.path}`, {
          data: write.body,
          headers: { "Idempotency-Key": key, Origin: dashboardOrigin },
          method: write.method,
        });
        expect(first.ok(), await first.text()).toBe(true);
      }
      await page.reload();
      if (landed) {
        await expect(pendingWrites(page)).toContainText(
          `Not confirmed: ${write.label} — it may have been saved. Dispatch answered an earlier try, so look there before you write it again.`
        );
        await expect(pendingWrites(page)).toContainText("Mine");
        await expect(pendingWrites(page).getByRole("button", { name: "Retry" })).toHaveCount(0);
        await page.screenshot({ path: `/work/kept/${kind}.png` });
        await pendingWrites(page).getByRole("button", { name: "Discard" }).click();
      }
      await expect.poll(() => tabEntries(page, "dispatch.write:")).toEqual({});
      expect(seen).toEqual([
        `${write.method} /api/v2${write.path} ${landed ? 422 : kind === "new" ? 201 : 200}`,
      ]);
      expect(await titles()).toEqual(["Mine"]);
      if ("id" in write) {
        const acts = await listPriorityActs(write.id as string);
        console.log(`${kind} landed=${landed} acts`, JSON.stringify(acts).slice(0, 600));
      }
      console.log(`${kind} landed=${landed}`, seen, await titles());
    });
  }
}
