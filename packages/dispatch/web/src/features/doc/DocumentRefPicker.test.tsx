import { afterEach, beforeAll, expect, spyOn } from "bun:test";
import type { EditorReferencePicker, ReferenceInsertion } from "@legion/proof-editor";
import { act, cleanup, screen, waitFor } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

import { renderWithQueries as render } from "../../__tests__/query-provider";
import {
  architectureTree,
  issueCollaborators,
  plannerAgent,
  searchResponse,
} from "../../__tests__/search-fixture";
import { api } from "../../api/client";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { refPickerFakeClockTest as test } from "../refs/ref-picker-fixture";
import { DocumentRefPicker } from "./DocumentRefPicker";
import type { EditorHandle } from "./editor";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

afterEach(cleanup);

function fakeEditor() {
  const seen: { picker: EditorReferencePicker | null; insertions: ReferenceInsertion[] } = {
    insertions: [],
    picker: null,
  };
  const editor = {
    insertReference(insertion: ReferenceInsertion) {
      seen.insertions.push(insertion);
      return true;
    },
    setReferencePicker(picker: EditorReferencePicker | null) {
      seen.picker = picker;
    },
  } as unknown as EditorHandle;
  return { editor, seen };
}

test("a party picked after a `](` typed in a document is its mention", async () => {
  const restore = [
    spyOn(api, "listAgents").mockResolvedValue([plannerAgent()]),
    spyOn(api, "listUsers").mockResolvedValue([]),
    spyOn(api, "getIssueCollaborators").mockResolvedValue(issueCollaborators()),
    spyOn(api, "getArchitecture").mockResolvedValue(architectureTree()),
    spyOn(api, "search").mockResolvedValue(searchResponse([])),
  ];
  const { editor, seen } = fakeEditor();
  try {
    render(
      <MemoryRouter>
        <DocumentRefPicker editor={editor} enabled issueKey="CORE-1" />
      </MemoryRouter>
    );
    await waitFor(() => expect(seen.picker).not.toBeNull());
    const text = "[the plan](@p";
    act(() => seen.picker?.onCaret({ bottom: 20, left: 0, text, top: 10 }));
    await screen.findByRole("option", { name: /^Planner\b/ });
    act(() => {
      expect(seen.picker?.pressKey("Enter")).toBe(true);
    });

    expect(seen.insertions).toEqual([
      {
        end: text.length,
        href: "dispatch://agent/planner-session",
        start: "[the plan](".length,
        text: "@Planner",
        trigger: "@",
      },
    ]);
  } finally {
    for (const spy of restore) spy.mockRestore();
  }
});
