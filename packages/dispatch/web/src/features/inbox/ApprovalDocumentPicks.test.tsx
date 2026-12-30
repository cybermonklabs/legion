import { expect, test } from "bun:test";
import { render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { act } from "react";

import type { AskApprovalDocument, Version } from "../../api/types";
import { DocumentTabs, REQUEST_DOCUMENTS_LABEL, VersionControl } from "./ApprovalDocumentPicks";

function requestDocument(overrides: Partial<AskApprovalDocument> = {}): AskApprovalDocument {
  return {
    artifact_id: "artifact-1",
    name: "spec.md",
    requested_version: 4,
    version: 4,
    ...overrides,
  };
}

const VERIFICATION = requestDocument({
  artifact_id: "artifact-v",
  name: "verification.md",
  requested_version: 1,
  version: 2,
});

function version(number: number): Version {
  return {
    authors: [{ id: "alice", kind: "user" }],
    created_at: "2026-10-02T00:00:00Z",
    named: false,
    number,
    summary: null,
  };
}

function tabs(): HTMLElement[] {
  return within(screen.getByRole("tablist", { name: REQUEST_DOCUMENTS_LABEL })).getAllByRole("tab");
}

test("a request over two documents draws a tab for each, with the shown one selected", () => {
  const view = render(
    <DocumentTabs
      documents={[requestDocument(), VERIFICATION]}
      onPick={() => {}}
      shown="artifact-1"
    />
  );
  try {
    expect(tabs().map((tab) => tab.textContent)).toEqual(["spec.md v4", "verification.md v2"]);
    expect(tabs().map((tab) => tab.getAttribute("aria-selected"))).toEqual(["true", "false"]);
    expect(tabs().map((tab) => tab.getAttribute("data-approval-document-tab"))).toEqual([
      "artifact-1",
      "artifact-v",
    ]);
  } finally {
    view.unmount();
  }
});

test("a tab cuts a long document name, keeps the version whole after it, and keeps the whole name in its accessible name and tooltip", () => {
  const name = `${"x".repeat(197)}.md`;
  const view = render(
    <DocumentTabs
      documents={[requestDocument(), requestDocument({ artifact_id: "artifact-v", name })]}
      onPick={() => {}}
      shown="artifact-1"
    />
  );
  try {
    const tab = screen.getByRole("tab", { name: `${name} v4` });
    const words = within(tab).getByTitle(name);
    expect(words).toHaveTextContent(name);
    expect(words).toHaveClass("truncate", "min-w-0");
    expect(within(tab).getByText("v4")).toHaveClass("shrink-0");
    expect(tab).toHaveClass("max-w-full");
  } finally {
    view.unmount();
  }
});

test("a tab press names the document the reader picked", async () => {
  const picked: string[] = [];
  const view = render(
    <DocumentTabs
      documents={[requestDocument(), VERIFICATION]}
      onPick={(artifactId) => picked.push(artifactId)}
      shown="artifact-1"
    />
  );
  try {
    await userEvent.setup().click(screen.getByRole("tab", { name: "verification.md v2" }));
    expect(picked).toEqual(["artifact-v"]);
  } finally {
    view.unmount();
  }
});

test("the arrow keys move the focus along the tabs, and only the shown tab takes the Tab key", async () => {
  const user = userEvent.setup();
  const picked: string[] = [];
  const view = render(
    <DocumentTabs
      documents={[requestDocument(), VERIFICATION]}
      onPick={(artifactId) => picked.push(artifactId)}
      shown="artifact-1"
    />
  );
  try {
    const [spec, verification] = tabs();
    expect(spec?.getAttribute("tabindex")).toBe("0");
    expect(verification?.getAttribute("tabindex")).toBe("-1");

    act(() => spec?.focus());
    await user.keyboard("{ArrowRight}");
    expect(verification).toHaveFocus();
    expect(picked).toEqual([]);

    await user.keyboard("{Enter}");
    expect(picked).toEqual(["artifact-v"]);

    await user.keyboard("{ArrowLeft}");
    expect(spec).toHaveFocus();
  } finally {
    view.unmount();
  }
});

test("a request over one document draws no tab row", () => {
  const view = render(
    <DocumentTabs documents={[requestDocument()]} onPick={() => {}} shown="artifact-1" />
  );
  try {
    expect(screen.queryByRole("tablist")).toBeNull();
    expect(screen.queryByRole("tab")).toBeNull();
  } finally {
    view.unmount();
  }
});

test("the version picker lists every version of the document and names the one shown", () => {
  const view = render(
    <VersionControl onPick={() => {}} shown={4} versions={[version(4), version(3), version(2)]} />
  );
  try {
    const picker = screen.getByRole("combobox", { name: "Version 4" });
    expect(picker).toHaveAttribute("data-approval-version", "");
    expect(
      within(picker)
        .getAllByRole("option")
        .map((option) => option.textContent)
    ).toEqual(["Version 4", "Version 3", "Version 2"]);
    expect((picker as HTMLSelectElement).value).toBe("4");
  } finally {
    view.unmount();
  }
});

test("picking an older version names its number", async () => {
  const picked: number[] = [];
  const view = render(
    <VersionControl
      onPick={(number) => picked.push(number)}
      shown={4}
      versions={[version(4), version(3)]}
    />
  );
  try {
    await userEvent.setup().selectOptions(screen.getByRole("combobox", { name: "Version 4" }), "3");
    expect(picked).toEqual([3]);
  } finally {
    view.unmount();
  }
});

test("a document with no version draws no picker", () => {
  const view = render(<VersionControl onPick={() => {}} shown={1} versions={[]} />);
  try {
    expect(screen.queryByRole("combobox")).toBeNull();
  } finally {
    view.unmount();
  }
});

test("a document with one version draws its picker", () => {
  const view = render(<VersionControl onPick={() => {}} shown={4} versions={[version(4)]} />);
  try {
    const picker = screen.getByRole("combobox", { name: "Version 4" });
    expect(
      within(picker)
        .getAllByRole("option")
        .map((option) => option.textContent)
    ).toEqual(["Version 4"]);
  } finally {
    view.unmount();
  }
});

test("a picker held until its versions are read shows the version alone and cannot be opened", () => {
  const picked: number[] = [];
  const view = render(
    <VersionControl held onPick={(number) => picked.push(number)} shown={4} versions={[]} />
  );
  try {
    const picker = screen.getByRole("combobox", { name: "Version 4" });
    expect(picker).toBeDisabled();
    expect(picker).toHaveAttribute("data-approval-version", "held");
    expect(
      within(picker)
        .getAllByRole("option")
        .map((option) => option.textContent)
    ).toEqual(["Version 4"]);
    view.rerender(
      <VersionControl
        onPick={(number) => picked.push(number)}
        shown={4}
        versions={[version(4), version(3)]}
      />
    );
    expect(screen.getByRole("combobox", { name: "Version 4" })).toBe(picker);
    expect(picker).toBeEnabled();
    expect(picked).toEqual([]);
  } finally {
    view.unmount();
  }
});
