import { afterEach, beforeAll, expect, spyOn, test } from "bun:test";
import type { DecisionEntry, IssueDecisions } from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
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

function readingOf(
  block: string,
  text: string,
  at: string,
  author: DecisionReadingRead["authored_by"] = { id: AGENT.id, kind: "session" }
): DecisionReadingRead {
  return {
    artifact_id: SPEC_DOCUMENT.id,
    authored_by: author,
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

const STATEMENT = coverageRead(["r1"]);

function shapedByStatement(): DecisionEntry["shaped"] {
  const ref = STATEMENT.requirements?.[0]?.ref ?? "";
  return [
    {
      changed_since_tie: false,
      created_at: "2026-11-05T00:00:00Z",
      created_version: 1,
      from_block: "store",
      stale: false,
      to: {
        block_id: "r1",
        changed_at: null,
        changed_by: null,
        id: SPEC_DOCUMENT.id,
        kind: "block",
        made_at: null,
        made_by: null,
        parent: null,
        parent_version: null,
        ref,
      },
    },
  ];
}

function agentDecision(
  readings: DecisionEntry["readings"],
  decider: DecisionEntry["decided_by"] = ARCHITECT,
  waiting = false
): DecisionEntry {
  const entry = entryOf(
    decision("store", {
      decided_by: decider,
      heading: "Store notices in a table",
      text: ":::decision{#store}\n## Store notices in a table\n\nA table keeps them queryable.\n:::\n",
      waiting_review: waiting,
    })
  );
  return waiting ? { ...entry, readings, shaped: shapedByStatement() } : { ...entry, readings };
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
    spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] }),
  ];
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  client.setQueryData(["issue", KEY, "full"], issueDetails());
  client.setQueryData(["issue", KEY, "coverage"], STATEMENT);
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
      readingOf("reading-1", SECOND, "2026-11-10T14:00:00Z", {
        id: "session-0000000000000002",
        kind: "session",
      }),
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
    expect(within(second).queryByText("Architect")).toBeNull();
    expect(second.querySelector("p")?.textContent).toContain("session:session-");
    expect(item.querySelector("[data-decision-readings] details")).toBeNull();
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
      expect(item.firstElementChild?.classList.contains("contents")).toBe(true);
      expect(item.querySelector("[data-decision-readings]")).toBeNull();
    } finally {
      restore();
      cleanup();
    }
  }
});

test("an open Change draft and its card stay in place when the first reading arrives and when the last one goes", async () => {
  const user = userEvent.setup();
  const { client, restore } = drawn([agentDecision([], ARCHITECT, true)]);
  try {
    const item = await itemOf("Store notices in a table");
    const card = item.querySelector("[data-decision-card]");
    expect(card).not.toBeNull();
    await user.click(within(item).getByRole("button", { name: "Change" }));
    const box = within(item).getByLabelText("Your change");
    await user.click(box);
    await user.paste("Use a queue instead.");
    act(() =>
      client.setQueryData(
        ["decisions", KEY],
        readOf([
          agentDecision([readingOf("reading-5", SECOND, "2026-11-10T13:00:00Z")], ARCHITECT, true),
        ])
      )
    );
    await waitFor(() => expect(item.querySelector("[data-decision-reading]")).not.toBeNull());
    expect(item.querySelector("[data-decision-card]")).toBe(card);
    expect(within(item).getByLabelText("Your change")).toBe(box);
    expect(box).toHaveValue("Use a queue instead.");
    act(() =>
      client.setQueryData(["decisions", KEY], readOf([agentDecision([], ARCHITECT, true)]))
    );
    await waitFor(() => expect(item.querySelector("[data-decision-reading]")).toBeNull());
    expect(item.querySelector("[data-decision-card]")).toBe(card);
    expect(within(item).getByLabelText("Your change")).toBe(box);
    expect(box).toHaveValue("Use a queue instead.");
  } finally {
    restore();
  }
});
