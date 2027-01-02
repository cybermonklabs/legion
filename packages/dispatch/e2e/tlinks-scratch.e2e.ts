/** @stack real the database of release 1, before and after the drop of its message tables */
import { appendFileSync, readFileSync } from "node:fs";
import { join } from "node:path";

import { baseUrl, createIssueArtifact, deleteComment, userHeaders } from "./api";
import { historyPanel, historyShowMore } from "./issue-page-m";
import { gotoIssue, openDetails } from "./issue-page";
import { withIssuePage } from "./issue-page-option";
import { sql } from "./psql";
import { type BrowserContext, expect, type Locator, NO_SERVER_STATE, type Page, test } from "./test";
import { asUser } from "./users";

const stage = process.env.TLINKS_STAGE ?? "";
const out = process.env.TLINKS_OUT ?? "";
const after = stage === "after";

const ISSUE = "MOVED-1";
const BEFORE_RELEASE_ONE = "2027-01-01T17:26:41Z";
const BEFORE_THE_POSTS = "2027-01-01T17:26:40.5Z";
const CITED = { id: "72010635-cde4-4b44-b248-35e93942c0b9", words: "The cited message." };
const EDITED = { id: "47750169-f0ae-4f72-9720-d3f606b28e7e", words: "The edited text." };
const ANSWERED = { id: "98fd031e-6d7b-43d6-b92b-2c9c95bb4b8d", words: "The thread's root." };
const ANSWER = { id: "c9129504-4502-4015-97f4-67694e22e171", words: "A reply to the root." };
const BY_A_SESSION = { id: "44f5eab2-5385-4b40-b2d1-8d7f6a95182c", words: "A message that answers a question" };
const CITING = { id: "667e75c2-3584-4e32-ad55-c3a85bd7dbc0" };
const TO_ONE_SESSION = { id: "bede1c73-cc87-4a05-8754-904acc1b7720", words: "A direct message." };
const DOCUMENT = "old-links.md";

type Layout = "tabs" | "outline";

function say(line: string): void {
  appendFileSync(join(out, "steps.log"), `[${stage}] ${line}\n`);
}

async function shown(page: Page, step: string, part?: Locator): Promise<string> {
  const text = (await (part ?? page.locator("body")).first().innerText())
    .replace(/\s*\n\s*/gu, " | ")
    .trim();
  const url = new URL(page.url());
  say(`${step}\n    address: ${url.pathname}${url.search}${url.hash}\n    page: ${text.slice(0, 900)}`);
  await page.screenshot({
    path: join(out, `${stage}-${step.replace(/[^a-z0-9]+/giu, "-")}.jpg`),
    quality: 45,
    type: "jpeg",
  });
  return text;
}

async function as(
  browser: Parameters<typeof asUser>[0],
  login: string,
  layout: Layout,
  use: (page: Page, context: BrowserContext) => Promise<void>
): Promise<void> {
  const context = await asUser(browser, login, { viewport: { height: 900, width: 1440 } });
  try {
    if (layout === "outline") await withIssuePage(context, login);
    await use(await context.newPage(), context);
  } finally {
    await context.close();
  }
}

function landed(page: Page, layout: Layout, id: string): Locator {
  return layout === "tabs"
    ? page.locator(`[data-turn$=":${id === ANSWER.id ? ANSWERED.id : id}"][aria-current="true"]`)
    : page.locator(`[data-issue-page] [data-node-id$="${id}"]`);
}

async function opensItsComment(
  page: Page,
  layout: Layout,
  post: { id: string; words: string },
  step: string
): Promise<void> {
  const place = landed(page, layout, post.id).first();
  await expect(place, `${step}: the post is not the one the address opened`).toContainText(post.words);
  await expect(place).toBeInViewport();
  await expect(page.getByRole("heading", { name: /not found|couldn't load/iu })).toHaveCount(0);
  await shown(page, step, place);
}

const oldAddress = (id: string) => `/issues/${ISSUE}/messages/${id}`;

test.describe("c-old-links", { annotation: NO_SERVER_STATE }, () => {
  test(`0 the message tables ${after ? "are gone" : "stand"} before the browser opens anything`, async () => {
    test.setTimeout(420_000);
    const standing = async () =>
      (await sql("select coalesce(to_regclass('public.messages')::text, 'null')")).trim();
    if (after) {
      const log = () => readFileSync(process.env.TLINKS_SERVER_LOG ?? "", "utf8");
      await expect
        .poll(() => log().includes("dispatch: the message tables are gone"), {
          message: "the server's log never said that the message tables are gone",
          timeout: 400_000,
        })
        .toBe(true);
      for (const line of log().split("\n")) {
        if (/message tables|differs from its comment/u.test(line)) say(`0 server log: ${line}`);
      }
      expect(await standing()).toBe("null");
    } else {
      expect(await standing()).toBe("messages");
    }
    say(`0 to_regclass('public.messages') = ${await standing()}`);
    say(
      `0 posts: ${(
        await sql(
          "select count(*) filter (where moved and issue_key is not null) || ' moved posts on an issue, ' || count(*) filter (where moved and direct_session_id is not null) || ' moved posts to one session' from comments"
        )
      ).trim()}`
    );
    if ((await sql("select count(*) from artifacts where slug = 'old-links-md'")).trim() === "0") {
      await createIssueArtifact(
        ISSUE,
        {
          content: `# Old links\n\nIts old form is dispatch://${ISSUE}/message/${CITED.id} in this line.\n`,
          name: DOCUMENT,
        },
        { login: "alice" }
      );
    }
  });

  for (const layout of ["tabs", "outline"] as const) {
    test(`1 the old web address opens its comment (${layout})`, async ({ browser }) => {
      await as(browser, "alice", layout, async (page) => {
        for (const [what, post] of [
          ["cited", CITED],
          ["edited", EDITED],
          ["answered", ANSWERED],
          ["an answer", ANSWER],
        ] as const) {
          await page.goto(oldAddress(post.id));
          await opensItsComment(page, layout, post, `1 old address of ${what} (${layout})`);
        }
      });
    });

    test(`2 a reference in its old form opens its comment (${layout})`, async ({ browser }) => {
      await as(browser, "alice", layout, async (page) => {
        for (const [what, path, words] of [
          ["a comment", `/issues/${ISSUE}/comments/${CITING.id}`, /^\s*See /u],
          ["a document", `/issues/${ISSUE}/artifacts/old-links-md`, /^\s*Its old form is /u],
        ] as const) {
          // The outline page opens the conversation at a document's address, and draws no document there.
          if (layout === "outline" && what === "a document") continue;
          await page.goto(path);
          const link = page.locator("p").filter({ hasText: words }).locator(`a[href*="${CITED.id}"]`).first();
          await expect(link, `${what} shows no link to the post`).toBeVisible();
          say(
            `2 link in ${what} (${layout}): "${(await link.locator("xpath=ancestor::p[1]").innerText()).replace(/\s+/gu, " ")}" -> ${await link.getAttribute("href")}`
          );
          await page.screenshot({ path: join(out, `${stage}-2-link-in-${what.replace(" ", "-")}-${layout}.jpg`), quality: 45, type: "jpeg" });
          await link.click();
          await expect(page).toHaveURL(new RegExp(CITED.id, "u"));
          await opensItsComment(page, layout, CITED, `2 followed from ${what} (${layout})`);
        }
      });
    });
  }

  test("3 the activity feed shows the old post", async ({ browser }) => {
    await as(browser, "alice", "tabs", async (page) => {
      const seq = async (type: string, id: string) =>
        (
          await sql(
            `select seq from events where type = '${type}' and payload->>'id' = '${id}' and issue_key = '${ISSUE}'`
          )
        ).trim();
      await page.goto(`/issues/${ISSUE}/activity`);
      const list = page.getByRole("list", { name: "Issue activity" });
      await expect(list.getByRole("listitem").first()).toBeVisible();
      await list.getByRole("listitem").first().hover();
      const sent = list.locator(`li[data-event-seq="${await seq("message.created", CITED.id)}"]`);
      const edited = list.locator(`li[data-event-seq="${await seq("message.edited", EDITED.id)}"]`);
      for (let turn = 0; turn < 120 && !(await sent.isVisible()); turn += 1) {
        await page.mouse.wheel(0, 900);
        await page.waitForTimeout(100);
      }
      await expect(sent, "the feed has no row for the old post").toContainText("sent a message");
      await expect(edited, "the feed has no row for its edit").toContainText("edited a message");
      await shown(page, "3 activity row of the cited post", sent);
      await shown(page, "3 activity row of the edit", edited);
      await sent.getByRole("button", { exact: true, name: "Pin" }).click();
      await expect(sent.getByRole("button", { name: "Unpin" })).toBeVisible();
      const margin = page.getByTestId("margin-sheet");
      await margin.getByRole("tab", { name: "Pinned" }).click();
      await expect(margin.getByText(CITED.words)).toBeVisible();
      await shown(page, "3 the same row pinned shows its text", margin);
      const unpinned = page.waitForResponse((response) => response.request().method() !== "GET" && response.ok());
      await sent.getByRole("button", { name: "Unpin" }).click();
      await unpinned;
      await expect(sent.getByRole("button", { exact: true, name: "Pin" })).toBeVisible();
    });
  });

  test("4 the history of the issue shows the old post", async ({ browser }) => {
    await as(browser, "alice", "outline", async (page) => {
      await gotoIssue(page, `/issues/${ISSUE}`);
      await openDetails(page);
      const entry = historyPanel(page).locator(`[data-history-entry="thread:${BY_A_SESSION.id}"]`);
      await expect(historyPanel(page)).toBeVisible();
      for (let press = 0; press < 40 && !(await entry.isVisible()); press += 1) {
        await historyShowMore(page).first().click();
        await page.waitForTimeout(150);
      }
      await expect(entry, "the history has no entry for the old post").toContainText(BY_A_SESSION.words);
      await entry.scrollIntoViewIfNeeded();
      await shown(page, "4 history entry", entry);
      await page.goto(`/api/v1/comments/${EDITED.id}/history`);
      await expect(page.locator("body")).toContainText("The first text.");
      await shown(page, "4 the earlier text of the edited post");
    });
  });

  test("5 a read at a time before release 1 shows the old post", async ({ browser }) => {
    await as(browser, "alice", "tabs", async (page) => {
      for (const [path, mustShow] of [
        [`/api/v1/comments/${CITED.id}?as_of=${BEFORE_RELEASE_ONE}`, true],
        [`/api/v1/search?q=cited&as_of=${BEFORE_RELEASE_ONE}`, true],
        [`/api/v1/issues/${ISSUE}/messages/${CITED.id}?as_of=${BEFORE_RELEASE_ONE}`, false],
      ] as const) {
        const answer = await page.goto(path);
        const text = await page.locator("body").innerText();
        const at = text.indexOf(`"id":"${CITED.id}"`);
        say(
          `5 ${path}\n    status ${answer?.status()}; holds the old post: ${at >= 0}; ${text.slice(Math.max(0, at), Math.max(0, at) + 420)}`
        );
        if (mustShow) expect(at, `${path} does not hold the old post`).toBeGreaterThanOrEqual(0);
      }
      const answer = await page.goto(`/api/v1/issues/${ISSUE}/comments?as_of=${BEFORE_RELEASE_ONE}`);
      expect(answer?.status()).toBe(200);
      for (const post of [CITED, EDITED, ANSWERED, ANSWER]) {
        await expect(page.locator("body")).toContainText(post.words);
      }
      await shown(page, "5 comments as of a time before release 1");
      await page.goto(`/api/v1/issues/${ISSUE}/comments?as_of=${BEFORE_THE_POSTS}`);
      await expect(page.locator("body")).not.toContainText(CITED.words);
      await shown(page, "5 comments as of a time before the posts");
    });
  });

  test("6 search finds the old post and opens it", async ({ browser }) => {
    await as(browser, "alice", "tabs", async (page) => {
      await page.goto("/");
      await expect(page.getByRole("button", { name: /^search/iu })).toBeVisible();
      await page.locator("body").focus();
      await page.keyboard.press("Control+k");
      await page.getByRole("combobox", { name: "Search" }).fill("cited");
      const dialog = page.getByRole("dialog", { name: "Search" });
      const hit = dialog.getByRole("option").filter({ hasText: CITED.words });
      await expect(hit).toHaveCount(1);
      await shown(page, "6 search for cited", dialog);
      await hit.click();
      await expect(page).toHaveURL(new RegExp(CITED.id, "u"));
      await opensItsComment(page, "tabs", CITED, "6 opened from the search");
    });
  });

  test("7 search finds no post to one session", async ({ browser }) => {
    say(
      `7 stored: ${(await sql(`select id || ' "' || body || '" to ' || direct_session_id || ', moved ' || moved from comments where id = '${TO_ONE_SESSION.id}'`)).trim()}`
    );
    for (const login of ["alice", "bob", "carol"]) {
      const read = await fetch(new URL(`/api/v2/comments/${TO_ONE_SESSION.id}`, baseUrl), {
        headers: await userHeaders(login),
      });
      say(`7 ${login} reads the post by its id: ${read.status} ${(await read.text()).slice(0, 160)}`);
      await as(browser, login, "tabs", async (page) => {
        await page.goto("/");
        await expect(page.getByRole("button", { name: /^search/iu })).toBeVisible();
        await page.locator("body").focus();
        await page.keyboard.press("Control+k");
        const answered = page.waitForResponse(
          (response) =>
            new URL(response.url()).pathname === "/api/v2/search-results" &&
            new URL(response.url()).searchParams.get("q") === "direct"
        );
        await page.getByRole("combobox", { name: "Search" }).fill("direct");
        const body = (await (await answered).json()) as { items: { id: string; kind: string }[] };
        const dialog = page.getByRole("dialog", { name: "Search" });
        await expect(dialog).toContainText("No results for");
        expect(body.items).toEqual([]);
        await expect(dialog).not.toContainText(TO_ONE_SESSION.words);
        await shown(page, `7 ${login} searches for direct`, dialog);
      });
    }
  });

  test("8 control: with its comment deleted, the old address opens nothing", async ({ browser }) => {
    test.skip(!after, "the control deletes the post, so it runs once, at the end");
    await as(browser, "alice", "tabs", async (page) => {
      await page.goto(oldAddress(CITED.id));
      await opensItsComment(page, "tabs", CITED, "8 before the delete");
    });
    await deleteComment(CITED.id, { login: "alice" });
    say(
      `8 stored after the delete: ${(await sql(`select 'body "' || body || '", deleted ' || (deleted_at is not null) from comments where id = '${CITED.id}'`)).trim()}`
    );
    for (const layout of ["tabs", "outline"] as const) {
      await as(browser, "alice", layout, async (page) => {
        await page.goto(oldAddress(CITED.id));
        const gone = landed(page, layout, CITED.id).first();
        await expect(gone, "the page does not say that the post is gone").toContainText("Deleted by alice");
        await expect(page.getByText(CITED.words)).toHaveCount(0);
        await shown(page, `8 control: the old address after the delete (${layout})`, gone);
      });
    }
  });
});
