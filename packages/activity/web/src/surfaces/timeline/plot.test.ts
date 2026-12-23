import { expect, test } from "bun:test";
import { markerTone } from "./plot";
import { words } from "./present";

test("native pull request markers use the delivery tone and a readable label", () => {
  expect(markerTone("pull.opened")).toBe("delivery");
  expect(markerTone("pull.merged")).toBe("delivery");
  expect(markerTone("issue.claimed")).toBe("other");
  expect(words("pull.opened")).toBe("Pull request opened");
});
