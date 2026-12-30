/** @stack real the person's acts in the Conversation outline keep their place: after Answer the
 *  focus stays on the answer while a session's proposals arrive under it, keys alone choose an
 *  option and send it, Ctrl+Z takes back the person's own post, no state word is cut seven
 *  levels down at 800 and 390 px, a session's own title names its rows, the tree mode's views
 *  carry no margin, and a row's open menu is drawn whole and takes a real pointer */

import { setLiveSessions } from "./agents";
import {
  baseUrl,
  createIssue,
  createProject,
  e2eAgentToken,
  requestApproval,
  userHeaders,
} from "./api";
import { sessionIds } from "./session-ids";
import { expect, type Locator, type Page, test } from "./test";

const PROJECT = "ACTS";

const SESSION = { id: sessionIds.planner, kind: "session" as const };

const PERSON = "a-person-with-a-long-login-name";

const OPTIONS = ["The first way", "The second way", "The third way"] as const;

interface Written {
  readonly address: string;
  readonly revision: string;
}

interface ReadNode {
  readonly kind: string;
  readonly id: string;
  readonly state: string;
  readonly author?: readonly {
    readonly kind: string;
    readonly id: string;
    readonly origin?: { readonly session_title?: string };
  }[];
  readonly answer?: { readonly selected?: readonly string[]; readonly text?: string } | null;
  readonly parent?: { readonly kind: string; readonly id: string };
}

let made = false;

test.beforeEach(() => {
  made = false;
});

async function ensureMadeProject(): Promise<void> {
  if (!made) {
    await createProject({ key: PROJECT, name: "Acts that keep their place" });
    made = true;
  }
}

async function newIssue(title: string): Promise<string> {
  await ensureMadeProject();
  return (await createIssue({ project: PROJECT, title })).key;
}

async function send(path: string, body: object, as: "session" | string): Promise<Response> {
  const headers =
    as === "session" ? { Authorization: `Bearer ${e2eAgentToken}` } : await userHeaders(as);
  return fetch(new URL(path, baseUrl), {
    body: JSON.stringify(as === "session" ? { actor: SESSION, ...body } : body),
    headers: { ...headers, "Content-Type": "application/json" },
    method: "POST",
  });
}

async function comment(key: string, under: string, body: string, as = "alice"): Promise<string> {
  const response = await send(`/api/v2/issues/${key}/comments`, { body, under }, as);
  expect(response.ok, `a comment under ${under}: ${await response.clone().text()}`).toBe(true);
  return ((await response.json()) as { readonly id: string }).id;
}

async function ask(
  key: string,
  under: string,
  question: string,
  options: readonly string[]
): Promise<string> {
  const response = await send(
    `/api/v2/issues/${key}/asks`,
    { options: options.map((label) => ({ label })), question, under },
    "session"
  );
  expect(response.status, `a session's ask: ${await response.clone().text()}`).toBe(201);
  return ((await response.json()) as { readonly id: string }).id;
}

async function operate(key: string, op: object, as: "session" | string): Promise<Written> {
  const response = await send(`/api/v2/issues/${key}/node-operations`, { ops: [op] }, as);
  expect(response.status, `a node operation: ${await response.clone().text()}`).toBe(200);
  const [written] = ((await response.json()) as { readonly nodes: readonly Written[] }).nodes;
  if (written === undefined) throw new Error("the operation wrote no node");
  return written;
}

function propose(key: string, under: string, text: string): Promise<Written> {
  return operate(key, { kind: "requirement", op: "create", text, under }, "session");
}

async function readNodes(key: string): Promise<readonly ReadNode[]> {
  const response = await fetch(new URL(`/api/v2/issues/${key}/tree?view=conversation`, baseUrl), {
    headers: await userHeaders("alice"),
  });
  expect(response.status, `the conversation read: ${await response.clone().text()}`).toBe(200);
  return ((await response.json()) as { readonly nodes: readonly ReadNode[] }).nodes;
}

function rowOf(page: Page, id: string): Locator {
  return page.locator(`[data-tree-row="${id}"]`);
}

function nodeRow(address: string): string {
  return address.replace(/^dispatch:\/\//, "");
}

async function topOf(row: Locator): Promise<number> {
  return row.evaluate((element) => element.getBoundingClientRect().top);
}

async function cutWords(row: Locator): Promise<readonly string[]> {
  return row.evaluate((element) => {
    const fields = element.querySelector("[data-tree-fields]");
    if (fields === null) return ["the row draws no fields"];
    const right = Math.min(
      fields.getBoundingClientRect().right,
      element.getBoundingClientRect().right,
      document.documentElement.clientWidth
    );
    const unseen = (from: Element | null): boolean => {
      for (let each = from; each !== null && each !== element; each = each.parentElement) {
        const style = getComputedStyle(each);
        if (style.display === "none" || style.visibility === "hidden") return true;
        if (style.textOverflow === "ellipsis") return true;
        const tiny = Number.parseFloat(style.width) <= 1 && style.overflow === "hidden";
        if (style.position === "absolute" && tiny) return true;
      }
      return false;
    };
    const cut: string[] = [];
    const walker = document.createTreeWalker(fields, NodeFilter.SHOW_TEXT);
    for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
      const words = node.textContent?.trim() ?? "";
      if (words === "" || unseen(node.parentElement)) continue;
      const range = document.createRange();
      range.selectNodeContents(node);
      if ([...range.getClientRects()].some((box) => box.width > 0 && box.right > right + 0.5)) {
        cut.push(words);
      }
    }
    return cut;
  });
}

// SLOW(>=2s): one page load; a person answers by mouse while a session writes two proposals.
test("tree-answer-focus: after Answer the focus stays on the answer row, and the session's proposals arriving under it move nothing", async ({
  page,
}) => {
  await page.setViewportSize({ height: 900, width: 800 });
  await setLiveSessions([{ session_id: sessionIds.planner, title: "Architect" }]);
  const key = await newIssue("Answer and keep the place");
  const post = await comment(key, `dispatch://${key}`, "A store whose readers agree.");
  const id = await ask(key, `dispatch://${key}/comment/${post}`, "Which way first?", OPTIONS);
  await page.goto(`/issues/${key}/conversation?conversation=tree`);
  const question = rowOf(page, `ask/${id}`);
  await question.locator("label:has(> [data-ask-option])").filter({ hasText: OPTIONS[0] }).click();
  await expect(question.getByRole("radio", { name: OPTIONS[0] })).toBeChecked();
  const field = question.locator("[data-ask-answer]");
  await field.fill("The first, for now.");
  await question.locator("[data-ask-action]").click();
  const answer = rowOf(page, `ask/${id}/answer`);
  await expect(answer).toBeVisible();
  await expect(answer, "the answer row has the focus after Answer").toBeFocused();
  await expect(answer).toHaveAttribute("aria-selected", "true");
  const before = await topOf(answer);
  const under = `dispatch://${key}/ask/${id}`;
  const first = await propose(key, under, "Readers agree on the first way.");
  const second = await propose(key, under, "A reader that lags says so.");
  await expect(rowOf(page, nodeRow(first.address))).toBeVisible();
  await expect(rowOf(page, nodeRow(second.address))).toBeVisible();
  await page.waitForTimeout(300);
  expect(Math.abs((await topOf(answer)) - before), "the answer row did not move").toBeLessThan(1);
  await expect(answer, "the focus stays on the answer row").toBeFocused();
  const proposal = rowOf(page, nodeRow(first.address));
  await proposal.getByRole("button", { exact: true, name: "Accept" }).click();
  await expect(proposal).toHaveAttribute("data-tree-state", "settled");
  await expect(proposal, "Accept by mouse leaves the focus on its row").toBeFocused();
});

const DESCRIBED = [
  { description: "09:00 in my time zone, before the first build of the day", label: "Morning" },
  { description: "17:00 in my time zone, after the last build of the day", label: "Evening" },
] as const;

const SHAPES = [
  { option: DESCRIBED[1].label, shape: "an option only", words: "" },
  { option: undefined, shape: "words only", words: "Neither; at noon." },
  { option: DESCRIBED[0].label, shape: "an option and words", words: "The first, for now." },
] as const;

// SLOW(>=2s): one page load; three answers sent, one of each shape, while every frame is measured.
test("tree-answer-still: an open question draws its answer field at load, so pressing an option moves nothing, and its answer row takes the field's place at the same height, for an option only, words only, and both", async ({
  page,
}) => {
  await page.setViewportSize({ height: 900, width: 800 });
  await setLiveSessions([{ session_id: sessionIds.planner, title: "Architect" }]);
  const key = await newIssue("An answer that keeps its place");
  const post = await comment(key, `dispatch://${key}`, "A store whose readers agree.");
  const ids: string[] = [];
  for (const { shape } of SHAPES) {
    const response = await send(
      `/api/v2/issues/${key}/asks`,
      {
        options: DESCRIBED,
        question: `When do we meet, for ${shape}?`,
        under: `dispatch://${key}/comment/${post}`,
      },
      "session"
    );
    expect(response.status, `a session's ask: ${await response.clone().text()}`).toBe(201);
    ids.push(((await response.json()) as { readonly id: string }).id);
  }
  const after = await comment(key, `dispatch://${key}`, "A post after the questions.");
  await page.goto(`/issues/${key}/conversation?conversation=tree`);
  const below = rowOf(page, `comment/${after}`);
  await expect(below).toBeVisible();
  for (const id of ids) {
    const field = rowOf(page, `ask/${id}`).locator("[data-ask-answer]");
    await expect(field, "the field is drawn before any press").toBeVisible();
    await expect(field, "the field takes no focus at load").not.toBeFocused();
  }
  await page.evaluate((selector) => {
    const row = document.querySelector(selector);
    const tops: number[] = [];
    const read = () => {
      if (row !== null) tops.push(row.getBoundingClientRect().top);
      requestAnimationFrame(() => setTimeout(read, 0));
    };
    read();
    Object.assign(window, { belowTops: tops });
  }, `[data-tree-row="comment/${after}"]`);
  for (const [index, { option, shape, words }] of SHAPES.entries()) {
    const id = ids[index] ?? "";
    const question = rowOf(page, `ask/${id}`);
    const field = question.locator("[data-ask-answer]");
    await question.evaluate((element) => element.scrollIntoView({ block: "nearest" }));
    await page.waitForTimeout(100);
    const before = await topOf(below);
    await page.evaluate(() => {
      const seen = (window as unknown as { belowTops: number[] }).belowTops;
      seen.splice(0, seen.length);
    });
    if (option !== undefined) {
      const line = question.locator("label:has(> [data-ask-option])").filter({ hasText: option });
      await expect(line, "the option's description stands on its line").toContainText(
        DESCRIBED.find((each) => each.label === option)?.description ?? ""
      );
      const label = line.locator("[data-ask-option-label]");
      const width = await label.evaluate((element) => element.getBoundingClientRect().width);
      await line.click();
      await expect(question.getByRole("radio", { name: option })).toBeChecked();
      expect(
        await label.evaluate((element) => element.getBoundingClientRect().width),
        `the chosen label keeps its width (${shape})`
      ).toBe(width);
      await page.keyboard.press("Enter");
    } else {
      await question.getByRole("radio", { name: "Other" }).click();
    }
    await expect(field).toBeFocused();
    await page.waitForTimeout(200);
    expect(
      Math.abs((await topOf(below)) - before),
      `starting the answer moved nothing (${shape})`
    ).toBeLessThan(1);
    if (words !== "") await field.fill(words);
    await field.press("Control+Enter");
    const answer = rowOf(page, `ask/${id}/answer`);
    await expect(answer).toBeVisible();
    const answerLine = answer.locator("[data-tree-answer-line]");
    for (const part of [option ?? "", words]) {
      if (part !== "") await expect(answerLine).toContainText(part);
    }
    await expect(field).toHaveCount(0);
    await page.waitForTimeout(300);
    const tops = await page.evaluate(() => {
      const seen = (window as unknown as { belowTops: number[] }).belowTops;
      return seen.splice(0, seen.length);
    });
    const moved = tops.filter((top) => Math.abs(top - before) >= 1).map((top) => top - before);
    expect(moved, `no painted frame drew the row below anywhere else (${shape})`).toEqual([]);
  }
});

// SLOW(>=2s): one page load, answered with keys only.
test("tree-keys-option: keys alone answer as in the Inbox: a digit chooses an option, the arrows move the choice, Enter puts the caret in the field and Ctrl+Enter sends; the views in tree mode carry no margin", async ({
  page,
}) => {
  await page.setViewportSize({ height: 900, width: 800 });
  await setLiveSessions([{ session_id: sessionIds.planner, title: "Architect" }]);
  const key = await newIssue("Choose by keys alone");
  const post = await comment(key, `dispatch://${key}`, "A queue that keeps its order.");
  const id = await ask(
    key,
    `dispatch://${key}/comment/${post}`,
    "Which way should it keep?",
    OPTIONS
  );
  for (const view of ["spec", "verification", "decisions"]) {
    await page.goto(`/issues/${key}/${view}?conversation=tree`);
    await expect(page.locator(`#issue-${view}-panel`)).toBeVisible();
    await expect(
      page.getByText(/^Review \(\d+\)$/),
      `the ${view} view in tree mode has no margin drawer`
    ).toHaveCount(0);
  }
  await page.goto(`/issues/${key}/conversation?conversation=tree`);
  const question = rowOf(page, `ask/${id}`);
  await expect(question).toBeFocused();
  const radio = (name: string) => question.getByRole("radio", { name });
  await page.keyboard.press("2");
  await expect(radio(OPTIONS[1]), "2 chooses the second option").toBeFocused();
  await expect(radio(OPTIONS[1])).toBeChecked();
  await page.keyboard.press("ArrowUp");
  await expect(radio(OPTIONS[0])).toBeFocused();
  await expect(radio(OPTIONS[0])).toBeChecked();
  await expect(question, "the arrows stay in the question").toHaveAttribute(
    "aria-selected",
    "true"
  );
  await page.keyboard.press("Enter");
  const field = question.locator("[data-ask-answer]");
  await expect(field, "Enter on the chosen option puts the caret in the field").toBeFocused();
  await page.keyboard.press("Control+Enter");
  await expect
    .poll(
      async () =>
        (await readNodes(key)).find((node) => node.kind === "ask" && node.id === id)?.answer
          ?.selected ?? [],
      { message: "the stored answer chose the first option" }
    )
    .toEqual([OPTIONS[0]]);
});

// SLOW(>=2s): one page load; the person writes a post, a session writes under it, Ctrl+Z.
test("tree-undo-post: Ctrl+Z takes back the person's own post even with a session's proposals under it", async ({
  page,
}) => {
  await page.setViewportSize({ height: 900, width: 800 });
  await setLiveSessions([{ session_id: sessionIds.planner, title: "Architect" }]);
  const key = await newIssue("Take back a post");
  await page.goto(`/issues/${key}/conversation?conversation=tree`);
  const words = "A post the person takes back.";
  await expect(page.getByRole("textbox", { name: "Row words" })).toBeFocused();
  await page.keyboard.type(words);
  await page.keyboard.press("Escape");
  let post = "";
  await expect
    .poll(async () => {
      post = (await readNodes(key)).find((node) => node.kind === "comment")?.id ?? "";
      return post;
    })
    .not.toBe("");
  const postRow = rowOf(page, `comment/${post}`);
  await expect(postRow).toBeVisible();
  const under = `dispatch://${key}/comment/${post}`;
  const first = await propose(key, under, "The post holds a first requirement.");
  const second = await propose(key, under, "The post holds a second requirement.");
  await expect(rowOf(page, nodeRow(second.address))).toBeVisible();
  await expect(postRow, "the saved post keeps the focus while proposals arrive").toBeFocused();
  await page.keyboard.press("Control+z");
  await expect(postRow, "the post is taken back").toHaveAttribute("data-tree-state", "deleted");
  await expect(rowOf(page, nodeRow(first.address))).toBeVisible();
  await expect
    .poll(async () => (await readNodes(key)).find((node) => node.id === post)?.state)
    .toBe("deleted");
});

// SLOW(>=2s): one page load; the person writes a post after another, then takes it back by Ctrl+Z.
test("tree-undo-focus: after Ctrl+Z takes back a post with nothing under it, the focus stays in the tree and the keys still work", async ({
  page,
}) => {
  await page.setViewportSize({ height: 900, width: 800 });
  const key = await newIssue("Keys after a take back");
  const kept = await comment(key, `dispatch://${key}`, "A post that stays.");
  await page.goto(`/issues/${key}/conversation?conversation=tree`);
  const keptRow = rowOf(page, `comment/${kept}`);
  await expect(keptRow).toBeFocused();
  await page.keyboard.press("Enter");
  const field = page.getByRole("textbox", { name: "Row words" });
  await expect(field).toBeFocused();
  await page.keyboard.type("A post taken back at once.");
  await page.keyboard.press("Escape");
  let post = "";
  await expect
    .poll(async () => {
      post =
        (await readNodes(key)).find((node) => node.id !== kept && node.kind === "comment")?.id ??
        "";
      return post;
    })
    .not.toBe("");
  const postRow = rowOf(page, `comment/${post}`);
  await expect(postRow).toBeFocused();
  await page.keyboard.press("Control+z");
  await expect
    .poll(async () => (await readNodes(key)).find((node) => node.id === post)?.state ?? "gone")
    .not.toBe("live");
  const focused = () =>
    page.evaluate(() => {
      const active = document.activeElement;
      return active?.getAttribute("data-tree-row") ?? active?.tagName ?? "";
    });
  await expect.poll(focused, { message: "the focus stays on a row of the tree" }).not.toBe("BODY");
  await expect.poll(focused).toMatch(/^comment\//);
  await page.keyboard.press("Home");
  await expect(keptRow, "the keys still move in the tree").toBeFocused();
});

// SLOW(>=2s): fourteen questions five levels deep on a held clock, moved three minutes on.
test("tree-time-height: a question's row keeps its height when its time reads minutes ago, whatever the length of its by line", async ({
  page,
}) => {
  await page.setViewportSize({ height: 900, width: 800 });
  const key = await newIssue("A time that ages");
  let under = `dispatch://${key}`;
  for (let level = 1; level <= 4; level += 1) {
    under = `dispatch://${key}/comment/${await comment(key, under, `Level ${level}.`)}`;
  }
  const ids: string[] = [];
  for (let length = 1; length <= 14; length += 1) {
    const actor = { ...SESSION, origin: { session_title: `Session ${"title ".repeat(length)}` } };
    const response = await send(
      `/api/v2/issues/${key}/asks`,
      { actor, options: [], question: `Question ${length}?`, under },
      "session"
    );
    expect(response.status, `a session's ask: ${await response.clone().text()}`).toBe(201);
    ids.push(((await response.json()) as { readonly id: string }).id);
  }
  await page.clock.install({ time: new Date() });
  await page.goto(`/issues/${key}/conversation?conversation=tree`);
  const rows = ids.map((id) => rowOf(page, `ask/${id}`));
  for (const row of rows) await expect(row).toHaveAttribute("aria-level", "5");
  const heights = () =>
    Promise.all(
      rows.map((row) => row.evaluate((element) => element.getBoundingClientRect().height))
    );
  const before = await heights();
  await page.clock.fastForward("03:00");
  for (const row of rows) {
    await expect(row.locator('[data-tree-field="by"]')).toContainText("3 minutes ago");
  }
  await page.waitForTimeout(300);
  expect(await heights(), "no row's height changed with its time").toEqual(before);
  for (const row of rows) expect(await cutWords(row), "nothing in its lines is cut").toEqual([]);
});

const HEADER_SHAPES = [
  { login: PERSON, shape: "the status line already wraps" },
  { login: "a-person-with-a-name", shape: "the approval actions just fill the status line" },
] as const;

for (const { login, shape } of HEADER_SHAPES) {
  test.describe(`assigned to ${login}`, () => {
    test.use({ signedIn: login });

    // SLOW(>=2s): thirty posts so the page can scroll, one page load at 800 px, a session's approval request, then Approve.
    test(`tree-header-still: at 800 px the tree stays where it is when ${shape}, both when an approval request arrives and when the person approves`, async ({
      page,
    }) => {
      await page.setViewportSize({ height: 900, width: 800 });
      await page.goto("/");
      await ensureMadeProject();
      const issue = await createIssue({
        assignee: login,
        project: PROJECT,
        spec: "The plan.",
        title: "Approve while open",
      });
      const posts: string[] = [];
      for (let index = 1; index <= 30; index += 1) {
        posts.push(await comment(issue.key, `dispatch://${issue.key}`, `Post number ${index}.`));
      }
      await page.goto(`/issues/${issue.key}/conversation?conversation=tree`);
      const row = rowOf(page, `comment/${posts[0]}`);
      await expect(row).toBeVisible();
      await page.evaluate(() => window.scrollTo(0, 0));
      await expect.poll(() => page.evaluate(() => window.scrollY)).toBe(0);
      await page.waitForTimeout(300);
      const state = page.getByTestId("issue-state");
      const heights = () =>
        page.evaluate(() =>
          [...document.querySelectorAll('[data-testid^="issue-state"]')]
            .map(
              (each) =>
                `${each.getAttribute("data-testid")}:${Math.round(each.getBoundingClientRect().height)}`
            )
            .join(" ")
        );
      const before = await topOf(row);
      const first = await heights();
      await requestApproval(
        issue.primary_artifact_id,
        {},
        {
          actor: {
            id: sessionIds.planner,
            kind: "session",
            origin: { session_title: "Architect" },
          },
          as: "agent",
        }
      );
      await expect(page.getByTestId("issue-whose-turn")).toBeVisible();
      await expect(
        state.getByRole("button", { exact: true, name: "Request changes" })
      ).toBeVisible();
      await page.waitForTimeout(300);
      const asked = await heights();
      expect(
        Math.abs((await topOf(row)) - before),
        `the request moved nothing under the header (${first} -> ${asked})`
      ).toBeLessThan(1);
      await state.getByRole("button", { exact: true, name: "Approve" }).click();
      await expect(state.getByRole("button", { name: "Approved v1" })).toBeVisible();
      await expect(page.getByTestId("issue-whose-turn")).toHaveCount(0);
      await page.waitForTimeout(300);
      expect(
        Math.abs((await topOf(row)) - before),
        `Approve moved nothing under the header (${asked} -> ${await heights()})`
      ).toBeLessThan(1);
    });
  });
}

const DEPTHS = [
  { height: 900, title: "Seven levels at a desk", width: 800 },
  { height: 844, title: "Seven levels on a phone", width: 390 },
] as const;

test.describe("signed in with a long login", () => {
  test.use({ signedIn: PERSON });

  // SLOW(>=2s): two widths, each an issue seven levels deep and a page load.
  test("tree-depth-words: seven levels down, no state word and no kind word is cut, at 800 and 390 px", async ({
    page,
  }) => {
    await setLiveSessions([{ session_id: sessionIds.planner, title: "Architect of the deep log" }]);
    for (const size of DEPTHS) {
      await test.step(`${size.width} px`, async () => {
        await page.setViewportSize({ height: size.height, width: size.width });
        const key = await newIssue(size.title);
        let under = `dispatch://${key}`;
        for (let level = 1; level <= 6; level += 1) {
          under = `dispatch://${key}/comment/${await comment(key, under, `Level ${level}.`)}`;
        }
        const proposed = await propose(key, under, "This one waits.");
        const accepted = await propose(key, under, "This one is accepted.");
        await operate(key, { node: accepted.address, op: "settle" }, PERSON);
        const rejected = await propose(key, under, "This one is rejected by a long name.");
        await operate(key, { node: rejected.address, op: "delete" }, PERSON);
        const onPage = await propose(key, under, "This one is rejected on the page.");
        const open = await ask(key, under, "Is this one open?", []);
        const closed = await ask(key, under, "Is this one closed?", []);
        const resolved = await send(
          `/api/v1/asks/${closed}/resolve`,
          { kind: "resolved", reason: "Answered elsewhere." },
          "session"
        );
        expect(resolved.ok, `the session closes its ask: ${await resolved.clone().text()}`).toBe(
          true
        );
        const gone = await comment(key, under, "A post deleted at once.");
        await comment(key, `dispatch://${key}/comment/${gone}`, "A reply that keeps it drawn.");
        const deleted = await fetch(new URL(`/api/v2/comments/${gone}`, baseUrl), {
          body: "{}",
          headers: { ...(await userHeaders("alice")), "Content-Type": "application/json" },
          method: "DELETE",
        });
        expect(deleted.ok, `the person deletes the post: ${await deleted.clone().text()}`).toBe(
          true
        );
        await page.goto(`/issues/${key}/conversation?conversation=tree`);
        const pageRow = rowOf(page, nodeRow(onPage.address));
        await pageRow.getByRole("button", { exact: true, name: "Reject" }).click();
        await expect(pageRow).toHaveAttribute("data-tree-state", "rejected");
        await expect(pageRow.locator('[data-tree-state="rejected"]')).toContainText(PERSON);
        const rows: Record<string, Locator> = {
          accepted: rowOf(page, nodeRow(accepted.address)),
          closed: rowOf(page, `ask/${closed}`),
          deleted: rowOf(page, `comment/${gone}`),
          open: rowOf(page, `ask/${open}`),
          "page-rejected": pageRow,
          proposed: rowOf(page, nodeRow(proposed.address)),
          rejected: rowOf(page, nodeRow(rejected.address)),
        };
        await expect(rows.deleted ?? pageRow).toHaveAttribute("data-tree-state", "deleted");
        const soft = expect.configure({ soft: true });
        for (const [name, row] of Object.entries(rows)) {
          await expect(row, `${name} is drawn`).toBeVisible();
          await soft(row, `${name} stands seven levels down`).toHaveAttribute("aria-level", "7");
          await soft
            .poll(() => cutWords(row), { message: `${name}: nothing in its lines is cut` })
            .toEqual([]);
        }
      });
    }
  });
});

// SLOW(>=2s): one page load with no agent registry.
test("tree-origin-title: a session's own title on its write names its row when no registry knows it", async ({
  page,
}) => {
  await page.setViewportSize({ height: 900, width: 1280 });
  await setLiveSessions([]);
  const key = await newIssue("A title the writer brings");
  const title = "Architect who names itself";
  const post = await comment(key, `dispatch://${key}`, "A post for the session to answer.");
  const response = await fetch(new URL(`/api/v2/issues/${key}/comments`, baseUrl), {
    body: JSON.stringify({
      actor: { ...SESSION, origin: { session_title: title } },
      body: "A reply that carries its writer's title.",
      under: `dispatch://${key}/comment/${post}`,
    }),
    headers: { Authorization: `Bearer ${e2eAgentToken}`, "Content-Type": "application/json" },
    method: "POST",
  });
  expect(response.ok, `the session's reply: ${await response.clone().text()}`).toBe(true);
  const reply = ((await response.json()) as { readonly id: string }).id;
  const stored = (await readNodes(key)).find((node) => node.id === reply);
  expect(stored?.author?.[0]?.origin?.session_title, "the read keeps the writer's title").toBe(
    title
  );
  await page.goto(`/issues/${key}/conversation?conversation=tree`);
  const by = rowOf(page, `comment/${reply}`).locator('[data-tree-field="by"]');
  await expect(by, "the page names the session by the title its write carried").toContainText(
    title
  );
  await expect(by).not.toContainText("An agent");
});

// SLOW(>=2s): one page load at 1440 px with a mouse; the bullet menu of a post that holds a proposal.
test("tree-menu-whole: a row's open menu is drawn whole over the rows below it, and a real pointer reaches each item", async ({
  page,
}) => {
  await page.setViewportSize({ height: 900, width: 1440 });
  await setLiveSessions([{ session_id: sessionIds.planner, title: "Architect" }]);
  const key = await newIssue("A menu drawn whole");
  const post = await comment(key, `dispatch://${key}`, "A post that holds a proposal.");
  const proposal = await propose(
    key,
    `dispatch://${key}/comment/${post}`,
    "The store keeps one order."
  );
  await page.goto(`/issues/${key}/conversation?conversation=tree`);
  await expect(rowOf(page, nodeRow(proposal.address))).toBeVisible();
  const row = rowOf(page, `comment/${post}`);
  await row.locator("[data-tree-bullet]").click();
  /** The menu is drawn in the page itself, not inside the row, so that nothing around the row
      can cut it off. */
  const menu = page.locator("[data-tree-menu]");
  await expect(menu).toBeVisible();
  const items = menu.getByRole("menuitem");
  expect(await items.count(), "the menu offers its acts").toBeGreaterThanOrEqual(3);
  const hidden = await menu.evaluate((element) =>
    [...element.querySelectorAll<HTMLElement>('[role="menuitem"]')].flatMap((item) => {
      const box = item.getBoundingClientRect();
      const hit = document.elementFromPoint(box.x + box.width / 2, box.y + box.height / 2);
      return hit !== null && item.contains(hit) ? [] : [item.textContent ?? ""];
    })
  );
  expect(hidden, "no item of the open menu is covered or cut").toEqual([]);
  await items.last().hover();
  await items.last().click();
  await expect(menu).toHaveCount(0);
  await expect(page.locator("[data-tree-crumbs]"), "Zoom in, the last item, ran").toBeVisible();
});

const MANY = ["Waiting on me first", "Waiting on the reader", "Waiting on the build"] as const;

/** Every word the line draws, and whether any of them is drawn in two pieces on two lines. */
async function brokenWords(line: Locator): Promise<readonly string[]> {
  return line.evaluate((element) => {
    const walk = document.createTreeWalker(element, NodeFilter.SHOW_TEXT);
    const broken: string[] = [];
    while (walk.nextNode() !== null) {
      const node = walk.currentNode;
      const words = node.textContent ?? "";
      const owner = node.parentElement;
      const where =
        owner === null
          ? "?"
          : `${owner.tagName.toLowerCase()}${owner.className === "" ? "" : `.${String(owner.className).split(" ").join(".")}`}`;
      for (const found of words.matchAll(/\S+/gu)) {
        const at = found.index;
        const range = document.createRange();
        range.setStart(node, at);
        range.setEnd(node, at + found[0].length);
        const tops = new Set(
          [...range.getClientRects()]
            .filter((box) => box.width > 0.5)
            .map((box) => Math.round(box.top))
        );
        if (tops.size > 1) broken.push(`${found[0]} in ${where}`);
      }
    }
    return broken;
  });
}

// SLOW(>=2s): two widths, each a page load with an answer that chose three options and wrote a note.
test("tree-answer-words: no word of an answer that chose three options and wrote a note is drawn in two pieces", async ({
  page,
}) => {
  await setLiveSessions([{ session_id: sessionIds.planner, title: "Architect" }]);
  const key = await newIssue("An answer whose words stay whole");
  const post = await comment(key, `dispatch://${key}`, "A queue that keeps its order.");
  const asked = await send(
    `/api/v2/issues/${key}/asks`,
    {
      multiple: true,
      options: MANY.map((label) => ({ label })),
      question: "What are we waiting for?",
      under: `dispatch://${key}/comment/${post}`,
    },
    "session"
  );
  expect(asked.status, `the ask: ${await asked.clone().text()}`).toBe(201);
  const id = ((await asked.json()) as { readonly id: string }).id;
  const answered = await send(
    `/api/v1/asks/${id}/answer`,
    {
      expected_edited_at: null,
      selected: [...MANY],
      text: "Waiting on me first, then the reader.",
    },
    "alice"
  );
  expect(answered.status, `the answer: ${await answered.clone().text()}`).toBe(200);
  for (const width of [800, 390]) {
    await page.setViewportSize({ height: 900, width });
    await page.goto(`/issues/${key}/conversation?conversation=tree`);
    const answer = rowOf(page, `ask/${id}/answer`);
    await expect(answer).toBeVisible();
    const line = answer.locator("[data-tree-answer-line]");
    await expect(line).toContainText("Waiting on me first");
    expect(await brokenWords(line), `${width} px: words drawn in two pieces`).toEqual([]);
  }
  /** The strip beside the chosen options is narrow at some widths and wide at others: no width
      between a phone's and a wide window's draws a word of the note in two pieces. */
  const answer = rowOf(page, `ask/${id}/answer`).locator("[data-tree-answer-line]");
  const broken: string[] = [];
  for (let width = 380; width <= 1440; width += 6) {
    await page.setViewportSize({ height: 900, width });
    const words = await brokenWords(answer);
    if (words.length > 0) broken.push(`${width} px: ${words.join(" ")}`);
  }
  expect(broken, "widths where a word of the note is drawn in two pieces").toEqual([]);
});

/** The tops of the rows drawn, by row. */
async function rowTops(page: Page): Promise<Record<string, number>> {
  return page.evaluate(() =>
    Object.fromEntries(
      [...document.querySelectorAll<HTMLElement>('[role="treeitem"]')].map((each) => [
        each.getAttribute("data-tree-row") ?? each.id,
        Math.round(each.getBoundingClientRect().top * 10) / 10,
      ])
    )
  );
}

/** A requirement of a session's under a post of the reader's, a line opened under it, and the [[
    list opened in that line. */
async function openPickUnder(page: Page, width: number, height: number, above = 0) {
  await page.setViewportSize({ height, width });
  const key = await newIssue(`A list over the rows at ${width} px`);
  for (let at = 0; at < above; at += 1) {
    await comment(key, `dispatch://${key}`, `A thought above the one written under, ${at + 1}.`);
  }
  const post = await comment(key, `dispatch://${key}`, "A store whose readers agree.");
  const rule = await propose(
    key,
    `dispatch://${key}/comment/${post}`,
    "Each reader reads its own lease."
  );
  for (let at = 0; at < 4; at += 1) {
    await comment(key, `dispatch://${key}`, `A thought below the one written under, ${at + 1}.`);
  }
  await page.goto(`/issues/${key}/conversation?conversation=tree`);
  const ruleRow = rowOf(page, nodeRow(rule.address));
  await expect(ruleRow).toBeVisible();
  await ruleRow.click();
  await ruleRow.press("Enter");
  const field = page.locator("[data-tree-line]").getByRole("textbox").first();
  await expect(field).toBeVisible();
  return field;
}

for (const [width, height] of [
  [390, 800],
  [800, 900],
  [1440, 900],
] as const) {
  // SLOW(>=2s): one page load; a line written under a requirement, with the [[ list opened in it.
  test(`tree-pick-float at ${width} px: the [[ list stands over the rows below the line, moves none of them, and stays in the window`, async ({
    page,
  }) => {
    const field = await openPickUnder(page, width, height);
    await field.pressSequentially("It follows ");
    const before = await rowTops(page);
    await field.pressSequentially("[[lease");
    const list = page.getByRole("listbox");
    await expect(list).toBeVisible();
    expect(await rowTops(page), "no row moved when the list opened").toEqual(before);
    const box = await list.boundingBox();
    const room = page.viewportSize();
    expect(box, "the list is drawn").not.toBeNull();
    if (box === null || room === null) return;
    expect(box.x, "the list's left edge stands in the window").toBeGreaterThanOrEqual(0);
    expect(box.x + box.width, "and its right edge").toBeLessThanOrEqual(room.width);
    expect(box.y, "and its top").toBeGreaterThanOrEqual(0);
    expect(box.y + box.height, "and its foot").toBeLessThanOrEqual(room.height);
    const at = await field.boundingBox();
    expect(at === null ? -1 : box.y, "it stands under the line").toBeGreaterThanOrEqual(
      at === null ? 0 : at.y + at.height
    );
  });
}

// SLOW(>=2s): one page load; a line at the window's foot, with the [[ list opened in it.
test("tree-pick-float-above: where the window has no room under the line, the [[ list stands above it, in the window", async ({
  page,
}) => {
  /** At 1440 px the page keeps no room clear under a caret, so the line can stand 24 px above the
      foot, where no list fits, and typing in it does not scroll the page by itself. */
  const field = await openPickUnder(page, 1440, 600, 20);
  const at = await field.boundingBox();
  expect(at, "the line is drawn").not.toBeNull();
  if (at === null) return;
  await page.evaluate((by) => window.scrollBy(0, by), at.y + at.height - (600 - 24));
  const placed = await field.boundingBox();
  expect(
    placed === null ? 0 : 600 - (placed.y + placed.height),
    "the line stands at the window's foot"
  ).toBeLessThan(40);
  const before = await rowTops(page);
  await field.pressSequentially("[[lease");
  await expect(page.getByRole("listbox")).toBeVisible();
  expect(await rowTops(page), "no row moved when the list opened").toEqual(before);
  const box = await page.getByRole("listbox").boundingBox();
  const now = await field.boundingBox();
  expect(box, "the list is drawn").not.toBeNull();
  if (box === null || now === null) return;
  expect(box.y, "the list's top stands in the window").toBeGreaterThanOrEqual(0);
  expect(box.y + box.height, "the list stands above the line").toBeLessThanOrEqual(now.y);
});

// SLOW(>=2s): one page load; a check written under a check and saved.
test("tree-check-after-check: #check typed in a row opened under a check makes it a check that stands right after that check, under the same requirement", async ({
  page,
}) => {
  await page.setViewportSize({ height: 900, width: 800 });
  const key = await newIssue("A check written after a check");
  const post = await comment(key, `dispatch://${key}`, "A store whose readers agree.");
  const rule = await propose(
    key,
    `dispatch://${key}/comment/${post}`,
    "Each reader reads its own lease."
  );
  const first = await operate(
    key,
    {
      fields: { negative_control: "Swap the two reads." },
      kind: "check",
      op: "create",
      serves: [rule.address],
      text: "Two reads come back in the order they were made.",
      under: rule.address,
    },
    "session"
  );
  await page.goto(`/issues/${key}/conversation?conversation=tree`);
  const firstRow = rowOf(page, nodeRow(first.address));
  await expect(firstRow).toBeVisible();
  const level = await firstRow.getAttribute("aria-level");
  await firstRow.click();
  await firstRow.press("Enter");
  const line = page.locator("[data-tree-line]");
  const field = line.getByRole("textbox").first();
  await expect(field).toBeFocused();
  await expect(line, "the row opens under the check").toHaveAttribute(
    "aria-level",
    String(Number(level) + 1)
  );
  await field.pressSequentially("#check ");
  await expect(line, "the tag makes the row a check").toHaveAttribute("data-tree-kind", "check");
  await expect(line, "the check stands at the first check's depth").toHaveAttribute(
    "aria-level",
    level ?? ""
  );
  await expect(field, "the caret stays in the row").toBeFocused();
  const words = "A read after the lease ran out is refused.";
  await field.pressSequentially(words);
  await expect(field, "the words stay as typed, with no tag in them").toHaveValue(words);
  const order = () =>
    page.evaluate(() =>
      [...document.querySelectorAll<HTMLElement>('[role="treeitem"]')].map((row) => [
        row.getAttribute("data-tree-kind") ?? "",
        row.getAttribute("aria-level") ?? "",
        row.textContent ?? "",
      ])
    );
  const standing = await order();
  const at = standing.findIndex(([, , text]) => text.includes("Two reads come back"));
  expect(standing[at + 1], "the new check stands right after the first").toEqual([
    "check",
    level ?? "",
    expect.stringContaining(words),
  ]);
  await field.press("Enter");
  const fails = page.locator("[data-tree-negative]");
  await expect(fails).toBeFocused();
  await fails.pressSequentially("Let the store answer the late read.");
  await fails.press("Enter");
  const ruleId = nodeRow(rule.address).split("/")[1];
  await expect
    .poll(
      async () => {
        const nodes = await readNodes(key);
        return {
          checks: nodes.filter((node) => node.kind === "check" && node.parent?.id === ruleId)
            .length,
          comments: nodes.filter((node) => node.kind === "comment").length,
        };
      },
      { message: "the check saved under the requirement, and no post holds the tag" }
    )
    .toEqual({ checks: 2, comments: 1 });
  const saved = await order();
  const after = saved.findIndex(([, , text]) => text.includes("Two reads come back"));
  expect(saved[after + 1], "the saved check still stands right after the first").toEqual([
    "check",
    level ?? "",
    expect.stringContaining(words),
  ]);
});

// SLOW(>=2s): one page load; a check written under a requirement, with a Fails when of three lines.
test("tree-fails-when-grows: the Fails when field wraps and grows with its words, Shift+Enter writes a new line in it, and Enter saves the check", async ({
  page,
}) => {
  const field = await openPickUnder(page, 800, 900);
  await field.pressSequentially("#check ");
  await expect(page.locator("[data-tree-line]")).toHaveAttribute("data-tree-kind", "check");
  await field.pressSequentially("The store refuses a read without a lease.");
  await field.press("Enter");
  const fails = page.locator("[data-tree-negative]");
  await expect(fails).toBeFocused();
  await fails.pressSequentially("A read");
  const one = await fails.evaluate((box) => box.getBoundingClientRect().height);
  await fails.pressSequentially(
    " without a lease that the store answers anyway, with words it holds from before the lease ran out, and a reader that takes them as the store's own."
  );
  const sizes = await fails.evaluate((box) => ({
    client: box.clientHeight,
    height: box.getBoundingClientRect().height,
    scroll: box.scrollHeight,
    scrollWidth: box.scrollWidth,
    width: box.clientWidth,
  }));
  expect(sizes.height, "the field grew to more than one line").toBeGreaterThan(one * 1.5);
  expect(sizes.scroll, "and shows all its words, with nothing hidden below").toBeLessThanOrEqual(
    sizes.client + 1
  );
  expect(sizes.scrollWidth, "and nothing hidden to the side").toBeLessThanOrEqual(sizes.width + 1);

  await fails.press("Shift+Enter");
  await fails.pressSequentially("The run fails on such a read.");
  await expect(fails, "Shift+Enter wrote a new line and kept the field").toBeFocused();
  await expect(fails).toHaveValue(/\nThe run fails on such a read\.$/u);
  const grown = await fails.evaluate((box) => box.getBoundingClientRect().height);
  expect(grown, "the new line grew the field again").toBeGreaterThan(sizes.height);

  await fails.press("Enter");
  await expect
    .poll(
      async () =>
        (await readNodes(page.url().split("/issues/")[1]?.split("/")[0] ?? "")).some(
          (node) => node.kind === "check"
        ),
      { message: "Enter saved the check" }
    )
    .toBe(true);
});
