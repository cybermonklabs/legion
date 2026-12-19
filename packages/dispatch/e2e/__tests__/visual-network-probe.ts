/** The page the row of `visual-network-change.test.ts` loads in the visual review's container.
 *
 *  `e2e/visual-run.sh` runs it there in Playwright's place (`VISUAL_RUN_PROBE`), under node, so it
 *  runs with the container's own Chromium and its own network, and reaches the row's server as a
 *  review run reaches the stack: at 127.0.0.1, on the port `DISPATCH_E2E_PORT` names. It opens the
 *  server's `/start`, whose six requests the server holds unanswered: every connection Chromium
 *  opens to one origin. The navigation it starts next, on that origin, therefore waits for a
 *  connection; once Chromium has sent it, the probe tells the server so (`/navigating`), which the
 *  server answers only once the row has added and removed a network on the host and let the six
 *  go. It prints how the navigation ended, as one JSON line: the page's text, or the error the
 *  navigation failed with.
 *
 *  Node runs it as it is, so it uses only the TypeScript syntax node strips. */
import { chromium } from "@playwright/test";

const origin = `http://127.0.0.1:${process.env.DISPATCH_E2E_PORT}`;
const browser = await chromium.launch();
try {
  const page = await browser.newPage();
  await page.goto(`${origin}/start`, { timeout: 0 });
  // Answered once the server holds all six of the page's requests.
  await fetch(`${origin}/held`);
  const sent = page.waitForRequest((request) => request.url() === `${origin}/target`, {
    timeout: 0,
  });
  const navigation = page.goto(`${origin}/target`, { timeout: 0 }).then(
    async () => ({ text: await page.locator("body").innerText({ timeout: 0 }) }),
    (error: unknown) => ({ error: error instanceof Error ? error.message : String(error) })
  );
  await sent;
  await fetch(`${origin}/navigating`);
  console.log(JSON.stringify(await navigation));
} finally {
  await browser.close();
}
