/** @stack real tester control: the base takes the paste that is too large */
import { getArtifactText } from "./api";
import { openSizeDocument, PASTE, pasteText, seedSizeDocument } from "./edit-size";
import { expect, test } from "./test";
import { asUser } from "./users";

test("control: the base takes the paste", async ({ browser }) => {
  const document = await seedSizeDocument("spec");
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    const transport = await openSizeDocument(page, document);
    await pasteText(page, PASTE);
    await expect.poll(async () => (await getArtifactText(document.id)).markdown).toContain(PASTE);
    const bytes = Buffer.byteLength((await getArtifactText(document.id)).markdown);
    console.log(`PROBE control: the base stored ${bytes} bytes, over the limit of 1048576: ${bytes > 1_048_576}`);
    expect(bytes).toBeGreaterThan(1_048_576);
    expect(transport.closes().filter((close) => close.code === 4413)).toEqual([]);
  } finally {
    await context.close();
  }
});
