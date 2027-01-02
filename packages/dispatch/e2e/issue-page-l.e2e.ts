/** @stack real
 *  Each row writes from the box at the foot and then reads its own write: the comment, reply or
 *  read mark Dispatch stored, and the row the outline draws from the server's reads. */
import type { Page } from "@playwright/test";

import { PRESET_NAMES } from "../web/src/features/issue-page/page-words";
import { DWELL_MS } from "../web/src/features/shell/useDwell";
import { getIssueEvents, getMyState } from "./api";
import { gotoIssue, phase } from "./issue-page";
import { expectIssuePageDrawn, nodeRow } from "./issue-page-g";
import { branchMoreRows, expectActivePreset, onScreen } from "./issue-page-i";
import {
  composerField,
  endPlace,
  outlineEnd,
  scrollEndUnderBox,
  seedFortyComments,
  seedPastFifty,
  seedUnreadIssue,
} from "./issue-page-l";
import { watchWrites } from "./keyed-writes";
import { spendPageClock } from "./round-trips";
import { expect, test } from "./test";
import { type ApiRequests, watchApiRequests } from "./traffic";

async function seedReadMarks() {
  const forty = await seedFortyComments();
  return {
    forty,
    short: await seedUnreadIssue("One comment, shorter than the screen"),
    spec: await seedUnreadIssue(
      "A spec read whole at its view",
      ":::requirement{#r-one}\nThe spec of this issue is read whole at its view.\n:::\n"
    ),
  };
}

async function spendTwoDwells(page: Page, traffic: ApiRequests): Promise<void> {
  const ended = () => traffic.quietFor(0);
  await expect
    .poll(ended, { intervals: [20], message: "a request of the page never ended" })
    .toBe(true);
  for (const half of ["first", "second"] as const) {
    await page.evaluate(() => {
      const { promise, resolve } = Promise.withResolvers<void>();
      const probe = new IntersectionObserver(() => {
        probe.disconnect();
        resolve();
      });
      probe.observe(document.documentElement);
      return promise;
    });
    if (half === "first") await page.clock.runFor(DWELL_MS);
    else await spendPageClock(page, DWELL_MS, ended, true, "a request the span sent never ended");
  }
}

// SLOW(>=2s): forty comments seeded and three issues opened, each mark read from the server.
// If this test fails because it is brittle, delete it.
test("the end of the outline on screen for a second marks the issue read", async ({ browser }) => {
  test.setTimeout(120_000);
  await phase(browser, seedReadMarks, async (page, seeded) => {
    await page.clock.install();
    const traffic = watchApiRequests(page);
    const stateWrites = (key: string) => watchWrites(page, "PUT", `/api/v1/me/issues/${key}/state`);
    const fortyWrites = stateWrites(seeded.forty.key);
    const shortWrites = stateWrites(seeded.short);
    const specWrites = stateWrites(seeded.spec);
    const newest = async (key: string) =>
      (await getIssueEvents(key, { limit: 1, order: "desc" }))[0]?.seq ?? 0;
    const mark = async (key: string) => (await getMyState())[key]?.last_read_seq ?? 0;

    const { key } = seeded.forty;
    const last = seeded.forty.comments.at(-1) ?? "";
    const head = await newest(key);
    expect(await mark(key), "the seed left the issue read for the reader").toBeLessThan(head);
    await gotoIssue(page, `/issues/${key}/conversation`);
    await expectIssuePageDrawn(page);
    await expect(composerField(page)).toBeVisible();
    await expect(nodeRow(page, last), "the outline does not draw its last row").toHaveCount(1);
    await expect(outlineEnd(page), "the outline draws no read mark").toHaveCount(1);
    expect(
      await onScreen(outlineEnd(page)),
      "the outline's end is on screen at load, so its absence proves nothing"
    ).toBe(false);
    await spendTwoDwells(page, traffic);
    expect(fortyWrites, "the end of the outline off screen wrote the read mark").toEqual([]);
    expect(await mark(key), "the end of the outline off screen marked the issue read").toBeLessThan(
      head
    );

    await scrollEndUnderBox(page, last);
    const under = await endPlace(page, last);
    expect(
      under !== null && under.lastBottom > under.boxTop && under.lastBottom < under.viewport,
      `the outline's last row does not end under the box: ${JSON.stringify(under)}`
    ).toBe(true);
    await spendTwoDwells(page, traffic);
    expect(fortyWrites, "the end of the outline under the box wrote the read mark").toEqual([]);
    expect(
      await mark(key),
      "the end of the outline under the box marked the issue read"
    ).toBeLessThan(head);

    await page.keyboard.press("End");
    await expect
      .poll(
        async () => {
          await page.clock.runFor(DWELL_MS);
          return mark(key);
        },
        { message: "the end of the outline on screen did not mark the issue read", timeout: 3_000 }
      )
      .toBe(head);
    await spendTwoDwells(page, traffic);
    expect(
      fortyWrites.map((write) => write.input),
      "the end of the outline on screen did not write the mark once"
    ).toEqual([expect.objectContaining({ last_read_seq: head })]);

    const short = seeded.short;
    const shortHead = await newest(short);
    expect(await mark(short), "the seed left the short issue read for the reader").toBeLessThan(
      shortHead
    );
    await gotoIssue(page, `/issues/${short}/conversation`);
    await expectIssuePageDrawn(page);
    await expect
      .poll(
        async () => {
          await page.clock.runFor(DWELL_MS);
          return mark(short);
        },
        {
          message: "the end of an outline shorter than the screen did not mark the issue read",
          timeout: 3_000,
        }
      )
      .toBe(shortHead);
    expect(
      await page.evaluate(() => window.scrollY),
      "the page scrolled to mark an outline shorter than the screen read"
    ).toBe(0);
    await spendTwoDwells(page, traffic);
    expect(shortWrites, "the short outline's end did not write the mark once").toHaveLength(1);

    const spec = seeded.spec;
    const specHead = await newest(spec);
    const before = await mark(spec);
    expect(before, "the seed left the spec's issue read for the reader").toBeLessThan(specHead);
    await gotoIssue(page, `/issues/${spec}/spec`);
    await expectActivePreset(page, PRESET_NAMES.spec);
    await page.evaluate(() =>
      window.scrollTo({ behavior: "instant", top: document.documentElement.scrollHeight })
    );
    expect(
      await page.evaluate(
        () => window.scrollY + window.innerHeight >= document.documentElement.scrollHeight - 1
      ),
      "the Spec view is not whole on screen"
    ).toBe(true);
    await spendTwoDwells(page, traffic);
    expect(specWrites, "the Spec view wrote the read mark").toEqual([]);
    expect(await mark(spec), "the Spec view marked the issue read").toBe(before);
  });
});

test.skip("the end of the outline on screen for a second marks the issue read, and not where a control that shows more rows ends it @owed", {
  annotation: {
    description:
      "Owed on INFRA-1196: on main an outline of more than 50 top-level rows ends in no control that shows more rows.",
    type: "owed",
  },
}, async ({ browser }) => {
  await phase(browser, seedPastFifty, async (page, seeded) => {
    await page.clock.install();
    const traffic = watchApiRequests(page);
    const { key } = seeded;
    const writes = watchWrites(page, "PUT", `/api/v1/me/issues/${key}/state`);
    const head = (await getIssueEvents(key, { limit: 1, order: "desc" }))[0]?.seq ?? 0;
    const mark = async () => (await getMyState())[key]?.last_read_seq ?? 0;
    expect(await mark(), "the seed left the issue read for the reader").toBeLessThan(head);
    await gotoIssue(page, `/issues/${key}/conversation`);
    await expectIssuePageDrawn(page);
    await expect(composerField(page)).toBeVisible();
    const more = branchMoreRows(page);
    await expect(
      more,
      "an outline of more than 50 top-level rows ends in no control that shows more rows"
    ).toHaveCount(1);
    await page.keyboard.press("End");
    await expect
      .poll(() => onScreen(more), {
        message: "the control that shows more rows is not on screen after End",
      })
      .toBe(true);
    await expect(
      outlineEnd(page),
      "the outline draws its read mark while a control that shows more rows ends it"
    ).toHaveCount(0);
    await spendTwoDwells(page, traffic);
    expect(
      writes,
      "an outline that a control that shows more rows ends wrote the read mark"
    ).toEqual([]);
    expect(
      await mark(),
      "an outline that a control that shows more rows ends marked the issue read"
    ).toBeLessThan(head);
  });
});
