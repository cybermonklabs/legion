import { beforeAll, expect, spyOn, test } from "bun:test";
import type { Actor, AskRead, AskThreadPage } from "@legion/contracts";
import { render, waitFor } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

import { newQueryClient, signedInAsReader } from "../../__tests__/draft-matrix-fixture";
import { api } from "../../api/client";
import { AskCard } from "../inbox/AskCard";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { RefLink } from "../refs/RefLink";
import { ReferenceStyleContext } from "../refs/reference-style";
import { issueDetails } from "./decisions-filter/decisions-fixtures";
import { NoTooltips } from "./NoTooltips";
import { Publisher, publishedNames } from "./projection-fixture";
import { RowText } from "./RowText";
import { AppProviders } from "./slots/stage-fixtures";
import asksBody from "./threads/fixtures/asks-thread.json";
import changedBody from "./threads/fixtures/comments-orphaned-changed.json";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const KEY = "CORE-7";
const TITLE = "The referenced issue title";
const REFERENCE = `dispatch://${KEY}`;

function clientWithSummary() {
  const client = signedInAsReader(newQueryClient());
  client.setQueryData(["agents"], []);
  client.setQueryData(["issue-summary", KEY], {
    ...issueDetails(),
    key: KEY,
    title: TITLE,
    status: "in_progress",
    documents: [],
  });
  return client;
}

for (const style of [undefined, "full"] as const) {
  test(`RowText ${style ?? "default"} references ${style === "full" ? "show" : "do not show"} the issue title, while the prefix stays one run`, async () => {
    const published = {
      ...publishedNames(
        new Map([
          [REFERENCE, TITLE],
          [`${REFERENCE}/spec`, "A spec document"],
        ])
      ),
      statuses: new Map([[REFERENCE, "in_progress"]]),
    };
    const view = render(
      <MemoryRouter>
        <AppProviders client={clientWithSummary()}>
          <Publisher published={published} />
          <NoTooltips>
            <RowText
              markdown={`Read ${KEY} and ${REFERENCE}/spec.`}
              referenceStyle={style}
              tabStops
            />
          </NoTooltips>
        </AppProviders>
      </MemoryRouter>
    );
    try {
      await waitFor(() =>
        expect(view.container.querySelectorAll("[data-row-reference]")).toHaveLength(2)
      );
      const first = view.container.querySelector("[data-row-reference]") as HTMLElement;
      if (style === "full") {
        expect(first.textContent).toContain(TITLE);
        expect(first.firstElementChild).toHaveClass("whitespace-nowrap");
        expect(first.firstElementChild?.textContent).not.toContain(TITLE);
        expect(view.getByRole("link", { name: `${KEY} · spec` })).toBeTruthy();
      } else {
        expect(first.textContent?.trim()).toBe(KEY);
        expect(view.container.textContent).not.toContain(TITLE);
      }
    } finally {
      view.unmount();
    }
  });

  test(`RowText ${style ?? "default"} references ${style === "full" ? "link" : "leave as words"} a bare key the page names no issue for, beside its issue's own spec address`, async () => {
    // The page names the spec, as its outline's texts cite it, and no issue for the bare key: a
    // record's words cite issues the page's batched read never named (content U9).
    const published = publishedNames(new Map([[`${REFERENCE}/spec`, "A spec document"]]));
    const view = render(
      <MemoryRouter>
        <AppProviders client={clientWithSummary()}>
          <Publisher published={published} />
          <NoTooltips>
            <RowText
              markdown={`${KEY}'s order: ${REFERENCE}/spec.`}
              referenceStyle={style}
              tabStops
            />
          </NoTooltips>
        </AppProviders>
      </MemoryRouter>
    );
    try {
      // The spec's address is a link in either style; its name is the style's own.
      await waitFor(() =>
        expect(view.container.querySelector("[data-row-reference]")).not.toBeNull()
      );
      if (style === "full") {
        // The full style reads the spec's issue beside it, and its key stands as the issue's
        // mark, key and title, one link, where it stood as words beside the spec's link.
        const issue = await view.findByRole("link", { name: `${KEY} ${TITLE}` });
        expect(issue.querySelector("svg"), "the issue's status mark").not.toBeNull();
        expect(issue.textContent).toContain(TITLE);
        expect(view.container.querySelectorAll("[data-row-reference]")).toHaveLength(2);
        expect(view.getByRole("link", { name: `${KEY} · spec` })).toBeTruthy();
      } else {
        expect(view.container.querySelectorAll("[data-row-reference]")).toHaveLength(1);
        expect(view.container.textContent).toContain(`${KEY}'s order:`);
        expect(view.container.textContent).not.toContain(TITLE);
      }
    } finally {
      view.unmount();
    }
  });

  test(`the Markdown portal's ${style ?? "default"} style uses the same full-reference prefix rule`, async () => {
    const view = render(
      <MemoryRouter>
        <AppProviders client={clientWithSummary()}>
          <ReferenceStyleContext.Provider value={style ?? "compact"}>
            <RefLink address reads="name" route={{ key: KEY, kind: "issue" }} text={REFERENCE} />
          </ReferenceStyleContext.Provider>
        </AppProviders>
      </MemoryRouter>
    );
    try {
      await waitFor(() => expect(view.container.querySelector("svg")).not.toBeNull());
      expect(view.container.textContent?.includes(TITLE)).toBe(style === "full");
      if (style === "full")
        expect(view.container.querySelector(".whitespace-nowrap")?.textContent).not.toContain(
          TITLE
        );
    } finally {
      view.unmount();
    }
  });

  test(`AskCard's ${style ?? "default"} option reaches its settled question, reply and anchor without changing its frame`, async () => {
    const captured = (asksBody as AskThreadPage).threads?.find(
      (ask) => ask.state === "answered" && (ask.thread?.replies?.length ?? 0) > 0
    );
    if (captured?.thread === undefined || captured.thread === null)
      throw new Error("The captured page has no settled question thread.");
    const ask = {
      ...captured,
      question: REFERENCE,
      question_tree: undefined,
      referenced_by_count: 0,
      anchor: { ...changedBody.thread.comment.anchor, quote: REFERENCE, orphaned: false },
      answer: captured.answer === null ? null : { ...captured.answer, text: null },
    };
    const read = {
      ...captured.thread,
      ask,
      replies: captured.thread.replies?.map((post) => ({
        ...post,
        body: REFERENCE,
        body_tree: undefined,
      })),
    } as AskRead;
    const subscribers = spyOn(api, "getIssueSubscribers").mockResolvedValue([]);
    const references = spyOn(api, "getReferences").mockImplementation(() => new Promise(() => {}));
    const view = render(
      <MemoryRouter>
        <AppProviders client={clientWithSummary()}>
          <NoTooltips>
            <AskCard ask={read.ask} initialThread={read} referenceStyle={style} />
          </NoTooltips>
        </AppProviders>
      </MemoryRouter>
    );
    try {
      await waitFor(() =>
        expect(view.container.querySelector("[data-reply] svg[data-status-glyph]")).not.toBeNull()
      );
      const card = view.container.querySelector("[data-ask-card]") as HTMLElement;
      const question = card.querySelector("[data-testid]") as HTMLElement;
      const reply = card.querySelector("[data-reply]") as HTMLElement;
      const quote = card.querySelector("blockquote") as HTMLElement;
      expect(card.querySelectorAll("[data-ask-card-head]")).toHaveLength(1);
      for (const part of [question, reply, quote]) {
        const inline = part.querySelector(".dispatch-markdown") ?? part;
        expect(inline.textContent?.includes(TITLE)).toBe(style === "full");
      }
      expect(view.getAllByRole("textbox")).toHaveLength(1);
    } finally {
      view.unmount();
      subscribers.mockRestore();
      references.mockRestore();
    }
  });
}

// A published citation carries no edit mark: the row adds it from the page's edited set.
// Keep the issue's full title and status available so the full-reference branch can run.
test("RowText full references draw a comment by its citation and its edit mark, beside an issue by its title", async () => {
  const comment = `${REFERENCE}/comment/3c4d5e6f-7a8b-4c9d-8e0f-1a2b3c4d5e6f`;
  const alice: Actor = { id: "alice", kind: "user" };
  const published = {
    ...publishedNames(
      new Map([
        [REFERENCE, TITLE],
        [comment, "Measured again on Tuesday."],
      ]),
      { cited: new Map([[comment, { author: alice }]]), edited: new Set([comment]) }
    ),
    statuses: new Map([[REFERENCE, "in_progress"]]),
  };
  // The comment's own read, which the row makes only until the page's names arrive.
  const read = spyOn(api, "getComment").mockImplementation(() => new Promise(() => {}));
  const view = render(
    <MemoryRouter>
      <AppProviders client={clientWithSummary()}>
        <Publisher published={published} />
        <NoTooltips>
          <RowText
            markdown={`Read ${comment} beside ${REFERENCE}.`}
            referenceStyle="full"
            tabStops
          />
        </NoTooltips>
      </AppProviders>
    </MemoryRouter>
  );
  try {
    expect(await view.findByRole("link", { name: `${KEY} ${TITLE}` })).toBeTruthy();
    const link = () => view.container.querySelector(`a[data-row-reference="${comment}"]`);
    await waitFor(() => expect(link()?.textContent).toBe(`${KEY} · comment by alice · edited`));
    expect(link()?.querySelector("svg"), "a status mark before the citation").toBeNull();
    expect(link()).not.toHaveAttribute("aria-label");
  } finally {
    view.unmount();
    read.mockRestore();
  }
});
