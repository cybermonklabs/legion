import { expect, test } from "bun:test";
import { render, screen } from "@testing-library/react";

import type { Version } from "../../api/types";
import { DocumentLine } from "./ApprovalDocumentLine";

function version(number: number): Version {
  return {
    authors: [{ id: "alice", kind: "user" }],
    created_at: "2026-10-02T00:00:00Z",
    named: false,
    number,
    summary: null,
  };
}

function line(shown: number, versions: readonly Version[]) {
  return (
    <DocumentLine
      createdAt={undefined}
      name="spec.md"
      named={undefined}
      onPickVersion={() => {}}
      route={undefined}
      version={shown}
      versions={versions}
    />
  );
}

test("a later version keeps the picker's room on its line while the versions are read", () => {
  const view = render(line(3, []));
  try {
    const held = screen.getByRole("combobox", { name: "Version 3" });
    expect(held).toBeDisabled();
    expect(screen.getByText("spec.md")).toBeInTheDocument();
    view.rerender(line(3, [version(3), version(2), version(1)]));
    expect(screen.getByRole("combobox", { name: "Version 3" })).toBe(held);
    expect(held).toBeEnabled();
  } finally {
    view.unmount();
  }
});

test("a first version names its number and draws no picker, before and after its versions are read", () => {
  const view = render(line(1, []));
  const named = () => view.container.querySelector("[data-approval-document-line] > :first-child");
  try {
    expect(named()).toHaveTextContent(/^spec\.md v1$/);
    expect(screen.queryByRole("combobox")).toBeNull();
    view.rerender(line(1, [version(1)]));
    expect(named()).toHaveTextContent(/^spec\.md v1$/);
    expect(screen.queryByRole("combobox")).toBeNull();
  } finally {
    view.unmount();
  }
});
