import { afterEach, beforeAll, beforeEach, expect, jest, test } from "bun:test";
import { screen } from "@testing-library/react";

import { realClock } from "../../__tests__/fake-clock";
import { astrolabe, box, flush, openBar, runsStarted } from "../going/plan-card/plan-bar-fixture";
import { resetKeptRun } from "../going/plan-card/run-store";
import { warmMarkdownRenderer } from "../refs/markdown-engine";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

beforeEach(() => {
  jest.useFakeTimers();
});

afterEach(() => {
  realClock();
  resetKeptRun();
});

const QUESTION = "what is left of the astrolabe history";

test("until the server says it answers questions, a question draws no Ask row and Enter opens the first hit", async () => {
  const bar = openBar({ asks: true, canAnswer: false, hits: [astrolabe] });
  try {
    await bar.user.click(box());
    await bar.user.paste(QUESTION);
    await flush();
    expect(document.getElementById("search-option-ask")).toBeNull();
    expect(screen.queryByText(`Ask: ${QUESTION}`)).toBeNull();
    expect(box()).toHaveAttribute("aria-activedescendant", "search-option-issue-DEMO-3");
    await bar.user.keyboard("{Enter}");
    await flush();
    expect(runsStarted(bar)).toEqual([]);
    expect(bar.onClose).toHaveBeenCalled();
  } finally {
    bar.restore();
  }
});

test("once the server says it answers questions, the same question leads with Ask", async () => {
  const bar = openBar({ asks: true, canAnswer: true, hits: [astrolabe] });
  try {
    await bar.user.click(box());
    await bar.user.paste(QUESTION);
    await flush();
    expect(box()).toHaveAttribute("aria-activedescendant", "search-option-ask");
  } finally {
    bar.restore();
  }
});
