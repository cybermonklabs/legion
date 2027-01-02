// Loads Done N times, each after WAIT ms on the one before, and prints every uncaught error of the page. LABEL, DIST, ENGINE, N, WAIT.
import { readFileSync } from "node:fs";
import { end, open, origin, ROW } from "./rig2.mjs";
const whole = JSON.parse(readFileSync(`${process.env.DATA}/0d68e8d51e80e63fa20f`, "utf8")).filter((i) => i.parent);
const { context, errors, page } = await open(390); const per = []; let chunk = []; await page.route(/\/api\/v1\/issues\?project=INFRA&status=done$/, (route) => route.fulfill({ json: chunk }));
for (let n = 0; n < Number(process.env.N ?? 10); n++) { const was = errors.length; chunk = whole.slice(n * 50, n * 50 + 50); await page.goto(`${origin}/projects/INFRA/issues?view=done&sort=title`); await page.locator(ROW).first().waitFor({ timeout: 40_000 }); await page.waitForTimeout(Number(process.env.WAIT ?? 700)); per.push(errors.length - was); }
console.log(`@@ ${process.env.LABEL} ${process.env.ENGINE} ${process.env.WAIT} ms: loads ${per.length}, errors ${errors.length}, per load ${per}; ${[...new Set(errors.map((e) => e.replace(/127\.0\.0\.1:\d+/, "HOST").replace(/id=[^ ]+/, "id=…").slice(0, 150)))].join(" || ")}`);
await context.close(); await end();
