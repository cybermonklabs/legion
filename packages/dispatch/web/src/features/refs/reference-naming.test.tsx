import { afterEach, beforeAll, expect, spyOn, test } from "bun:test";
import type {
  Agent,
  AskRead,
  IssueCollaborators,
  IssueReferenceSummary,
  MyReplyRow,
} from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";
import { graphNode } from "../../__tests__/graph-fixture";
import { statesOf } from "../../__tests__/registry-states";
import { ApiError, api } from "../../api/client";
import { DismissControl, MuteControl, RowDismissContext } from "../inbox/DismissControl";
import { AskMoreMenu } from "../inbox/head-more";
import { ThreadTitle } from "../inbox/ThreadTitle";
import { agentRow } from "../threads/replies-fixture";
import { MarkdownBody } from "./MarkdownBody";
import { useMarkdownHeadline, warmMarkdownRenderer } from "./markdown-engine";
import { partyLink } from "./party-mention";
import { PlainText, usePlainHeadline } from "./plain-text";
import { WordedLinksMarked } from "./RefLink";
import { ReferenceHostIs } from "./reference-host";
import { ReferenceReadsHeld } from "./reference-reads-held";
import { shortForm } from "./routes";
import { WHOLE_TEXT } from "./task-comments";
import type { TextSource } from "./text-references";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const summary: IssueReferenceSummary = {
  documents: [],
  key: "CORE-1",
  project: "CORE",
  status: "in_progress",
  title: "Fix the thing",
};

function clientWithIssue(): QueryClient {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(["issue-summary", "CORE-1"], summary);
  return client;
}

function draw(children: ReactNode, client: QueryClient = clientWithIssue()) {
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter>{children}</MemoryRouter>
    </QueryClientProvider>
  );
}

function words(element: HTMLElement): string {
  return (element.textContent ?? "").replace(/\s+/g, " ").trim();
}

const CORE_1_NAME = "CORE-1, In progress, Fix the thing";

function expectMarkAndKey(element: Element | null): void {
  const mark = element?.querySelector("svg[data-status-glyph]");
  expect(mark).toHaveAttribute("aria-label", "In progress");
  expect(mark).toHaveAttribute("data-status-glyph", "in_progress");
  expect(mark?.parentElement).toHaveClass("whitespace-nowrap");
  expect(element?.textContent?.trim()).toBe("CORE-1");
}

test("a body under a hold reads its references as their words, and draws each by its portal once the hold ends", async () => {
  const client = clientWithIssue();
  const body = (held: boolean) => (
    <QueryClientProvider client={client}>
      <MemoryRouter>
        <ReferenceReadsHeld.Provider value={held}>
          <MarkdownBody taskComments={WHOLE_TEXT} markdown="Tied to dispatch://CORE-1 here." />
        </ReferenceReadsHeld.Provider>
      </MemoryRouter>
    </QueryClientProvider>
  );
  const view = render(body(true));
  try {
    const link = await within(view.container).findByRole("link", { name: "dispatch://CORE-1" });
    expect(link).toHaveAttribute("href", "/issues/CORE-1");
    expect(link.querySelector("svg[data-status-glyph]")).toBeNull();
    expect(words(view.container)).toBe("Tied to dispatch://CORE-1 here.");

    view.rerender(body(false));
    expectMarkAndKey(await within(view.container).findByRole("link", { name: CORE_1_NAME }));
    expect(words(view.container)).toBe("Tied to CORE-1 here.");
  } finally {
    view.unmount();
  }
});

test("a link whose words are its own address reads as the issue's status mark and its key", async () => {
  const view = draw(
    <MarkdownBody
      taskComments={WHOLE_TEXT}
      markdown="See [dispatch://CORE-1](dispatch://CORE-1)."
    />
  );
  try {
    const link = await within(view.container).findByRole("link", { name: CORE_1_NAME });
    expect(link).toHaveAttribute("href", "/issues/CORE-1");
    expectMarkAndKey(link);
  } finally {
    view.unmount();
  }
});

test("a link whose words its author wrote keeps those words", async () => {
  const view = draw(
    <MarkdownBody
      taskComments={WHOLE_TEXT}
      markdown="See [the rollout plan](dispatch://CORE-1) first."
    />
  );
  try {
    const link = await within(view.container).findByRole("link", {
      name: "In progress the rollout plan",
    });
    expect(link).toHaveAttribute("href", "/issues/CORE-1");
    expect(link).toHaveAttribute("data-dispatch-ref", "dispatch://CORE-1");
    expect(link).not.toHaveAttribute("aria-label");
    await waitFor(() => expect(words(view.container)).toBe("See the rollout plan first."));
  } finally {
    view.unmount();
  }
});

test("a worded link to an issue draws the status mark before its author's words once the issue is read", async () => {
  const read = Promise.withResolvers<IssueReferenceSummary>();
  spies.push(spyOn(api, "getIssueSummary").mockReturnValue(read.promise));
  const view = draw(
    <MarkdownBody
      taskComments={WHOLE_TEXT}
      markdown="See [the rollout plan](dispatch://CORE-1) first."
    />,
    new QueryClient({ defaultOptions: { queries: { retry: false } } })
  );
  try {
    const link = await within(view.container).findByRole("link", { name: "the rollout plan" });
    expect(link.querySelector("svg[data-status-glyph]")).toBeNull();
    read.resolve(summary);
    const drawn = await within(view.container).findByRole("link", {
      name: "In progress the rollout plan",
    });
    const mark = drawn.querySelector("svg[data-status-glyph]");
    const authored = document.createTreeWalker(drawn, NodeFilter.SHOW_TEXT).nextNode();
    if (mark === null || authored === null) throw new Error("missing glyph or authored words");
    expect(
      Boolean(mark.compareDocumentPosition(authored) & Node.DOCUMENT_POSITION_FOLLOWING)
    ).toBeTrue();
    expect(mark).toHaveAttribute("aria-label", "In progress");
    expect(words(drawn)).toBe("the rollout plan");
  } finally {
    view.unmount();
  }
});

test("where worded links are not marked, a worded link to an issue keeps its words with no mark, and a bare address still draws one", async () => {
  const view = draw(
    <WordedLinksMarked.Provider value={false}>
      <MarkdownBody
        taskComments={WHOLE_TEXT}
        markdown="See [the rollout plan](dispatch://CORE-1) and dispatch://CORE-1 first."
      />
    </WordedLinksMarked.Provider>
  );
  try {
    const bare = await within(view.container).findByRole("link", { name: CORE_1_NAME });
    expectMarkAndKey(bare);
    const worded = within(view.container).getByRole("link", { name: "the rollout plan" });
    expect(worded).toHaveAttribute("href", "/issues/CORE-1");
    expect(worded).toHaveAttribute("data-dispatch-ref", "dispatch://CORE-1");
    expect(worded).not.toHaveAttribute("aria-label");
    expect(worded.querySelector("svg[data-status-glyph]")).toBeNull();
    expect(words(view.container)).toBe("See the rollout plan and CORE-1 first.");
  } finally {
    view.unmount();
  }
});

test("a tab address reads as the issue's status mark and its key, and the Spec tab keeps its name", async () => {
  const view = draw(
    <MarkdownBody
      taskComments={WHOLE_TEXT}
      markdown={`See dispatch://CORE-1/plan, ${window.location.origin}/issues/CORE-1/conversation and dispatch://CORE-1/spec here.`}
    />
  );
  try {
    await waitFor(() =>
      expect(within(view.container).getAllByRole("link", { name: CORE_1_NAME })).toHaveLength(2)
    );
    const tabs = within(view.container).getAllByRole("link", { name: CORE_1_NAME });
    expect(tabs.map((tab) => tab.getAttribute("href"))).toEqual([
      "/issues/CORE-1",
      "/issues/CORE-1/conversation",
    ]);
    for (const tab of tabs) {
      expectMarkAndKey(tab);
    }
    const spec = within(view.container).getByRole("link", { name: "Fix the thing" });
    expect(spec).toHaveAttribute("href", "/issues/CORE-1/spec");
    expect(spec).not.toHaveAttribute("aria-label");
    expect(spec.querySelector("svg[data-status-glyph]")).toBeNull();
    expect(words(view.container)).toBe("See CORE-1, CORE-1 and Fix the thing here.");
  } finally {
    view.unmount();
  }
});

test("a worded link whose address cites nothing reads as its words, with no link", async () => {
  const view = draw(
    <MarkdownBody
      taskComments={WHOLE_TEXT}
      markdown="Ask [Dana](dispatch://person/Dana) about it."
    />,
    new QueryClient({ defaultOptions: { queries: { retry: false } } })
  );
  try {
    await waitFor(() => expect(words(view.container)).toBe("Ask Dana about it."));
    expect(within(view.container).queryByRole("link")).toBeNull();
    expect(view.container.querySelector("[data-dispatch-ref]")).toBeNull();
  } finally {
    view.unmount();
  }
});

test("the plain-text projection names a reference by its resolved name", async () => {
  const view = draw(
    <PlainText taskComments={WHOLE_TEXT} markdown="Tied to **dispatch://CORE-1** here.">
      {(text) => <span data-testid="line">{text ?? ""}</span>}
    </PlainText>
  );
  try {
    await waitFor(() => expect(view.getByTestId("line").textContent).toBe("Tied to CORE-1 here."));
  } finally {
    view.unmount();
  }
});

const SESSION = "01a1058e-f14f-7684-87eb-3dc885955551";

const renamed: Agent = {
  capabilities: [],
  dir: "/workspaces/planner",
  host: "host-a",
  last_activity: null,
  last_seen: 1_700_000_000_000,
  machine_id: "host-a",
  open_asks: 0,
  roles: [],
  session_id: SESSION,
  state: "live",
  title: "Planner now",
};

const reviewing: Agent = {
  ...renamed,
  dir: "/workspaces/reviewer",
  roles: ["reviewer"],
  session_id: "01a1058e-f14f-7684-87eb-3dc885955552",
  title: "Reviewer",
};

const stalled: Agent = {
  ...renamed,
  dir: "/workspaces/watcher",
  roles: ["watcher"],
  session_id: "01a1058e-f14f-7684-87eb-3dc885955553",
  state: "unresponsive",
  title: "Watcher",
};

function clientWithParties(): QueryClient {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  listening([renamed, reviewing, stalled]);
  client.setQueryData(["users"], [{ login: "dana@example.test" }]);
  return client;
}

test("a party's mention reads as its current name, its other links keep their words, and a plain @ stays text", async () => {
  const page = `${window.location.origin}/agents/${SESSION}/live`;
  const view = draw(
    <MarkdownBody
      taskComments={WHOLE_TEXT}
      markdown={`Ask [@Old name](dispatch://agent/${SESSION}), [@Old](${page}), [the planner](dispatch://agent/${SESSION}) and @Planner today.`}
    />,
    clientWithParties()
  );
  try {
    const mention = await within(view.container).findByRole("link", { name: "@Planner now" });
    expect(mention).toHaveAttribute("href", `/agents/${SESSION}/live`);
    expect(within(view.container).getByRole("link", { name: "the planner" })).toHaveAttribute(
      "href",
      `/agents/${SESSION}/live`
    );
    expect(within(view.container).getByRole("link", { name: "@Old" })).toHaveAttribute(
      "href",
      page
    );
    expect(within(view.container).getAllByRole("link")).toHaveLength(3);
    expect(words(view.container)).toBe("Ask @Planner now, @Old, the planner and @Planner today.");
  } finally {
    view.unmount();
  }
});

test("a known person reads as their login with no link, an unknown one as written, and a held role as its token, linked", async () => {
  const view = draw(
    <MarkdownBody
      taskComments={WHOLE_TEXT}
      markdown="Ask dispatch://person/dana@example.test, [@Dana](dispatch://person/dana@example.test), dispatch://person/nobody@example.test and dispatch://role/reviewer."
    />,
    clientWithParties()
  );
  try {
    const role = await within(view.container).findByRole("link", { name: "reviewer" });
    expect(role).toHaveAttribute("href", "/agents?role=reviewer");
    await waitFor(() =>
      expect(words(view.container)).toBe(
        "Ask dana@example.test, @dana@example.test, dispatch://person/nobody@example.test and reviewer."
      )
    );
    const links = within(view.container).getAllByRole("link");
    expect(links).toHaveLength(1);
    expect(links[0] === role).toBe(true);
  } finally {
    view.unmount();
  }
});

test("a known person whose login holds a dot or a hyphen reads as their login with no link", async () => {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(
    ["users"],
    [{ login: "john.doe@example.com" }, { login: "person-2@example.com" }]
  );
  const view = draw(
    <MarkdownBody
      taskComments={WHOLE_TEXT}
      markdown="Ask dispatch://person/john.doe@example.com and dispatch://person/person-2@example.com now."
    />,
    client
  );
  try {
    await waitFor(() =>
      expect(words(view.container)).toBe("Ask john.doe@example.com and person-2@example.com now.")
    );
    expect(view.container.querySelectorAll("a")).toHaveLength(0);
    expect(view.container.innerHTML).not.toContain("mailto:");
  } finally {
    view.unmount();
  }
});

test("a role no session holds reads as the words written, and one an unresponsive session holds is linked", async () => {
  const view = draw(
    <MarkdownBody
      taskComments={WHOLE_TEXT}
      markdown="Ask dispatch://role/release-captain, [@captain](dispatch://role/release-captain), dispatch://role/reviewer and dispatch://role/watcher."
    />,
    clientWithParties()
  );
  try {
    const role = await within(view.container).findByRole("link", { name: "reviewer" });
    const unresponsive = await within(view.container).findByRole("link", { name: "watcher" });
    await waitFor(() =>
      expect(view.container.querySelectorAll("[data-dispatch-missing]")).toHaveLength(2)
    );
    expect(words(view.container)).toBe(
      "Ask dispatch://role/release-captain, @captain, reviewer and watcher."
    );
    const links = within(view.container).getAllByRole("link");
    expect(links).toHaveLength(2);
    expect(links[0] === role).toBe(true);
    expect(links[1] === unresponsive).toBe(true);
  } finally {
    view.unmount();
  }
});

test("the plain-text projection names a mention, a role and a person as the painted line does", async () => {
  const page = `${window.location.origin}/agents/${SESSION}/live`;
  const view = draw(
    <PlainText
      taskComments={WHOLE_TEXT}
      markdown={`Ask [@Old name](dispatch://agent/${SESSION}), [@Old](${page}), [the planner](dispatch://agent/${SESSION}), dispatch://role/reviewer and dispatch://person/dana@example.test.`}
    >
      {(text) => <span data-testid="line">{text ?? ""}</span>}
    </PlainText>,
    clientWithParties()
  );
  try {
    await waitFor(() =>
      expect(view.getByTestId("line").textContent).toBe(
        "Ask @Planner now, @Old, the planner, reviewer and dana@example.test."
      )
    );
  } finally {
    view.unmount();
  }
});

function FirstLine({
  children,
  markdown,
}: {
  children: (text: string | undefined) => ReactNode;
  markdown: string;
}): ReactNode {
  const { reads, text } = usePlainHeadline(undefined, markdown, {
    firstLine: true,
    taskComments: WHOLE_TEXT,
  });
  return (
    <>
      {reads}
      {children(text?.text)}
    </>
  );
}

test("the plain-text projection reads the first line alone where it is asked to", async () => {
  const markdown = "Tied to **dispatch://CORE-1**\nhere.\n\n- A list after it";
  const view = draw(
    <>
      <FirstLine markdown={markdown}>
        {(text) => <span data-testid="first">{text ?? ""}</span>}
      </FirstLine>
      <PlainText taskComments={WHOLE_TEXT} markdown={markdown}>
        {(text) => <span data-testid="whole">{text ?? ""}</span>}
      </PlainText>
      <FirstLine markdown={"## The plan\n\nIts first step."}>
        {(text) => <span data-testid="heading">{text ?? ""}</span>}
      </FirstLine>
      <FirstLine markdown={"\n- First item\n  and its next line\n- Second item"}>
        {(text) => <span data-testid="list">{text ?? ""}</span>}
      </FirstLine>
      <FirstLine markdown={"![Diagram](https://example.com/a.png)\nThe priority keeps one build."}>
        {(text) => <span data-testid="image">{text ?? ""}</span>}
      </FirstLine>
      <FirstLine markdown={"\\\nAfter a hard break\nand more"}>
        {(text) => <span data-testid="break">{text ?? ""}</span>}
      </FirstLine>
      <FirstLine markdown={"| Name | Owner |\n| --- | --- |\n| Fleet | Ops |"}>
        {(text) => <span data-testid="table">{text ?? ""}</span>}
      </FirstLine>
      <FirstLine markdown={"```\n\nfirst code\nsecond\n```"}>
        {(text) => <span data-testid="code">{text ?? ""}</span>}
      </FirstLine>
      <FirstLine markdown={'<img src="https://example.com/a.png">\nThe priority keeps one build.'}>
        {(text) => <span data-testid="html-image">{text ?? ""}</span>}
      </FirstLine>
      <FirstLine
        markdown={"<details>\n<summary>Why this priority</summary>\nThe fleet first.\n</details>"}
      >
        {(text) => <span data-testid="html-details">{text ?? ""}</span>}
      </FirstLine>
      <FirstLine markdown={"<br>\nThe next line."}>
        {(text) => <span data-testid="html-break">{text ?? ""}</span>}
      </FirstLine>
    </>
  );
  try {
    await waitFor(() => expect(view.getByTestId("first").textContent).toBe("Tied to CORE-1"));
    await waitFor(() => expect(view.getByTestId("heading").textContent).toBe("The plan"));
    await waitFor(() => expect(view.getByTestId("list").textContent).toBe("First item"));
    await waitFor(() =>
      expect(view.getByTestId("image").textContent).toBe("The priority keeps one build.")
    );
    await waitFor(() => expect(view.getByTestId("break").textContent).toBe("After a hard break"));
    await waitFor(() => expect(view.getByTestId("table").textContent).toBe("Name Owner"));
    await waitFor(() => expect(view.getByTestId("code").textContent).toBe("first code"));
    await waitFor(() =>
      expect(view.getByTestId("html-image").textContent).toBe(
        '<img src="https://example.com/a.png">'
      )
    );
    await waitFor(() => expect(view.getByTestId("html-details").textContent).toBe("<details>"));
    await waitFor(() => expect(view.getByTestId("html-break").textContent).toBe("<br>"));
    await waitFor(() =>
      expect(view.getByTestId("whole").textContent).toBe("Tied to CORE-1 here. A list after it")
    );
  } finally {
    view.unmount();
  }
});

test("a reference inside a link or a button is drawn inert", async () => {
  const view = draw(
    <ReferenceHostIs host="control">
      <MarkdownBody taskComments={WHOLE_TEXT} markdown="Tied to dispatch://CORE-1 here." />
    </ReferenceHostIs>
  );
  try {
    await waitFor(() => expect(words(view.container)).toBe("Tied to CORE-1 here."));
    expect(view.container.querySelector("a")).toBeNull();
    const inert = view.container.querySelector("[data-markdown-link]");
    expect(inert).toHaveAttribute("data-dispatch-ref", "dispatch://CORE-1");
    expect(inert).toHaveAttribute("aria-label", CORE_1_NAME);
    expectMarkAndKey(inert);
  } finally {
    view.unmount();
  }
});

test("a reference in a diff is drawn as its characters", async () => {
  const view = draw(
    <ReferenceHostIs host="diff">
      <MarkdownBody
        taskComments={WHOLE_TEXT}
        markdown="Tied to **dispatch://CORE-1** here."
        variant="inline"
      />
    </ReferenceHostIs>
  );
  try {
    expect(words(view.container)).toBe("Tied to **dispatch://CORE-1** here.");
    expect(view.container.querySelector("a")).toBeNull();
    expect(view.container.querySelector("strong")).toBeNull();
  } finally {
    view.unmount();
  }
});

const threadRow = {
  kind: "comment",
  reply: { author: { id: "planner", kind: "session" }, created_at: "2026-01-01T00:00:00Z" },
  ref: "dispatch://CORE-1/comment/comment-1",
  subject: "## Ship **behind a flag**, or wait?",
  thread_id: "comment-1",
  unread: false,
  unread_count: 0,
} as unknown as MyReplyRow;

test("an Inbox thread title draws its line through the renderer", async () => {
  const view = draw(<ThreadTitle className="text-sm" thread={threadRow} />);
  try {
    await waitFor(() =>
      expect(view.container.querySelector("strong")?.textContent).toBe("behind a flag")
    );
    expect(words(view.container)).toBe("Ship behind a flag, or wait?");
    expect(view.container.querySelector("h1, h2, h3, p, ul")).toBeNull();
  } finally {
    view.unmount();
  }
});

const spies: { mockRestore(): void }[] = [];

afterEach(() => {
  for (const spy of spies.splice(0)) {
    spy.mockRestore();
  }
  listener?.mockRestore();
  listener = undefined;
});

const listed: Agent[] = [];
let listener: { mockRestore(): void } | undefined;

function listening(agents: readonly Agent[]): void {
  listed.splice(0, listed.length, ...agents);
  listener ??= spyOn(api, "listAgentStates").mockImplementation((sessions, roles) =>
    statesOf(listed)(sessions, roles)
  );
}

const ASK_ID = "2a7f1c90-1f4e-4a2b-9c3d-5e6f70819a2b";
const ASK = `dispatch://CORE-1/ask/${ASK_ID}`;

const COMMENT: TextSource = {
  document: undefined,
  id: "comment-1",
  issue: "CORE-1",
  kind: "comment",
};

const shipIt = {
  answers: [],
  ask: {
    anchor: null,
    answer: null,
    artifact_id: null,
    asked_of: null,
    asked_of_at: null,
    asked_of_by: null,
    author: { id: "planner", kind: "session" },
    block_id: "q2",
    created_at: "2026-01-01T00:00:00Z",
    edited_at: null,
    id: ASK_ID,
    issue_key: "CORE-1",
    kind: "question",
    multiple: false,
    opened_event_id: 1,
    options: [],
    question: "Ship it?",
    state: "open",
    urgency: "med",
  },
  claimant: null,
  edits: [],
  followers: [],
  replies: [],
  route: null,
  route_holder: null,
  route_status: null,
  route_status_reason: null,
} as AskRead;

function answerTheAsk(): void {
  spies.push(
    spyOn(api, "getAsk").mockResolvedValue(shipIt),
    spyOn(api, "getReferences").mockResolvedValue({
      edges: [],
      node: graphNode({ id: ASK_ID, kind: "ask", ref: ASK }),
    }),
    spyOn(api, "getReferenceQuestions").mockResolvedValue({
      document: "artifact-1",
      questions: [{ ask: ASK_ID, block_id: "q2", reference: ASK }],
    })
  );
}

function Line({
  id = "line",
  markdown,
  source,
}: {
  id?: string;
  markdown: string;
  source?: TextSource;
}): ReactNode {
  return (
    <PlainText taskComments={WHOLE_TEXT} markdown={markdown} source={source}>
      {(text) => <span data-testid={id}>{text ?? ""}</span>}
    </PlainText>
  );
}

function Headline({ markdown }: { markdown: string }): ReactNode {
  return (
    <span data-testid="headline">
      {useMarkdownHeadline(undefined, 200, WHOLE_TEXT, markdown)?.text}
    </span>
  );
}

const STOPPED_ROLE = "legion-p-core-1-implementer";

function collaboratorsOf(key: string): IssueCollaborators {
  return {
    agents:
      key === "CORE-1"
        ? [
            {
              kind: "session",
              last_at: null,
              legion: {
                replaced_at: null,
                replaced_by: null,
                role: "implementer",
                role_token: STOPPED_ROLE,
                started_at: "2026-10-26T00:00:00Z",
              },
              reasons: [],
              session_id: "old-implementer",
              title: "Old implementer",
            },
          ]
        : [],
    issue_key: key,
    legion_registry: "ok",
    people: [],
  };
}

function answerCollaborators(answer: (key: string) => IssueCollaborators = collaboratorsOf) {
  const read = spyOn(api, "getIssueCollaborators").mockImplementation(async (key) => answer(key));
  spies.push(read);
  return read;
}

test("a stopped role the record's issue's collaborators record reads as its token, linked", async () => {
  const read = answerCollaborators();
  const markdown = `Ask dispatch://role/${STOPPED_ROLE} and [@implementer](dispatch://role/${STOPPED_ROLE}).`;
  const view = draw(
    <>
      <MarkdownBody taskComments={WHOLE_TEXT} markdown={markdown} source={COMMENT} />
      <Line markdown={markdown} source={COMMENT} />
    </>,
    clientWithParties()
  );
  try {
    const bare = await within(view.container).findByRole("link", { name: STOPPED_ROLE });
    const mention = within(view.container).getByRole("link", { name: `@${STOPPED_ROLE}` });
    expect(bare).toHaveAttribute("href", `/agents?role=${STOPPED_ROLE}`);
    expect(mention).toHaveAttribute("href", `/agents?role=${STOPPED_ROLE}`);
    await waitFor(() =>
      expect(view.getByTestId("line").textContent).toBe(`Ask ${STOPPED_ROLE} and @${STOPPED_ROLE}.`)
    );
    expect(read).toHaveBeenCalledWith("CORE-1");
  } finally {
    view.unmount();
  }
});

test("a role whose recorded session runs on without it reads as its token, linked", async () => {
  answerCollaborators();
  const client = clientWithParties();
  listening([
    renamed,
    reviewing,
    stalled,
    { ...renamed, roles: [], session_id: "old-implementer", title: "Old implementer" },
  ]);
  const view = draw(
    <MarkdownBody
      taskComments={WHOLE_TEXT}
      markdown={`Ask dispatch://role/${STOPPED_ROLE}.`}
      source={COMMENT}
    />,
    client
  );
  try {
    const role = await within(view.container).findByRole("link", { name: STOPPED_ROLE });
    expect(role).toHaveAttribute("href", `/agents?role=${STOPPED_ROLE}`);
  } finally {
    view.unmount();
  }
});

test("a role neither the registry nor the record's issue's collaborators record reads as the words written", async () => {
  const read = answerCollaborators();
  const view = draw(
    <>
      <div data-testid="unrecorded">
        <MarkdownBody
          taskComments={WHOLE_TEXT}
          markdown="Ask dispatch://role/release-captain."
          source={COMMENT}
        />
      </div>
      <div data-testid="other-issue">
        <MarkdownBody
          taskComments={WHOLE_TEXT}
          markdown={`Ask dispatch://role/${STOPPED_ROLE}.`}
          source={{ document: null, id: "comment-2", issue: "CORE-2", kind: "comment" }}
        />
      </div>
      <div data-testid="no-issue">
        <MarkdownBody
          taskComments={WHOLE_TEXT}
          markdown={`Ask dispatch://role/${STOPPED_ROLE}.`}
          source={{
            authorKind: undefined,
            document: null,
            id: "message-2",
            issue: undefined,
            kind: "message",
          }}
        />
      </div>
    </>,
    clientWithParties()
  );
  try {
    await waitFor(() =>
      expect(view.container.querySelectorAll("[data-dispatch-missing]")).toHaveLength(3)
    );
    expect(within(view.container).queryByRole("link")).toBeNull();
    expect(words(view.getByTestId("unrecorded"))).toBe("Ask dispatch://role/release-captain.");
    expect(words(view.getByTestId("other-issue"))).toBe(`Ask dispatch://role/${STOPPED_ROLE}.`);
    expect(words(view.getByTestId("no-issue"))).toBe(`Ask dispatch://role/${STOPPED_ROLE}.`);
    expect(new Set(read.mock.calls.map(([key]) => key))).toEqual(new Set(["CORE-1", "CORE-2"]));
  } finally {
    view.unmount();
  }
});

test("a held role is linked with no read of the record's issue's collaborators", async () => {
  const read = answerCollaborators();
  const view = draw(
    <MarkdownBody
      taskComments={WHOLE_TEXT}
      markdown="Ask dispatch://role/reviewer."
      source={COMMENT}
    />,
    clientWithParties()
  );
  try {
    const role = await within(view.container).findByRole("link", { name: "reviewer" });
    expect(role).toHaveAttribute("href", "/agents?role=reviewer");
    expect(read).not.toHaveBeenCalled();
  } finally {
    view.unmount();
  }
});

test("a role keeps its link in its words while Legion's record of the issue cannot be read", async () => {
  const unavailable = (key: string): IssueCollaborators => ({
    ...collaboratorsOf(key),
    agents: [],
    legion_registry: "unavailable",
  });
  answerCollaborators(unavailable);
  const client = clientWithParties();
  client.setQueryData(["issue", "CORE-1", "collaborators"], unavailable("CORE-1"));
  const view = draw(
    <MarkdownBody
      taskComments={WHOLE_TEXT}
      markdown={`Ask dispatch://role/${STOPPED_ROLE}.`}
      source={COMMENT}
    />,
    client
  );
  try {
    const role = await within(view.container).findByRole("link", {
      name: `dispatch://role/${STOPPED_ROLE}`,
    });
    expect(role).toHaveAttribute("href", `/agents?role=${STOPPED_ROLE}`);
    expect(view.container.querySelector("[data-dispatch-missing]")).toBeNull();
  } finally {
    view.unmount();
  }
});

test("an address whose target does not exist projects as the words written", async () => {
  spies.push(
    spyOn(api, "getIssueSummary").mockRejectedValue(
      new ApiError(404, { code: "NOT_FOUND", error: "no issue" })
    )
  );
  const markdown =
    "Tied to dispatch://CORE-404 and [dispatch://CORE-404](dispatch://CORE-404) here.";
  const written = "Tied to dispatch://CORE-404 and dispatch://CORE-404 here.";
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = draw(
    <>
      <div data-testid="painted">
        <MarkdownBody taskComments={WHOLE_TEXT} markdown={markdown} />
      </div>
      <Line markdown={markdown} />
    </>,
    client
  );
  try {
    await waitFor(() =>
      expect(view.container.querySelectorAll("[data-dispatch-missing]")).toHaveLength(2)
    );
    expect(words(view.getByTestId("painted"))).toBe(written);
    await waitFor(() => expect(view.getByTestId("line").textContent).toBe(written));
  } finally {
    view.unmount();
  }
});

test("a bare key, a dashboard address and a short id project as the painted line draws them", async () => {
  answerTheAsk();
  const markdown = `See CORE-1, ${window.location.origin}/issues/CORE-1 and dispatch://CORE-1/ask/2a7f1c90 here.`;
  const drawn = "See CORE-1, CORE-1 and CORE-1 · question by session:planner… here.";
  const view = draw(
    <>
      <div data-testid="painted">
        <MarkdownBody taskComments={WHOLE_TEXT} markdown={markdown} />
      </div>
      <Line markdown={markdown} />
    </>
  );
  try {
    await waitFor(() => expect(words(view.getByTestId("painted"))).toBe(drawn));
    const issues = within(view.getByTestId("painted")).getAllByRole("link", { name: CORE_1_NAME });
    expect(issues).toHaveLength(2);
    for (const issue of issues) {
      expectMarkAndKey(issue);
    }
    await waitFor(() => expect(view.getByTestId("line").textContent).toBe(drawn));
  } finally {
    view.unmount();
  }
});

test("a reader with no facts for a form projects it as written", async () => {
  const written = `See CORE-1, ${window.location.origin}/issues/CORE-1 and #q2, not dispatch://CORE-1.`;
  const view = draw(
    <>
      <Headline markdown={written} />
      <Line markdown="Decide #q2 now." />
    </>
  );
  try {
    await waitFor(() => expect(view.getByTestId("headline").textContent).toBe(written));
    await waitFor(() => expect(view.getByTestId("line").textContent).toBe("Decide #q2 now."));
  } finally {
    view.unmount();
  }
});

test("a known session with no title, written as its bare address, projects as written", async () => {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  listening([{ ...renamed, title: "" }]);
  const markdown = `Ask dispatch://agent/${SESSION} now.`;
  const view = draw(
    <>
      <div data-testid="painted">
        <MarkdownBody taskComments={WHOLE_TEXT} markdown={markdown} />
      </div>
      <Line markdown={markdown} />
    </>,
    client
  );
  try {
    await within(view.getByTestId("painted")).findByRole("link", {
      name: `dispatch://agent/${SESSION}`,
    });
    expect(words(view.getByTestId("painted"))).toBe(markdown);
    await waitFor(() => expect(view.getByTestId("line").textContent).toBe(markdown));
  } finally {
    view.unmount();
  }
});

test("a reference inside a link's own words is not named", async () => {
  const markdown =
    "[see dispatch://CORE-1 and CORE-1](https://example.test/x) for dispatch://CORE-1.";
  const drawn = "see dispatch://CORE-1 and CORE-1 for CORE-1.";
  const view = draw(
    <>
      <div data-testid="painted">
        <MarkdownBody taskComments={WHOLE_TEXT} markdown={markdown} />
      </div>
      <Line markdown={markdown} />
    </>
  );
  try {
    await waitFor(() => expect(words(view.getByTestId("painted"))).toBe(drawn));
    expect(
      within(view.getByTestId("painted")).getByRole("link", {
        name: "see dispatch://CORE-1 and CORE-1",
      })
    ).toHaveAttribute("href", "https://example.test/x");
    expectMarkAndKey(within(view.getByTestId("painted")).getByRole("link", { name: CORE_1_NAME }));
    await waitFor(() => expect(view.getByTestId("line").textContent).toBe(drawn));
  } finally {
    view.unmount();
  }
});

test("a #id in an Inbox thread subject projects as its question where the row names its record", async () => {
  answerTheAsk();
  const thread = { ...threadRow, muted: false, subject: "Decide #q2 now" } as MyReplyRow;
  const view = draw(
    <RowDismissContext.Provider value={{ dismiss: () => {}, pending: new Map(), show: "inbox" }}>
      <MuteControl thread={thread} />
      <DismissControl shown thread={thread} />
      <AskMoreMenu
        label="Decide"
        mute={thread}
        namesQuestion={false}
        openPage={undefined}
        reference={undefined}
        sessionAuthor={undefined}
      />
      <Line markdown={thread.subject} />
    </RowDismissContext.Provider>
  );
  try {
    await view.findByRole("button", { name: "Dismiss: Decide Ship it? now" });
    expect(view.getByRole("button", { name: "Mute: Decide Ship it? now" })).toBeInTheDocument();
    await userEvent.setup().click(view.getByRole("button", { name: "More" }));
    expect(
      await screen.findByRole("menuitem", { name: "Mute: Decide Ship it? now" })
    ).toBeInTheDocument();
    expect(view.getByTestId("line").textContent).toBe("Decide #q2 now");
  } finally {
    view.unmount();
  }
});

test("an Agent conversation's Mute has the one resolved line as its name in the head and in More", async () => {
  const thread = agentRow("a1", { muted: false, subject: "## Watch **the build**, then stop" });
  const view = draw(
    <RowDismissContext.Provider value={{ dismiss: () => {}, pending: new Map(), show: "inbox" }}>
      <MuteControl thread={thread} />
      <AskMoreMenu
        label="Watch"
        mute={thread}
        namesQuestion={false}
        openPage={undefined}
        reference={undefined}
        sessionAuthor={undefined}
      />
    </RowDismissContext.Provider>
  );
  try {
    const button = await view.findByRole("button", { name: "Mute: Watch the build, then stop" });
    await userEvent.setup().click(view.getByRole("button", { name: "More" }));
    const named = button.getAttribute("aria-label");
    expect(named).toBe("Mute: Watch the build, then stop");
    expect(await screen.findByRole("menuitem", { name: named ?? "" })).toBeInTheDocument();
    expect(screen.queryByRole("menuitem", { name: /\*\*|##/u })).toBeNull();
  } finally {
    view.unmount();
  }
});

test("an escaped #id stays its words, painted and projected alike", async () => {
  answerTheAsk();
  const escaped = "Decide \\#q2 now.";
  const view = draw(
    <>
      <div data-testid="painted">
        <MarkdownBody taskComments={WHOLE_TEXT} markdown={escaped} source={COMMENT} />
      </div>
      <Line markdown={escaped} source={COMMENT} />
      <Line id="plain" markdown="Decide #q2 now." source={COMMENT} />
    </>
  );
  try {
    await waitFor(() => expect(view.getByTestId("plain").textContent).toBe("Decide Ship it? now."));
    expect(view.getByTestId("line").textContent).toBe("Decide #q2 now.");
    expect(words(view.getByTestId("painted"))).toBe("Decide #q2 now.");
    expect(within(view.getByTestId("painted")).queryByRole("link")).toBeNull();
  } finally {
    view.unmount();
  }
});

test("a mention whose sign is written escaped reads as the party's current name", async () => {
  const markdown = `Ask [\\@Old name](dispatch://agent/${SESSION}) now.`;
  const view = draw(
    <>
      <div data-testid="painted">
        <MarkdownBody taskComments={WHOLE_TEXT} markdown={markdown} />
      </div>
      <Line markdown={markdown} />
    </>,
    clientWithParties()
  );
  try {
    await within(view.getByTestId("painted")).findByRole("link", { name: "@Planner now" });
    expect(words(view.getByTestId("painted"))).toBe("Ask @Planner now now.");
    await waitFor(() => expect(view.getByTestId("line").textContent).toBe("Ask @Planner now now."));
  } finally {
    view.unmount();
  }
});

// If this test fails because it is brittle, delete it.
test("a mention of a known session with no title reads as @ and its short form", async () => {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  listening([{ ...renamed, title: "" }]);
  const markdown = `Ask [@Alice](dispatch://agent/${SESSION}) now.`;
  const short = shortForm({ kind: "agent-session", session: SESSION });
  const view = draw(
    <>
      <div data-testid="painted">
        <MarkdownBody taskComments={WHOLE_TEXT} markdown={markdown} />
      </div>
      <Line markdown={markdown} />
    </>,
    client
  );
  try {
    const mention = await within(view.getByTestId("painted")).findByRole("link", {
      name: `@${short}`,
    });
    expect(mention).toHaveAttribute("href", `/agents/${SESSION}/live`);
    expect(words(view.getByTestId("painted"))).toBe(`Ask @${short} now.`);
    await waitFor(() => expect(view.getByTestId("line").textContent).toBe(`Ask @${short} now.`));
  } finally {
    view.unmount();
  }
});

function PaintedAndProjected({ markdown }: { markdown: string }): ReactNode {
  return (
    <>
      <div data-testid="painted">
        <MarkdownBody taskComments={WHOLE_TEXT} markdown={markdown} />
      </div>
      <Line markdown={markdown} />
    </>
  );
}

test("a party's link with code anywhere in its words keeps them, painted and projected alike", async () => {
  const agent = `dispatch://agent/${SESSION}`;
  const markdown = `Ask [\`@x\`](${agent}), [\`@y\` too](${agent}) and [@z \`now\`](${agent}) here.`;
  const written = "Ask @x, @y too and @z now here.";
  const view = draw(<PaintedAndProjected markdown={markdown} />, clientWithParties());
  try {
    await waitFor(() => expect(words(view.getByTestId("painted"))).toBe(written));
    await waitFor(() => expect(view.getByTestId("line").textContent).toBe(written));
    expect(within(view.getByTestId("painted")).queryAllByText(/Planner now/)).toHaveLength(0);
  } finally {
    view.unmount();
  }
});

test("a party's link whose words are all under one formatting reads as its current name", async () => {
  const agent = `dispatch://agent/${SESSION}`;
  const markdown = `Ask [**@Old**](${agent}), *[@Old](${agent})* and ~~cc [@Old](${agent}) now~~ here.`;
  const drawn = "Ask @Planner now, @Planner now and cc @Planner now now here.";
  const view = draw(<PaintedAndProjected markdown={markdown} />, clientWithParties());
  try {
    await waitFor(() => expect(words(view.getByTestId("painted"))).toBe(drawn));
    const painted = view.getByTestId("painted");
    expect(painted.querySelector("a strong")?.textContent).toBe("@Planner now");
    expect(painted.querySelector("a em")?.textContent).toBe("@Planner now");
    expect(within(painted).getAllByRole("link", { name: "@Planner now" })).toHaveLength(3);
    await waitFor(() => expect(view.getByTestId("line").textContent).toBe(drawn));
  } finally {
    view.unmount();
  }
});

test("a party's link whose words are formatted in part keeps them, painted and projected alike", async () => {
  const agent = `dispatch://agent/${SESSION}`;
  const markdown = `Ask [@Old **name**](${agent}), [*@Old* name](${agent}) and [@Old ~~name~~](${agent}) here.`;
  const written = "Ask @Old name, @Old name and @Old name here.";
  const view = draw(<PaintedAndProjected markdown={markdown} />, clientWithParties());
  try {
    await waitFor(() => expect(words(view.getByTestId("painted"))).toBe(written));
    await waitFor(() => expect(view.getByTestId("line").textContent).toBe(written));
    expect(within(view.getByTestId("painted")).queryAllByText(/Planner now/)).toHaveLength(0);
  } finally {
    view.unmount();
  }
});

test("a party's link whose words a hard break cuts keeps them, painted and projected alike", async () => {
  const agent = `dispatch://agent/${SESSION}`;
  const markdown = `Ask [@Old\\\nname](${agent}) and [@Old](${agent}) here.`;
  const view = draw(<PaintedAndProjected markdown={markdown} />, clientWithParties());
  try {
    const painted = view.getByTestId("painted");
    await waitFor(() => expect(words(painted)).toBe("Ask @Oldname and @Planner now here."));
    expect(
      within(painted)
        .getAllByRole("link")
        .map((link) => link.textContent)
    ).toEqual(["@Old", "name", "@Planner now"]);
    await waitFor(() =>
      expect(view.getByTestId("line").textContent).toBe("Ask @Old name and @Planner now here.")
    );
  } finally {
    view.unmount();
  }
});

test("a party picked by a name holding formatting characters reads as its current name after a rename", async () => {
  const markdown = `Ask ${partyLink("fix *the* cache", `dispatch://agent/${SESSION}`)} now.`;
  const view = draw(<PaintedAndProjected markdown={markdown} />, clientWithParties());
  try {
    const painted = view.getByTestId("painted");
    await within(painted).findByRole("link", { name: "@Planner now" });
    expect(words(painted)).toBe("Ask @Planner now now.");
    await waitFor(() => expect(view.getByTestId("line").textContent).toBe("Ask @Planner now now."));
  } finally {
    view.unmount();
  }
});

const documented: IssueReferenceSummary = {
  ...summary,
  documents: [
    { id: "spec", kind: "doc", latest_version: 1, name: "Spec.md", primary: true, slug: "spec" },
    {
      id: "artifact-shot",
      kind: "image",
      latest_version: 1,
      name: "shot.png",
      primary: false,
      slug: "shot-png",
    },
  ],
};

function formattingIn(element: Element): string[] {
  return Array.from(
    element.querySelectorAll("strong, em, del, code"),
    (mark) => `${mark.tagName}:${mark.textContent}`
  ).sort();
}

function ownWords(element: Element): (string | null)[] {
  return Array.from(element.childNodes)
    .filter((node) => node.nodeType === Node.TEXT_NODE)
    .map((node) => node.textContent);
}

function wordsBefore(element: Element, image: Element): string {
  const walker = document.createTreeWalker(element, NodeFilter.SHOW_TEXT);
  let before = "";
  for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
    if ((node.compareDocumentPosition(image) & Node.DOCUMENT_POSITION_FOLLOWING) !== 0) {
      before += node.textContent ?? "";
    }
  }
  return before;
}

test("a link whose words hold a mark is one link with its words and marks", async () => {
  spies.push(
    spyOn(api, "getIssueSummary").mockImplementation(async (key) => {
      if (key === "CORE-1") {
        return documented;
      }
      throw new ApiError(404, { code: "NOT_FOUND", error: "no issue" });
    })
  );
  const client = clientWithIssue();
  client.setQueryData(["issue-summary", "CORE-1"], documented);
  const marked = [
    { marks: ["STRONG:spec"], plain: ["the ", " rule"], written: "[the **spec** rule]" },
    { marks: ["EM:spec"], plain: ["the ", " rule"], written: "[the *spec* rule]" },
    { marks: ["DEL:spec"], plain: ["the ", " rule"], written: "[the ~~spec~~ rule]" },
    { marks: ["CODE:spec"], plain: ["the ", " rule"], written: "[the `spec` rule]" },
    { marks: ["STRONG:the"], plain: [" spec rule"], written: "[**the** spec rule]" },
    { marks: ["STRONG:rule"], plain: ["the spec "], written: "[the spec **rule**]" },
    {
      marks: ["EM:spec", "STRONG:spec"],
      plain: ["the ", " rule"],
      written: "[the ***spec*** rule]",
    },
  ];
  const read: { marks: string[]; plain: (string | null)[]; written: string }[] = [];
  for (const { written } of marked) {
    const view = draw(
      <PaintedAndProjected markdown={`${written}(dispatch://CORE-1/spec)`} />,
      client
    );
    try {
      const painted = view.getByTestId("painted");
      await waitFor(() => {
        expect(painted.querySelector("[data-dispatch-ref]")).not.toBeNull();
        expect(words(painted)).toBe("the spec rule");
      });
      const links = painted.querySelectorAll("a");
      expect(
        links.length,
        `the marked link ${written} was drawn as ${links.length} links: ${painted.innerHTML}`
      ).toBe(1);
      const [link] = links;
      if (link === undefined) throw new Error(`the marked link ${written} drew no link`);
      expect(link.textContent).toBe("the spec rule");
      expect(link).toHaveAttribute("href", "/issues/CORE-1/spec");
      expect(painted.querySelectorAll("[data-dispatch-ref]")).toHaveLength(1);
      read.push({ marks: formattingIn(link), plain: ownWords(link), written });
      await waitFor(() => expect(view.getByTestId("line").textContent).toBe("the spec rule"));
    } finally {
      view.unmount();
    }
  }
  expect(read, "the marks and the plain words of each marked link").toEqual(marked);

  const missing = draw(
    <PaintedAndProjected markdown="[the **spec** rule](dispatch://CORE-404/spec)" />,
    client
  );
  try {
    const painted = missing.getByTestId("painted");
    await waitFor(() =>
      expect(painted.querySelectorAll("[data-dispatch-missing]")).toHaveLength(1)
    );
    const links = within(painted).queryAllByRole("link");
    expect(links.length, `the missing link was drawn as ${painted.innerHTML}`).toBe(0);
    const unlinked = painted.querySelector("[data-dispatch-missing]");
    expect(unlinked?.textContent).toBe("the spec rule");
    expect(
      unlinked === null ? [] : formattingIn(unlinked),
      `the missing link's words: ${painted.innerHTML}`
    ).toEqual(["STRONG:spec"]);
    await waitFor(() => expect(missing.getByTestId("line").textContent).toBe("the spec rule"));
  } finally {
    missing.unmount();
  }

  const picture = draw(
    <PaintedAndProjected markdown="[the **shot** picture](dispatch://CORE-1/artifact/shot-png@v1)" />,
    client
  );
  try {
    const painted = picture.getByTestId("painted");
    await waitFor(() => expect(painted.querySelectorAll("img")).toHaveLength(1));
    const links = painted.querySelectorAll("a");
    expect(
      links.length,
      `the marked link to a picture was drawn as ${links.length} links: ${painted.innerHTML}`
    ).toBe(1);
    const [link] = links;
    const thumbnail = link?.querySelector("img");
    if (link === undefined || thumbnail === null || thumbnail === undefined) {
      throw new Error(`the picture's thumbnail is outside its link: ${painted.innerHTML}`);
    }
    expect(link).toHaveAttribute("href", "/issues/CORE-1/artifacts/shot-png?v=1");
    expect(words(link)).toBe("the shot picture");
    expect(formattingIn(link), `the marks of the link to a picture: ${link.innerHTML}`).toEqual([
      "STRONG:shot",
    ]);
    expect(
      wordsBefore(link, thumbnail),
      `the thumbnail stands after words: ${link.innerHTML}`
    ).toBe("");
    await waitFor(() => expect(picture.getByTestId("line").textContent).toBe("the shot picture"));
  } finally {
    picture.unmount();
  }
});
