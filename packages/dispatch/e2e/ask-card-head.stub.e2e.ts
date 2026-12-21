/** @stack stub Reads head geometry and design audits from recorded non-editor hosts. */
import { cardHeadDetailChecks } from "./ask-card-head-fixes-detail";
import { cardHeadLayoutChecks, seedLayout } from "./ask-card-head-fixes-layout";
import {
  auditCardHead,
  expectHeadKind,
  expectHeadOrder,
  HEAD_WIDTHS,
  openCardHead,
  STUB_HEAD_SURFACES,
  seedCardHeads,
} from "./ask-card-head-surfaces";
import { stubbed } from "./stub/stub-test";

const test = stubbed(seedCardHeads);
test.use({ screenshot: "off" });

const layout = cardHeadLayoutChecks();
const layoutTest = stubbed(seedLayout);
layoutTest.describe("card head layout", () => {
  // Control: restore main's body-top minus reading-surface-top distance.
  layoutTest("row 1: the card's head is lower than on main @phone", ({ page, scene }, info) =>
    layout.shorterHead({ page, scene }, info)
  );
  // Control: move priority back to the right end of the issue line.
  layoutTest(
    "row 3: priority and urgency stand side by side in the card @phone",
    ({ page, scene }, info) => layout.priorityBesideUrgency({ page, scene }, info)
  );
  // Control: route the document block and the load-seeded ask through the old card path.
  layoutTest(
    "row 11: every open question in the Inbox draws the new card @phone",
    ({ page, scene }, info) => layout.allOpenQuestionsUseCard({ page, scene }, info)
  );
  // Control: repeat the kind in the first line.
  layoutTest("row 13: the card draws its kind once @phone", ({ page, scene }, info) =>
    layout.kindOnce({ page, scene }, info)
  );
  // Control: restore the bullet gutter between the content edge and the words.
  layoutTest(
    "row 14: the question's words start at the card's content edge @phone",
    ({ page, scene }, info) => layout.startsAtContentEdge({ page, scene }, info)
  );
  // Controls: move Priority or Snooze under the question, add 12px of padding, or add a head line.
  layoutTest(
    "row 15: on a phone Priority and Snooze stay in the card's head @phone",
    ({ page, scene }, info) => layout.phoneControlsInHead({ page, scene }, info)
  );
  // Controls: let the title wrap beside its key; cut the issue key.
  layoutTest(
    "row 16: the issue's title in the card's head never wraps into a column @phone",
    ({ page, scene }, info) => layout.titleOnOneLine({ page, scene }, info)
  );
});

const detail = cardHeadDetailChecks();
const threadsTest = stubbed(detail.threads.seed);
// Control: repeat the thread's first message in its head.
threadsTest(
  "c-fixes 19: reply and agent message heads name their kind without repeating the first message @phone",
  ({ page, scene }) => detail.threads.read({ page, scene })
);

const decisionsTest = stubbed(detail.decisions.seed);
// Controls: clip the question, an option, a reply, or the recorded answer.
decisionsTest("c-fixes 21: Inbox draws complete question cards @phone", ({ page, scene }) =>
  detail.decisions.read({ page, scene })
);

const namedTest = stubbed(detail.namesCase.seed);
// Controls: break the asker's issue key, ellipsize the asker, or wrap Asked of to two lines.
namedTest(
  "c-fixes 25: long agent names stay whole in bylines and Asked of stays on one cut line @phone",
  ({ page, scene }) => detail.namesCase.read({ page, scene })
);

const drawerTest = stubbed(detail.drawerCase.seed);
for (const [width, touch] of [
  [1440, false],
  [390, true],
] as const) {
  drawerTest.describe(`drawer mark at ${width}`, () => {
    drawerTest.use({ hasTouch: touch });
    // Control: omit the closed row's mark checkbox as eaf689bd did.
    drawerTest(
      `c-fixes: closed drawer rows can be marked and the open row regains its mark ${touch ? "@phone @phone-only" : ""}`,
      ({ page, scene }) => detail.drawerCase.read({ page, scene }, width, touch)
    );
  });
}

const phoneIssueTest = stubbed(detail.phoneIssue.seed);
// Control: remove the issue from the phone reading strip, as in triage fix 4.
phoneIssueTest("triage 4: the phone reading view names its issue @phone", ({ page, scene }) =>
  detail.phoneIssue.read({ page, scene })
);

// SLOW(>=2s): opens the Inbox and drawer at each of three widths.
test("the head starts with the issue, then priority and urgency, then status @phone @pr", async ({
  page,
  scene,
}) => {
  test.setTimeout(300_000);
  for (const width of HEAD_WIDTHS) {
    for (const surface of STUB_HEAD_SURFACES) {
      await expectHeadOrder(await openCardHead(page, scene, surface, width), scene, surface, width);
    }
  }
});

// SLOW(>=2s): opens the Inbox and drawer at each of three widths.
test("the kind is a mark at the top right @phone @pr", async ({ page, scene }) => {
  test.setTimeout(300_000);
  for (const width of HEAD_WIDTHS) {
    for (const surface of STUB_HEAD_SURFACES) {
      await expectHeadKind(await openCardHead(page, scene, surface, width), surface, width);
    }
  }
});

// SLOW(>=2s): audits the Inbox and drawer at each of three widths.
test("the card head passes the design audits @phone @pr", async ({ page, scene }) => {
  test.setTimeout(300_000);
  for (const width of HEAD_WIDTHS) {
    for (const surface of STUB_HEAD_SURFACES) {
      const frame = await openCardHead(page, scene, surface, width);
      await auditCardHead(page, frame, surface, width);
    }
  }
});
