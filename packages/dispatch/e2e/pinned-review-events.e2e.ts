/** @stack real the server writes each review's event with the document and version it reviewed, and
 *  the Pinned tab reads the pins back from the reader's stored issue state, also once the live
 *  connection is lost */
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
import { connect, isLiveSocketUrl } from "./live-socket-watch";
import { atRest, topsOf } from "./settled";
import { expect, test } from "./test";
import { asUser } from "./users";

// SLOW(>=2s): 3.5 s - a project, an issue with its spec, an approval, a named version and a
test("the Pinned tab names the document and the version of each review event", async ({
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
    const rows = page.getByRole("list", { name: "Issue activity" }).getByRole("listitem");
    for (const line of ["approved spec.md v1", "requested changes on spec.md v2"]) {
      const row = rows.filter({ hasText: line });
      await expect(row).toHaveCount(1);
      await row.getByRole("button", { name: "Pin" }).click();
      await expect(row.getByRole("button", { name: "Unpin" })).toBeVisible();
    }

    const margin = page.getByTestId("margin-sheet");
    await margin.getByRole("tab", { name: "Pinned" }).click();
    const cards = margin.getByRole("article");
    await expect(cards).toHaveCount(2);
    await expect(cards.getByText("Approved spec.md v1", { exact: true })).toHaveCount(1);
    await expect(cards.getByText("Changes requested on spec.md v2", { exact: true })).toHaveCount(
      1
    );
  } finally {
    await alice.close();
  }
});

const PINS = 24;

// SLOW(>=2s): an issue with twenty-four pinned comments, and the live connection lost two times.
test("the card with the focus and the document beside it stand where they stood once the Pinned tab is read again after a lost connection, also for a reader who wheeled away from the card", async ({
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
    const margin = page.getByTestId("margin-sheet");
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
