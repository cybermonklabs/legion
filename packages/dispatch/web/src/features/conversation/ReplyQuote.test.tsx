import { beforeAll, expect, test } from "bun:test";
import type { ReplyBlock } from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, waitFor } from "@testing-library/react";
import type { ComponentProps } from "react";
import { MemoryRouter } from "react-router-dom";
import { answerRegistry } from "../../__tests__/registry-states";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { passageItem, ReplyQuote } from "./ReplyQuote";

// The rows draw through the shared renderer, whose Markdown engine loads lazily, and they run in
// random order, so the file loads the engine before its first row, whichever row that is.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

/** A user author, drawn as plain text, so a quote reads `Replying to Planner` with no registry
 *  read. */
const planner = { id: "Planner", kind: "user" } as const;

const passage: ReplyBlock = {
  block_id: "b2",
  node: "comment/11111111-1111-4111-8111-111111111111#b2",
  ref: "dispatch://CORE-1/comment/11111111-1111-4111-8111-111111111111#b-b2",
  removed: false,
  text: "Beta.",
};

/** Waits for the quote to read `text` whole once its Markdown has rendered. */
async function expectQuote(props: ComponentProps<typeof ReplyQuote>, text: string): Promise<void> {
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={new QueryClient()}>
        <ReplyQuote {...props} />
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    await waitFor(() => expect(view.container.textContent).toBe(text));
  } finally {
    view.unmount();
  }
}

test("a reply that names a passage quotes the passage as its author's, not the whole parent", async () => {
  await expectQuote(
    { author: planner, block: passage, excerpt: "Alpha.\n\nBeta." },
    "Replying to Planner's passage — Beta."
  );
  // Without the parent loaded the author is unknown, and the quote still names a passage.
  await expectQuote(
    { author: undefined, block: passage, excerpt: "" },
    "Replying to a passage — Beta."
  );
  // A reply that names no block quotes its parent as before.
  await expectQuote(
    { author: planner, block: null, excerpt: "Alpha." },
    "Replying to Planner — Alpha."
  );
});

test("a passage the parent's edit removed says so in place of its last text", async () => {
  const removed = { ...passage, removed: true };
  await expectQuote(
    { author: planner, block: removed, excerpt: "Alpha." },
    "Replying to Planner's passage — This passage was removed."
  );
  await expectQuote(
    { author: undefined, block: removed, excerpt: "" },
    "Replying to a passage — This passage was removed."
  );
});

test("a passage belongs to the item its node names, which can be another reply in the thread", () => {
  const root = { author: planner, id: "11111111-1111-4111-8111-111111111111" };
  const nested = { author: planner, id: "22222222-2222-4222-8222-222222222222" };
  expect(passageItem(passage, [root, nested])).toBe(root);
  expect(passageItem({ ...passage, node: `comment/${nested.id}#b1` }, [root, nested])).toBe(nested);
  expect(passageItem({ ...passage, node: "message/elsewhere#b1" }, [root, nested])).toBeUndefined();
});

test("a quote of a deleted parent says so in place of the parent's text", async () => {
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={new QueryClient()}>
        <ReplyQuote
          author={planner}
          deleted={{ at: "2026-09-09T03:00:00Z", by: { id: "Planner", kind: "user" } }}
          excerpt="Alpha."
        />
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    await waitFor(() => expect(view.container.textContent).toContain("Deleted by Planner"));
    expect(view.container.textContent).not.toContain("Alpha.");
  } finally {
    view.unmount();
  }
});

test("a quote of an edited parent says so after its author, and a parent nobody edited does not", async () => {
  await expectQuote(
    { author: planner, edited: "2026-09-09T02:00:00Z", excerpt: "Alpha." },
    "Replying to Planner · edited — Alpha."
  );
  await expectQuote(
    { author: planner, block: passage, edited: "2026-09-09T02:00:00Z", excerpt: "" },
    "Replying to Planner's passage · edited — Beta."
  );
  await expectQuote(
    { author: planner, edited: null, excerpt: "Alpha." },
    "Replying to Planner — Alpha."
  );
});

// dispatch://INFRA-5702/spec#b-r-reads: a quote of a session's post draws `AgentName`, whose session
// form reads the session's state, unless the caller asks for the author to be named from what the
// client already holds (`agentNames="cache"`), which sends no agents read.
test("a quote of a session's post names its author from the cache and reads no registry, where the caller asks", async () => {
  const session = { id: "planner-session", kind: "session" } as const;
  const { listAgentStates, views } = answerRegistry([]);
  const draw = (agentNames?: "cache") =>
    render(
      <MemoryRouter>
        <QueryClientProvider client={new QueryClient()}>
          <ReplyQuote
            {...(agentNames === undefined ? {} : { agentNames })}
            author={session}
            excerpt="Alpha."
          />
        </QueryClientProvider>
      </MemoryRouter>
    );
  try {
    const cached = draw("cache");
    await waitFor(() => expect(cached.container.textContent).toContain("Alpha."));
    expect(listAgentStates, "the cached quote read the agents registry").not.toHaveBeenCalled();
    expect(views.agents.subscribes()).toHaveLength(0);
    cached.unmount();
    const live = draw();
    await waitFor(() => expect(views.agents.subscribes()).toHaveLength(1));
    expect(listAgentStates).not.toHaveBeenCalled();
    live.unmount();
  } finally {
    listAgentStates.mockRestore();
  }
});
