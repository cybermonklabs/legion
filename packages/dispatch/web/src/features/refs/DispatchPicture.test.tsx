import { afterEach, beforeAll, beforeEach, expect, type Mock, spyOn, test } from "bun:test";
import { act, waitFor } from "@testing-library/react";
import type { Window as HappyDOMWindow } from "happy-dom";

import { renderWithQueries } from "../../__tests__/query-provider";
import { api } from "../../api/client";
import type { IssueReferenceSummary } from "../../api/types";
import { inboxOpenPrefix } from "../../lib/inbox-open-end";
import { InboxOpenGenerationContext, InboxOpenPaintScope } from "../../lib/inbox-open-paint";
import { DispatchPicture } from "./DispatchPicture";
import { MarkdownBody } from "./MarkdownBody";
import { warmMarkdownRenderer } from "./markdown-engine";
import { issueSummaryQuery } from "./reference-target";
import { WHOLE_TEXT } from "./task-comments";

beforeAll(warmMarkdownRenderer);

/** The identifier of a result selected under no Inbox list (generation "0"). */
const IDENTIFIER = inboxOpenPrefix("0", "thread-1");

const VERSIONS = "/api/v1/issues/CORE-1/artifacts/shot-png/versions";

/** CORE-1's `shot.png`, read at its latest version. */
const LATEST = { key: "CORE-1", kind: "artifact", slug: "shot-png" } as const;

/** CORE-1's summary, listing its picture `shot.png` at `latest`. */
function summaryAt(latest: number): IssueReferenceSummary {
  return {
    documents: [
      {
        id: "artifact-shot",
        kind: "image",
        latest_version: latest,
        name: "shot.png",
        primary: false,
        slug: "shot-png",
      },
    ],
    key: "CORE-1",
    project: "CORE",
    status: "in_progress",
    title: "Core one",
  };
}

// The bytes route is same-origin: at happy-dom's `about:blank` no relative `src` resolves, so every
// picture would fail at once and fall back to its reference.
const page = window as unknown as HappyDOMWindow;
let pageBefore = "about:blank";
let getIssueSummary: Mock<typeof api.getIssueSummary>;

beforeEach(() => {
  pageBefore = location.href;
  page.happyDOM.setURL("https://dispatch.test/");
  getIssueSummary = spyOn(api, "getIssueSummary").mockResolvedValue(summaryAt(1));
});

afterEach(() => {
  getIssueSummary.mockRestore();
  page.happyDOM.setURL(pageBefore);
});

/** Draws a version-less picture of CORE-1's `shot.png` in `variant`, `inboxOpenTiming` its
 *  body's identifier, and answers its summary's next read with a new latest version: the
 *  picture before that version, the one after, and what the body holds once it settles. */
async function newVersion(
  variant: "block" | "inline",
  inboxOpenTiming: string | undefined
): Promise<{
  readonly before: HTMLImageElement;
  readonly after: HTMLImageElement;
  readonly settled: string;
}> {
  const view = renderWithQueries(
    <DispatchPicture
      caption="shot.png"
      inInboxScope={inboxOpenTiming !== undefined}
      inboxOpenTiming={inboxOpenTiming}
      route={LATEST}
      variant={variant}
    />
  );
  try {
    const picture = () => {
      const image = view.container.querySelector("img");
      if (image === null) throw new Error("no picture is drawn");
      return image;
    };
    const before = await waitFor(() => {
      expect(picture()).toHaveAttribute("src", `${VERSIONS}/1`);
      return picture();
    });
    getIssueSummary.mockResolvedValue(summaryAt(2));
    await act(() =>
      view.client.invalidateQueries({ queryKey: issueSummaryQuery("CORE-1").queryKey })
    );
    const after = await waitFor(() => {
      expect(picture()).toHaveAttribute("src", `${VERSIONS}/2`);
      return picture();
    });
    await act(async () => {});
    return { after, before, settled: view.container.innerHTML };
  } finally {
    view.unmount();
  }
}

/** What a picture outside an Inbox open holds once its new version has settled. */
const SETTLED_OUTSIDE = {
  block: `<img alt="shot.png" class="not-prose inline-block h-auto w-auto max-w-full cursor-zoom-in rounded border object-contain align-bottom border-line" loading="lazy" src="${VERSIONS}/2">`,
  inline: `<img alt="" class="not-prose inline-block h-10 w-10 shrink-0 rounded border object-cover align-middle border-line" loading="lazy" src="${VERSIONS}/2"> shot.png`,
} as const;

// A browser keeps an `<img>`'s picture on screen while the source set on it loads, where a new
// `<img>` is a blank box until its picture loads.
test.each(["block", "inline"] as const)(
  "outside an Inbox open, a new version of a %s picture settles into the picture already shown",
  async (variant) => {
    const { after, before, settled } = await newVersion(variant, undefined);
    expect(settled).toBe(SETTLED_OUTSIDE[variant]);
    expect(after === before).toBe(true);
  }
);

// Chromium times an element's first paint only, so the new version's paint is timed on a new
// element, built with the body's identifier.
test.each(["block", "inline"] as const)(
  "in an Inbox open's scope, a new version of a %s picture is drawn in a new picture tagged with its body's identifier",
  async (variant) => {
    const { after, before } = await newVersion(variant, IDENTIFIER);
    expect(after === before).toBe(false);
    expect(after).toHaveAttribute("elementtiming", IDENTIFIER);
  }
);

/** Answers CORE-1's summary when the row calls the answer it gives, inside `act`. */
function heldSummary(): () => Promise<void> {
  const summary = Promise.withResolvers<IssueReferenceSummary>();
  getIssueSummary.mockImplementation(() => summary.promise);
  return () => act(async () => summary.resolve(summaryAt(1)));
}

// An inline picture stands in the text box of the part it is drawn in, as an option's label does,
// and is a part of the result of its own: its image, and the words that stand where it fails.
test("in an Inbox scope, an inline picture marks its words pending while its summary is read, and draws its image tagged, in a new image for a new selection", async () => {
  const answer = heldSummary();
  const draw = (generation: string) => (
    <InboxOpenGenerationContext value={generation}>
      <InboxOpenPaintScope threadId="thread-1">
        <DispatchPicture caption="shot.png" inInboxScope route={LATEST} variant="inline" />
      </InboxOpenPaintScope>
    </InboxOpenGenerationContext>
  );
  const view = renderWithQueries(draw("1"));
  try {
    expect(view.container.querySelector("[data-markdown-pending]")?.textContent).toBe("shot.png");
    expect(view.container.querySelector("[elementtiming]")).toBeNull();
    await answer();
    const first = await waitFor(() => {
      const image = view.container.querySelector("img");
      if (image === null) throw new Error("no picture is drawn");
      return image;
    });
    expect(view.container.querySelector("[data-markdown-pending]")).toBeNull();
    expect(first.getAttribute("elementtiming")).toStartWith(inboxOpenPrefix("1", "thread-1"));
    view.rerender(draw("2"));
    const again = view.container.querySelector("img");
    expect(again === first).toBe(false);
    expect(again?.getAttribute("elementtiming")).toStartWith(inboxOpenPrefix("2", "thread-1"));
  } finally {
    view.unmount();
  }
});

for (const [article, variant] of [
  ["an", "inline"],
  ["a", "block"],
] as const) {
  test(`in an Inbox scope, ${article} ${variant} picture whose load fails draws its words in a text box tagged as its image was, in the task of its error`, async () => {
    const view = renderWithQueries(
      <InboxOpenPaintScope threadId="thread-1">
        <DispatchPicture caption="shot.png" inInboxScope route={LATEST} variant={variant} />
      </InboxOpenPaintScope>
    );
    try {
      const image = await waitFor(() => {
        const found = view.container.querySelector("img");
        if (found === null) throw new Error("no picture is drawn");
        return found;
      });
      const identifier = image.getAttribute("elementtiming");
      expect(identifier).toStartWith(IDENTIFIER);
      // A load that fails is the browser's own event, which no reader action stands for. The
      // page is read inside `act`, in the error's own task, where no later frame has run yet.
      let drawn: { box: Element | null; image: Element | null } = { box: null, image };
      act(() => {
        image.dispatchEvent(new Event("error"));
        drawn = {
          box: view.container.querySelector("[data-inbox-open-text]"),
          image: view.container.querySelector("img[elementtiming]"),
        };
      });
      expect(drawn.image).toBeNull();
      expect(drawn.box?.getAttribute("elementtiming")).toBe(identifier as string);
      expect(drawn.box?.textContent).toContain("shot.png");
    } finally {
      view.unmount();
    }
  });
}

/** What `main` draws for an inline body that is one picture of CORE-1's `shot.png` at its latest
 *  version, outside the Inbox, while its summary is read and once it is. */
const INLINE_OUTSIDE = {
  read: `<span class="dispatch-markdown prose prose-sm break-words"><a data-dispatch-picture="dispatch://CORE-1/artifact/shot-png" data-picture-caption="shot.png" href="/issues/CORE-1/artifacts/shot-png">shot.png</a></span>`,
  settled: `<span class="dispatch-markdown prose prose-sm break-words"><a data-dispatch-picture="dispatch://CORE-1/artifact/shot-png" data-picture-caption="shot.png" href="/issues/CORE-1/artifacts/shot-png"><img alt="" class="not-prose inline-block h-10 w-10 shrink-0 rounded border object-cover align-middle border-line" loading="lazy" src="${VERSIONS}/1"> shot.png</a></span>`,
} as const;

test("outside an Inbox scope, an inline body's picture draws as main does, while its summary is read and once it is", async () => {
  const answer = heldSummary();
  const view = renderWithQueries(
    <MarkdownBody
      markdown="![shot.png](dispatch://CORE-1/artifact/shot-png)"
      taskComments={WHOLE_TEXT}
      variant="inline"
    />
  );
  try {
    const body = view.container.querySelector(".dispatch-markdown") as HTMLElement;
    await waitFor(() => expect(body.querySelector("[data-dispatch-picture]")).not.toBeNull());
    await act(async () => {});
    expect(body.outerHTML).toBe(INLINE_OUTSIDE.read);
    await answer();
    await waitFor(() => expect(body.querySelector("img")).not.toBeNull());
    await act(async () => {});
    expect(body.outerHTML).toBe(INLINE_OUTSIDE.settled);
  } finally {
    view.unmount();
  }
});
