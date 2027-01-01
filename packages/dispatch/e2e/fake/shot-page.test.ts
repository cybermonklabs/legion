import { expect, test } from "bun:test";
import { statSync } from "node:fs";

import { failures } from "./shot";
import { eachSize, useShotFixture } from "./shot-fixture";
import { type Pages, SIZES, shoot } from "./shot-page";

const fixture = useShotFixture();

test("a page that settles, answered and on the contract, passes at both sizes with a PNG each", async () => {
  const taken = await fixture.shot("/ok.html");

  expect(failures(taken)).toEqual([]);
  expect(taken.sizes.map(({ size }) => size.name)).toEqual(["desktop", "phone"]);
  for (const size of taken.sizes) {
    expect(size.settledMs).toBeGreaterThan(0);
    expect(statSync(size.png ?? "").size).toBeGreaterThan(1000);
    expect(size.checks.map((check) => check.text)).toContain("the screenshot is not blank");
  }
}, 60_000);

test("a page stuck on its loading line fails at each size and still saves its PNG", async () => {
  const taken = await fixture.shot("/stuck.html", []);

  for (const size of taken.sizes) {
    const reasons = size.checks.filter((check) => !check.ok).map((check) => check.text);
    expect(reasons).toHaveLength(1);
    expect(reasons[0]).toMatch(
      /^still shows "Loading issue…" \d+\.\d s after the page's last request$/u
    );
    expect(statSync(size.png ?? "").size).toBeGreaterThan(1000);
  }
}, 60_000);

test("a page that draws nothing fails at each size as a blank screenshot", async () => {
  const failing = failures(await fixture.shot("/blank.html", []));

  expect(failing).toHaveLength(2);
  for (const [at, size] of SIZES.entries()) {
    expect(failing[at]).toMatch(
      new RegExp(
        `^${size.name}: the screenshot is blank: every pixel is rgba?\\(255, 255, 255`,
        "u"
      )
    );
  }
}, 60_000);

test("a text the page does not show fails at each size", async () => {
  const failing = failures(await fixture.shot("/ok.html", ["Projects ready", "Sign in"]));

  expect(failing).toEqual(eachSize('does not show "Sign in"'));
}, 60_000);

test("a loading line that came from the fake's data is content, not a loading screen", async () => {
  expect(failures(await fixture.shot("/data-line.html", ["Loading the next chapter…"]))).toEqual(
    []
  );
}, 60_000);

test("a loading line the app writes stays a loading screen when the fake's data holds the same words", async () => {
  const failing = failures(await fixture.shot("/stuck-with-data.html", []));

  expect(failing).toHaveLength(2);
  for (const [at, size] of SIZES.entries()) {
    expect(failing[at]).toStartWith(`${size.name}: still shows "Loading issue…"`);
  }
}, 60_000);

test("a loading line drawn from several text pieces is still a loading screen", async () => {
  const failing = failures(await fixture.shot("/split-line.html", []));

  expect(failing).toHaveLength(2);
  for (const [at, size] of SIZES.entries()) {
    expect(failing[at]).toStartWith(`${size.name}: still shows "Loading people…"`);
  }
}, 60_000);

test("a live socket that opens only after the page was given up on fails at each size", async () => {
  const late: Pages = {
    close: fixture.pages.close,
    async open(size, dark, origin) {
      const page = await fixture.pages.open(size, dark, origin);
      const screenshot = page.screenshot.bind(page);
      page.screenshot = async (options) => {
        await page.evaluate(async () => {
          const openLive: unknown = Reflect.get(window, "openLive");
          if (typeof openLive !== "function") throw new Error("the page has no openLive");
          await openLive();
        });
        return await screenshot(options);
      };
      return page;
    },
  };
  const taken = await shoot(late, fixture.target, {
    dark: false,
    expects: ["Projects ready"],
    out: fixture.out,
    route: "/late-socket.html",
    sizes: SIZES,
  });
  const failing = failures(taken);

  expect(taken.sizes.map((size) => size.settledMs)).toEqual([undefined, undefined]);
  expect(failing).toHaveLength(2);
  for (const [at, size] of SIZES.entries()) {
    expect(failing[at]).toMatch(
      new RegExp(
        `^${size.name}: did not settle: the live socket /ws/live had not opened \\d+\\.\\d s after the page's last request$`,
        "u"
      )
    );
  }
}, 60_000);

test("a page without the live socket fails at each size", async () => {
  expect(failures(await fixture.shot("/no-socket.html"))).toEqual(
    eachSize("the live socket /ws/live did not open")
  );
}, 60_000);

test("a live socket that opens and then closes fails at each size", async () => {
  expect(failures(await fixture.shot("/closing.html"))).toEqual(
    eachSize("the live socket /ws/live opened and then closed")
  );
}, 60_000);

test("a page that ends on another origin fails at each size", async () => {
  expect(failures(await fixture.shot("/elsewhere.html", []))).toEqual(
    eachSize(
      `the page ended on ${fixture.fake.url}/__fake/report, not on ${fixture.target.pageUrl}`
    )
  );
}, 60_000);

test("a page that passes through another origin and comes back passes", async () => {
  const taken = await fixture.shot("/bounce.html");

  expect(failures(taken)).toEqual([]);
}, 60_000);

test("the live socket of a page the run left does not count for the page it ended on", async () => {
  expect(failures(await fixture.shot("/bounce-to-no-socket.html"))).toEqual(
    eachSize("the live socket /ws/live did not open")
  );
}, 60_000);

test("a warm browser keeps no stored state from one run to the next", async () => {
  await fixture.shot("/storage.html", ["Nothing stored"]);

  expect(failures(await fixture.shot("/storage.html", ["Nothing stored"]))).toEqual([]);
}, 60_000);
