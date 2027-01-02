import { launch, signedIn, watchRows } from "./lib.ts";
const browser = await launch();
for (const [name, base] of [["before", process.argv[2]], ["after", process.argv[3]]] as const) {
  const context = await signedIn(browser, base!);
  const page = await context.newPage();
  page.on("pageerror", (error) => console.log(name, "pageerror", String(error).slice(0, 200)));
  for (const [shot, path] of [["table", "/projects/CORE/issues"], ["priority", "/priorities/verify"], ["none", "/priorities?tab=none"], ["doc", "/projects/LEAN/artifacts/lists"]] as const) {
    await page.goto(base + path);
    await page.waitForTimeout(5000);
    await page.screenshot({ path: `${name}-${shot}.png` });
    console.log(name, shot, page.url().replace(base!, ""), await page.locator("[data-issue-row]").count(), (await page.locator("main").innerText().catch(() => "")).match(/[^\n]*(of [\d,]+ issues?|Page \d+ of \d+|Loading[^\n]*)[^\n]*/g)?.slice(0, 3));
  }
  await context.close();
}
await browser.close();
