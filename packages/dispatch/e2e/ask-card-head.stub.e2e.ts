/** @stack stub Reads head geometry and design audits from recorded non-editor hosts. */
import { registerCardHeadDetailStubTests } from "./ask-card-head-fixes-detail";
import { registerCardHeadLayoutStub } from "./ask-card-head-fixes-layout";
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
registerCardHeadLayoutStub();
registerCardHeadDetailStubTests();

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
