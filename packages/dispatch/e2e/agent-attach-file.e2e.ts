/** @stack real
 * The chooser uploads a file that Dispatch stores. The draft receives its reference, or shows
 * what to do if the page reloads before it receives the answer. Only Send delivers a message.
 */
import { writeFile } from "node:fs/promises";

import { getSentMessages, listedSession, setLiveSessions } from "./agents";
import { listAgentMessages } from "./api";
import { watchWrites } from "./keyed-writes";
import { expectUncovered } from "./layout";
import { frontLiveView } from "./live-views";
import { expect, test } from "./test";

// SLOW(>=2s): it loads the live view, writes a file and uploads it through the real chooser into
// the draft, then sends it and polls until the fake Envoy and Dispatch's message list hold it.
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
  // Playwright reports a file chooser only while its interception is on, and the first
  // `filechooser` listener on a page turns it on with a call the client does not await. A
  // listener made beside the press races that call, and a chooser that opens before the
  // interception is on is never reported. This listener, made before the load, turns the
  // interception on before any press of this row, and the wait at the press below reads the
  // chooser.
  page.on("filechooser", () => {});
  await page.goto(`/agents/${sessionId}/live`);

  const composer = frontLiveView(page).getByTestId("agent-composer");
  const input = composer.locator("textarea");
  const text = "Compare this with the proof:";
  await input.fill(text);
  await expect(input).toHaveValue(text);

  const attach = composer.getByRole("button", { exact: true, name: "Attach file" });
  await expect(attach).toBeVisible();
  const phone = testInfo.project.use.hasTouch === true;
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

// SLOW(>=2s): Reloading before the upload answers needs two real live view loads.
test("reloading during a chosen attachment keeps the live draft without sending it @phone", async ({
  page,
}, testInfo) => {
  const sessionId = "01a0e0c1-0000-7000-8000-00000000d335";
  await setLiveSessions([listedSession(sessionId, "Designer")]);
  const messages = watchWrites(page, "POST", `/api/v1/agents/${sessionId}/messages`);
  const held = Promise.withResolvers<void>();
  await page.route(`**/api/v1/agents/${sessionId}/artifacts`, (route) => {
    if (route.request().method() !== "POST") return route.fallback();
    // Leave the browser's multipart POST unanswered through the reload.
    held.resolve();
    return undefined;
  });
  page.on("dialog", (dialog) => void dialog.accept());
  // This row listens for the chooser before the load for the reason the row above gives.
  page.on("filechooser", () => {});
  await page.goto(`/agents/${sessionId}/live`);

  const composer = frontLiveView(page).getByTestId("agent-composer");
  const input = composer.locator("textarea");
  const text = "Keep this wording.";
  await input.fill(text);
  await expect(input).toHaveValue(text);

  const attach = composer.getByRole("button", { exact: true, name: "Attach file" });
  const [chooser] = await Promise.all([
    page.waitForEvent("filechooser"),
    testInfo.project.use.hasTouch === true ? attach.tap() : attach.click(),
  ]);
  await chooser.setFiles({
    buffer: Buffer.from("Notes for the designer.\n"),
    mimeType: "text/plain",
    name: "reload-notes.txt",
  });
  await held.promise;
  await expect(composer.getByRole("status")).toHaveText("Uploading file…");
  const revised = `${text}\n  Compare it with the attached notes. `;
  await input.fill(revised);
  await expect(input).toHaveValue(revised);

  await page.reload();
  await expect(input).toHaveValue(revised);
  const recovery = composer.getByRole("status");
  await expect(recovery).toHaveText(
    "The page reloaded before it could add every file reference. Attach any missing files again."
  );
  await composer.getByRole("button", { name: "Dismiss attachment notice" }).click();
  await expect(recovery).toHaveCount(0);
  await expect(input).toHaveValue(revised);
  expect(await listAgentMessages(sessionId)).toEqual([]);
  expect(await getSentMessages()).toEqual([]);
  expect(messages).toEqual([]);
});
