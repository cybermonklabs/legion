import { afterEach, beforeAll, beforeEach, expect, jest, type Mock, test } from "bun:test";
import { act, screen } from "@testing-library/react";

import { realClock } from "../../../__tests__/fake-clock";
import { api } from "../../../api/client";
import { warmMarkdownRenderer } from "../../refs/markdown-engine";
import { recordRecent } from "../../search/recents";
import { searchAnswer } from "../../search/search-fixture";
import { panelState, resetPanel } from "../panel/panel-store";
import {
  ASKED,
  ASKER,
  astrolabe,
  type Bar,
  box,
  DO_ROW,
  flush,
  openBar,
  typeWords,
  writes,
} from "./plan-bar-fixture";
import { resetKeptRun } from "./run-store";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

beforeEach(() => {
  jest.useFakeTimers();
});

afterEach(() => {
  realClock();
  resetKeptRun();
  resetPanel();
  window.localStorage.clear();
});

const ASK_ROW = "search-option-ask";

function started(bar: Bar): readonly unknown[] {
  return writes(bar, "POST", "/api/v2/going-runs");
}

function handedOn(): { readonly line: string | undefined; readonly words: string } | undefined {
  const taking = panelState().taking;
  return taking?.kind === "ask" ? { line: taking.line, words: taking.words } : undefined;
}

function heldCapability(): { readonly fail: () => void; readonly gate: Promise<void> } & {
  readonly answer: () => void;
} {
  const held = Promise.withResolvers<void>();
  return {
    answer: () => held.resolve(),
    fail: () => held.reject(new Error("the capability read failed")),
    gate: held.promise,
  };
}

async function settle(run: () => void): Promise<void> {
  await act(async () => run());
  await flush();
}

test("Enter pressed while nothing is on screen is kept, and acts on the row that shows first: the Ask not yet decided, which the run settles", async () => {
  const capability = heldCapability();
  const bar = openBar({ asks: true, capabilityAfter: capability.gate });
  try {
    await typeWords(bar, ASKED);
    await bar.user.keyboard("{Enter}");
    await flush();
    expect(handedOn()).toBeUndefined();
    expect(bar.onClose).not.toHaveBeenCalled();
    await settle(capability.answer);
    expect(handedOn()).toEqual({ line: "ask", words: ASKED });
    expect(started(bar)).toEqual([]);
  } finally {
    capability.answer();
    bar.restore();
  }
});

test("Enter pressed twice before Dispatch answers hands the words on once", async () => {
  const capability = heldCapability();
  const bar = openBar({ asks: true, capabilityAfter: capability.gate });
  try {
    await typeWords(bar, ASKED);
    await bar.user.keyboard("{Enter}{Enter}");
    await flush();
    await settle(capability.answer);
    expect(handedOn()).toEqual({ line: "ask", words: ASKED });
    expect(bar.onClose).toHaveBeenCalledTimes(1);
  } finally {
    capability.answer();
    bar.restore();
  }
});

test("a kept Enter is dropped when the person types again, even back to the same words", async () => {
  const capability = heldCapability();
  const bar = openBar({ capabilityAfter: capability.gate });
  try {
    await typeWords(bar, ASKED);
    await bar.user.keyboard("{Enter}");
    await bar.user.type(box(), "!{Backspace}");
    await settle(capability.answer);
    expect(started(bar)).toEqual([]);
    expect(box().value).toBe(ASKED);
  } finally {
    capability.answer();
    bar.restore();
  }
});

test("a kept Enter is dropped by an arrow key", async () => {
  const capability = heldCapability();
  const bar = openBar({ asks: true, capabilityAfter: capability.gate });
  try {
    await typeWords(bar, ASKED);
    await flush();
    await bar.user.keyboard("{Enter}{ArrowDown}");
    await settle(capability.answer);
    expect(handedOn()).toBeUndefined();
    expect(bar.onClose).not.toHaveBeenCalled();
  } finally {
    capability.answer();
    bar.restore();
  }
});

test("a kept Enter is dropped by Escape", async () => {
  const capability = heldCapability();
  const bar = openBar({ capabilityAfter: capability.gate });
  try {
    await typeWords(bar, ASKED);
    await bar.user.keyboard("{Enter}{Escape}");
    await settle(capability.answer);
    expect(started(bar)).toEqual([]);
  } finally {
    capability.answer();
    bar.restore();
  }
});

test("Enter on the hit of a plain search opens it while Dispatch has not said what the bar can do", async () => {
  const capability = heldCapability();
  const bar = openBar({ capabilityAfter: capability.gate, hits: [astrolabe] });
  try {
    await typeWords(bar, "astrolabe history");
    await flush();
    await bar.user.keyboard("{Enter}");
    await flush();
    expect(bar.onClose).toHaveBeenCalled();
    expect(started(bar)).toEqual([]);
  } finally {
    capability.answer();
    bar.restore();
  }
});

test("Enter on a hit picked with the arrows opens it at once, also when the words look like a request", async () => {
  const capability = heldCapability();
  const bar = openBar({ capabilityAfter: capability.gate, hits: [astrolabe] });
  try {
    await typeWords(bar, "list builds");
    await flush();
    await bar.user.keyboard("{ArrowDown}{ArrowUp}");
    await flush();
    expect(box().getAttribute("aria-activedescendant")).toBe("search-option-issue-DEMO-3");
    await bar.user.keyboard("{Enter}");
    await flush();
    expect(bar.onClose).toHaveBeenCalled();
    expect(started(bar)).toEqual([]);
  } finally {
    capability.answer();
    bar.restore();
  }
});

test("a kept Enter in a bar that cannot change things opens the highlighted hit", async () => {
  const capability = heldCapability();
  const bar = openBar({ canChange: false, capabilityAfter: capability.gate, hits: [astrolabe] });
  try {
    await typeWords(bar, ASKED);
    await flush();
    await bar.user.keyboard("{Enter}");
    await settle(capability.answer);
    expect(started(bar)).toEqual([]);
    expect(bar.onClose).toHaveBeenCalled();
  } finally {
    capability.answer();
    bar.restore();
  }
});

test("a question whose Ask row comes after its hits is the row Enter asks", async () => {
  const capability = heldCapability();
  const bar = openBar({ asks: true, capabilityAfter: capability.gate, hits: [astrolabe] });
  try {
    await bar.user.click(box());
    await bar.user.paste("what is left of the astrolabe history");
    await flush();
    expect(box()).toHaveAttribute("aria-activedescendant", "search-option-issue-DEMO-3");
    await settle(capability.answer);
    expect(box()).toHaveAttribute("aria-activedescendant", ASK_ROW);
    await bar.user.keyboard("{Enter}");
    await flush();
    expect(started(bar)).toEqual([]);
    expect(panelState().taking).toMatchObject({
      kind: "ask",
      line: "ask",
      words: "what is left of the astrolabe history",
    });
  } finally {
    capability.answer();
    resetPanel();
    bar.restore();
  }
});

test("change words that find no hit get the Do row as the active row when it comes after the search", async () => {
  const capability = heldCapability();
  const bar = openBar({ capabilityAfter: capability.gate });
  try {
    await typeWords(bar, "set DEMO-999 to P1");
    await flush();
    await settle(capability.answer);
    expect(box()).toHaveAttribute("aria-activedescendant", DO_ROW);
    await bar.user.keyboard("{Enter}");
    await flush();
    expect(started(bar)).toEqual([expect.objectContaining({ words: "set DEMO-999 to P1" })]);
  } finally {
    capability.answer();
    bar.restore();
  }
});

test("an unknown key alone makes the Do row the active row, and Enter plans it", async () => {
  const bar = openBar();
  try {
    await typeWords(bar, "DEMO-999");
    await flush();
    expect(screen.getAllByRole("option")[0]?.id).toBe(DO_ROW);
    expect(box()).toHaveAttribute("aria-activedescendant", DO_ROW);
    await bar.user.keyboard("{Enter}");
    await flush();
    expect(started(bar)).toEqual([expect.objectContaining({ words: "DEMO-999" })]);
  } finally {
    bar.restore();
  }
});

test("a click on a row drops a kept Enter", async () => {
  const capability = heldCapability();
  const bar = openBar({ capabilityAfter: capability.gate, hits: [astrolabe] });
  try {
    await typeWords(bar, ASKED);
    await flush();
    await bar.user.keyboard("{Enter}");
    await bar.user.click(screen.getByRole("option", { name: /Astrolabe history/u }));
    await flush();
    await settle(capability.answer);
    expect(started(bar)).toEqual([]);
  } finally {
    capability.answer();
    bar.restore();
  }
});

test("Enter on a recent page with an empty box opens it at once while Dispatch has not answered", async () => {
  recordRecent(ASKER, { label: "DEMO-3 Astrolabe history", path: "/issues/DEMO-3" });
  const capability = heldCapability();
  const bar = openBar({ capabilityAfter: capability.gate });
  try {
    await bar.user.click(box());
    await bar.user.keyboard("{Enter}");
    await flush();
    expect(bar.onClose).toHaveBeenCalled();
  } finally {
    capability.answer();
    bar.restore();
  }
});

test("a kept Enter with no row when Dispatch answers waits for the search, and opens the hit that is then the first row", async () => {
  const capability = heldCapability();
  const searched = Promise.withResolvers<void>();
  const bar = openBar({ canChange: false, capabilityAfter: capability.gate });
  (api.search as unknown as Mock<typeof api.search>).mockImplementation(async () => {
    await searched.promise;
    return searchAnswer([astrolabe]);
  });
  try {
    await typeWords(bar, ASKED);
    await bar.user.keyboard("{Enter}");
    await settle(capability.answer);
    await settle(() => searched.resolve());
    expect(bar.onClose).toHaveBeenCalled();
  } finally {
    capability.answer();
    searched.resolve();
    bar.restore();
  }
});

test("Enter pressed while only the search is out opens nothing, also once the hit comes", async () => {
  const searched = Promise.withResolvers<void>();
  const bar = openBar({ canChange: false });
  (api.search as unknown as Mock<typeof api.search>).mockImplementation(async () => {
    await searched.promise;
    return searchAnswer([astrolabe]);
  });
  try {
    await typeWords(bar, ASKED);
    await bar.user.keyboard("{Enter}");
    await flush();
    await settle(() => searched.resolve());
    expect(box()).toHaveAttribute("aria-activedescendant", "search-option-issue-DEMO-3");
    expect(bar.onClose).not.toHaveBeenCalled();
  } finally {
    searched.resolve();
    bar.restore();
  }
});
