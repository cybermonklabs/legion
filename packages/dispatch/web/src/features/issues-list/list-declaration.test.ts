import { describe, expect, test } from "bun:test";
import { ISSUE_STATUSES } from "@legion/contracts/dispatch-tools-constants";

import { copyAddress } from "../../lib/page-address";
import { listAddressGrammar } from "./list-address";
import {
  controlSet,
  defaultListAddress,
  issuesListQueryKey,
  type ListAddress,
  type ListParameter,
  listPageParameters,
} from "./list-declaration";

const members: readonly {
  key: keyof ListAddress;
  value: string;
  parameter?: readonly [string, string];
}[] = [
  { key: "view", value: "mine", parameter: ["assignee", "me"] },
  { key: "view", value: "triage", parameter: ["status", "triage"] },
  { key: "view", value: "pinned", parameter: ["pinned", "true"] },
  { key: "view", value: "all" },
  { key: "project", value: "CORE", parameter: ["project", "CORE"] },
  ...ISSUE_STATUSES.map((value) => ({
    key: "status" as const,
    value,
    parameter: ["status", value] as const,
  })),
  ...["0", "1", "2", "3", "none"].map((value) => ({
    key: "priority" as const,
    value,
    parameter: ["priority", value] as const,
  })),
  { key: "label", value: "Ready now", parameter: ["label", "Ready now"] },
  { key: "nolabel", value: "Blocked", parameter: ["without_label", "Blocked"] },
  ...["me", "alice", "none"].map((value) => ({
    key: "assignee" as const,
    value,
    parameter: ["assignee", value] as const,
  })),
  { key: "group", value: "none" },
  ...["project", "status", "priority"].map((value) => ({
    key: "group" as const,
    value,
    parameter: ["group", value] as const,
  })),
  ...["rank", "priority", "-updated", "-created"].map((value) => ({
    key: "sort" as const,
    value,
    parameter: ["sort", value] as const,
  })),
];

const repeated: Readonly<Partial<Record<keyof ListAddress, true>>> = {
  project: true,
  status: true,
  priority: true,
  label: true,
  nolabel: true,
};

describe("the Issues list's declaration inventory", () => {
  for (const member of members) {
    test(`${member.key}=${member.value} round-trips, reaches the server and has a named control`, () => {
      const params = copyAddress();
      params.append(member.key, member.value);
      const address = listAddressGrammar.read(params);
      const value = repeated[member.key] ? [member.value] : member.value;
      expect(address[member.key]).toEqual(value);
      expect(listAddressGrammar.read(listAddressGrammar.write(copyAddress(), address))).toEqual(
        address
      );
      const page = listPageParameters(address, 100);
      if (member.parameter !== undefined) expect(page).toContainEqual(member.parameter);
      expect(page).toContainEqual(["limit", "100"]);
      expect(page).toContainEqual(["offset", "100"]);
      const control = [
        controlSet.view,
        ...controlSet.filters,
        controlSet.group,
        controlSet.sort,
      ].find(({ key }) => key === member.key);
      expect(control?.label).toBeTruthy();
      if (control !== undefined && "options" in control && control.options !== undefined) {
        expect(control.options.find(({ value }) => value === member.value)?.label).toBeTruthy();
      }
    });
  }
});

test("the bare address asks for all issues in board order, with only one 100-row page", () => {
  expect(listAddressGrammar.read(copyAddress())).toEqual(defaultListAddress);
  expect(listPageParameters(defaultListAddress, 0)).toEqual([
    ["sort", "rank"],
    ["limit", "100"],
    ["offset", "0"],
  ]);
});

test("combined filters are all sent, in canonical parameter and value order", () => {
  const address = listAddressGrammar.read(
    copyAddress(
      "sort=-updated&label=ready&project=WEB&priority=none&project=CORE&status=todo&nolabel=blocked&assignee=alice&group=priority&priority=0&label=ready"
    )
  );
  const expected: ListParameter[] = [
    ["project", "CORE"],
    ["project", "WEB"],
    ["status", "todo"],
    ["priority", "0"],
    ["priority", "none"],
    ["label", "ready"],
    ["without_label", "blocked"],
    ["assignee", "alice"],
    ["group", "priority"],
    ["sort", "-updated"],
    ["limit", "100"],
  ];
  expect(listPageParameters(address, 200)).toEqual([...expected, ["offset", "200"]]);
  expect(issuesListQueryKey(address, 200)).toEqual(["issues-list", expected, 200]);
  const reverse = copyAddress();
  for (const [key, value] of [...listAddressGrammar.write(copyAddress(), address)].reverse()) {
    reverse.append(key, value);
  }
  expect(issuesListQueryKey(listAddressGrammar.read(reverse), 200)).toEqual(
    issuesListQueryKey(address, 200)
  );
});

test("mine and triage fix their controls rather than OR-ing a conflicting filter into the view", () => {
  const mine = listAddressGrammar.read(copyAddress("view=mine&assignee=bob&label=ready"));
  expect(mine.assignee).toBe("me");
  expect(listPageParameters(mine, 0)).toEqual([
    ["label", "ready"],
    ["assignee", "me"],
    ["sort", "rank"],
    ["limit", "100"],
    ["offset", "0"],
  ]);
  const triage = listAddressGrammar.read(copyAddress("view=triage&status=done&status=todo"));
  expect(triage.status).toEqual(["triage"]);
  expect(listPageParameters(triage, 0).filter(([key]) => key === "status")).toEqual([
    ["status", "triage"],
  ]);
});

test("the inventory covers every declared control, option and assignee preset", () => {
  for (const control of [
    controlSet.view,
    ...controlSet.filters,
    controlSet.group,
    controlSet.sort,
  ]) {
    expect(members.some(({ key }) => key === control.key)).toBe(true);
    const options =
      "options" in control ? control.options : "presets" in control ? control.presets : [];
    for (const { value } of options) {
      expect(members.some((member) => member.key === control.key && member.value === value)).toBe(
        true
      );
    }
  }
});
