/** @stack real
 * Dispatch must relay the fake Envoy registry's capability strings through its agent-list
 * endpoint to both single-session live views. This also lets the test drive a prebuilt base SPA. */

import { DELIVERY_CAPABILITIES, SHELL_INPUT_CAPABILITY } from "@legion/contracts";

import { listedSession, setLiveSessions } from "./agents";
import { expect, test } from "./test";

// SLOW(>=2s): visits two live views through Dispatch and reads the help on each.
test("c-shell: live message help offers shell input only for advertised Send and Aside", async ({
  page,
}) => {
  const claude = listedSession("01a0e0c1-0000-7000-8000-000000005ae1", "Claude");
  const pi = {
    ...listedSession("01a0e0c1-0000-7000-8000-000000005ae2", "Pi"),
    capabilities: [...DELIVERY_CAPABILITIES, SHELL_INPUT_CAPABILITY],
  };
  await setLiveSessions([claude, pi]);

  const input = page.getByTestId("agent-composer").locator("textarea");
  const mode = page.getByRole("combobox", { name: "Delivery mode" });
  const help = page.getByRole("button", { name: "What the message box does" });
  const panel = page.getByRole("dialog", { name: "What the message box does" });
  const shellOffer = panel.getByText("Start a Send or Aside with ! to run a shell command.");

  // The base also serves this single-session route. Its help fails the text guidance below.
  await page.goto(`/agents/${claude.session_id}/live`);
  await expect(page.getByTestId("agent-footer-dir")).toBeVisible();
  await help.click();
  const shellFallback = panel.getByText(
    "Dispatch sends a line starting with ! to the session as text."
  );
  await expect(shellFallback).toBeVisible();
  await expect(shellFallback).toHaveText(
    "Dispatch sends a line starting with ! to the session as text. " +
      "This session does not report that it runs shell commands."
  );
  await expect(shellOffer).toHaveCount(0);
  await expect(input).toHaveAccessibleName(/^Delivered as Aside — Message Claude,/);
  await expect(input).not.toHaveAccessibleName(/!/);

  await page.goto(`/agents/${pi.session_id}/live`);
  await expect(input).toHaveAccessibleName(/^Delivered as Send — Message Pi, ! for shell/);
  await help.click();
  await expect(shellOffer).toBeVisible();
  await expect(panel.getByText(/working directory, shown below the message box/)).toBeVisible();
  await expect(panel.getByText("Its output appears in the conversation.")).toBeVisible();
  await help.click();

  await mode.click();
  await page
    .getByRole("listbox", { name: "Delivery mode" })
    .getByRole("option", { exact: true, name: "Aside" })
    .click();
  await expect(input).toHaveAccessibleName(/^Delivered as Aside — Message Pi, ! for shell/);
  await mode.click();
  await page
    .getByRole("listbox", { name: "Delivery mode" })
    .getByRole("option", { exact: true, name: "BTW" })
    .click();
  await expect(input).toHaveAccessibleName(/^Delivered as BTW — Message Pi,/);
  await expect(input).not.toHaveAccessibleName(/!/);
  await help.click();
  await expect(
    panel.getByText("A BTW asks the session a question. It does not run a command.")
  ).toBeVisible();
});
