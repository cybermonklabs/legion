/** @stack real the server writes each review's event with the document and version it reviewed, and
 *  Details' pins and its Pinned tab read the pins back from the reader's stored issue state, also
 *  once the live connection is lost */
import type { WebSocketRoute } from "@playwright/test";

import { eventItemId, pinnedItemMarker } from "../web/src/features/issue/pins";
import {
  createComment,
  createIssue,
  createNamedVersion,
  createProject,
  getIssueEvents,
  putIssueState,
  reviewArtifact,
} from "./api";
import { holdRequests } from "./held-press";
import { marginShell } from "./issue-page";
import { pinsList } from "./issue-page-h";
import { historyEntries } from "./issue-page-m";
import { connect, isLiveSocketUrl } from "./live-socket-watch";
import { atRest, topsOf } from "./settled";
import { expect, test } from "./test";
import { asUser } from "./users";

// SLOW(>=2s): 3.5 s - a project, an issue with its spec, an approval, a named version and a second review, then two pins.
test("Details' pins name the document and the version of each review event pinned from History", async ({
  browser,
}) => {
  await createProject({ key: "REVIEW", name: "Review" });
  const issue = await createIssue({ project: "REVIEW", spec: "The plan.", title: "Pin reviews" });
  const id = issue.primary_artifact_id;
  expect((await reviewArtifact(id, { state: "approved" }, { login: "alice" })).version).toBe(1);
  expect((await createNamedVersion(id, "Second draft", { login: "alice" })).number).toBe(2);
  expect(
    (
      await reviewArtifact(
        id,
        { reason: "Name the rollback path.", state: "changes_requested" },
        { login: "alice" }
      )
    ).version
  ).toBe(2);

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}/activity`);
    const lines = ["approved spec.md v1", "requested changes on spec.md v2"];
    for (const line of lines) {
      const row = historyEntries(page).filter({ hasText: line });
      await expect(row).toHaveCount(1);
      await row.getByRole("button", { exact: true, name: "Pin" }).click();
      await expect(row.getByRole("button", { exact: true, name: "Unpin" })).toBeVisible();
    }

    const pins = pinsList(page).locator("li[data-pin]");
    await expect(pins).toHaveCount(2);
    for (const line of lines) await expect(pins.filter({ hasText: line })).toHaveCount(1);
  } finally {
    await alice.close();
  }
});

const PINS = 24;

// SLOW(>=2s): an issue with twenty-four pinned comments, and the live connection lost two times.
test("the card with the focus and the document beside it stand where they stood once Details' Pinned tab is read again after a lost connection, also for a reader who wheeled away from the card", async ({
  browser,
}) => {
  test.setTimeout(60_000);
  await createProject({ key: "PINS", name: "Pins" });
  const spec = Array.from({ length: 80 }, (_, at) => `Paragraph ${at + 1} of the plan.`);
  const issue = await createIssue({
    project: "PINS",
    spec: spec.join("\n\n"),
    title: "Pin comments",
  });
  for (let at = 1; at <= PINS; at += 1) {
    await createComment(issue.key, { body: `Comment ${at}.\n\nIt goes on.` }, { login: "bob" });
  }
  const comments = (await getIssueEvents(issue.key, { limit: 100 })).filter(
    ({ type }) => type === "comment.created"
  );
  await putIssueState(
    issue.key,
    {
      dismissed: comments.map((event) => pinnedItemMarker(eventItemId(event))),
      pinned: true,
      seq: 1,
    },
    { login: "alice" }
  );

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 900, width: 1440 });
    const live: WebSocketRoute[] = [];
    await page.routeWebSocket(isLiveSocketUrl, (route) => {
      live.push(route);
      connect(route);
    });
    await page.goto(`/issues/${issue.key}/spec`);
    const margin = marginShell(page).getByTestId("margin-sheet");
    await margin.getByRole("tab", { name: "Pinned" }).click();
    const cards = margin.locator("[data-pinned-event]");
    await expect(cards).toHaveCount(PINS);
    const beside = page.getByText("Paragraph 40 of the plan.");
    await beside.scrollIntoViewIfNeeded();
    const card = cards.nth(PINS - 2);
    const unpin = card.getByRole("button", { name: "Unpin" });
    await unpin.focus();
    await expect(unpin).toBeInViewport();

    const places = () => topsOf(card, beside);
    const readAgain = async () => {
      const before = await atRest("the page", places);
      const pins = await holdRequests(page, "GET", /[?&]ids=/u);
      const connections = live.length;
      await live.at(-1)?.close({ code: 1011, reason: "test network drop" });
      await expect(cards, "the lost connection dropped no card").toHaveCount(0);
      await expect
        .poll(() => live.length, { message: "the page did not connect again" })
        .toBeGreaterThan(connections);
      await pins.release();
      await expect(cards).toHaveCount(PINS);
      await expect(unpin, "the focus did not come back to its card").toBeFocused();
      await expect
        .poll(places, { message: "the page left the place of its reader" })
        .toEqual(before);
    };
    await readAgain();

    await unpin.hover();
    await page.mouse.wheel(0, -1000);
    await expect(unpin, "the wheel did not leave the card with the focus").not.toBeInViewport();
    await readAgain();
  } finally {
    await alice.close();
  }
});
