import { expect, test } from "bun:test";
import { act } from "@testing-library/react";

import { renderAddress } from "../../__tests__/render-address";
import { copyAddress } from "../../lib/page-address";
import { listAddressGrammar, useListAddress } from "./list-address";
import { defaultListAddress, type ListAddress } from "./list-declaration";

const changes: readonly Partial<ListAddress>[] = [
  { view: "pinned" },
  { project: ["CORE", "WEB"] },
  { status: ["testing", "todo"] },
  { priority: ["0", "none"] },
  { label: ["ready", "review"] },
  { nolabel: ["blocked"] },
  { assignee: "alice" },
  { group: "project" },
  { sort: "-created" },
];

test("each control change pushes exactly one entry; back and forward restore every earlier and later view", () => {
  const hook = renderAddress(useListAddress, ["/elsewhere", "/issues"]);
  try {
    const views: ListAddress[] = [hook.result.current.value[0]];
    const entries: string[] = [hook.result.current.location.key];
    for (const change of changes) {
      act(() => hook.result.current.value[1](change));
      views.push(hook.result.current.value[0]);
      expect(hook.result.current.value[0]).toMatchObject(change);
      expect(entries).not.toContain(hook.result.current.location.key);
      entries.push(hook.result.current.location.key);
    }
    for (let index = changes.length - 1; index >= 0; index -= 1) {
      act(() => hook.result.current.back(-1));
      expect(hook.result.current.location.pathname).toBe("/issues");
      expect(hook.result.current.location.key).toBe(entries[index]);
      expect(hook.result.current.value[0]).toEqual(views[index]);
    }
    act(() => hook.result.current.back(-1));
    expect(hook.result.current.location.pathname).toBe("/elsewhere");
    act(() => hook.result.current.back(1));
    for (let index = 1; index <= changes.length; index += 1) {
      act(() => hook.result.current.back(1));
      expect(hook.result.current.location.key).toBe(entries[index]);
      expect(hook.result.current.value[0]).toEqual(views[index]);
    }
  } finally {
    hook.unmount();
  }
});

test("a control that changes several fields still pushes only one entry", () => {
  const hook = renderAddress(useListAddress, ["/issues"]);
  try {
    act(() =>
      hook.result.current.value[1]({ group: "status", sort: "priority", label: ["ready"] })
    );
    expect(hook.result.current.value[0]).toMatchObject({
      group: "status",
      sort: "priority",
      label: ["ready"],
    });
    act(() => hook.result.current.back(-1));
    expect(hook.result.current.value[0]).toEqual(defaultListAddress);
    act(() => hook.result.current.back(1));
    expect(hook.result.current.value[0].group).toBe("status");
  } finally {
    hook.unmount();
  }
});

test("defaults are absent from the address, including fixed mine and triage filters", () => {
  const params = listAddressGrammar.write(copyAddress(), defaultListAddress);
  expect(params.toString()).toBe("");
  for (const search of ["view=mine&assignee=me", "view=triage&status=triage"]) {
    const address = listAddressGrammar.read(copyAddress(search));
    const written = listAddressGrammar.write(copyAddress(), address);
    expect([...written.keys()]).toEqual(["view"]);
    expect(listAddressGrammar.read(written)).toEqual(address);
  }
  const hook = renderAddress(useListAddress, ["/issues?view=pinned&group=priority&sort=-updated"]);
  try {
    act(() => hook.result.current.value[1](defaultListAddress));
    expect(hook.result.current.location.search).toBe("");
    expect(hook.result.current.value[0]).toEqual(defaultListAddress);
  } finally {
    hook.unmount();
  }
});

test("unknown choices and empty filter values are dropped without losing the known values", () => {
  const address = listAddressGrammar.read(
    copyAddress(
      "view=future&group=label&sort=-title&project=CORE&status=todo&status=future&priority=0&priority=4&priority=none&label=&label=ready&nolabel=&assignee="
    )
  );
  expect(address).toEqual({
    ...defaultListAddress,
    project: ["CORE"],
    status: ["todo"],
    priority: ["0", "none"],
    label: ["ready"],
  });
  expect(listAddressGrammar.write(copyAddress(), address).toString()).toBe(
    "project=CORE&status=todo&priority=0&priority=none&label=ready"
  );
  const hook = renderAddress(useListAddress, ["/issues?view=future&sort=unknown"]);
  try {
    expect(hook.result.current.value[0]).toEqual(defaultListAddress);
    act(() => hook.result.current.value[1]({ group: "status" }));
    expect(hook.result.current.location.search).toBe("?group=status");
    act(() => hook.result.current.back(-1));
    expect(hook.result.current.value[0]).toEqual(defaultListAddress);
  } finally {
    hook.unmount();
  }
});

test("switching away from a preset releases its fixed filter but keeps the reader's other filters", () => {
  const hook = renderAddress(useListAddress, ["/issues?label=ready"]);
  try {
    act(() => hook.result.current.value[1]({ view: "mine" }));
    expect(hook.result.current.value[0].assignee).toBe("me");
    expect(hook.result.current.location.search).toBe("?view=mine&label=ready");
    act(() => hook.result.current.value[1]({ view: "triage" }));
    expect(hook.result.current.value[0].assignee).toBe("");
    expect(hook.result.current.value[0].status).toEqual(["triage"]);
    expect(hook.result.current.location.search).toBe("?view=triage&label=ready");
    act(() => hook.result.current.value[1]({ view: "all" }));
    expect(hook.result.current.value[0]).toEqual({ ...defaultListAddress, label: ["ready"] });
    expect(hook.result.current.location.search).toBe("?label=ready");
    act(() => hook.result.current.back(-1));
    expect(hook.result.current.value[0].status).toEqual(["triage"]);
    act(() => hook.result.current.back(-1));
    expect(hook.result.current.value[0].assignee).toBe("me");
  } finally {
    hook.unmount();
  }
});
