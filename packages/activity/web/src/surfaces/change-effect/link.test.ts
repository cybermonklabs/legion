import { expect, test } from "bun:test";
import { selectionFrom } from "../../../../shared/contract";
import { readEffectRoute } from "./form";
import { changeEffectHref, mergedPullChange } from "./link";

const at = "2026-01-08T09:10:11.000Z";
const selection = selectionFrom(
  new URLSearchParams("root=DEMO-1&from=2026-01-08T09:00:00Z&to=2026-01-08T10:00:00Z")
);

test("a merged pull request marker opens Change effect with the change and the shell selection", () => {
  const change = mergedPullChange({
    kind: "pull.merged",
    href: "https://github.com/owner/project/pull/42",
    at,
  });
  expect(change).toEqual({
    repository: "owner/project",
    changeKind: "merge",
    changeAt: at,
    number: 42,
  });
  const href = changeEffectHref(selection, change ?? expect.unreachable());
  const url = new URL(href, "http://activity.test");
  expect(url.pathname).toBe("/change-effect");
  expect(url.searchParams.get("root")).toBe("DEMO-1");
  expect(readEffectRoute(url.searchParams)).toEqual({
    caseId: null,
    draft: {
      repository: "owner/project",
      changeKind: "merge",
      changeAt: at,
      number: "42",
    },
  });
});

test.each([
  ["another event", "pull.opened", "https://github.com/owner/repo/pull/1"],
  ["no link", "pull.merged", null],
  ["another host", "pull.merged", "https://github.example/owner/repo/pull/1"],
  ["credentials in the link", "pull.merged", "https://user:pass@github.com/owner/repo/pull/1"],
  ["an issue link", "pull.merged", "https://github.com/owner/repo/issues/1"],
  ["a malformed link", "pull.merged", "github.com/owner/repo/pull/1"],
])("a marker with %s offers no Change effect link", (_, kind, href) => {
  expect(mergedPullChange({ kind, href, at })).toBeNull();
});
