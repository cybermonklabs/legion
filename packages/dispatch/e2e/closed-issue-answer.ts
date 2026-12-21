import { expect, type Locator, type Page } from "@playwright/test";
import { openRefPicker } from "./ref-picker";

export type ClosedIssueAnswerPage = Page;

/** Use the actual composer submit and take the ID from Dispatch's response, not the page text. */
export async function submitPickedRoleMention(
  page: Page,
  issue: string,
  token: string,
  question: string,
  form: Locator,
  option: Locator
): Promise<string> {
  const field = form.getByLabel("Comment");
  await option.click();
  await expect(field).toHaveValue(`[@${token}](dispatch://role/${token})`);
  await field.press("End");
  // Type a space with the keyboard so the mention stays a real picker selection.
  await field.pressSequentially(` ${question}`);
  const [response] = await Promise.all([
    page.waitForResponse(
      (response) =>
        response.request().method() === "POST" &&
        new URL(response.url()).pathname === `/api/v1/issues/${encodeURIComponent(issue)}/comments`
    ),
    form.getByRole("button", { exact: true, name: "Send" }).click(),
  ]);
  if (!response.ok())
    throw new Error(`Dispatch refused the composed comment (${response.status()})`);
  const comment = (await response.json()) as { id?: unknown };
  if (typeof comment.id !== "string" || !comment.id) {
    throw new Error("Dispatch did not return the composed comment's ID");
  }
  await expect(field).toHaveValue("");
  return comment.id;
}

export async function askThroughClosedIssuePicker(
  page: Page,
  base: string,
  issue: string,
  token: string,
  question: string
): Promise<string> {
  await page.goto(`${base}/issues/${encodeURIComponent(issue)}/conversation`);
  const form = page.getByRole("form", { name: "Comment composer" });
  const list = await openRefPicker(form.getByLabel("Comment"), "@");
  const role = list
    .getByRole("option", { name: token })
    .and(list.locator('[data-ref-kind="role"]'));
  await expect(role).toContainText("not running");
  return submitPickedRoleMention(page, issue, token, question, form, role);
}
