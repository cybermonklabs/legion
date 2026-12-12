import { expect, test } from "bun:test";
import { act, render, waitFor } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

import { loadedEngine } from "../refs/engine-state";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { node } from "./decisions-filter/decisions-fixtures";
import { IssueThreeThings } from "./IssueThreeThings";
import { lineNamesOf } from "./projection-fixture";

test("the mounted summary rereads a drawn opener on the real engine-load notification", async () => {
  expect(loadedEngine()).toBeUndefined();
  const text = ":::note\nThe summary explains the change.";
  const summary = node({
    id: "spec#b-summary",
    type: "callout",
    text,
    tree: {
      type: "doc",
      content: [
        { type: "paragraph", content: [{ type: "text", text: ":::note" }] },
        {
          type: "paragraph",
          content: [{ type: "text", text: "The summary explains the change." }],
        },
      ],
    },
  });
  const view = render(
    <MemoryRouter>
      <IssueThreeThings
        counts={undefined}
        issueKey="CORE-1"
        lineNames={lineNamesOf("CORE-1")}
        look="contents"
        summary={summary}
      />
    </MemoryRouter>
  );
  try {
    expect(view.container.textContent).toContain(":::note");
    await act(async () => {
      await warmMarkdownRenderer();
    });
    await waitFor(() => expect(view.container.textContent).not.toContain(":::"));
    expect(view.container.textContent).toContain("The summary explains the change.");
  } finally {
    view.unmount();
  }
});
