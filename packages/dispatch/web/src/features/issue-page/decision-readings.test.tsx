import { afterEach, beforeAll, expect, spyOn, test } from "bun:test";
import type { DecisionEntry, IssueDecisions } from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, screen, waitFor, within } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { displayTree } from "../../__tests__/display-trees";
import { api } from "../../api/client";
import { decision, KEY } from "../decision-card/decision-fixture";
import { DecisionsPanel } from "../issue/DecisionsPanel";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import type { DecisionReadingRead } from "./DecisionReadings";
import { DecisionsPartsPanel } from "./DecisionsPartsPanel";
import {
  AGENT,
  askRef,
  coverageRead,
  entryOf,
  issueDetails,
  personDecision,
  SPEC_DOCUMENT,
} from "./issue-read-fixtures";

const ASK = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa";

const FIRST = "Reads the decision as a yes.\n\nAnd as urgent, since the deploy is on Monday.";

const SECOND = "Reads the table as the store of every notice.";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

afterEach(cleanup);

function readingOf(block: string, text: string, at: string): DecisionReadingRead {
  return {
    artifact_id: SPEC_DOCUMENT.id,
    authored_by: { id: AGENT.id, kind: "session" },
    block_id: block,
    created_at: at,
    node: { id: `${SPEC_DOCUMENT.ref_key}#${block}`, kind: "block" },
    state: "live",
    text,
    text_tree: displayTree(text),
  };
}

const ARCHITECT: DecisionEntry["decided_by"] = {
  id: AGENT.id,
  kind: "session",
  title: "Architect",
};

function agentDecision(
  readings: DecisionEntry["readings"],
  decider: DecisionEntry["decided_by"] = ARCHITECT
): DecisionEntry {
  return {
    ...entryOf(
      decision("store", {
        decided_by: decider,
        heading: "Store notices in a table",
        text: ":::decision{#store}\n## Store notices in a table\n\nA table keeps them queryable.\n:::\n",
        waiting_review: false,
      })
    ),
    readings,
  };
}

function answeredAsk(readings: DecisionEntry["readings"]): DecisionEntry {
  return {
    ...entryOf(personDecision(ASK, { ref: askRef(ASK), waiting_review: false })),
    answer: "Ship on Monday.",
    answered_at: "2026-11-10T12:00:00Z",
    answered_by: "alice",
    readings,
  };
}

function readOf(entries: readonly DecisionEntry[]): IssueDecisions {
  return { decisions: [], document: null, entries: [...entries], open_questions: [] };
}

interface Drawn {
  readonly client: QueryClient;
  readonly restore: () => void;
}

function drawn(entries: readonly DecisionEntry[]): Drawn {
  const spies = [
    spyOn(api, "getIssueDecisions").mockResolvedValue(readOf(entries)),
    spyOn(api, "listComments").mockResolvedValue([]),
  ];
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  client.setQueryData(["issue", KEY, "full"], issueDetails());
  client.setQueryData(["issue", KEY, "coverage"], coverageRead([]));
  render(
    <MemoryRouter future={{ v7_relativeSplatPath: true, v7_startTransition: true }}>
      <QueryClientProvider client={client}>
        <DecisionsPartsPanel issueKey={KEY}>
          {(parts) => (
            <DecisionsPanel
              artifacts={[SPEC_DOCUMENT]}
              isClosed={false}
              issueKey={KEY}
              parts={parts}
            />
          )}
        </DecisionsPartsPanel>
      </QueryClientProvider>
    </MemoryRouter>
  );
  return {
    client,
    restore: () => {
      for (const spy of spies) spy.mockRestore();
    },
  };
}

async function itemOf(heading: string): Promise<HTMLElement> {
  const link = await screen.findByRole("link", { name: heading });
  const item = link.closest("li[data-decision]");
  if (!(item instanceof HTMLElement)) throw new Error(`no decision item holds ${heading}`);
  return item;
}

test("an agent decision's readings stand under its card, each whole with its author and time, in the order given", async () => {
  const { restore } = drawn([
    agentDecision([
      readingOf("reading-9", FIRST, "2026-11-10T13:00:00Z"),
      readingOf("reading-1", SECOND, "2026-11-10T14:00:00Z"),
    ]),
  ]);
  try {
    const item = await itemOf("Store notices in a table");
    const card = item.querySelector("[data-decision-card]");
    const readings = [...item.querySelectorAll<HTMLElement>("[data-decision-reading]")];
    expect(readings).toHaveLength(2);
    expect(card?.compareDocumentPosition(readings[0] as Node)).toBe(
      Node.DOCUMENT_POSITION_FOLLOWING
    );
    expect(card?.contains(readings[0] as Node)).toBe(false);
    const [first, second] = readings as [HTMLElement, HTMLElement];
    expect(first.getAttribute("data-decision-reading")).toEndWith("#reading-9");
    expect(second.getAttribute("data-decision-reading")).toEndWith("#reading-1");
    expect(first.textContent).toContain("Reads the decision as a yes.");
    expect(first.textContent).toContain("And as urgent, since the deploy is on Monday.");
    expect(second.textContent).toContain(SECOND);
    expect(within(first).getByText("Architect")).toBeTruthy();
    expect(within(second).getByText("Architect")).toBeTruthy();
    expect(first.querySelector("time")?.getAttribute("datetime")).toBe("2026-11-10T13:00:00Z");
    expect(second.querySelector("time")?.getAttribute("datetime")).toBe("2026-11-10T14:00:00Z");
    expect(within(item).queryByRole("button", { name: /more|less|show|fold/i })).toBeNull();
  } finally {
    restore();
  }
});

test("an answered ask draws none of its readings", async () => {
  const { restore } = drawn([
    answeredAsk([readingOf("reading-3", "Reads the answer as a yes.", "2026-11-10T13:00:00Z")]),
  ]);
  try {
    const item = await itemOf(`Question ${ASK}?`);
    await waitFor(() => expect(item.querySelector("[data-decision-card]")).not.toBeNull());
    expect(item.querySelector("[data-decision-reading]")).toBeNull();
    expect(item.textContent).not.toContain("Reads the answer as a yes.");
  } finally {
    restore();
  }
});

test("a decision block a person decided draws none of its readings", async () => {
  const { restore } = drawn([
    agentDecision(
      [readingOf("reading-4", "Reads it as the person's call.", "2026-11-10T13:00:00Z")],
      {
        id: "alice",
        kind: "person",
      }
    ),
  ]);
  try {
    const item = await itemOf("Store notices in a table");
    expect(item.querySelector("[data-decision-reading]")).toBeNull();
    expect(item.textContent).not.toContain("Reads it as the person's call.");
  } finally {
    restore();
  }
});

test("a decision with no reading draws its card alone, as before", async () => {
  for (const readings of [null, []] as const) {
    const { restore } = drawn([agentDecision(readings === null ? null : [...readings])]);
    try {
      const item = await itemOf("Store notices in a table");
      expect(item.children).toHaveLength(1);
      expect(item.firstElementChild?.querySelector("[data-decision-card]")).not.toBeNull();
      expect(item.querySelector("[data-decision-readings]")).toBeNull();
    } finally {
      restore();
      cleanup();
    }
  }
});

test("the card stays in place when its first reading arrives and when its last one goes", async () => {
  const { client, restore } = drawn([agentDecision([])]);
  try {
    const item = await itemOf("Store notices in a table");
    const card = item.querySelector("[data-decision-card]");
    expect(card).not.toBeNull();
    act(() =>
      client.setQueryData(
        ["decisions", KEY],
        readOf([agentDecision([readingOf("reading-5", SECOND, "2026-11-10T13:00:00Z")])])
      )
    );
    await waitFor(() => expect(item.querySelector("[data-decision-reading]")).not.toBeNull());
    expect(item.querySelector("[data-decision-card]")).toBe(card);
    act(() => client.setQueryData(["decisions", KEY], readOf([agentDecision([])])));
    await waitFor(() => expect(item.querySelector("[data-decision-reading]")).toBeNull());
    expect(item.querySelector("[data-decision-card]")).toBe(card);
  } finally {
    restore();
  }
});
