/** @stack real the server's own key store decides whether a repeated key writes again */
import { createPriority, dashboardOrigin, listPriorities, listPriorityActs } from "./api";
import { pendingWrites, tabEntries } from "./keyed-writes";
import { expect, type Page, test } from "./test";

const PREFIX = "dispatch.write:";

interface Kept {
  readonly key: string;
  readonly kind: string;
  readonly request: { readonly body: unknown; readonly method: string; readonly path: string };
  readonly sent: boolean;
}

async function typed(page: Page, kind: "title" | "new"): Promise<string | undefined> {
  if (kind === "new") {
    await page.goto("/priorities");
    await page.getByRole("button", { exact: true, name: "New priority" }).click();
    await page.getByLabel("Title of the new priority").fill("Mine");
    await page
      .locator('form[aria-label="New priority"]')
      .getByRole("button", { name: "Add priority" })
      .click();
    return undefined;
  }
  const { id } = await createPriority({ title: "One" });
  await page.goto(`/priorities/${id}`);
  await page.getByTestId("priority-header").getByRole("heading", { level: 1 }).click();
  const title = page.getByRole("textbox", { name: "Title" });
  await title.fill("Mine");
  await title.blur();
  return id;
}

for (const kind of ["title", "new"] as const) {
  for (const landed of [false, true]) {
    test(`a ${kind} kept at the old address whose first try ${landed ? "landed" : "never arrived"} is stored once`, async ({
      page,
    }) => {
      let held = 0;
      await page.route(
        (url) => url.pathname.startsWith("/api/v2/priorities"),
        (route) => {
          if (route.request().method() === "GET") return route.fallback();
          held += 1;
          return undefined;
        }
      );
      const id = await typed(page, kind);
      await expect.poll(async () => Object.keys(await tabEntries(page, PREFIX)).length).toBe(1);
      await expect.poll(() => held).toBe(1);
      const [text] = Object.values(await tabEntries(page, PREFIX));
      const kept = JSON.parse(text ?? "") as Kept;
      console.log(`${kind} landed=${landed} kept`, text);
      const path = kept.request.path.replace("/api/v2/", "/api/v1/");
      expect(path).toBe(id === undefined ? "/api/v1/priorities" : `/api/v1/priorities/${id}`);
      if (landed) {
        const first = await page.request.fetch(`${dashboardOrigin}${path}`, {
          data: kept.request.body,
          headers: { "Idempotency-Key": kept.key, Origin: dashboardOrigin },
          method: kept.request.method,
        });
        expect(first.ok(), await first.text()).toBe(true);
      }
      await page.addInitScript((prefix) => {
        for (const [name, value] of Object.entries(window.sessionStorage)) {
          if (!name.startsWith(prefix)) continue;
          const entry = JSON.parse(value);
          entry.request.path = entry.request.path.replace("/api/v2/", "/api/v1/");
          window.sessionStorage.setItem(name, JSON.stringify(entry));
        }
      }, PREFIX);
      const seen: string[] = [];
      page.on("response", (response) => {
        const { pathname } = new URL(response.url());
        const request = response.request();
        if (request.method() !== "GET" && pathname.includes("/priorities")) {
          seen.push(
            `${request.method()} ${pathname} ${response.status()} ${request.headers()["idempotency-key"] === kept.key}`
          );
        }
      });
      await page.reload();
      await expect.poll(() => tabEntries(page, PREFIX)).toEqual({});
      await expect(page.getByText("Mine").first()).toBeVisible();
      await expect(pendingWrites(page)).toHaveCount(0);
      expect(seen).toEqual([`${kept.request.method} ${path} ${kind === "new" ? 201 : 200} true`]);
      expect((await listPriorities()).map(({ title }) => title)).toEqual(["Mine"]);
      const [stored] = await listPriorities();
      const acts = await listPriorityActs(stored?.id ?? "");
      console.log(`${kind} landed=${landed} acts`, JSON.stringify(acts).slice(0, 700), seen);
      expect(acts.filter(({ field }) => field === "title").map(({ value }) => value)).toEqual(
        kind === "new" ? ["Mine"] : ["Mine", "One"]
      );
      expect(held).toBe(1);
    });
  }
}
