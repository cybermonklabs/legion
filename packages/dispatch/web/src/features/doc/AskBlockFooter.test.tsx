import { beforeAll, expect, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, within } from "@testing-library/react";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { AskBlockFooter, AskBlockHeaderContent } from "./AskBlockFooter";
import type { AskBlockFacts } from "./typed-block-drawing";

// The record's options draw through the shared renderer, whose Markdown engine loads lazily, and
// the rows run in random order, so the file loads the engine before its first row.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

/** The router and the reads a footer's references resolve through. */
function Surface({ children }: { children: ReactNode }): ReactNode {
  return (
    <MemoryRouter>
      <QueryClientProvider client={new QueryClient()}>{children}</QueryClientProvider>
    </MemoryRouter>
  );
}

function facts(overrides: Partial<AskBlockFacts> = {}): AskBlockFacts {
  return {
    answerText: "",
    answeredAt: undefined,
    answeredBy: "",
    blockId: "b-1",
    copiedFrom: undefined,
    malformedReason: undefined,
    multiple: false,
    options: [
      { description: "Release it", label: "Ship" },
      { description: "", label: "Hold" },
    ],
    question: "Should we ship?",
    selected: [],
    state: "open",
    urgency: "med",
    ...overrides,
  };
}

test("a record footer shows the block's options with the chosen ones ticked, and its note", () => {
  render(
    <Surface>
      <AskBlockFooter
        ask={undefined}
        choice={{ kind: "record" }}
        detached={false}
        facts={facts({ answerText: "After the fix.", selected: ["Ship"], state: "answered" })}
        inBody={false}
        owner={undefined}
      />
    </Surface>
  );
  const rows = within(screen.getByRole("list", { name: "Options" })).getAllByRole("listitem");
  expect(rows.map((row) => [row.dataset.selected, row.textContent])).toEqual([
    ["true", "✓ShipRelease it"],
    ["false", "Hold"],
  ]);
  expect(screen.getByText("After the fix.")).toBeVisible();
});

test("a malformed footer says how it comes back, except for a block nothing activates", () => {
  const malformed = facts({ malformedReason: "The question is empty." });
  const drawn = render(
    <Surface>
      <AskBlockFooter
        ask={undefined}
        choice={{ kind: "malformed", reason: "The question is empty." }}
        detached={false}
        facts={malformed}
        inBody={false}
        owner={undefined}
      />
    </Surface>
  );
  expect(
    screen.getByText("Fix the block text; the decision re-activates once it parses.")
  ).toBeVisible();
  expect(screen.queryByRole("list", { name: "Options" })).toBeNull();
  drawn.rerender(
    <Surface>
      <AskBlockFooter
        ask={undefined}
        choice={{ kind: "malformed", reason: "The question is empty." }}
        detached
        facts={malformed}
        inBody
        owner={undefined}
      />
    </Surface>
  );
  expect(screen.queryByText(/Fix the block text/)).toBeNull();
  expect(
    screen.getByText(
      "This question is text: it must be opened as an ask before anyone can answer it."
    )
  ).toBeVisible();
});

test("the header names the block, its malformed reason and who answered it where no card does", () => {
  render(
    <Surface>
      <AskBlockHeaderContent
        ask={undefined}
        choice={{
          answered: { at: undefined, by: "bob" },
          carded: false,
          copiedFrom: undefined,
          malformedReason: "An option is empty.",
        }}
        facts={facts({
          answeredBy: "bob",
          malformedReason: "An option is empty.",
          state: "answered",
        })}
        owner={undefined}
      />
    </Surface>
  );
  expect(screen.getByText("Decision")).toBeVisible();
  expect(screen.getByText("Answered by bob")).toBeVisible();
  expect(screen.getByText("An option is empty.")).toBeVisible();
});
