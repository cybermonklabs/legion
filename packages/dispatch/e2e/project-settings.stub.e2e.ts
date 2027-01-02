/** @stack stub The tab Settings of a project: which presses of its private switch and its Owner send
 *  a change, where the focus goes, how its three lists page and how its rows and presses are drawn.
 *  The page reads one access record that the row keeps, and each change is answered from it.
 */
import { expect, type Locator, type Page } from "@playwright/test";

import type { Result } from "../web/src/api/paths";
import { getEndpoint } from "./fake/endpoint";
import { shellEndpoints } from "./fake/endpoints/shell";
import { project } from "./fake/world";
import { listOf, listTrigger } from "./filters";
import { expectClearPresses } from "./press-areas";
import { repositoriesOf, settingsOf, settingValue } from "./project-settings";
import { fixtured } from "./stub/fixtures/fixtured";

type Access = Result<"/api/v2/projects/{key}/access", "get">;
type Repository = Result<"/api/v1/projects/{key}/architecture-sources", "get">[number];
type Me = Result<"/api/v2/me", "get">;

const OWNER = "owner@example.com";
const OPEN = "Everyone except limited members can see it";
const CLOSED = "Only the owner and the people with access can see it";
const PEOPLE = Array.from(
  { length: 23 },
  (_, at) => `person-${`${at + 1}`.padStart(2, "0")}@example.com`
);

const me: Me = {
  admin: false,
  cut: null,
  kind: "user",
  member_kind: "full",
  person: OWNER,
  project: null,
  project_scope: null,
  scopes: [],
  service: null,
  session: null,
  sign_in_required: false,
};

const repository = (given: Partial<Repository>): Repository => ({
  branch: "main",
  components: 0,
  created_at: "2026-09-10T00:00:00Z",
  created_by: { id: OWNER, kind: "user" },
  enabled: true,
  last_commit: null,
  last_error: null,
  last_sync_at: null,
  project: "CORE",
  repo: "acme/core",
  ...given,
});

const endpoints = (reader: Me) => [
  ...shellEndpoints,
  getEndpoint("/api/v2/me", () => reader),
  getEndpoint("/api/v1/projects/{key}/asks/waiting-count", () => ({ count: 0 })),
  getEndpoint("/api/v1/projects/{key}/architecture-sources", () => [
    repository({
      components: 36,
      last_commit: "3be61df5aa00",
      last_sync_at: "2026-12-30T00:00:00Z",
    }),
    repository({ components: 4, last_error: "no access to the repository", repo: "acme/infra" }),
  ]),
  getEndpoint("/api/v1/projects/{key}/legion/daemon", () => null),
  getEndpoint(
    "/api/v2/projects",
    (world) => ({
      items: world.projects.map(({ key, name }) => ({
        created_at: world.at,
        default_assignee: OWNER,
        gated_steps: [],
        key,
        name,
        open_asks: 0,
        proven_sessions: false,
      })),
      limit: 200,
      offset: 0,
      total: world.projects.length,
    }),
    ["include", "limit", "offset"]
  ),
  getEndpoint(
    "/api/v2/users",
    () => ({
      items: ["new@example.com", OWNER].map((login) => ({ login, name: null })),
      limit: 200,
      offset: 0,
      total: 2,
    }),
    ["limit", "offset"]
  ),
];

const test = fixtured(endpoints(me), { projects: [project({ key: "CORE", name: "Core" })] });
const adminTest = fixtured(endpoints({ ...me, admin: true, person: "admin@example.com" }), {
  projects: [],
});

const question = (page: Page) => page.getByRole("dialog", { name: "Make CORE public?" });
const people = (page: Page) =>
  page.getByRole("region", { exact: true, name: "People with access" });
const privateSwitch = (page: Page) => page.getByRole("switch", { name: /^Private project/ });

async function answerAccess(page: Page, given: Partial<Access> = {}) {
  const sent: unknown[] = [];
  const answer = Promise.withResolvers<void>();
  let record: Access = {
    groups: [],
    not_signed_in: [],
    owner: OWNER,
    people: [],
    project: "CORE",
    slack_channels: [],
    slack_channels_changed_at: null,
    visibility: "public",
    ...given,
  };
  await page.route("**/api/v2/projects/CORE/access{,/persons/*}", async (route) => {
    const request = route.request();
    if (request.method() !== "GET") {
      const person = decodeURIComponent(
        new URL(request.url()).pathname.split("/persons/")[1] ?? ""
      );
      const change: Partial<Access> =
        person === "" ? request.postDataJSON() : { people: [...(record.people ?? []), person] };
      sent.push(person === "" ? change : `${request.method()} ${person}`);
      await answer.promise;
      record = { ...record, ...change };
    }
    await route.fulfill({ json: record });
  });
  return { release: answer.resolve, sent };
}

async function openSwitch(
  page: Page,
  visibility: Access["visibility"],
  touch: boolean | undefined
) {
  if (touch !== true) await page.setViewportSize({ height: 900, width: 1440 });
  const { release, sent } = await answerAccess(page, { visibility });
  await page.goto(settingsOf("CORE"));
  const control = privateSwitch(page);
  await expect(control).toBeVisible();
  await control.scrollIntoViewIfNeeded();
  const box = await control.boundingBox();
  if (box === null) throw new Error("The switch could not be measured");
  const [x, y] = [box.x + box.width / 2, box.y + box.height / 2];
  const press = async (times: 1 | 2) => {
    if (touch !== true) return page.mouse.click(x, y, { clickCount: times });
    for (let tap = 0; tap < times; tap += 1) await page.touchscreen.tap(x, y);
  };
  return { control, press, release, sent };
}

test("a second press on a public project's switch sends nothing, neither while the first is out nor after its answer @phone", async ({
  hasTouch,
  page,
}) => {
  const { control, press, release, sent } = await openSwitch(page, "public", hasTouch);
  await press(2);
  await expect(control).toHaveAttribute("aria-disabled", "true");
  release();
  await expect(page.getByText(CLOSED)).toBeVisible();
  await expect(control).not.toHaveAttribute("aria-disabled");
  await expect(question(page)).toHaveCount(0);

  await press(1);
  await expect(question(page)).toBeVisible();
  await expect(page.getByText(CLOSED)).toBeVisible();
  expect(sent).toEqual([{ visibility: "private" }]);
});

test("a private project's switch asks before public, and only Make public sends it @phone", async ({
  hasTouch,
  page,
}) => {
  const { control, press, release, sent } = await openSwitch(page, "private", hasTouch);
  release();
  await press(2);
  await expect(question(page)).toHaveCount(0);
  await expect(control).toBeFocused();

  for (const leave of [
    () => page.keyboard.press("Escape"),
    () => question(page).getByRole("button", { name: "Cancel" }).click(),
  ]) {
    await press(1);
    await expect(question(page)).toContainText("Everyone except limited members can then read it.");
    await leave();
    await expect(question(page)).toHaveCount(0);
    await expect(control).toBeFocused();
  }
  await expect(control).toBeChecked();
  expect(sent).toEqual([]);

  await press(1);
  await question(page).getByRole("button", { name: "Make public" }).click();
  await expect(page.getByText(OPEN)).toBeVisible();
  await expect(control).not.toBeChecked();
  expect(sent).toEqual([{ visibility: "public" }]);
});

test("a picked owner is asked about first, and only Transfer sends it @phone", async ({ page }) => {
  const { release, sent } = await answerAccess(page);
  release();
  await page.goto(settingsOf("CORE"));
  const owner = listTrigger(page, "Owner");
  const dialog = page.getByRole("dialog", { exact: true, name: "Transfer CORE?" });
  for (const leave of ["Cancel", "Transfer"]) {
    await owner.click();
    await listOf(owner).getByRole("option", { exact: true, name: "new@example.com" }).click();
    await expect(dialog).toContainText(`new@example.com becomes the owner in place of ${OWNER}.`);
    expect(sent).toEqual([]);
    await dialog.getByRole("button", { exact: true, name: leave }).click();
    await expect(dialog).toHaveCount(0);
  }
  await expect(settingValue(page, "Owner")).toContainText("new@example.com");
  await expect(privateSwitch(page)).toHaveCount(0);
  expect(sent).toEqual([{ owner: "new@example.com" }]);
});

// SLOW(>=2s): two loads of the page, each with its three lists.
test("23 people take five rows of the tab, and Next shows the following five beside the other lists @phone", async ({
  page,
}) => {
  await answerAccess(page, { groups: ["operators"], people: PEOPLE });
  await page.goto(settingsOf("CORE"));
  const remove = people(page).getByRole("button", { name: /^Remove person/ });
  const names = () =>
    remove.evaluateAll((all) => all.map((one) => one.getAttribute("aria-label")?.slice(7)));
  await expect(remove).toHaveCount(5);
  expect(await names()).toEqual(PEOPLE.slice(0, 5));
  await expect(people(page)).toContainText("23");

  await people(page).getByRole("button", { name: /^Next/ }).click();
  await expect.poll(names).toEqual(PEOPLE.slice(5, 10));
  await expect(page).toHaveURL(/[?&]people\.?[a-z_]*page=2/i);
  await expect(repositoriesOf(page).getByRole("row", { name: "acme/core" })).toBeVisible();
  await expect(page.getByRole("row", { name: "operators" })).toBeVisible();

  await page.reload();
  await expect.poll(names).toEqual(PEOPLE.slice(5, 10));
});

const drawnRows = (list: Locator) =>
  list
    .getByRole("row")
    .evaluateAll((rows) =>
      rows
        .filter((row) => row.querySelector("td, [role=cell], [role=gridcell]") !== null)
        .map((row) => row.getBoundingClientRect().height)
    );

test("at 1440 px a row of each list is 37 px high, and the repositories' numbers end where their heading ends", async ({
  page,
}) => {
  await page.setViewportSize({ height: 900, width: 1440 });
  await answerAccess(page, { groups: ["operators"], people: PEOPLE });
  await page.goto(settingsOf("CORE"));
  await expect(repositoriesOf(page).getByRole("row", { name: "acme/core" })).toBeVisible();
  for (const name of ["People with access", "Groups with access", "Architecture repositories"]) {
    const list = page.getByRole("region", { exact: true, name });
    await expect.poll(async () => (await drawnRows(list)).length).toBeGreaterThan(0);
    expect(new Set(await drawnRows(list)), `the rows of ${name}`).toEqual(new Set([37]));
  }
  const ends = await repositoriesOf(page).evaluate((region) => {
    const endOf = (words: string) => {
      const walk = document.createTreeWalker(region, NodeFilter.SHOW_TEXT);
      for (let node = walk.nextNode(); node !== null; node = walk.nextNode()) {
        if (node.textContent?.trim() !== words) continue;
        const range = document.createRange();
        range.selectNodeContents(node);
        const { right, width } = range.getBoundingClientRect();
        if (width > 1) return Math.round(right);
      }
      return null;
    };
    return ["Components", "36", "4"].map(endOf);
  });
  expect(ends[0]).not.toBeNull();
  expect(ends).toEqual([ends[0], ends[0], ends[0]]);
});

for (const width of [1280, 820, 390]) {
  test.describe(`by touch at ${width} px`, () => {
    test.use({ hasTouch: true, viewport: { height: 900, width } });

    // SLOW(>=2s): every control of the tab is brought into sight and read for its press.
    test("each control of the tab takes a press of 44 px over nothing, no list cuts its last row, and the page is as wide as the screen", async ({
      page,
    }) => {
      await answerAccess(page, { groups: ["operators"], people: PEOPLE });
      await page.goto(settingsOf("CORE"));
      await expect(repositoriesOf(page).getByRole("row", { name: "acme/infra" })).toBeVisible();
      const panel = page.getByRole("tabpanel", { exact: true, name: "Settings" });
      for (const name of [
        "People with access",
        "Groups with access",
        "Architecture repositories",
      ]) {
        const list = page.getByRole("region", { exact: true, name });
        const cut = await list.evaluate((region) => {
          const rows = [...region.querySelectorAll("[role=row], tr")];
          const last = rows.at(-1);
          let bottom = last?.getBoundingClientRect().bottom ?? 0;
          for (let at = last?.parentElement; at != null && at !== region; at = at.parentElement) {
            if (getComputedStyle(at).overflowY === "visible") continue;
            bottom -= Math.max(0, bottom - at.getBoundingClientRect().bottom);
          }
          return Math.round((last?.getBoundingClientRect().bottom ?? 0) - bottom);
        });
        expect.soft(cut, `px cut from the last row of ${name}`).toBe(0);
      }
      const buttons = panel.locator(
        "button:visible:not([role=switch]), label:visible:has([role=switch])"
      );
      for (const button of await buttons.all()) {
        await button.evaluate((drawn) => drawn.scrollIntoView({ block: "center" }));
        await expectClearPresses(button, `by touch at ${width} px`);
      }
      expect(
        await page.evaluate(
          () => document.documentElement.scrollWidth - document.documentElement.clientWidth
        ),
        "px the page is wider than the screen"
      ).toBeLessThanOrEqual(0);
    });
  });
}

test("the old address of a project's access opens its tab Settings @phone", async ({ page }) => {
  await answerAccess(page, { people: PEOPLE.slice(0, 1) });
  await page.goto("/projects/CORE/access");
  await expect(page).toHaveURL(/\/projects\/CORE\/settings$/);
  await expect(page.getByRole("tab", { exact: true, name: "Settings" })).toHaveAttribute(
    "aria-selected",
    "true"
  );
  await expect(people(page)).toContainText(PEOPLE[0] ?? "");
});

adminTest(
  "an administrator who is not in a private project adds a person to it, and sees nothing of its work",
  async ({ page }) => {
    const { release, sent } = await answerAccess(page, { visibility: "private" });
    release();
    await page.goto(settingsOf("CORE"));
    await expect(page.getByRole("heading", { level: 1, name: "CORE settings" })).toBeVisible();
    await expect(page.getByRole("tablist")).toHaveCount(0);
    await expect(page.getByText(CLOSED)).toBeVisible();
    await expect(people(page)).toContainText("Nobody is on this list.");

    const add = page.getByRole("button", { exact: true, name: "Add a person" });
    await add.click();
    await listOf(add).getByRole("option", { exact: true, name: "new@example.com" }).click();
    await page.keyboard.press("Escape");
    await expect(
      people(page).getByRole("button", { exact: true, name: "Remove new@example.com" })
    ).toBeVisible();
    expect(sent).toEqual(["PUT new@example.com"]);
    await expect(repositoriesOf(page)).toHaveCount(0);
    await expect(settingValue(page, "Default repository")).toHaveCount(0);
  }
);
