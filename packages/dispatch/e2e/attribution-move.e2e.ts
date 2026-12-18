/** @stack real reads seeded attribution events through the API, Activity and the stored Pinned margin */
import type { IssuePullRequestAttributionEventPayload } from "@legion/contracts/dispatch-api-issues";
import { createIssue, createProject, getIssueEvents } from "./api";
import { sql } from "./psql";
import { sqlLiteral } from "./seed";
import { expect, test } from "./test";
import { asUser } from "./users";

// SLOW(>=2s): creates two issues, seeds and reads both event histories, then opens Activity and
// pins both events on each issue to exercise the margin's separate event description renderer.
test("both issues explain an attribution move in Activity and Pinned, and retain older events", async ({
  browser,
}, testInfo) => {
  await createProject({ key: "MOVE", name: "Attribution moves" });
  const departed = await createIssue({
    project: "MOVE",
    spec: "Departed issue specification.",
    title: "Departed issue",
  });
  const reached = await createIssue({
    project: "MOVE",
    spec: "Reached issue specification.",
    title: "Reached issue",
  });
  const reason = `the body's trailer "Dispatch: ${reached.key}"`;
  const old: IssuePullRequestAttributionEventPayload = {
    repo: "acme/widgets",
    number: 41,
    url: "https://github.com/acme/widgets/pull/41",
    from: departed.key,
    to: reached.key,
    source: "title_body",
  };
  const moved: IssuePullRequestAttributionEventPayload = {
    ...old,
    number: 42,
    url: "https://github.com/acme/widgets/pull/42",
    reason,
  };
  const actor = { kind: "system", id: "delivery-attribution" };
  for (const issue of [departed, reached]) {
    for (const payload of [old, moved]) {
      const inserted = await sql(`
        WITH bumped AS (
          UPDATE issues SET last_seq = last_seq + 1, last_event_at = now()
          WHERE key = ${sqlLiteral(issue.key)}
          RETURNING key, last_seq
        ), logged AS (
          INSERT INTO events (issue_key, seq, type, actor, payload, notify, published_at)
          SELECT key, last_seq, 'issue.pull_request_attribution_changed',
                 ${sqlLiteral(JSON.stringify(actor))}::jsonb,
                 ${sqlLiteral(JSON.stringify(payload))}::jsonb, false, now() FROM bumped
          RETURNING type
        )
        SELECT type FROM logged
      `);
      expect(inserted).toBe("issue.pull_request_attribution_changed");
    }
    const moves = (await getIssueEvents(issue.key)).filter(
      (event) => event.type === "issue.pull_request_attribution_changed"
    );
    expect(moves).toHaveLength(2);
    for (const payload of [old, moved]) {
      const event = moves.find((entry) => entry.payload.number === payload.number);
      expect(event?.issue_key).toBe(issue.key);
      expect(event?.actor).toEqual(actor);
      expect(event?.payload).toEqual(payload);
    }
  }

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    for (const [side, issue] of [
      ["departed", departed],
      ["reached", reached],
    ] as const) {
      await page.goto(`/issues/${issue.key}/activity`);
      await expect(page.getByRole("tab", { name: "Activity", exact: true })).toHaveAttribute(
        "aria-selected",
        "true"
      );
      const rows = page.getByRole("list", { name: "Issue activity" }).getByRole("listitem");
      const movement = `from ${departed.key} to ${reached.key}, decided by title_body`;
      for (const payload of [old, moved]) {
        // Select by the PR identity, never by the explanation being tested.
        const row = rows.filter({ hasText: `moved pull request acme/widgets#${payload.number} ` });
        await expect(row).toHaveCount(1);
        await expect(row).toBeVisible();
        await expect(row).toContainText(
          `moved pull request acme/widgets#${payload.number} ${movement}`
        );
        await row.getByRole("button", { name: "Pin", exact: true }).click();
        await expect(row.getByRole("button", { name: "Unpin", exact: true })).toHaveAttribute(
          "aria-pressed",
          "true"
        );
      }
      await page.screenshot({ fullPage: true, path: testInfo.outputPath(`${side}-activity.png`) });

      // PinnedTab -> EventBody -> eventDescription is the existing timeline-style reader;
      // ActivityLine uses activityDescription instead. Pin through the real button above.
      const margin = page.getByTestId("margin-sheet");
      await margin.getByRole("tab", { name: "Pinned", exact: true }).click();
      const cards = margin.getByRole("article");
      await expect(cards).toHaveCount(2);
      for (const payload of [old, moved]) {
        const line = `Pull request acme/widgets#${payload.number} moved ${movement}`;
        const card = cards.filter({ hasText: line });
        await expect(card).toHaveCount(1);
        await expect(card).toBeVisible();
        await expect(card).toContainText(line);
      }
      await page.screenshot({ fullPage: true, path: testInfo.outputPath(`${side}-pinned.png`) });
      await expect(rows.filter({ hasText: "moved pull request acme/widgets#42 " })).toContainText(
        `${movement}: ${reason}`
      );
      await expect(cards.filter({ hasText: "Pull request acme/widgets#42 " })).toContainText(
        `${movement}: ${reason}`
      );
      await expect(
        cards.getByText(`Pull request acme/widgets#41 moved ${movement}`, { exact: true })
      ).toHaveCount(1);
    }
  } finally {
    await alice.close();
  }
});
