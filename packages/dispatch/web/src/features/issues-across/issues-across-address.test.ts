import { expect, test } from "bun:test";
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
