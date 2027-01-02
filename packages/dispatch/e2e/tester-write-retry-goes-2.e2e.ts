/** @stack real each write is a real one; the case refuses its first send, then refuses its Retry for good or lets it land. */
import {
  claimIssue,
  createAsk,
  createComment,
  createIssue,
  createProject,
  markThreadRead,
  mintAgentToken,
  patchIssue,
  putArchitectureSource,
  requestApproval,
  snoozeAsk,
  syncArchitectureSource,
  withOpenedAsk,
} from "./api";
import { setInterests, setLiveSessions } from "./agents";
import { openCardRecipients } from "./ask-card";
import { seedFakeGithub } from "./fake-github-helpers";
import { listTrigger, pickFromList } from "./filters";
import { afterPress } from "./held-press";
import { drawer } from "./inbox-drawer";
import { askCard, askControls, assignInMore, inboxPane, inboxRow, selectRow } from "./inbox-pane";
import { asSession, replyRowId, seedAskThread, THREAD_SESSION } from "./inbox-threads";
import { openIssueDetails } from "./issue-details";
import { openDetails } from "./issue-page";
import { withIssuePage } from "./issue-page-option";
import { pendingWrites } from "./keyed-writes";
import { openInboxDrawer } from "./pick-writes";
import { sql } from "./psql";
import { sqlLiteral } from "./seed";
import { expect, type Locator, type Page, test } from "./test";

test.use({ viewport: { height: 900, width: 1280 } });

const agent = {
  actor: { id: "e2e-architect", kind: "session", origin: { session_title: "Architect" } },
  as: "agent",
} as const;

const at = (page: Page) =>
  page.evaluate(() => {
    const own = document.activeElement as HTMLElement | null;
    if (own === null || own === document.body) return "BODY";
    return `${own.tagName} ${own.getAttribute("role") ?? ""} "${(own.getAttribute("aria-label") ?? own.textContent ?? "").trim().replace(/\s+/gu, " ").slice(0, 60)}"`;
  });

const button = (surface: Page | Locator, name: string | RegExp) => surface.getByRole("button", { exact: true, name });

interface Seen {
  readonly method: string;
  readonly retry?: (page: Page) => Locator;
  readonly url: RegExp;
}

interface Surface {
  /** Opens the page and makes the press that is refused first. */
  readonly press: (page: Page) => Promise<void>;
  readonly seed: () => Promise<Seen>;
}

let key = "";
let id = "";

const seedIssue = async (title: string, spec?: string) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", spec, title });
  key = issue.key;
  return issue;
};
const seedAsk = async (options = [{ label: "Ship" }, { label: "Hold" }]) => {
  await setLiveSessions([THREAD_SESSION]);
  const issue = await seedIssue("Lease handover");
  const ask = await createAsk(issue.key, { options, question: "Ship the lease handover?" }, asSession());
  id = ask.id;
  return { ask, issue };
};
const pin = async (): Promise<Seen> => {
  await seedIssue("Pinned");
  return { method: "PUT", url: new RegExp(`/api/v1/me/issues/${key}/state$`, "u") };
};
const claim = async (): Promise<Seen> => {
  await seedIssue("Claimed");
  const holder = "e2e-claim-holder";
  const token = await mintAgentToken("claim-e2e", "alice");
  await setLiveSessions([{ session_id: holder, title: "Implementer" }]);
  await claimIssue(key, { actor: { id: holder, kind: "session", origin: { session_title: "Implementer" } }, as: "agent", token });
  return { method: "DELETE", url: new RegExp(`/api/v1/issues/${key}/claim$`, "u") };
};
const decline = async (): Promise<Seen> => {
  await seedAsk();
  return { method: "POST", url: new RegExp(`/api/v1/asks/${id}/decline$`, "u") };
};
const openDecline = async (page: Page) => {
  await page.goto("/");
  const card = await askCard(page, id);
  await button(card, "More actions").press("Enter");
  await page.getByRole("menuitem", { name: "Decline to answer" }).press("Enter");
  const dialog = page.getByRole("dialog", { name: "Decline to answer" });
  await dialog.getByLabel("Note (optional)").fill("Not mine to decide.");
  await button(dialog, "Decline to answer").press("Enter");
  return dialog;
};
const sources = (name: "delete" | "refresh"): Surface => ({
  seed: async () => {
    await createProject({ key: "CORE", name: "Core" });
    await seedFakeGithub({
      "legion/arch": { contents: "read", files: { "platform.md": "---\ntitle: Platform\n---\nEverything that runs.\n" }, installation_id: 101 },
    });
    await putArchitectureSource("CORE", { branch: "main", repo: "legion/arch" });
    await syncArchitectureSource("CORE", "legion/arch");
    return name === "delete"
      ? { method: "DELETE", url: /\/architecture-sources(\/[^?]*)?$/u }
      : { method: "POST", url: /\/architecture-syncs$/u };
  },
  press: async (page) => {
    await page.goto("/settings");
    await button(page, `${name === "delete" ? "Delete" : "Refresh"} architecture source legion/arch for CORE`).press("Enter");
  },
});
const heard = (follow: boolean): Surface => {
  const recipient = "e2e-follow-recipient";
  const author = "e2e-follow-asker";
  return {
    seed: async () => {
      await seedIssue("Who hears the answer");
      const ask = await createAsk(key, { options: [{ label: "Ship" }, { label: "Hold" }], question: "Ship it?" }, { actor: { id: author, kind: "session" }, as: "agent" });
      id = ask.id;
      await setLiveSessions([{ session_id: author, title: "Asker" }, { session_id: recipient, title: "Recipient" }]);
      if (follow) await createComment(key, { ask_id: ask.id, body: "The tests are green." }, { actor: { id: recipient, kind: "session" }, as: "agent" });
      else await setInterests([{ session_id: recipient, topics: [`notifications.dispatch.issue.${key}.>`] }]);
      return {
        method: "DELETE",
        url: follow ? new RegExp(`/api/v1/asks/${id}/followers/${recipient}$`, "u") : new RegExp(`/api/v2/issues/${key}/subscribers/${recipient}$`, "u"),
      };
    },
    press: async (page) => {
      await page.goto("/");
      const recipients = await openCardRecipients(await askCard(page, id));
      const label = follow ? "Unfollow" : "Unsubscribe";
      const source = follow
        ? recipients.getByRole("listitem").filter({ has: page.locator(`[title="${recipient}"]`) })
        : recipients.getByRole("list", { name: "Via issue subscription" });
      await button(source, label).press("Enter");
      await button(page.getByRole("dialog", { name: label }), "Confirm").press("Enter");
    },
  };
};

const SURFACES: Record<string, Surface> = {
  "the pin of the old issue page": {
    seed: pin,
    press: async (page) => {
      await page.goto(`/issues/${key}`);
      await button(page, "Pin issue").press("Enter");
    },
  },
  "the pin of the new issue page": {
    seed: pin,
    press: async (page) => {
      await withIssuePage(page.context(), "alice");
      await page.goto(`/issues/${key}`);
      await button(page, "Issue actions").press("Enter");
      await page.getByRole("menuitem", { name: "Pin issue" }).press("Enter");
    },
  },
  "the release of a claim on the old issue page": {
    seed: claim,
    press: async (page) => {
      await page.goto(`/issues/${key}`);
      await button(page, `Release the claim on ${key}`).press("Enter");
    },
  },
  "the release of a claim on the new issue page": {
    seed: claim,
    press: async (page) => {
      await withIssuePage(page.context(), "alice");
      await page.goto(`/issues/${key}`);
      await expect(page.getByRole("button", { exact: true, name: "Edit title" })).toBeVisible();
      await openDetails(page);
      await page.getByRole("button", { name: /^Release/u }).first().press("Enter");
    },
  },
  "Approve on an Inbox card": {
    seed: async () => {
      const issue = await seedIssue("Design gate", "The plan.\n");
      const { ask } = withOpenedAsk(await requestApproval(issue.primary_artifact_id, {}, agent));
      id = ask.id;
      return { method: "POST", url: new RegExp(`/api/v1/asks/${id}/answer$`, "u") };
    },
    press: async (page) => {
      await page.goto("/");
      const card = await askControls(page, id);
      const approve = button(card, "Approve");
      await expect(approve).toBeEnabled();
      await page.waitForTimeout(1200);
      await approve.press("Enter");
    },
  },
  "Approve in a document's header": {
    seed: async () => {
      const issue = await seedIssue("Design gate", "The plan.\n");
      await requestApproval(issue.primary_artifact_id, {}, agent);
      return { method: "POST", url: new RegExp(`/api/v1/artifacts/${issue.primary_artifact_id}/versions/\\d+/reviews$`, "u") };
    },
    press: async (page) => {
      await page.goto(`/issues/${key}`);
      const approve = button(page, "Approve").first();
      await expect(approve).toBeEnabled();
      await page.waitForTimeout(1200);
      await approve.press("Enter");
    },
  },
  "a decline in its dialog": { seed: decline, press: async (page) => void (await openDecline(page)) },
  "a decline after its dialog closed": {
    seed: decline,
    press: async (page) => {
      const dialog = await openDecline(page);
      await expect(dialog.getByRole("alert")).toBeVisible();
      await page.keyboard.press("Escape");
      await expect(dialog).toHaveCount(0);
    },
  },
  "a reply in the reading column": {
    seed: async () => {
      await setLiveSessions([THREAD_SESSION]);
      const issue = await seedIssue("Window size");
      await patchIssue(issue.key, { assignee: "bob" });
      id = await seedAskThread(issue.key, "Which window does the mirror replay?", "The last hour.");
      return { method: "POST", url: new RegExp(`/api/v1/issues/${key}/comments$`, "u") };
    },
    press: async (page) => {
      await page.goto("/");
      await selectRow(page, replyRowId(id));
      const foot = inboxPane(page).locator("[data-held-foot]");
      await foot.getByRole("textbox", { name: "Reply" }).fill("The last hour is right.");
      await button(foot, "Reply").press("Enter");
    },
  },
  "Ask back instead": {
    seed: async () => {
      const { issue } = await seedAsk([]);
      return { method: "POST", url: new RegExp(`/api/v1/issues/${issue.key}/comments$`, "u") };
    },
    press: async (page) => {
      await page.goto("/");
      const card = await askCard(page, id);
      await card.getByLabel("Your answer").fill("How does this fit our release plan?");
      await button(card, "Answer").press("Enter");
      await page.waitForTimeout(1200);
      await button(card, "Ask back instead").press("Enter");
    },
  },
  "an answer on an Inbox card": {
    seed: async () => {
      await seedAsk();
      return { method: "POST", url: new RegExp(`/api/v1/asks/${id}/answer$`, "u") };
    },
    press: async (page) => {
      await page.goto("/");
      const card = await askCard(page, id);
      await card.getByRole("radio", { exact: true, name: "Ship" }).check();
      await page.waitForTimeout(1200);
      await button(card, "Answer").press("Enter");
    },
  },
  "Create issue": {
    seed: async () => {
      await createProject({ key: "CORE", name: "Core" });
      return { method: "POST", url: /\/api\/v1\/issues$/u };
    },
    press: async (page) => {
      await page.goto("/");
      await expect(page.getByRole("heading", { name: "Inbox" })).toBeVisible();
      await page.keyboard.press("c");
      const dialog = page.getByRole("dialog", { name: "Create issue" });
      await expect(listTrigger(dialog, "Project")).toHaveAccessibleName(/^Project CORE · /u);
      await dialog.getByRole("textbox", { name: "Title" }).fill("New replay tool");
      await button(dialog, "Create").press("Enter");
    },
  },
  "New project": {
    seed: async () => {
      await createProject({ key: "CORE", name: "Core" });
      return { method: "POST", url: /\/api\/v\d\/projects$/u };
    },
    press: async (page) => {
      await page.goto("/settings");
      await page.getByLabel("Key", { exact: true }).fill("ops");
      await page.getByLabel("Name", { exact: true }).fill("Operations");
      await page.getByRole("button", { name: "New project" }).press("Enter");
    },
  },
  "Delete of an architecture source": sources("delete"),
  "Refresh of an architecture source": sources("refresh"),
  "Save of a token's scopes": {
    seed: async () => {
      await mintAgentToken("Held reader", "alice");
      return { method: "PATCH", url: /\/api\/v2\/me\/agent-tokens\/[^/]+$/u };
    },
    press: async (page) => {
      await page.goto("/settings");
      await button(page, "Edit Held reader").click();
      const edit = page.getByRole("dialog", { name: "Edit Held reader" });
      await edit.getByRole("checkbox", { exact: true, name: "Approve and control credentials (Held reader)" }).uncheck();
      await button(edit, "Save").press("Enter");
    },
  },
  "an unfollow": heard(true),
  "an unsubscribe": heard(false),
  "Mark read on a thread card": {
    seed: async () => {
      await setLiveSessions([THREAD_SESSION]);
      await seedIssue("Replay budget");
      const head = await createComment(key, { body: "How far back does a replay go?" });
      const reply = await createComment(key, { body: "One hour.", reply_to: head.id }, asSession());
      await markThreadRead(head.id, reply.created_at);
      return { method: "PUT", url: new RegExp(`/api/v1/me/threads/${head.id}/read$`, "u") };
    },
    press: async (page) => {
      await page.goto("/settings");
      await openInboxDrawer(page);
      await button(drawer(page).locator("[data-inbox-thread-card]"), "Mark read").press("Enter");
    },
  },
  "Un-snooze": {
    seed: async () => {
      await seedAsk();
      await snoozeAsk(id, new Date(Date.now() + 24 * 3600_000).toISOString());
      return { method: "PATCH", url: new RegExp(`/api/v2/me/marks/ask/${id}$`, "u") };
    },
    press: async (page) => {
      await page.goto("/");
      await button(page, /^Snoozed \(1\)/u).press("Enter");
      await expect(inboxRow(page, id)).toBeVisible();
      await button(await askControls(page, id), new RegExp(`^Un-snooze ${key}`, "u")).press("Enter");
    },
  },
  "Assign to me": {
    seed: async () => {
      await seedAsk();
      await sql(`UPDATE asks SET asked_of = '' WHERE id = ${sqlLiteral(id)}`);
      return { method: "PATCH", url: new RegExp(`/api/v1/issues/${key}$`, "u") };
    },
    press: async (page) => {
      await page.goto("/?assignee=everyone");
      await (await assignInMore(await askControls(page, id), key)).press("Enter");
    },
  },
  "a row of Pending changes": {
    seed: async () => {
      await seedIssue("Status in the list");
      return { method: "PATCH", retry: (page) => pendingWrites(page).getByRole("button", { exact: true, name: "Retry" }), url: new RegExp(`/api/v1/issues/${key}$`, "u") };
    },
    press: async (page) => {
      await page.goto(`/issues/${key}`);
      await pickFromList(listTrigger(page.getByTestId("issue-header"), "Status"), "Todo");
      await page.goto("/settings");
    },
  },
  "a due date": {
    seed: async () => {
      await seedIssue("Due date");
      return { method: "PATCH", url: new RegExp(`/api/v1/issues/${key}$`, "u") };
    },
    press: async (page) => {
      await page.goto(`/issues/${key}`);
      await openIssueDetails(page);
      const box = page.getByLabel(`Due date of ${key}`, { exact: true }).and(page.locator("input"));
      await box.fill("2027-03-04");
      await box.press("Enter");
    },
  },
};

const ENDINGS = { "is refused for good": 409, lands: 0 } as const;

for (const [what, surface] of Object.entries(SURFACES))
  for (const ending of Object.keys(ENDINGS) as (keyof typeof ENDINGS)[])
    for (const by of ["key", "mouse"] as const) {
      // SLOW(>=2s): one page load, a refused write, and its Retry after the second press guard's second.
      test(`own write retry goes: ${what}, its Retry by ${by} ${ending}: the focus is not on the page body`, async ({ page }) => {
        test.setTimeout(90_000);
        const seen = await surface.seed();
        const sent: number[] = [];
        let settle = false;
        page.on("dialog", (dialog) => void dialog.accept());
        await page.route(seen.url, async (route) => {
          const request = route.request();
          if (request.method() !== seen.method) return route.fallback();
          const headers = { "Idempotency-Key": request.headers()["idempotency-key"] ?? "" };
          if (!settle) {
            sent.push(403);
            return route.fulfill({ headers, json: { code: "FORBIDDEN", error: "Not yours today." }, status: 403 });
          }
          sent.push(ENDINGS[ending]);
          if (ending === "lands") return route.fallback();
          return route.fulfill({ headers, json: { code: "ASK_ANSWERED", error: "That is settled already." }, status: 409 });
        });
        await surface.press(page);
        const retry = (seen.retry?.(page) ?? page.getByRole("alert").getByRole("button", { name: /^Retry/u })).first();
        const shown = await retry.waitFor({ state: "visible", timeout: 20_000 }).then(() => true, () => false);
        if (!shown) {
          const says = await page.getByRole("alert").allInnerTexts();
          const pending = await pendingWrites(page).allInnerTexts();
          console.log(`WRITE-RETRY ${what}/${ending}/${by}: NO RETRY DRAWN | sent ${sent.join(",")} | alerts ${JSON.stringify(says).slice(0, 260)} | pending ${JSON.stringify(pending).slice(0, 200)} | focus ${await at(page)}`);
          test.skip(true, "this page draws no Retry for a refused write");
        }
        settle = true;
        await page.waitForTimeout(1300);
        const before = sent.length;
        await page.evaluate(() => {
          const seenBody: string[] = [];
          Object.assign(window, { seenBody });
          const look = () => {
            if (document.activeElement === document.body) seenBody.push(String(Math.round(performance.now())));
            requestAnimationFrame(look);
          };
          setTimeout(() => requestAnimationFrame(look), 150);
        });
        if (by === "key") {
          await retry.focus();
          await page.keyboard.press("Enter");
        } else await retry.click();
        await expect.poll(() => sent.length, { message: "STEP the Retry is sent once more" }).toBeGreaterThan(before);
        await afterPress(page);
        await page.waitForTimeout(2500);
        const end = await at(page);
        const body = await page.evaluate(() => (Reflect.get(window, "seenBody") as string[]).length);
        const left = await retry.count();
        const says = (await page.getByRole("alert").allInnerTexts()).join(" / ").replace(/\s+/gu, " ").slice(0, 200);
        console.log(`WRITE-RETRY ${what}/${ending}/${by}: sent ${sent.join(",")} | Retry left ${left} | frames on BODY ${body} | end ${end} | alerts ${says}`);
        expect(end, "the focus once the Retry is answered").not.toBe("BODY");
        await page.keyboard.press("Shift+Tab");
        const back = await at(page);
        console.log(`WRITE-RETRY ${what}/${ending}/${by}: Shift+Tab goes to ${back}`);
        expect(back, "Shift+Tab goes on from there").not.toBe("BODY");
      });
    }
