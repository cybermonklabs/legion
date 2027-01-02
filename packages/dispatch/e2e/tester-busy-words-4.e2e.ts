/** @stack real each row seeds its own page; the case holds the write of one press and then refuses it, which the server does not do on demand. */
import { CONTROL_LABELS } from "../web/src/features/issue-page/page-words";
import { PROPERTY_LABELS } from "../web/src/features/issue-page/property-labels";
import {
  createIssue,
  createProject,
  putProjectAccessPerson,
  putProjectDefaultRepository,
} from "./api";
import { afterPress, captureControl, untilRoutesSeeRequests } from "./held-press";
import { gotoIssue, marginShell, openDetails } from "./issue-page";
import { withIssuePage } from "./issue-page-option";
import { sql } from "./psql";
import { expect, type Locator, type Page, test } from "./test";
import { withAlice } from "./users";

interface Row {
  readonly control: Locator;
  readonly method: string;
  readonly goes?: true;
  readonly others?: readonly Locator[];
  readonly says?: Locator;
  readonly url: RegExp;
}

const button = (surface: Page | Locator, name: string | RegExp) =>
  surface.getByRole("button", { exact: true, name });

async function core(page: Page): Promise<void> {
  await createProject({ key: "CORE", name: "Core" });
  page.on("dialog", (dialog) => void dialog.accept());
}

async function newPageEditor(page: Page, editor: "parent" | "route"): Promise<Row> {
  await core(page);
  const parent = await createIssue({ project: "CORE", title: "The parent" });
  const issue = await createIssue({ project: "CORE", title: "Hang the lanterns" });
  await withIssuePage(page.context(), "alice");
  await gotoIssue(page, `/issues/${issue.key}`);
  await openDetails(page);
  const row = marginShell(page).locator(`[data-details-row="${editor}"]`);
  await row.locator('[data-details-opener="control"]').click();
  await row
    .getByRole("textbox", { exact: true, name: PROPERTY_LABELS[editor] })
    .fill(editor === "route" ? "role:legion-controller-core" : parent.key);
  return {
    goes: true,
    control: button(row, CONTROL_LABELS[editor === "route" ? "save_route" : "save_parent"]),
    method: "PATCH",
    url: new RegExp(`/issues/${issue.key}$`, "u"),
  };
}

async function accessPage(page: Page, visibility: "private" | "public"): Promise<void> {
  await core(page);
  await sql(`update projects set owner = 'alice', visibility = '${visibility}' where key = 'CORE'`);
  await putProjectAccessPerson("CORE", "ann@example.com", { login: "alice" });
  await page.goto("/projects/CORE/access");
}

const ROWS: Record<string, (page: Page) => Promise<Row>> = {
  "Save route of the new page": (page) => newPageEditor(page, "route"),
  "Save parent of the new page": (page) => newPageEditor(page, "parent"),
  "Save of a default repository": async (page) => {
    await core(page);
    await putProjectDefaultRepository("CORE", "acme/one");
    await page.goto("/settings");
    const save = button(page, "Save the default repository of CORE");
    await expect(save).toBeVisible();
    await page
      .locator("form")
      .filter({ has: save })
      .getByRole("textbox")
      .first()
      .fill("acme/three");
    return {
      control: save,
      method: "PATCH",
      others: [button(page, "Clear the default repository of CORE")],
      url: /\/api\/v2\/projects\/CORE$/u,
    };
  },
  "the switch Private project": async (page) => {
    await accessPage(page, "public");
    return {
      control: page.getByRole("switch", { exact: true, name: "Private project" }),
      method: "ANY",
      others: [button(page, "Remove ann@example.com")],
      says: page.getByRole("status").filter({ hasText: /ing…/u }),
      url: /\/api\/v\d\/projects\/CORE\b/u,
    };
  },
};

interface Words {
  readonly busy: string | null;
  readonly focused: boolean;
  readonly label: string | null;
  readonly native: boolean;
  readonly stands: boolean;
  readonly text: string;
}

// SLOW(>=2s): a seeded page, one write held and then refused.
for (const [name, open] of Object.entries(ROWS))
  test(`busy words too: ${name}: the words of a write that runs, and the idle ones once it is refused`, async ({
    browser,
  }) => {
    test.setTimeout(90_000);
    await withAlice(
      browser,
      async (page) => {
        const { control, goes = false, method, others = [], says, url } = await open(page);
        await expect(control, "STEP the button is drawn").toBeVisible({ timeout: 15_000 });
        const gate = Promise.withResolvers<void>();
        const sent: string[] = [];
        await page.route(url, async (route) => {
          const asked = route.request().method();
          if (method === "ANY" ? asked === "GET" : asked !== method) return route.fallback();
          sent.push(`${asked} ${new URL(route.request().url()).pathname}`);
          await gate.promise;
          return route.fulfill({ json: { code: "FORBIDDEN", error: "Not now." }, status: 403 });
        });
        await untilRoutesSeeRequests(page);
        const pressed = await captureControl(control, name);
        const beside = [];
        for (const other of others)
          if ((await other.count()) > 0) beside.push(await captureControl(other, `beside ${name}`));
        const read = (handle: typeof pressed): Promise<Words> =>
          handle.evaluate((node) => ({
            busy: node.getAttribute("aria-busy"),
            focused: node === document.activeElement,
            label: node.getAttribute("aria-label"),
            native: node.matches(":disabled"),
            stands: node.isConnected,
            text: (node.textContent ?? "").replace(/\s+/gu, " ").trim(),
          }));
        const idle = await read(pressed);
        const besideIdle = await Promise.all(beside.map(read));
        await control.focus();
        await page.keyboard.press("Enter");
        await expect.poll(() => sent.length, { message: "STEP one write goes out" }).toBe(1);
        await afterPress(page);
        const busy = await read(pressed);
        const line = says === undefined ? [] : await says.allTextContents();
        const besideBusy = await Promise.all(beside.map(read));
        if (!goes) {
          await page.keyboard.press("Enter");
          await afterPress(page);
        }
        const writes = sent.length;
        gate.resolve();
        await page.waitForTimeout(1_200);
        const after = await read(pressed);
        const focus = await page.evaluate(() => {
          const own = document.activeElement;
          return own === null || own === document.body
            ? "BODY"
            : `${own.tagName} ${(own.getAttribute("aria-label") ?? own.textContent ?? "").trim().slice(0, 40)}`;
        });
        console.log(
          `SAID busy ${name}: idle "${idle.text}" [${idle.label}] | busy "${busy.text}" [${busy.label}] focused ${busy.focused} | beside ${besideBusy.map((each) => `"${each.text}"`).join(", ")} | line ${line.join(" ")} | sent ${writes} ${sent[0]} | after "${after.text}" [${after.label}] stands ${after.stands}, focus ${focus}`
        );
        if (goes) {
          expect.soft(busy.focused || !busy.stands, "its press takes it away").toBe(true);
          expect(focus, "the focus is on a control that stays").not.toBe("BODY");
          return;
        }
        const own =
          says !== undefined ? line.join(" ") : busy.text === "" ? (busy.label ?? "") : busy.text;
        expect.soft(own, "the button's own words say that the write runs").toMatch(/ing\b.*…/u);
        if (busy.label !== null && says === undefined)
          expect.soft(busy.label, "its name says so too").toMatch(/ing\b/u);
        expect.soft(busy.focused, "the focus stays on it").toBe(true);
        expect.soft(busy.native, "it is not natively disabled").toBe(false);
        expect.soft(writes, "a second press sends nothing").toBe(1);
        expect
          .soft(
            besideBusy.map(({ label, text }) => ({ label, text })),
            "only the pressed one says so"
          )
          .toEqual(besideIdle.map(({ label, text }) => ({ label, text })));
        if (after.stands) expect.soft(after.text, "its idle words come back").toBe(idle.text);
        expect(focus).not.toBe("BODY");
      },
      { viewport: { height: 900, width: 1440 } }
    );
  });
