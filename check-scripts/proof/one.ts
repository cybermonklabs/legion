import { launch, signedIn } from "./lib.ts";
const [base, path, shot] = process.argv.slice(2);
const browser = await launch();
const page = await (await signedIn(browser, base!)).newPage();
await page.goto(base! + path);
await page.waitForTimeout(6000);
await page.screenshot({ path: shot });
console.log(page.url(), await page.locator("[data-issue-row]").count());
await browser.close();
