import { afterEach, beforeAll, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, waitFor, within } from "@testing-library/react";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";
import { graphNode } from "../../__tests__/graph-fixture";
import { statesOf } from "../../__tests__/registry-states";
import { ApiError, api } from "../../api/client";
import type {
  Agent,
  AgentStateRow,
  AskRead,
  IssueCollaborators,
  IssueReferenceSummary,
  MyReplyRow,
} from "../../api/types";
import { DismissControl, RowDismissContext } from "../inbox/DismissControl";
import { ThreadTitle } from "../inbox/ThreadTitle";
import { MarkdownBody, MarkdownBodyNames } from "./MarkdownBody";
import { MarkdownPreviewNames } from "./MarkdownPreview";
import { useMarkdownHeadline, warmMarkdownRenderer } from "./markdown-engine";
import { markdownWorkerThreshold } from "./markdown-worker-threshold";
import { partyLink } from "./party-mention";
import { PlainText, usePlainHeadline } from "./plain-text";
import { WordedLinksMarked } from "./RefLink";
import { ReferenceHostIs } from "./reference-host";
import { ReferenceReadsHeld } from "./reference-reads-held";
import { EarlyReferenceScope } from "./reference-target";
import { shortForm } from "./routes";
import { WHOLE_TEXT } from "./task-comments";
import type { TextSource } from "./text-references";

// The rows draw through the shared renderer, whose Markdown engine loads lazily, and they run in
// random order, so the file loads the engine before its first row, whichever row that is.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

/**
 * The one naming rule and the four host shapes, read on a painted body and on the plain-text
 * projection beside it. Every row here names CORE-1, whose summary the cache already holds, so
 * what is being read is how the rule draws a resolved reference - never whether it resolves.
 */

const summary: IssueReferenceSummary = {
  documents: [],
  key: "CORE-1",
  project: "CORE",
  status: "in_progress",
  title: "Fix the thing",
};

/** A query client holding CORE-1's summary, so every reference below resolves at once. */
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

/** The accessible name of a bare reference to CORE-1 once its summary is read: its key, its
 *  status's words and its title, which the line itself never draws. */
const CORE_1_NAME = "CORE-1, In progress, Fix the thing";

/** Expects `element` to draw CORE-1 as its status mark then its key, on one line, and never its
 *  title: the mark names the status, and the key is the only text drawn. */
function expectMarkAndKey(element: Element | null): void {
  const mark = element?.querySelector("svg[data-status-glyph]");
  expect(mark).toHaveAttribute("aria-label", "In progress");
  expect(mark).toHaveAttribute("data-status-glyph", "◐");
  expect(mark?.parentElement).toHaveClass("whitespace-nowrap");
  expect(element?.textContent?.trim()).toBe("CORE-1");
}

// R8's first case, for an issue: an address standing on its own reads as the issue's status mark
// and its key, and the element it renders into names it by its key, its status and its title.
test("an address standing on its own reads as the issue's status mark and its key", async () => {
  const view = draw(
    <MarkdownBody taskComments={WHOLE_TEXT} markdown="Tied to dispatch://CORE-1 here." />
  );
  try {
    const link = await within(view.container).findByRole("link", { name: CORE_1_NAME });
    expect(link).toHaveAttribute("href", "/issues/CORE-1");
    expectMarkAndKey(link);
  } finally {
    view.unmount();
  }
});

// A body far from the screen holds its references (`ReferenceReadsHeld`): it mounts no portal
// for them, and each reads as the words its author wrote rather than as an empty link. Once the
// hold ends each reference is drawn by its portal, as on any other body, with none of its words
// drawn twice.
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

// R8's second case: a link whose words are its own address - the form a document stores a
// Markdown autolink in - reads as the bare address does.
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

// R8's third case, the only one that keeps its words: a link whose words differ from its address
// keeps those words. The link still works and still carries the reference, so its hover card is
// the same card; the issue's status mark goes before the words, and its name is the mark's words
// and the author's.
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

// A worded link to an issue draws the issue's status mark before the words its author wrote, once
// the issue's summary is read; until then the words stand alone, with no mark.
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
    const mark = drawn.firstElementChild;
    expect(mark?.matches("svg[data-status-glyph]")).toBeTrue();
    expect(mark).toHaveAttribute("aria-label", "In progress");
    expect(words(drawn)).toBe("the rollout plan");
  } finally {
    view.unmount();
  }
});

// A surface that keeps a worded link exactly as its author wrote it - the new issue page's rows -
// says so once (`WordedLinksMarked`): there a worded link to an issue draws its words with no
// status mark, even once the issue is read, while a bare address beside it still draws the mark
// and the key.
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

// The address of an issue's tab reads as the issue, its status mark and its key, by its
// `dispatch://` address and by its dashboard address alike. The Spec tab names a document of the
// issue, so it keeps its name and draws no mark.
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
    // A tab's `dispatch://` address is read as the issue's own, so it opens the issue.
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

// R8 for an address that names nobody: a login written in any other form than a stored one is
// no node, so the words the writer wrote stand with no link at all. A `dispatch://` href opens
// no page in any browser, so the worded case is dropped as the bare one already is.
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

// The plain-text projection reads the same reference the painted line reads, and names an issue
// by its key alone, with no status and no title: a label and the line beside it never say two
// different things.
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

/** The session a mention below names, as the registry lists it now: renamed since the mention
 *  was written as `@Old name`. */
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

/** The session holding the reviewer role, as the registry lists it: a role reference is named
 *  while a session it lists holds the role. */
const reviewing: Agent = {
  ...renamed,
  dir: "/workspaces/reviewer",
  roles: ["reviewer"],
  session_id: "01a1058e-f14f-7684-87eb-3dc885955552",
  title: "Reviewer",
};

/** A session the registry lists past its live window, holding the watcher role: an unresponsive
 *  session keeps its roles, and the server delivers a role's mention to it. */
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

// R4: a party's mention reads as the mention sign and the party's current name, a hand-written
// one as much as a picked one, so a session renamed since reads as it is called now. A worded
// link to the same party with no sign keeps its author's words (R8), and an `@` and a word with
// no link around it is no reference at all (R10). A session's live page names no node in the
// shared grammar (`pageRoutes` reads issue, document and agent-document pages alone), so a link
// to it is an ordinary link in its author's words, whatever they start with.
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

// R5 and R8: a bare person reads as their login, with no link, where Dispatch knows the login;
// a login it does not know is the words written. A person's mention reads as the sign and the
// login. A bare role a session in the registry holds reads as its token, linked to its page.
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
    // A count and an identity check, never a comparison of elements, which on a failure would
    // format the whole document.
    const links = within(view.container).getAllByRole("link");
    expect(links).toHaveLength(1);
    expect(links[0] === role).toBe(true);
  } finally {
    view.unmount();
  }
});

// R5 and R8 for a login GFM would cut: a person's login is an email address, and GFM's transform
// starts an email after a dot or a hyphen in its local part, which drew `dispatch://person/john.`
// and a link to `mailto:doe@example.com`. The engine keeps the address whole
// (`@legion/proof-editor`'s `whole-addresses.ts`), so it names the person and reads as their login,
// with no link and no mail address anywhere in the line.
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

// R5 and R8, by the one rule of a known role (`role-holders.ts`), which the picker's role rows
// follow: a role a session the registry lists holds is named and linked, whether that session is
// live or unresponsive, as the server delivers to either. A text that names no record is on no
// issue, so no collaborators record a role for it, and a role no listed session holds reads as
// the words its writer wrote, with no link - bare or as a mention - as an unknown person does.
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
    // A count and an identity check, as above, so a failure formats no element.
    const links = within(view.container).getAllByRole("link");
    expect(links).toHaveLength(2);
    expect(links[0] === role).toBe(true);
    expect(links[1] === unresponsive).toBe(true);
  } finally {
    view.unmount();
  }
});

// The plain-text projection reads parties as the painted line does: a mention as the sign and
// the current name, an author's own words as they are - a link to a session's live page among
// them, as the painted line keeps it - a role as its token and a known person as their login.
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

// A mention's `@` is words its writer wrote, never code: a party's link whose words are all code
// is a worded link like any other, and keeps its words in the painted line and in the
// plain-text projection alike, rather than reading as the party's name in one and as code in
// the other.
test("a party's link whose words are code keeps them, painted and projected alike", async () => {
  const markdown = `Ask [\`@x\`](dispatch://agent/${SESSION}) now.`;
  const painted = draw(
    <MarkdownBody taskComments={WHOLE_TEXT} markdown={markdown} />,
    clientWithParties()
  );
  const projected = draw(
    <PlainText taskComments={WHOLE_TEXT} markdown={markdown}>
      {(text) => <span data-testid="code-line">{text ?? ""}</span>}
    </PlainText>,
    clientWithParties()
  );
  try {
    // The session's title is in the cache, so the name is drawn by the time the link is.
    await waitFor(() =>
      expect(painted.container.querySelector(`a[href="/agents/${SESSION}/live"]`)).not.toBeNull()
    );
    expect(words(painted.container)).toBe("Ask @x now.");
    await waitFor(() => expect(projected.getByTestId("code-line").textContent).toBe("Ask @x now."));
  } finally {
    painted.unmount();
    projected.unmount();
  }
});

/** `markdown`'s first line alone, as the projection reads it for a caller that asks for it
 *  (`usePlainHeadline`'s `firstLine`), which a node's line on the new issue page does. */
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

// The projection reads the whole text unless its caller asks for the first line alone, which a
// node's line on the new issue page does: the line is read from the parsed document, so its
// references are still named, and nothing after the first line is drawn or has its references
// named. A heading's line and a list's first line read the same way, and so does a block of
// HTML: its first line reads as its literal characters, which is how the projection draws HTML.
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
    // A line that holds no words - an image alone, a hard break - is passed over, a table's
    // first row reads whole, and a code block's first line is its first line that holds words.
    await waitFor(() =>
      expect(view.getByTestId("image").textContent).toBe("The priority keeps one build.")
    );
    await waitFor(() => expect(view.getByTestId("break").textContent).toBe("After a hard break"));
    await waitFor(() => expect(view.getByTestId("table").textContent).toBe("Name Owner"));
    await waitFor(() => expect(view.getByTestId("code").textContent).toBe("first code"));
    // A block of HTML is one node holding all of its lines, and its first line is its first
    // line's literal characters, as the projection draws them: never blank, and never the
    // lines after it.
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

// Shape 2: inside a link or a button there is no link of its own. The words and the reference
// stay - the hover card is still the card - and the host is what a click follows.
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

// Shape 4: a suggestion's replacement shows the exact characters it swaps, so no title is drawn
// over a reference there - the reader has to see what accepting it would write.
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

// The Inbox's own line is drawn by the renderer, not stripped by a regular expression: the
// heading's words format as the thread formats them, and no syntax is left standing.
test("an Inbox thread title draws its line through the renderer", async () => {
  const view = draw(<ThreadTitle className="text-sm" thread={threadRow} />);
  try {
    await waitFor(() =>
      expect(view.container.querySelector("strong")?.textContent).toBe("behind a flag")
    );
    expect(words(view.container)).toBe("Ship behind a flag, or wait?");
    // One line, never the heading's own block.
    expect(view.container.querySelector("h1, h2, h3, p, ul")).toBeNull();
  } finally {
    view.unmount();
  }
});

/** The spies a row put on the API client, taken off again once it ends. */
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

/** The comment a row below is the text of: its document declares the ask above as `q2`. */
const COMMENT: TextSource = { id: "comment-1", issue: "CORE-1", kind: "comment" };

/** An ask of CORE-1 whose question is `Ship it?`, as its own read answers it. */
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

/** Answers the three reads the ask is reached through: its own, the graph read that resolves
 *  its id written short, and the question map of the comment above. */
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

/** A text's plain-text projection, drawn where a row can read it. */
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

/** A text's projection by a reader that holds no names for its references. A title drawn over a
 *  record's text is not this reader: it says it reads none (`ReferenceNaming.readsNone`), and
 *  its `dispatch://` references read as their short forms (`markdown-surfaces.test.tsx`). */
function Headline({ markdown }: { markdown: string }): ReactNode {
  return (
    <span data-testid="headline">
      {useMarkdownHeadline(undefined, 200, WHOLE_TEXT, markdown)?.text}
    </span>
  );
}

/** CORE-1's implementer role, which no session the registry lists holds. */
const STOPPED_ROLE = "legion-p-core-1-implementer";

/** An issue's collaborators as Dispatch answers them: CORE-1's record its implementer, whose
 *  session has stopped, and any other issue's record no Legion role. */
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

/** Answers each issue's collaborators read with `answer`, and hands back the spy. */
function answerCollaborators(answer: (key: string) => IssueCollaborators = collaboratorsOf) {
  const read = spyOn(api, "getIssueCollaborators").mockImplementation(async (key) => answer(key));
  spies.push(read);
  return read;
}

// A role is known while a session the registry lists holds it, or while the
// collaborators of the issue the record is on record it (`role-holders.ts`): the issue's stopped
// roles, which the picker offers under "Not running". Such a role reads as its token, linked to
// its page, bare and as a mention, and the plain-text projection names it the same way, though
// no session holds it.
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

// A role whose recorded session runs on without it: the registry lists that session, live, and it
// claims no role, so nobody holds the role, and the collaborators still record it. It is known all
// the same and reads as its token, linked - the one rule the picker offers it by, under "Not
// running" (`useRefPicker.test.tsx`, "the picker offers a recorded role whose session is live and
// claims no role").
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

// The rule's other side: a role neither answer records is no target, and reads as the words its
// writer wrote. That is a role CORE-1's collaborators do not record, on a record of CORE-1. It is
// also CORE-1's stopped role on a record of CORE-2, whose collaborators do not record it, and on
// a record on no issue, which reads no collaborators at all.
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
          source={{ id: "comment-2", issue: "CORE-2", kind: "comment" }}
        />
      </div>
      <div data-testid="no-issue">
        <MarkdownBody
          taskComments={WHOLE_TEXT}
          markdown={`Ask dispatch://role/${STOPPED_ROLE}.`}
          source={{ id: "message-2", issue: undefined, kind: "message" }}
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

// A role a listed session holds is known by the registry alone, so a record of an issue reads
// no collaborators for it: they are read only for a role the registry answered no holder for.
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

function EarlyRoleLine(): ReactNode {
  return usePlainHeadline(undefined, "Ask dispatch://role/reviewer.", {
    source: COMMENT,
    taskComments: WHOLE_TEXT,
  }).reads;
}

test.each(["body", "preview", "plain"] as const)(
  "the shared early %s role rule reads the record's collaborators before the scoped answer",
  async (shape) => {
    const client = clientWithParties();
    const pending = Promise.withResolvers<AgentStateRow[]>();
    const states = spyOn(api, "listAgentStates").mockReturnValue(pending.promise);
    spies.push(states);
    const read = answerCollaborators();
    const markdown = "Ask dispatch://role/reviewer.";
    const view = draw(
      <EarlyReferenceScope.Provider value={true}>
        {shape === "body" ? (
          <MarkdownBodyNames markdown={markdown} source={COMMENT} taskComments={WHOLE_TEXT} />
        ) : shape === "preview" ? (
          <MarkdownPreviewNames markdown={markdown} source={COMMENT} />
        ) : (
          <EarlyRoleLine />
        )}
      </EarlyReferenceScope.Provider>,
      client
    );
    try {
      await waitFor(() => {
        expect(states).toHaveBeenCalledTimes(1);
        expect(read).toHaveBeenCalledWith("CORE-1");
      });
      // No scoped response has arrived: the stored-role read runs beside it, not after it.
      expect(read).toHaveBeenCalledTimes(1);
      await act(async () => {
        pending.resolve([]);
        await pending.promise;
      });
    } finally {
      view.unmount();
      client.clear();
      pending.resolve([]);
    }
  }
);

test.each(["body", "preview"] as const)(
  "the early %s reader distinguishes a whole text's one leading mark from a piece",
  async (shape) => {
    const read = spyOn(api, "getIssueSummary").mockResolvedValue({
      ...summary,
      key: "CORE-2",
    });
    spies.push(read);
    for (const [markdown, wholeText, keys] of [
      ["\ufeffCORE-2", false, []],
      ["\ufeffCORE-2", true, ["CORE-2"]],
      ["\ufeff\ufeffCORE-2", true, []],
    ] as const) {
      read.mockClear();
      const client = clientWithIssue();
      const view = draw(
        shape === "body" ? (
          <MarkdownBodyNames markdown={markdown} taskComments={WHOLE_TEXT} wholeText={wholeText} />
        ) : (
          <MarkdownPreviewNames markdown={markdown} wholeText={wholeText} />
        ),
        client
      );
      try {
        await act(async () => {});
        expect(
          read.mock.calls.map(([key]) => key),
          `${markdown}, wholeText=${wholeText}`
        ).toEqual([...keys]);
      } finally {
        view.unmount();
        client.clear();
      }
    }
  }
);

// Only the readers that draw nothing are rows. A mounted body or preview whose parse is still
// owed draws its literal source, front matter and a typed opener's line included, and links the
// references that source cites (`useRenderedMarkdown`), so it reads what these exclusions leave
// out until the parse answers.
test.each(["body names", "preview names"] as const)(
  "the %s reader keeps BOM-aware markdown exclusions before any parse answers",
  async (shape) => {
    for (const [name, text, wholeText, roles] of [
      ["front matter", "\ufeff---\nrole: dispatch://role/reviewer\n---\n", true, []],
      ["typed opener", '\ufeff:::callout{title="dispatch://role/reviewer"}\nBody\n:::\n', true, []],
      [
        "second front-matter mark",
        "\ufeff\ufeff---\nrole: dispatch://role/reviewer\n---\n",
        true,
        ["reviewer"],
      ],
      [
        "second typed-opener mark",
        '\ufeff\ufeff:::callout{title="dispatch://role/reviewer"}\nBody\n:::\n',
        true,
        ["reviewer"],
      ],
      [
        "front-matter piece",
        "\ufeff---\nrole: dispatch://role/reviewer\n---\n",
        false,
        ["reviewer"],
      ],
      [
        "typed-opener piece",
        '\ufeff:::callout{title="dispatch://role/reviewer"}\nBody\n:::\n',
        false,
        ["reviewer"],
      ],
      [
        "a code block's comment before a visible party",
        "\ufeff~~~\n<!--\n~~~\n\ndispatch://role/reviewer\n",
        true,
        ["reviewer"],
      ],
    ] as const) {
      const states = spyOn(api, "listAgentStates").mockResolvedValue([]);
      spies.push(states);
      const stored = answerCollaborators();
      const client = clientWithIssue();
      const markdown = `${text}\n\n${"x".repeat(markdownWorkerThreshold)}`;
      const view = draw(
        <EarlyReferenceScope.Provider value={true}>
          {shape === "body names" ? (
            <MarkdownBodyNames
              markdown={markdown}
              source={COMMENT}
              taskComments={WHOLE_TEXT}
              wholeText={wholeText}
            />
          ) : (
            <MarkdownPreviewNames markdown={markdown} source={COMMENT} wholeText={wholeText} />
          )}
        </EarlyReferenceScope.Provider>,
        client
      );
      try {
        await act(async () => {});
        expect(
          states.mock.calls.map(([sessions, namedRoles]) => ({ roles: namedRoles, sessions })),
          name
        ).toEqual(roles.length === 0 ? [] : [{ roles: ["reviewer"], sessions: [] }]);
        expect(stored.mock.calls, name).toEqual(roles.length === 0 ? [] : [["CORE-1"]]);
      } finally {
        view.unmount();
        client.clear();
        states.mockRestore();
        stored.mockRestore();
      }
    }
  }
);

// A collaborators answer made while Legion's registry did not answer (`legion_registry:
// "unavailable"`) records no Legion role of anyone, so it says nothing about this one: the role
// keeps its link in the words its writer wrote, as it does while any read is out, rather than
// reading as a target Dispatch answered does not exist.
test("a role keeps its link in its words while Legion's record of the issue cannot be read", async () => {
  const unavailable = (key: string): IssueCollaborators => ({
    ...collaboratorsOf(key),
    agents: [],
    legion_registry: "unavailable",
  });
  answerCollaborators(unavailable);
  const client = clientWithParties();
  // Answered before the body mounts, so its first commit already reads it.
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

// R8 in the projection: an address Dispatch answers does not exist is the words its writer
// wrote, bare or as its own link's words, as the painted line reads it - never its short form,
// which would pass for a name.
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

// The projection reads every form the painted line reads, and names each as it does: an issue
// key and a dashboard address as the issue's key, which the painted line draws after the issue's
// status mark, and an id written short as the record it names, an ask by its citation.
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

// A reader that holds no facts for a form writes it as its author did, as a rendered body draws
// the words of a link whose title has not resolved: even a `dispatch://` address stays as
// written while nothing has named it, and a line that names no record reads a `#id` as written,
// since only a record's document declares one.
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

// A session Dispatch holds a record of that has no title has no name to draw: its bare address
// is the words its writer wrote, linked in the painted line and written out in the projection.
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

// The painted line links no reference a link's words hold (`RefLink.tsx`'s `linkPassReads`), so
// the projection names none there: the words are the author's, and the same address after the
// link is named, as the issue's key.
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

// A `#id` is declared by the document of the record a text is, so the Inbox's label names one
// because it says which record its subject is, as the row's own line does (`ThreadTitle`); the
// same subject projected with no record named keeps the `#id`.
test("a #id in an Inbox thread subject projects as its question where the row names its record", async () => {
  answerTheAsk();
  const thread = { ...threadRow, subject: "Decide #q2 now" } as MyReplyRow;
  const view = draw(
    <RowDismissContext.Provider value={{ dismiss: () => {}, pending: new Set(), show: "inbox" }}>
      <DismissControl shown thread={thread} />
      <Line markdown={thread.subject} />
    </RowDismissContext.Provider>
  );
  try {
    await waitFor(() =>
      expect(view.getByRole("button").getAttribute("aria-label")).toBe(
        "Dismiss: Decide Ship it? now"
      )
    );
    expect(view.getByTestId("line").textContent).toBe("Decide #q2 now");
  } finally {
    view.unmount();
  }
});

// Markdown drops the backslash of an escaped `\#q2`, so the words hold a `#q2` the source never
// wrote. The painted line links only what the source cites, and the projection is held to the
// same: the escaped one stays its words in both, beside the one written plain, which is named.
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

// A mention's sign may be written escaped: Markdown reads `\@` as `@`, so the link is the
// mention it reads as, in the painted line and the projection - and in a draft's chips, which
// read the same words through the parse (`parsed-references.ts`, `party-references.test.ts`).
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

// A session Dispatch holds a record of that has no title has no name for a mention to read as.
// Its mention reads as the mention sign and the session's short form - never as the words its
// writer chose, which would pass for a current name - in the painted line, where it is still
// the link to the session, and in the projection alike.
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

/** A text drawn as a painted body and as its plain-text projection, side by side. */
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

// The formatting rule every reader of a record applies (`@legion/contracts`'s
// `dispatch-mentions.ts`), in its three cases, painted and projected alike. First: code anywhere
// in a link's words keeps the words - all of them code, code that opens them, or code after the
// sign.
test("a party's link with code anywhere in its words keeps them, painted and projected alike", async () => {
  const agent = `dispatch://agent/${SESSION}`;
  const markdown = `Ask [\`@x\`](${agent}), [\`@y\` too](${agent}) and [@z \`now\`](${agent}) here.`;
  const written = "Ask @x, @y too and @z now here.";
  const view = draw(<PaintedAndProjected markdown={markdown} />, clientWithParties());
  try {
    await waitFor(() => expect(words(view.getByTestId("painted"))).toBe(written));
    await waitFor(() => expect(view.getByTestId("line").textContent).toBe(written));
    // The session's title is in the cache: no link draws it. A count, so a failure formats no
    // element.
    expect(within(view.getByTestId("painted")).queryAllByText(/Planner now/)).toHaveLength(0);
  } finally {
    view.unmount();
  }
});

// Second: emphasis, strong or strikethrough over all of a link's words is the same record as
// that formatting around the link, so the link is still a mention, drawn in that formatting -
// written inside the brackets, around the link, or around the sentence.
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

// Third: formatting over some of a link's words makes them the author's words. Proof's schema
// draws strong, emphasis and strikethrough inside a link, so such a link is painted as one anchor
// holding its words with their formatting, and the painted line keeps them as they were written.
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

// A hard break among a link's words cuts them as formatting over a part of them does, so they
// are the author's words. The break holds no link, so Proof paints such a link as an anchor on
// each side of it, and the projection reads a run of text on each side; each reads the two as
// the one link they are. The plain mention beside it shows the party's name has been read.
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

// A session picked while its title held a formatting character, then renamed: the pick wrote the
// title as literal words (`partyLink`), so the formatting covers no part of them, and the link is
// the mention it was picked as, which reads as the session's current name, painted and projected
// alike.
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

/** CORE-1's summary with its spec and a picture among its documents, so a link to either
 *  resolves at once. */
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

/** The formatting inside `element`, each element as its tag and its words. Sorted, so two marks
 *  over the same words read the same whichever of them the painter draws outside the other. */
function formattingIn(element: Element): string[] {
  return Array.from(
    element.querySelectorAll("strong, em, del, code"),
    (mark) => `${mark.tagName}:${mark.textContent}`
  ).sort();
}

/** The words `element` holds outside every element inside it: the words no mark covers. */
function ownWords(element: Element): (string | null)[] {
  return Array.from(element.childNodes)
    .filter((node) => node.nodeType === Node.TEXT_NODE)
    .map((node) => node.textContent);
}

/** The words a reader meets in `element` before `image`, in document order. */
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

// Proof's schema ranks `link` first, so the painter draws a link whose words hold a mark as one
// anchor around all of its words, each mark inside it over its own words. Words formatted in part
// are their author's, so the link is one link holding them with their marks, painted, and
// its projection is its words. The same link to a target that does not exist is those words with
// their marks and no link, and one to a picture draws its thumbnail before them, inside the link.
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
  // Each form's marks and plain words are read, then held to their expectation together, so a
  // failure shows every form whose marks are not the author's, not only the first.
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
