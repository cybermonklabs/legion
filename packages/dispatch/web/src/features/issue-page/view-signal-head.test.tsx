import { expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, waitFor } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

import { api } from "../../api/client";
import type { ArtifactBlock, MyRepliesResponse } from "../../api/types";
import { pageDecisionText, pageFailedText } from "../../theme/classes";
import { pageQuietText } from "../../theme/shell-classes";
import { decision, KEY } from "../decision-card/decision-fixture";
import { DESKTOP_WIDTH, stubViewport } from "../margin/margin-fixture";
import { KeymapProvider } from "../shell/KeymapProvider";
import { replyRow } from "../threads/replies-fixture";
import {
  decisionsRead,
  issueDetails,
  shaped,
  specRef,
} from "./decisions-filter/decisions-fixtures";
import { presetPath } from "./issue-address";
import { TWO_THREADS } from "./outline-fixtures";
import { FILTER_SIGNAL_WORDS, type Preset } from "./page-words";
import type { Filter, PresetSignal } from "./presets";
import { ProvidersSlot } from "./slots/providers";
import { ViewRowSlot } from "./slots/view-row";
import { ViewSignalHead, ViewSignalsContext } from "./view-signal-head";

const SIGNALS: Readonly<Record<Filter, PresetSignal>> = {
  decisions: { count: 6, flag: { count: 3, word: "to_review" } },
  plan: { count: 5, unit: "steps" },
  spec: { count: 21 },
  verification: { count: 4, flag: { count: 1, word: "failing" } },
};

const THREADS_SIGNAL: PresetSignal = { count: 2, unit: "new_replies" };
// Each view whose signal has words beside its count (Verification, Decisions, Plan, Threads)
// draws those words in its own header above its content, and not on its control in the view
// row, from the same signals the view row reads, while Dashboard, Conversation, Documents and
// Spec draw none.
test("the open view's header draws the words its control does not draw", () => {
  const cases: readonly {
    readonly accent?: string;
    readonly flag?: string;
    readonly preset: Preset;
    readonly text: string;
  }[] = [
    {
      accent: pageFailedText,
      flag: "failing",
      preset: "verification",
      text: `1 ${FILTER_SIGNAL_WORDS.failing}`,
    },
    {
      accent: pageDecisionText,
      flag: "to_review",
      preset: "decisions",
      text: `3 ${FILTER_SIGNAL_WORDS.to_review}`,
    },
    {
      preset: "plan",
      text: `5 ${FILTER_SIGNAL_WORDS.steps}`,
    },
    {
      preset: "threads",
      text: `2 ${FILTER_SIGNAL_WORDS.new_replies}`,
    },
  ];

  for (const { accent, flag, preset, text } of cases) {
    const view = render(
      <ViewSignalsContext.Provider value={{ signals: SIGNALS, threads: THREADS_SIGNAL }}>
        <ViewSignalHead preset={preset} />
      </ViewSignalsContext.Provider>
    );
    try {
      const head = view.container.querySelector("[data-view-signal-head]");
      expect(head, `${preset} drew no header`).not.toBeNull();
      expect(head?.textContent?.replace(/\s+/gu, " ").trim(), `${preset}'s header words`).toBe(
        text
      );
      expect(
        (head?.className ?? "").split(/\s+/u).filter(Boolean),
        `${preset}'s header is not 12 px quiet text`
      ).toEqual(expect.arrayContaining(["text-xs", ...pageQuietText.split(/\s+/u)]));
      if (accent !== undefined && flag !== undefined) {
        const flagged = head?.querySelector(`[data-preset-flag="${flag}"]`) ?? null;
        expect(flagged, `${preset}'s header drew no ${flag} mark`).not.toBeNull();
        expect(
          (flagged?.className ?? "").split(/\s+/u).filter(Boolean),
          `${preset}'s header did not draw ${flag} in its colour`
        ).toEqual(expect.arrayContaining(accent.split(/\s+/u)));
      }
    } finally {
      view.unmount();
    }
  }

  // Views that hold no words in their signal draw nothing, even when other views' signals hold
  // them.
  for (const preset of ["dashboard", "conversation", "documents", "spec"] as const) {
    const view = render(
      <ViewSignalsContext.Provider value={{ signals: SIGNALS, threads: THREADS_SIGNAL }}>
        <ViewSignalHead preset={preset} />
      </ViewSignalsContext.Provider>
    );
    try {
      expect(
        view.container.querySelector("[data-view-signal-head]"),
        `${preset} drew a signal header`
      ).toBeNull();
    } finally {
      view.unmount();
    }
  }

  // Verification with no failing checks, Decisions with none to review, and Threads with no new
  // replies draw nothing.
  const quietSignals: Readonly<Record<Filter, PresetSignal>> = {
    decisions: { count: 6 },
    plan: { count: 5, unit: "steps" },
    spec: { count: 21 },
    verification: { count: 4 },
  };
  for (const preset of ["verification", "decisions", "threads"] as const) {
    const view = render(
      <ViewSignalsContext.Provider value={{ signals: quietSignals, threads: undefined }}>
        <ViewSignalHead preset={preset} />
      </ViewSignalsContext.Provider>
    );
    try {
      expect(
        view.container.querySelector("[data-view-signal-head]"),
        `${preset} drew a header with no words in its signal`
      ).toBeNull();
    } finally {
      view.unmount();
    }
  }
});

// The view row and the open view's header read the same signals from the one shared hook, with no
// second read: the row draws only counts, and the header draws the words.
test("the view row and the open view's header share one source with no second read", async () => {
  const restoreMatchMedia = stubViewport(DESKTOP_WIDTH);
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  const issue = issueDetails();
  const route = { key: issue.key, kind: "decisions" } as const;
  const repliesBody: MyRepliesResponse = {
    as_of: "2026-10-12T00:00:00Z",
    limit: 0,
    offset: 0,
    rows: [replyRow("r1", { root_author: { id: "bob", kind: "user" } })],
    total: 1,
  };
  const planTask: ArtifactBlock = {
    attributes: [],
    from: 0,
    id: "t1",
    references: { asks: 0, comments: 0 },
    to: 1,
    token: "t1",
    type: "plan_task",
  };
  const statementTarget = specRef("r1");
  const requirement: ArtifactBlock = { ...planTask, id: "r1", token: "r1", type: "requirement" };
  const spies = {
    asks: spyOn(api, "listIssueAsks").mockResolvedValue([] as never),
    blocks: spyOn(api, "getArtifactBlocks").mockImplementation(
      (id: string) =>
        Promise.resolve(id === "artifact-spec" ? [requirement, planTask] : []) as never
    ),
    comments: spyOn(api, "listComments").mockResolvedValue(TWO_THREADS as never),
    coverage: spyOn(api, "getIssueCoverage").mockResolvedValue({
      requirements: [
        { block_id: "r1", checks: [], ref: statementTarget, text: "The page draws r1." },
      ],
    } as never),
    decisions: spyOn(api, "getIssueDecisions").mockResolvedValue(
      decisionsRead([
        decision("d1", {
          links: [shaped(statementTarget)],
          waiting_review: true,
        }),
      ]) as never
    ),
    messages: spyOn(api, "listIssueMessages").mockResolvedValue([] as never),
    names: spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never),
    replies: spyOn(api, "listMyReplies").mockResolvedValue(repliesBody),
    results: spyOn(api, "getIssueResults").mockResolvedValue({ checks: [] } as never),
    who: spyOn(api, "whoAmI").mockResolvedValue({ kind: "user", login: "alice" } as never),
  };
  const view = render(
    <MemoryRouter initialEntries={[presetPath(KEY, "decisions")]}>
      <QueryClientProvider client={client}>
        <KeymapProvider>
          <ProvidersSlot issue={issue} route={route}>
            <ViewRowSlot issue={issue} route={route} />
            <ViewSignalHead preset="decisions" />
            <ViewSignalHead preset="plan" />
            <ViewSignalHead preset="threads" />
          </ProvidersSlot>
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    await waitFor(() =>
      expect(
        view.container.querySelector('[data-view-signal-head="decisions"]')?.textContent?.trim()
      ).toBe(`1 ${FILTER_SIGNAL_WORDS.to_review}`)
    );
    expect(
      view.container.querySelector('[data-view-signal-head="plan"]')?.textContent?.trim()
    ).toBe(`1 ${FILTER_SIGNAL_WORDS.steps}`);
    expect(
      view.container.querySelector('[data-view-signal-head="threads"]')?.textContent?.trim()
    ).toBe(`1 ${FILTER_SIGNAL_WORDS.new_replies}`);
    for (const word of Object.values(FILTER_SIGNAL_WORDS)) {
      expect(view.getByRole("toolbar").textContent).not.toContain(word);
    }
    expect(spies.decisions).toHaveBeenCalledTimes(1);
    expect(spies.replies).toHaveBeenCalledTimes(1);
  } finally {
    view.unmount();
    restoreMatchMedia();
    for (const spy of Object.values(spies)) spy.mockRestore();
  }
});
