/** @stack real each row seeds its own page; the case holds the write of one press and then refuses it, which the server does not do on demand. */
import { createHash } from "node:crypto";

import type { Message } from "../web/src/api/types";
import { agentRow, plannerSession, setLiveSessions } from "./agents";
import {
  createAgentMessage,
  createComment,
  createIssue,
  createProject,
  mintAgentToken,
  patchIssue,
  putArchitectureSource,
  putProjectAccessPerson,
  putProjectDefaultRepository,
  replyToMessageDelivery,
  syncArchitectureSource,
} from "./api";
import { setSignIns } from "./fake-broker-helpers";
import { seedFakeGithub } from "./fake-github-helpers";
import { marginCard } from "./editor";
import { listTrigger, pickFromList } from "./filters";
import { afterPress, captureControl, untilRoutesSeeRequests } from "./held-press";
import { openIssueDetails } from "./issue-details";
import { rowFacts } from "./issue-page-m";
import { withIssuePage } from "./issue-page-option";
import { LEGION_PROJECT, seedLegionDaemon } from "./legion-seed";
import { sql } from "./psql";
import { expect, type Locator, type Page, test } from "./test";
import { withAlice } from "./users";

interface Row {
  readonly control: Locator;
  readonly method: string;
  readonly goes?: true;
  readonly others?: readonly Locator[];
  readonly told?: true;
  readonly url: RegExp;
}

const button = (surface: Page | Locator, name: string | RegExp) =>
  surface.getByRole("button", { exact: true, name });

const files = { "web.md": "---\ntitle: Web\n---\nThe SPA.\n" };

async function core(page: Page): Promise<void> {
  await createProject({ key: "CORE", name: "Core" });
  page.on("dialog", (dialog) => void dialog.accept());
}

async function sources(page: Page): Promise<void> {
  await core(page);
  await seedFakeGithub({
    "acme/infra": { contents: "read", files, installation_id: 102 },
    "legion/arch": { contents: "read", files, installation_id: 101 },
  });
  await putArchitectureSource("CORE", { branch: "main", repo: "legion/arch" });
  await putArchitectureSource("CORE", { branch: "main", repo: "acme/infra" });
  await page.goto("/settings");
}

async function suggestion(reading: "new" | "old", page: Page) {
  await core(page);
  const issue = await createIssue({
    project: "CORE",
    spec: "The quick brown fox",
    title: "A suggestion to decide",
  });
  const comment = await createComment(
    issue.key,
    {
      anchor: { artifact: "spec", quote: "brown" },
      body: "Consider the other wording.",
      suggestion: { replace_with: "red" },
    },
    { login: "bob" }
  );
  if (reading === "new") {
    await withIssuePage(page.context(), "alice");
    return { facts: await rowFacts(page, issue.key, comment.id), id: comment.id };
  }
  await page.setViewportSize({ height: 900, width: 1770 });
  await page.goto(`/issues/${issue.key}/spec`);
  const facts = page.getByTestId(`margin-comment-thread:${comment.id}`);
  return { facts: (await facts.count()) > 0 ? facts : page.locator("body"), id: comment.id };
}

const ROWS: Record<string, (page: Page) => Promise<Row>> = {
  "Add source": async (page) => {
    await sources(page);
    await pickFromList(listTrigger(page, "Source project"), "CORE · Core");
    await page.getByLabel("Source repository").fill("acme/other");
    await page.getByLabel("Branch", { exact: true }).fill("main");
    return {
      control: button(page, "Add source"),
      method: "PUT",
      others: [button(page, "Delete architecture source legion/arch for CORE")],
      url: /\/architecture-sources\//u,
    };
  },
  "Delete of a source": async (page) => {
    await sources(page);
    return {
      control: button(page, "Delete architecture source legion/arch for CORE"),
      method: "DELETE",
      others: [
        button(page, "Delete architecture source acme/infra for CORE"),
        button(page, "Add source"),
      ],
      url: /\/architecture-sources\//u,
    };
  },
  "Save Legion daemon": async (page) => {
    await core(page);
    await page.goto("/settings");
    await pickFromList(listTrigger(page, "Legion project"), /^CORE · /u);
    await page.getByLabel("Legion daemon state URL").fill("http://legion.acme.internal:9731");
    return {
      control: button(page, "Save Legion daemon"),
      method: "PUT",
      url: /\/legion\/daemon$/u,
    };
  },
  "Remove of a Legion daemon": async (page) => {
    await seedLegionDaemon("http://legion.acme.internal:9731");
    await page.goto("/settings");
    return {
      goes: true,
      control: button(page, `Remove the Legion daemon of ${LEGION_PROJECT}`),
      method: "DELETE",
      url: /\/legion\/daemon$/u,
    };
  },
  "New project": async (page) => {
    await core(page);
    await page.goto("/settings");
    await page.getByLabel("Key", { exact: true }).fill("qa");
    await page.getByLabel("Name", { exact: true }).fill("Quality");
    return { control: button(page, "New project"), method: "POST", url: /\/api\/v1\/projects$/u };
  },
  "Clear of a default repository": async (page) => {
    await core(page);
    await createProject({ key: "OTHER", name: "Other" });
    await putProjectDefaultRepository("CORE", "acme/one");
    await putProjectDefaultRepository("OTHER", "acme/two");
    await page.goto("/settings");
    return {
      goes: true,
      control: button(page, "Clear the default repository of CORE"),
      method: "PATCH",
      others: [button(page, "Clear the default repository of OTHER")],
      url: /\/api\/v2\/projects\/CORE$/u,
    };
  },
  "Revoke of an agent token": async (page) => {
    await core(page);
    await mintAgentToken("First token", "alice");
    await mintAgentToken("Second token", "alice");
    await page.addInitScript(() => {
      window.confirm = () => true;
    });
    await page.goto("/settings");
    return {
      control: button(page, "Revoke First token"),
      method: "DELETE",
      others: [button(page, "Revoke Second token")],
      url: /\/api\/v2\/tokens\/[^/]+$/u,
    };
  },
  "Revoke of a sign-in": async (page) => {
    await core(page);
    const signIn = (machine: string, digit: string) => ({
      approve: false,
      created_at: "2026-10-29T10:00:00Z",
      last_used_at: "2026-11-01T10:00:00Z",
      machine: `${machine}@example-project.iam.gserviceaccount.com`,
      person: "alice",
      signin_id: `${digit.repeat(8)}-${digit.repeat(4)}-4${digit.repeat(3)}-8${digit.repeat(3)}-${digit.repeat(12)}`,
      thumbprint: digit.repeat(43),
    });
    await setSignIns([signIn("laptop", "1"), signIn("builders", "2")]);
    await page.goto("/settings");
    const row = (name: string) =>
      page.getByRole("region", { name: "Sign-ins" }).getByRole("row").filter({ hasText: name });
    await expect(row("laptop")).toHaveCount(1);
    return {
      control: row("laptop").getByRole("button"),
      method: "DELETE",
      others: [row("builders").getByRole("button")],
      url: /\/me\/signins\//u,
    };
  },
  "Disconnect GitHub": async (page) => {
    await core(page);
    await page.route("**/api/v1/me/github-account", (route) =>
      route.request().method() === "GET"
        ? route.fulfill({
            json: {
              connection_generation: "1",
              github_login: "alice-gh",
              github_user_id: "42",
              state: "connected",
            },
          })
        : route.fallback()
    );
    await page.route("**/auth/whoami", async (route) => {
      const response = await route.fetch();
      return route.fulfill({
        json: { ...(await response.json()), event_head: "0", principal_key: "a".repeat(64) },
        response,
      });
    });
    await page.goto("/settings");
    return {
      control: button(page, "Disconnect GitHub"),
      method: "DELETE",
      url: /\/me\/github-account$/u,
    };
  },
  "Save route": async (page) => {
    await core(page);
    const issue = await createIssue({ project: "CORE", title: "Hang the lanterns" });
    await page.goto(`/issues/${issue.key}`);
    await openIssueDetails(page);
    await page.getByRole("button", { name: "Messages default to no route" }).click();
    await page
      .getByRole("textbox", { exact: true, name: "Message route" })
      .fill("role:legion-controller-core");
    return {
      goes: true,
      control: button(page, "Save route"),
      method: "PATCH",
      url: new RegExp(`/issues/${issue.key}$`, "u"),
    };
  },
  "Save parent": async (page) => {
    await core(page);
    const parent = await createIssue({ project: "CORE", title: "The parent" });
    const issue = await createIssue({ project: "CORE", title: "Hang the lanterns" });
    await page.goto(`/issues/${issue.key}`);
    await openIssueDetails(page);
    await page.getByRole("button", { name: "None, set parent issue" }).click();
    await page.getByRole("textbox", { exact: true, name: "Parent" }).fill(parent.key);
    return {
      goes: true,
      control: button(page, "Save parent"),
      method: "PATCH",
      url: new RegExp(`/issues/${issue.key}$`, "u"),
    };
  },
  "Accept in the margin": async (page) => {
    const { facts } = await suggestion("old", page);
    return {
      goes: true,
      control: button(facts, "Accept suggestion").first(),
      method: "POST",
      others: [
        button(facts, "Reject suggestion").first(),
        facts.getByRole("button", { exact: true, name: "Resolve" }).first(),
      ],
      url: /\/comments\/[^/]+\/accept$/u,
    };
  },
  "Reject in the margin": async (page) => {
    const { facts } = await suggestion("old", page);
    return {
      goes: true,
      control: button(facts, "Reject suggestion").first(),
      method: "POST",
      others: [button(facts, "Accept suggestion").first()],
      url: /\/comments\/[^/]+\/reject$/u,
    };
  },
  "Resolve in the margin": async (page) => {
    await core(page);
    const issue = await createIssue({
      project: "CORE",
      spec: "The quick brown fox",
      title: "A comment to resolve",
    });
    const { id } = await createComment(
      issue.key,
      { anchor: { artifact: "spec", quote: "brown" }, body: "Is it brown?" },
      { login: "bob" }
    );
    await page.setViewportSize({ height: 900, width: 1770 });
    await page.goto(`/issues/${issue.key}/spec`);
    const card = marginCard(page, id);
    await expect(card).toBeVisible();
    const fold = card.getByRole("button", { expanded: false });
    if ((await fold.count()) > 0) await fold.first().click();
    return {
      control: button(card, "Resolve").first(),
      goes: true,
      method: "POST",
      url: /\/comments\/[^/]+\/resolve$/u,
    };
  },
  "Accept in Details": async (page) => {
    const { facts } = await suggestion("new", page);
    return {
      control: button(facts, "Accept"),
      method: "POST",
      others: [button(facts, "Reject"), button(facts, "Resolve")],
      url: /\/comments\/[^/]+\/accept$/u,
    };
  },
  "Resolve in Details": async (page) => {
    const { facts } = await suggestion("new", page);
    return {
      control: button(facts, "Resolve"),
      method: "POST",
      others: [button(facts, "Accept")],
      url: /\/comments\/[^/]+\/resolve$/u,
    };
  },
  "Pin on the new page": async (page) => {
    await core(page);
    const issue = await createIssue({ project: "CORE", title: "Hang the lanterns" });
    await withIssuePage(page.context(), "alice");
    await page.goto(`/issues/${issue.key}/conversation`);
    await expect(page.locator("[data-issue-acts]")).toBeVisible();
    return {
      control: page.locator('[data-issue-acts] [data-issue-action="pin"]'),
      told: true,
      method: "PUT",
      others: [button(page, "Close issue").first()],
      url: new RegExp(`/me/issues/${issue.key}/state$`, "u"),
    };
  },
  "Remove of a person": async (page) => {
    await core(page);
    await sql("update projects set owner = 'alice', visibility = 'private' where key = 'CORE'");
    await putProjectAccessPerson("CORE", "ann@example.com", { login: "alice" });
    await putProjectAccessPerson("CORE", "bea@example.com", { login: "alice" });
    await page.goto("/projects/CORE/access");
    return {
      control: button(page, "Remove ann@example.com"),
      method: "DELETE",
      others: [button(page, "Remove bea@example.com")],
      url: /\/access\/persons\//u,
    };
  },
  "Start next of a row": async (page) => {
    await core(page);
    const keys: string[] = [];
    for (let index = 1; index <= 3; index += 1)
      keys.push((await createIssue({ project: "CORE", title: `Hang lantern ${index}` })).key);
    for (const key of keys) await patchIssue(key, { labels: ["legion"], status: "todo" });
    await page.goto("/projects/CORE/issues?nofilter=1");
    const rows = button(page, "Start next");
    await expect(rows.first()).toBeAttached();
    return {
      control: rows.last(),
      method: "ANY",
      others: [rows.first()],
      url: /\/api\/v\d\/(?:issues|projects)\b/u,
    };
  },
  "Clear conversation": async (page) => {
    await core(page);
    await setLiveSessions([plannerSession]);
    const asked = (await createAgentMessage(plannerSession.session_id, {
      body: "First question",
      delivery: "btw",
    })) as Message;
    await replyToMessageDelivery(
      asked.id,
      { attempt: 1, body: "First answer" },
      { id: plannerSession.session_id, kind: "session" }
    );
    await page.goto("/agents");
    const card = agentRow(page, plannerSession.session_id);
    const clear = card.getByRole("button", { name: "Clear conversation" });
    await expect(card).toBeVisible();
    if ((await clear.count()) === 0) await card.getByRole("button").first().click();
    return { control: clear, method: "PUT", url: /\/me\/agents\/[^/]+\/state$/u };
  },
  Reconsider: async (page) => {
    await core(page);
    await seedFakeGithub({ "legion/arch": { contents: "read", files, installation_id: 101 } });
    await putArchitectureSource("CORE", { branch: "main", repo: "legion/arch" });
    await syncArchitectureSource("CORE", "legion/arch");
    for (const title of ["Hire someone", "Paint the office"]) {
      const issue = await createIssue({ project: "CORE", title });
      await patchIssue(issue.key, { components: { mode: "none", reason: "not code" } });
    }
    await page.goto("/projects/CORE/architecture");
    await page.getByRole("button", { name: /not architectural$/u }).click();
    const list = page.getByTestId("not-architectural-list");
    const rows = list.getByRole("button", { name: "Reconsider" });
    await expect(rows).toHaveCount(2);
    return {
      control: rows.first(),
      method: "ANY",
      others: [rows.last()],
      url: /\/api\/v\d\/issues\//u,
    };
  },
  Upload: async (page) => {
    await core(page);
    const issue = await createIssue({ project: "CORE", title: "Hang the lanterns" });
    await page.goto(`/issues/${issue.key}/artifacts`);
    await page.getByLabel("Upload artifact").setInputFiles({
      buffer: Buffer.from(createHash("sha1").update("lantern").digest("hex")),
      mimeType: "text/plain",
      name: "lantern.txt",
    });
    return {
      control: button(page, "Upload"),
      method: "ANY",
      url: /\/artifacts(?:\/uploads?)?(?:\?|$)/u,
    };
  },
  "Retry of a failed save": async (page) => {
    await core(page);
    const issue = await createIssue({ project: "CORE", title: "Hang the lanterns" });
    await page.goto(`/issues/${issue.key}`);
    let refused = 0;
    const path = `**/api/v1/issues/${issue.key}`;
    const refuse = async (route: import("@playwright/test").Route) => {
      if (route.request().method() !== "PATCH") return route.fallback();
      refused += 1;
      return route.fulfill({ json: { code: "FORBIDDEN", error: "Not now." }, status: 403 });
    };
    await page.route(path, refuse);
    await openIssueDetails(page);
    await page.getByRole("button", { name: "Messages default to no route" }).click();
    await page
      .getByRole("textbox", { exact: true, name: "Message route" })
      .fill("role:legion-controller-core");
    await button(page, "Save route").press("Enter");
    await expect.poll(() => refused).toBeGreaterThan(0);
    await page.waitForTimeout(800);
    await page.unroute(path, refuse);
    return {
      goes: true,
      control: page.getByRole("alert").getByRole("button", { name: "Retry" }).first(),
      method: "PATCH",
      url: new RegExp(`/issues/${issue.key}$`, "u"),
    };
  },
};

interface Words {
  readonly said: string;
  readonly busy: string | null;
  readonly focused: boolean;
  readonly label: string | null;
  readonly native: boolean;
  readonly stands: boolean;
  readonly text: string;
}

// SLOW(>=2s): a seeded page, one write held and then refused.
for (const [name, open] of Object.entries(ROWS))
  test(`busy words: ${name}: the words of a write that runs, and the idle ones once it is refused`, async ({
    browser,
  }) => {
    test.setTimeout(90_000);
    await withAlice(
      browser,
      async (page) => {
        const { control, goes = false, method, others = [], told = false, url } = await open(page);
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
            said: [
              node.getAttribute("aria-description") ?? "",
              node.getAttribute("title") ?? "",
            ].join(" "),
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
          `SAID busy ${name}: idle "${idle.text}" [${idle.label}] | busy "${busy.text}" [${busy.label}] focused ${busy.focused} | beside ${besideBusy.map((each) => `"${each.text}"`).join(", ")} | sent ${writes} ${sent[0]} said ${busy.said} | after "${after.text}" [${after.label}] stands ${after.stands}, focus ${focus}`
        );
        if (goes) {
          expect.soft(busy.focused || !busy.stands, "its press takes it away").toBe(true);
          expect(focus, "the focus is on a control that stays").not.toBe("BODY");
          return;
        }
        const shown = busy.text === "" ? (busy.label ?? "") : busy.text;
        const own = told ? `${shown} ${busy.said}` : shown;
        expect.soft(own, "the button's own words say that the write runs").toMatch(/ing\b.*…/u);
        if (busy.label !== null && !told)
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

// SLOW(>=2s): one form whose save is refused, then sent again by Retry and held for a moment.
for (const name of ["Add source", "Save Legion daemon", "New project"] as const)
  test(`busy words, one write of two buttons: after a refused ${name}, Retry and the form's button both say that it runs, and both are idle once it is refused again`, async ({
    browser,
  }) => {
    test.setTimeout(90_000);
    await withAlice(
      browser,
      async (page) => {
        const row = await ROWS[name]?.(page);
        if (row === undefined) throw new Error("STEP no such form");
        const { control, method, others = [], url } = row;
        await expect(control, "STEP the button is drawn").toBeVisible({ timeout: 15_000 });
        const state = { hold: undefined as Promise<void> | undefined, sent: 0 };
        await page.route(url, async (route) => {
          if (route.request().method() !== method) return route.fallback();
          state.sent += 1;
          await state.hold;
          return route.fulfill({ json: { code: "FORBIDDEN", error: "Not now." }, status: 403 });
        });
        await untilRoutesSeeRequests(page);
        const words = async (locator: Locator) =>
          (await locator.count()) === 0
            ? "gone"
            : (await locator.first().innerText()).replace(/\s+/gu, " ").trim();
        const idle = await words(control);
        await control.press("Enter");
        const line = page.getByRole("alert").filter({ hasText: "Not now." }).first();
        const retry = line.getByRole("button");
        await expect(retry, "STEP Retry is drawn").toBeVisible({ timeout: 15_000 });
        const form = await captureControl(control, name);
        const again = await captureControl(retry, `Retry of ${name}`);
        const beside = await Promise.all(others.map(words));
        const gate = Promise.withResolvers<void>();
        state.hold = gate.promise;
        const before = state.sent;
        await retry.focus();
        await page.keyboard.press("Enter");
        await expect.poll(() => state.sent, { message: "STEP it is sent again" }).toBe(before + 1);
        await afterPress(page);
        const text = (handle: typeof form) =>
          handle.evaluate((node) =>
            node.isConnected ? (node.textContent ?? "").replace(/\s+/gu, " ").trim() : "gone"
          );
        const busy = {
          beside: await Promise.all(others.map(words)),
          form: await text(form),
          retry: await text(again),
        };
        const where = await page.evaluate(() =>
          document.activeElement === document.body
            ? "BODY"
            : (document.activeElement?.textContent ?? "").trim().slice(0, 40)
        );
        gate.resolve();
        await page.waitForTimeout(1_200);
        const after = { form: await words(control), retry: await words(retry) };
        console.log(
          `SAID shared ${name}: idle "${idle}" | busy form "${busy.form}" retry "${busy.retry}" beside ${JSON.stringify(busy.beside)} focus ${where} | after form "${after.form}" retry "${after.retry}"`
        );
        expect.soft(busy.form, "the form's button names the write").toMatch(/ing\b.*…/u);
        if (busy.retry !== "gone")
          expect.soft(busy.retry, "Retry names it too").toMatch(/^Retrying…$/u);
        expect.soft(busy.beside, "a button of another write stays idle").toEqual(beside);
        expect.soft(where, "the focus stays").not.toBe("BODY");
        expect.soft(after.form, "the form's idle words come back").toBe(idle);
        expect.soft(after.retry, "Retry is idle again").toBe("Retry");

        const second = Promise.withResolvers<void>();
        state.hold = second.promise;
        const sofar = state.sent;
        const beneath = await captureControl(retry, `Retry of ${name}, not pressed`);
        await control.focus();
        await page.keyboard.press("Enter");
        await expect
          .poll(() => state.sent, { message: "STEP the form's button sends it" })
          .toBe(sofar + 1);
        await afterPress(page);
        const own = { form: await text(form), retry: await text(beneath) };
        second.resolve();
        await page.waitForTimeout(1_200);
        console.log(
          `SAID shared ${name}, by the form's button: form "${own.form}" retry "${own.retry}" | after retry "${await words(retry)}"`
        );
        expect.soft(own.form, "the pressed button names the write").toMatch(/ing\b.*…/u);
        expect(["gone", "Retry"], "a Retry nobody pressed keeps its word").toContain(own.retry);
      },
      { viewport: { height: 900, width: 1440 } }
    );
  });
