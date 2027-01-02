import { afterEach, beforeAll, beforeEach, expect, spyOn, test } from "bun:test";
import type { CommentRead } from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";
import { displayTree, snippetTree } from "../../__tests__/display-trees";
import { type IssueWithDocuments, linkedIssues } from "../../__tests__/linked-issues";
import { TEST_ORIGIN } from "../../__tests__/register-dom";
import { ApiError, api } from "../../api/client";
import { NoTooltips } from "../issue-page/NoTooltips";
import { Publisher, publishedNames } from "../issue-page/projection-fixture";
import { RowText } from "../issue-page/RowText";
import { Avatar } from "./AgentName";
import { MarkdownBody } from "./MarkdownBody";
import { MarkdownPreview } from "./MarkdownPreview";
import { warmMarkdownRenderer } from "./markdown-engine";
import { PlainText } from "./plain-text";
import type { CitedPost } from "./post-citation";
import { ReferenceNamesProvider } from "./reference-names";
import { WHOLE_TEXT } from "./task-comments";
import { textSourceOf } from "./text-references";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const COMMENT_ID = "3c4d5e6f-7a8b-4c9d-8e0f-1a2b3c4d5e6f";
const COMMENT = `dispatch://CORE-1/comment/${COMMENT_ID}`;
const COMMENT_PAGE = `${TEST_ORIGIN}/issues/CORE-1/comments/${COMMENT_ID}`;
const CITATION = "CORE-1 · comment by alice";
const PERSON = "dispatch://person/dana@example.test";

const COMMENT_BODY = "Hold the deploy until the mirror replays the whole ledger.";

const CORE_1: IssueWithDocuments = {
  documents: [],
  key: "CORE-1",
  status: "in_progress",
  title: "Replay the mirror",
};

function commentRead(): CommentRead {
  return {
    comment: {
      anchor: null,
      answers: null,
      artifact_id: null,
      ask_id: null,
      author: { id: "alice", kind: "user" },
      body: COMMENT_BODY,
      body_tree: displayTree(COMMENT_BODY),
      created_at: "2026-11-01T00:00:00Z",
      deleted_at: null,
      deleted_by: null,
      deliveries: [],
      edited_at: null,
      id: COMMENT_ID,
      issue_key: "CORE-1",
      mentions: [],
      reply_block: null,
      reply_to: null,
      resolved: false,
      resolved_at: null,
      resolved_by: null,
      suggestion: null,
      turn: null,
    },
    replies: [],
  } as unknown as CommentRead;
}

const spies: { mockRestore(): void }[] = [];

beforeEach(() => {
  spies.push(
    spyOn(api, "getComment").mockResolvedValue(commentRead()),
    spyOn(linkedIssues, "read").mockResolvedValue(CORE_1),
    spyOn(api, "getReferences").mockRejectedValue(
      new ApiError(404, { code: "NOT_FOUND", error: "no block" })
    ),
    spyOn(api, "listUsers").mockResolvedValue([{ login: "dana@example.test" }])
  );
});

afterEach(() => {
  document.getSelection()?.removeAllRanges();
  for (const spy of spies.splice(0)) {
    spy.mockRestore();
  }
});

function page(content: ReactNode) {
  return render(
    <QueryClientProvider
      client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
    >
      <MemoryRouter>{content}</MemoryRouter>
    </QueryClientProvider>
  );
}

function body(markdown: string) {
  return page(<MarkdownBody taskComments={WHOLE_TEXT} markdown={markdown} />);
}

function paragraph(container: HTMLElement, n = 0): HTMLParagraphElement {
  const found = container.querySelectorAll("p")[n];
  if (found === undefined) {
    throw new Error(`The body drew no paragraph ${n}.`);
  }
  return found;
}

function copy(range: Range) {
  const selection = document.getSelection();
  if (selection === null) {
    throw new Error("The page has no selection.");
  }
  selection.removeAllRanges();
  selection.addRange(range);
  const start =
    range.startContainer instanceof Element
      ? range.startContainer
      : range.startContainer.parentElement;
  const clipboardData = new DataTransfer();
  const event = new ClipboardEvent("copy", { bubbles: true, cancelable: true, clipboardData });
  start?.dispatchEvent(event);
  return {
    html: clipboardData.getData("text/html"),
    prevented: event.defaultPrevented,
    text: clipboardData.getData("text/plain"),
    types: [...clipboardData.types],
  };
}

function whole(node: Node): Range {
  const range = document.createRange();
  range.selectNodeContents(node);
  return range;
}

function markup(html: string): HTMLElement {
  const element = document.createElement("div");
  element.innerHTML = html;
  return element;
}

test("a picked time shows the reader's time and both clipboard formats keep the written offset", async () => {
  const instant = "2026-03-08T03:30:00-04:00";
  const view = body(`Handoff [${instant}](dispatch&#45;time:${instant}).`);
  try {
    const time = await waitFor(() => {
      const saved = view.container.querySelector(`time[datetime="${instant}"]`);
      if (saved === null) throw new Error("The saved time did not render.");
      expect(saved.textContent).not.toBe(instant);
      return saved;
    });
    const copied = copy(whole(time));
    expect(copied.prevented).toBe(true);
    expect(copied.text).toBe(instant);
    expect(markup(copied.html).querySelector("time")?.textContent).toBe(instant);
  } finally {
    view.unmount();
  }
});

test("a Date in a human-authored heading matches the body and copies with the written offset", async () => {
  const instant = "2026-03-08T03:30:00-04:00";
  const markdown = `Handoff [${instant}](dispatch-time:${instant}).`;
  const source = textSourceOf("message", COMMENT_ID, undefined, undefined, "user");
  const view = page(
    <>
      <div data-testid="heading">
        <PlainText taskComments={WHOLE_TEXT} markdown={markdown} source={source}>
          {(heading) => heading}
        </PlainText>
      </div>
      <MarkdownBody taskComments={WHOLE_TEXT} markdown={markdown} source={source} />
    </>
  );
  try {
    const heading = view.getByTestId("heading");
    const bodyTime = await waitFor(() => {
      const time = paragraph(view.container).querySelector("time");
      if (time === null) throw new Error("The body Date did not render.");
      expect(time.textContent).not.toBe(instant);
      return time;
    });
    const headingTime = await waitFor(() => {
      const time = heading.querySelector("time");
      if (time === null) throw new Error("The heading Date did not render.");
      expect(time.dateTime).toBe(instant);
      expect(time.textContent).toBe(bodyTime.textContent);
      return time;
    });
    const copied = copy(whole(headingTime));
    expect(copied.text).toBe(instant);
    expect(markup(copied.html).querySelector("time")?.textContent).toBe(instant);
  } finally {
    view.unmount();
  }
});

test("formatted agent prose localizes as one instant and keeps a split filename literal", async () => {
  const literal = "2026-03-08 06:30:00 UTC";
  const filename = "snapshot-2026-03-08T06:30:00Z.log";
  const markdown =
    "Set for 2026-03-08 **06:30:00 UTC**. See snapshot-**2026-03-08T06:30:00Z**.log.";
  const source = textSourceOf("comment", COMMENT_ID, undefined, undefined, "session");
  const view = page(
    <>
      <div data-testid="heading">
        <PlainText taskComments={WHOLE_TEXT} markdown={markdown} source={source}>
          {(heading) => heading}
        </PlainText>
      </div>
      <MarkdownBody taskComments={WHOLE_TEXT} markdown={markdown} source={source} />
    </>
  );
  try {
    const heading = view.getByTestId("heading");
    await waitFor(() => {
      const body = paragraph(view.container);
      const bodyTime = body.querySelector("time");
      expect(body.querySelectorAll("time")).toHaveLength(1);
      expect(bodyTime?.dateTime).toBe("2026-03-08T06:30:00Z");
      expect(bodyTime?.textContent).not.toBe(literal);
      expect(body.textContent).toContain(filename);
      expect(heading.querySelectorAll("time")).toHaveLength(1);
      expect(heading.querySelector("time")?.textContent).toBe(bodyTime?.textContent);
      expect(heading.textContent).toContain(filename);
    });
    const copied = copy(whole(paragraph(view.container)));
    expect(copied.text).toBe(`Set for ${literal}. See ${filename}.`);
    expect(markup(copied.html).querySelector("time")?.textContent).toBe(literal);
  } finally {
    view.unmount();
  }
});

test("formatted agent prose localizes in a preview while filenames and separate paragraphs stay literal", async () => {
  const literal = "2026-03-08 06:30:00 UTC";
  const filename = "snapshot-2026-03-08T07:30:00Z.log";
  const markdown = [
    "Set for 2026-03-08 **06:30:00 UTC**.",
    "See snapshot-**2026-03-08T07:30:00Z**.log.",
    "Separate day 2026-03-09",
    "08:15:00 UTC belongs to a different paragraph.",
  ].join("\n\n");
  const source = textSourceOf("message", COMMENT_ID, undefined, undefined, "session");
  const view = page(
    <MarkdownPreview taskComments={WHOLE_TEXT} lines={2} markdown={markdown} source={source} />
  );
  try {
    const preview = view.container.querySelector("[data-markdown-preview]");
    if (preview === null) throw new Error("The preview did not render.");
    await waitFor(() => {
      const times = Array.from(preview.querySelectorAll("time"), (time) => time.dateTime);
      expect(times).toEqual(["2026-03-08T06:30:00Z"]);
      expect(preview.textContent).toContain(filename);
      expect(preview.textContent).toContain("2026-03-09 08:15:00 UTC");
    });
    const copied = copy(whole(preview));
    expect(copied.text).toBe(
      `Set for ${literal}. See ${filename}. Separate day 2026-03-09 08:15:00 UTC belongs to a different paragraph.`
    );
    expect(markup(copied.html).querySelector("time")?.textContent).toBe(literal);
  } finally {
    view.unmount();
  }
});

test.each(["body", "preview"])(
  "an agent timestamp beside a footnote localizes and copies as written in the %s",
  async (surface) => {
    const literal = "2026-03-08T06:30:00Z";
    const markdown = `Deployed at ${literal}[^1].\n\n[^1]: Note.`;
    const source = textSourceOf("message", COMMENT_ID, undefined, undefined, "session");
    const footnote = 'sup[data-type="footnote_reference"]';
    const view = page(
      surface === "body" ? (
        <MarkdownBody taskComments={WHOLE_TEXT} markdown={markdown} source={source} />
      ) : (
        <MarkdownPreview taskComments={WHOLE_TEXT} lines={2} markdown={markdown} source={source} />
      )
    );
    try {
      const sentence = await waitFor(() => {
        const element =
          surface === "body"
            ? (view.container.querySelector(`p ${footnote}`)?.closest("p") ?? null)
            : view.container.querySelector("[data-markdown-preview]");
        if (element === null) throw new Error(`The ${surface} did not render.`);
        expect(element.querySelector(footnote)?.textContent).toBe("1");
        return element;
      });
      const time = sentence.querySelector("time");
      expect(time?.dateTime).toBe(literal);
      expect(time?.nextElementSibling).toBe(sentence.querySelector(footnote));
      expect(sentence.textContent).not.toContain(literal);

      const copied = copy(whole(sentence));
      expect(copied.prevented).toBe(true);
      expect(copied.text).toContain(`Deployed at ${literal}`);
      expect(markup(copied.html).querySelector("time")?.textContent).toBe(literal);
    } finally {
      view.unmount();
    }
  }
);

test("a search preview keeps partial timestamp highlights and localizes a whole highlighted timestamp", async () => {
  const instant = "2026-03-08T06:30:00Z";
  const literal = "2026-03-08 06:30:00 UTC";
  const snippets = [
    "Set for <mark>2026-03-08</mark> 06:30:00 UTC.",
    "Set for 2026-03-08 <mark>06:30</mark>:00 UTC.",
    `Set for <mark>${literal}</mark>.`,
  ];
  const source = textSourceOf("message", COMMENT_ID, undefined, undefined, "session");
  const view = page(
    snippets.map((snippet) => (
      <MarkdownPreview
        key={snippet}
        lines={2}
        markdown={`Set for ${literal}.`}
        source={source}
        taskComments={WHOLE_TEXT}
        tree={snippetTree(snippet)}
      />
    ))
  );
  try {
    await waitFor(() => {
      const previews = view.container.querySelectorAll("[data-markdown-preview]");
      expect(previews).toHaveLength(3);
      expect(previews[0].querySelector("mark[data-search-highlight]")?.textContent).toBe(
        "2026-03-08"
      );
      expect(previews[0].textContent).toBe(`Set for ${literal}.`);
      expect(previews[1].querySelector("mark[data-search-highlight]")?.textContent).toBe("06:30");
      expect(previews[1].textContent).toBe(`Set for ${literal}.`);
      expect(
        previews[2].querySelector<HTMLTimeElement>("mark[data-search-highlight] time")?.dateTime
      ).toBe(instant);
    });
  } finally {
    view.unmount();
  }
});

test("a preview keeps a formatted agent timestamp in a raw HTML paragraph as written", async () => {
  const markdown = "Read <kbd>Enter</kbd> and **2026-03-08 06:30:00 UTC**.";
  const source = textSourceOf("message", COMMENT_ID, undefined, undefined, "session");
  const view = page(
    <MarkdownPreview taskComments={WHOLE_TEXT} lines={2} markdown={markdown} source={source} />
  );
  try {
    await waitFor(() => {
      const preview = view.container.querySelector("[data-markdown-preview]");
      expect(preview?.querySelector('[data-type="html"]')?.textContent).toBe("<kbd>");
      expect(preview?.querySelector("strong")?.textContent).toBe("2026-03-08 06:30:00 UTC");
      expect(preview?.querySelector("time")).toBeNull();
      expect(preview?.textContent).toBe("Read <kbd>Enter</kbd> and 2026-03-08 06:30:00 UTC.");
    });
  } finally {
    view.unmount();
  }
});

test("a written date link with an impossible day stays as written", async () => {
  const invalid = "2026-02-30T06:30:00Z";
  const view = body(`Handoff [${invalid}](dispatch-time:${invalid}).`);
  try {
    await waitFor(() => {
      const saved = view.container.querySelector(`time[datetime="${invalid}"]`);
      expect(saved?.textContent).toBe(invalid);
    });
  } finally {
    view.unmount();
  }
});

test("a bare address of a comment is copied as its address in the text, and as a link to its page drawn as its citation in the rich text", async () => {
  const view = body(`See ${COMMENT} first.`);
  try {
    await waitFor(() => expect(view.container.textContent).toBe(`See ${CITATION} first.`));
    const copied = copy(whole(paragraph(view.container)));
    expect(copied.prevented).toBe(true);
    expect(copied.text).toBe(`See ${COMMENT} first.`);
    const links = markup(copied.html).querySelectorAll("a");
    expect(links).toHaveLength(1);
    expect(links[0]?.getAttribute("href")).toBe(COMMENT_PAGE);
    expect(links[0]?.textContent).toBe(CITATION);
    expect(markup(copied.html).textContent).toBe(`See ${CITATION} first.`);
  } finally {
    view.unmount();
  }
});

test("a link whose words its author wrote is copied as those words and its address", async () => {
  const view = body(`See [the hold on the deploy](${COMMENT}) first.`);
  try {
    await waitFor(() =>
      expect(view.container.querySelector("a")?.getAttribute("href")).toBe(
        `/issues/CORE-1/comments/${COMMENT_ID}`
      )
    );
    const copied = copy(whole(paragraph(view.container)));
    expect(copied.text).toBe(`See the hold on the deploy (${COMMENT}) first.`);
    const links = markup(copied.html).querySelectorAll("a");
    expect(links).toHaveLength(1);
    expect(links[0]?.getAttribute("href")).toBe(COMMENT_PAGE);
    expect(links[0]?.textContent).toBe("the hold on the deploy");
  } finally {
    view.unmount();
  }
});

test("a person, drawn as their login with no link, is copied as their address", async () => {
  const view = body(`Ask ${PERSON} about the mirror.`);
  try {
    await waitFor(() =>
      expect(view.container.textContent).toBe("Ask dana@example.test about the mirror.")
    );
    expect(view.container.querySelector("a")).toBeNull();
    const copied = copy(whole(paragraph(view.container)));
    expect(copied.prevented).toBe(true);
    expect(copied.text).toBe(`Ask ${PERSON} about the mirror.`);
    expect(markup(copied.html).querySelector("a")).toBeNull();
    expect(markup(copied.html).textContent).toBe("Ask dana@example.test about the mirror.");
  } finally {
    view.unmount();
  }
});

test("a selection that holds no reference is left to the browser's own copy", async () => {
  const view = body(`See ${COMMENT} first.\n\nNothing is cited here.`);
  try {
    await waitFor(() =>
      expect(paragraph(view.container).textContent).toBe(`See ${CITATION} first.`)
    );
    expect(copy(whole(paragraph(view.container))).prevented).toBe(true);
    const copied = copy(whole(paragraph(view.container, 1)));
    expect(copied.prevented).toBe(false);
    expect(copied.types).toEqual([]);
  } finally {
    view.unmount();
  }
});

test("a selection that starts inside a reference's words copies the whole reference", async () => {
  const view = body(`See ${COMMENT} first.`);
  try {
    await waitFor(() => expect(view.container.textContent).toBe(`See ${CITATION} first.`));
    const link = view.container.querySelector(`a[data-dispatch-ref="${COMMENT}"]`);
    const words = link?.firstChild;
    if (!(words instanceof Text) || words.data !== CITATION) {
      throw new Error("The citation is not one run of words inside its link.");
    }
    const range = document.createRange();
    range.setStart(words, "CORE-1 · ".length);
    range.setEnd(paragraph(view.container), paragraph(view.container).childNodes.length);
    expect(range.toString()).toBe("comment by alice first.");
    const copied = copy(range);
    expect(copied.text).toBe(`${COMMENT} first.`);
    const links = markup(copied.html).querySelectorAll("a");
    expect(links).toHaveLength(1);
    expect(links[0]?.getAttribute("href")).toBe(COMMENT_PAGE);
    expect(links[0]?.textContent).toBe(CITATION);
  } finally {
    view.unmount();
  }
});

test("a selection that starts in a turn's head, outside every body, copies the body's references as their addresses", async () => {
  const view = page(
    <article>
      <header>alice replied</header>
      <MarkdownBody taskComments={WHOLE_TEXT} markdown={`See ${COMMENT} first.`} />
    </article>
  );
  try {
    await waitFor(() =>
      expect(paragraph(view.container).textContent).toBe(`See ${CITATION} first.`)
    );
    const head = view.container.querySelector("header");
    if (head === null) {
      throw new Error("The turn drew no head.");
    }
    const sentence = paragraph(view.container);
    const range = document.createRange();
    range.setStart(head, 0);
    range.setEnd(sentence, sentence.childNodes.length);
    const copied = copy(range);
    expect(copied.prevented).toBe(true);
    expect(copied.text).toContain("alice replied");
    expect(copied.text).toContain(`See ${COMMENT} first.`);
    expect(copied.text).not.toContain(CITATION);
    const links = markup(copied.html).querySelectorAll("a");
    expect(links).toHaveLength(1);
    expect(links[0]?.getAttribute("href")).toBe(COMMENT_PAGE);
    expect(links[0]?.textContent).toBe(CITATION);
    expect(markup(copied.html).querySelector("header")?.textContent).toBe("alice replied");
  } finally {
    view.unmount();
  }
});

test("a selection that runs from one body into the next copies each body's references as their addresses", async () => {
  const view = page(
    <>
      <MarkdownBody taskComments={WHOLE_TEXT} markdown={`See ${COMMENT} first.`} />
      <MarkdownBody taskComments={WHOLE_TEXT} markdown={`Ask ${PERSON} about the mirror.`} />
    </>
  );
  try {
    await waitFor(() => {
      expect(paragraph(view.container, 0).textContent).toBe(`See ${CITATION} first.`);
      expect(paragraph(view.container, 1).textContent).toBe(
        "Ask dana@example.test about the mirror."
      );
    });
    const last = paragraph(view.container, 1);
    const range = document.createRange();
    range.setStart(paragraph(view.container, 0), 0);
    range.setEnd(last, last.childNodes.length);
    const copied = copy(range);
    expect(copied.prevented).toBe(true);
    expect(copied.text).toContain(`See ${COMMENT} first.`);
    expect(copied.text).toContain(`Ask ${PERSON} about the mirror.`);
    expect(copied.text).not.toContain(CITATION);
    expect(copied.text).not.toContain("Ask dana@example.test");
    const links = markup(copied.html).querySelectorAll("a");
    expect(links).toHaveLength(1);
    expect(links[0]?.getAttribute("href")).toBe(COMMENT_PAGE);
    expect(markup(copied.html).textContent).toContain("Ask dana@example.test about the mirror.");
  } finally {
    view.unmount();
  }
});

test("a reference a preview drew, as the Conversation's collapsed card draws a comment, is copied as its address", async () => {
  const view = page(
    <button type="button">
      <MarkdownPreview taskComments={WHOLE_TEXT} lines={2} markdown={`See ${COMMENT} first.`} />
    </button>
  );
  try {
    const preview = view.container.querySelector("[data-markdown-preview]");
    if (preview === null) {
      throw new Error("The card drew no preview.");
    }
    await waitFor(() => expect(preview.textContent).toBe(`See ${CITATION} first.`));
    const copied = copy(whole(preview));
    expect(copied.prevented).toBe(true);
    expect(copied.text).toBe(`See ${COMMENT} first.`);
    const links = markup(copied.html).querySelectorAll("a");
    expect(links).toHaveLength(1);
    expect(links[0]?.getAttribute("href")).toBe(COMMENT_PAGE);
    expect(links[0]?.textContent).toBe(CITATION);
  } finally {
    view.unmount();
  }
});

test("a reference a row's own pass drew is copied as its address in the text, and as a link to its page in the rich text", async () => {
  const text = `See ${COMMENT} first.`;
  const published = publishedNames(new Map([[COMMENT, COMMENT_BODY]]), {
    cited: new Map<string, CitedPost>([[COMMENT, { author: { id: "alice", kind: "user" } }]]),
  });
  const view = page(
    <NoTooltips>
      <ReferenceNamesProvider>
        <Publisher published={published} />
        <RowText markdown={text} tabStops tree={displayTree(text)} />
      </ReferenceNamesProvider>
    </NoTooltips>
  );
  try {
    await waitFor(() =>
      expect(view.container.querySelector(`a[data-row-reference="${COMMENT}"]`)?.textContent).toBe(
        CITATION
      )
    );
    expect(view.container.querySelector("[data-dispatch-ref]")).toBeNull();
    const copied = copy(whole(paragraph(view.container)));
    expect(copied.prevented).toBe(true);
    expect(copied.text).toBe(`See ${COMMENT} first.`);
    const links = markup(copied.html).querySelectorAll("a");
    expect(links).toHaveLength(1);
    expect(links[0]?.getAttribute("href")).toBe(COMMENT_PAGE);
    expect(links[0]?.textContent).toBe(CITATION);
  } finally {
    view.unmount();
  }
});

test("the letters of an author's badge stay out of both clipboard formats when the selection also holds a reference", async () => {
  const view = page(
    <section>
      <Avatar actor={{ id: "alice", kind: "user" }} size="small" />
      <span>alice</span>
      <MarkdownBody markdown={`See ${COMMENT} first.`} taskComments={WHOLE_TEXT} />
    </section>
  );
  try {
    await waitFor(() =>
      expect(paragraph(view.container).textContent).toBe(`See ${CITATION} first.`)
    );
    const section = view.container.querySelector("section");
    if (section === null) {
      throw new Error("The page drew no section.");
    }
    expect(section.textContent).toBe(`AaliceSee ${CITATION} first.`);
    const copied = copy(whole(section));
    expect(copied.prevented).toBe(true);
    expect(copied.text).toContain("alice");
    expect(copied.text).toContain(`See ${COMMENT} first.`);
    expect(copied.text).not.toContain("A");
    expect(markup(copied.html).textContent).toBe(`aliceSee ${CITATION} first.`);
  } finally {
    view.unmount();
  }
});
