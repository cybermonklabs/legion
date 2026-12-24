import { expect, test } from "bun:test";

import {
  acrossParams,
  changeIssuesAcrossAddress,
  readIssuesAcrossAddress,
  writeIssuesAcrossAddress,
} from "./issues-across-address";

const read = (query: string) => readIssuesAcrossAddress(new URLSearchParams(query));

test("a shared address preserves repeated filters and maps grouped date order to the API", () => {
  const address = read(
    "project=BB&project=AA&project=BB&status=done&priority=1&label=ship&without_label=hold&assignee=none&q=Launch&group=project&sort=updated"
  );
  expect(acrossParams(address)).toEqual({
    assignee: ["none"],
    group: "project",
    label: ["ship"],
    priority: ["1"],
    project: ["AA", "BB"],
    q: "Launch",
    sort: "-updated",
    status: ["done"],
    without_label: ["hold"],
  });
  expect(read(writeIssuesAcrossAddress(address).toString())).toEqual(address);
});

test("preset views do not carry their fixed filters into another view", () => {
  const mine = read("view=mine&assignee=alice&project=AA");
  expect(acrossParams(mine)).toMatchObject({ assignee: ["me"], project: ["AA"] });
  const triage = changeIssuesAcrossAddress(mine, { view: "triage" });
  expect(acrossParams(triage)).toEqual({ project: ["AA"], sort: "rank", status: ["triage"] });
  expect(String(writeIssuesAcrossAddress(triage))).toBe("view=triage&project=AA");
  expect(acrossParams(read("view=pinned"))).toEqual({ pinned: "true", sort: "rank" });
});

test("setting a hierarchy filter clears the previous one and uses the server ancestor key", () => {
  const subtree = changeIssuesAcrossAddress(read("roots=1"), {
    parent: "BB-1",
    subtree: true,
  });
  expect(String(writeIssuesAcrossAddress(subtree))).toBe("parent=BB-1&subtree=1");
  expect(acrossParams(subtree)).toEqual({ ancestor: "BB-1", sort: "rank" });
  const roots = changeIssuesAcrossAddress(subtree, { roots: true });
  expect(String(writeIssuesAcrossAddress(roots))).toBe("roots=1");
  expect(acrossParams(roots)).toEqual({ roots: "true", sort: "rank" });
});
