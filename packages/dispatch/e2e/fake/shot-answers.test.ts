import { expect, test } from "bun:test";

import { failures } from "./shot";
import { eachSize, useShotFixture } from "./shot-fixture";
import { SIZES } from "./shot-page";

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

  expect(failures(taken)).toEqual(
    SIZES.flatMap((size) => [
      `${size.name}: the fake or the page's proxy to it failed, with no body the tool could read: GET /api/v1/shot-test/crash 500`,
      `${size.name}: none of this page's answers could be checked against the API contract, so nothing was checked`,
    ])
  );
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
