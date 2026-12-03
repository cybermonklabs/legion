/**
 * The chooser uploads a file that Dispatch stores. On Send, Dispatch stores the message
 * with the file reference and delivers it to the listener fixture.
 */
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
  const messagePath = `/api/v1/agents/${sessionId}/messages`;
  let messagePosts = 0;
  page.on("request", (request) => {
    if (request.method() === "POST" && new URL(request.url()).pathname === messagePath) {
      messagePosts += 1;
    }
  });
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

  const send = composer.getByRole("button", { exact: true, name: "Send" });
  await expect(send).toBeEnabled();
  expect(await getSentMessages()).toHaveLength(0);
  expect(messagePosts).toBe(0);
  if (phone) await send.tap();
  else await send.click();
  await expect
    .poll(getSentMessages)
    .toEqual([expect.objectContaining({ message: body, target_session: sessionId })]);
  await expect
    .poll(async () => (await listAgentMessages(sessionId)).map(({ message }) => message.body))
    .toEqual([body]);
  expect(messagePosts).toBe(1);
});
