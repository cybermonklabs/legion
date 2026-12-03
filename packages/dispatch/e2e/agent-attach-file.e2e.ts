import { writeFile } from "node:fs/promises";

import { getSentMessages, listedSession, setLiveSessions } from "./agents";
import { listAgentMessages } from "./api";
import { expectUncovered } from "./layout";
import { frontLiveView } from "./live-views";
import { expect, test } from "./test";

test("Attach file adds a saved file to the live draft before Send delivers its reference @phone", async ({
  page,
}, testInfo) => {
  const sessionId = "01a0e0c1-0000-7000-8000-00000000d334";
  await setLiveSessions([listedSession(sessionId, "Designer")]);
  await page.goto(`/agents/${sessionId}/live`);

  const composer = frontLiveView(page).getByTestId("agent-composer");
  const input = composer.locator("textarea");
  const text = "Compare this with the proof:";
  await input.fill(text);
  await expect(input).toHaveValue(text);

  const attach = composer.getByRole("button", { exact: true, name: "Attach file" });
  await expect(attach).toBeVisible();
  const phone = testInfo.project.name === "iphone";
  if (phone) {
    await expectUncovered(attach, input);
  } else {
    await input.press("Tab");
    await expect(attach).toBeFocused();
  }

  const file = testInfo.outputPath("design-notes.txt");
  await writeFile(file, "The induction hypothesis is on the smaller tree.\n");
  const [chooser] = await Promise.all([
    page.waitForEvent("filechooser"),
    phone ? attach.tap() : page.keyboard.press("Enter"),
  ]);
  await chooser.setFiles(file);

  const body = `${text} dispatch://agent/${sessionId}/artifact/design-notes-txt`;
  await expect(input).toHaveValue(body);
  expect(await getSentMessages()).toHaveLength(0);

  const send = composer.getByRole("button", { exact: true, name: "Send" });
  await expect(send).toBeEnabled();
  if (phone) await send.tap();
  else await send.click();
  await expect
    .poll(getSentMessages)
    .toContainEqual(expect.objectContaining({ message: body, target_session: sessionId }));
  await expect
    .poll(async () => (await listAgentMessages(sessionId)).map(({ message }) => message.body))
    .toContain(body);
});
