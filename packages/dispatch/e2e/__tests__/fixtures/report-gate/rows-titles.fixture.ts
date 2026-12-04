// Job: Give Playwright titles that only exist when it loads the report gate fixture.
import { test } from "@playwright/test";

const named = "from identifier";
test(named, () => {});

for (const row of [
  { title: "first" },
  { title: "second" },
  { title: "third" },
  { title: "fourth" },
]) {
  test(row.title, () => {});
}

const part = "template";
test(`from ${part}`, () => {});
