import { beforeAll, expect, test } from "bun:test";

import { renderWithQueries as render } from "../../__tests__/query-provider";
import type { AskOption } from "../../api/types";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { AskOptionList } from "./AskOptionList";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

test("an option label with backticks renders inline code with no wrapping <p> or literal backticks", async () => {
  const options: AskOption[] = [{ label: "Ship it `now`" }];
  const view = render(<AskOptionList options={options} selected={[]} />);

  try {
    const code = await view.findByText("now", { selector: "code" });
    expect(code).toBeTruthy();
    expect(code.closest("p")).toBeNull();
    expect(view.getByRole("listitem").textContent).toBe("Ship it now");
  } finally {
    view.unmount();
  }
});

test("a list-only option label flattens to inline text with no nested list item", async () => {
  const options: AskOption[] = [{ label: "- a" }];
  const view = render(<AskOptionList options={options} selected={[]} />);

  try {
    await view.findByText("a");
    const items = view.getAllByRole("listitem");
    expect(items).toHaveLength(1);
    expect(items[0]?.textContent).toBe("a");
  } finally {
    view.unmount();
  }
});

test("keeps the before and after text with the option that was chosen", async () => {
  const change = {
    label: "Move the window",
    exact_edit: {
      replacements: [{ block_id: "r-window", before: "Run at `dawn`.", after: "Run at `dusk`." }],
      base: [
        { artifact_id: "spec-doc", version: 2, content_sha256: "a".repeat(64) },
        { artifact_id: "checks-doc", version: 5, content_sha256: "c".repeat(64) },
      ],
      result: [
        { artifact_id: "spec-doc", version: 3, content_sha256: "b".repeat(64) },
        { artifact_id: "checks-doc", version: 5, content_sha256: "c".repeat(64) },
      ],
      affected_requirements: [
        { artifact_id: "spec-doc", block_id: "r-window", text: "Run at `dawn`." },
      ],
      affected_checks: [
        { artifact_id: "spec-doc", block_id: "c-window", text: "Set the window." },
        { artifact_id: "checks-doc", block_id: "c-window", text: "Wait for the window." },
      ],
    },
  };
  const view = render(
    <AskOptionList
      options={[change, { label: "Keep the window" }]}
      selected={["Move the window"]}
    />
  );
  try {
    const [chosen, unchanged] = view.getAllByRole("listitem");
    expect(chosen?.textContent).toContain("Approved base: spec-doc@v2, checks-doc@v5");
    expect(chosen?.textContent).toContain("Result: spec-doc@v3, checks-doc@v5");
    expect(unchanged?.textContent).not.toContain("spec-doc@v3");
    expect(chosen?.textContent).toContain("Run at `dawn`.");
    expect(chosen?.textContent).toContain("Run at `dusk`.");
    expect(chosen?.textContent).toContain("Requirement spec-doc#r-window");
    expect(chosen?.textContent).toContain("Check spec-doc#c-window");
    expect(chosen?.textContent).toContain("Set the window.");
    expect(chosen?.textContent).toContain("Check checks-doc#c-window");
    expect(chosen?.textContent).toContain("Wait for the window.");
    expect(unchanged?.textContent).not.toContain("Run at `dusk`.");
  } finally {
    view.unmount();
  }
});
