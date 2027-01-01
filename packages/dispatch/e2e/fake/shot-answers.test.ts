import { expect, test } from "bun:test";
import { request } from "@playwright/test";

import { failures } from "./shot";
import { AUTH_FAILURE, COVERED_FAILURE, eachSize, useShotFixture } from "./shot-fixture";
import {
  type Answer,
  answerChecks,
  type Pages,
  readReport,
  type Shot,
  SIZES,
  shoot,
} from "./shot-page";

const fixture = useShotFixture();

test("a request under /api or /auth the fake does not answer fails at each size, and again on the next run", async () => {
  const refused =
    "the fake could not answer GET /api/v1/shot-test/nobody-answers: no endpoint takes this request; GET /auth/shot-test/nobody-answers: no endpoint takes this request";
  const first = failures(await fixture.shot("/unanswered.html"));
  const again = failures(await fixture.shot("/unanswered.html"));

  expect(first).toEqual(eachSize(refused));
  expect(again).toEqual(eachSize(refused));
}, 60_000);

test("a page the fake checked no answer for fails at each size and for the run", async () => {
  const failing = failures(await fixture.shot("/unchecked.html"));

  expect(failing).toEqual([
    ...eachSize(
      "none of this page's answers could be checked against the API contract, so nothing was checked"
    ),
    "this run: the fake checked no answer against the API contract during this run, so nothing was checked",
  ]);
}, 60_000);

test("answers the fake checked for another client during the run do not pass a page that checked none", async () => {
  let running = true;
  const traffic = (async () => {
    while (running) await fetch(`${fixture.fake.url}/api/v1/projects`);
  })();
  const taken = await fixture.shot("/unchecked.html");
  running = false;
  await traffic;

  expect(failures(taken)).toEqual(
    eachSize(
      "none of this page's answers could be checked against the API contract, so nothing was checked"
    )
  );
}, 60_000);

test("a server error the fake never checked, on the page's only API request, fails each size while another client's answers pass the fake's check", async () => {
  let running = true;
  const traffic = (async () => {
    while (running) await fetch(`${fixture.fake.url}/api/v1/projects`);
  })();
  const taken = await fixture.shot("/crash.html");
  running = false;
  await traffic;

  for (const { name } of SIZES) {
    expect(failures(taken)).toEqual(
      expect.arrayContaining([
        expect.stringMatching(
          new RegExp(`^${name}: .*server error.*GET /api/v1/shot-test/crash 500$`, "u")
        ),
        `${name}: none of this page's answers could be checked against the API contract, so nothing was checked`,
      ])
    );
  }
}, 60_000);

test("an answer off the contract fails at each size, and again on the next run", async () => {
  const lead = "the fake answered off the API contract: GET /api/v1/projects/CORE 200:";
  for (const failing of [
    failures(await fixture.shot("/off-contract.html")),
    failures(await fixture.shot("/off-contract.html")),
  ]) {
    expect(failing).toHaveLength(2);
    for (const [at, size] of SIZES.entries()) {
      expect(failing[at]?.startsWith(`${size.name}: ${lead}`)).toBe(true);
    }
  }
}, 60_000);

test("an answer off the contract at one size fails that size alone, on each run", async () => {
  for (const failing of [
    failures(await fixture.shot("/one-size-off.html")),
    failures(await fixture.shot("/one-size-off.html")),
  ]) {
    expect(failing).toHaveLength(1);
    expect(failing[0]).toStartWith(
      "desktop: the fake answered off the API contract: GET /api/v1/projects/CORE 200:"
    );
  }
}, 60_000);

test("third-round cached replies need fresh evidence for each passing size during another client's checked request", async () => {
  const route = "/cached-answer.html";
  const origin = fixture.target.pageUrl;
  const before = await readReport(fixture.target);
  let checked = before.checked;
  for (const expectedRequests of [2, 0]) {
    await Promise.all(
      SIZES.map(async (size) => {
        const page = await fixture.pages.open(size, false, origin);
        try {
          await page.goto(`${origin}${route}`);
          await page.getByText("Projects ready", { exact: true }).waitFor({ timeout: 5_000 });
        } finally {
          await fixture.pages.close(page);
        }
      })
    );
    const report = await readReport(fixture.target);
    expect(report.checked - checked).toBe(expectedRequests);
    expect(report.offContract).toEqual(before.offContract);
    checked = report.checked;
  }

  const other = await request.newContext({ baseURL: fixture.fake.url, timeout: 5_000 });
  try {
    const pages: Pages = {
      close: (page) => fixture.pages.close(page),
      async open(size, dark, pageOrigin) {
        if (size.name === "desktop") {
          const response = await other.get("/api/v1/projects");
          expect(response.status()).toBe(200);
        }
        return await fixture.pages.open(size, dark, pageOrigin);
      },
    };
    const taken = await shoot(pages, fixture.target, {
      dark: false,
      expects: ["Projects ready"],
      out: fixture.out,
      route,
      sizes: SIZES,
    });
    const after = await readReport(fixture.target);
    const freshPageAnswers = after.checked - checked - 1;
    const passing = taken.sizes.filter(({ checks }) => checks.every(({ ok }) => ok));
    expect(taken.sizes.map(({ size }) => size.name)).toEqual(["desktop", "phone"]);
    expect(passing.map(({ size }) => size.name)).toHaveLength(freshPageAnswers);
  } finally {
    await other.dispose();
  }
}, 60_000);

function expectStatusFailure(taken: Shot, path: string, status: number): void {
  expect(failures(taken)).toEqual(
    expect.arrayContaining(
      ["desktop", "phone"].map((name) =>
        expect.stringMatching(new RegExp(`^${name}: .*GET ${path} ${status}\\b`, "u"))
      )
    )
  );
}

test("third-round readable 500 fails each size even when the refusal fits the API contract", async () => {
  const before = await readReport(fixture.target);
  const taken = await fixture.shot("/covered-failure.html");
  const after = await readReport(fixture.target);

  expect(after.checked - before.checked).toBe(4);
  expect(after.offContract).toEqual(before.offContract);
  expectStatusFailure(taken, COVERED_FAILURE, 500);
}, 60_000);

test("third-round readable non-API 503 fails each size", async () => {
  expectStatusFailure(await fixture.shot("/non-api-failure.html"), AUTH_FAILURE, 503);
}, 60_000);

test("third-round an unread answer cannot inherit another size's report entry for a different query", () => {
  const path = "/api/v1/projects";
  const contentType = "application/json";
  const method = "GET";
  const status = 200;
  const body = { items: [] };
  const entry =
    "GET /api/v1/projects 200: the answer fails the contract's schema - data must be array";
  const desktop: Answer = {
    body: Buffer.from(JSON.stringify(body)),
    contentType,
    method,
    name: `${method} ${path}?session=019a2c01-0000-7000-8000-000000000201`,
    path,
    status,
  };
  const phone: Answer = {
    ...desktop,
    body: undefined,
    name: `${method} ${path}?session=019a2c01-0000-7000-8000-000000000202`,
  };
  expect([...answerChecks([desktop]).offContract]).toEqual([entry]);
  const checked = answerChecks([phone]);
  expect([...checked.offContract]).toEqual([]);
  expect(checked.checks.map(({ text }) => text)).toContain(
    `the body could not be read for ${phone.name} 200`
  );
});

test("third-round a readable zero-byte artifact download passes both sizes", async () => {
  const before = await readReport(fixture.target);
  const taken = await fixture.shot("/empty-artifact.html");
  const after = await readReport(fixture.target);

  expect(after.checked - before.checked).toBe(2);
  expect(after.offContract).toEqual(before.offContract);
  expect(failures(taken)).toEqual([]);
}, 60_000);
