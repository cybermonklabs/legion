/** @stack real with ?conversation=tree, at 1440, 800 and 390 px: Spec draws its statements before
 *  the results are read, then gives each statement the count of its checks with its state, with no
 *  statement moving, and the count opens Verification at that statement, focused
 *  and at the top, Back returns to Spec where it was; Verification draws each statement's state,
 *  each check's state and newest result, the earlier results behind one press, and a filter by
 *  state; nothing in it moves from its first paint to the settled page. A check that serves no
 *  statement cannot be written (the server refuses it), so the unit tests draw that gap. The results of check nodes are fed in the shape the checks read will give them. */

import { mkdirSync } from "node:fs";
import { join } from "node:path";
import { setTimeout as sleep } from "node:timers/promises";

import { baseUrl, createIssue, createProject, e2eAgentToken, userHeaders } from "./api";
import { sessionIds } from "./session-ids";
import { expect, type Page, test } from "./test";

declare global {
  interface Window {
    __viewFrames?: string[];
  }
}

const SESSION = { id: sessionIds.planner, kind: "session" as const };

const COMMIT = "a1b2c3d4e5f60718293a4b5c6d7e8f9012345678";
const OLDER = "ffeeddccbbaa99887766554433221100ffeeddcc";

const WIDTHS = [1440, 800, 390] as const;

const WORDS = {
  draft: "A saved draft comes back after a reload.",
  offline: "The page works with the network off.",
  quiet: "The page makes no sound.",
  tabs: "Two tabs never write over each other.",
  reload: "Reload the page with a draft open and read it back.",
  slow: "Open the page on a slow phone and read the first screen.",
  twoTabs: "Type in two tabs and compare the saved words.",
};

async function personPost(key: string, body: string): Promise<string> {
  const response = await fetch(new URL(`/api/v2/issues/${key}/comments`, baseUrl), {
    body: JSON.stringify({ body, under: `dispatch://${key}` }),
    headers: { ...(await userHeaders("alice")), "Content-Type": "application/json" },
    method: "POST",
  });
  expect(response.ok, `the person's post: ${await response.clone().text()}`).toBe(true);
  const written: { readonly id: string } = await response.json();
  return written.id;
}

async function operate(key: string, op: object): Promise<string> {
  const response = await fetch(new URL(`/api/v2/issues/${key}/node-operations`, baseUrl), {
    body: JSON.stringify({ actor: SESSION, ops: [op] }),
    headers: { Authorization: `Bearer ${e2eAgentToken}`, "Content-Type": "application/json" },
    method: "POST",
  });
  expect(response.status, `the session's operation: ${await response.clone().text()}`).toBe(200);
  const answer: { readonly nodes: readonly { readonly address: string }[] } = await response.json();
  const [written] = answer.nodes;
  if (written === undefined) throw new Error("the operation wrote no node");
  return written.address.replace(/^dispatch:\/\//, "");
}

function resultOf(
  key: string,
  ref: string,
  id: string,
  verdict: string,
  commit: string,
  at: string
) {
  return {
    actor: { id: "tester-1", kind: "agent" },
    check_artifact_id: "",
    check_block_id: ref,
    check_issue_key: key,
    check_sha256: "",
    check_version: 0,
    commit_sha: commit,
    commit_stands: { answer: commit === COMMIT ? "at_basis" : "other_commit" },
    created_at: at,
    id,
    issue_key: key,
    negative_control: "",
    observed:
      verdict === "pass"
        ? "The words read back were the words typed."
        : "The words read back differed from the words typed.",
    role: "tester",
    run: "",
    screenshots: [],
    session: "",
    surface: "",
    verdict,
  };
}

function blockOf(key: string, row: string, results: readonly object[], answer: string) {
  const ref = `dispatch://${row}`;
  return {
    artifact_id: "",
    block_id: ref,
    issue_key: key,
    negative_control: "",
    pass_stands: { answer },
    ref,
    result_count: results.length,
    results,
    run: "",
    sha256: "",
    surface: "",
    text: "",
    version: 0,
    when: "before_merge",
  };
}

function pictures(): string {
  const place = process.env.TEST_UNDECLARED_OUTPUTS_DIR ?? test.info().outputPath("pictures");
  mkdirSync(place, { recursive: true });
  return place;
}

async function frames(page: Page): Promise<readonly string[]> {
  return page.evaluate(() => window.__viewFrames ?? []);
}

// SLOW(>=2s): one issue read at three widths, each with presses into Verification and Back.
test("Spec's check count opens Verification at its statement, Verification draws states, results, gaps and a filter, and nothing moves", async ({
  page,
}) => {
  test.setTimeout(120_000);
  await page.addInitScript(() => {
    history.scrollRestoration = "manual";
    const seen: string[] = [];
    window.__viewFrames = seen;
    const record = () => {
      const view = document.querySelector('[data-tree-view="verification"]');
      if (view !== null && view.getClientRects().length > 0) {
        const top = view.getBoundingClientRect().top;
        const rows = [...view.querySelectorAll("[data-view-requirement], [data-view-check]")].map(
          (each) =>
            `${Math.round(each.getBoundingClientRect().top - top)}:${each.querySelector("[data-view-state], [data-view-check-state]")?.textContent ?? ""}`
        );
        if (rows.length > 0) seen.push(rows.join("|"));
      }
      requestAnimationFrame(record);
    };
    requestAnimationFrame(record);
  });
  await createProject({ key: "TVERIFY", name: "Verification of the tree" });
  const key = (await createIssue({ project: "TVERIFY", title: "Keep drafts safe" })).key;
  const post = await personPost(key, "Drafts must survive a reload and a second tab.");
  const under = `dispatch://${key}/comment/${post}`;
  const draft = await operate(key, { kind: "requirement", op: "create", text: WORDS.draft, under });
  const tabs = await operate(key, { kind: "requirement", op: "create", text: WORDS.tabs, under });
  const offline = await operate(key, {
    kind: "requirement",
    op: "create",
    text: WORDS.offline,
    under,
  });
  const quiet = await operate(key, { kind: "requirement", op: "create", text: WORDS.quiet, under });
  const check = (text: string, serves: readonly string[]) =>
    operate(key, {
      fields: { negative_control: "The words read back differ from the words typed." },
      kind: "check",
      op: "create",
      serves: serves.map((row) => `dispatch://${row}`),
      text,
      under,
    });
  const reload = await check(WORDS.reload, [draft]);
  const twoTabs = await check(WORDS.twoTabs, [tabs]);
  const slow = await check(WORDS.slow, [offline]);
  const standing = {
    checks: [
      blockOf(
        key,
        reload,
        [resultOf(key, `dispatch://${reload}`, "res-1", "pass", COMMIT, "2027-01-01T08:00:00Z")],
        "yes"
      ),
      blockOf(
        key,
        twoTabs,
        [
          resultOf(key, `dispatch://${twoTabs}`, "res-3", "fail", COMMIT, "2027-01-01T07:00:00Z"),
          resultOf(key, `dispatch://${twoTabs}`, "res-2", "pass", OLDER, "2026-12-31T07:00:00Z"),
        ],
        "no"
      ),
    ],
    issue: key,
    verification_artifact_id: "",
  };
  let held: Promise<void> | undefined;
  await page.route("**/api/v1/issues/*/results**", async (route) => {
    await (held ?? sleep(700));
    await route.fulfill({ json: standing });
  });

  const place = pictures();
  const spec = page.locator('[data-tree-view="spec"]');
  const verification = page.locator('[data-tree-view="verification"]');
  for (const width of WIDTHS) {
    await page.setViewportSize({ height: 900, width });
    await page.goto(`/issues/${key}/spec?conversation=tree`);
    await expect(spec.locator(`[data-view-requirement="${draft}"] [data-view-state]`)).toHaveText(
      "Met"
    );
    await spec.screenshot({ path: join(place, `spec-${width}.png`) });
    await page.goto(`/issues/${key}/verification?conversation=tree`);
    await expect(verification.locator("[data-view-requirement]")).toHaveCount(4);
    await page.waitForTimeout(1000);
    await verification.screenshot({ path: join(place, `verification-${width}.png`) });
  }
  await page.setViewportSize({ height: 900, width: 390 });
  await page.emulateMedia({ colorScheme: "dark" });
  await page.goto(`/issues/${key}/spec?conversation=tree`);
  await expect(spec.locator(`[data-view-requirement="${draft}"] [data-view-state]`)).toHaveText(
    "Met"
  );
  await spec.screenshot({ path: join(place, "spec-390-dark.png") });
  await page.goto(`/issues/${key}/verification?conversation=tree`);
  await expect(verification.locator("[data-view-requirement]")).toHaveCount(4);
  await page.waitForTimeout(1000);
  await verification.screenshot({ path: join(place, "verification-390-dark.png") });
  await page.emulateMedia({ colorScheme: "light" });

  const soft = expect.configure({ soft: true });
  for (const width of WIDTHS) {
    await page.setViewportSize({ height: 900, width });
    let release = (): void => {};
    held = new Promise<void>((resolve) => {
      release = resolve;
    });
    await page.goto(`/issues/${key}/spec?conversation=tree`);
    const count = (row: string) =>
      spec.locator(`[data-view-requirement="${row}"] [data-view-check-count]`);
    const tops = () =>
      spec
        .locator("[data-view-requirement]")
        .evaluateAll((rows) => rows.map((row) => Math.round(row.getBoundingClientRect().top)));
    await soft(
      spec.locator("[data-view-requirement]"),
      `${width}: Spec waits for the results to draw its statements`
    ).toHaveCount(4);
    await soft(
      count(draft),
      `${width}: the count line waits whole for the results, the count alone`
    ).toHaveText("1 check");
    const waiting = await tops();
    release();
    held = undefined;
    await soft(count(draft), `${width}: the count, state and wait of a met statement`).toHaveText(
      "1 check · Met · waits for you"
    );
    soft(await tops(), `${width}: a statement moved as the results came`).toEqual(waiting);
    await soft(
      count(tabs),
      `${width}: the count, state and wait of a statement not met`
    ).toHaveText("1 check · Not met · waits for you");
    await soft(count(offline), `${width}: a statement whose check has no result`).toHaveText(
      "1 check · Unknown · waits for you"
    );
    await soft(count(quiet), `${width}: a statement with no check`).toHaveText(
      "No check · Unknown · waits for you"
    );
    await soft(
      spec.locator("[data-view-requirement] [data-view-waits]"),
      `${width}: each proposed statement says it waits for the person once, on its count line`
    ).toHaveText(Array(4).fill("waits for you"));
    if (width < 960) {
      const left = (part: string) =>
        spec
          .locator(part)
          .first()
          .evaluate((each) => Math.round(each.getBoundingClientRect().left));
      soft(
        (await left("[data-view-source]")) - (await left("[data-view-requirement]")),
        `${width}: the source stands deeper than the statements it caused, as if it were the last one's child`
      ).toBe(0);
    }
    const link = spec.locator(`[data-view-verify="${tabs}"]`);
    await link.scrollIntoViewIfNeeded();
    const before = await link.evaluate((each) => each.getBoundingClientRect().top);
    await page.evaluate(() => {
      window.__viewFrames?.splice(0);
    });
    await link.click();
    await expect(page).toHaveURL(
      (url) =>
        url.pathname === `/issues/${key}/verification` &&
        url.searchParams.get("statement") === tabs.replace(/^requirement\//, "")
    );
    const landed = verification.locator(`[data-view-requirement="${tabs}"]`);
    await expect(landed).toBeVisible();
    await page.waitForTimeout(1500);
    const place = await landed.evaluate((each) => {
      const scrolls = (box: HTMLElement): boolean =>
        box.scrollHeight > box.clientHeight && /auto|scroll/.test(getComputedStyle(box).overflowY);
      let box = each.parentElement;
      while (box !== null && !scrolls(box)) box = box.parentElement;
      const scroller = box ?? document.documentElement;
      const edge = box === null ? 0 : box.getBoundingClientRect().top;
      return {
        left: Math.round(scroller.scrollHeight - scroller.clientHeight - scroller.scrollTop),
        top: Math.round(each.getBoundingClientRect().top - edge),
      };
    });
    soft(
      place.top >= 0 && (place.top <= 40 || place.left <= 1),
      `${width}: the statement stands at the top of the window, or the page is scrolled to its end (top ${place.top} px, ${place.left} px left to scroll)`
    ).toBe(true);
    soft(
      await landed.evaluate((each) => each.contains(document.activeElement)),
      `${width}: the focus is on the statement`
    ).toBe(true);
    const seen = await frames(page);
    soft(seen.length, `${width}: no frame of Verification was recorded`).toBeGreaterThan(0);
    soft(
      [...new Set(seen)],
      `${width}: a row moved or a state changed between the first paint and the settled page`
    ).toEqual([seen.at(-1)]);
    const state = (row: string) =>
      verification.locator(`[data-view-requirement="${row}"] [data-view-state]`).first();
    await soft(state(draft)).toHaveText("Met");
    await soft(state(tabs)).toHaveText("Not met");
    await soft(state(offline)).toHaveText("Unknown");
    await soft(state(quiet)).toHaveText("Unknown");
    await soft(
      verification.locator(`[data-view-requirement="${quiet}"] [data-view-no-check]`)
    ).toHaveCount(1);
    const checkState = (row: string) =>
      verification.locator(`[data-view-check="${row}"] [data-view-check-state]`).first();
    await soft(checkState(reload)).toHaveText("Passed");
    await soft(checkState(twoTabs)).toHaveText("Failed");
    await soft(checkState(slow)).toHaveText("No result");
    await soft(
      verification.locator("[data-view-requirement] > :first-child [data-view-waits]"),
      `${width}: each proposed statement says it waits for the person`
    ).toHaveText(Array(4).fill("waits for you"));
    await soft(
      verification.locator("[data-view-check] [data-view-waits]"),
      `${width}: each proposed check says it waits for the person`
    ).toHaveText(Array(3).fill("waits for you"));
    soft(
      await verification.locator(`[data-view-check="${reload}"]`).innerText(),
      `${width}: the verdict said under the state word`
    ).not.toMatch(/\bPass\b/u);
    soft(
      await verification.evaluate((view) => {
        const gap = view.querySelector("[data-view-no-check]");
        if (gap === null) return ["no gap drawn"];
        const colour = getComputedStyle(gap).color;
        return [...view.querySelectorAll<HTMLElement>("*")]
          .filter(
            (each) =>
              !gap.contains(each) &&
              each.closest("[data-view-waits]") === null &&
              [...each.childNodes].some(
                (child) => child.nodeType === Node.TEXT_NODE && child.textContent?.trim()
              ) &&
              getComputedStyle(each).color === colour
          )
          .map((each) => each.textContent?.trim() ?? "");
      }),
      `${width}: words other than the no-check gap and the wait words in the gap's colour`
    ).toEqual([]);
    soft(
      await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth),
      `${width}: the page is wider than the window`
    ).toBe(true);
    const lines = verification.locator(`[data-view-check="${twoTabs}"] [data-view-result]`);
    await soft(lines).toHaveCount(1);
    soft(
      await lines.first().innerText(),
      `${width}: the newest result repeats the commit the head names`
    ).not.toContain(COMMIT.slice(0, 10));
    await verification.locator(`[data-view-check="${twoTabs}"] [data-view-earlier]`).click();
    await soft(lines).toHaveCount(2);
    await soft(lines.nth(1), `${width}: an earlier result names its commit`).toContainText(
      OLDER.slice(0, 10)
    );
    await verification.locator('[data-view-filter="met"]').click();
    await soft(verification.locator("[data-view-requirement]")).toHaveCount(1);
    await verification.locator('[data-view-filter="all"]').click();
    await soft(verification.locator("[data-view-requirement]")).toHaveCount(4);
    await page.goBack();
    await expect(page).toHaveURL((url) => url.pathname === `/issues/${key}/spec`);
    await soft
      .poll(
        async () =>
          Math.abs((await link.evaluate((each) => each.getBoundingClientRect().top)) - before),
        {
          message: `${width}: Back returns to the same place in Spec`,
        }
      )
      .toBeLessThanOrEqual(2);
  }
});
