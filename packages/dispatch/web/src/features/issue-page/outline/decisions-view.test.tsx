import { afterEach, beforeAll, describe, expect, spyOn, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { QueryClient } from "@tanstack/react-query";
import { act, cleanup, render, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";

import { ApiError, api } from "../../../api/client";
import type { Ask, Decision } from "../../../api/types";
import { decision } from "../../decision-card/decision-fixture";
import { answeredAsk, installAskCardApiMocks, thread } from "../../inbox/ask-card-fixture";
import { warmMarkdownRenderer } from "../../refs/markdown-engine";
import { DecisionsFilterBody } from "../decisions-filter/DecisionsFilterBody";
import { issueDetails, issueTree } from "../decisions-filter/decisions-fixtures";
import {
  DECISIONS_PAGE_SIZE,
  decisionQuestion,
  decisionsWindow,
  projectDecisionsItems,
} from "../decisions-filter/decisions-items";
import { DECISIONS_PART_ORDER } from "../decisions-filter/decisions-parts";
import { NoTooltips } from "../NoTooltips";
import { publishedNames } from "../projection-fixture";
import { AppProviders } from "../slots/stage-fixtures";
import { NO_FAILED_READS } from "../tree-read-state";
import {
  type CanonicalTreeRead,
  decodeOutlineResponse,
  type OutlineNode,
  type OutlineSource,
  type OutlineTuple,
  projectOutline,
} from "./outline-source";

beforeAll(warmMarkdownRenderer);
installAskCardApiMocks();
const stubs: { mockRestore(): void }[] = [];
afterEach(() => {
  for (const stub of stubs.splice(0)) stub.mockRestore();
});
const ISSUE = "CORE-1";
const STATEMENT = `${ISSUE}/spec#s1`;
const AGENT = {
  kind: "session",
  id: "synthetic-writer",
  origin: { session_title: "Synthetic writer" },
} as const;

/** Controlled domain nodes exercise grouping and paging; HTTP decoder cases below use whole
 * captured real-server answers. No synthetic HTTP response substitutes for those captures. */
function node(id: string, supertag: string, extra: Partial<OutlineNode> = {}): OutlineNode {
  return {
    id,
    kind: "block",
    supertag,
    role: "query",
    parent: { kind: "issue", id: ISSUE },
    rank: null,
    author: [AGENT],
    state: "live",
    visibility: "project",
    made_at: "2026-11-10T12:00:00Z",
    attributes: {},
    text: `Whole words of ${id}.`,
    ...extra,
  };
}
function agent(
  id: string,
  changes: Partial<Decision> & { decided_by?: unknown } = {},
  extra: Partial<OutlineNode> = {}
): OutlineNode {
  const record = {
    ...decision(id),
    decided_by: { kind: "session", id: AGENT.id, title: "Synthetic writer" },
    uncertainty: "medium",
    uncertainty_reason: "Synthetic measurement may change.",
    ...changes,
  };
  return node(`${ISSUE}/spec#${id}`, "decision", {
    block_id: id,
    text: record.text,
    decision: record,
    document: { artifact_id: "artifact-spec", slug: "spec", position: 0 },
    ...extra,
  });
}
function question(id: string, extra: Partial<Ask> = {}, life = "live"): OutlineNode {
  const ask = answeredAsk({
    id,
    issue_key: ISSUE,
    author: { id: "carol", kind: "user" },
    answer: null,
    state: "open",
    question: `Question ${id}? Final uncut question sentence.`,
    waiting_on: "person",
    waiting_on_person: "alice",
    ...extra,
  });
  return node(id, "ask", {
    kind: "ask",
    author: [ask.author],
    state: life,
    text: ask.question,
    ask: {
      ...ask,
      answer_state: ask.state,
      answer: ask.answer?.text ?? null,
      selected: ask.answer?.selected ?? null,
      answered_by: ask.answer?.user,
      answered_at: ask.answer?.at,
    },
  });
}
function shaped(from: OutlineNode, to = STATEMENT): OutlineTuple {
  return { kind: "shaped", from: { kind: "block", id: from.id }, to: { kind: "block", id: to } };
}
function source(
  nodes: readonly OutlineNode[],
  tuples: readonly OutlineTuple[] = []
): OutlineSource {
  const page: CanonicalTreeRead = {
    issue: ISSUE,
    converted: false,
    view: "decisions",
    documents: {},
    nodes,
    document_nodes: [],
    tuples,
    cursor: null,
    remaining: null,
    comments_before: null,
  };
  return projectOutline([page], "decisions");
}
function capture(file: string, issue: string, view = "decisions"): OutlineSource {
  const http = readFileSync(join(import.meta.dir, "fixtures/tree-read/answers", file), "utf8");
  const separator = /\r?\n\r?\n/.exec(http);
  if (separator === null) throw new Error("Captured Decisions answer has no body.");
  const decoded = decodeOutlineResponse(
    JSON.parse(http.slice(separator.index + separator[0].length)),
    {
      issue,
      view: view as "decisions",
      retry: () => {},
    }
  );
  if (decoded.kind !== "loaded") throw new Error(decoded.message);
  return projectOutline([decoded.read], "decisions");
}
function required<T>(value: T | null | undefined): T {
  if (value == null) throw new Error("Required Decisions test input is absent.");
  return value;
}

async function draw(canonical: OutlineSource, reveal?: string) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  client.setQueryData(["issue", ISSUE, "subscribers"], []);
  const model = projectDecisionsItems(canonical, "alice");
  for (const entry of [
    ...model.parts.open_questions,
    ...model.parts.yours,
    ...model.parts.others,
  ]) {
    if (entry.kind !== "ask") continue;
    // The card reads the thread of the ask it draws: the shared record, else the adapted node.
    const ask = decisionQuestion(entry);
    client.setQueryData(["ask-thread", ask.id], thread(ask));
  }
  const getDecisions = spyOn(api, "getIssueDecisions").mockRejectedValue(
    new Error("unexpected legacy decisions read")
  );
  stubs.push(getDecisions);
  const root = issueTree([]);
  const view = render(
    <MemoryRouter>
      <AppProviders client={client}>
        <NoTooltips>
          <DecisionsFilterBody
            artifacts={new Map()}
            emptyLine="No decisions."
            holdsEscape
            isClosed={false}
            issue={issueDetails()}
            namesLine={NO_FAILED_READS}
            published={publishedNames(new Map())}
            reader="alice"
            reveal={reveal}
            root={root}
            view={root}
            source={canonical}
          />
        </NoTooltips>
      </AppProviders>
    </MemoryRouter>
  );
  await act(() => Promise.resolve());
  return { ...view, client, getDecisions };
}
function row(container: HTMLElement, id: string): HTMLElement {
  return required(container.querySelector<HTMLElement>(`[data-node-row][data-node-id="${id}"]`));
}

const statement = node(STATEMENT, "requirement", {
  block_id: "s1",
  text: "A whole shaped requirement.",
});

describe("Decisions canonical projection", () => {
  test("real captured question and person's block stay distinct, in their person's part, without the reading", () => {
    const canonical = capture("ru2-client/0029-decisions-0.http", "WIRE-1");
    const model = projectDecisionsItems(canonical, "alice");
    expect(model.parts.yours.map((entry) => entry.node.id)).toEqual([
      "03b8a656-94b3-4886-8efc-a84929df456c",
      "WIRE-1/spec#d1",
    ]);
    expect(model.parts.review).toEqual([]);
    expect(model.parts.agents).toEqual([]);
    expect(model.waiting).toEqual({ open_questions: 0, review: 0, total: 0 });
    for (const entry of model.parts.yours)
      expect(entry.sourceNode).toBe(canonical.nodes.get(entry.node.id));
    expect(
      Object.values(model.parts)
        .flat()
        .some((entry) => entry.node.id === "WIRE-1/spec#g1")
    ).toBe(false);
  });

  test("real captured Keep on an untied agent decision stays at the foot, not with the keeper", () => {
    const canonical = capture("legacy-supplement/0014-kept-0.http", "WIRE-1");
    const model = projectDecisionsItems(canonical, "alice");
    expect(model.parts.agents.map((entry) => entry.node.id)).toEqual(["WIRE-1/titled-md#t1"]);
    expect(model.parts.agents[0]?.keptBy).toEqual({ kind: "user", id: "alice" });
    expect(model.parts.agents[0]?.standing).toBe("kept");
    expect(model.parts.yours.map((entry) => entry.node.id)).toEqual(["WIRE-1/spec#d1"]);
  });

  test("a real captured restating decision has no entry or waiting count", () => {
    const canonical = capture("legacy-supplement/0018-restating-0.http", "WIRE-1");
    expect(canonical.restated.size).toBeGreaterThan(0);
    const model = projectDecisionsItems(canonical, "alice");
    const entries = Object.values(model.parts).flat();
    for (const id of canonical.restated.keys())
      expect(entries.some((entry) => entry.node.id === id)).toBe(false);
    expect(model.restated).toBe(canonical.restated);
  });

  test("every part pages twenty at a time with the exact loaded remainder", () => {
    const values = Array.from({ length: 43 }, (_, id) => id);
    expect(DECISIONS_PAGE_SIZE).toBe(20);
    expect(decisionsWindow(values)).toEqual({ entries: values.slice(0, 20), shown: 20, left: 23 });
    expect(decisionsWindow(values, 40)).toEqual({
      entries: values.slice(0, 40),
      shown: 40,
      left: 3,
    });
    expect(decisionsWindow(values, 60)).toEqual({ entries: values, shown: 43, left: 0 });
  });
});

describe("Decisions whole shared entries", () => {
  test("parts stay in root order, the others part is conditional, and the agents' foot starts unfolded", async () => {
    const review = agent("review");
    const own = agent("own", { decided_by: { kind: "person", id: "alice" } });
    const other = agent("other", { decided_by: { kind: "person", id: "bob" } });
    const foot = agent("foot", {
      kept: {
        artifact_id: "artifact-spec",
        block_id: "foot",
        changed_version: 1,
        kept_at: "2026-11-11T12:00:00Z",
        kept_by: "alice",
      },
      waiting_review: false,
    });
    const view = await draw(
      source([statement, question("open"), review, own, other, foot], [shaped(review)])
    );
    try {
      expect(
        [...view.container.querySelectorAll<HTMLElement>("[data-decisions-part]")].map(
          (part) => part.dataset.decisionsPart
        )
      ).toEqual(DECISIONS_PART_ORDER.filter((part) => part !== "named"));
      expect(view.getByRole("heading", { name: "Decided by others" })).toBeDefined();
      expect(
        row(view.container, foot.id)
          .closest("[data-decisions-part]")
          ?.getAttribute("data-decisions-part")
      ).toBe("agents");
      expect(row(view.container, foot.id).textContent).toContain("Kept by alice");
      expect(view.queryByRole("button", { name: /agent decisions/i })).toBeNull();
      expect(view.getDecisions).not.toHaveBeenCalled();
    } finally {
      cleanup();
    }
    const emptyOthers = await draw(source([statement, review, foot], [shaped(review)]));
    try {
      expect(emptyOthers.container.querySelector('[data-decisions-part="others"]')).toBeNull();
      expect(emptyOthers.queryByRole("heading", { name: "Decided by others" })).toBeNull();
    } finally {
      cleanup();
    }
  });

  test("each part reveals 20 more, says exactly how many remain, and focuses the first new entry", async () => {
    const review = Array.from({ length: 43 }, (_, index) => agent(`page-${index}`));
    const foot = Array.from({ length: 21 }, (_, index) => agent(`foot-${index}`));
    const view = await draw(
      source(
        [statement, ...review, ...foot],
        review.map((entry) => shaped(entry))
      )
    );
    try {
      const section = required(
        view.container.querySelector<HTMLElement>('[data-decisions-part="review"]')
      );
      const bottom = required(
        view.container.querySelector<HTMLElement>('[data-decisions-part="agents"]')
      );
      expect(section.querySelectorAll("[data-node-row]")).toHaveLength(20);
      expect(bottom.querySelectorAll("[data-node-row]")).toHaveLength(20);
      const user = userEvent.setup();
      await user.click(within(section).getByRole("button", { name: "Show the next 20 · 23 left" }));
      expect(section.querySelectorAll("[data-node-row]")).toHaveLength(40);
      expect(document.activeElement).toBe(row(section, required(review[20]).id));
      expect(bottom.querySelectorAll("[data-node-row]")).toHaveLength(20);
      await user.click(within(section).getByRole("button", { name: "Show the next 20 · 3 left" }));
      expect(section.querySelectorAll("[data-node-row]")).toHaveLength(43);
      expect(document.activeElement).toBe(row(section, required(review[40]).id));
      expect(within(section).queryByRole("button", { name: /Show the next/ })).toBeNull();
      await user.click(within(bottom).getByRole("button", { name: "Show the next 20 · 1 left" }));
      expect(bottom.querySelectorAll("[data-node-row]")).toHaveLength(21);
      expect(document.activeElement).toBe(row(bottom, required(foot[20]).id));
    } finally {
      cleanup();
    }
  });

  test("an address to a later entry draws its preceding pages and focuses that entry", async () => {
    const review = Array.from({ length: 43 }, (_, index) => agent(`address-${index}`));
    const target = required(review[42]);
    const view = await draw(
      source(
        [statement, ...review],
        review.map((entry) => shaped(entry))
      ),
      target.id
    );
    try {
      expect(view.container.querySelectorAll("[data-node-row]")).toHaveLength(43);
      expect(document.activeElement).toBe(row(view.container, target.id));
    } finally {
      cleanup();
    }
  });

  test("a person's replaced decision never waits and is a whole node row, not a DecisionCard", async () => {
    const person = agent("person", {
      decided_by: { kind: "person", id: "alice" },
      replaced: true,
      text: "First personal sentence.\n\nFinal personal words remain whole.",
      waiting_review: true,
    });
    const view = await draw(source([statement, person], [shaped(person)]));
    try {
      const target = row(view.container, person.id);
      expect(target.closest("[data-decisions-part]")?.getAttribute("data-decisions-part")).toBe(
        "yours"
      );
      expect(target.hasAttribute("data-waiting")).toBe(false);
      expect(target.textContent).toContain("Replaced");
      expect(target.textContent).toContain("Final personal words remain whole.");
      expect(target.textContent).toContain("alice");
      expect(target.textContent).not.toMatch(/Waiting for review|Kept by|Changed by/);
      expect(
        target.querySelector("[data-decision-card], [data-decision-level], [data-waiting-count]")
      ).toBeNull();
      expect(within(target).queryByRole("button", { name: /^(Keep|Change)$/ })).toBeNull();
    } finally {
      cleanup();
    }
  });

  test("an agent uses the neutral shared card with its actual author, level, reason and acts outside", async () => {
    const entry = agent("card");
    const view = await draw(source([statement, entry], [shaped(entry)]));
    try {
      const target = row(view.container, entry.id);
      const card = required(target.querySelector<HTMLElement>("[data-decision-card]"));
      expect(card.textContent).toContain("Synthetic writer");
      expect(card.querySelector("[data-decision-level]")?.textContent).toContain("medium");
      expect(card.textContent).toContain("Synthetic measurement may change.");
      expect(card.querySelector("[data-decision-bullet]")?.className).not.toContain(
        "bg-page-decision"
      );
      expect(
        within(target)
          .getByRole("button", { name: /^Keep$/ })
          .closest("[data-decision-card]")
      ).toBeNull();
      expect(
        within(target)
          .getByRole("button", { name: /^Change$/ })
          .closest("[data-decision-card]")
      ).toBeNull();
      expect(view.getDecisions).not.toHaveBeenCalled();
    } finally {
      cleanup();
    }
  });

  test("questions retain the whole shared AskBody and answer without a restated decision", async () => {
    const answer = "The person's first paragraph.\n\nThe person's final uncut paragraph.";
    const ask = question("answered", {
      state: "answered",
      answer: { at: "2026-11-11T12:00:00Z", user: "alice", selected: ["Ship"], text: answer },
    });
    const view = await draw(source([ask]));
    try {
      const target = row(view.container, ask.id);
      expect(target.querySelectorAll("[data-ask-body]")).toHaveLength(1);
      expect(target.querySelector("[data-node-author]")?.textContent).toBe("carol");
      expect(target.textContent).toContain("Final uncut question sentence.");
      expect(target.textContent).toContain("The person's final uncut paragraph.");
      expect(target.querySelector("[data-decision-card], [data-decision-level]")).toBeNull();
      expect(view.container.textContent?.split("The person's final uncut paragraph.")).toHaveLength(
        2
      );
      expect(target.querySelector('[style*="max-height"], .overflow-clip')).toBeNull();
    } finally {
      cleanup();
    }
  });

  test("overtaken entries stay in their live parts outside waiting counts, marks retain word and shape, and no review act or waiting colour remains", async () => {
    const live = agent("live");
    const overtaken = agent("overtaken", { waiting_review: false }, { state: "overtaken" });
    const proposed = agent("proposed", {}, { state: "proposed" });
    const ask = question("overtaken-ask", {}, "overtaken");
    const canonical = source(
      [statement, question("live-ask"), ask, live, overtaken, proposed],
      [shaped(live), shaped(overtaken), shaped(proposed)]
    );
    expect(projectDecisionsItems(canonical, "alice").waiting).toEqual({
      open_questions: 1,
      review: 2,
      total: 3,
    });
    const view = await draw(canonical);
    try {
      for (const [entry, part] of [
        [overtaken, "review"],
        [ask, "open_questions"],
      ] as const) {
        const target = row(view.container, entry.id);
        expect(target.closest("[data-decisions-part]")?.getAttribute("data-decisions-part")).toBe(
          part
        );
        expect(target.hasAttribute("data-waiting")).toBe(false);
        const mark = required(
          target.querySelector<HTMLElement>('[data-node-mark-place="state-line"]')
        );
        expect(mark.textContent).toContain("Overtaken");
        expect(mark.querySelector("svg")).not.toBeNull();
        expect(within(target).queryByRole("button", { name: /^(Keep|Change)$/ })).toBeNull();
        expect(target.querySelector("[data-node-status]")?.className).not.toContain(
          "text-page-decision"
        );
      }
      expect(row(view.container, proposed.id).dataset.waiting).toBe("true");
      expect(
        view.container
          .querySelector('[data-decisions-part="review"] [data-decisions-count]')
          ?.textContent?.trim()
      ).toBe("2");
      expect(
        view.container
          .querySelector('[data-decisions-part="open_questions"] [data-decisions-count]')
          ?.textContent?.trim()
      ).toBe("1");
    } finally {
      cleanup();
    }
  });

  test("Keep is absent without the read's text sum while Change remains available", async () => {
    const entry = agent("no-sum", { text_sha256: "" });
    delete (entry.decision as Record<string, unknown>).text_sha256;
    const view = await draw(source([statement, entry], [shaped(entry)]));
    try {
      const target = row(view.container, entry.id);
      expect(within(target).queryByRole("button", { name: /^Keep$/ })).toBeNull();
      expect(within(target).getByRole("button", { name: /^Change$/ })).toBeDefined();
    } finally {
      cleanup();
    }
  });

  test("409 DECISION_CHANGED sends the shown sum and retains the waiting part with the refusal", async () => {
    const entry = agent("changed", { text_sha256: "shown-sum" });
    const keep = spyOn(api, "keepDecision").mockRejectedValue(
      new ApiError(409, {
        code: "DECISION_CHANGED",
        error: "The decision changed since you read it.",
      })
    );
    stubs.push(keep);
    const view = await draw(source([statement, entry], [shaped(entry)]));
    try {
      const target = row(view.container, entry.id);
      await userEvent.setup().click(within(target).getByRole("button", { name: /^Keep$/ }));
      await waitFor(() =>
        expect(within(target).getByRole("alert").textContent).toContain("changed since you read it")
      );
      expect(keep.mock.calls[0]?.slice(0, 3)).toEqual(["artifact-spec", "changed", "shown-sum"]);
      expect(target.closest("[data-decisions-part]")?.getAttribute("data-decisions-part")).toBe(
        "review"
      );
      expect(target.dataset.waiting).toBe("true");
    } finally {
      cleanup();
    }
  });
});

test("a canonical anchored Change selects its author's part after a fresh read, without copying its words into the decision", async () => {
  const entry = agent("change");
  const draft = "The Change's words belong only in the margin.";
  const comment = node("change-comment", "comment", {
    kind: "comment",
    author: [{ kind: "user", id: "alice" }],
    text: draft,
    made_at: "2026-11-11T12:00:00Z",
  });
  const ties: OutlineTuple[] = [
    shaped(entry),
    {
      kind: "anchored_to",
      from: { kind: "comment", id: comment.id },
      to: { kind: "block", id: entry.id },
    },
  ];
  for (let read = 0; read < 2; read += 1) {
    const canonical = source([statement, entry, comment], ties);
    const model = projectDecisionsItems(canonical, "alice");
    expect(model.parts.review).toHaveLength(0);
    expect(model.parts.yours[0]?.node.id).toBe(entry.id);
    expect(model.parts.yours[0]).toMatchObject({
      standing: "change_requested",
      change: { id: comment.id, body: draft },
    });
    const view = await draw(canonical);
    try {
      const target = row(view.container, entry.id);
      expect(target.textContent).toContain("Changed by alice");
      expect(target.textContent).not.toContain(draft);
      expect(target.querySelector("[data-decision-change]")).toBeNull();
      expect(within(target).queryByRole("button", { name: /^(Keep|Change)$/ })).toBeNull();
    } finally {
      cleanup();
    }
  }
});
