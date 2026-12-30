import { expect, test } from "bun:test";
import { ISSUE_LABEL_MAX, MAX_ISSUE_LABELS } from "@legion/contracts/dispatch-api-constants";
import {
  acrossParams,
  changeIssuesAcrossAddress,
  type IssuesAcrossParams,
  readIssuesAcrossAddress,
  writeIssuesAcrossAddress,
} from "./issues-across-address";

const all: IssuesAcrossParams = {
  view: "all",
  project: [],
  status: [],
  priority: [],
  label: [],
  q: "",
  roots: false,
  parent: "",
};

test("reads repeated filters once per value and resolves conflicting hierarchy in a shared address", () => {
  const params = new URLSearchParams(
    "view=unknown&project=BB&project=AA&project=BB&status=todo&status=done&priority=none&priority=3&priority=4&label=hold&label=ship&q=Launch+report&roots=1&parent=BB-2"
  );
  expect(readIssuesAcrossAddress(params)).toEqual({
    view: "all",
    project: ["AA", "BB"],
    status: ["done", "todo"],
    priority: ["3", "none"],
    label: ["hold", "ship"],
    q: "Launch report",
    roots: true,
    parent: "",
  });
});

test("writes only active address keys and round-trips a pinned filter link", () => {
  const filtered: IssuesAcrossParams = {
    ...all,
    view: "pinned",
    project: ["AA", "BB"],
    status: ["done"],
    priority: ["0", "none"],
    label: ["ship"],
    q: "Launch report",
    parent: "AA-1",
  };
  expect(String(writeIssuesAcrossAddress(all))).toBe("");
  const params = writeIssuesAcrossAddress(filtered);
  expect(String(params)).toBe(
    "view=pinned&project=AA&project=BB&status=done&priority=0&priority=none&label=ship&q=Launch+report&parent=AA-1"
  );
  expect(readIssuesAcrossAddress(params)).toEqual(filtered);
});

test("changing Roots only and Parent replaces the earlier hierarchy filter", () => {
  const direct = changeIssuesAcrossAddress({ ...all, roots: true }, { parent: "BB-1" });
  expect(direct).toEqual({ ...all, parent: "BB-1" });
  expect(changeIssuesAcrossAddress(direct, { roots: true })).toEqual({ ...all, roots: true });
});

test("Triage drops explicit statuses and restores the open default when leaving the view", () => {
  const triage = changeIssuesAcrossAddress(
    { ...all, status: ["done"], project: ["BB"] },
    {
      view: "triage",
    }
  );
  expect(String(writeIssuesAcrossAddress(triage))).toBe("view=triage&project=BB");
  expect(acrossParams(triage)).toEqual({ project: ["BB"], sort: "rank", status: ["triage"] });
  expect(acrossParams(changeIssuesAcrossAddress(triage, { view: "all" }))).toEqual({
    open: true,
    project: ["BB"],
    sort: "rank",
  });
});

test("search caps the request at the server's character limit without splitting Unicode", () => {
  const q = `${"🔎".repeat(200)}a`;
  const params = readIssuesAcrossAddress(new URLSearchParams({ q }));
  expect(acrossParams(params)).toEqual({ open: true, q: "🔎".repeat(200), sort: "rank" });
});

test("shared label filters drop blanks and count length in UTF-16 units", () => {
  const allowed = "🔎".repeat(ISSUE_LABEL_MAX / 2);
  const simpleTooLong = "x".repeat(ISSUE_LABEL_MAX + 1);
  const params = new URLSearchParams([
    ["label", " "],
    ["label", `\u0085${allowed}\u0085`],
    ["label", `${allowed}🔎`],
    ["label", simpleTooLong],
    ["label", "docs / review"],
  ]);
  const address = readIssuesAcrossAddress(params);
  expect(address.label).toEqual(["docs / review", allowed]);
  expect(acrossParams(address).label).toEqual(["docs / review", allowed]);
});

test("a shared address sends at most the server's label count and preserves repository labels", () => {
  const labels = Array.from({ length: MAX_ISSUE_LABELS - 1 }, (_, index) => `tag-${index}`);
  const repo = `repo:owner/${"r".repeat(ISSUE_LABEL_MAX)}`;
  const params = new URLSearchParams([...labels, repo, "zzz"].map((label) => ["label", label]));
  expect(acrossParams(readIssuesAcrossAddress(params)).label).toEqual([repo, ...labels.sort()]);
});

test("a grouped Mine link follows its full subtree and excludes the chosen labels", () => {
  const view = readIssuesAcrossAddress(new URLSearchParams(
    "view=mine&assignee=bob&parent=AA-1&subtree=1&group=project&sort=updated&without_label=hold"
  ));
  expect(acrossParams(view)).toEqual({
    open: true, assignee: "me", ancestor: "AA-1", group: "project",
    sort: "-updated", without_label: ["hold"],
  });
  expect(readIssuesAcrossAddress(writeIssuesAcrossAddress(view))).toEqual(view);
  const roots = changeIssuesAcrossAddress(view, { roots: true });
  expect(acrossParams(roots).ancestor).toBeUndefined();
  expect(writeIssuesAcrossAddress(roots).has("subtree")).toBe(false);
});
