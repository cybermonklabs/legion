/** @stack stub The switch of a project's Access page: which presses send a change, what the
 *  questions before public and about the daemon's person draw, where the focus goes, and what the
 *  page says of a switch that a store has not confirmed. The page reads one record that the row
 *  keeps, and each change is answered from it.
 */
import { expect, type Page } from "@playwright/test";

import type { Result } from "../web/src/api/paths";
import { getEndpoint } from "./fake/endpoint";
import { shellEndpoints } from "./fake/endpoints/shell";
import { project } from "./fake/world";
import { fixtured } from "./stub/fixtures/fixtured";

type Access = Result<"/api/v2/projects/{key}/access", "get">;
type Visibility = Access["visibility"];

const OWNER = "owner@example.com";
const DAEMON_PERSON = "dora@example.com";

const me: Result<"/api/v2/me", "get"> = {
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

const test = fixtured(
  [
    ...shellEndpoints,
    getEndpoint("/api/v2/me", () => me),
    getEndpoint("/api/v1/projects/{key}/asks/waiting-count", () => ({ count: 0 })),
    getEndpoint("/api/v1/projects/{key}/architecture-sources", () => []),
  ],
  { projects: [project({ key: "CORE", name: "Core" })] }
);

const question = (page: Page) => page.getByRole("dialog", { name: "Make CORE public?" });

const daemonQuestion = (page: Page) =>
  page.getByRole("dialog", { name: `This project's Legion daemon signs in for ${DAEMON_PERSON}.` });

async function openAccess(
  page: Page,
  visibility: Visibility,
  touch: boolean | undefined,
  { daemonPerson, unconfirmed = false }: { daemonPerson?: string; unconfirmed?: boolean } = {}
) {
  if (touch !== true) await page.setViewportSize({ height: 900, width: 1440 });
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
    visibility,
  };
  await page.route("**/api/v2/projects/CORE/access", async (route) => {
    const request = route.request();
    if (request.method() === "PUT") {
      const change: { visibility: Visibility; add_daemon_person?: string } = request.postDataJSON();
      sent.push(change);
      await answer.promise;
      if (daemonPerson !== undefined && change.add_daemon_person !== daemonPerson) {
        await route.fulfill({
          json: { code: "DAEMON_PERSON_NOT_LISTED", error: "not listed", person: daemonPerson },
          status: 409,
        });
        return;
      }
      record = {
        ...record,
        people: daemonPerson === undefined ? [] : [daemonPerson],
        visibility: change.visibility,
      };
      if (unconfirmed) {
        await route.fulfill({
          json: {
            code: "PRIVATE_LIST_BEHIND",
            error: "not confirmed",
            session_database_unconfirmed: true,
          },
          status: 409,
        });
        return;
      }
    }
    await route.fulfill({ json: record });
  });
  await page.goto("/projects/CORE/access");
  const control = page.getByRole("switch", { name: "Private project" });
  await expect(control).toBeVisible();
  const box = await control.boundingBox();
  if (box === null) throw new Error("The switch could not be measured");
  const [x, y] = [box.x + box.width / 2, box.y + box.height / 2];
  const press = async (times: 1 | 2) => {
    if (touch !== true) return page.mouse.click(x, y, { clickCount: times });
    for (let tap = 0; tap < times; tap += 1) await page.touchscreen.tap(x, y);
  };
  return { control, press, release: answer.resolve, sent };
}

test("a second press on a public project's switch sends nothing, neither while the first is out nor after its answer @phone", async ({
  hasTouch,
  page,
}) => {
  const { control, press, release, sent } = await openAccess(page, "public", hasTouch);
  await press(2);
  await expect(control).toHaveAttribute("aria-disabled", "true");
  release();
  await expect(page.getByText("Visibility: Private")).toBeVisible();
  await expect(control).not.toHaveAttribute("aria-disabled");
  await expect(question(page)).toHaveCount(0);

  await press(1);
  await expect(question(page)).toBeVisible();
  await expect(page.getByText("Visibility: Private")).toBeVisible();
  expect(sent).toEqual([{ visibility: "private" }]);
});

test("a private project's switch asks before public, and only Make public sends it @phone", async ({
  hasTouch,
  page,
}) => {
  const { control, press, release, sent } = await openAccess(page, "private", hasTouch);
  release();
  await press(2);
  await expect(question(page)).toHaveCount(0);
  await expect(control).toBeFocused();

  for (const leave of [
    () => page.keyboard.press("Escape"),
    () => question(page).getByRole("button", { name: "Cancel" }).click(),
  ]) {
    await press(1);
    await expect(question(page)).toContainText("Everybody can then read it.");
    await leave();
    await expect(question(page)).toHaveCount(0);
    await expect(control).toBeFocused();
  }
  await expect(control).toBeChecked();
  expect(sent).toEqual([]);

  await press(1);
  await question(page).getByRole("button", { name: "Make public" }).click();
  await expect(page.getByText("Visibility: Public")).toBeVisible();
  await expect(control).not.toBeChecked();
  expect(sent).toEqual([{ visibility: "public" }]);
});

test("a second press leaves the question about the daemon's person open, and only its answer makes the project private @phone", async ({
  hasTouch,
  page,
}) => {
  const { control, press, release, sent } = await openAccess(page, "public", hasTouch, {
    daemonPerson: DAEMON_PERSON,
  });
  release();
  const asked = daemonQuestion(page);
  const cancel = asked.getByRole("button", { name: "Cancel" });
  for (const leave of [() => page.keyboard.press("Escape"), () => cancel.click()]) {
    sent.length = 0;
    await press(2);
    await expect(asked).toContainText("Add them to the list and make the project private?");
    await press(1);
    await expect(asked).toBeVisible();
    await expect(cancel).toBeFocused();
    await leave();
    await expect(asked).toHaveCount(0);
    await expect(control).toBeFocused();
    await expect(control).not.toBeChecked();
    expect(sent).toEqual([{ visibility: "private" }]);
  }

  await press(1);
  await asked.getByRole("button", { name: "Add and make private" }).click();
  await expect(page.getByText("Visibility: Private")).toBeVisible();
  await expect(page.getByRole("button", { name: `Remove ${DAEMON_PERSON}` })).toBeVisible();
  await expect(asked).toHaveCount(0);
});

test("a switch that neither Envoy nor the session database has confirmed shows Private and a sentence for each @phone", async ({
  hasTouch,
  page,
}) => {
  const { control, press, release } = await openAccess(page, "public", hasTouch, {
    unconfirmed: true,
  });
  release();
  await press(1);
  await expect(page.getByText("Visibility: Private")).toBeVisible();
  await expect(control).toBeChecked();
  await expect(page.getByRole("alert").getByRole("paragraph")).toHaveText([
    "Make CORE private: The project is private in Dispatch. Envoy has not confirmed yet that it holds the project's messages back. Dispatch keeps trying.",
    "Make CORE private: The project is private in Dispatch. Its session database has not confirmed yet that it is closed to others. It keeps trying.",
  ]);
});
