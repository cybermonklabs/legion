import { beforeAll, expect, spyOn, test } from "bun:test";
import { QueryClient } from "@tanstack/react-query";
import { act, type RenderResult, render, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { displayTree } from "../../__tests__/display-trees";
import { TEST_ORIGIN } from "../../__tests__/register-dom";
import { api } from "../../api/client";
import type { Agent } from "../../api/types";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { NOTHING_PUBLISHED, type PublishedReferences } from "../refs/reference-names";
import { useKeymapScope } from "../shell/keymap";
import { issueTree, node } from "./decisions-filter/decisions-fixtures";
import { IssueTree } from "./IssueTree";
import { Publisher, publishedNames } from "./projection-fixture";
import { AppProviders } from "./slots/stage-fixtures";

/**
 * A row's words as the page draws them from the server's reading (`RowText`), read through the
 * keys a reader reaches them by: the outline is one tab stop, and `f` steps through the focused
 * row's links and controls (`useTreeKeymap.ts`'s `rowStops`).
 */

beforeAll(async () => {
  await warmMarkdownRenderer();
});

/** The page's own `issue` scope, which every one of the outline's keys is registered in. */
function IssueScope(): ReactNode {
  useKeymapScope("issue");
  return null;
}

/** A comment whose one link carries a mark on some of its words. */
const MARKED_LINK = "[the **HTTP** rule](https://example.com/x)";

/** A comment whose one link, to a Dispatch reference, carries a mark on some of its words. */
const MARKED_REFERENCE = "[the **spec** rule](dispatch://CORE-1/spec)";

/** The page's outline of one comment of alice's whose words are `text`, under the page's own
 *  providers and its `issue` scope, with `published` published as the page publishes its batched
 *  read (`useIssueTree.ts`), and `agents`, where given, as the registry's answer. */
function drawComment(
  text: string,
  published: PublishedReferences = NOTHING_PUBLISHED,
  agents?: readonly Agent[]
): RenderResult {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  client.setQueryData(["whoami"], { kind: "user", login: "alice" });
  if (agents !== undefined) client.setQueryData(["agents"], agents);
  const root = issueTree([
    node({
      author: { id: "alice", kind: "user" },
      id: "comment-1",
      text,
      tree: displayTree(text),
      type: "comment",
    }),
  ]);
  return render(
    <MemoryRouter>
      <AppProviders client={client}>
        <Publisher published={published} />
        <IssueScope />
        <IssueTree
          artifacts={new Map()}
          context={new Set()}
          filtering={false}
          focusReveal={false}
          holdsEscape={false}
          isClosed={false}
          onEditing={() => {}}
          published={published}
          reveal={undefined}
          root={root}
          rootRow
        />
      </AppProviders>
    </MemoryRouter>
  );
}

/** The comment's row in `view`, once it draws its words' link. */
function commentRow(view: RenderResult): Promise<HTMLElement> {
  return waitFor(() => {
    const drawn = view.container.querySelector<HTMLElement>(
      '[data-node-row][data-node-id="comment-1"]'
    );
    expect(drawn?.querySelector("a[href]"), "the comment's row drew no link").not.toBeNull();
    return drawn as HTMLElement;
  });
}

// A link whose words hold a mark is one link, one stop of `f` and one link read aloud: Proof's
// schema ranks `link` first, so the painter draws one anchor holding the mark rather
// than an anchor for each run of the words.
test("a row's marked link is one stop of the f key", async () => {
  const user = userEvent.setup();
  const view = drawComment(MARKED_LINK);
  try {
    const row = await commentRow(view);
    act(() => row.focus());
    // Each `f` moves to the row's next stop, and the last comes back round to the first.
    const stops: Element[] = [];
    for (let press = 0; press < 10; press += 1) {
      await user.keyboard("f");
      const on = document.activeElement;
      if (on === null || stops.includes(on)) break;
      stops.push(on);
    }
    expect(
      stops
        .filter((stop) => stop.getAttribute("href") === "https://example.com/x")
        .map((stop) => stop.textContent),
      `\`f\` stopped on ${stops.map((stop) => stop.outerHTML).join(", ")}`
    ).toEqual(["the HTTP rule"]);
  } finally {
    view.unmount();
  }
});

// Each anchor of a Dispatch reference is a portal's host (`collectReferenceAnchors`). The painter
// draws a marked link as one anchor holding every word, and `joinSplitLinks` skips a reference's
// anchor, so no portal, and none of the words, is taken off the page.
test("a row's reference link whose words carry a mark keeps all its words", async () => {
  const getIssueSummary = spyOn(api, "getIssueSummary").mockResolvedValue({
    documents: [
      { id: "spec", kind: "doc", latest_version: 1, name: "Spec.md", primary: true, slug: "spec" },
    ],
    key: "CORE-1",
    project: "CORE",
    status: "in_progress",
    title: "Core one",
  });
  const view = drawComment(MARKED_REFERENCE);
  try {
    const row = await commentRow(view);
    await waitFor(() =>
      expect(
        row.querySelector("[data-node-words]")?.textContent,
        `the row drew its words as ${row.querySelector("[data-node-words]")?.innerHTML}`
      ).toBe("the spec rule")
    );
  } finally {
    getIssueSummary.mockRestore();
    view.unmount();
  }
});

// The reference link the painter draws as one anchor is one stop of `f`, and its words keep
// their mark, so the stop reads as all of them.
test("a row's marked reference link is one stop of the f key", async () => {
  const getIssueSummary = spyOn(api, "getIssueSummary").mockResolvedValue({
    documents: [
      { id: "spec", kind: "doc", latest_version: 1, name: "Spec.md", primary: true, slug: "spec" },
    ],
    key: "CORE-1",
    project: "CORE",
    status: "in_progress",
    title: "Core one",
  });
  const user = userEvent.setup();
  const view = drawComment(MARKED_REFERENCE);
  try {
    const row = await commentRow(view);
    await waitFor(() =>
      expect(row.querySelector("[data-dispatch-ref]")?.getAttribute("href")).toBe(
        "/issues/CORE-1/spec"
      )
    );
    act(() => row.focus());
    // Each `f` moves to the row's next stop, and the last comes back round to the first.
    const stops: Element[] = [];
    for (let press = 0; press < 10; press += 1) {
      await user.keyboard("f");
      const on = document.activeElement;
      if (on === null || stops.includes(on)) break;
      stops.push(on);
    }
    expect(
      stops
        .filter((stop) => stop.getAttribute("href") === "/issues/CORE-1/spec")
        .map((stop) => stop.textContent),
      `\`f\` stopped on ${stops.map((stop) => stop.outerHTML).join(", ")}`
    ).toEqual(["the spec rule"]);
  } finally {
    getIssueSummary.mockRestore();
    view.unmount();
  }
});

// A dashboard address in a row's words is a link the paint drew, which the body portals a
// `RefLink` into (`collectReferenceAnchors`). The row names it from the page's published names,
// as it names a bare reference, so the link reads no target of its own.
test("a row's dashboard address of an issue is named from the page and reads no summary", async () => {
  const getIssueSummary = spyOn(api, "getIssueSummary").mockResolvedValue({
    documents: [],
    key: "CORE-1",
    project: "CORE",
    status: "in_progress",
    title: "Core one",
  });
  const view = drawComment(`${TEST_ORIGIN}/issues/CORE-1`, {
    ...publishedNames(new Map([["dispatch://CORE-1", "Core one"]])),
    statuses: new Map([["dispatch://CORE-1", "in_progress"]]),
  });
  try {
    const row = await commentRow(view);
    const link = await within(row).findByRole("link", { name: "CORE-1, In progress, Core one" });
    expect(link.getAttribute("href")).toBe("/issues/CORE-1");
    expect(link.querySelector("svg[data-status-glyph]")).not.toBeNull();
    expect(getIssueSummary).toHaveBeenCalledTimes(0);
  } finally {
    getIssueSummary.mockRestore();
    view.unmount();
  }
});

/** A session the registry lists as Planner, renamed since a mention of it was written. */
const planner: Agent = {
  capabilities: [],
  dir: "/workspaces/planner",
  host: "host-a",
  last_activity: null,
  last_seen: 1_700_000_000_000,
  machine_id: "host-a",
  open_asks: 0,
  roles: [],
  session_id: "planner-session",
  state: "live",
  title: "Planner",
};

// A mention is a link whose words are the mention sign and a name, so its party is cited by the
// link's address alone: the row reads the party from there, as it reads one its words write, and
// the link draws the mention by the party's current name rather than the words written.
test("a row's mention reads as its party's current name", async () => {
  const view = drawComment(
    "Ask [@Old](dispatch://agent/planner-session) first.",
    NOTHING_PUBLISHED,
    [planner]
  );
  try {
    const row = await commentRow(view);
    const mention = await within(row).findByRole("link", { name: "@Planner" });
    expect(mention.getAttribute("href")).toBe("/agents/planner-session/live");
  } finally {
    view.unmount();
  }
});

// A session the registry lists with no title is one Dispatch holds a record of, so a mention of it
// draws as the mention sign and the session's short form: the words its writer chose never pass
// for a name the session has (`mentionDrawn`).
test("a row's mention of a session with no title reads as its short form", async () => {
  const view = drawComment("Ask [@Old](dispatch://agent/s1) first.", NOTHING_PUBLISHED, [
    { ...planner, session_id: "s1", title: "" },
  ]);
  try {
    const row = await commentRow(view);
    const mention = await within(row).findByRole("link", { name: "@agent/session:s1…" });
    expect(mention.getAttribute("href")).toBe("/agents/s1/live");
    expect(within(row).queryByText("@Old")).toBeNull();
  } finally {
    view.unmount();
  }
});
