import { beforeAll, expect, mock, test } from "bun:test";
import { QueryClientProvider } from "@tanstack/react-query";
import { render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { createQueryClient } from "../../../__tests__/proof-document";
import { warmMarkdownRenderer } from "../../refs/markdown-engine";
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
