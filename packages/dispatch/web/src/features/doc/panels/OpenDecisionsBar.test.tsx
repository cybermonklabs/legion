import { beforeAll, expect, mock, test } from "bun:test";
import { QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http } from "msw";

import { answerRequests } from "../../../__tests__/network";
import { createQueryClient } from "../../../__tests__/proof-document";
import type { IssueReferenceSummary } from "../../../api/types";
import { NoTooltips } from "../../issue-page/NoTooltips";
import { warmMarkdownRenderer } from "../../refs/markdown-engine";
import { issueSummaryQuery } from "../../refs/reference-target";
import { textSourceOf } from "../../refs/text-references";
import { OpenDecisionsBar } from "./OpenDecisionsBar";

const first = { block_id: "ship_it", question: "**Ship** now?", question_tree: undefined };
const second = {
  block_id: "announce",
  question: "Announce the release?",
  question_tree: undefined,
};

beforeAll(async () => {
  await warmMarkdownRenderer();
});

function renderBar(decisions: readonly (typeof first)[], onFocusBlock = mock()) {
  render(
    <QueryClientProvider client={createQueryClient()}>
      <OpenDecisionsBar
        decisions={decisions}
        onFocusBlock={onFocusBlock}
        source={textSourceOf("artifact", "artifact-1", "CORE-1")}
      />
    </QueryClientProvider>
  );
  return within(screen.getByRole("navigation", { name: "Open decisions" }));
}

test("N8: one decision shows its plain question and no Next button", async () => {
  const bar = renderBar([first]);

  expect(bar.getByText("1 open decision")).toBeVisible();
  expect(await bar.findByRole("link", { name: "Ship now?" })).toBeVisible();
  expect(bar.getByRole("link", { name: "Ship now?" })).toHaveAttribute("title", "Ship now?");
  expect(bar.queryByRole("button", { name: "Next open decision" })).not.toBeInTheDocument();
});

test("N9: Next walks the open decisions and wraps to the first", async () => {
  const user = userEvent.setup();
  const bar = renderBar([first, second]);

  expect(bar.getByText("2 open decisions")).toBeVisible();
  expect(await bar.findByRole("link", { name: "Ship now?" })).toBeVisible();
  const next = bar.getByRole("button", { name: "Next open decision" });
  await user.click(next);
  expect(await bar.findByRole("link", { name: "Announce the release?" })).toBeVisible();
  await user.click(next);
  expect(await bar.findByRole("link", { name: "Ship now?" })).toBeVisible();
});

test("N10: the question link sets the encoded block fragment and focuses that block", async () => {
  const user = userEvent.setup();
  const onFocusBlock = mock();
  const bar = renderBar([first], onFocusBlock);
  const originalUrl = window.location.href;
  try {
    const link = await bar.findByRole("link", { name: "Ship now?" });
    expect(link).toHaveAttribute("href", "#b-ship%5Fit");
    await user.click(link);
    expect(window.location.hash).toBe("#b-ship%5Fit");
    expect(onFocusBlock.mock.calls).toEqual([["ship_it"]]);
  } finally {
    window.history.replaceState(null, "", originalUrl);
  }
});

test("inside NoTooltips an open question keeps its full plain words without a title", async () => {
  const words = "More context. ".repeat(20).trim();
  const question = `**Keep** ordinary words and CORE-123 together? ${words}`;
  // The key is a reference as well, which the line reads as its issue's summary: an issue that
  // exists, which plain words still name by its key alone.
  answerRequests(
    http.get("/api/v1/issues/CORE-123/summary", () =>
      Response.json({
        documents: [],
        key: "CORE-123",
        project: "CORE",
        status: "in_progress",
        title: "Hold the words together",
      } satisfies IssueReferenceSummary)
    )
  );
  const client = createQueryClient();
  render(
    <QueryClientProvider client={client}>
      <NoTooltips>
        <OpenDecisionsBar
          decisions={[{ ...first, question }]}
          onFocusBlock={() => {}}
          source={undefined}
        />
      </NoTooltips>
    </QueryClientProvider>
  );
  // The summary lands inside the row, so the link is read with its reference answered and no
  // read is left to land after the row.
  await waitFor(() =>
    expect(client.getQueryState(issueSummaryQuery("CORE-123").queryKey)?.status).toBe("success")
  );
  const link = await screen.findByRole("link", {
    name: /^Keep ordinary words and CORE-123 together\? More context\./,
  });
  expect(link).not.toHaveAttribute("title");
  expect(link).toHaveAttribute("data-open-decision-link");
  expect(link.textContent).toContain(words);
  expect(link).toHaveAttribute("href", "#b-ship%5Fit");
});
